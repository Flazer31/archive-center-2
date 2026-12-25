package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/secret"
	"archivecenter2/goservice/internal/store"
)

func TestEndpointOriginComparison(t *testing.T) {
	for _, tc := range []struct {
		old, next string
		changed   bool
	}{
		{"", " HTTPS://API.OPENAI.COM:443/other ", false},
		{"https://api.openai.com/v1", "https://proxy.example/v1", true},
		{"https://api.openai.com/v1", "https://api.openai.com:444/v1", true},
		{"https://api.openai.com/v1", "http://api.openai.com/v1", true},
		{" invalid %zz ", "invalid %zz", false},
		{"invalid %zz", "invalid %yy", true},
	} {
		if got := chatEndpointOriginChanged("openai", tc.old, tc.next); got != tc.changed {
			t.Errorf("%q -> %q: changed = %v; want %v", tc.old, tc.next, got, tc.changed)
		}
	}
}

func TestVoyageEnvKeyUsesOnlyOfficialOrigin(t *testing.T) {
	m := &models{envKey: "pa-env-fixture"}
	for _, tc := range []struct {
		url, key, source string
	}{
		{"", "", "env"},
		{"HTTPS://API.VOYAGEAI.COM:443/other", "", "env"},
		{"https://api.voyageai.com:444/v1", "", "none"},
		{"http://api.voyageai.com/v1", "", "none"},
		{"https://proxy.invalid/v1", "", "none"},
		{"https://proxy.invalid/v1", "saved-fixture-key", "saved"},
	} {
		s := store.ModelSettings{EmbedProvider: "voyageai", EmbedURL: tc.url, EmbedKey: tc.key}
		m.apply(s, false)
		cfg, source := m.embedding(s)
		wantKey := tc.key
		if tc.source == "env" {
			wantKey = m.envKey
		}
		if source != tc.source || cfg.Key != wantKey || (m.query() != nil) != (wantKey != "") {
			t.Errorf("Voyage endpoint %q: key source %q, want %q, embedder configured: %v", tc.url, source, tc.source, m.query() != nil)
		}
	}
}

func TestSettingsDropSavedKeysWhenOriginsChange(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	m := &models{db: db, box: box, envKey: "pa-env-fixture"}
	saved, err := db.ModelSettings(box)
	if err != nil {
		t.Fatal(err)
	}
	m.apply(saved, false)
	for _, tc := range []struct {
		name, group, view, provider, defaultURL string
		handler                                 http.HandlerFunc
	}{
		{"models", "critic", "critic", "openai", "https://api.openai.com/v1", m.handler()},
		{"models", "embedding", "embedding", "openai", "https://api.openai.com/v1", m.handler()},
		{"models", "embedding", "embedding", "voyageai", "https://api.voyageai.com/v1", m.handler()},
		{"decision", "", "", "typesafe", "https://api.typesafe.ai", decisionHandler(db, box, m)},
		{"preprocess", "ai", "ai", "openai", "https://api.openai.com/v1", preprocessHandler(m)},
		{"narrative", "ai", "ai", "openai", "https://api.openai.com/v1", narrativeHandler(m)},
	} {
		t.Run(tc.name+"/"+tc.group+"/"+tc.provider, func(t *testing.T) {
			save := func(endpoint, key string, wantKey bool) {
				t.Helper()
				fields := map[string]any{"provider": tc.provider, "model": "test", "url": endpoint, "key": key}
				var req any = fields
				if tc.group != "" {
					req = map[string]any{tc.group: fields}
					if tc.group == "ai" {
						req.(map[string]any)["ai_own"] = true
					}
				}
				body, err := json.Marshal(req)
				if err != nil {
					t.Fatal(err)
				}
				w := httptest.NewRecorder()
				tc.handler(w, httptest.NewRequest(http.MethodPost, "/settings/"+tc.name, strings.NewReader(string(body))))
				var view map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || w.Code != http.StatusOK {
					t.Fatalf("settings save: %d %s", w.Code, w.Body)
				}
				if tc.view != "" {
					view, _ = view[tc.view].(map[string]any)
				}
				if view["key_set"] != wantKey {
					t.Fatalf("key_set = %v, want %v", view["key_set"], wantKey)
				}
			}
			save("", "saved-fixture-key", true)
			save(tc.defaultURL, "", true)
			save("https://new-origin.invalid/v1", "  ", false)
			if tc.provider == "voyageai" {
				s, err := db.ModelSettings(box)
				if err != nil {
					t.Fatal(err)
				}
				cfg, source := m.embedding(s)
				if s.EmbedKey != "" || cfg.Key != "" || source != "none" || m.query() != nil {
					t.Fatal("custom Voyage origin retained a key or enabled an embedder")
				}
			}
			save("https://another-origin.invalid/v1", "replacement-fixture-key", true)
		})
	}
}

func modelsDB(t *testing.T) *store.DB {
	t.Helper()
	base := os.Getenv("AC2_TEST_MARIADB_DSN")
	if base == "" {
		t.Skip("AC2_TEST_MARIADB_DSN not set")
	}
	boot, _ := sql.Open("mysql", base)
	boot.Exec("DROP DATABASE IF EXISTS ac2_test_models")
	if _, err := boot.Exec("CREATE DATABASE ac2_test_models CHARACTER SET utf8mb4 COLLATE utf8mb4_bin"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { boot.Exec("DROP DATABASE ac2_test_models"); boot.Close() })
	db, err := store.Open(base + "ac2_test_models?parseTime=true")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestApplyLegacyEmbeddingProvenance(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	const model = "text-embedding-3-small"
	hash := store.TextHash("legacy proxy document")
	if err := db.SaveEmbeddings("openai:"+model, []string{hash}, [][]float32{{1, 2, 3}}); err != nil {
		t.Fatal(err)
	}
	// A migrated database whose source endpoint was the 1.11 proxy.
	raw, err := sql.Open("mysql", os.Getenv("AC2_TEST_MARIADB_DSN")+"ac2_test_models")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`INSERT INTO settings(name,value) VALUES ('legacy_embed_provenance',?)`, `{"has_settings":true,"provider":"openai","url":"https://proxy.example/v1","model":"text-embedding-3-small","deployment_id":""}`); err != nil {
		t.Fatal(err)
	}
	m := &models{db: db, box: box}
	settings := store.ModelSettings{EmbedProvider: "openai", EmbedModel: model, EmbedURL: "https://api.openai.com/v1", EmbedKey: "synthetic"}
	if err := db.SetModelSettings(box, settings); err != nil {
		t.Fatal(err)
	}
	m.apply(settings, true)
	if e := m.query(); e == nil || !e.CanonicalLegacyEligible() {
		t.Fatal("official embedding configuration was not applied")
	} else if have, err := db.HaveEmbeddings(e.SpaceKey(), []string{hash}); err != nil || have[hash] {
		t.Fatalf("proxy vector promoted: %v %v", have, err)
	}
	if have, err := db.HaveEmbeddings("openai:"+model, []string{hash}); err != nil || !have[hash] {
		t.Fatalf("proxy vector removed: %v %v", have, err)
	}
}

