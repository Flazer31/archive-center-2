package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeSystemOne answers like Ollama's /v1/systemone: noul = 0.9 for ids
// ending in "y", 0.1 otherwise; a request with more than limit questions is
// refused as too long, as the real service does past 65,536 tokens.
type fakeSystemOne struct {
	mu       sync.Mutex
	limit    int
	requests []map[string]any
	auth     []string
	choice   bool // answer as TypeSafe choice
}

func (f *fakeSystemOne) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.requests = append(f.requests, body)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.mu.Unlock()
	if r.URL.Path != "/v1/systemone" {
		http.Error(w, "not found", 404)
		return
	}
	qs, _ := body["questions"].(map[string]any)
	if f.limit > 0 && len(qs) > f.limit {
		w.WriteHeader(400)
		fmt.Fprintf(w, `{"error":"Request requires %d tokens; the maximum is 65536"}`, 60000+len(qs)*100)
		return
	}
	answers := map[string]any{}
	for id := range qs {
		p := 0.1
		if strings.HasSuffix(id, "y") {
			p = 0.9
		}
		if f.choice {
			answers[id] = map[string]any{"type": "choice", "choice": "yes", "probabilities": map[string]float64{"yes": p, "no": 1 - p}, "confidence": 0.5}
		} else {
			answers[id] = map[string]any{"type": "noul", "noul": p}
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"model": body["model"], "answers": answers, "usage": map[string]any{"input_tokens": 10 * len(qs), "output_tokens": 0}})
}

func questions(n int) []Question {
	var qs []Question
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("q%03d", i)
		if i%3 == 0 {
			id += "y"
		}
		qs = append(qs, Question{ID: id, Text: "필요한가? " + id, Yes: "필요", No: "불필요"})
	}
	return qs
}

