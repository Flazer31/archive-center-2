package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/secret"
	"archivecenter2/goservice/internal/store"
)

// modelTestFake answers every request with one status and body and keeps what
// was asked.
type modelTestFake struct {
	*httptest.Server
	mu     sync.Mutex
	paths  []string
	auth   []string
	bodies []string
	called chan struct{}
}

func newModelTestFake(t *testing.T, status int, answer string) *modelTestFake {
	t.Helper()
	f := &modelTestFake{called: make(chan struct{}, 16)}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.paths, f.auth, f.bodies = append(f.paths, r.URL.Path), append(f.auth, r.Header.Get("Authorization")), append(f.bodies, string(body))
		f.mu.Unlock()
		f.called <- struct{}{}
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *modelTestFake) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.paths)
}

const modelTestOK = `{"choices":[{"message":{"content":"OK"}}]}`

func modelTestCritic(url string) store.ModelSettings {
	return store.ModelSettings{CriticSet: true, Provider: "custom", Model: "critic-model", URL: url + "/v1", Key: "sk-synthetic-critic-key"}
}

func modelTestModels(s store.ModelSettings) *models {
	m := &models{}
	m.apply(s, false)
	return m
}

func askModelTest(t *testing.T, m *models, target string) memAnswer {
	t.Helper()
	return callMem(t, m.testHandler(), "POST", "/v2/settings/models/test", `{"target":"`+target+`"}`)
}

// wantModelTest checks an HTTP 200 answer: ok, and its error ("" = none).
func wantModelTest(t *testing.T, a memAnswer, target string, ok bool, errText string) {
	t.Helper()
	got, has := a.V["error"]
	if a.Code != 200 || a.V["ok"] != ok || a.V["target"] != target || has != (errText != "") || has && got != errText {
		t.Fatalf("%s: %d %s, want ok=%t error=%q", target, a.Code, a.Raw, ok, errText)
	}
	if _, isNumber := a.V["ms"].(float64); !isNumber {
		t.Fatalf("no ms: %s", a.Raw)
	}
}

func wantModelTestCode(t *testing.T, a memAnswer, status int, code string) {
	t.Helper()
	if a.Code != status || a.V["code"] != code {
		t.Fatalf("%d %s, want %d %s", a.Code, a.Raw, status, code)
	}
}

func TestModelTestRequests(t *testing.T) {
	f := newModelTestFake(t, 200, modelTestOK)
	m := modelTestModels(modelTestCritic(f.URL))
	const path = "/v2/settings/models/test"
	wantModelTestCode(t, callMem(t, m.testHandler(), "GET", path, ""), 405, "method_not_allowed")
	for _, body := range []string{"", `{"target":`, `{"target":1}`, `{"target":"` + strings.Repeat("x", 5000) + `"}`} {
		wantModelTestCode(t, callMem(t, m.testHandler(), "POST", path, body), 400, "bad_request")
	}
	for _, body := range []string{`{}`, `{"target":"other"}`} {
		wantModelTestCode(t, callMem(t, m.testHandler(), "POST", path, body), 400, "bad_target")
	}
	for _, target := range []string{"preprocess", "narrative"} {
		wantModelTestCode(t, askModelTest(t, m, target), 500, "store_failed") // no database
	}
	if f.calls() != 0 {
		t.Fatalf("%d calls for refused requests", f.calls())
	}
}

// Through the public server: the token is asked for, and the test is no
// settings change (an earlier delivery stays valid).
func TestModelTestRouteChangesNoSettings(t *testing.T) {
	f := newModelTestFake(t, 200, modelTestOK)
	st := &status{}
	server := observe.NewServer(nil)
	maint := &maintenance{mods: modelTestModels(modelTestCritic(f.URL)), server: server, status: st}
	call := wave3Server(t, server, newRelayBroker(), &hud{}, maint)
	const path, body = "/v2/settings/models/test", `{"target":"critic"}`
	if a := call("POST", path, body, ""); a.Code != 401 || f.calls() != 0 {
		t.Fatalf("without a token: %d, %d calls", a.Code, f.calls())
	}
	wantModelTestCode(t, call("GET", path, "", "wave3-token"), 405, "method_not_allowed")
	st.requests.mu.Lock()
	before := st.requests.settingsEpoch
	st.requests.mu.Unlock()
	wantModelTest(t, call("POST", path, body, "wave3-token"), "critic", true, "")
	wantModelTestCode(t, call("POST", path, `{"target":"no"}`, "wave3-token"), 400, "bad_target")
	st.requests.mu.Lock()
	defer st.requests.mu.Unlock()
	if st.requests.settingsEpoch != before {
		t.Fatalf("settings epoch %d -> %d", before, st.requests.settingsEpoch)
	}
}

