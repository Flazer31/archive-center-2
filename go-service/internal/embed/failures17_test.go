package embed

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
)

// The in-memory store makes the provider/fitting contract executable without
// MariaDB. Keys are computed before fitting and must survive every retry.
type failureStore17 struct {
	known   memory.Known
	source  memory.Source
	docs    map[string]string
	vectors map[string][]float32
}

func (s *failureStore17) KnownOf([]int64) (memory.Known, error)                    { return s.known, nil }
func (s *failureStore17) DocumentNames(int64, []string) (map[string]string, error) { return nil, nil }
func (s *failureStore17) JobSources([]int64) (map[int64]memory.Source, error) {
	return map[int64]memory.Source{1: s.source}, nil
}
func (s *failureStore17) SetSpaceDocHashes(_ string, h map[string]string, _ map[string]int64) error {
	s.docs = h
	return nil
}
func (s *failureStore17) HaveEmbeddings(_ string, h []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, k := range h {
		out[k] = s.vectors[k] != nil
	}
	return out, nil
}
func (s *failureStore17) SaveEmbeddings(_ string, h []string, v [][]float32) error {
	for i, k := range h {
		s.vectors[k] = v[i]
	}
	return nil
}
func fixture17(bodies ...string) *failureStore17 {
	s := &failureStore17{vectors: map[string][]float32{}, source: memory.Source{Members: []memory.SourceMember{{Data: strings.Repeat("context", 150)}}}}
	for i, b := range bodies {
		s.known.Memories = append(s.known.Memories, memory.KnownMemory{ID: fmt.Sprintf("M%d", i+1), Job: 1, Memory: memory.Memory{Kind: "fact", Body: b}})
	}
	return s
}
func checkVectors17(t *testing.T, s *failureStore17, original map[string]string) {
	t.Helper()
	if !reflect.DeepEqual(s.docs, original) {
		t.Fatalf("fitting changed original ID/hash mapping: %v != %v", s.docs, original)
	}
	for _, m := range s.known.Memories {
		v := s.vectors[original[m.ID]]
		want := float32(len([]rune(memory.DocText(m, nil))))
		if len(v) != 2 || v[0] != want {
			t.Fatalf("%s: vector %v, want text length %v", m.ID, v, want)
		}
	}
}

func TestFailures17Fitting(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		limit, requests, shortened int
		bodies                     []string
	}{
		{"context_zero", 40, 5, 4, []string{"first", "second longer"}},
		{"context_half", 600, 2, 1, []string{"first", "second longer"}},
		{"combined", 32000, 7, 4, []string{strings.Repeat("a", 17000), strings.Repeat("b", 18000)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture17(tc.bodies...)
			original, err := Documents(s, "voyage-context-4", []int64{1})
			if err != nil {
				t.Fatal(err)
			}
			f := &limitedContext{limit: tc.limit}
			srv := f.server(t)
			defer srv.Close()
			v := provider.Voyage{URL: srv.URL, Model: "voyage-context-4", HTTP: srv.Client()}
			r, err := Index(context.Background(), s, v, v.Model, []int64{1}, 64)
			if err != nil || r.Requests != tc.requests || r.Shortened != tc.shortened || r.Embedded != len(tc.bodies) {
				t.Fatalf("%+v %v sizes=%v", r, err, f.sizes)
			}
			checkVectors17(t, s, original)
			// Three actual halvings, then no context; splitting begins only
			// after that context-free request has also been rejected.
			memSize := 0
			for _, m := range s.known.Memories {
				memSize += len([]rune(memory.DocText(m, nil)))
			}
			for i, keep := range []int{1050, 525, 262, 131, 0} {
				if i >= min(tc.requests, 5) {
					break
				}
				if f.sizes[i] != memSize+keep {
					t.Fatalf("request %d: context was not halved: %v", i+1, f.sizes)
				}
			}
			if r, err := Index(context.Background(), s, v, v.Model, []int64{1}, 64); err != nil || r.Requests != 0 || r.Reused != len(tc.bodies) {
				t.Fatalf("reuse: %+v %v", r, err)
			}
		})
	}
}

func TestFailures17StopsAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		rejected bool
	}{
		{"single", 400, true}, {"auth401", 401, true}, {"auth403", 403, true},
		{"server500", 500, false}, {"server503", 503, false}, {"rate429", 429, false}, {"connection", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture17("original memory")
			if tc.name == "single" {
				s = fixture17(strings.Repeat("x", 33000))
				s.source = memory.Source{}
			}
			original, err := Documents(s, "voyage-context-4", []int64{1})
			if err != nil {
				t.Fatal(err)
			}
			f := &limitedContext{status: tc.code, limit: 100000}
			srv := f.server(t)
			defer srv.Close()
			v := provider.Voyage{URL: srv.URL, Model: "voyage-context-4", HTTP: srv.Client()}
			if tc.name == "connection" {
				srv.Close()
			}
			r, err := Index(context.Background(), s, v, v.Model, []int64{1}, 64)
			if err == nil || provider.Rejected(err) != tc.rejected || r.Requests != 1 || r.Shortened != 0 || r.Embedded != 0 || len(s.vectors) != 0 {
				t.Fatalf("failure: %+v %v", r, err)
			}
			if !reflect.DeepEqual(s.docs, original) {
				t.Fatal("failure changed original hashes")
			}
			// A later run uses the same memories and original keys.
			good := (&limitedContext{limit: 100000}).server(t)
			defer good.Close()
			v.URL, v.HTTP = good.URL, good.Client()
			r, err = Index(context.Background(), s, v, v.Model, []int64{1}, 64)
			if err != nil || r.Requests != 1 || r.Embedded != 1 {
				t.Fatalf("recovery: %+v %v", r, err)
			}
			checkVectors17(t, s, original)
		})
	}
}