func callModels(t *testing.T, h http.HandlerFunc, method, body string) (int, map[string]any, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, "/settings/models", strings.NewReader(body)))
	var v map[string]any
	json.Unmarshal(rec.Body.Bytes(), &v)
	return rec.Code, v, rec.Body.String()
}

// The settings screen saves the critic and the embedding: what a provider
// lacks is refused with its code, a key is stored sealed and shown only by
// its end, the worker and delivery take the new connections at once, and a
// restart reads them back. Saving calls no provider.
func TestModelSettingsEndpoint(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	w := generate.NewWorker(db, nil, "", time.Minute)
	m := &models{db: db, box: box, worker: w, flagEmbed: "voyage-context-4", flagRetries: 3}
	saved, err := db.ModelSettings(box)
	if err != nil {
		t.Fatal(err)
	}
	m.apply(saved, false)
	h := m.handler()

	code, v, _ := callModels(t, h, "GET", "")
	critic := v["critic"].(map[string]any)
	if code != 200 || critic["source"] != "none" || critic["key_set"] != false || critic["retries"].(float64) != 3 || critic["known_chars"].(float64) != store.DefaultKnownChars || len(v["providers"].([]any)) != 14 {
		t.Fatalf("first view %d %v", code, v)
	}
	if m.query() != nil {
		t.Fatalf("query vectors without a key")
	}

	for _, c := range []struct{ body, code string }{
		{`{"critic":{"provider":"openai","model":"gpt-5"}}`, "key_required"},
		{`{"critic":{"provider":"custom","model":"m"}}`, "url_required"},
		{`{"critic":{"provider":"nope","model":"m"}}`, "unknown_provider"},
		{`{"critic":{"provider":"openai","model":"gpt-5","key":"sk-x","reasoning":"max"}}`, "bad_reasoning"},
		{`{"critic":{"provider":"ollama","model":"m","retries":11}}`, "bad_retries"},
		{`{"critic":{"provider":"ollama","model":"m","known_chars":-1}}`, "bad_known_chars"},
		{`{"embedding":{"provider":"nope","model":"m"}}`, "unknown_provider"},
		{`{"embedding":{"provider":"custom","model":"m"}}`, "url_required"},
		{`{"critic":`, "bad_request"},
	} {
		code, v, raw := callModels(t, h, "POST", c.body)
		if code != 400 || v["code"] != c.code {
			t.Fatalf("%s: %d %s", c.body, code, raw)
		}
	}
	if s, _ := db.ModelSettings(box); s.Provider != "" || s.Key != "" {
		t.Fatalf("a refused setting was stored: %+v", s)
	}

	const key = "sk-live-0123456789wxyz"
	code, v, raw := callModels(t, h, "POST", `{"critic":{"provider":"openai","model":"gpt-5","reasoning":"high","retries":5,"known_chars":50000,"key":"`+key+`"},"embedding":{"provider":"voyageai","model":"voyage-4-large","key":"pa-embed-5678abcd"}}`)
	if code != 200 || strings.Contains(raw, key) || strings.Contains(raw, "pa-embed-5678abcd") {
		t.Fatalf("save answer %d %s", code, raw)
	}
	critic = v["critic"].(map[string]any)
	emb := v["embedding"].(map[string]any)
	if critic["source"] != "saved" || critic["key_last4"] != "wxyz" || critic["retries"].(float64) != 5 || critic["known_chars"].(float64) != 50000 || critic["problem"] != "" || emb["key_last4"] != "abcd" || emb["model"] != "voyage-4-large" {
		t.Fatalf("saved view %v", v)
	}
	var stored string
	if err := dbSQL(t, db).QueryRow(`SELECT value FROM settings WHERE name='critic_key'`).Scan(&stored); err != nil || strings.Contains(stored, "0123456789") || !strings.HasPrefix(stored, "v1:") {
		t.Fatalf("key not sealed in the database: %q %v", stored, err)
	}
	if q := m.query(); q == nil || q.VectorModel() != "voyage-4-large" || m.vectors != signature("voyageai|", "voyage-4-large", "pa-embed-5678abcd") {
		t.Fatalf("delivery query provider %+v", q)
	}
	if d := w.Diagnostics(); d["generation_retries"] != 5 || d["generation_known_max"] != 50000 {
		t.Fatalf("worker retries %v reading ceiling %v", d["generation_retries"], d["generation_known_max"])
	}

	// a change without a key keeps the stored one
	if code, v, _ := callModels(t, h, "POST", `{"critic":{"provider":"openai","model":"gpt-5-mini","reasoning":"low","retries":5}}`); code != 200 || v["critic"].(map[string]any)["key_last4"] != "wxyz" || v["critic"].(map[string]any)["known_chars"].(float64) != 50000 {
		t.Fatalf("key or reading ceiling lost on a change: %d %v", code, v)
	}
	// a restart reads the saved settings back
	m2 := &models{db: db, box: box, worker: generate.NewWorker(db, nil, "", time.Minute), flagEmbed: "voyage-context-4"}
	s2, err := db.ModelSettings(box)
	if err != nil {
		t.Fatal(err)
	}
	m2.apply(s2, false)
	if c := m2.view()["critic"].(map[string]any); c["model"] != "gpt-5-mini" || c["key_last4"] != "wxyz" || c["reasoning"] != "low" {
		t.Fatalf("after restart %v", c)
	}
	// generation off, key cleared
	if code, v, _ := callModels(t, h, "POST", `{"critic":{"provider":"","clear_key":true}}`); code != 200 || v["critic"].(map[string]any)["source"] != "off" || v["critic"].(map[string]any)["key_set"] != false {
		t.Fatalf("turn off: %d %v", code, v)
	}
}

// Until a critic is saved, the -gen-* flags serve; a saved one takes over.
func TestModelSettingsFlagsUntilSaved(t *testing.T) {
	db := modelsDB(t)
	box, _ := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	w := generate.NewWorker(db, nil, "", time.Minute)
	m := &models{db: db, box: box, worker: w, flagRetries: 2, flagCritic: provider.Config{Provider: "ollama", Model: "flag-model", URL: "http://127.0.0.1:11434"}}
	m.apply(store.ModelSettings{Retries: store.DefaultRetries}, false)
	if c := m.view()["critic"].(map[string]any); c["source"] != "flags" || c["model"] != "flag-model" {
		t.Fatalf("flags view %v", c)
	}
	if d := w.Diagnostics(); d["generation_retries"] != 2 {
		t.Fatalf("flag retries %v", d["generation_retries"])
	}
	if code, v, _ := callModels(t, m.handler(), "POST", `{"critic":{"provider":"ollama","model":"saved-model","retries":4}}`); code != 200 || v["critic"].(map[string]any)["source"] != "saved" || v["critic"].(map[string]any)["model"] != "saved-model" {
		t.Fatalf("saved over flags: %d %v", code, v)
	}
}

