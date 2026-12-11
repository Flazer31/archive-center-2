package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"archivecenter2/goservice/internal/embed"
	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/secret"
	"archivecenter2/goservice/internal/store"
)

func TestStatusEmbed17FailureAndRecovery(t *testing.T) {
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	w := generate.NewWorker(db, nil, "", time.Minute)
	m := &models{db: db, box: box, worker: w, flagEmbed: "voyage-context-4", flagRetries: 3}
	m.apply(store.ModelSettings{Retries: store.DefaultRetries}, false)
	if code, _, raw := callModels(t, m.handler(), "POST", `{"embedding":{"key":"test-key"}}`); code != 200 {
		t.Fatal(raw)
	}
	st := newStatus(db, m, w)
	for _, tc := range []struct {
		name     string
		code     int
		rejected bool
	}{
		{"single", 400, true}, {"auth401", 401, true}, {"auth403", 403, true},
		{"server500", 500, false}, {"server503", 503, false}, {"rate429", 429, false}, {"connection", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := memory.Source{Session: "chat:status17-" + tc.name, Turn: 1}
			body := "original memory " + tc.name
			if tc.name == "single" {
				body = strings.Repeat("x", 33000)
			} else {
				src.Members = []memory.SourceMember{{Data: strings.Repeat("context", 150)}}
			}
			j, err := db.JobFor(src)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.SaveGeneration(j, store.Generation{Output: memory.Output{Memories: []memory.Memory{{ID: "m1", Kind: "fact", Body: body}}}}); err != nil {
				t.Fatal(err)
			}
			jobs := []int64{j.ID}
			original, err := embed.Documents(db, "voyage-context-4", jobs)
			if err != nil {
				t.Fatal(err)
			}
			var code atomic.Int32
			code.Store(int32(tc.code))
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c := int(code.Load()); c != 0 {
					w.WriteHeader(c)
					switch c {
					case 400:
						fmt.Fprint(w, `{"detail":"The total number of tokens must not exceed 32,000."}`)
					case 401, 403:
						fmt.Fprint(w, `{"detail":"Invalid API key or permission denied."}`)
					default:
						fmt.Fprint(w, `{"detail":"test service unavailable"}`)
					}
					return
				}
				var req struct {
					Inputs [][]string `json:"inputs"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				var rows []map[string]any
				for i, c := range req.Inputs[0] {
					rows = append(rows, map[string]any{"index": i, "embedding": []float32{float32(len([]rune(c))), 1}})
				}
				json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"index": 0, "data": rows}}})
			}))
			defer srv.Close()
			v := provider.Voyage{URL: srv.URL, Model: "voyage-context-4", HTTP: srv.Client()}
			if tc.name == "connection" {
				srv.Close()
			}
			r, err := embed.Index(context.Background(), db, v, v.Model, jobs, 64)
			if err == nil || provider.Rejected(err) != tc.rejected || r.Requests != 1 || r.Shortened != 0 {
				t.Fatalf("failure %+v %v", r, err)
			}
			st.workerEvent("index_failed", src.Session, 1, err)
			view := getStatus(t, st)["embedding"].(map[string]any)
			if view["index_failing"] != true || view["index_rejected"] != tc.rejected || view["index_detail"] == "" {
				t.Fatalf("failure status %v", view)
			}
			if tc.code != 0 && !strings.Contains(view["index_detail"].(string), strconv.Itoa(tc.code)) {
				t.Fatalf("status code missing: %v", view)
			}
			if tc.code == 400 && !strings.Contains(view["index_detail"].(string), "32,000") {
				t.Fatalf("token limit detail missing: %v", view)
			}
			if (tc.code == 401 || tc.code == 403) && !strings.Contains(view["index_detail"].(string), "Invalid API key") {
				t.Fatalf("auth detail missing: %v", view)
			}
			code.Store(0)
			if tc.name == "connection" {
				// Use the same handler on a fresh local listener after disconnection.
				good := httptest.NewServer(srv.Config.Handler)
				defer good.Close()
				v.URL, v.HTTP = good.URL, good.Client()
			}
			r, err = embed.Index(context.Background(), db, v, v.Model, jobs, 64)
			if err != nil || r.Embedded != 1 {
				t.Fatalf("recovery %+v %v", r, err)
			}
			k, err := db.KnownOf(jobs)
			if err != nil || len(k.Memories) != 1 {
				t.Fatalf("known %v %v", k, err)
			}
			for _, mem := range k.Memories {
				vec, ok, err := db.Embedding(v.Model, original[mem.ID])
				if err != nil || !ok || len(vec) != 2 || vec[0] != float32(len([]rune(memory.DocText(mem, nil)))) {
					t.Fatalf("original memory vector %v %v %v", vec, ok, err)
				}
			}
			st.workerEvent("indexed", src.Session, 1, nil)
			view = getStatus(t, st)["embedding"].(map[string]any)
			if view["index_failing"] != false || view["state"] != "ok" || view["index_detail"] != nil || view["index_rejected"] != nil {
				t.Fatalf("recovered status %v", view)
			}
		})
	}
}

// The event-to-status state contract also runs without MariaDB. The test
// above additionally checks the HTTP projection and persisted vectors.
func TestStatusEmbed17EventClassification(t *testing.T) {
	for _, code := range []int{400, 401, 403, 500, 503, 429, 0} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				fmt.Fprint(w, `{"detail":"test failure"}`)
			}))
			defer srv.Close()
			if code == 0 {
				srv.Close()
			}
			v := provider.Voyage{URL: srv.URL, Model: "voyage-context-4", HTTP: srv.Client()}
			_, err := v.EmbedGroups(context.Background(), [][]string{{"memory"}}, "document")
			if err == nil {
				t.Fatal("expected failure")
			}
			st := newStatus(nil, nil, nil)
			st.workerEvent("index_failed", "chat:status17", 1, err)
			wantRejected := code == 400 || code == 401 || code == 403
			if !st.index.Failing || st.index.Rejected != wantRejected || st.index.Detail == "" {
				t.Fatalf("failure state %+v", st.index)
			}
			if code != 0 && !strings.Contains(st.index.Detail, strconv.Itoa(code)) {
				t.Fatalf("status detail %q", st.index.Detail)
			}
			st.workerEvent("indexed", "chat:status17", 1, nil)
			if st.index.Failing || st.index.Rejected || st.index.Detail != "" {
				t.Fatalf("recovered state %+v", st.index)
			}
		})
	}
}