func TestModelTestCritic(t *testing.T) {
	f := newModelTestFake(t, 200, modelTestOK)
	s := modelTestCritic(f.URL)
	maxTokens := 4321
	s.Options.MaxTokens = &maxTokens
	m := modelTestModels(s)
	a := askModelTest(t, m, "critic")
	wantModelTest(t, a, "critic", true, "")
	if a.V["model"] != "critic-model" || a.V["provider"] != "custom" || a.V["borrowed_critic"] != false || f.calls() != 1 {
		t.Fatalf("%s, %d calls", a.Raw, f.calls())
	}
	if !strings.Contains(f.bodies[0], modelTestPrompt) || !strings.Contains(f.bodies[0], "4321") || f.auth[0] != "Bearer sk-synthetic-critic-key" {
		t.Fatalf("sent %s with %q", f.bodies[0], f.auth[0])
	}

	blank := newModelTestFake(t, 200, `{"choices":[{"message":{"content":" \n"}}]}`)
	wantModelTest(t, askModelTest(t, modelTestModels(modelTestCritic(blank.URL)), "critic"), "critic", false, "no_answer")

	refused := newModelTestFake(t, 401, `{"error":"bad key sk-synthetic-critic-key"}`)
	a = askModelTest(t, modelTestModels(modelTestCritic(refused.URL)), "critic")
	if said, _ := a.V["error"].(string); a.Code != 200 || a.V["ok"] != false || !strings.Contains(said, "401") || strings.Contains(a.Raw, "sk-synthetic-critic-key") {
		t.Fatalf("401: %d %s", a.Code, a.Raw)
	}

	wantModelTestCode(t, askModelTest(t, modelTestModels(store.ModelSettings{CriticSet: true}), "critic"), 400, "critic_off")
	wantModelTestCode(t, askModelTest(t, modelTestModels(store.ModelSettings{}), "critic"), 400, "critic_off")
	wantModelTestCode(t, askModelTest(t, modelTestModels(store.ModelSettings{CriticSet: true, Provider: "openai", Model: "m"}), "critic"), 400, "key_required")
}

func TestModelTestDoesNotFollowRedirect(t *testing.T) {
	target := newModelTestFake(t, 200, modelTestOK)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/chat/completions", http.StatusFound)
	}))
	defer redirect.Close()
	a := askModelTest(t, modelTestModels(modelTestCritic(redirect.URL)), "critic")
	if a.Code != 200 || a.V["ok"] != false || a.V["error"] == nil || target.calls() != 0 {
		t.Fatalf("%d %s, %d calls at the redirect's target", a.Code, a.Raw, target.calls())
	}
}

type modelTestRelay func(context.Context, provider.HostRequest) (string, error)

func (f modelTestRelay) Call(ctx context.Context, r provider.HostRequest) (string, error) {
	return f(ctx, r)
}

func TestModelTestHostRelay(t *testing.T) {
	t.Cleanup(func() { provider.SetHostRelay(nil) })
	m := modelTestModels(store.ModelSettings{CriticSet: true, Provider: provider.HostProviderID, Model: "submodel"})
	var got provider.HostRequest
	provider.SetHostRelay(modelTestRelay(func(_ context.Context, r provider.HostRequest) (string, error) {
		got = r
		return "OK", nil
	}))
	a := askModelTest(t, m, "critic")
	wantModelTest(t, a, "critic", true, "")
	if got.Mode != "submodel" || got.Prompt != modelTestPrompt || a.V["model"] != "submodel" {
		t.Fatalf("relayed %+v: %s", got, a.Raw)
	}
	broker := newRelayBroker()
	broker.grace = 20 * time.Millisecond
	provider.SetHostRelay(broker)
	wantModelTest(t, askModelTest(t, m, "critic"), "critic", false, "host_relay_offline")
}

