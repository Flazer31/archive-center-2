package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
)

// 1.6 (REQ-v2 7.3): the cold start is the one way back for failed turns.
// It reads the chat from its first turn to its last and asks the turns never
// made and the turns whose calls are used up (made again from the start);
// a made turn, a turn waiting to retry, a turn turned off are not asked
// again. The order and the turn limit hold for both kinds.
func TestColdStartRemakesExhaustedTurns(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	rows := []string{memRow(0, "user", "u1", "", "첫 입력"), memRow(1, "char", "a1", "g1", "첫 응답"),
		memRow(2, "user", "u2", "", "둘째 입력"), memRow(3, "char", "a2", "g2", "둘째 응답"),
		memRow(4, "user", "u3", "", "셋째 입력"), memRow(5, "char", "a3", "g3", "셋째 응답"),
		memRow(6, "user", "u4", "", "넷째 입력"), memRow(7, "char", "a4", "g4", "넷째 응답"),
		memRow(8, "user", "u5", "", "다섯째 입력"), memRow(9, "char", "a5", "g5", "다섯째 응답")}
	if _, err := p.Process([]observe.Record{attEvent(1, "load", "C", rows...)}); err != nil {
		t.Fatal(err)
	}
	var own []memory.ScopedTurn
	p.WithSession("chat:C", func(s *lifecycle.Session) {
		for i, turn := range s.ActiveTurns() {
			turn.Confirmed = i < 4 // the fifth was never made: only history
		}
		if err := db.SaveSession(s, nil, nil); err != nil {
			t.Fatal(err)
		}
		own = memory.Own(s)
	})
	u3Save(t, db, own[0].Source, `{"elapsed_days":0,"memories":[{"id":"m1","kind":"fact","body":"첫 기록"}]}`) // made
	fail := func(src memory.Source, n int, next time.Time) {
		t.Helper()
		j, err := db.JobFor(src)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			db.StartAttempt(j)
			if err := db.FailJob(j, "m", "p", "[]", "provider down", next); err != nil {
				t.Fatal(err)
			}
		}
	}
	fail(own[1].Source, 5, time.Now())                // calls used up (retries 3)
	fail(own[3].Source, 1, time.Now().Add(time.Hour)) // waiting to retry
	// 1.10: the turn is off only with its reply disabled too
	offReply := strings.TrimSuffix(rows[5], "}") + `,"disabled":true}`
	if _, err := p.Process([]observe.Record{attEvent(2, "load", "C", append(rows[:4:4], `{"i":4,"role":"user","chat_id":"u3","generation_id":"","disabled":true,"data":{"text":"셋째 입력"}}`, offReply, rows[6], rows[7], rows[8], rows[9])...)}); err != nil {
		t.Fatal(err)
	}
	p.WithSession("chat:C", func(s *lifecycle.Session) { own = memory.Own(s) })
	if !own[2].Off {
		t.Fatal("the third turn is not turned off")
	}
	fail(own[2].Source, 5, time.Now()) // off, used up: still not asked
	m := &pastRecorder{}
	worker := generate.NewWorker(db, m, "recording", time.Second)
	h := backfillHandler(p, worker, db)
	post := func(body string) []int {
		t.Helper()
		r := httptest.NewRecorder()
		h(r, httptest.NewRequest(http.MethodPost, "/memory/backfill", strings.NewReader(body)))
		if r.Code != 200 {
			t.Fatalf("%d %s", r.Code, r.Body.String())
		}
		var out struct{ Turns []int }
		json.Unmarshal(r.Body.Bytes(), &out)
		return out.Turns
	}
	// the limit applies over both kinds, in the asked order
	if got := post(`{"chat_id":"C","max_turns":1,"order":"recent"}`); !reflect.DeepEqual(got, []int{5}) {
		t.Fatalf("recent first, one turn: %v", got)
	}
	if st, _ := db.SourceJobState(own[1].Source); st != "failed" {
		t.Fatalf("a turn past the limit was made again: %s", st)
	}
	if _, err := db.UngrantAll("chat:C"); err != nil { // the run cancelled
		t.Fatal(err)
	}
	if got := post(`{"chat_id":"C","max_turns":0,"order":"oldest"}`); !reflect.DeepEqual(got, []int{2, 5}) {
		t.Fatalf("asked %v", got)
	}
	if st, _ := db.SourceJobState(own[1].Source); st != "requested" {
		t.Fatalf("the used-up turn was not made anew: %s", st)
	}
	if j, _ := db.JobFor(own[3].Source); j.State != "failed" || j.Attempts != 1 {
		t.Fatalf("the retrying turn was touched: %+v", j)
	}
	if st, _ := db.SourceJobState(own[2].Source); st != "failed" {
		t.Fatalf("the turn turned off was touched: %s", st)
	}
	grants, _ := db.Grants("chat:C")
	if !grants[own[1].Source.Turn] || !grants[own[4].Source.Turn] || grants[own[3].Source.Turn] || grants[own[0].Source.Turn] {
		t.Fatalf("grants %v", grants)
	}
	runUntilMade(t, db, worker, own[1].Source)
	// asked again (resume): the made turns are not asked; only the fifth
	// can remain, if it was not made yet
	if got := post(`{"chat_id":"C"}`); len(got) > 1 || (len(got) == 1 && got[0] != 5) {
		t.Fatalf("asked again %v", got)
	}
}