func TestDecisionNonLength400DoesNotSplit(t *testing.T) {
	qs := questions(4)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			State     string
			Questions map[string]struct {
				Type, Instructions string
				Criteria           map[string]string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != "POST" || r.URL.Path != "/v1/systemone" || body.State != "state" || len(body.Questions) != len(qs) {
			t.Errorf("unexpected request: %+v %v", body, err)
		}
		for _, q := range qs {
			got, ok := body.Questions[q.ID]
			if !ok || got.Type != "noul" || got.Instructions != q.Text || got.Criteria["true"] != q.Yes || got.Criteria["false"] != q.No {
				t.Errorf("question %s: %+v", q.ID, got)
			}
		}
		http.Error(w, "prohibited_content", 400)
	}))
	defer srv.Close()
	d, err := NewDecider(DecisionConfig{Provider: "ollama", URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.Ask(context.Background(), "state", qs)
	if err == nil || !strings.Contains(err.Error(), "prohibited_content") || len(a.Yes) != 0 || calls.Load() != 1 || a.Rejected != 0 || a.Calls != 0 {
		t.Fatalf("non-length 400: %+v err %v wire %d", a, err, calls.Load())
	}
}

// No live Gateway request: exercise the existing generic System One path.
func TestDecisionVercel(t *testing.T) {
	p, ok := FindDecision("vercel")
	if !ok || p.Label != "Vercel AI Gateway (Microsoft Decision, API 키)" || p.DefaultURL != "https://ai-gateway.vercel.sh/typesafe" || p.DefaultModel != "microsoft/decision-1.1" || p.KeyOptional {
		t.Fatalf("registration: %+v %v", p, ok)
	}
	if _, err := NewDecider(DecisionConfig{Provider: "vercel"}); !errors.Is(err, ErrDecisionNoKey) {
		t.Fatalf("missing key: %v", err)
	}
	const key = "fake-vercel-secret"
	d, err := NewDecider(DecisionConfig{Provider: "vercel", Key: key})
	if err != nil || d.endpoint != p.DefaultURL+"/v1/systemone" || d.Model() != p.DefaultModel {
		t.Fatalf("defaults: %+v %v", d, err)
	}
	for _, suffix := range []string{"/typesafe", "/typesafe/v1", "/typesafe/v1/systemone"} {
		t.Run(strings.ReplaceAll(strings.Trim(suffix, "/"), "/", "_"), func(t *testing.T) {
			var calls atomic.Int32
			qs := questions(3)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := calls.Add(1)
				var body struct {
					Model, State string
					Questions    map[string]struct {
						Type, Instructions string
						Criteria           map[string]string
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != "POST" || r.URL.Path != "/typesafe/v1/systemone" || r.Header.Get("Authorization") != "Bearer "+key || body.Model != p.DefaultModel || body.State != "test state" || len(body.Questions) != len(qs) {
					t.Errorf("unexpected request: %+v %v", body, err)
					http.Error(w, "unexpected", 500)
					return
				}
				answers := map[string]any{}
				for _, q := range qs {
					got, ok := body.Questions[q.ID]
					if !ok || got.Type != "noul" || got.Instructions != q.Text || got.Criteria["true"] != q.Yes || got.Criteria["false"] != q.No {
						t.Errorf("question %s: %+v", q.ID, got)
					}
					answers[q.ID] = map[string]any{"type": "noul", "noul": 0.25}
				}
				if call == 2 {
					http.Error(w, "bad key "+key, 401)
					return
				}
				if call != 1 {
					t.Errorf("unexpected call %d", call)
				}
				json.NewEncoder(w).Encode(map[string]any{"model": p.DefaultModel, "answers": answers, "usage": map[string]int{"input_tokens": 37}})
			}))
			defer srv.Close()
			d, err := NewDecider(DecisionConfig{Provider: "vercel", URL: srv.URL + suffix, Key: key})
			if err != nil {
				t.Fatal(err)
			}
			a, err := d.Ask(context.Background(), "test state", qs)
			if err != nil || len(a.Yes) != len(qs) || a.InputTokens != 37 || a.Model != p.DefaultModel || a.Calls != 1 {
				t.Fatalf("answer: %+v %v", a, err)
			}
			for _, q := range qs {
				if a.Yes[q.ID] != 0.25 {
					t.Errorf("answer %s: %v", q.ID, a.Yes[q.ID])
				}
			}
			_, err = d.Ask(context.Background(), "test state", qs)
			if err == nil || strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "bad key") || calls.Load() != 2 {
				t.Fatalf("masked failure: %v calls %d", err, calls.Load())
			}
		})
	}
}

