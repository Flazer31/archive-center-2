package generate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"
)

type failingKnownStore struct {
	*a30Store
	readErr   error
	turns     []int
	reads     int
	passReads int
}

func (s *failingKnownStore) JobFor(src memory.Source) (store.Job, error) {
	s.turns = append(s.turns, src.Turn)
	return s.a30Store.JobFor(src)
}

func (s *failingKnownStore) KnownFor([]memory.Source) (memory.Known, error) {
	s.reads++
	if s.reads <= s.passReads {
		return memory.Known{}, nil
	}
	return memory.Known{}, s.readErr
}

func TestChatStopsCascadingOnStoreReadErrorAndBacksOff(t *testing.T) {
	session := concurrencySession("store-failure", "first", "second", "third")
	fail := errors.New("synthetic store read error")
	st := &failingKnownStore{a30Store: a30New(), readErr: fail}
	st.sessions[session.Key] = session
	model := &fakeModel{}
	w := NewWorker(st, model, "fixture", time.Minute)
	now := time.Now()
	w.now = func() time.Time { return now }
	w.Notify(session.Key, memory.Own(session))
	for _, delay := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 30 * time.Minute} {
		w.retryDue()
		chat, n, ok := w.next(true)
		if !ok || chat != session.Key {
			t.Fatalf("next retry = %q, %v", chat, ok)
		}
		st.turns = nil
		w.chat(context.Background(), chat, n)
		if !slices.Equal(st.turns, []int{1, 1}) || len(st.jobs) != 1 {
			t.Fatalf("turns read = %v, jobs = %d", st.turns, len(st.jobs))
		}
		if got := w.Chat(chat).RetryAt.Sub(now); got != delay {
			t.Fatalf("store retry = %s, want %s", got, delay)
		}
		w.retryDue()
		if _, _, ok := w.next(true); ok {
			t.Fatal("store retry ran before its deadline")
		}
		now = now.Add(delay)
	}
	if model.calls() != 0 {
		t.Fatalf("model calls during failed reads = %d", model.calls())
	}
	w.Notify(session.Key, memory.Own(session))
	chat, n, ok := w.next(true)
	if !ok {
		t.Fatal("notify did not make the chat immediately runnable")
	}
	w.chat(context.Background(), chat, n)
	if got := w.Chat(chat).RetryAt.Sub(now); got != time.Minute {
		t.Fatalf("store retry after notify = %s", got)
	}
}

func TestIndexFailuresBackOffAndQueuedJobsWait(t *testing.T) {
	w := NewWorker(a30New(), nil, "", time.Minute)
	const session = "chat:fixture"
	now := time.Now()
	w.now = func() time.Time { return now }
	fail := errors.New("synthetic index error")
	w.Index = func(context.Context, []int64) error { return fail }
	w.queueIndex(session, []int64{1})
	for _, delay := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute} {
		chat, _, jobs, ok := w.nextIndex()
		if !ok || chat != session || !slices.Equal(jobs, []int64{1}) || w.index(context.Background(), chat, jobs) {
			t.Fatalf("index attempt = %q, %v, admitted=%v", chat, jobs, ok)
		}
		w.queueIndex(session, jobs)
		if _, _, _, ok := w.nextIndex(); ok {
			t.Fatal("queued index bypassed its retry deadline")
		}
		if got := w.indexRetry[session].Sub(now); got != delay {
			t.Fatalf("index retry = %s, want %s", got, delay)
		}
		now = now.Add(delay)
		w.retryDue()
	}
	w.Reindex(session)
	fail = nil
	chat, _, jobs, ok := w.nextIndex()
	if !ok || !w.index(context.Background(), chat, jobs) || w.indexFails[session] != 0 {
		t.Fatal("successful reindex did not clear the failure streak")
	}
}