// dbSQL opens the test database directly, to look at what is stored.
func dbSQL(t *testing.T, _ *store.DB) *sql.DB {
	t.Helper()
	c, err := sql.Open("mysql", os.Getenv("AC2_TEST_MARIADB_DSN")+"ac2_test_models")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// Saving another critic (provider, model or key) gives the jobs left
// without an answer their calls again; a start with the saved critic, or
// saving the same one again, does not. A start with generation off, then a
// critic saved, is another critic too.
func TestSavingAnotherCriticRearmsFailedJobs(t *testing.T) {
	db := modelsDB(t)
	box, _ := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	raw := dbSQL(t, db)
	attempts := func() int {
		var n int
		if err := raw.QueryRow(`SELECT attempts FROM gen_jobs WHERE source_key='rearm'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	settled := func(want int) bool { // the worker rearms between chats
		for i := 0; i < 50; i++ {
			if attempts() == want {
				time.Sleep(100 * time.Millisecond)
				return attempts() == want
			}
			time.Sleep(20 * time.Millisecond)
		}
		return false
	}
	fail := func() {
		if _, err := raw.Exec(`UPDATE gen_jobs SET attempts=4 WHERE source_key='rearm'`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO gen_jobs (session_key, turn_id, source_key, source, state, attempts, created_at) VALUES ('chat:X', 1, 'rearm', '{}', 'failed', 4, NOW())`); err != nil {
		t.Fatal(err)
	}
	start := func(s store.ModelSettings) (*models, func()) {
		if err := db.SetModelSettings(box, s); err != nil {
			t.Fatal(err)
		}
		w := generate.NewWorker(db, nil, "", time.Minute)
		m := &models{db: db, box: box, worker: w}
		loaded, _ := db.ModelSettings(box)
		m.apply(loaded, false)
		ctx, cancel := context.WithCancel(context.Background())
		go w.Run(ctx)
		return m, cancel
	}
	m, stop := start(store.ModelSettings{CriticSet: true, Provider: "ollama", Model: "a", Retries: 3})
	if c := m.view()["critic"].(map[string]any); c["model"] != "a" || c["source"] != "saved" {
		t.Fatalf("saved critic not loaded at start %v", c)
	}
	if !settled(4) {
		t.Fatalf("a start rearmed the job")
	}
	h := m.handler()
	if code, _, raw := callModels(t, h, "POST", `{"critic":{"provider":"ollama","model":"a","retries":3}}`); code != 200 || !settled(4) {
		t.Fatalf("saving the same critic rearmed: %d %s attempts %d", code, raw, attempts())
	}
	if code, _, raw := callModels(t, h, "POST", `{"critic":{"provider":"ollama","model":"a","reasoning":"low","retries":3}}`); code != 200 || !settled(4) {
		t.Fatalf("a reasoning change rearmed: %d %s attempts %d", code, raw, attempts())
	}
	if code, _, raw := callModels(t, h, "POST", `{"critic":{"provider":"ollama","model":"b","retries":3}}`); code != 200 || !settled(0) {
		t.Fatalf("another critic did not rearm: %d %s attempts %d", code, raw, attempts())
	}
	stop()
	// generation off at the start, then a critic saved
	fail()
	m, stop = start(store.ModelSettings{CriticSet: true, Retries: 3})
	defer stop()
	if code, _, raw := callModels(t, m.handler(), "POST", `{"critic":{"provider":"ollama","model":"c","retries":3}}`); code != 200 || !settled(0) {
		t.Fatalf("a critic saved after an off start did not rearm: %d %s attempts %d", code, raw, attempts())
	}
}

// A key belongs to its provider: switching provider without a new key does
// not carry the old provider's key to the new address.
func TestProviderSwitchDropsTheOldKey(t *testing.T) {
	db := modelsDB(t)
	box, _ := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	m := &models{db: db, box: box, worker: generate.NewWorker(db, nil, "", time.Minute)}
	m.apply(store.ModelSettings{Retries: store.DefaultRetries}, false)
	h := m.handler()
	if code, _, raw := callModels(t, h, "POST", `{"critic":{"provider":"openai","model":"gpt-5","key":"sk-openai-1234"}}`); code != 200 {
		t.Fatal(raw)
	}
	code, v, raw := callModels(t, h, "POST", `{"critic":{"provider":"custom","model":"m","url":"http://127.0.0.1:9/v1"}}`)
	if code != 200 || v["critic"].(map[string]any)["key_set"] != false {
		t.Fatalf("switch kept the key: %d %s", code, raw)
	}
	if s, _ := db.ModelSettings(box); s.Key != "" {
		t.Fatalf("stored key after the switch")
	}
	// a provider that needs one asks for its own
	if code, v, _ := callModels(t, h, "POST", `{"critic":{"provider":"claude","model":"c"}}`); code != 400 || v["code"] != "key_required" {
		t.Fatalf("claude without its key: %d %v", code, v)
	}
}

// "사용 안 함" saved on the screen stays off even with -gen-* flags, and a
// restart reads it back; the flags' retry count is what the screen shows
// while they serve.
func TestSavedOffOverridesFlags(t *testing.T) {
	db := modelsDB(t)
	box, _ := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	flag := provider.Config{Provider: "ollama", Model: "flag-model", URL: "http://127.0.0.1:11434"}
	w := generate.NewWorker(db, nil, "", time.Minute)
	m := &models{db: db, box: box, worker: w, flagCritic: flag, flagRetries: 2}
	s, _ := db.ModelSettings(box)
	m.apply(s, false)
	if c := m.view()["critic"].(map[string]any); c["source"] != "flags" || c["retries"] != 2 {
		t.Fatalf("flags view %v", c)
	}
	// saving only the embedding leaves the flags serving
	if code, v, _ := callModels(t, m.handler(), "POST", `{"embedding":{"model":"voyage-4-large"}}`); code != 200 || v["critic"].(map[string]any)["source"] != "flags" {
		t.Fatalf("embedding save: %v", v)
	}
	if code, v, _ := callModels(t, m.handler(), "POST", `{"critic":{"provider":""}}`); code != 200 || v["critic"].(map[string]any)["source"] != "off" || v["critic"].(map[string]any)["provider"] != "" {
		t.Fatalf("off: %d %v", code, v)
	}
	m2 := &models{db: db, box: box, worker: generate.NewWorker(db, nil, "", time.Minute), flagCritic: flag, flagRetries: 2}
	s2, _ := db.ModelSettings(box)
	m2.apply(s2, false)
	if c := m2.view()["critic"].(map[string]any); c["source"] != "off" {
		t.Fatalf("after restart %v", c)
	}
}

// Saves at the same time are one after another: what is stored is what is
// in use.
func TestConcurrentSavesEndAlike(t *testing.T) {
	db := modelsDB(t)
	box, _ := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	m := &models{db: db, box: box, worker: generate.NewWorker(db, nil, "", time.Minute)}
	m.apply(store.ModelSettings{Retries: store.DefaultRetries}, false)
	h := m.handler()
	done := make(chan struct{})
	for i := 0; i < 20; i++ {
		body := fmt.Sprintf(`{"critic":{"provider":"ollama","model":"m%d","retries":3}}`, i)
		if i%2 == 1 {
			body = fmt.Sprintf(`{"embedding":{"model":"voyage-4-large","key":"pa-key-%04d"}}`, i)
		}
		go func() { callModels(t, h, "POST", body); done <- struct{}{} }()
	}
	for i := 0; i < 20; i++ {
		<-done
	}
	stored, _ := db.ModelSettings(box)
	m.mu.RLock()
	inUse := m.saved
	m.mu.RUnlock()
	if stored != inUse || stored.Model == "" || stored.EmbedKey == "" {
		t.Fatalf("stored %+v in use %+v", stored, inUse)
	}
}

// A new embedding connection (a key set, another key or model) sends every
// stored chat to have its missing vectors filled; a save that keeps it does
// not.
func TestEmbeddingChangeFillsMissingVectors(t *testing.T) {
	db := modelsDB(t)
	box, _ := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	pipe := pipeline.New(db)
	ev := `{"boot_id":"b","seq":1,"hook":"load","stored_chat":{"chat_id":"V","rows":[{"i":0,"role":"user","chat_id":"u1","data":{"text":"하나"}}]}}`
	if _, err := pipe.Process([]observe.Record{{Event: json.RawMessage(ev)}}); err != nil {
		t.Fatal(err)
	}
	w := generate.NewWorker(db, nil, "", time.Minute)
	w.Index = func(context.Context, []int64) error { return nil }
	m := &models{db: db, box: box, worker: w, flagEmbed: "voyage-context-4"}
	m.apply(store.ModelSettings{Retries: store.DefaultRetries}, false)
	queued := func() int { return w.Diagnostics()["index_backlog_chats"].(int) }
	h := m.handler()
	if callModels(t, h, "POST", `{"critic":{"provider":"ollama","model":"a"}}`); queued() != 0 {
		t.Fatalf("a critic save without an embedding queued %d", queued())
	}
	if code, _, raw := callModels(t, h, "POST", `{"embedding":{"key":"pa-first-1234"}}`); code != 200 || queued() != 1 {
		t.Fatalf("a key set queued %d: %s", queued(), raw)
	}
}

// The embedding connection follows AC1's providers: another provider
// starts without the last one's key, a provider with no key needed is
// ready without one, VOYAGE_API_KEY serves Voyage only, and the status
// names the vectors in use.
func TestEmbeddingProviderSettings(t *testing.T) {
	db := modelsDB(t)
	box, _ := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	w := generate.NewWorker(db, nil, "", time.Minute)
	m := &models{db: db, box: box, worker: w, flagEmbed: "voyage-context-4", envKey: "pa-env-0000"}
	m.apply(store.ModelSettings{Retries: store.DefaultRetries}, false)
	h := m.handler()
	emb := func(v map[string]any) map[string]any { return v["embedding"].(map[string]any) }

	// before a save: Voyage with the flag's model and the environment key
	_, v, _ := callModels(t, h, "GET", "")
	if e := emb(v); e["provider"] != "voyageai" || e["model"] != "voyage-context-4" || e["key_source"] != "env" || e["ready"] != true || len(v["embed_providers"].([]any)) != 7 {
		t.Fatalf("first view %v", e)
	}
	// OpenAI without a key: saved, not ready, and the environment key is not used
	code, v, raw := callModels(t, h, "POST", `{"embedding":{"provider":"openai","model":""}}`)
	if e := emb(v); code != 200 || e["model"] != "text-embedding-3-small" || e["key_set"] != false || e["ready"] != false || m.query() != nil {
		t.Fatalf("openai without a key %d %s", code, raw)
	}
	code, v, raw = callModels(t, h, "POST", `{"embedding":{"provider":"openai","model":"text-embedding-3-large","key":"sk-emb-1111"}}`)
	if e := emb(v); code != 200 || e["key_last4"] != "1111" || e["vector_model"] != "openai:text-embedding-3-large" || m.query() == nil {
		t.Fatalf("openai %d %s", code, raw)
	}
	// Ollama: the OpenAI key is dropped, and no key is needed
	code, v, raw = callModels(t, h, "POST", `{"embedding":{"provider":"ollama","model":"nomic-embed-text"}}`)
	if e := emb(v); code != 200 || e["key_set"] != false || e["ready"] != true || e["vector_model"] != "ollama:nomic-embed-text" {
		t.Fatalf("ollama %d %s", code, raw)
	}
	if s, _ := db.ModelSettings(box); s.EmbedKey != "" || s.EmbedProvider != "ollama" {
		t.Fatalf("stored %+v", s)
	}
	st := newStatus(db, m, w)
	if e := st.view("")["embedding"].(map[string]any); e["model"] != "ollama:nomic-embed-text" || e["state"] != "unknown" {
		t.Fatalf("status %v", e)
	}
	// back to Voyage without a key of its own: the environment key serves
	code, v, raw = callModels(t, h, "POST", `{"embedding":{"provider":"voyageai","model":"voyage-4-large"}}`)
	if e := emb(v); code != 200 || e["key_source"] != "env" || e["vector_model"] != "voyage-4-large" {
		t.Fatalf("voyage %d %s", code, raw)
	}
}

func TestEmbeddingSpaceSettingsReindexAndMirror(t *testing.T) {
	db := modelsDB(t)
	box, _ := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	m := &models{db: db, box: box}
	m.apply(store.ModelSettings{Retries: store.DefaultRetries}, false)
	h := m.handler()
	save := func(url, deployment string) map[string]any {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"embedding": map[string]any{"provider": "custom", "model": "same", "url": url, "deployment_id": deployment}})
		code, v, raw := callModels(t, h, "POST", string(body))
		if code != 200 {
			t.Fatal(raw)
		}
		return v["embedding"].(map[string]any)
	}
	before := save("https://one.example/v1", "same-deployment")
	space := before["space_namespace"].(string)
	raw := dbSQL(t, db)
	hash := store.TextHash("document")
	res, err := raw.Exec(`INSERT INTO memories(session_key,job_id,kind,body,q,detail) VALUES('chat:spaces',1,'fact','document','','{}')`)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	docID := fmt.Sprintf("M%d", id)
	if err := db.SetSpaceDocHashes(space, map[string]string{docID: hash}, map[string]int64{docID: 1}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveEmbeddings(space, []string{hash}, [][]float32{{1, 0}}); err != nil {
		t.Fatal(err)
	}
	mirror := save("https://mirror.example/v1", "same-deployment")
	if mirror["space_namespace"] != space || mirror["space_key"] == "" || mirror["dimension"] != float64(2) || mirror["reindex_state"] != "ready" {
		t.Fatalf("mirror %+v", mirror)
	}
	other := save("https://mirror.example/v1", "another-deployment")
	if other["space_namespace"] == space || other["reindex_state"] != "reindex_required" || other["vectors_waiting"] != float64(1) {
		t.Fatalf("space change %+v", other)
	}
	stored, err := db.ModelSettings(box)
	if err != nil || stored.EmbedDeployment != "another-deployment" {
		t.Fatalf("deployment persistence %q %v", stored.EmbedDeployment, err)
	}
}

func TestModelSettingsRequestConcurrencyValidation(t *testing.T) {
	m := &models{}
	if code, v, _ := callModels(t, m.handler(), "GET", ""); code != 200 || v["request_concurrency"] != "auto" {
		t.Fatalf("default: %d %v", code, v)
	}
	for _, body := range []string{`{"request_concurrency":"bad"}`, `{"request_concurrency":"SERIAL"}`, `{"request_concurrency":12}`} {
		if code, _, raw := callModels(t, m.handler(), "POST", body); code != 400 {
			t.Fatalf("%s: %d %s", body, code, raw)
		}
	}
}

func TestModelSettingsRequestConcurrencyRoundTrip(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	m := &models{db: db, box: box}
	initial, err := db.ModelSettings(box)
	if err != nil {
		t.Fatal(err)
	}
	m.apply(initial, false)
	if initial.RequestConcurrency != "auto" {
		t.Fatalf("initial %q", initial.RequestConcurrency)
	}
	for _, mode := range []string{"serial", "parallel", "auto", ""} {
		want := mode
		if want == "" {
			want = "auto"
		}
		body := fmt.Sprintf(`{"request_concurrency":%q}`, mode)
		if code, v, raw := callModels(t, m.handler(), "POST", body); code != 200 || v["request_concurrency"] != want {
			t.Fatalf("POST: %d %s", code, raw)
		}
		loaded, err := db.ModelSettings(box)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.RequestConcurrency != want {
			t.Fatalf("stored: %q", loaded.RequestConcurrency)
		}
		restarted := &models{db: db, box: box}
		restarted.apply(loaded, false)
		if code, v, _ := callModels(t, restarted.handler(), "GET", ""); code != 200 || v["request_concurrency"] != want {
			t.Fatalf("GET: %d %v", code, v)
		}
		if code, v, raw := callModels(t, m.handler(), "POST", `{}`); code != 200 || v["request_concurrency"] != want {
			t.Fatalf("omitted: %d %s", code, raw)
		}
	}
	if code, _, _ := callModels(t, m.handler(), "POST", `{"request_concurrency":"bad"}`); code != 400 {
		t.Fatal(code)
	}
	loaded, err := db.ModelSettings(box)
	if err != nil || loaded.RequestConcurrency != "auto" {
		t.Fatalf("invalid mutated settings: %q %v", loaded.RequestConcurrency, err)
	}
}

// gateSlots counts the free slots of an idle gate by taking them all.
func gateSlots(t *testing.T, g *provider.LLMGate) int {
	t.Helper()
	var releases []func()
	defer func() {
		for _, release := range releases {
			release()
		}
	}()
	for len(releases) < 32 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		release, err := g.Acquire(ctx, provider.PriorityBackground)
		cancel()
		if err != nil {
			break
		}
		releases = append(releases, release)
	}
	return len(releases)
}

