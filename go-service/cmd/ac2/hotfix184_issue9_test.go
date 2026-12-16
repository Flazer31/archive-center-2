package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func TestIssue9AuxiliaryObservationHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := observe.NewServer(store.RawSink{DB: h.db})
	srv.After = h.pipe
	srv.Routes = map[string]http.HandlerFunc{
		"/memory/inject": injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st),
	}
	handler := srv.Handler().ServeHTTP
	batch := func(events ...observe.Record) observe.Batch {
		b := observe.Batch{Contract: observe.ContractVersion}
		for _, event := range events {
			b.Events = append(b.Events, event.Event)
		}
		return b
	}
	post := func(path string, body any) memAnswer {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		a := callMem(t, handler, "POST", path, string(raw))
		observation := a.V["observation"]
		if a.Code != http.StatusOK || a.V["resend_text"] == true || (observation != nil && observation != "") {
			t.Fatalf("%s: %d %s", path, a.Code, a.Raw)
		}
		return a
	}
	request := func(typ string, b observe.Batch) memAnswer {
		return post("/memory/inject", map[string]any{"chat_id": "ISSUE9", "type": typ, "observation": b})
	}
	event := func(seq int, typ string, rows ...string) observe.Record {
		rec := memEvent(seq, "beforeRequest", "ISSUE9", rows...)
		rec.Event = json.RawMessage(strings.Replace(string(rec.Event), `"hook":`, fmt.Sprintf(`"type":%q,"hook":`, typ), 1))
		return rec
	}
	check := func(progress int64, count int, reply string, confirmed bool) {
		t.Helper()
		if err := h.pipe.WithSession("chat:ISSUE9", func(s *lifecycle.Session) {
			if len(s.Turns) != count || len(s.ActiveTurns()) != count || s.Progress["b"] != progress {
				t.Fatalf("turn counts/progress after observation: %d/%d, %v", len(s.Turns), len(s.ActiveTurns()), s.Progress)
			}
			first := s.Turns[0]
			rev := first.Responses[0].Revisions[0]
			if first.Confirmed != confirmed || rev.Confirmed != confirmed || rev.Data != reply {
				t.Fatalf("first turn confirmed=%t, revision=%+v", first.Confirmed, rev)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}

	u1 := memRow(0, "user", "u1", "", "first input")
	a1 := memRow(1, "char", "a1", "g1", "original reply")
	post("/observe", batch(memEvent(1, "load", "ISSUE9", u1, a1)))
	const edited = "edited reply"
	a1Edited := memRow(1, "char", "a1", "g1", edited)
	aux := event(3, "otherAx", u1, a1Edited, memRow(2, "user", "panel", "", "/t"))
	if a := request("otherAx", batch(aux)); a.V["skipped"] != "request_type" || a.V["observation"] != "" {
		t.Fatal(a.Raw)
	}
	check(4, 1, "original reply", false)
	// The acknowledged auxiliary event did not advance progress past the
	// older main event still queued for the /observe batch.
	post("/observe", batch(event(2, "model", u1, a1), aux))
	check(8, 1, "original reply", false)
	n, hash := ingest.Fingerprint(edited)
	fingerprint := strings.Replace(a1Edited, fmt.Sprintf(`"text":%q`, edited), fmt.Sprintf(`"len":%d,"h":%q`, n, hash), 1)
	request("model", batch(event(4, "model", u1, fingerprint, memRow(2, "user", "u2", "", "next input"))))
	check(16, 2, edited, true)
}

func TestIssue9DroppedAuxiliaryTextRequestsResendHTTP(t *testing.T) {
	for _, path := range []string{"/observe", "/memory/inject"} {
		t.Run(path[1:], func(t *testing.T) {
			const chat = "SWIPE9"
			h := hudFixture(t, "", 0)
			srv := observe.NewServer(store.RawSink{DB: h.db})
			srv.After = h.pipe
			srv.Routes = map[string]http.HandlerFunc{
				"/memory/inject": injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st),
			}
			handler := srv.Handler().ServeHTTP
			post := func(path string, rec observe.Record, wantResend bool) {
				t.Helper()
				batch := observe.Batch{Contract: observe.ContractVersion, Events: []json.RawMessage{rec.Event}}
				var body any = batch
				if path == "/memory/inject" {
					body = map[string]any{"chat_id": chat, "type": "otherAx", "observation": batch}
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				a := callMem(t, handler, "POST", path, string(raw))
				if a.Code != http.StatusOK || (a.V["resend_text"] == true) != wantResend {
					t.Fatalf("%s: %d %s", path, a.Code, a.Raw)
				}
			}
			u1 := memRow(0, "user", "u1", "", "first")
			a := memRow(1, "char", "a1", "g1", "reply A")
			b := memRow(1, "char", "a1", "g2", "reply B")
			post("/observe", memEvent(1, "load", chat, u1, a), false)
			post("/observe", memEvent(2, "beforeRequest", chat, u1, b), false)
			aux := memEvent(3, "beforeRequest", chat, u1, a)
			aux.Event = json.RawMessage(strings.Replace(string(aux.Event), `"hook":`, `"type":"otherAx","hook":`, 1))
			post(path, aux, true)
			post("/observe", memEvent(4, "beforeRequest", chat, u1, a, memRow(2, "user", "u2", "", "next")), false)
			if err := h.pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) {
				turns := s.ActiveTurns()
				if len(turns) != 2 || turns[0].ID != 1 || !turns[0].Confirmed {
					t.Fatalf("main request did not confirm turn 1: %+v", turns)
				}
				if rev := turns[0].Responses[0].Revisions[0]; !rev.Confirmed || rev.Data != "reply A" {
					t.Fatalf("wrong revision confirmed: %+v", rev)
				}
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestIssue9HUDGreetingAndDeletedNoticeTurnIDs(t *testing.T) {
	h := hudFixture(t, "", 0)
	s := lifecycle.Restore("chat:NOTICE9", []*lifecycle.Turn{
		{ID: 0, Greeting: true},
		{ID: 342, Inactive: true},
	}, nil)
	events := []lifecycle.Event{
		{Kind: "response_revised", TurnID: 0},
		{Kind: "turn_deleted", TurnID: 342},
	}
	if err := h.db.SaveSession(s, events, nil); err != nil {
		t.Fatal(err)
	}
	view := hudGet(t, h, "NOTICE9")
	notices := view["notices"].([]any)
	want := map[string]float64{"response_revised": 0, "turn_deleted": 342}
	for _, raw := range notices {
		n := raw.(map[string]any)
		kind := n["kind"].(string)
		if turn, ok := want[kind]; !ok || n["turn"] != turn || n["display_turn"] != float64(0) {
			t.Fatalf("unexpected notice: %+v", n)
		}
		delete(want, kind)
	}
	if len(want) != 0 {
		t.Fatalf("missing notices: %v", want)
	}
}

func TestIssue9HUDDisplayTurnAndRetry(t *testing.T) {
	h := hudFixture(t, "", 0)
	apply := func(seq int, hook string, rows ...string) {
		t.Helper()
		if _, err := h.pipe.Process([]observe.Record{memEvent(seq, hook, "HUD9", rows...)}); err != nil {
			t.Fatal(err)
		}
	}
	first := []string{memRow(0, "user", "u1", "", "first"), memRow(1, "char", "a1", "", "first reply")}
	second := []string{memRow(2, "user", "u2", "", "deleted"), memRow(3, "char", "a2", "", "deleted reply")}
	third := []string{memRow(2, "user", "u3", "", "third"), memRow(3, "char", "a3", "", "third reply")}
	apply(1, "load", append(first, second...)...)
	apply(2, "load", first...)
	current := append(append(first, third...), memRow(4, "user", "u4", "", "fourth"))
	apply(3, "beforeRequest", current...)
	var src memory.Source
	if err := h.pipe.WithSession("chat:HUD9", func(s *lifecycle.Session) {
		src = memory.SourceOf(s.Key, s.ActiveTurns()[1])
	}); err != nil {
		t.Fatal(err)
	}
	job, err := h.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.db.StartAttempt(job); err != nil {
		t.Fatal(err)
	}
	if err := h.db.FailJob(job, "fake", "", "", "synthetic failure", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	view := hudGet(t, h, "HUD9")
	worldline := callMem(t, worldlineHandler(h.pipe, h.db), "GET", "/worldline/turn?chat_id=HUD9&turn=2", "")
	row := hudTurnView(t, view, 3)
	if worldline.Code != http.StatusOK || worldline.V["user"] != "third" || row["display_turn"] != worldline.V["turn"] || row["retry"] != true {
		t.Fatalf("HUD turn %+v, worldline %s", row, worldline.Raw)
	}
	deletedNotice := false
	for _, raw := range view["notices"].([]any) {
		n := raw.(map[string]any)
		if n["kind"] == "turn_deleted" && n["turn"] == float64(2) {
			if n["display_turn"] != float64(0) {
				t.Fatalf("deleted notice: %+v", n)
			}
			deletedNotice = true
		}
	}
	if !deletedNotice {
		t.Fatalf("missing deleted turn notice: %v", view["notices"])
	}

	// Once the failed turn drops out of the recent pair, its failure still
	// uses the same display position and can be retried by its internal ID.
	apply(4, "beforeRequest", append(current, memRow(5, "char", "a4", "", "fourth reply"), memRow(6, "user", "u5", "", "fifth"))...)
	failure := func(v map[string]any) map[string]any {
		t.Helper()
		rows := v["failures"].([]any)
		if len(rows) != 1 {
			t.Fatalf("expected one older failure: %v", rows)
		}
		return rows[0].(map[string]any)
	}
	if f := failure(hudGet(t, h, "HUD9")); f["turn"] != float64(3) || f["display_turn"] != float64(2) || f["state"] != "failed" {
		t.Fatalf("failed turn: %+v", f)
	}
	retry := callMem(t, h.handler(), "POST", "/hud/retry", `{"chat_id":"HUD9","turn":3}`)
	if retry.Code != http.StatusOK || failure(retry.V)["state"] != "waiting" {
		t.Fatalf("retry by internal ID did not queue the failed turn: %s", retry.Raw)
	}
}