func TestChatKeepsAnswerAndStopsOnFoldReadFailure(t *testing.T) {
	session := concurrencySession("fold-read-failure", "first", "second")
	st := &failingKnownStore{a30Store: a30New(), readErr: errors.New("synthetic fold read error"), passReads: 1}
	st.sessions[session.Key] = session
	model := &fakeModel{}
	w := NewWorker(st, model, "fixture", time.Minute)
	now := time.Now()
	w.now = func() time.Time { return now }
	first, second := memory.Own(session)[0].Source.Key(), memory.Own(session)[1].Source.Key()
	w.Notify(session.Key, memory.Own(session))
	run := func() {
		t.Helper()
		w.retryDue()
		chat, n, ok := w.next(true)
		if !ok || chat != session.Key {
			t.Fatalf("next chat = %q, admitted = %v", chat, ok)
		}
		w.chat(context.Background(), chat, n)
	}
	var answer *Answer
	for _, delay := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute} {
		run()
		job := st.jobs[first]
		held := w.held[first][job.ID]
		if held == nil || held.Response == "" || job.State == "done" || len(st.jobs) != 1 || model.calls() != 1 {
			t.Fatalf("held = %v, jobs = %v, calls = %d", held != nil, st.turns, model.calls())
		}
		if answer == nil {
			answer = held
		} else if held.Response != answer.Response {
			t.Fatal("retry changed the held response")
		}
		if got := w.Chat(session.Key).RetryAt.Sub(now); got != delay {
			t.Fatalf("retry wait = %s, want %s", got, delay)
		}
		w.retryDue()
		if _, _, ok := w.next(true); ok {
			t.Fatal("chat ran before the store read retry deadline")
		}
		now = now.Add(delay)
	}
	st.readErr = nil
	run()
	if st.jobs[first].State != "done" || st.jobs[second].State != "done" || len(w.held) != 0 || w.storeReadFails[session.Key] != 0 {
		t.Fatalf("recovery jobs = %v/%v, held = %v, store read failures = %d", st.jobs[first].State, st.jobs[second].State, len(w.held), w.storeReadFails[session.Key])
	}
	if model.calls() != 2 || turnLine.FindStringSubmatch(model.prompts[1])[1] != "second" {
		t.Fatalf("model calls = %d, want one per turn", model.calls())
	}
}

func TestIndexReadFailureCountsAsIndexFailure(t *testing.T) {
	w := NewWorker(a30New(), nil, "", time.Minute)
	now := time.Now()
	w.now = func() time.Time { return now }
	fail := errors.New("synthetic index read failure")
	const chat = "chat:index-read"
	var events int
	w.Event = func(kind, session string, turn int, err error) {
		if kind != "index_failed" || session != chat || turn != 0 || err != fail {
			t.Fatalf("index event = %s %s %d %v", kind, session, turn, err)
		}
		events++
	}
	w.indexReadFailed(context.Background(), chat, fail)
	if events != 1 || w.failed != 0 || w.indexFailed != 1 || w.lastError != fail.Error() || !w.indexRetry[chat].Equal(now.Add(time.Minute)) {
		t.Fatalf("index diagnostics = %v, events = %d", w.Diagnostics(), events)
	}
}

func TestMaintainContextReturnsResetCauseWhileWaiting(t *testing.T) {
	w := NewWorker(a30New(), nil, "", time.Minute)
	w.workMu.RLock()
	locked := true
	defer func() {
		if locked {
			w.workMu.RUnlock()
		}
	}()
	maintenanceDone := make(chan error, 1)
	go func() {
		maintenanceDone <- w.MaintainContext(t.Context(), func(context.Context) error {
			return errors.New("maintenance unexpectedly ran")
		})
	}()
	if !waitFor(t, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.maintenance == 1
	}) {
		t.Fatal("maintenance did not enter its lock wait")
	}
	resetDone := make(chan error, 1)
	go func() { resetDone <- w.Reset(func() error { return nil }) }()
	select {
	case err := <-maintenanceDone:
		if !errors.Is(err, errReset) {
			t.Fatalf("maintenance returned %v, want reset cause", err)
		}
	case <-time.After(time.Second):
		t.Fatal("maintenance did not cancel while the reader held the lock")
	}
	w.workMu.RUnlock()
	locked = false
	select {
	case err := <-resetDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("reset did not finish after the reader drained")
	}
}

// A real database/sql pool with a driver that can stay inside SQL until its
// query is cancelled. No port, provider or socket timeout is involved.
type blockedSQL struct {
	driver.Connector
	driver.Conn
	entered chan struct{}
	unblock chan struct{}
}

func (s *blockedSQL) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (s *blockedSQL) Close() error                                 { return nil }
func (s *blockedSQL) QueryContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if query == "foreground" {
		return nil, errForeground
	}
	s.entered <- struct{}{}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.unblock:
		return nil, errUnblocked
	}
}

var errForeground = errors.New("foreground SQL reached its connection")
var errUnblocked = errors.New("background fixture released")

type blockedSQLStore struct {
	Store
	pool *sql.DB
	keys []string
}

func (blockedSQLStore) workerSQLContexts() {}

func (s blockedSQLStore) query(ctx context.Context) error {
	_, err := s.pool.QueryContext(ctx, "background")
	if errors.Is(err, errUnblocked) {
		return nil
	}
	return err
}

func (s blockedSQLStore) SessionKeys() ([]string, error) { return s.keys, nil }
func (s blockedSQLStore) LoadSessionContext(ctx context.Context, _ string) (*lifecycle.Session, bool, error) {
	return nil, false, s.query(ctx)
}
func (s blockedSQLStore) RearmFailedJobsContext(ctx context.Context) (int64, error) {
	return 0, s.query(ctx)
}