func TestEmbeddingGateFollowsSettings(t *testing.T) {
	m := &models{worker: generate.NewWorker(nil, nil, "", time.Minute)}
	gate, cloud := m.embeddingGate(), m.criticGate()
	for _, tc := range []struct {
		mode, provider, url, model string
		want                       int
	}{
		{"auto", "neuralwatt", "", "nw-embed", provider.DefaultCloudEmbedConcurrency},
		{"auto", "ollama", "", "nomic-embed-text", 1},
		{"parallel", "neuralwatt", "", "nw-embed", provider.DefaultCloudEmbedConcurrency},
		{"serial", "neuralwatt", "", "nw-embed", 1},
		{"parallel", "ollama", "", "nomic-embed-text", provider.DefaultCloudEmbedConcurrency},
		{"auto", "custom", "http://192.168.1.2/v1", "embed", 1},
		{"auto", "custom", "https://embed.example/v1", "embed", provider.DefaultCloudEmbedConcurrency},
	} {
		m.apply(store.ModelSettings{RequestConcurrency: tc.mode, EmbedProvider: tc.provider, EmbedURL: tc.url, EmbedModel: tc.model, EmbedKey: "synthetic"}, false)
		if m.query() == nil || m.indexer() == nil {
			t.Fatalf("%+v: no embedding connection", tc)
		}
		if m.embeddingGate() != gate || m.criticGate() != cloud {
			t.Fatalf("%+v: a gate was replaced on apply", tc)
		}
		if got := gateSlots(t, gate); got != tc.want {
			t.Fatalf("%+v: %d slots", tc, got)
		}
		if got := gateSlots(t, cloud); got != provider.DefaultCloudChatConcurrency {
			t.Fatalf("%+v: %d cloud critic slots", tc, got)
		}
	}
	m.apply(store.ModelSettings{EmbedProvider: "openai"}, false)
	if m.query() != nil || m.indexer() != nil {
		t.Fatal("an embedding connection without a key")
	}
}