func TestDecisionAskBatchesAndSplits(t *testing.T) {
	f := &fakeSystemOne{limit: 40}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d, err := NewDecider(DecisionConfig{Provider: "ollama", URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if d.Model() != "clef-2:cloud" {
		t.Fatalf("default model %q", d.Model())
	}
	qs := questions(130)
	a, err := d.Ask(context.Background(), "[직전 두 턴]\n대화", qs)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Yes) != 130 {
		t.Fatalf("answered %d of 130", len(a.Yes))
	}
	for _, q := range qs {
		want := 0.1
		if strings.HasSuffix(q.ID, "y") {
			want = 0.9
		}
		if a.Yes[q.ID] != want {
			t.Fatalf("%s: %v", q.ID, a.Yes[q.ID])
		}
	}
	// 130 = 64 + 64 + 2: the two 64s are refused (over 40) and asked in 32s
	if a.Rejected != 2 || a.Calls != 5 || a.InputTokens != 1300 {
		t.Fatalf("calls %d rejected %d tokens %d", a.Calls, a.Rejected, a.InputTokens)
	}
	r := f.requests[0]
	q := r["questions"].(map[string]any)["q000y"].(map[string]any)
	if r["model"] != "clef-2:cloud" || r["state"] != "[직전 두 턴]\n대화" || q["type"] != "noul" || q["criteria"].(map[string]any)["true"] != "필요" {
		t.Fatalf("request shape %v", r)
	}
	if f.auth[0] != "" {
		t.Fatalf("a local Ollama without a key sends no Authorization: %q", f.auth[0])
	}
}

func TestDecisionOllamaDefaultAndExplicitModels(t *testing.T) {
	for _, tc := range []struct{ provider, model, want string }{
		{"ollama", "clef:cloud", "clef:cloud"},
		{"ollama_cloud", "", "clef-2"},
		{"ollama_cloud", "clef", "clef"},
	} {
		d, err := NewDecider(DecisionConfig{Provider: tc.provider, Model: tc.model, Key: "test-key"})
		if err != nil {
			t.Fatal(err)
		}
		if got := d.Model(); got != tc.want {
			t.Errorf("%s model %q resolved to %q, want %q", tc.provider, tc.model, got, tc.want)
		}
	}
}

func TestDecisionTypeSafeAndKeys(t *testing.T) {
	f := &fakeSystemOne{choice: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	if _, err := NewDecider(DecisionConfig{Provider: "typesafe", URL: srv.URL}); !errors.Is(err, ErrDecisionNoKey) {
		t.Fatalf("typesafe without a key: %v", err)
	}
	if _, err := NewDecider(DecisionConfig{Provider: "ollama_cloud"}); !errors.Is(err, ErrDecisionNoKey) {
		t.Fatalf("ollama.com without a key: %v", err)
	}
	if _, err := NewDecider(DecisionConfig{Provider: "nope", Key: "k"}); !errors.Is(err, ErrDecisionUnknown) {
		t.Fatalf("unknown: %v", err)
	}
	d, err := NewDecider(DecisionConfig{Provider: "typesafe", URL: srv.URL + "/v1/systemone", Key: "sk-secret-123"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.Ask(context.Background(), "s", questions(3))
	if err != nil || a.Yes["q000y"] != 0.9 || a.Yes["q001"] != 0.1 {
		t.Fatalf("choice answers %v %v", a.Yes, err)
	}
	if q := f.requests[0]["questions"].(map[string]any)["q000y"].(map[string]any); q["type"] != "choice" || q["criteria"].(map[string]any)["yes"] != "필요" {
		t.Fatalf("typesafe asks a yes/no choice: %v", q)
	}
	if f.auth[0] != "Bearer sk-secret-123" || f.requests[0]["model"] != "jev-1.13.0" {
		t.Fatalf("auth %q model %v", f.auth[0], f.requests[0]["model"])
	}
	// a failure other than length is reported, with the key masked
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"error":"bad key sk-secret-123"}`)
	}))
	defer bad.Close()
	d2, _ := NewDecider(DecisionConfig{Provider: "typesafe", URL: bad.URL, Key: "sk-secret-123"})
	a, err = d2.Ask(context.Background(), "s", questions(2))
	if err == nil || strings.Contains(err.Error(), "sk-secret-123") || len(a.Yes) != 0 || a.Calls != 0 {
		t.Fatalf("unauthorized: %v %+v", err, a)
	}
}

// A body read error is masked, a redirect is not followed so the key
// goes nowhere else.
func TestDecisionReview16(t *testing.T) {
	const key = "sk-review16-secret"
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, _ := w.(http.Hijacker)
		conn, buf, _ := hj.Hijack()
		defer conn.Close()
		// a chunked body whose trailer line is not a header: the read fails
		// with that line (the key) in its text
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n" + r.Header.Get("Authorization") + "\r\n\r\n")
		buf.Flush()
	}))
	defer broken.Close()
	d, _ := NewDecider(DecisionConfig{Provider: "typesafe", URL: broken.URL, Key: key})
	_, err := d.Ask(context.Background(), "s", questions(1))
	if err == nil || strings.Contains(err.Error(), key) {
		t.Fatalf("read error: %v", err)
	}

	var gotAuth atomic.Value
	gotAuth.Store("")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		fmt.Fprint(w, `{"answers":{"q000y":{"type":"noul","noul":0.9}}}`)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/systemone", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	d, _ = NewDecider(DecisionConfig{Provider: "typesafe", URL: redirect.URL, Key: key})
	a, err := d.Ask(context.Background(), "s", questions(1))
	if err == nil || len(a.Yes) != 0 || gotAuth.Load() != "" {
		t.Fatalf("redirect followed: %v %+v auth %q", err, a, gotAuth.Load())
	}
}

// Gemini Decision (1.3): the Decisions API path under the AI Studio address,
// the key in x-goog-api-key (no bearer), the state as input, yes/no as noul
// with true_description and false_description, P(yes) read from noul and
// the tokens from total_input_tokens. A missing key is refused before any
// call.
func TestDecisionGemini(t *testing.T) {
	var got []map[string]any
	var paths, keys, bearers []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body)
		paths = append(paths, r.URL.Path)
		keys = append(keys, r.Header.Get("x-goog-api-key"))
		bearers = append(bearers, r.Header.Get("Authorization"))
		answers := map[string]any{}
		qs, _ := body["questions"].(map[string]any)
		for id := range qs {
			p := 0.1
			if strings.HasSuffix(id, "y") {
				p = 0.9
			}
			answers[id] = map[string]any{"type": "noul", "noul": p, "confidence": 0.9}
		}
		json.NewEncoder(w).Encode(map[string]any{"answers": answers, "usage": map[string]any{"total_input_tokens": 42, "total_output_tokens": 0, "total_tokens": 42}})
	}))
	defer s.Close()
	p, ok := FindDecision("gemini")
	if !ok || p.KeyOptional || p.DefaultModel != "gemini-decision-1" || p.DefaultURL != "https://generativelanguage.googleapis.com/v1beta" {
		t.Fatalf("gemini info %+v", p)
	}
	if _, err := NewDecider(DecisionConfig{Provider: "gemini"}); !errors.Is(err, ErrDecisionNoKey) {
		t.Fatalf("no key: %v", err)
	}
	for _, u := range []string{s.URL + "/v1beta", s.URL + "/v1beta/decisions/"} {
		d, err := NewDecider(DecisionConfig{Provider: "gemini", URL: u, Key: " g-key "})
		if err != nil {
			t.Fatal(err)
		}
		a, err := d.Ask(context.Background(), "장면", []Question{{ID: "M1y", Text: "관계없는가?", Yes: "관계없다", No: "관계있다"}, {ID: "M2", Text: "q2", Yes: "y2", No: "n2"}})
		if err != nil {
			t.Fatal(err)
		}
		if a.Yes["M1y"] != 0.9 || a.Yes["M2"] != 0.1 || a.InputTokens != 42 || a.Model != "gemini-decision-1" || a.Calls != 1 {
			t.Fatalf("answers %+v", a)
		}
	}
	for i := range got {
		b := got[i]
		q := b["questions"].(map[string]any)["M1y"].(map[string]any)
		c := q["criteria"].(map[string]any)
		if paths[i] != "/v1beta/decisions" || keys[i] != "g-key" || bearers[i] != "" || b["input"] != "장면" || b["state"] != nil || b["model"] != "gemini-decision-1" ||
			q["type"] != "noul" || q["instructions"] != "관계없는가?" || c["true_description"] != "관계없다" || c["false_description"] != "관계있다" || c["true"] != nil {
			t.Fatalf("request %d %s %+v", i, paths[i], b)
		}
	}
}

// OpenRouter (1.3): its alpha Decisions API at <base>/decisions takes the
// System One envelope (state, noul criteria true/false) with a bearer key;
// Gemini Decision is the default model; a refused question stays unanswered.
func TestDecisionOpenRouter(t *testing.T) {
	var got []map[string]any
	var paths, bearers, gkeys []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body)
		paths = append(paths, r.URL.Path)
		bearers = append(bearers, r.Header.Get("Authorization"))
		gkeys = append(gkeys, r.Header.Get("x-goog-api-key"))
		fmt.Fprintf(w, `{"id":"gen-1","model":%q,"provider":"Google AI Studio","answers":{"M1y":{"type":"noul","noul":0.8},"M2":{"type":"refusal"}},"usage":{"input_tokens":37,"output_tokens":0,"cost":0.0000037}}`, body["model"])
	}))
	defer s.Close()
	p, ok := FindDecision("openrouter")
	if !ok || p.KeyOptional || p.DefaultModel != "google/gemini-decision-1" || p.DefaultURL != "https://openrouter.ai/api/alpha" {
		t.Fatalf("openrouter info %+v", p)
	}
	if _, err := NewDecider(DecisionConfig{Provider: "openrouter"}); !errors.Is(err, ErrDecisionNoKey) {
		t.Fatalf("no key: %v", err)
	}
	for _, u := range []string{s.URL + "/api/alpha", s.URL + "/api/alpha/decisions/"} {
		d, err := NewDecider(DecisionConfig{Provider: "openrouter", URL: u, Key: " or-key "})
		if err != nil {
			t.Fatal(err)
		}
		a, err := d.Ask(context.Background(), "장면", []Question{{ID: "M1y", Text: "관계없는가?", Yes: "관계없다", No: "관계있다"}, {ID: "M2", Text: "q2", Yes: "y2", No: "n2"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, answered := a.Yes["M2"]; a.Yes["M1y"] != 0.8 || answered || a.InputTokens != 37 || a.Model != "google/gemini-decision-1" || a.Calls != 1 {
			t.Fatalf("answers %+v", a)
		}
	}
	for i := range got {
		b := got[i]
		q := b["questions"].(map[string]any)["M1y"].(map[string]any)
		c := q["criteria"].(map[string]any)
		if paths[i] != "/api/alpha/decisions" || bearers[i] != "Bearer or-key" || gkeys[i] != "" || b["state"] != "장면" || b["input"] != nil || b["model"] != "google/gemini-decision-1" ||
			q["type"] != "noul" || q["instructions"] != "관계없는가?" || c["true"] != "관계없다" || c["false"] != "관계있다" || c["true_description"] != nil {
			t.Fatalf("request %d %s %+v", i, paths[i], b)
		}
	}
}

func TestDecisionSubQ(t *testing.T) {
	p, ok := FindDecision("subq")
	if !ok || p.DefaultURL != "https://api.subq.ai" || p.DefaultModel != "subq-snap-1.3" || p.KeyOptional {
		t.Fatalf("SubQ defaults: %+v", p)
	}
	d, err := NewDecider(DecisionConfig{Provider: "subq", Key: "snap-key"})
	if err != nil {
		t.Fatal(err)
	}
	_, endpoint, model := d.Connection()
	if endpoint != "https://api.subq.ai/v1/systemone" || model != "subq-snap-1.3" {
		t.Fatal(endpoint, model)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if r.Method != "POST" || r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer snap-key" || body["model"] != "subq-snap-1.3" || body["state"] != "scene" {
			t.Errorf("request: %s %s %+v", r.Method, r.URL.Path, body)
		}
		q := body["questions"].(map[string]any)["q1"].(map[string]any)
		criteria := q["criteria"].(map[string]any)
		if q["type"] != "noul" || q["instructions"] != "here?" || criteria["true"] != "yes" || criteria["false"] != "no" {
			t.Errorf("question: %+v", q)
		}
		fmt.Fprint(w, `{"answers":{"q1":{"type":"noul","noul":0.9}}}`)
	}))
	defer srv.Close()
	d, err = NewDecider(DecisionConfig{Provider: "subq", URL: srv.URL, Key: "snap-key"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.Ask(context.Background(), "scene", []Question{{ID: "q1", Text: "here?", Yes: "yes", No: "no"}})
	if err != nil || a.Yes["q1"] != 0.9 {
		t.Fatal(a, err)
	}
}