// The chat's own turns off in the host (disabled / OOC) are counted in the
// preview and in Start's answer as off_turns: a chat whose turns are all off
// answers no turns with the count, not as a chat the backend never read.
func TestColdStartCountsOffTurns(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	disabled := func(row string) string { return strings.TrimSuffix(row, "}") + `,"disabled":true}` }
	off := func(i int, id, text string) string { return disabled(memRow(i, "user", id, "", text)) }
	// 1.10: a turn is off only with its reply disabled too
	offReply := func(i int, id, gen, text string) string { return disabled(memRow(i, "char", id, gen, text)) }
	rows := []string{off(0, "u1", "(OOC) 첫"), offReply(1, "a1", "g1", "첫 응답"),
		memRow(2, "user", "u2", "", "둘째 입력"), memRow(3, "char", "a2", "g2", "둘째 응답"),
		off(4, "u3", "(OOC) 셋째"), offReply(5, "a3", "g3", "셋째 응답")}
	if _, err := p.Process([]observe.Record{attEvent(1, "load", "C", rows...)}); err != nil {
		t.Fatal(err)
	}
	worker := generate.NewWorker(db, &pastRecorder{}, "recording", time.Second)
	h := backfillHandler(p, worker, db)
	call := func(method, path, body string) map[string]any {
		t.Helper()
		r := httptest.NewRecorder()
		h(r, httptest.NewRequest(method, path, strings.NewReader(body)))
		if r.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, r.Code, r.Body.String())
		}
		var v map[string]any
		if err := json.Unmarshal(r.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	plan := call(http.MethodGet, "/memory/backfill/preview?chat_id=C", "")["preview"].(map[string]any)
	if plan["off_turns"] != float64(2) || plan["total_turns"] != float64(1) {
		t.Fatalf("some off: preview %v", plan)
	}
	v := call(http.MethodPost, "/memory/backfill", `{"chat_id":"C"}`)
	if v["off_turns"] != float64(2) || len(v["turns"].([]any)) != 1 {
		t.Fatalf("some off: start %v", v)
	}
	// every turn off: no turns to ask, and the count says why
	all := []string{off(0, "u1", "(OOC) 첫"), offReply(1, "a1", "g1", "첫 응답"),
		off(2, "u2", "둘째 입력"), offReply(3, "a2", "g2", "둘째 응답"),
		off(4, "u3", "(OOC) 셋째"), offReply(5, "a3", "g3", "셋째 응답")}
	if _, err := p.Process([]observe.Record{attEvent(2, "load", "C", all...)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UngrantAll("chat:C"); err != nil {
		t.Fatal(err)
	}
	plan = call(http.MethodGet, "/memory/backfill/preview?chat_id=C", "")["preview"].(map[string]any)
	if plan["off_turns"] != float64(3) || plan["total_turns"] != float64(0) || len(plan["turns"].([]any)) != 0 {
		t.Fatalf("all off: preview %v", plan)
	}
	v = call(http.MethodPost, "/memory/backfill", `{"chat_id":"C"}`)
	if v["off_turns"] != float64(3) || len(v["turns"].([]any)) != 0 {
		t.Fatalf("all off: start %v", v)
	}

	// 1.10: a disabled user row with an enabled reply is a reply-only turn:
	// counted on and asked; both disabled stays off
	mixed := []string{off(0, "d1", "(OOC) 끈 턴"), offReply(1, "e1", "h1", "끈 응답"),
		off(2, "d2", "(OOC) 입력만 끔"), memRow(3, "char", "e2", "h2", "켜진 응답")}
	if _, err := p.Process([]observe.Record{attEvent(3, "load", "D", mixed...)}); err != nil {
		t.Fatal(err)
	}
	plan = call(http.MethodGet, "/memory/backfill/preview?chat_id=D", "")["preview"].(map[string]any)
	if plan["off_turns"] != float64(1) || plan["total_turns"] != float64(1) {
		t.Fatalf("reply-only: preview %v", plan)
	}
	v = call(http.MethodPost, "/memory/backfill", `{"chat_id":"D"}`)
	if turns := v["turns"].([]any); v["off_turns"] != float64(1) || len(turns) != 1 || turns[0] != float64(2) {
		t.Fatalf("reply-only: start %v", v)
	}
}

// Bug report 12-07 (turns 37-42: 39 edited, no memories; 40 calls used up;
// 42 the newest, unconfirmed): a recent-4 cold start asked one turn. A
// confirmed turn whose reply was edited after it was made has a new source,
// still confirmed, whose job was never called; it was left out because only
// unconfirmed turns were asked unless their calls were used up. It is asked
// now, with the used-up turn; made and retrying turns are still not.
func TestColdStartAsksEditedConfirmedTurnWithoutMemories(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	rows := []string{memRow(0, "user", "u1", "", "첫 입력"), memRow(1, "char", "a1", "g1", "첫 응답"),
		memRow(2, "user", "u2", "", "둘째 입력"), memRow(3, "char", "a2", "g2", "둘째 응답"),
		memRow(4, "user", "u3", "", "셋째 입력"), memRow(5, "char", "a3", "g3", "셋째 응답"),
		memRow(6, "user", "u4", "", "넷째 입력"), memRow(7, "char", "a4", "g4", "넷째 응답"),
		memRow(8, "user", "u5", "", "다섯째 입력"), memRow(9, "char", "a5", "g5", "다섯째 응답"),
		memRow(10, "user", "u6", "", "여섯째 입력"), memRow(11, "char", "a6", "g6", "여섯째 응답")}
	if _, err := p.Process([]observe.Record{attEvent(1, "load", "C", rows...)}); err != nil {
		t.Fatal(err)
	}
	var own []memory.ScopedTurn
	p.WithSession("chat:C", func(s *lifecycle.Session) {
		for i, turn := range s.ActiveTurns() {
			turn.Confirmed = i < 5 // the sixth is the newest, not confirmed
		}
		if err := db.SaveSession(s, nil, nil); err != nil {
			t.Fatal(err)
		}
		own = memory.Own(s)
	})
	made := `{"elapsed_days":0,"memories":[{"id":"m1","kind":"fact","body":"기록"}]}`
	u3Save(t, db, own[0].Source, made)
	u3Save(t, db, own[1].Source, made)
	u3Save(t, db, own[2].Source, made) // made, then its reply is edited below
	u3Save(t, db, own[4].Source, made)
	j, err := db.JobFor(own[3].Source) // calls used up (retries 3)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		db.StartAttempt(j)
		if err := db.FailJob(j, "m", "p", "[]", "provider 401: ACCESS_TOKEN_EXPIRED", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	edited := append([]string{}, rows...)
	edited[5] = memRow(5, "char", "a3", "g3", "셋째 응답 (고침)")
	if _, err := p.Process([]observe.Record{attEvent(2, "load", "C", edited...)}); err != nil {
		t.Fatal(err)
	}
	p.WithSession("chat:C", func(s *lifecycle.Session) { own = memory.Own(s) })
	if !own[2].Confirmed {
		t.Fatal("the edited turn is not confirmed")
	}
	if st, _ := db.SourceJobState(own[2].Source); st != "" {
		t.Fatalf("the edited reply already has a job: %q", st)
	}
	worker := generate.NewWorker(db, &pastRecorder{}, "recording", time.Second)
	h := backfillHandler(p, worker, db)
	r := httptest.NewRecorder()
	h(r, httptest.NewRequest(http.MethodPost, "/memory/backfill", strings.NewReader(`{"chat_id":"C","max_turns":4,"order":"recent"}`)))
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	var out struct{ Turns []int }
	json.Unmarshal(r.Body.Bytes(), &out)
	want := []int{own[5].Source.Turn, own[3].Source.Turn, own[2].Source.Turn} // recent first
	if !reflect.DeepEqual(out.Turns, want) {
		t.Fatalf("recent 4: asked %v, want %v (edited %d, used up %d, newest %d)", out.Turns, want, own[2].Source.Turn, own[3].Source.Turn, own[5].Source.Turn)
	}
	if st, _ := db.SourceJobState(own[3].Source); st != "requested" {
		t.Fatalf("the used-up turn was not made anew: %s", st)
	}
	runUntilMade(t, db, worker, own[2].Source)
}

// 1.6 review defect #6: a granted turn already on its way (being made,
// waiting to retry, held after a failed call) is left out before the order
// and the turn limit, so in recent-1 mode it does not take the slot of the
// turn before it that was never made.
func TestColdStartRecentLimitSkipsTurnsUnderway(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls int // failed calls; 0 = the first call in flight
		next  time.Time
	}{
		{name: "waiting to retry", calls: 1, next: time.Now().Add(time.Hour)},
		// calls used up (retries 3) but the failed call still holds the turn
		// (next_at + RetryDelay(1) - RetryDelay(4) is still ahead)
		{name: "held after a failed call", calls: 4, next: time.Now().Add(time.Hour)},
		{name: "being made"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := modelsDB(t)
			p := pipeline.New(db)
			rows := []string{memRow(0, "user", "u1", "", "첫 입력"), memRow(1, "char", "a1", "g1", "첫 응답"),
				memRow(2, "user", "u2", "", "둘째 입력"), memRow(3, "char", "a2", "g2", "둘째 응답"),
				memRow(4, "user", "u3", "", "셋째 입력"), memRow(5, "char", "a3", "g3", "셋째 응답")}
			if _, err := p.Process([]observe.Record{attEvent(1, "load", "C", rows...)}); err != nil {
				t.Fatal(err)
			}
			var own []memory.ScopedTurn
			p.WithSession("chat:C", func(s *lifecycle.Session) {
				for i, turn := range s.ActiveTurns() {
					turn.Confirmed = i < 1 // the second and the third: only history
				}
				if err := db.SaveSession(s, nil, nil); err != nil {
					t.Fatal(err)
				}
				own = memory.Own(s)
			})
			u3Save(t, db, own[0].Source, `{"elapsed_days":0,"memories":[{"id":"m1","kind":"fact","body":"첫 기록"}]}`)
			// the newest turn was asked before and is on its way
			newest := own[2].Source
			if err := db.Grant("chat:C", []memory.Source{newest}); err != nil {
				t.Fatal(err)
			}
			j, err := db.JobFor(newest)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < tc.calls || (tc.calls == 0 && i == 0); i++ {
				if err := db.StartAttempt(j); err != nil {
					t.Fatal(err)
				}
				if tc.calls > 0 {
					if err := db.FailJob(j, "m", "p", "[]", "provider down", tc.next); err != nil {
						t.Fatal(err)
					}
				}
			}
			worker := generate.NewWorker(db, &pastRecorder{}, "recording", time.Second)
			h := backfillHandler(p, worker, db)
			r := httptest.NewRecorder()
			h(r, httptest.NewRequest(http.MethodPost, "/memory/backfill", strings.NewReader(`{"chat_id":"C","max_turns":1,"order":"recent"}`)))
			if r.Code != 200 {
				t.Fatalf("%d %s", r.Code, r.Body.String())
			}
			var out struct{ Turns []int }
			json.Unmarshal(r.Body.Bytes(), &out)
			if !reflect.DeepEqual(out.Turns, []int{own[1].Source.Turn}) {
				t.Fatalf("recent first, one turn: asked %v, want the never-made turn %d", out.Turns, own[1].Source.Turn)
			}
			grants, _ := db.Grants("chat:C")
			if !grants[own[1].Source.Turn] {
				t.Fatalf("the never-made turn was not granted: %v", grants)
			}
			if got, _ := db.JobFor(newest); got.Attempts != max(tc.calls, 1) {
				t.Fatalf("the turn underway was touched: %+v", got)
			}
		})
	}
}
