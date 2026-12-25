package main

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

// w1History stores a chat of three turns of earlier history and answers
// their sources.
func w1History(t *testing.T) (*store.DB, *pipeline.Pipeline, []memory.Source) {
	t.Helper()
	db := modelsDB(t)
	pipe := pipeline.New(db)
	if _, err := pipe.Process([]observe.Record{memEvent(1, "load", "H",
		memRow(0, "user", "u1", "", "하나"), memRow(1, "char", "a1", "g1", "첫째"),
		memRow(2, "user", "u2", "", "둘"), memRow(3, "char", "a2", "g2", "둘째"),
		memRow(4, "user", "u3", "", "셋"), memRow(5, "char", "a3", "g3", "셋째"))}); err != nil {
		t.Fatal(err)
	}
	var srcs []memory.Source
	if err := pipe.WithSession("chat:H", func(s *lifecycle.Session) {
		for _, turn := range memory.Own(s) {
			srcs = append(srcs, turn.Source)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 3 {
		t.Fatalf("fixture: %d turns", len(srcs))
	}
	return db, pipe, srcs
}

// w1Call answers one cold start request's JSON, which must succeed.
func w1Call(t *testing.T, h http.HandlerFunc, method, path, body string) map[string]any {
	t.Helper()
	a := callMem(t, h, method, path, body)
	if a.Code != 200 {
		t.Fatalf("%s %s: %d %s", method, path, a.Code, a.Raw)
	}
	return a.V
}

// w1Counts checks the counts of a chat's progress.
func w1Counts(t *testing.T, when string, h http.HandlerFunc, want map[string]int) {
	t.Helper()
	got := w1Call(t, h, "GET", "/memory/backfill?chat_id=H", "")
	for name, n := range want {
		if v, ok := got[name].(float64); !ok || int(v) != n {
			t.Fatalf("%s: %s is %v, want %d (%v)", when, name, got[name], n, got)
		}
	}
}

// A cancel while the first turn is being made: that turn finishes, the later
// ones are not begun, and the progress says so.
func TestM70CancelEndpointWhileATurnIsMade(t *testing.T) {
	db, pipe, _ := w1History(t)
	m := &u3Model{first: make(chan struct{}), release: make(chan struct{})}
	worker := generate.NewWorker(db, m, "fake", time.Minute)
	go worker.Run(context.Background())
	t.Cleanup(func() { worker.Stop(context.Background()) })
	h := backfillHandler(pipe, worker, db)
	if v := w1Call(t, h, "POST", "/memory/backfill", `{"chat_id":"H","max_turns":0,"order":"oldest"}`); len(v["turns"].([]any)) != 3 {
		t.Fatalf("asked %v", v)
	}
	select {
	case <-m.first:
	case <-time.After(10 * time.Second):
		t.Fatal("no call began")
	}
	w1Counts(t, "during the first call", h, map[string]int{"total": 3, "waiting": 3, "making": 1, "done": 0, "cancelled": 0})
	if v := w1Call(t, h, "POST", "/memory/backfill/cancel", `{"chat_id":"H"}`); v["cancelled"] != float64(3) {
		t.Fatalf("cancel %v", v)
	}
	close(m.release)
	u3Wait(t, func() bool { return !worker.Making("chat:H") })
	if m.calls() != 1 {
		t.Fatalf("calls %d after the cancel, want only the one begun before it", m.calls())
	}
	w1Counts(t, "after the cancel", h, map[string]int{"total": 3, "done": 1, "cancelled": 2, "waiting": 0, "making": 0, "failed": 0, "asked": 0})

	// a later start asks for the two left and makes them
	if v := w1Call(t, h, "POST", "/memory/backfill", `{"chat_id":"H","max_turns":0,"order":"oldest"}`); len(v["turns"].([]any)) != 2 {
		t.Fatalf("asked again %v", v)
	}
	u3Wait(t, func() bool { return !worker.Making("chat:H") })
	w1Counts(t, "after the later start", h, map[string]int{"total": 2, "done": 2, "cancelled": 0, "waiting": 0})
}

// The progress and the preview judge a turn by its text now: a retry whose
// start was cancelled is cancelled (it read as waiting for good), and the
// used-up job of an earlier text does not make the turn a failed one.
func TestM71ProgressReadsTheCurrentText(t *testing.T) {
	db, pipe, srcs := w1History(t)
	worker := generate.NewWorker(db, nil, "", time.Minute) // nothing runs
	h := backfillHandler(pipe, worker, db)
	fail := func(src memory.Source, calls int, next time.Time) {
		t.Helper()
		j, err := db.JobFor(src)
		if err != nil {
			t.Fatal(err)
		}
		for range calls {
			if err := db.StartAttempt(j); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.FailJob(j, "fake", "request", "[]", "synthetic failure", next); err != nil {
			t.Fatal(err)
		}
	}
	fail(srcs[0], 1, time.Now().Add(time.Hour)) // waits for its next call
	old := srcs[1]
	old.Responses = slices.Clone(old.Responses)
	old.Responses[0].Data = "고치기 전의 둘째"
	if old.Key() == srcs[1].Key() {
		t.Fatal("fixture: the earlier text has the same key")
	}
	fail(old, 1+worker.Retries, time.Now().Add(-time.Hour))

	if v := w1Call(t, h, "POST", "/memory/backfill", `{"chat_id":"H","max_turns":0,"order":"oldest"}`); len(v["turns"].([]any)) != 3 {
		t.Fatalf("asked %v", v)
	}
	w1Counts(t, "once asked for", h, map[string]int{"total": 3, "waiting": 3, "failed": 0, "cancelled": 0, "making": 0})
	preview := func() map[string]any {
		t.Helper()
		plan, ok := w1Call(t, h, "GET", "/memory/backfill/preview?chat_id=H", "")["preview"].(map[string]any)
		if !ok {
			t.Fatal("no preview")
		}
		return plan
	}
	if plan := preview(); plan["in_progress"] != float64(1) || plan["remake"] != float64(0) {
		t.Fatalf("preview of a run going on %v", plan)
	}
	w1Call(t, h, "POST", "/memory/backfill/cancel", `{"chat_id":"H"}`)
	w1Counts(t, "after the cancel", h, map[string]int{"total": 3, "waiting": 0, "failed": 0, "cancelled": 3, "asked": 0})
	if plan := preview(); plan["in_progress"] != float64(0) || plan["total_eligible"] != float64(3) {
		t.Fatalf("preview after the cancel %v", plan)
	}
}