func newBlockedSQLStore(t *testing.T, poolSize, chats int) (blockedSQLStore, *blockedSQL) {
	t.Helper()
	driver := &blockedSQL{entered: make(chan struct{}, chats*4+8), unblock: make(chan struct{})}
	pool := sql.OpenDB(driver)
	t.Cleanup(func() { pool.Close() })
	pool.SetMaxOpenConns(poolSize)
	st := blockedSQLStore{pool: pool}
	for i := 0; i < chats; i++ {
		st.keys = append(st.keys, fmt.Sprintf("chat:fixture-%d", i))
	}
	return st, driver
}

func TestResetCancelsBlockedSQLAndPoolWait(t *testing.T) {
	for _, mode := range []string{"active read and pool wait", "automatic rearm", "HUD rearm"} {
		t.Run(mode, func(t *testing.T) {
			st, conn := newBlockedSQLStore(t, 1, 1)
			w := NewWorker(st, &fakeModel{}, "fixture", time.Minute)
			switch mode {
			case "active read and pool wait":
				w.Index = func(context.Context, []int64) error { return nil }
				if err := w.Resume(); err != nil {
					t.Fatal(err)
				}
			case "automatic rearm":
				w.Rearm()
			case "HUD rearm":
				w.RetryTurnContext(st.keys[0], 1, st.query)
			}
			runFor(t, w)
			select {
			case <-conn.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("worker did not enter SQL")
			}
			if mode == "active read and pool wait" {
				waitUntil(t, "second runner waiting for the only connection", func() bool {
					return st.pool.Stats().WaitCount > 0
				})
			}
			resetFailure := errors.New("reset rolled back")
			done := make(chan error, 1)
			go func() { done <- w.Reset(func() error { return resetFailure }) }()
			select {
			case err := <-done:
				if !errors.Is(err, resetFailure) {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("reset waited for SQL after cancellation")
			}
			select {
			case <-conn.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("cancelled work was stranded after rollback")
			}
			close(conn.unblock)
			if d := w.Diagnostics(); d["generation_failures"] != 0 || d["index_failures"] != 0 {
				t.Fatalf("reset cancellation was recorded as a failure: %v", d)
			}
		})
	}
	for _, mode := range []string{"retry", "stop"} {
		t.Run(mode, func(t *testing.T) {
			db := testDB(t)
			s := concurrencySession("reset", "first")
			active := concurrencyModel(map[string]string{"first": "reset"})
			active.gates["first"] = make(chan struct{})
			w := NewWorker(db, active, "fixture", time.Minute)
			w.Retries = 0
			runFor(t, w)
			notify(w, s)
			waitUntil(t, "call to interrupt", func() bool { return active.count("first") == 1 })
			next := concurrencyModel(active.want)
			failed := errors.New("reset rolled back")
			err := w.Reset(func() error {
				if mode == "stop" {
					w.Configure(nil, "", 0)
				} else {
					w.Configure(next, "fixture", 0)
				}
				return failed
			})
			if !errors.Is(err, failed) {
				t.Fatalf("reset = %v", err)
			}
			src := concurrencySource(s, 0)
			wantAttempts := 1
			if mode == "stop" {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := w.Stop(ctx); err != nil {
					t.Fatal(err)
				}
				wantAttempts = 0
			} else {
				waitUntil(t, "same turn completed after reset rolled back", func() bool { return a57Done(db, src) })
			}
			job, err := db.JobFor(src)
			if err != nil || job.Attempts != wantAttempts || next.count("first") != wantAttempts || w.Diagnostics()["generation_failures"] != 0 {
				t.Fatalf("after %s job=%+v, error=%v, calls=%d, diagnostics=%v", mode, job, err, next.count("first"), w.Diagnostics())
			}
		})
	}
}

func TestLargeResumePreservesPoolHeadroom(t *testing.T) {
	st, conn := newBlockedSQLStore(t, 8, 32)
	w := NewWorker(st, &fakeModel{}, "fixture", time.Minute)
	w.Index = func(context.Context, []int64) error { return nil }
	w.SetMaxChatRunners(4)
	w.SetMaxIndexRunners(4)
	w.LimitAutomaticRunners(true, true)
	if err := w.Resume(); err != nil {
		t.Fatal(err)
	}
	runFor(t, w)
	waitUntil(t, "both lanes launched with five connections", func() bool {
		return st.pool.Stats().InUse == 5 && len(conn.entered) == 5
	})
	var foreground []*sql.Conn
	defer func() {
		for _, c := range foreground {
			c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for range 3 {
		c, err := st.pool.Conn(ctx)
		if err != nil {
			t.Fatalf("foreground could not acquire reserved connection: %v", err)
		}
		foreground = append(foreground, c)
		if _, err := c.QueryContext(ctx, "foreground"); !errors.Is(err, errForeground) {
			t.Fatalf("foreground SQL: %v", err)
		}
	}
}
