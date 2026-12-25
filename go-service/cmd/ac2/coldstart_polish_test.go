package main

import (
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/observe"
)

// Every state of a turn is counted once: one turned off or not readable is
// not called cancelled and is no part of the total.
func TestColdStartPolishRunCounts(t *testing.T) {
	n := countRun([]int{1, 2, 3, 4, 5, 6, 7}, map[int]generate.TurnStatus{
		1: {State: generate.TurnDone},
		2: {State: generate.TurnGivenUp, Reason: "provider down"},
		3: {State: generate.TurnRunning},
		4: {State: generate.TurnWaiting},
		5: {State: generate.TurnCancelled},
		6: {State: generate.TurnNotEligible},
		// 7 is no longer the chat's
	})
	if n.done != 1 || n.failed != 1 || n.waiting != 2 || n.making != 1 || n.cancelled != 2 || n.notEligible != 1 || n.total() != 6 {
		t.Fatalf("counts %+v, total %d", n, n.total())
	}
	if len(n.failures) != 1 || n.failures[0]["turn"] != 2 || n.failures[0]["error"] != "provider down" {
		t.Fatalf("failures %v", n.failures)
	}
	if n := countRun(nil, nil); n.total() != 0 || n.failures == nil {
		t.Fatalf("counts of no run %+v", n)
	}
}

// A turn of the run turned off in the host leaves its total; it does not
// read as cancelled, before a cancel or after it.
func TestColdStartPolishATurnedOffTurnIsNotCancelled(t *testing.T) {
	db, pipe, _ := w1History(t)
	worker := generate.NewWorker(db, nil, "", time.Minute) // nothing runs
	h := backfillHandler(pipe, worker, db)
	if v := w1Call(t, h, "POST", "/memory/backfill", `{"chat_id":"H","max_turns":0,"order":"oldest"}`); len(v["turns"].([]any)) != 3 {
		t.Fatalf("asked %v", v)
	}
	w1Counts(t, "once asked for", h, map[string]int{"total": 3, "waiting": 3, "cancelled": 0, "not_eligible": 0})
	off := func(row string) string { return strings.TrimSuffix(row, "}") + `,"disabled":true}` }
	if _, err := pipe.Process([]observe.Record{memEvent(2, "load", "H",
		memRow(0, "user", "u1", "", "하나"), memRow(1, "char", "a1", "g1", "첫째"),
		off(memRow(2, "user", "u2", "", "둘")), off(memRow(3, "char", "a2", "g2", "둘째")),
		memRow(4, "user", "u3", "", "셋"), memRow(5, "char", "a3", "g3", "셋째"))}); err != nil {
		t.Fatal(err)
	}
	w1Counts(t, "with turn 2 off", h, map[string]int{"total": 2, "waiting": 2, "done": 0, "failed": 0, "cancelled": 0, "not_eligible": 1})
	w1Call(t, h, "POST", "/memory/backfill/cancel", `{"chat_id":"H"}`)
	w1Counts(t, "after the cancel", h, map[string]int{"total": 2, "waiting": 0, "cancelled": 2, "not_eligible": 1, "asked": 0})
}