// With the critic's one lane taken the test waits, then goes before a
// background call that came first.
func TestModelTestWaitsInCriticGate(t *testing.T) {
	f := newModelTestFake(t, 200, modelTestOK)
	s := modelTestCritic(f.URL)
	s.CriticConcurrency = 1
	m := modelTestModels(s)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	release, err := m.criticGate().Acquire(ctx, provider.PriorityBackground)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	background := make(chan int, 1) // the calls made when it got its turn
	go func() {
		done, err := m.criticGate().Acquire(ctx, provider.PriorityBackground)
		if err != nil {
			background <- -1
			return
		}
		background <- f.calls()
		done()
	}()
	time.Sleep(50 * time.Millisecond)
	answer := make(chan memAnswer, 1)
	go func() { answer <- askModelTest(t, m, "critic") }()
	select {
	case <-f.called:
		t.Fatal("the test went over the critic's lanes")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	wantModelTest(t, <-answer, "critic", true, "")
	if n := <-background; n != 1 {
		t.Fatalf("the background call went with %d tests made, want 1", n)
	}
}

func modelTestEmbed(providerID, model, url string) store.ModelSettings {
	return store.ModelSettings{EmbedProvider: providerID, EmbedModel: model, EmbedURL: url + "/v1", EmbedKey: "synthetic-embed-key"}
}

// A user's own auth header shown back by the server is masked, in an answer
// that cannot be read (HTTP 200) as in a refusal.
func TestModelTestMasksExtraHeaders(t *testing.T) {
	const answer = `{"seen":"relay-token-1 pw9 opaque-value-77 \"q/\u0026-secret","pin":"123456","agent":"Bearer private-token-123","token":"private-token-123","count":8142,"flag":true}`
	for _, status := range []int{200, 401, 500} {
		f := newModelTestFake(t, status, answer)
		s := modelTestCritic(f.URL)
		s.Options.ExtraHeadersJSON = `{"X-Relay-Auth":"Bearer relay-token-1","X-Pass":"pw9","X-Trace":"opaque-value-77","X-Api-Secret":"\"q/&-secret","X-Pin":"123456","User-Agent":"Bearer private-token-123","X-Count":8142,"X-Flag":true}`
		a := askModelTest(t, modelTestModels(s), "critic")
		said, _ := a.V["error"].(string)
		if a.Code != 200 || a.V["ok"] != false || !strings.Contains(said, `"seen"`) || f.calls() != 1 {
			t.Fatalf("%d: %d %s, %d calls", status, a.Code, a.Raw, f.calls())
		}
		for _, secret := range []string{"relay-token-1", "pw9", "opaque-value-77", "-secret", "123456", "private-token-123", "8142"} {
			if strings.Contains(said, secret) {
				t.Errorf("%d: %q is shown: %s", status, secret, said)
			}
		}
		if status == 200 && !strings.Contains(said, `"flag":true`) {
			t.Errorf("true was masked: %s", said)
		}
	}
}

// A header value "*" is masked once, not again in the masks already made.
func TestModelTestMasksStarHeaderOnce(t *testing.T) {
	for _, status := range []int{200, 401, 500} {
		f := newModelTestFake(t, status, `{"seen":"*","pin":"123456"}`)
		s := modelTestCritic(f.URL)
		s.Options.ExtraHeadersJSON = `{"X-Star":"*","X-Star-Too":"*","X-Auth":"Bearer *","X-Pin":"123456"}`
		a := askModelTest(t, modelTestModels(s), "critic")
		said, _ := a.V["error"].(string)
		if a.Code != 200 || a.V["ok"] != false || !strings.Contains(said, `{"seen":"***","pin":"***"}`) || strings.Count(said, "*") != 6 || f.calls() != 1 {
			t.Fatalf("%d: %d, %d bytes, %d calls: %.300s", status, a.Code, len(said), f.calls(), said)
		}
	}
}

// Ollama's native address has a transport of its own.
func TestModelTestMasksExtraHeadersOllama(t *testing.T) {
	for _, status := range []int{200, 500} {
		f := newModelTestFake(t, status, `{"error":"seen private-token-123, pin 123456"}`)
		s := store.ModelSettings{CriticSet: true, Provider: "ollama", Model: "m", URL: f.URL}
		s.Options.ExtraHeadersJSON = `{"X-Pin":"123456","User-Agent":"Bearer private-token-123"}`
		a := askModelTest(t, modelTestModels(s), "critic")
		said, _ := a.V["error"].(string)
		if a.Code != 200 || a.V["ok"] != false || !strings.Contains(said, "seen ***, pin ***") || f.calls() != 1 || f.paths[0] != "/api/chat" {
			t.Fatalf("%d: %d %s, asked %v", status, a.Code, a.Raw, f.paths)
		}
	}
}

// One press is one call: a Flex failure is told, not sent again as Standard.
func TestModelTestFlexCallsOnce(t *testing.T) {
	f := newModelTestFake(t, 503, `{"error":{"message":"flex capacity unavailable"}}`)
	s := modelTestCritic(f.URL)
	fallback := true
	s.Options.ServiceTier, s.Options.FlexFallbackStandard = "flex", &fallback
	m := modelTestModels(s)
	a := askModelTest(t, m, "critic")
	if said, _ := a.V["error"].(string); a.Code != 200 || a.V["ok"] != false || !strings.Contains(said, "503") {
		t.Fatalf("%d %s", a.Code, a.Raw)
	}
	if f.calls() != 1 || !strings.Contains(f.bodies[0], `"service_tier":"flex"`) {
		t.Fatalf("%d calls: %v", f.calls(), f.bodies)
	}
	if kept := m.saved.Options.FlexFallbackStandard; kept == nil || !*kept {
		t.Fatal("the test changed the saved fallback")
	}
}

func TestModelTestEmbeddingDoesNotFollowRedirect(t *testing.T) {
	target := newModelTestFake(t, 200, `{"data":[{"index":0,"embedding":[1,2]}]}`)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirect.Close()
	for _, s := range []store.ModelSettings{modelTestEmbed("custom", "embed", redirect.URL), modelTestEmbed("voyageai", "voyage-4-large", redirect.URL), modelTestEmbed("voyageai", "voyage-context-3", redirect.URL)} {
		a := askModelTest(t, modelTestModels(s), "embedding")
		if a.Code != 200 || a.V["ok"] != false || a.V["error"] == nil || target.calls() != 0 {
			t.Fatalf("%s: %d %s, %d calls at the redirect's target", s.EmbedModel, a.Code, a.Raw, target.calls())
		}
	}
}

// The screen left while the model answers: the call to the provider ends too.
func TestModelTestCancelReachesProvider(t *testing.T) {
	called, gone := make(chan struct{}), make(chan bool, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		close(called)
		select {
		case <-r.Context().Done():
			gone <- true
		case <-time.After(5 * time.Second):
			gone <- false
		}
	}))
	defer server.Close()
	m := modelTestModels(modelTestCritic(server.URL))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w, done := httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(done)
		m.testHandler()(w, httptest.NewRequest("POST", "/v2/settings/models/test", strings.NewReader(`{"target":"critic"}`)).WithContext(ctx))
	}()
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("the provider was not called")
	}
	cancel()
	if !<-gone {
		t.Fatal("the provider's request went on")
	}
	<-done
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out["ok"] != false || out["error"] == nil {
		t.Fatalf("%s (%v)", w.Body, err)
	}
}

