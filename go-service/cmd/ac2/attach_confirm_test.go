package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

// 1.10 confirm_trailing on attach, copy and move. A chat loaded with one
// replied turn (u2LoadHTTP) has that turn unconfirmed and without memory:
// the pending trailing turn.

func ctPost(t *testing.T, h http.HandlerFunc, path, body string, code int) chatOpResponse {
	t.Helper()
	r := httptest.NewRecorder()
	h(r, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	if r.Code != code {
		t.Fatalf("%s %s: %d %s", path, body, r.Code, r.Body.String())
	}
	var out chatOpResponse
	json.Unmarshal(r.Body.Bytes(), &out)
	return out
}

func ctErrCode(t *testing.T, h http.HandlerFunc, path, body string, code int, want string) {
	t.Helper()
	r := httptest.NewRecorder()
	h(r, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	var v map[string]string
	json.Unmarshal(r.Body.Bytes(), &v)
	if r.Code != code || v["code"] != want {
		t.Fatalf("%s %s: %d %s, want %d %s", path, body, r.Code, r.Body.String(), code, want)
	}
}

// ctConfirmed reads the stored chat's first active turn's confirmation.
func ctConfirmed(t *testing.T, db *store.DB, key string) bool {
	t.Helper()
	s, ok, err := db.LoadSession(key)
	if err != nil || !ok || len(s.ActiveTurns()) == 0 {
		t.Fatalf("load %s: %v %v", key, ok, err)
	}
	turns := s.ActiveTurns()
	return turns[len(turns)-1].Confirmed
}

// ctMake stores a made memory for a source, as the worker would.
func ctMake(t *testing.T, db *store.DB, src memory.Source) {
	t.Helper()
	job, err := db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	output := `{"memories":[{"id":"m1","kind":"event","body":"마지막 장면"}]}`
	o, notes := memory.Parse(output)
	if _, err := db.SaveGeneration(job, store.Generation{Output: o, Response: output, Notes: notes}); err != nil {
		t.Fatal(err)
	}
}

// ctWait replaces waitTrailing for one test.
func ctWait(t *testing.T, fn func(ctx context.Context, db *store.DB, worker *generate.Worker, key string, turn memory.ScopedTurn) error) {
	t.Helper()
	was := waitTrailing
	waitTrailing = fn
	t.Cleanup(func() { waitTrailing = was })
}

// The read-only paths list the pending turn and write nothing; the cycle
// check runs before any turn is confirmed.
func TestAttachTrailingDetectedWithoutWrites(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	u2LoadHTTP(t, pipe, "S", 1)
	u2LoadHTTP(t, pipe, "X", 2)
	worker := generate.NewWorker(db, nil, "", time.Second)
	h := attachHandler(pipe, db, worker)
	preview := attCall(t, h, "POST", "/chats/attach", `{"chat_id":"X","chats":["S"],"dry_run":true,"confirm_trailing":true}`, 200)
	if !preview.DryRun || len(preview.PendingTrailing) != 1 || len(preview.ConfirmedTrailing) != 0 {
		t.Fatalf("preview: %+v", preview)
	}
	if p := preview.PendingTrailing[0]; p.ChatID != "S" || p.TurnID == 0 || p.DisplayTurn != 1 || !p.HasReply {
		t.Fatalf("pending: %+v", p)
	}
	if ctConfirmed(t, db, "chat:S") || attPastRows(t, db, "chat:X") != 0 {
		t.Fatal("a dry run wrote")
	}
	// confirm_trailing not given: attached as before, nothing confirmed
	plain := attCall(t, h, "POST", "/chats/attach", `{"chat_id":"X","chats":["S"]}`, 200)
	if len(plain.PendingTrailing) != 1 || len(plain.ConfirmedTrailing) != 0 || ctConfirmed(t, db, "chat:S") {
		t.Fatalf("default: %+v", plain)
	}
	if got := attCall(t, h, "GET", "/chats/attach?chat_id=X", "", 200); len(got.PendingTrailing) != 1 || got.PendingTrailing[0].ChatID != "S" {
		t.Fatalf("GET pending: %+v", got)
	}
	// detach writes no confirmation either
	attCall(t, h, "POST", "/chats/attach", `{"chat_id":"X","detach":true,"confirm_trailing":true}`, 200)
	if ctConfirmed(t, db, "chat:S") {
		t.Fatal("detach confirmed")
	}
	// S reads X as its past: attaching S to X is a cycle, refused before
	// S's turn is confirmed
	attCall(t, h, "POST", "/chats/attach", `{"chat_id":"S","chats":["X"]}`, 200)
	attCall(t, h, "POST", "/chats/attach", `{"chat_id":"X","chats":["S"],"confirm_trailing":true}`, 400)
	if ctConfirmed(t, db, "chat:S") {
		t.Fatal("a refused cycle confirmed the trailing turn")
	}
}

// Attach confirms the source's trailing turn, freezes the past as it is
// then and leaves the memory to the worker (told, not waited for).
func TestAttachConfirmTrailingAsync(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	s := u2LoadHTTP(t, pipe, "S", 1)
	u2LoadHTTP(t, pipe, "X", 2)
	src := memory.SourceOf(s.Key, s.ActiveTurns()[0])
	worker := generate.NewWorker(db, nil, "", time.Second)
	h := attachHandler(pipe, db, worker)
	got := attCall(t, h, "POST", "/chats/attach", `{"chat_id":"X","chats":["S"],"confirm_trailing":true}`, 200)
	if len(got.ConfirmedTrailing) != 1 || got.ConfirmedTrailing[0].ChatID != "S" || len(got.PendingTrailing) != 0 {
		t.Fatalf("attach: %+v", got)
	}
	if !ctConfirmed(t, db, "chat:S") || !worker.Chat("chat:S").Waiting {
		t.Fatalf("source not confirmed or not told: %+v", worker.Chat("chat:S"))
	}
	stored, ok, err := db.LoadSession("chat:X")
	if err != nil || !ok || len(stored.Past) != 1 {
		t.Fatalf("past: %+v %v", stored, err)
	}
	var frozen memory.Source
	json.Unmarshal([]byte(stored.Past[0].Source), &frozen)
	if frozen.Key() != src.Key() {
		t.Fatal("the past is not the confirmed turn's source")
	}
	// made later, the attached chat reads it
	ctMake(t, db, src)
	if after := attCall(t, h, "GET", "/chats/attach?chat_id=X", "", 200); after.Memories == 0 || len(after.PendingTrailing) != 0 {
		t.Fatalf("after the memory: %+v", after)
	}
}

// Copy: phase 1 confirms and releases both locks, the wait holds none, and
// phase 3 reads again before copying the made memory.
func TestCopyConfirmTrailingTwoPhase(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	u2LoadHTTP(t, pipe, "S", 1)
	d := u2LoadHTTP(t, pipe, "D", 2)
	worker := generate.NewWorker(db, nil, "", time.Second)
	h := chatOpsHandler(pipe, db, worker, nil)
	preview := ctPost(t, h, "/chats/copy", `{"from":"S","to":"D","dry_run":true,"confirm_trailing":true}`, 200)
	if len(preview.PendingTrailing) != 1 || ctConfirmed(t, db, "chat:S") {
		t.Fatalf("preview: %+v", preview)
	}
	waited := false
	ctWait(t, func(ctx context.Context, db *store.DB, w *generate.Worker, key string, turn memory.ScopedTurn) error {
		waited = true
		if key != "chat:S" || !ctConfirmed(t, db, key) {
			t.Errorf("waiting on %s before its confirmation", key)
		}
		// neither lock is held while waiting
		free := make(chan struct{})
		go func() {
			pipe.WithSession("chat:S", func(*lifecycle.Session) {})
			w.WithChatOperation(func() error { return nil })
			close(free)
		}()
		select {
		case <-free:
		case <-time.After(5 * time.Second):
			t.Error("a lock is held during the wait")
		}
		ctMake(t, db, turn.Source)
		return nil
	})
	got := ctPost(t, h, "/chats/copy", `{"from":"S","to":"D","confirm_trailing":true}`, 200)
	if !waited || len(got.ConfirmedTrailing) != 1 || len(got.PendingTrailing) != 0 || got.CopiedTurns != 1 || got.CopiedMemories == 0 {
		t.Fatalf("copy: waited %v %+v", waited, got)
	}
	list, err := db.ChatMemories(d.Key, memory.Own(d))
	if err != nil || len(list) == 0 {
		t.Fatalf("destination memory: %v %v", list, err)
	}
}

// A reroll during the wait: the copy and the move are refused, the move's
// source stays.
func TestMoveConfirmTrailingRerollDuringWait(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	u2LoadHTTP(t, pipe, "S", 1)
	u2LoadHTTP(t, pipe, "D", 2)
	worker := generate.NewWorker(db, nil, "", time.Second)
	h := chatOpsHandler(pipe, db, worker, nil)
	ctWait(t, func(_ context.Context, db *store.DB, _ *generate.Worker, _ string, turn memory.ScopedTurn) error {
		ctMake(t, db, turn.Source)
		if _, err := pipe.Process([]observe.Record{memEvent(5, "load", "S", memRow(0, "user", "Su", "", "입력"), memRow(1, "char", "Sa", "", "다시 쓴 응답"))}); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	ctErrCode(t, h, "/chats/move", `{"from":"S","to":"D","confirm_trailing":true}`, http.StatusConflict, "trailing_changed")
	if _, ok, err := db.LoadSession("chat:S"); err != nil || !ok {
		t.Fatalf("the move's source is gone: %v %v", ok, err)
	}
	d, _, _ := db.LoadSession("chat:D")
	if list, err := db.ChatMemories(d.Key, memory.Own(d)); err != nil || len(list) != 0 {
		t.Fatalf("copied on a refused move: %v %v", list, err)
	}
}

// A memory not made (the call failed, no critic): the move is refused and
// its source kept; the turn stays confirmed, made later as any turn.
func TestMoveConfirmTrailingGenerationFailureKeepsSource(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	u2LoadHTTP(t, pipe, "S", 1)
	u2LoadHTTP(t, pipe, "D", 2)
	worker := generate.NewWorker(db, nil, "", time.Second)
	h := chatOpsHandler(pipe, db, worker, nil)
	// the real wait: no critic is set, so the worker is not making it
	was := trailingPoll
	trailingPoll = 10 * time.Millisecond
	t.Cleanup(func() { trailingPoll = was })
	ctErrCode(t, h, "/chats/move", `{"from":"S","to":"D","confirm_trailing":true}`, http.StatusConflict, "trailing_confirm_failed")
	if _, ok, err := db.LoadSession("chat:S"); err != nil || !ok || !ctConfirmed(t, db, "chat:S") {
		t.Fatalf("source after a failed move: %v %v", ok, err)
	}
	// no worker at all: refused before anything is confirmed
	u2LoadHTTP(t, pipe, "T", 3)
	ctErrCode(t, chatOpsHandler(pipe, db, nil, nil), "/chats/move", `{"from":"T","to":"D","confirm_trailing":true}`, http.StatusConflict, "trailing_confirm_failed")
	if ctConfirmed(t, db, "chat:T") {
		t.Fatal("confirmed with no worker")
	}
}

// Copies in reversed directions at once finish: one lock order, no lock
// held while waiting.
func TestCopyConfirmTrailingReversedNoDeadlock(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	u2LoadHTTP(t, pipe, "A", 1)
	u2LoadHTTP(t, pipe, "B", 2)
	worker := generate.NewWorker(db, nil, "", time.Second)
	h := chatOpsHandler(pipe, db, worker, nil)
	var mu sync.Mutex
	ctWait(t, func(_ context.Context, db *store.DB, _ *generate.Worker, _ string, turn memory.ScopedTurn) error {
		mu.Lock()
		defer mu.Unlock()
		if state, err := db.SourceJobState(turn.Source); err == nil && state != "done" {
			ctMake(t, db, turn.Source)
		}
		return nil
	})
	type answer struct {
		code int
		body string
	}
	done := make(chan answer, 2)
	var wg sync.WaitGroup
	for _, body := range []string{`{"from":"A","to":"B","confirm_trailing":true}`, `{"from":"B","to":"A","confirm_trailing":true}`} {
		wg.Add(1)
		go func(body string) {
			defer wg.Done()
			r := httptest.NewRecorder()
			h(r, httptest.NewRequest(http.MethodPost, "/chats/copy", strings.NewReader(body)))
			done <- answer{r.Code, r.Body.String()}
		}(body)
	}
	// both copies end before any failure is reported, so neither runs on
	// after the test closes its database
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(30 * time.Second):
		t.Fatal("reversed copies deadlocked")
	}
	close(done)
	var bad []string
	for a := range done {
		// either copy may meet the other's confirmation first; both end
		if a.code != 200 && a.code != http.StatusConflict {
			bad = append(bad, fmt.Sprintf("%d %s", a.code, a.body))
		}
	}
	if len(bad) > 0 {
		t.Fatalf("copy answered %v", bad)
	}
}

// a move whose confirm_trailing failed left the source's final
// turn confirmed without memory. A retry must not read it as nothing
// pending and delete the source: it remakes and waits for that turn again,
// failing (409, source kept) until the memory is made, then moves it.
func TestMoveConfirmTrailingRetryAfterFailureKeepsSource(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	u2LoadHTTP(t, pipe, "S", 1)
	d := u2LoadHTTP(t, pipe, "D", 2)
	worker := generate.NewWorker(db, nil, "", time.Second)
	h := chatOpsHandler(pipe, db, worker, nil)
	attempt := 0
	ctWait(t, func(_ context.Context, db *store.DB, _ *generate.Worker, key string, turn memory.ScopedTurn) error {
		attempt++
		if key != "chat:S" || !ctConfirmed(t, db, key) {
			t.Errorf("attempt %d waits on %s unconfirmed", attempt, key)
		}
		switch attempt {
		case 1:
			// the call fails with its calls used up
			job, err := db.JobFor(turn.Source)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 4; i++ {
				db.StartAttempt(job)
			}
			if err := db.FailJob(job, "m", "", "", "provider down", time.Now().Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
			return errTrailingFailed
		case 2:
			// the retry made the failed job again before waiting
			if state, err := db.SourceJobState(turn.Source); err != nil || state != "requested" {
				t.Errorf("retry did not remake the failed job: %q %v", state, err)
			}
			return errTrailingFailed
		default:
			ctMake(t, db, turn.Source)
			return nil
		}
	})
	body := `{"from":"S","to":"D","confirm_trailing":true}`
	ctErrCode(t, h, "/chats/move", body, http.StatusConflict, "trailing_confirm_failed")
	if !ctConfirmed(t, db, "chat:S") {
		t.Fatal("attempt 1 did not confirm")
	}
	// Reopening either dialog shows the unfinished turn without opt-in.
	for _, op := range []string{"move", "copy"} {
		preview := ctPost(t, h, "/chats/"+op, `{"from":"S","to":"D","dry_run":true}`, 200)
		if len(preview.UnfinishedTrailing) != 1 || len(preview.PendingTrailing) != 0 || attempt != 1 {
			t.Fatalf("%s retry preview: %+v (waits %d)", op, preview, attempt)
		}
	}
	source, ok, err := db.LoadSession("chat:S")
	if err != nil || !ok {
		t.Fatalf("preview removed the source: %v %v", ok, err)
	}
	if state, err := db.SourceJobState(memory.Own(source)[0].Source); err != nil || state != "failed" {
		t.Fatalf("preview touched the failed source job: %q %v", state, err)
	}
	if state, err := db.SourceJobState(memory.Own(d)[0].Source); err != nil || state != "" {
		t.Fatalf("preview touched the destination: %q %v", state, err)
	}
	ctErrCode(t, h, "/chats/move", body, http.StatusConflict, "trailing_confirm_failed")
	if attempt != 2 {
		t.Fatalf("retry skipped the wait: %d waits", attempt)
	}
	if _, ok, err := db.LoadSession("chat:S"); err != nil || !ok {
		t.Fatalf("a failed retry deleted the source: %v %v", ok, err)
	}
	if list, err := db.ChatMemories(d.Key, memory.Own(d)); err != nil || len(list) != 0 {
		t.Fatalf("copied on a failed retry: %v %v", list, err)
	}
	got := ctPost(t, h, "/chats/move", body, 200)
	if attempt != 3 || len(got.ConfirmedTrailing) != 1 || got.CopiedTurns != 1 || got.CopiedMemories == 0 {
		t.Fatalf("third attempt: waits %d %+v", attempt, got)
	}
	if _, ok, err := db.LoadSession("chat:S"); err != nil || ok {
		t.Fatalf("source not moved: %v %v", ok, err)
	}
	if list, err := db.ChatMemories(d.Key, memory.Own(d)); err != nil || len(list) == 0 {
		t.Fatalf("final memory not moved: %v %v", list, err)
	}
}

// the destination lacks the source's final turn. A move with
// confirm_trailing is refused before anything is confirmed or made: the
// memory would be made and then deleted with the source uncopied.
func TestMoveConfirmTrailingUnmatchedRefusedBeforeConfirm(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	s := u2LoadHTTP(t, pipe, "S", 1)
	if _, err := pipe.Process([]observe.Record{memEvent(2, "load", "D", memRow(0, "user", "Du", "", "다른 입력"), memRow(1, "char", "Da", "", "다른 응답"))}); err != nil {
		t.Fatal(err)
	}
	rec := &pastRecorder{}
	worker := generate.NewWorker(db, rec, "m", time.Second)
	h := chatOpsHandler(pipe, db, worker, nil)
	waited := false
	ctWait(t, func(context.Context, *store.DB, *generate.Worker, string, memory.ScopedTurn) error {
		waited = true
		return nil
	})
	// the preview reports the turn unmatched, without an error
	if preview := ctPost(t, h, "/chats/move", `{"from":"S","to":"D","dry_run":true,"confirm_trailing":true}`, 200); preview.UnmatchedTurns != 1 || len(preview.PendingTrailing) != 1 {
		t.Fatalf("preview: %+v", preview)
	}
	for _, op := range []string{"move", "copy"} {
		ctErrCode(t, h, "/chats/"+op, `{"from":"S","to":"D","confirm_trailing":true}`, http.StatusConflict, "trailing_unmatched")
	}
	src := memory.SourceOf(s.Key, s.ActiveTurns()[0])
	state, err := db.SourceJobState(src)
	if err != nil || state != "" || ctConfirmed(t, db, "chat:S") || waited || worker.Chat("chat:S").Waiting {
		t.Fatalf("an unmatched trailing turn was confirmed or made: job %q %v waited %v", state, err, waited)
	}
	rec.mu.Lock()
	calls := len(rec.prompts)
	rec.mu.Unlock()
	if calls != 0 {
		t.Fatalf("critic called %d times", calls)
	}
	if after, ok, err := db.LoadSession("chat:S"); err != nil || !ok || len(after.ActiveTurns()) != 1 {
		t.Fatalf("source not intact: %v %v", ok, err)
	}
	// without confirm_trailing the move runs as before (unmatched, deleted)
	if got := ctPost(t, h, "/chats/move", `{"from":"S","to":"D"}`, 200); got.UnmatchedTurns != 1 || got.DeletedTurns != 1 {
		t.Fatalf("default move: %+v", got)
	}
}

func TestW2A2MoveConfirmedTrailingStillRequiresMatch(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	s := u2LoadHTTP(t, pipe, "S", 1)
	u2LoadHTTP(t, pipe, "D", 2)
	h := chatOpsHandler(pipe, db, nil, nil)
	ctPost(t, h, "/chats/move", `{"from":"S","to":"D","dry_run":true,"confirm_trailing":true}`, 200)
	if err := pipe.Locked(func(l pipeline.Locked) error {
		confirmed, err := l.ConfirmTrailing(s.Key, s.ActiveTurns()[0].ID)
		if err == nil {
			ctMake(t, db, memory.Own(confirmed)[0].OwnSource())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pipe.Process([]observe.Record{memEvent(3, "load", "D", memRow(0, "user", "Du", "", "changed input"), memRow(1, "char", "Da", "", "changed reply"))}); err != nil {
		t.Fatal(err)
	}
	ctErrCode(t, h, "/chats/move", `{"from":"S","to":"D","confirm_trailing":true}`, http.StatusConflict, "trailing_unmatched")
	if after, found, err := db.LoadSession(s.Key); err != nil || !found || len(after.ActiveTurns()) != 1 {
		t.Fatalf("source was deleted: %v %v", found, err)
	}
	if list, err := db.ChatMemories(s.Key, memory.Own(s)); err != nil || len(list) != 1 {
		t.Fatalf("source memory changed: %v %v", list, err)
	}
}