func TestFailures17SplitsBelowRuneLimit(t *testing.T) {
	s := fixture17(strings.Repeat("a", 30), strings.Repeat("b", 40), strings.Repeat("c", 50), strings.Repeat("d", 60))
	s.source = memory.Source{}
	memSize := 0
	for _, m := range s.known.Memories {
		memSize += len([]rune(memory.DocText(m, nil)))
	}
	if memSize != 200 || memSize >= documentLimit {
		t.Fatalf("fixture size %d must be 200 and below documentLimit %d", memSize, documentLimit)
	}
	original, err := Documents(s, "voyage-context-4", []int64{1})
	if err != nil {
		t.Fatal(err)
	}
	f := &limitedContext{limit: 120}
	srv := f.server(t)
	defer srv.Close()
	v := provider.Voyage{URL: srv.URL, Model: "voyage-context-4", HTTP: srv.Client()}
	r, err := Index(context.Background(), s, v, v.Model, []int64{1}, 64)
	if err != nil || r.Requests != 3 || r.Shortened != 0 || r.Embedded != 4 {
		t.Fatalf("index: %+v %v sizes=%v", r, err, f.sizes)
	}
	if !reflect.DeepEqual(f.sizes, []int{200, 80, 120}) {
		t.Fatalf("split sizes: %v", f.sizes)
	}
	checkVectors17(t, s, original)
}

func TestFailures17ShortBatchRefusalSplitting(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		split      bool
	}{
		{"413", "refused", http.StatusRequestEntityTooLarge, true},
		{"token", "TOKEN budget reached", 400, false},
		{"length", "invalid LENGTH", 400, false},
		{"size", "document SIZE", 400, false},
		{"access_token", "invalid access token", 400, false},
		{"max_tokens", "MAX TOKENS reached", 400, true},
		{"max_tokens_parameter", "MAX_TOKENS reached", 400, true},
		{"token_limit", "TOKEN LIMIT reached", 400, true},
		{"tokens_limit", "TOKENS LIMIT reached", 400, true},
		{"context_length", "CONTEXT LENGTH exceeded", 400, true},
		{"input_length", "INPUT LENGTH", 400, true},
		{"payload", "PAYLOAD", 400, true},
		{"content_length", "CONTENT LENGTH", 400, true},
		{"limit", "input LIMIT", 400, true},
		{"too_large", "TOO LARGE", 400, true},
		{"too_long", "TOO LONG", 400, true},
		{"exceed", "input EXCEEDS capacity", 400, true},
		{"maximum", "MAXIMUM input", 400, true},
		{"model", "invalid model", 400, false},
		{"bad_request", "bad request", 400, false},
		{"401", "token limit exceeded", 401, false},
		{"403", "size limit exceeded", 403, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &limitedContext{status: tc.status, body: tc.body}
			srv := f.server(t)
			defer srv.Close()
			v := provider.Voyage{URL: srv.URL, Model: "voyage-context-4", HTTP: srv.Client()}
			var r Report
			_, err := embedFitted(context.Background(), v, nil, 0, []string{"first", "second"}, &r)
			wantRequests := 1
			if tc.split {
				wantRequests = 2 // The first single-memory half must stop on its refusal.
			}
			if !provider.Rejected(err) || r.Requests != wantRequests || r.Shortened != 0 {
				t.Fatalf("refusal: %+v %v, want %d requests", r, err, wantRequests)
			}
		})
	}
}

func TestFailures17NonSizeRefusalWithContext(t *testing.T) {
	for _, body := range []string{"invalid model", "invalid access token", "bad request"} {
		t.Run(body, func(t *testing.T) {
			s := fixture17("first", "second")
			f := &limitedContext{status: http.StatusBadRequest, body: body}
			srv := f.server(t)
			defer srv.Close()
			v := provider.Voyage{URL: srv.URL, Model: "voyage-context-4", HTTP: srv.Client()}
			r, err := Index(context.Background(), s, v, v.Model, []int64{1}, 64)
			if !provider.Rejected(err) || r.Requests != 1 || r.Shortened != 0 {
				t.Fatalf("refusal with context: %+v %v", r, err)
			}
		})
	}
}

var _ Store = (*failureStore17)(nil)