// The public server refuses an oversized body itself: the object here ends
// before the limit, so the handler's own reading would not see the rest.
func TestModelTestBodyLimit(t *testing.T) {
	f := newModelTestFake(t, 200, modelTestOK)
	server := observe.NewServer(nil)
	maint := &maintenance{mods: modelTestModels(modelTestCritic(f.URL)), server: server, status: &status{}}
	call := wave3Server(t, server, newRelayBroker(), &hud{}, maint)
	padded := func(size int) string {
		const body = `{"target":"critic"}`
		return body + strings.Repeat(" ", size-len(body))
	}
	for _, path := range []string{"/v2/settings/models/test", "/v2/settings/decision/test"} {
		wantModelTestCode(t, call("POST", path, padded(4097), "wave3-token"), 400, observe.CodeBadRequest)
	}
	if f.calls() != 0 {
		t.Fatalf("%d calls for a refused body", f.calls())
	}
	wantModelTest(t, call("POST", "/v2/settings/models/test", padded(4096), "wave3-token"), "critic", true, "")
}

type modelTestChatter func(context.Context) error

func (f modelTestChatter) Chat(ctx context.Context, _ string) (provider.Result, error) {
	return provider.Result{Content: "OK"}, f(ctx)
}

// The gate is chosen by the settings the connection was read from: a critic
// saved meanwhile does not let the earlier one's call past its lanes.
func TestModelTestGateFollowsSnapshot(t *testing.T) {
	earlier := store.ModelSettings{CriticSet: true, Provider: "custom", Model: "one", URL: "https://one.example.com/v1", CriticConcurrency: 1}
	later := earlier
	later.Model, later.URL = "two", "https://two.example.com/v1"
	m := modelTestModels(earlier)
	cfg, _, err := m.testChatConfig(earlier, "critic")
	if err != nil {
		t.Fatal(err)
	}
	m.apply(later, false)
	release, err := m.criticGate().Acquire(context.Background(), provider.PriorityBackground)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	calls := 0
	base := modelTestChatter(func(context.Context) error { calls++; return nil })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := m.interactiveChatWith(earlier, base, cfg).Chat(ctx, "x"); !errors.Is(err, context.DeadlineExceeded) || calls != 0 {
		t.Fatalf("past the critic's gate: %v, %d calls", err, calls)
	}
}

