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

// M-143: one turn's finished memory does not hide another turn's pending or
// failed one, a job of a text the turn no longer has says nothing, and a
// branch's copy tells the parent's state too.
func TestEmptyReasonReadsEveryTurnsCurrentJob(t *testing.T) {
	db := modelsDB(t)
	turn := func(session string, n int, reply string) memory.ScopedTurn {
		return memory.ScopedTurn{Confirmed: true, Source: memory.Source{Session: session, Turn: n,
			Members: []memory.SourceMember{{Data: "입력"}}, Responses: []memory.SourceResponse{{Data: reply}}}}
	}
	made := func(src memory.Source) {
		u3Save(t, db, src, `{"entities":[{"id":"n1","name":"리나"}],"memories":[{"id":"m1","kind":"fact","about":"n1","slot":"직업","body":"리나는 약사다"}]}`)
	}
	pending := func(src memory.Source) store.Job {
		j, err := db.JobFor(src)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	fail := func(src memory.Source) {
		j := pending(src)
		db.StartAttempt(j)
		if err := db.FailJob(j, "m", "p", "[]", "provider down", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, want string, d store.Delivery, scope ...memory.ScopedTurn) {
		t.Helper()
		if got := emptyReason(db, scope, d); got != want {
			t.Fatalf("%s: %q, want %q", name, got, want)
		}
	}
	ok, wait, bad, none := turn("chat:M143", 1, "하나"), turn("chat:M143", 2, "둘"), turn("chat:M143", 3, "셋"), turn("chat:M143", 4, "넷")
	made(ok.Source)
	pending(wait.Source)
	fail(bad.Source)
	check("done alone", "no_candidates", store.Delivery{}, ok, none)
	check("done and pending", "generation_pending", store.Delivery{}, ok, wait)
	check("done and failed", "generation_failed", store.Delivery{}, ok, bad)
	check("pending and failed", "generation_pending", store.Delivery{}, bad, wait)
	check("candidates", "none_selected", store.Delivery{Candidates: 1}, ok, wait)
	check("all shown", "all_in_window", store.Delivery{Window: 2}, ok, wait)

	// the turn was rerolled: the old reply's finished job is not its state
	old, now := turn("chat:M143", 5, "옛 답"), turn("chat:M143", 5, "새 답")
	made(old.Source)
	check("rerolled, not asked yet", "no_stored_memory", store.Delivery{}, now)
	fail(now.Source)
	check("rerolled, failed", "generation_failed", store.Delivery{}, now)

	off := wait
	off.Off = true
	check("a turn turned off", "no_candidates", store.Delivery{}, ok, off)
	check("only turned off", "no_stored_memory", store.Delivery{}, off)
}

// The parent's own memory on the way is told for a branch that has none.
func TestEmptyReasonTellsTheParentsState(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	if _, err := pipe.Process([]observe.Record{memEvent(1, "load", "A", memRow(0, "user", "u1", "", "리나를 만났다"), memRow(1, "char", "a1", "g1", "첫째"))}); err != nil {
		t.Fatal(err)
	}
	marker := `{"i":2,"role":"char","chat_id":"mk","is_comment":true,"disabled":true,"data":{"text":"{{specialcomment::branchedfrom::A::이름::a1::}}"}}`
	if _, err := pipe.Process([]observe.Record{memEvent(2, "beforeRequest", "B", memRow(0, "user", "ub", "", "리나를 만났다"), memRow(1, "char", "ab", "g1", "첫째"), marker, memRow(3, "user", "next", "", "묻는다"))}); err != nil {
		t.Fatal(err)
	}
	var scope []memory.ScopedTurn
	pipe.WithSession("chat:B", func(s *lifecycle.Session) { scope = memory.ScopeOf(s) })
	if len(scope) == 0 || !scope[0].Inherited || scope[0].OwnSource().Key() == scope[0].Source.Key() {
		t.Fatalf("fixture: %+v", scope)
	}
	if _, err := db.JobFor(scope[0].Source); err != nil {
		t.Fatal(err)
	}
	own, err := db.SourceJobState(scope[0].OwnSource())
	if err != nil {
		t.Fatal(err)
	}
	if own != "" {
		t.Fatalf("fixture: the branch's own job is %q", own)
	}
	if got := emptyReason(db, scope, store.Delivery{}); got != "generation_pending" {
		t.Fatalf("parent on the way: %q", got)
	}
	u3Save(t, db, scope[0].OwnSource(), `{"entities":[{"id":"n1","name":"리나"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"리나는 약사다"}]}`)
	if got := emptyReason(db, scope, store.Delivery{}); got != "no_candidates" {
		t.Fatalf("the branch made its own: %q", got)
	}
}
