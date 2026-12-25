package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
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

func TestTypedPresetProviderMatrix(t *testing.T) {
	chatTargets := []string{"critic", "narrative", "preprocess"}
	for _, entry := range []struct {
		id    string
		kinds []string
	}{
		{"gemini", []string{"chat", "decision", "embedding"}},
		{"openrouter", []string{"chat", "decision"}},
		{"ollama", []string{"chat", "decision", "embedding"}},
		{"openai", []string{"chat", "embedding"}},
		{"risuai_host", []string{"chat", "decision"}},
		{"ollama_cloud", []string{"decision"}},
		{"typesafe", []string{"decision"}},
		{"subq", []string{"decision"}},
		{"voyageai", []string{"embedding"}},
	} {
		for _, kind := range []string{"chat", "decision", "embedding"} {
			t.Run(entry.id+"/"+kind, func(t *testing.T) {
				options := provider.Options{AllowPlugins: true, Temperature: uPtr(0.5), ExtraBodyJSON: "{}"}
				req := presetInput{
					ID: "p", Name: "model", Kind: " " + kind + " ", Provider: entry.id,
					Model: "fixture", Key: uPtr("fixture-key"), Options: options, Reasoning: "low",
				}
				if entry.id == provider.HostProviderID {
					req.Model = ""
				}
				p, err := req.record(store.ModelPreset{})
				if !slices.Contains(entry.kinds, kind) {
					if err != provider.ErrUnknownProvider {
						t.Fatalf("unsupported provider: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				wantTargets := []string{kind}
				if kind == "chat" {
					wantTargets = chatTargets
				}
				view := publicPreset(p)
				if p.Kind != kind || view.Kind != kind || !slices.Equal(view.SupportedTargets, wantTargets) {
					t.Fatalf("incorrect preset kind/targets: %+v", view)
				}
				if entry.id == provider.HostProviderID {
					if p.Model != "otherAx" || p.URL != "" || p.Key != "" || p.Origin != "" {
						t.Fatalf("host default or credential: %+v", view)
					}
				} else if p.Key != "fixture-key" || p.URL != "" || p.Origin == "" {
					t.Fatalf("default endpoint or key: %+v", view)
				}
				if kind != "chat" {
					wantOptions := provider.Options{}
					if entry.id == provider.HostProviderID {
						wantOptions.AllowPlugins = true
					}
					if p.Reasoning != "" || !reflect.DeepEqual(p.Options, wantOptions) {
						t.Fatalf("unexpected decision/embedding options: %+v", view)
					}
				} else if !reflect.DeepEqual(p.Options, options) {
					t.Fatal("chat options lost")
				}
			})
		}
	}
}

func TestTypedPresetValidationAndDefaults(t *testing.T) {
	for _, tc := range []struct {
		kind, id, model, url, code string
	}{
		{"unknown", "gemini", "fixture", "", "invalid_preset_kind"},
		{"embedding", "risuai_host", "", "", "unknown_provider"},
		{"embedding", "custom", "", "https://fixture.invalid", "model_required"},
		{"embedding", "custom", "fixture", "", "url_required"},
		{"chat", "gemini", "", "", "model_required"},
		{"chat", "ollama", "fixture", "ftp://fixture.invalid", "invalid_url"},
		{"decision", "typesafe", "", "https://user@fixture.invalid", "invalid_url"},
		{"embedding", "openai", "", "https:///missing-host", "invalid_url"},
	} {
		t.Run(tc.kind+"/"+tc.id+"/"+tc.code, func(t *testing.T) {
			req := presetInput{Name: "fixture", Kind: tc.kind, Provider: tc.id, Model: tc.model, URL: tc.url}
			if _, err := req.record(store.ModelPreset{}); err == nil || err.Error() != tc.code {
				t.Fatalf("expected %s, got %v", tc.code, err)
			}
		})
	}
	for _, tc := range []struct {
		kind, id, target, address string
	}{
		{"decision", "ollama", "decision", "http://127.0.0.1:11434"},
		{"decision", "openrouter", "decision", "https://openrouter.ai/api/alpha"},
		{"embedding", "ollama", "embedding", "http://127.0.0.1:11434"},
		{"embedding", "voyageai", "embedding", "https://api.voyageai.com/v1"},
		{"", "voyageai", "embedding", "https://api.voyageai.com/v1"},
	} {
		req := presetInput{Name: "fixture", Kind: tc.kind, Provider: tc.id}
		p, err := req.record(store.ModelPreset{})
		if err != nil || p.Model != "" || p.URL != "" || p.Origin != endpointOrigin(tc.address, "") ||
			presetConfigForRole(p, tc.target).URL != tc.address || !slices.Equal(presetTargets(p), []string{tc.target}) {
			t.Fatalf("wrong default for %+v: %+v, %v", tc, publicPreset(p), err)
		}
	}
}

func TestTypedPresetKeyIsolation(t *testing.T) {
	for _, from := range []string{"chat", "decision", "embedding", ""} {
		for _, to := range []string{"chat", "decision", "embedding", ""} {
			t.Run(from+"/"+to, func(t *testing.T) {
				req := presetInput{ID: "p", Name: "fixture", Kind: from, Provider: "gemini", Model: "fixture", Key: uPtr("fixture-key")}
				old, err := req.record(store.ModelPreset{})
				if err != nil {
					t.Fatal(err)
				}
				req.Kind, req.Key = to, nil
				next, err := req.record(old)
				if err != nil {
					t.Fatal(err)
				}
				wantKind := to
				if to == "" {
					wantKind = from
				}
				if next.Kind != wantKind {
					t.Fatalf("stored kind = %q, want %q", next.Kind, wantKind)
				}
				wantKey := ""
				if from == wantKind || (from == "" && wantKind == "chat") {
					wantKey = old.Key
				}
				if old.Origin != next.Origin || next.Key != wantKey {
					t.Fatal("credential carryover violated kind/origin binding")
				}
				if wantKind == "chat" && !slices.Equal(publicPreset(next).SupportedTargets, []string{"critic", "narrative", "preprocess"}) {
					t.Fatal("typed chat targets changed")
				}
				req.Key = uPtr("fixture-new-key")
				next, err = req.record(old)
				if err != nil || next.Key != "fixture-new-key" {
					t.Fatal("explicit replacement key was lost", err)
				}
			})
		}
	}
	t.Run("omitted kind HTTP update", func(t *testing.T) {
		db := modelsDB(t)
		box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
		if err != nil {
			t.Fatal(err)
		}
		m := &models{db: db, box: box}
		create := callMem(t, m.presetsHandler(""), "POST", "/models/presets", `{"id":"gem","name":"gem","kind":"chat","provider":"gemini","model":"fixture","key":"fixture-key"}`)
		if create.Code != 200 || create.V["has_key"] != true {
			t.Fatalf("create: %d %s", create.Code, create.Raw)
		}
		update := callMem(t, m.presetsHandler(""), "POST", "/models/presets", `{"id":"gem","name":"renamed","provider":"gemini","model":"fixture"}`)
		if update.Code != 200 || update.V["kind"] != "chat" || update.V["has_key"] != true ||
			!reflect.DeepEqual(update.V["supported_targets"], []any{"critic", "narrative", "preprocess"}) {
			t.Fatalf("update: %d %s", update.Code, update.Raw)
		}
		p, err := db.ModelPreset(box, "gem")
		if err != nil || p.Kind != "chat" || p.Key != "fixture-key" {
			t.Fatal("typed preset kind or key was lost", err)
		}
		apply := callMem(t, m.presetsHandler("apply"), "POST", "/models/presets/apply", `{"id":"gem","target":"decision"}`)
		if apply.Code != 400 || apply.V["code"] != "unsupported_target_provider" {
			t.Fatalf("decision apply: %d %s", apply.Code, apply.Raw)
		}
		apply = callMem(t, m.presetsHandler("apply"), "POST", "/models/presets/apply", `{"id":"gem","target":"critic"}`)
		if apply.Code != 200 || apply.V["applied"] != true {
			t.Fatalf("critic apply: %d %s", apply.Code, apply.Raw)
		}
		s, err := db.ModelSettings(box)
		if err != nil || s.Key != "fixture-key" {
			t.Fatal("chat key was not applied", err)
		}
	})
}

func TestPresetLegacyEmptyModelDecisionKind(t *testing.T) {
	req := presetInput{ID: "legacy", Name: "legacy", Provider: "openrouter", Key: uPtr("fixture-key")}
	old, err := req.record(store.ModelPreset{})
	if err != nil || old.Kind != "" || old.Model != "" {
		t.Fatal("legacy preset creation failed", err)
	}
	view := publicPreset(old)
	if view.Kind != "decision" || !view.HasKey || !slices.Equal(view.SupportedTargets, []string{"decision"}) {
		t.Fatalf("legacy preset inferred incorrectly: %+v", view)
	}
	chatReq := req
	chatReq.Model, chatReq.Key = "fixture-chat", nil
	chat, err := chatReq.record(old)
	if err != nil || chat.Kind != "" || presetKind(chat) != "chat" || chat.Key != "" || chat.Origin != old.Origin {
		t.Fatal("legacy decision key crossed into legacy chat", err)
	}
	req.Name, req.Kind, req.Key = "renamed", view.Kind, nil
	next, err := req.record(old)
	if err != nil || next.Kind != "decision" || next.Model != "" || next.Key != "fixture-key" || next.Origin != old.Origin {
		t.Fatal("legacy decision upgrade failed", err)
	}
	if !slices.Equal(presetTargets(next), []string{"decision"}) {
		t.Fatal("upgraded preset targets incorrect")
	}
}

func TestPresetLegacyEmptyModelCloudOllamaKind(t *testing.T) {
	req := presetInput{ID: "legacy", Name: "legacy", Provider: "ollama", URL: "https://ollama.com"}
	p, err := req.record(store.ModelPreset{})
	if err != nil {
		t.Fatal(err)
	}
	view := publicPreset(p)
	if view.Kind != "chat" || !slices.Equal(view.SupportedTargets, []string{"critic", "narrative", "preprocess"}) {
		t.Fatalf("legacy cloud Ollama preset inferred incorrectly: %+v", view)
	}
}

func TestPresetEmbeddingDeploymentEffectiveModel(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	const defaultModel = "text-embedding-3-small"
	const deployment = "fixture-deployment"
	for _, tc := range []struct {
		name, provider, model, url, initialURL, wantDeployment string
	}{
		{"implicit default", "openai", "", "", "", deployment},
		{"explicit default", "openai", defaultModel, "", "", deployment},
		{"equivalent default URL", "openai", defaultModel, "", "https://api.openai.com/v1", deployment},
		{"provider change", "gemini", defaultModel, "", "", ""},
		{"model change", "openai", "text-embedding-3-large", "", "", ""},
		{"URL change", "openai", "", "https://fixture.invalid/v1", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &models{db: db, box: box}
			initial := store.ModelSettings{EmbedProvider: "openai", EmbedModel: defaultModel, EmbedURL: tc.initialURL, EmbedDeployment: deployment}
			if err := db.SetModelSettingsWithVault(box, initial, activeVault(initial)); err != nil {
				t.Fatal(err)
			}
			m.apply(initial, false)
			p, err := (presetInput{ID: "embedding", Name: "fixture", Kind: "embedding", Provider: tc.provider, Model: tc.model, URL: tc.url}).record(store.ModelPreset{})
			if err != nil {
				t.Fatal(err)
			}
			if err := m.applyPreset("embedding", p, presetConfigForRole(p, "embedding")); err != nil {
				t.Fatal(err)
			}
			s, err := db.ModelSettings(box)
			if err != nil {
				t.Fatal(err)
			}
			if s.EmbedDeployment != tc.wantDeployment || m.saved.EmbedDeployment != tc.wantDeployment {
				t.Fatalf("deployment: stored=%q active=%q want=%q", s.EmbedDeployment, m.saved.EmbedDeployment, tc.wantDeployment)
			}
		})
	}
}

func TestTypedPresetHTTPApply(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	m := &models{db: db, box: box}
	initial := store.ModelSettings{
		CriticSet: true, Provider: "gemini", Model: "critic", Key: "fixture-critic-key",
		Retries: 3, KnownChars: store.DefaultKnownChars,
		EmbedProvider: "ollama", EmbedModel: "old-embed", EmbedURL: "http://127.0.0.1:12345",
		EmbedDeployment: "old-deployment",
	}
	if err := db.SetModelSettingsWithVault(box, initial, activeVault(initial)); err != nil {
		t.Fatal(err)
	}
	m.apply(initial, false)
	create := func(body string, code int, errorCode string) memAnswer {
		t.Helper()
		got := callMem(t, m.presetsHandler(""), "POST", "/models/presets", body)
		if got.Code != code || (errorCode != "" && got.V["code"] != errorCode) {
			t.Fatalf("create: %d %s", got.Code, got.Raw)
		}
		return got
	}
	apply := func(id, target string, code int, errorCode string) {
		t.Helper()
		got := callMem(t, m.presetsHandler("apply"), "POST", "/models/presets/apply", fmt.Sprintf(`{"id":%q,"target":%q}`, id, target))
		if got.Code != code || (errorCode != "" && got.V["code"] != errorCode) || (code == 200 && got.V["applied"] != true) {
			t.Fatalf("apply %s to %s: %d %s", id, target, got.Code, got.Raw)
		}
	}
	create(`{"name":"fixture","kind":"invalid","provider":"gemini"}`, 400, "invalid_preset_kind")
	create(`{"name":"fixture","kind":"embedding","provider":"risuai_host"}`, 400, "unknown_provider")
	create(`{"name":"fixture","kind":"embedding","provider":"custom","url":"https://fixture.invalid"}`, 400, "model_required")
	create(`{"name":"fixture","kind":"embedding","provider":"custom","model":"fixture"}`, 400, "url_required")
	for _, kind := range []string{"chat", "decision", "embedding"} {
		got := create(fmt.Sprintf(`{"id":%q,"name":%q,"kind":%q,"provider":"ollama","model":"fixture","key":"fixture-secret"}`, kind, kind, kind), 200, "")
		if got.V["kind"] != kind || got.V["has_key"] != true || strings.Contains(got.Raw, "fixture-secret") {
			t.Fatalf("public preset: %s", got.Raw)
		}
		for _, target := range []string{"critic", "preprocess", "narrative", "decision", "embedding"} {
			if target == kind || (kind == "chat" && slices.Contains([]string{"critic", "preprocess", "narrative"}, target)) {
				continue
			}
			apply(kind, target, 400, "unsupported_target_provider")
		}
		apply(kind, "invalid", 400, "invalid_target")
	}
	legacy := create(`{"id":"legacy","name":"legacy","provider":"ollama","model":"fixture","key":"fixture-secret"}`, 200, "")
	if legacy.V["kind"] != "chat" || !reflect.DeepEqual(legacy.V["supported_targets"], []any{"critic", "narrative", "preprocess"}) {
		t.Fatalf("legacy cloud Ollama targets: %s", legacy.Raw)
	}
	apply("legacy", "decision", 400, "unsupported_target_provider")
	apply("decision", "decision", 200, "")
	dec, err := db.DecisionSettings(box)
	if err != nil || dec.Provider != "ollama" || dec.URL != "http://127.0.0.1:11434" {
		t.Fatal("typed decision endpoint was not saved", err)
	}

	got := create(`{"id":"gem","name":"gem","kind":"chat","provider":"gemini","model":"fixture","key":"fixture-old"}`, 200, "")
	if got.V["has_key"] != true {
		t.Fatal("initial key missing")
	}
	got = create(`{"id":"gem","name":"gem","kind":"embedding","provider":"gemini","model":"fixture"}`, 200, "")
	if got.V["has_key"] != false {
		t.Fatal("chat key crossed into embedding")
	}

	const embeddingKey = "fixture-embedding-key"
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+embeddingKey {
			t.Error("wrong embedding authorization")
		}
		fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,2,3]}]}`)
	}))
	defer endpoint.Close()
	create(fmt.Sprintf(`{"id":"embed","name":"embed","kind":"embedding","provider":"openai","model":"fixture-embed","url":%q,"key":%q}`, endpoint.URL, embeddingKey), 200, "")
	apply("embed", "embedding", 200, "")
	s, err := db.ModelSettings(box)
	if err != nil || s.EmbedProvider != "openai" || s.EmbedModel != "fixture-embed" || s.EmbedURL != endpoint.URL || s.EmbedKey != embeddingKey || s.EmbedDeployment != "" {
		t.Fatal("embedding settings were not saved", err)
	}
	oldCritic, _ := m.critic(initial)
	newCritic, _ := m.critic(s)
	if !reflect.DeepEqual(oldCritic, newCritic) {
		t.Fatal("embedding apply changed critic")
	}
	for _, tc := range []struct{ id, origin, want string }{
		{"gemini", chatOrigin("gemini", ""), initial.Key},
		{"openai", endpointOrigin(endpoint.URL, ""), ""},
	} {
		key, err := db.VaultKey(box, tc.id, tc.origin)
		if err != nil || key != tc.want {
			t.Fatal("ordinary vault changed incorrectly", err)
		}
	}
	query := m.query()
	if query == nil || query.Provider() != "openai" || query.Model() != "fixture-embed" {
		t.Fatal("live embedding connection was not updated")
	}
	if _, err := query.Embed(context.Background(), []string{"fixture"}, "query"); err != nil {
		t.Fatal("live embedding request:", err)
	}
	s.EmbedDeployment = "same-deployment"
	if err := db.SetModelSettingsWithVault(box, s, activeVault(s)); err != nil {
		t.Fatal(err)
	}
	m.apply(s, false)
	apply("embed", "embedding", 200, "")
	s, err = db.ModelSettings(box)
	if err != nil || s.EmbedDeployment != "same-deployment" {
		t.Fatal("identical embedding preset discarded deployment", err)
	}
}

func TestPresetConcurrencyRecord(t *testing.T) {
	for _, tc := range []struct{ kind, id, model string }{
		{"chat", "neuralwatt", "fixture"}, {"embedding", "neuralwatt", "nw-embed"}, {"decision", "ollama", "fixture"}, {"", "openrouter", ""},
	} {
		req := presetInput{ID: "p", Name: "fixture", Kind: tc.kind, Provider: tc.id, Model: tc.model, Key: uPtr("fixture-key")}
		for _, n := range []int{-1, provider.MaxRequestLanes + 1} {
			req.Concurrency = optLanes{set: true, val: n}
			if _, err := req.record(store.ModelPreset{}); err == nil || err.Error() != "bad_concurrency_lanes" {
				t.Fatalf("%+v with %d lanes: %v", tc, n, err)
			}
		}
		req.Concurrency = optLanes{set: true, val: 6}
		p, err := req.record(store.ModelPreset{})
		if err != nil {
			t.Fatal(err)
		}
		want := 6
		if presetKind(p) == store.PresetKindDecision {
			want = 0 // a decision model has no lanes of its own
		}
		if p.Concurrency != want || publicPreset(p).Concurrency != want {
			t.Fatalf("%+v: %d lanes, want %d", tc, p.Concurrency, want)
		}
		req.Concurrency = optLanes{set: true} // saved again as automatic
		if p, err = req.record(p); err != nil || p.Concurrency != 0 {
			t.Fatalf("%+v: automatic became %d: %v", tc, p.Concurrency, err)
		}
	}
}

// A preset's lane count goes with it to the critic and to the embedding, each
// leaving the other's alone, and to the gates in use.
func TestPresetConcurrencyApply(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	m := &models{db: db, box: box}
	initial := store.ModelSettings{Retries: 3, KnownChars: store.DefaultKnownChars, CriticConcurrency: 1, EmbedConcurrency: 2}
	if err := db.SetModelSettings(box, initial); err != nil {
		t.Fatal(err)
	}
	m.apply(initial, false)
	critic, embed := m.criticGate(), m.embeddingGate()
	for _, body := range []string{
		`{"id":"chat","name":"chat","kind":"chat","provider":"neuralwatt","model":"fixture","key":"fixture-key","concurrency":6}`,
		`{"id":"embed","name":"embed","kind":"embedding","provider":"neuralwatt","model":"nw-embed","key":"fixture-key","concurrency":8}`,
		`{"id":"auto","name":"auto","kind":"chat","provider":"neuralwatt","model":"fixture","key":"fixture-key"}`,
	} {
		if got := callMem(t, m.presetsHandler(""), "POST", "/models/presets", body); got.Code != 200 {
			t.Fatalf("create: %d %s", got.Code, got.Raw)
		}
	}
	for _, n := range []string{"-1", "65"} {
		body := `{"id":"chat","name":"chat","kind":"chat","provider":"neuralwatt","model":"fixture","concurrency":` + n + `}`
		if got := callMem(t, m.presetsHandler(""), "POST", "/models/presets", body); got.Code != 400 || got.V["code"] != "bad_concurrency_lanes" {
			t.Fatalf("%s lanes: %d %s", n, got.Code, got.Raw)
		}
	}
	list := callMem(t, m.presetsHandler(""), "GET", "/models/presets", "")
	shown := map[string]any{}
	for _, p := range list.V["presets"].([]any) {
		p := p.(map[string]any)
		shown[p["id"].(string)] = p["concurrency"]
	}
	if want := map[string]any{"chat": float64(6), "embed": float64(8), "auto": float64(0)}; !reflect.DeepEqual(shown, want) {
		t.Fatalf("lanes shown %v, want %v", shown, want)
	}
	for _, tc := range []struct {
		id, target                string
		critic, embed, criticGate int
	}{
		{"chat", "critic", 6, 2, 6},
		{"embed", "embedding", 6, 8, 6},
		{"auto", "critic", 0, 8, provider.DefaultCloudChatConcurrency},
	} {
		if got := callMem(t, m.presetsHandler("apply"), "POST", "/models/presets/apply", fmt.Sprintf(`{"id":%q,"target":%q}`, tc.id, tc.target)); got.Code != 200 {
			t.Fatalf("apply %s: %d %s", tc.id, got.Code, got.Raw)
		}
		s, err := db.ModelSettings(box)
		if err != nil || s.CriticConcurrency != tc.critic || s.EmbedConcurrency != tc.embed {
			t.Fatalf("after %s: stored %d and %d: %v", tc.id, s.CriticConcurrency, s.EmbedConcurrency, err)
		}
		if m.criticGate() != critic || m.embeddingGate() != embed {
			t.Fatalf("after %s: a gate was replaced", tc.id)
		}
		if c, e := gateSlots(t, critic), gateSlots(t, embed); c != tc.criticGate || e != tc.embed {
			t.Fatalf("after %s: %d critic and %d embedding slots", tc.id, c, e)
		}
	}
}

// A preset saved again without a lane count keeps its own; one that is no
// integer in range is refused by name and changes nothing. The host relay's
// preset has no lanes and leaves the critic's saved ones alone.
func TestPresetConcurrencyLeftOut(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	m := &models{db: db, box: box}
	initial := store.ModelSettings{Retries: 3, KnownChars: store.DefaultKnownChars, CriticConcurrency: 8}
	if err := db.SetModelSettings(box, initial); err != nil {
		t.Fatal(err)
	}
	m.apply(initial, false)
	save := func(id, kind, service, lanes string, code int) memAnswer {
		t.Helper()
		body := fmt.Sprintf(`{"id":%q,"name":"fixture","kind":%q,"provider":%q,"model":"submodel"%s}`, id, kind, service, lanes)
		got := callMem(t, m.presetsHandler(""), "POST", "/models/presets", body)
		if got.Code != code {
			t.Fatalf("%s: %d %s", body, got.Code, got.Raw)
		}
		return got
	}
	stored := func(id string, want int) {
		t.Helper()
		p, err := db.ModelPreset(box, id)
		if err != nil || p.Concurrency != want {
			t.Fatalf("preset %s: %d lanes, want %d: %v", id, p.Concurrency, want, err)
		}
	}
	for _, x := range []struct{ id, kind string }{{"chat", "chat"}, {"embed", "embedding"}} {
		save(x.id, x.kind, "neuralwatt", `,"concurrency":8`, 200)
		for _, lanes := range []string{``, `,"concurrency":null`} {
			if got := save(x.id, x.kind, "neuralwatt", lanes, 200); got.V["concurrency"] != float64(8) {
				t.Fatalf("shown after %q: %s", lanes, got.Raw)
			}
			stored(x.id, 8)
		}
		for _, lanes := range []string{`-1`, `65`, `1.5`, `"4"`, `true`, `[4]`, `{}`, `99999999999999999999`} {
			if got := save(x.id, x.kind, "neuralwatt", `,"concurrency":`+lanes, 400); got.V["code"] != "bad_concurrency_lanes" {
				t.Fatalf("%s lanes: %s", lanes, got.Raw)
			}
			stored(x.id, 8)
		}
	}
	save("new", "chat", "neuralwatt", `,"concurrency":null`, 200)
	stored("new", 0)
	save("decision", "decision", "ollama", `,"concurrency":8`, 200)
	stored("decision", 0)
	save("host", "chat", provider.HostProviderID, `,"concurrency":8`, 200)
	stored("host", 0)

	if got := callMem(t, m.presetsHandler("apply"), "POST", "/models/presets/apply", `{"id":"host","target":"critic"}`); got.Code != 200 {
		t.Fatalf("apply host: %d %s", got.Code, got.Raw)
	}
	s, err := db.ModelSettings(box)
	if err != nil || s.Provider != provider.HostProviderID || s.CriticConcurrency != 8 || m.saved.CriticConcurrency != 8 {
		t.Fatalf("after the host preset: %q with %d lanes stored, %d in use: %v", s.Provider, s.CriticConcurrency, m.saved.CriticConcurrency, err)
	}

	save("chat", "chat", provider.HostProviderID, ``, 200) // the same preset, now the host's
	stored("chat", 0)
	save("chat", "chat", "neuralwatt", `,"concurrency":0`, 200) // automatic, said so
	stored("chat", 0)
}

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

func TestW2C1PresetRoleDefaultsAndUnicodeName(t *testing.T) {
	req := presetInput{ID: "p", Name: strings.Repeat("한", 256), Provider: "openrouter", Model: "google/gemini-decision-1"}
	p, err := req.record(store.ModelPreset{})
	if err != nil {
		t.Fatal(err)
	}
	if p.URL != "" || presetConfigForRole(p, "critic").URL != "https://openrouter.ai/api/v1" || presetConfigForRole(p, "decision").URL != "https://openrouter.ai/api/alpha" {
		t.Fatalf("role URLs %+v", p)
	}
	req.Name += "한"
	if _, err = req.record(store.ModelPreset{}); err == nil {
		t.Fatal("257 runes accepted")
	}
	req.Name = "explicit"
	req.URL = "https://openrouter.ai/custom"
	p, err = req.record(store.ModelPreset{})
	if err != nil || presetConfigForRole(p, "critic").URL != req.URL || presetConfigForRole(p, "decision").URL != req.URL {
		t.Fatalf("explicit URL lost: %v", err)
	}
}