func TestModelTestEmbedding(t *testing.T) {
	const flat = `{"data":[{"index":0,"embedding":%s}]}`
	const grouped = `{"data":[{"index":0,"data":[{"index":0,"embedding":%s}]}]}`
	for _, tc := range []struct {
		name, provider, model, answer, vector, path, shown string
		dims                                               float64
	}{
		{"openai style", "custom", "embed", flat, "[0.1,0.2,0.3,0.4]", "/v1/embeddings", "custom:embed", 4},
		{"voyage", "voyageai", "voyage-4-large", flat, "[0.1,0.2,0.3,0.4]", "/v1/embeddings", "voyage-4-large", 4},
		{"voyage context", "voyageai", "voyage-context-3", grouped, "[0.1,0.2,0.3,0.4]", "/v1/contextualizedembeddings", "voyage-context-3", 4},
		{"empty", "custom", "embed", flat, "[]", "/v1/embeddings", "custom:embed", 0},
		{"zero", "custom", "embed", flat, "[0,0,0,0]", "/v1/embeddings", "custom:embed", 0},
		{"voyage empty", "voyageai", "voyage-4-large", flat, "[]", "/v1/embeddings", "voyage-4-large", 0},
		{"voyage context empty", "voyageai", "voyage-context-3", grouped, "[]", "/v1/contextualizedembeddings", "voyage-context-3", 0},
		{"voyage context zero", "voyageai", "voyage-context-3", grouped, "[0,0]", "/v1/contextualizedembeddings", "voyage-context-3", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newModelTestFake(t, 200, fmt.Sprintf(tc.answer, tc.vector))
			m := modelTestModels(modelTestEmbed(tc.provider, tc.model, f.URL))
			saved, embedder, vectors := m.saved, m.embedder, m.vectors
			a := askModelTest(t, m, "embedding")
			errText := ""
			if tc.dims == 0 {
				errText = "no_vector"
			}
			wantModelTest(t, a, "embedding", tc.dims > 0, errText)
			if a.V["dims"] != tc.dims || a.V["model"] != tc.shown || a.V["provider"] != tc.provider {
				t.Fatalf("%s", a.Raw)
			}
			if f.calls() != 1 || f.paths[0] != tc.path || f.auth[0] != "Bearer synthetic-embed-key" {
				t.Fatalf("asked %v", f.paths)
			}
			if !reflect.DeepEqual(m.saved, saved) || m.embedder != embedder || m.vectors != vectors {
				t.Fatal("the test changed the connection in use")
			}
		})
	}

	refused := newModelTestFake(t, 401, `{"error":"bad key synthetic-embed-key"}`)
	for _, s := range []store.ModelSettings{modelTestEmbed("custom", "embed", refused.URL), modelTestEmbed("voyageai", "voyage-context-3", refused.URL)} {
		a := askModelTest(t, modelTestModels(s), "embedding")
		if said, _ := a.V["error"].(string); a.Code != 200 || a.V["ok"] != false || !strings.Contains(said, "401") || strings.Contains(a.Raw, "synthetic-embed-key") {
			t.Fatalf("401: %d %s", a.Code, a.Raw)
		}
	}
	wantModelTestCode(t, askModelTest(t, modelTestModels(store.ModelSettings{EmbedProvider: "openai"}), "embedding"), 400, "key_required")
	wantModelTestCode(t, askModelTest(t, modelTestModels(store.ModelSettings{}), "embedding"), 400, "key_required")
}