// Delivery's query goes before the next text the indexer has waiting.
func TestQueryPreemptsIndexer(t *testing.T) {
	arrived, answer := make(chan string), make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input string `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		select {
		case arrived <- body.Input:
		case <-r.Context().Done():
			return
		}
		select {
		case <-answer:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, `{"data":[{"embedding":[1,0]}]}`)
	}))
	defer s.Close()
	m := &models{}
	m.apply(store.ModelSettings{RequestConcurrency: "serial", EmbedProvider: "neuralwatt", EmbedURL: s.URL + "/v1", EmbedModel: "nw-embed", EmbedKey: "synthetic"}, false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	next := func(want string) {
		t.Helper()
		select {
		case got := <-arrived:
			if got != want {
				t.Fatalf("request %q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("no request for %q", want)
		}
	}
	done := make(chan error, 2)
	go func() {
		_, err := m.indexer().Embed(ctx, []string{"doc1", "doc2", "doc3"}, "document")
		done <- err
	}()
	next("doc1")
	go func() {
		_, err := m.query().Embed(ctx, []string{"query"}, "query")
		done <- err
	}()
	time.Sleep(100 * time.Millisecond) // the query waits for the slot in use
	answer <- struct{}{}
	for _, want := range []string{"query", "doc2", "doc3"} {
		next(want)
		answer <- struct{}{}
	}
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

// A lane count of the user's own sets the gate, whatever the request
// concurrency; automatic follows it. The gates stay the same ones.
func TestLanesFollowSettings(t *testing.T) {
	m := &models{worker: generate.NewWorker(nil, nil, "", time.Minute)}
	critic, embed, serial := m.criticGate(), m.embeddingGate(), m.llmGate()
	const local, cloud = "http://127.0.0.1:11434", "https://api.neuralwatt.com/v1"
	for _, tc := range []struct {
		name                     string
		provider, url, mode      string
		criticLanes, embedLanes  int
		criticShown, criticSlots int // slots 0: the critic does not use this gate
		embedProvider            string
		embedSlots               int
	}{
		{"local critic with two lanes", "ollama", local, "auto", 2, 0, 2, 2, "ollama", 1},
		{"cloud critic with eight lanes", "neuralwatt", cloud, "auto", 8, 1, 8, 8, "neuralwatt", 1},
		{"own numbers over serial", "neuralwatt", cloud, "serial", 3, 6, 3, 3, "neuralwatt", 6},
		{"automatic on a cloud", "neuralwatt", cloud, "auto", 0, 0, 4, 4, "neuralwatt", 4},
		{"automatic on a local endpoint", "ollama", local, "auto", 0, 0, 1, 1, "ollama", 1},
		{"the host relay has no lanes", provider.HostProviderID, "", "auto", 5, 0, 0, 0, "neuralwatt", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.apply(store.ModelSettings{
				CriticSet: true, Provider: tc.provider, URL: tc.url, Model: "otherAx", Key: "synthetic", RequestConcurrency: tc.mode, CriticConcurrency: tc.criticLanes,
				EmbedProvider: tc.embedProvider, EmbedModel: "embed", EmbedKey: "synthetic", EmbedConcurrency: tc.embedLanes,
			}, false)
			if m.criticGate() != critic || m.embeddingGate() != embed || m.llmGate() != serial {
				t.Fatal("a gate was replaced on apply")
			}
			if m.problem != "" {
				t.Fatalf("critic: %s", m.problem)
			}
			_, v, _ := callModels(t, m.handler(), "GET", "")
			c, e := v["critic"].(map[string]any), v["embedding"].(map[string]any)
			if c["concurrency"] != float64(tc.criticLanes) || c["effective_concurrency"] != float64(tc.criticShown) {
				t.Errorf("critic lanes shown: %v, in effect %v", c["concurrency"], c["effective_concurrency"])
			}
			if e["concurrency"] != float64(tc.embedLanes) || e["effective_concurrency"] != float64(tc.embedSlots) {
				t.Errorf("embedding lanes shown: %v, in effect %v", e["concurrency"], e["effective_concurrency"])
			}
			// the worker starts no more chats than the critic has lanes (0:
			// no bound, for the host relay only)
			if got := reflect.ValueOf(m.worker).Elem().FieldByName("maxRunners").Int(); got != int64(tc.criticShown) {
				t.Errorf("the worker runs %d chats at once, want %d", got, tc.criticShown)
			}
			if tc.criticSlots > 0 {
				if got := gateSlots(t, critic); got != tc.criticSlots {
					t.Errorf("%d critic slots, want %d", got, tc.criticSlots)
				}
			}
			if got := gateSlots(t, embed); got != tc.embedSlots {
				t.Errorf("%d embedding slots, want %d", got, tc.embedSlots)
			}
			if got := gateSlots(t, serial); got != 1 {
				t.Errorf("%d serialized slots, want 1", got)
			}
		})
	}
}

func TestModelSettingsLanesValidation(t *testing.T) {
	// refused before anything is stored (there is no database here)
	saved := store.ModelSettings{CriticConcurrency: 8, EmbedConcurrency: 6}
	m := &models{saved: saved}
	for _, lanes := range []string{"-1", "65", "1.5", `"4"`, "true", "[4]", "{}"} {
		for _, body := range []string{
			`{"critic":{"provider":"ollama","model":"a","concurrency":` + lanes + `}}`,
			`{"embedding":{"provider":"ollama","model":"e","concurrency":` + lanes + `}}`,
		} {
			if code, v, raw := callModels(t, m.handler(), "POST", body); code != 400 || v["code"] != "bad_concurrency_lanes" {
				t.Errorf("%s: %d %s", body, code, raw)
			}
		}
	}
	if !reflect.DeepEqual(m.saved, saved) {
		t.Fatalf("a refused count changed the settings: %+v", m.saved)
	}
}

func TestModelSettingsLanesRoundTrip(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	m := &models{db: db, box: box}
	initial, err := db.ModelSettings(box)
	if err != nil {
		t.Fatal(err)
	}
	m.apply(initial, false)
	const critic = `"provider":"ollama","url":"http://127.0.0.1:11434","model":"a","retries":3`
	const embedding = `"provider":"ollama","model":"e"`
	for _, tc := range []struct {
		name, body            string
		critic, embed         int
		criticShown, embShown int
	}{
		{"own numbers", `{"critic":{` + critic + `,"concurrency":2},"embedding":{` + embedding + `,"concurrency":6}}`, 2, 6, 2, 6},
		{"left out", `{"critic":{` + critic + `},"embedding":{` + embedding + `}}`, 2, 6, 2, 6},
		{"null", `{"critic":{` + critic + `,"concurrency":null},"embedding":{` + embedding + `,"concurrency":null}}`, 2, 6, 2, 6},
		{"another setting", `{"request_concurrency":"parallel"}`, 2, 6, 2, 6},
		{"the most", `{"embedding":{` + embedding + `,"concurrency":64}}`, 2, 64, 2, 64},
		{"automatic again", `{"request_concurrency":"auto","critic":{` + critic + `,"concurrency":0},"embedding":{` + embedding + `,"concurrency":0}}`, 0, 0, 1, 1},
	} {
		if code, _, raw := callModels(t, m.handler(), "POST", tc.body); code != 200 {
			t.Fatalf("%s: %d %s", tc.name, code, raw)
		}
		loaded, err := db.ModelSettings(box)
		if err != nil || loaded.CriticConcurrency != tc.critic || loaded.EmbedConcurrency != tc.embed {
			t.Fatalf("%s: stored %d and %d: %v", tc.name, loaded.CriticConcurrency, loaded.EmbedConcurrency, err)
		}
		restarted := &models{db: db, box: box}
		restarted.apply(loaded, false)
		for _, x := range []*models{m, restarted} {
			_, v, _ := callModels(t, x.handler(), "GET", "")
			c, e := v["critic"].(map[string]any), v["embedding"].(map[string]any)
			if c["concurrency"] != float64(tc.critic) || e["concurrency"] != float64(tc.embed) || c["effective_concurrency"] != float64(tc.criticShown) || e["effective_concurrency"] != float64(tc.embShown) {
				t.Fatalf("%s: shown critic %v (%v), embedding %v (%v)", tc.name, c["concurrency"], c["effective_concurrency"], e["concurrency"], e["effective_concurrency"])
			}
		}
	}
	if code, v, _ := callModels(t, m.handler(), "POST", `{"critic":{`+critic+`,"concurrency":65}}`); code != 400 || v["code"] != "bad_concurrency_lanes" {
		t.Fatalf("too many lanes: %d %v", code, v)
	}
	if loaded, err := db.ModelSettings(box); err != nil || loaded.CriticConcurrency != 0 {
		t.Fatalf("a refused count was stored: %d %v", loaded.CriticConcurrency, err)
	}
}

// laneProbe is a chat and a decision model whose calls tell when they start
// and stay in flight until they are let go.
type laneProbe struct {
	t        *testing.T
	ctx      context.Context
	started  chan string
	finish   chan struct{}
	returned chan error
	mu       sync.Mutex
	active   int
	peak     int
}

func newLaneProbe(t *testing.T) *laneProbe {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return &laneProbe{t: t, ctx: ctx, started: make(chan string, 64), finish: make(chan struct{}), returned: make(chan error, 64)}
}

func (p *laneProbe) hold(ctx context.Context, name string) error {
	p.mu.Lock()
	p.active++
	p.peak = max(p.peak, p.active)
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.active--
		p.mu.Unlock()
	}()
	p.started <- name
	select {
	case <-p.finish:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *laneProbe) Chat(ctx context.Context, prompt string) (provider.Result, error) {
	return provider.Result{}, p.hold(ctx, prompt)
}

type laneDecision struct {
	*laneProbe
	endpoint string
}

func (d laneDecision) Ask(ctx context.Context, state string, _ []provider.Question) (provider.Answers, error) {
	return provider.Answers{}, d.hold(ctx, state)
}
func (d laneDecision) Model() string { return "clef" }
func (d laneDecision) Connection() (string, string, string) {
	return "ollama", d.endpoint, "clef"
}

// background calls as the worker does (TestWorkerWaitsForCriticGate shows the
// worker itself is on this gate).
func (p *laneProbe) background(m *models, name string) {
	p.chat(provider.WrapChat(p, m.criticGate(), provider.PriorityBackground), name)
}

func (p *laneProbe) chat(c provider.Chatter, name string) {
	go func() { _, err := c.Chat(p.ctx, name); p.returned <- err }()
}

func (p *laneProbe) decide(d provider.DecisionClient, name string) {
	go func() { _, err := d.Ask(p.ctx, name, nil); p.returned <- err }()
}

func (p *laneProbe) next(want string) {
	p.t.Helper()
	select {
	case got := <-p.started:
		if want != "" && got != want {
			p.t.Fatalf("%q started, want %q", got, want)
		}
	case <-p.ctx.Done():
		p.t.Fatalf("%q did not start", want)
	}
}

// quiet gives waiting calls the time to start, were they let to.
func (p *laneProbe) quiet() {
	p.t.Helper()
	select {
	case got := <-p.started:
		p.t.Fatalf("%q started over the lanes", got)
	case <-time.After(60 * time.Millisecond):
	}
}

func (p *laneProbe) end() {
	p.t.Helper()
	p.finish <- struct{}{}
	if err := <-p.returned; err != nil {
		p.t.Fatal(err)
	}
}

// peakSince returns the most calls in flight at once and counts anew.
func (p *laneProbe) peakSince() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	peak := p.peak
	p.peak = p.active
	return peak
}

const laneLocal = "http://127.0.0.1:11434"

// The critic's lanes bound its calls whoever makes them, and an interactive
// one goes before the background ones waiting.
func TestCriticLanesCountInteractiveCalls(t *testing.T) {
	cloud := store.ModelSettings{CriticSet: true, Provider: "neuralwatt", Model: "critic", Key: "synthetic", RequestConcurrency: "auto"}
	local := store.ModelSettings{CriticSet: true, Provider: "ollama", URL: laneLocal, Model: "critic", RequestConcurrency: "auto"}
	based := cloud
	based.URL = "https://api.neuralwatt.com/v1"
	const full = "https://api.neuralwatt.com/v1/chat/completions"
	maxTokens := 8192
	for _, tc := range []struct {
		name  string
		s     store.ModelSettings
		lanes int // the user's own (0 = automatic)
		want  int
		call  func(*provider.Config) // how the role's connection differs
	}{
		{"cloud, one lane", cloud, 1, 1, func(*provider.Config) {}},
		{"cloud, automatic", cloud, 0, provider.DefaultCloudChatConcurrency, func(c *provider.Config) { c.MaxTokens = &maxTokens }},
		{"cloud, own connection to the same model", cloud, 1, 1, func(c *provider.Config) { c.URL, c.Model = " "+chatEndpointFor(*c)+"/ ", " critic " }},
		{"cloud, base and full address", based, 1, 1, func(c *provider.Config) { c.URL = full }},
		{"cloud, default and full address", cloud, 1, 1, func(c *provider.Config) { c.URL = full }},
		{"cloud, the full address as custom", based, 1, 1, func(c *provider.Config) { c.Provider, c.URL = "custom", full }},
		{"local, four lanes", local, 4, 4, func(*provider.Config) {}},
		{"local, automatic", local, 0, 1, func(*provider.Config) {}},
		{"local, another local model", local, 0, 1, func(c *provider.Config) { c.Model = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &models{}
			tc.s.CriticConcurrency = tc.lanes
			m.apply(tc.s, false)
			if m.problem != "" {
				t.Fatal(m.problem)
			}
			cfg, _ := m.critic(m.saved)
			tc.call(&cfg)
			p := newLaneProbe(t)
			for i := 0; i < tc.want; i++ {
				p.background(m, "running")
				p.next("running")
			}
			p.background(m, "background")
			p.quiet()
			p.chat(m.interactiveChat(p, cfg), "interactive")
			p.quiet()
			p.end()
			p.next("interactive")
			p.quiet()
			p.end()
			p.next("background")
			for i := 0; i < tc.want; i++ {
				p.end()
			}
			if got := p.peakSince(); got != tc.want {
				t.Fatalf("%d calls at once, want %d", got, tc.want)
			}
		})
	}
}

// One local machine answers the critic, a role's chat and the decision model
// one at a time.
func TestLocalDecisionSharesCriticGate(t *testing.T) {
	m := &models{}
	m.apply(store.ModelSettings{CriticSet: true, Provider: "ollama", URL: laneLocal, Model: "critic", RequestConcurrency: "auto"}, false)
	cfg, _ := m.critic(m.saved)
	p := newLaneProbe(t)
	p.background(m, "running")
	p.next("running")
	p.background(m, "background")
	p.quiet()
	p.decide(m.interactiveDecision(laneDecision{p, laneLocal}), "decision")
	p.quiet()
	p.chat(m.interactiveChat(p, cfg), "chat")
	p.quiet()
	for _, want := range []string{"decision", "chat", "background"} {
		p.end()
		p.next(want)
		p.quiet()
	}
	p.end()
	if got := p.peakSince(); got != 1 {
		t.Fatalf("%d calls at once", got)
	}
}

// A model that is not the critic's does not take the critic's lanes.
func TestOtherModelsKeepOffCriticGate(t *testing.T) {
	m := &models{}
	m.apply(store.ModelSettings{CriticSet: true, Provider: "neuralwatt", Model: "critic", Key: "synthetic", RequestConcurrency: "auto", CriticConcurrency: 1}, false)
	cfg, _ := m.critic(m.saved)
	p := newLaneProbe(t)
	p.background(m, "running")
	p.next("running")
	other := cfg
	other.Model = "other"
	if got := m.interactiveChat(p, other); got != provider.Chatter(p) {
		t.Fatal("another cloud model was gated")
	}
	other = cfg
	other.Provider, other.URL = "custom", "https://other.invalid/v1/chat/completions"
	if got := m.interactiveChat(p, other); got != provider.Chatter(p) {
		t.Fatal("the same model name at another address was gated")
	}
	p.chat(m.interactiveChat(p, provider.Config{Provider: "ollama", URL: laneLocal, Model: "other"}), "local chat")
	p.next("local chat")
	p.decide(m.interactiveDecision(laneDecision{p, laneLocal}), "local decision")
	p.quiet() // the local models still wait for each other
	p.end()
	p.end()
	p.next("local decision")
	p.end()
}

// Fewer lanes while the critic is busy: no call starts before those under way
// leave room under the new limit.
func TestCriticLanesLoweredWhileBusy(t *testing.T) {
	m := &models{worker: generate.NewWorker(nil, nil, "", time.Minute)}
	s := store.ModelSettings{CriticSet: true, Provider: "ollama", URL: laneLocal, Model: "critic", RequestConcurrency: "auto", CriticConcurrency: 8}
	m.apply(s, false)
	p := newLaneProbe(t)
	for i := 0; i < 8; i++ {
		p.background(m, "running")
		p.next("running")
	}
	s.CriticConcurrency = 0
	m.apply(s, false)
	cfg, _ := m.critic(m.saved)
	p.background(m, "background")
	p.quiet()
	p.chat(m.interactiveChat(p, cfg), "interactive")
	for i := 0; i < 8; i++ {
		p.quiet()
		p.end()
	}
	if got := p.peakSince(); got != 8 {
		t.Fatalf("%d calls at once over the change, want 8", got)
	}
	p.next("interactive")
	p.quiet()
	p.end()
	p.next("background")
	p.end()
	if got := p.peakSince(); got != 1 {
		t.Fatalf("%d calls at once after the change, want 1", got)
	}
}

// The worker's own calls wait on the critic's gate, also after the lanes went
// from a number to automatic while calls were under way.
func TestWorkerWaitsForCriticGate(t *testing.T) {
	called := make(chan struct{}, 8)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called <- struct{}{}
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"content": `{"memories":[{"id":"m1","kind":"fact","body":"synthetic memory"}]}`}})
	}))
	defer model.Close()
	h := hudFixture(t, "", 0)
	m := h.st.mods
	s := store.ModelSettings{CriticSet: true, Provider: "ollama", URL: model.URL, Model: "critic", RequestConcurrency: "auto", CriticConcurrency: 8}
	m.apply(s, false)
	var releases []func()
	for i := 0; i < 8; i++ {
		release, err := m.criticGate().Acquire(t.Context(), provider.PriorityBackground)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		releases = append(releases, release)
	}
	s.CriticConcurrency = 0
	m.apply(s, false)
	u, a := memRow(0, "user", "u1", "", "question"), memRow(1, "char", "a1", "g1", "evidence")
	for i, rows := range [][]string{{u}, {u, a}, {u, a, memRow(2, "user", "u2", "", "next")}} {
		if _, err := h.pipe.Process([]observe.Record{memEvent(i+1, "beforeRequest", "gated", rows...)}); err != nil {
			t.Fatal(err)
		}
	}
	hudRun(t, h.worker)
	for _, release := range releases {
		select {
		case <-called:
			t.Fatal("the worker called the critic over its lanes")
		case <-time.After(60 * time.Millisecond):
		}
		release()
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not call the critic")
	}
}

func TestModelSettingsConcurrencyWrapping(t *testing.T) {
	for _, tc := range []struct {
		mode, url, model             string
		chatWrapped, decisionWrapped bool
	}{
		// Chat defaults to ollama.com; the decision provider defaults to local Ollama.
		{"auto", "", "gemma", false, true},
		{"auto", "http://127.0.0.1:11434", "gemma", true, true},
		{"auto", "http://192.168.1.2", "gemma", true, true},
		{"auto", "http://localhost", "gemma:cloud", false, false},
		{"auto", "http://localhost", "gemma4:31b-cloud", false, false},
		{"auto", "https://my-ddns.example.com", "gemma", false, false},
		{"serial", "https://my-ddns.example.com", "gemma", true, true},
		{"parallel", "http://localhost", "gemma", false, false},
	} {
		m := &models{}
		m.apply(store.ModelSettings{RequestConcurrency: tc.mode}, false)
		cfg := provider.Config{Provider: "ollama", URL: tc.url, Model: tc.model}
		base, err := provider.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		chat := m.interactiveChat(base, cfg)
		if got := chat != base; got != tc.chatWrapped {
			t.Fatalf("%+v: chat wrapped=%v", tc, got)
		}
		decision, err := provider.NewDecider(provider.DecisionConfig{Provider: "ollama", URL: tc.url, Model: tc.model})
		if err != nil {
			t.Fatal(err)
		}
		wrapped := m.interactiveDecision(decision)
		if got := wrapped != decision; got != tc.decisionWrapped {
			t.Fatalf("%+v: decision wrapped=%v", tc, got)
		}
		a, b, c := wrapped.Connection()
		x, y, z := decision.Connection()
		if a != x || b != y || c != z {
			t.Fatal("connection identity changed")
		}
		gate := m.llmGate()
		m.apply(store.ModelSettings{RequestConcurrency: tc.mode}, true)
		if gate != m.llmGate() {
			t.Fatal("gate replaced on apply")
		}
	}
}
