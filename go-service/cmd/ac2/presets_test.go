package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/secret"
	"archivecenter2/goservice/internal/store"
)

func TestPresetCredentialOriginBinding(t *testing.T) {
	const key = "synthetic-A-key"
	req := presetInput{ID: "p", Name: "My model", Provider: "openai", Model: "test", URL: "https://ENDPOINT.invalid:443/v1", Key: uPtr(key)}
	p, err := req.record(store.ModelPreset{})
	if err != nil || p.Key != key || p.Origin != "https://endpoint.invalid" {
		t.Fatalf("create: origin=%q err=%v", p.Origin, err)
	}
	req.Key = nil
	req.URL = "https://endpoint.invalid/next"
	same, err := req.record(p)
	if err != nil || same.Key != key {
		t.Fatal("same origin lost key", err)
	}
	req.URL = "https://other.invalid/v1"
	next, err := req.record(same)
	if err != nil || next.Key != "" {
		t.Fatal("key crossed origins", err)
	}
	req.URL = p.URL
	back, err := req.record(next)
	if err != nil || back.Key != "" {
		t.Fatal("preset silently restored a key discarded on origin change", err)
	}
	req.Provider = "custom"
	cross, err := req.record(same)
	if err != nil || cross.Key != "" {
		t.Fatal("key crossed providers at same origin", err)
	}
	req.Provider, req.ID = p.Provider, "another-preset"
	cross, err = req.record(p)
	if err != nil || cross.Key != "" {
		t.Fatal("key crossed preset IDs", err)
	}
	req.ID, req.ClearKey = p.ID, true
	empty, err := req.record(p)
	if err != nil || empty.Key != "" {
		t.Fatal("key not cleared", err)
	}
	b, err := json.Marshal(publicPreset(p))
	if err != nil || !strings.Contains(string(b), `"has_key":true`) || strings.Contains(string(b), key) {
		t.Fatalf("bad public shape: %s %v", b, err)
	}
}

func uPtr[T any](v T) *T { return &v }