func TestModelTestSearchableVector(t *testing.T) {
	nan, inf := float32(math.NaN()), float32(math.Inf(1))
	for _, vec := range [][]float32{nil, {}, {0, 0}, {1, nan}, {nan}, {inf, 1}, {1, -inf}} {
		if searchableVector(vec) {
			t.Errorf("%v taken as usable", vec)
		}
	}
	if !searchableVector([]float32{0, -0.5}) {
		t.Error("a usable vector refused")
	}
}

func TestModelTestWaitsInEmbeddingGate(t *testing.T) {
	f := newModelTestFake(t, 200, `{"data":[{"index":0,"embedding":[1,2]}]}`)
	s := modelTestEmbed("custom", "embed", f.URL)
	s.EmbedConcurrency = 1
	m := modelTestModels(s)
	release, err := m.embeddingGate().Acquire(context.Background(), provider.PriorityBackground)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	m.testHandler()(w, httptest.NewRequest("POST", "/v2/settings/models/test", strings.NewReader(`{"target":"embedding"}`)).WithContext(ctx))
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out["ok"] != false || out["error"] == nil || f.calls() != 0 {
		t.Fatalf("over the embedding lanes: %s (%v), %d calls", w.Body, err, f.calls())
	}
	release()
	wantModelTest(t, askModelTest(t, m, "embedding"), "embedding", true, "")
}

