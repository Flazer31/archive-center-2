package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// 1.6 (REQ-v2 7.4): a request that gets no record says why, as a normal
// answer (200, empty_reason), apart from a failure; the window says how it
// was found, and a request with fingerprints only says so.
func TestInjectEmptyReason(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	rows := []string{memRow(0, "user", "u1", "", "리나를 처음 만났다"), memRow(1, "char", "a1", "g1", "리나가 고개를 숙여 인사했다"),
		memRow(2, "user", "u2", "", "둘째 입력입니다"), memRow(3, "char", "a2", "g2", "둘째 응답이 길게 이어진다"),
		memRow(4, "user", "u3", "", "지금 묻는다")}
	if _, err := pipe.Process([]observe.Record{attEvent(1, "load", "E", rows...)}); err != nil {
		t.Fatal(err)
	}
	var own []memory.ScopedTurn
	pipe.WithSession("chat:E", func(s *lifecycle.Session) { own = memory.Own(s) })
	srv := observe.NewServer(store.RawSink{DB: db})
	srv.After = pipe
	h := injectHandler(srv, pipe, db, func() *provider.Embedder { return nil }, nil)
	type answer struct {
		IDs         []string `json:"ids"`
		Window      int      `json:"window"`
		WindowFrom  string   `json:"window_from"`
		EmptyReason string   `json:"empty_reason"`
	}
	fp := func(text string, withText bool) map[string]any {
		n, hh := ingest.Fingerprint(text)
		m := map[string]any{"len": n, "h": hh, "role": "assistant"}
		if withText {
			m["text"] = text
		}
		return m
	}
	ask := func(payload ...map[string]any) answer {
		t.Helper()
		cur := fp("지금 묻는다", payload[0]["text"] != nil) // hash-only: no text anywhere
		cur["role"] = "user"
		body, _ := json.Marshal(map[string]any{"chat_id": "E", "input": "지금 묻는다", "payload": append(payload, cur)})
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/memory/inject", strings.NewReader(string(body))))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		var a answer
		json.Unmarshal(rec.Body.Bytes(), &a)
		return a
	}
	check := func(a answer, window int, from, reason string) {
		t.Helper()
		if a.Window != window || a.WindowFrom != from || a.EmptyReason != reason || len(a.IDs) != 0 {
			t.Fatalf("got %+v, want window %d %s reason %s", a, window, from, reason)
		}
	}
	// a preset's user fragments are not turns; nothing is stored yet
	check(ask(map[string]any{"len": 1, "h": "x", "role": "user", "text": "가"}, map[string]any{"len": 1, "h": "y", "role": "user", "text": "나"}), 0, "history_unmatched", "no_stored_memory")
	// the past replies wrapped by a template, texts sent: found by text
	check(ask(fp("<p>"+"리나가 고개를 숙여 인사했다"+"</p>", true), fp("<p>둘째 응답이 길게 이어진다</p>", true)), 2, "payload", "all_in_window")
	// the same wrapped, fingerprints only: the reason says so
	check(ask(fp("<p>둘째 응답이 길게 이어진다</p>", false)), 0, "hash_only_unmatched", "no_stored_memory")
	// the first turn's memory on the way, then failed
	j, err := db.JobFor(own[0].Source)
	if err != nil {
		t.Fatal(err)
	}
	check(ask(fp("둘째 응답이 길게 이어진다", false)), 1, "payload", "generation_pending")
	db.StartAttempt(j)
	if err := db.FailJob(j, "m", "p", "[]", "provider down", time.Now()); err != nil {
		t.Fatal(err)
	}
	check(ask(fp("둘째 응답이 길게 이어진다", false)), 1, "payload", "generation_failed")
	// made, but the scene does not name it: no candidate
	u3Save(t, db, own[0].Source, `{"entities":[{"id":"n1","name":"리나"}],"memories":[{"id":"m1","kind":"fact","about":"n1","slot":"직업","body":"리나는 약사다"}]}`)
	check(ask(fp("둘째 응답이 길게 이어진다", false)), 1, "payload", "no_candidates")
}