func TestPresetVaultAndRoleEndpoints(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	m := &models{db: db, box: box}
	m.apply(store.ModelSettings{}, false)
	makeServer := func() (*httptest.Server, <-chan string) {
		auth := make(chan string, 8)
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth <- r.Header.Get("Authorization")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
		}))
		t.Cleanup(s.Close)
		return s, auth
	}
	a, authA := makeServer()
	b, authB := makeServer()
	const key = "synthetic-A-secret"
	const presetKey = "synthetic-preset-secret"
	settings := m.handler()
	save := func(id, endpoint, key string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"critic": map[string]string{"provider": id, "url": endpoint, "model": "fixture", "key": key}})
		if status, _, raw := callModels(t, settings, "POST", string(body)); status != 200 {
			t.Fatalf("save: %d %s", status, raw)
		}
	}
	call := func(ch <-chan string, want string) {
		t.Helper()
		cfg, _ := m.critic(m.saved)
		c, err := provider.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Chat(context.Background(), "synthetic fixture"); err != nil {
			t.Fatal(err)
		}
		if got := <-ch; got != want {
			t.Fatal("outbound authorization used wrong credential")
		}
	}
	save("custom", a.URL, key)
	call(authA, "Bearer "+key)
	save("custom", b.URL, "")
	call(authB, "")
	save("custom", a.URL, "")
	call(authA, "Bearer "+key)
	save("openai", a.URL, "synthetic-openai")
	call(authA, "Bearer synthetic-openai")
	save("custom", a.URL, "")
	call(authA, "Bearer "+key)

	create := func(id, name, p, model, endpoint, key string) memAnswer {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"id": id, "name": name, "provider": p, "model": model, "url": endpoint, "key": key,
			"options": map[string]any{"allow_plugins": true}})
		return callMem(t, m.presetsHandler(""), "POST", "/models/presets", string(body))
	}
	if got := create("p", "Custom", "custom", "fixture", b.URL, presetKey); got.Code != 200 || got.V["has_key"] != true {
		t.Fatalf("create: %d %s", got.Code, got.Raw)
	}
	if got := create("d", "Host", "risuai_host", "submodel", "", ""); got.Code != 200 || got.V["model"] != "submodel" {
		t.Fatalf("create host: %d %s", got.Code, got.Raw)
	}
	list := callMem(t, m.presetsHandler(""), "GET", "/models/presets", "")
	if list.Code != 200 || len(list.V["presets"].([]any)) != 2 || len(list.V["vault"].([]any)) != 2 ||
		strings.Contains(list.Raw, key) || strings.Contains(list.Raw, presetKey) {
		t.Fatalf("catalog: %d %s", list.Code, list.Raw)
	}
	rows, err := dbSQL(t, db).Query("SELECT value FROM settings WHERE name LIKE 'model.preset.%' OR name LIKE 'model.vault.%'")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(value, "v1:") || strings.Contains(value, key) || strings.Contains(value, presetKey) {
			t.Error("credential record was not sealed")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	for _, target := range []string{"critic", "preprocess", "narrative", "decision"} {
		id := "p"
		if target == "decision" {
			id = "d"
		}
		got := callMem(t, m.presetsHandler("apply"), "POST", "/models/presets/apply", fmt.Sprintf(`{"id":%q,"target":%q}`, id, target))
		if got.Code != 200 || got.V["applied"] != true {
			t.Fatalf("apply %s: %d %s", target, got.Code, got.Raw)
		}
	}
	call(authB, "Bearer "+presetKey)
	prep, err := db.PreprocessSettings(box)
	if err != nil || !prep.AIOwn || prep.AI.Key != presetKey || prep.AI.URL != b.URL {
		t.Fatal("wrong preprocess settings", err)
	}
	guide, err := db.NarrativeSettings(box)
	if err != nil || !guide.AIOwn || guide.AI.Key != presetKey || guide.AI.URL != b.URL {
		t.Fatal("wrong narrative settings", err)
	}
	decision, err := db.DecisionSettings(box)
	if err != nil || decision.Provider != "risuai_host" || decision.Model != "submodel" || decision.Key != "" {
		t.Fatal("wrong decision settings", err)
	}
	o, _, err := db.DecisionOptions(decision.Provider, decision.Model)
	if err != nil || !o.AllowPlugins {
		t.Fatal("decision options were not applied", err)
	}
	broker := newRelayBroker()
	provider.SetHostRelay(broker)
	t.Cleanup(func() { provider.SetHostRelay(nil) })
	prep.Mode = store.PreprocessJev
	if err := db.SetPreprocessSettings(box, prep); err != nil {
		t.Fatal(err)
	}
	deps, problem := m.prepFor()
	if deps == nil || deps.decider == nil || problem != "" {
		t.Fatalf("configured host decision not available to delivery: %+v %s", deps, problem)
	}
	done := make(chan error, 1)
	go func() {
		answer, err := deps.decider.Ask(context.Background(), "fixture", []provider.Question{{ID: "a"}})
		if err == nil && answer.Yes["a"] != .6 {
			err = fmt.Errorf("unexpected host decision: %+v", answer)
		}
		done <- err
	}()
	job := broker.poll(context.Background(), "fixture-host")
	if job == nil || job.Mode != "submodel" || !job.AllowPlugins || !broker.complete(relayCompletion{ID: job.ID, BootID: job.BootID, OK: true, Content: `{"a":0.6}`}) {
		t.Fatalf("host decision relay claim failed: %+v", job)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// Editing a preset-derived active connection never seeds the ordinary
	// vault with that preset's credential, even after going back to B.
	save("custom", a.URL, "")
	call(authA, "Bearer "+key)
	save("custom", b.URL, "")
	call(authB, "")
	reloaded, err := db.ModelSettings(box)
	if err != nil || reloaded.Key != "" || reloaded.CriticPresetID != "" {
		t.Fatal("stale persisted credential", err)
	}
	deleted := callMem(t, m.presetsHandler("delete"), "POST", "/models/presets/delete", `{"id":"p"}`)
	if deleted.Code != 200 || deleted.V["deleted"] != true {
		t.Fatalf("delete: %d %s", deleted.Code, deleted.Raw)
	}
	missing := callMem(t, m.presetsHandler("apply"), "POST", "/models/presets/apply", `{"id":"p","target":"critic"}`)
	if missing.Code != 404 {
		t.Fatalf("apply deleted: %d %s", missing.Code, missing.Raw)
	}
}