// modelTestRows is every table's rows counted, and the settings as stored.
func modelTestRows(t *testing.T, db *store.DB) map[string]string {
	t.Helper()
	raw := dbSQL(t, db)
	out := map[string]string{}
	read := func(query string, each func(func(...any) error) error) {
		t.Helper()
		rows, err := raw.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := each(rows.Scan); err != nil {
				t.Fatal(err)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	var tables []string
	read("SHOW TABLES", func(scan func(...any) error) error {
		var name string
		err := scan(&name)
		tables = append(tables, name)
		return err
	})
	if len(tables) == 0 {
		t.Fatal("no tables read")
	}
	for _, name := range tables {
		read("SELECT COUNT(*) FROM `"+name+"`", func(scan func(...any) error) error {
			var n string
			err := scan(&n)
			out["table "+name] = n
			return err
		})
	}
	read("SELECT name, value FROM settings", func(scan func(...any) error) error {
		var name, value string
		err := scan(&name, &value)
		out["setting "+name] = value
		return err
	})
	return out
}

// saveModelTestRole saves a role's connection, the role itself turned off.
func saveModelTestRole(t *testing.T, db *store.DB, box *secret.Box, target string, own bool, ai provider.Config) {
	t.Helper()
	var err error
	if target == "preprocess" {
		err = db.SetPreprocessSettings(box, store.PreprocessSettings{AIOwn: own, AI: ai}) // Mode "" = off
	} else {
		err = db.SetNarrativeSettings(box, store.NarrativeSettings{Chars: store.DefaultGuideChars, AIOwn: own, AI: ai}) // Level and Input "" = off
	}
	if err != nil {
		t.Fatal(err)
	}
}

// A role's own local model, not the critic's, waits its turn in the serialized
// models' gate; its host relay is asked, its own mode or the critic's.
func TestModelTestRoleGateAndRelayMariaDB(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { provider.SetHostRelay(nil) })
	var got provider.HostRequest
	provider.SetHostRelay(modelTestRelay(func(_ context.Context, r provider.HostRequest) (string, error) {
		got = r
		return "OK", nil
	}))
	for _, target := range []string{"preprocess", "narrative"} {
		t.Run(target, func(t *testing.T) {
			local := newModelTestFake(t, 200, modelTestOK)
			m := &models{db: db, box: box}
			m.apply(store.ModelSettings{CriticSet: true, Provider: provider.HostProviderID, Model: "otherAx"}, false)

			saveModelTestRole(t, db, box, target, true, provider.Config{Provider: "custom", Model: "own-model", URL: local.URL + "/v1"})
			release, err := m.llmGate().Acquire(context.Background(), provider.PriorityBackground)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			answer := make(chan memAnswer, 1)
			go func() { answer <- callMem(t, m.testHandler(), "POST", "/v2/settings/models/test", `{"target":"`+target+`"}`) }()
			select {
			case <-local.called:
				t.Fatal("the test went past the serialized models' gate")
			case <-time.After(150 * time.Millisecond):
			}
			release()
			wantModelTest(t, <-answer, target, true, "")

			for _, own := range []bool{true, false} {
				got = provider.HostRequest{}
				saveModelTestRole(t, db, box, target, own, provider.Config{Provider: provider.HostProviderID, Model: "submodel"})
				a := askModelTest(t, m, target)
				wantModelTest(t, a, target, true, "")
				mode := map[bool]string{true: "submodel", false: "otherAx"}[own]
				if got.Mode != mode || got.Prompt != modelTestPrompt || a.V["model"] != mode || a.V["borrowed_critic"] != !own {
					t.Fatalf("own=%t: relayed %+v: %s", own, got, a.Raw)
				}
			}
		})
	}
}

// The preprocessing AI and the publisher: their own saved connection, or the
// critic's, is tested whether or not the role is turned on, and nothing is
// written.
func TestModelTestRolesMariaDB(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	critic, own := newModelTestFake(t, 200, modelTestOK), newModelTestFake(t, 200, modelTestOK)
	ownAI := provider.Config{Provider: "custom", Model: "own-model", URL: own.URL + "/v1", Key: "synthetic-own-key"}
	embed := newModelTestFake(t, 200, `{"data":[{"index":0,"embedding":[1,2,3,4]}]}`)
	for _, target := range []string{"preprocess", "narrative"} {
		t.Run(target, func(t *testing.T) {
			save := func(isOwn bool, ai provider.Config) {
				t.Helper()
				saveModelTestRole(t, db, box, target, isOwn, ai)
			}
			s := modelTestCritic(critic.URL)
			s.EmbedProvider, s.EmbedModel, s.EmbedURL, s.EmbedKey = "custom", "embed", embed.URL+"/v1", "synthetic-embed-key"
			m := &models{db: db, box: box}
			m.apply(s, false)

			save(true, ownAI)
			before := modelTestRows(t, db)
			criticCalls, ownCalls := critic.calls(), own.calls()
			a := askModelTest(t, m, target)
			wantModelTest(t, a, target, true, "")
			if a.V["model"] != "own-model" || a.V["borrowed_critic"] != false || own.calls() != ownCalls+1 || critic.calls() != criticCalls {
				t.Fatalf("own connection: %s", a.Raw)
			}
			wantModelTest(t, askModelTest(t, m, "embedding"), "embedding", true, "")
			if after := modelTestRows(t, db); !reflect.DeepEqual(after, before) {
				t.Fatalf("the tests wrote:\n%v\n%v", before, after)
			}

			save(false, ownAI)
			a = askModelTest(t, m, target)
			wantModelTest(t, a, target, true, "")
			if a.V["model"] != "critic-model" || a.V["borrowed_critic"] != true || own.calls() != ownCalls+1 || critic.calls() != criticCalls+1 {
				t.Fatalf("the critic's connection: %s", a.Raw)
			}

			refused := func(m *models, code string, borrowed bool) {
				t.Helper()
				a := askModelTest(t, m, target)
				wantModelTestCode(t, a, 400, code)
				if a.V["status"] != "error" || (a.V["borrowed_critic"] == true) != borrowed {
					t.Fatalf("%s, want borrowed=%t", a.Raw, borrowed)
				}
			}
			refused(&models{db: db, box: box}, "ai_off", true) // no critic to borrow
			keyless := &models{db: db, box: box}
			keyless.apply(store.ModelSettings{CriticSet: true, Provider: "openai", Model: "m"}, false)
			refused(keyless, "key_required", true)
			save(true, provider.Config{})
			refused(m, "ai_off", false)
			save(true, provider.Config{Provider: "openai", Model: "m"})
			refused(m, "key_required", false)
		})
	}
}
