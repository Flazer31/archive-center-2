package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

// 1.7 라: before Start, the cold start shows which turns it would ask and an
// estimate of the input they take. The preview reads with Backfill's own
// choice and asks nothing: no grant, no job, no model call.

type previewAnswer struct {
	Chat     string                `json:"chat"`
	Order    string                `json:"order"`
	MaxTurns int                   `json:"max_turns"`
	Preview  generate.BackfillPlan `json:"preview"`
}

func callPreview(t *testing.T, h http.HandlerFunc, method, target, body string) generate.BackfillPlan {
	t.Helper()
	r := httptest.NewRecorder()
	h(r, httptest.NewRequest(method, target, strings.NewReader(body)))
	if r.Code != 200 {
		t.Fatalf("%s %s %s: %d %s", method, target, body, r.Code, r.Body.String())
	}
	var a previewAnswer
	if err := json.Unmarshal(r.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	if !a.Preview.Estimate {
		t.Fatalf("the preview is not marked as an estimate: %s", r.Body.String())
	}
	return a.Preview
}

// fiveTurnChat loads C with five turns, the first made, the rest history.
func fiveTurnChat(t *testing.T) (*pipeline.Pipeline, []memory.ScopedTurn, func() *generate.Worker, *recordingDB) {
	t.Helper()
	db := modelsDB(t)
	p := pipeline.New(db)
	rows := []string{memRow(0, "user", "u1", "", "첫 입력"), memRow(1, "char", "a1", "g1", "첫 응답"),
		memRow(2, "user", "u2", "", "둘째 입력"), memRow(3, "char", "a2", "g2", "둘째 응답 "+strings.Repeat("긴 문장. ", 40)),
		memRow(4, "user", "u3", "", "셋째 입력"), memRow(5, "char", "a3", "g3", "셋째 응답"),
		memRow(6, "user", "u4", "", "넷째 입력"), memRow(7, "char", "a4", "g4", "넷째 응답"),
		memRow(8, "user", "u5", "", "다섯째 입력"), memRow(9, "char", "a5", "g5", "다섯째 응답")}
	if _, err := p.Process([]observe.Record{attEvent(1, "load", "C", rows...)}); err != nil {
		t.Fatal(err)
	}
	var own []memory.ScopedTurn
	p.WithSession("chat:C", func(s *lifecycle.Session) {
		for i, turn := range s.ActiveTurns() {
			turn.Confirmed = i < 1
		}
		if err := db.SaveSession(s, nil, nil); err != nil {
			t.Fatal(err)
		}
		own = memory.Own(s)
	})
	u3Save(t, db, own[0].Source, `{"elapsed_days":0,"memories":[{"id":"m1","kind":"fact","body":"첫 기록"}]}`)
	m := &pastRecorder{}
	return p, own, func() *generate.Worker { return generate.NewWorker(db, m, "recording", time.Second) }, &recordingDB{db: db, m: m}
}

type recordingDB struct {
	db interface {
		Grants(string) (map[int]bool, error)
		SourceJobState(memory.Source) (string, error)
	}
	m *pastRecorder
}

// untouched checks the preview asked nothing: no grant, no job for the
// turns never made, no model call.
func (r *recordingDB) untouched(t *testing.T, own []memory.ScopedTurn) {
	t.Helper()
	if g, _ := r.db.Grants("chat:C"); len(g) != 0 {
		t.Fatalf("the preview granted turns: %v", g)
	}
	for _, o := range own[1:] {
		if st, _ := r.db.SourceJobState(o.Source); st != "" {
			t.Fatalf("the preview made a job for turn %d: %q", o.Source.Turn, st)
		}
	}
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if len(r.m.prompts) != 0 {
		t.Fatalf("the preview called the model %d times", len(r.m.prompts))
	}
}

// Empty load: every turn made (and a chat never observed) asks nothing and
// still counts the made turns; nothing is told as "did not happen".
func TestColdStartPreviewEmptyLoad(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	rows := []string{memRow(0, "user", "u1", "", "첫 입력"), memRow(1, "char", "a1", "g1", "첫 응답"),
		memRow(2, "user", "u2", "", "둘째 입력"), memRow(3, "char", "a2", "g2", "둘째 응답")}
	if _, err := p.Process([]observe.Record{attEvent(1, "load", "C", rows...)}); err != nil {
		t.Fatal(err)
	}
	var own []memory.ScopedTurn
	p.WithSession("chat:C", func(s *lifecycle.Session) { own = memory.Own(s) })
	for _, o := range own {
		u3Save(t, db, o.Source, `{"elapsed_days":0,"memories":[{"id":"m1","kind":"fact","body":"기록"}]}`)
	}
	m := &pastRecorder{}
	h := backfillHandler(p, generate.NewWorker(db, m, "recording", time.Second), db)
	got := callPreview(t, h, http.MethodPost, "/memory/backfill/preview", `{"chat_id":"C","max_turns":0,"order":"oldest"}`)
	if got.TotalTurns != 2 || got.AlreadyMade != 2 || got.TotalEligible != 0 || len(got.Turns) != 0 ||
		got.FirstTurn != 0 || got.LastTurn != 0 || got.RemainingAfter != 0 || got.EstimatedInputTokens != 0 {
		t.Fatalf("empty load: %+v", got)
	}
	never := callPreview(t, h, http.MethodGet, "/memory/backfill/preview?chat_id=never-seen", "")
	if never.TotalTurns != 0 || never.TotalEligible != 0 || len(never.Turns) != 0 {
		t.Fatalf("a chat never observed: %+v", never)
	}
	if g, _ := db.Grants("chat:C"); len(g) != 0 {
		t.Fatalf("granted %v", g)
	}
	if len(m.prompts) != 0 {
		t.Fatalf("model called %d times", len(m.prompts))
	}
}

// Partial load: a limit under the eligible turns tells the range asked and
// the turns left, in both orders, with a positive estimate; the preview is
// what Start then asks.
func TestColdStartPreviewPartialLoad(t *testing.T) {
	p, own, newWorker, rec := fiveTurnChat(t)
	worker := newWorker()
	h := backfillHandler(p, worker, nil)
	turn := func(i int) int { return own[i].Source.Turn }

	oldest := callPreview(t, h, http.MethodPost, "/memory/backfill/preview", `{"chat_id":"C","max_turns":2,"order":"oldest"}`)
	if oldest.TotalTurns != 5 || oldest.AlreadyMade != 1 || oldest.TotalEligible != 4 ||
		!reflect.DeepEqual(oldest.Turns, []int{turn(1), turn(2)}) || oldest.FirstTurn != turn(1) || oldest.LastTurn != turn(2) ||
		oldest.RemainingAfter != 2 || oldest.EstimatedInputTokens <= 0 || oldest.EstimatedInputChars <= 0 {
		t.Fatalf("oldest 2: %+v", oldest)
	}
	recent := callPreview(t, h, http.MethodGet, "/memory/backfill/preview?chat_id=C&max_turns=2&order=recent", "")
	if !reflect.DeepEqual(recent.Turns, []int{turn(4), turn(3)}) || recent.FirstTurn != turn(3) || recent.LastTurn != turn(4) ||
		recent.RemainingAfter != 2 || recent.TotalEligible != 4 || recent.EstimatedInputTokens <= 0 {
		t.Fatalf("recent 2: %+v", recent)
	}
	// the long second reply is in the oldest range only: its estimate is larger
	if oldest.EstimatedInputChars <= recent.EstimatedInputChars {
		t.Fatalf("estimate does not follow the text: oldest %d, recent %d", oldest.EstimatedInputChars, recent.EstimatedInputChars)
	}
	all := callPreview(t, h, http.MethodGet, "/memory/backfill/preview?chat_id=C", "")
	if len(all.Turns) != 4 || all.RemainingAfter != 0 || all.FirstTurn != turn(1) || all.LastTurn != turn(4) {
		t.Fatalf("all: %+v", all)
	}
	rec.untouched(t, own)

	// Start asks exactly the previewed turns
	r := httptest.NewRecorder()
	backfillHandler(p, worker, nil)(r, httptest.NewRequest(http.MethodPost, "/memory/backfill", strings.NewReader(`{"chat_id":"C","max_turns":2,"order":"recent"}`)))
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	var out struct{ Turns []int }
	json.Unmarshal(r.Body.Bytes(), &out)
	if !reflect.DeepEqual(out.Turns, recent.Turns) {
		t.Fatalf("Start asked %v, the preview showed %v", out.Turns, recent.Turns)
	}
	// granted turns waiting for the worker are not counted again
	after := callPreview(t, h, http.MethodGet, "/memory/backfill/preview?chat_id=C&order=oldest", "")
	if after.TotalEligible+after.InProgress+after.AlreadyMade > after.TotalTurns || after.TotalTurns != 5 {
		t.Fatalf("after Start: %+v", after)
	}
}

// review BLOCK #1: the preview is strictly read-only even with a real
// observation server and an "observation" in its POST body: nothing is
// stored, the worker is not told, no grant and no job is made. Start with
// the same body still applies it.
func TestColdStartPreviewPostObservationReadOnly(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	var notified atomic.Int32
	p.Changed = func(*lifecycle.Session) { notified.Add(1) }
	srv := observe.NewServer(store.RawSink{DB: db})
	srv.After = p
	m := &pastRecorder{}
	h, _ := backfillHandlers(p, generate.NewWorker(db, m, "recording", time.Second), db, srv)

	ev := attEvent(1, "load", "P", memRow(0, "user", "pu1", "", "첫 입력"), memRow(1, "char", "pa1", "g1", "첫 응답"),
		memRow(2, "user", "pu2", "", "둘째 입력"), memRow(3, "char", "pa2", "g2", "둘째 응답"))
	body, err := json.Marshal(map[string]any{"chat_id": "P", "max_turns": 0, "order": "oldest",
		"observation": observe.Batch{Contract: observe.ContractVersion, PluginVersion: "synthetic", Events: []json.RawMessage{ev.Event}}})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRecorder()
	h(r, httptest.NewRequest(http.MethodPost, "/memory/backfill/preview", strings.NewReader(string(body))))
	if r.Code != 200 {
		t.Fatalf("preview: %d %s", r.Code, r.Body.String())
	}
	var a struct {
		Preview    generate.BackfillPlan `json:"preview"`
		ResendText bool                  `json:"resend_text"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	// the observation was not applied: the chat is read as never observed
	if a.ResendText || a.Preview.TotalTurns != 0 || len(a.Preview.Turns) != 0 {
		t.Fatalf("the preview read the posted observation: %s", r.Body.String())
	}
	checkNothing := func(when string) {
		t.Helper()
		if raw, err := db.RawAfter(0, 100); err != nil || len(raw) != 0 {
			t.Fatalf("%s: %d observations stored (%v)", when, len(raw), err)
		}
		if n := notified.Load(); n != 0 {
			t.Fatalf("%s: the worker was notified %d times", when, n)
		}
		if g, err := db.Grants("chat:P"); err != nil || len(g) != 0 {
			t.Fatalf("%s: granted %v (%v)", when, g, err)
		}
		if j, err := db.TurnJobs("chat:P"); err != nil || len(j) != 0 {
			t.Fatalf("%s: %d jobs made (%v)", when, len(j), err)
		}
		if len(m.prompts) != 0 {
			t.Fatalf("%s: the model was called %d times", when, len(m.prompts))
		}
	}
	checkNothing("POST preview")
	// GET with the same chat reads nothing new either
	callPreview(t, h, http.MethodGet, "/memory/backfill/preview?chat_id=P", "")
	checkNothing("GET preview")

	// Start with the same body applies the observation (its write path is kept)
	r = httptest.NewRecorder()
	h(r, httptest.NewRequest(http.MethodPost, "/memory/backfill", strings.NewReader(string(body))))
	if r.Code != 200 {
		t.Fatalf("start: %d %s", r.Code, r.Body.String())
	}
	if raw, _ := db.RawAfter(0, 100); len(raw) == 0 {
		t.Fatal("Start did not apply its observation")
	}
}

// jobForCounter is the store with JobFor (an INSERT IGNORE) counted.
type jobForCounter struct {
	*store.DB
	calls atomic.Int32
}

func (c *jobForCounter) JobFor(src memory.Source) (store.Job, error) {
	c.calls.Add(1)
	return c.DB.JobFor(src)
}

// review BLOCK #2: the cold start's choice reads failed and retrying turns'
// jobs with a SELECT: the preview never runs JobFor's INSERT IGNORE.
func TestColdStartPreviewFailedTurnsNoWrite(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	rows := []string{memRow(0, "user", "u1", "", "첫 입력"), memRow(1, "char", "a1", "g1", "첫 응답"),
		memRow(2, "user", "u2", "", "둘째 입력"), memRow(3, "char", "a2", "g2", "둘째 응답")}
	if _, err := p.Process([]observe.Record{attEvent(1, "load", "C", rows...)}); err != nil {
		t.Fatal(err)
	}
	var own []memory.ScopedTurn
	p.WithSession("chat:C", func(s *lifecycle.Session) { own = memory.Own(s) })
	if len(own) != 2 {
		t.Fatalf("own %d", len(own))
	}
	fail := func(src memory.Source, retryAt time.Time) {
		j, err := db.JobFor(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.StartAttempt(j); err != nil {
			t.Fatal(err)
		}
		if err := db.FailJob(j, "m", "r", "[]", "429", retryAt); err != nil {
			t.Fatal(err)
		}
	}
	// turn 1: granted, failed and held (waiting to retry): on its way
	fail(own[0].Source, time.Now().Add(time.Hour))
	if err := db.Grant("chat:C", []memory.Source{own[0].Source}); err != nil {
		t.Fatal(err)
	}
	// turn 2: its one call used up and the hold over: made anew
	fail(own[1].Source, time.Now().Add(-time.Hour))
	before, err := db.TurnJobs("chat:C")
	if err != nil {
		t.Fatal(err)
	}
	st := &jobForCounter{DB: db}
	m := &pastRecorder{}
	w := generate.NewWorker(st, m, "recording", time.Second)
	w.Configure(m, "recording", 0) // one call per job: the second turn's is used up
	h := backfillHandler(p, w, db)
	got := callPreview(t, h, http.MethodGet, "/memory/backfill/preview?chat_id=C", "")
	if got.InProgress != 1 || got.TotalEligible != 1 || got.Remake != 1 || !reflect.DeepEqual(got.Turns, []int{own[1].Source.Turn}) {
		t.Fatalf("failed turns: %+v", got)
	}
	if n := st.calls.Load(); n != 0 {
		t.Fatalf("the preview ran JobFor (INSERT IGNORE) %d times", n)
	}
	after, err := db.TurnJobs("chat:C")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("jobs changed: %+v -> %+v (%v)", before, after, err)
	}
	if len(m.prompts) != 0 {
		t.Fatalf("model called %d times", len(m.prompts))
	}
}

// Branch inheritance and an attached past: the inherited turns are counted
// as read, not as unmade, and only the chat's own unmade turn is asked.
func TestColdStartPreviewInheritedPast(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	y := u2LoadHTTP(t, p, "Y", 1)
	u2GenerateHTTP(t, db, y)
	if _, err := p.Process([]observe.Record{attEvent(2, "load", "X", memRow(0, "user", "xu", "", "문을 열었던 기록"), memRow(1, "char", "xa", "", "문을 열었다는 새 이야기"))}); err != nil {
		t.Fatal(err)
	}
	attCall(t, attachHandler(p, db, nil), "POST", "/chats/attach", `{"chat_id":"X","chats":["Y"]}`, 200)
	m := &pastRecorder{}
	h := backfillHandler(p, generate.NewWorker(db, m, "recording", time.Second), db)
	scope := pastScope(t, p, "chat:X")
	if len(scope) != 2 || !scope[0].Past {
		t.Fatalf("scope %+v", scope)
	}
	got := callPreview(t, h, http.MethodPost, "/memory/backfill/preview", `{"chat_id":"X"}`)
	if got.InheritedPastTurns != 1 || got.AttachedPastTurns != 1 || got.TotalTurns != 1 || got.AlreadyMade != 0 ||
		got.TotalEligible != 1 || !reflect.DeepEqual(got.Turns, []int{scope[1].Source.Turn}) || got.RemainingAfter != 0 ||
		got.EstimatedInputTokens <= 0 {
		t.Fatalf("attached past: %+v", got)
	}
	// the past's stored memory is read as KNOWN: it is in the estimate
	bare := callPreview(t, h, http.MethodGet, "/memory/backfill/preview?chat_id=X", "")
	if bare.EstimatedInputChars != got.EstimatedInputChars {
		t.Fatalf("GET and POST differ: %d vs %d", bare.EstimatedInputChars, got.EstimatedInputChars)
	}
	if g, _ := db.Grants("chat:X"); len(g) != 0 {
		t.Fatalf("granted %v", g)
	}
	if len(m.prompts) != 0 {
		t.Fatalf("model called %d times", len(m.prompts))
	}
}
