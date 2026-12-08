package generate

import (
	"errors"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"

	"github.com/go-sql-driver/mysql"
)

// saveAlwaysFails is the real store whose SaveGeneration always fails with
// err, as a value the database refuses fails every time.
type saveAlwaysFails struct {
	*store.DB
	err   error
	saves int
}

func (s *saveAlwaysFails) SaveGeneration(j store.Job, g store.Generation) ([]string, error) {
	s.saves++
	if s.err == nil {
		return s.DB.SaveGeneration(j, g)
	}
	return nil, s.err
}

func retryWaiting(w *Worker, key string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.retryAt[key]
	return ok
}

func received1406Chat(t *testing.T, err error) (*saveAlwaysFails, *fakeModel, *Worker, *lifecycle.Session) {
	db := testDB(t)
	st := &saveAlwaysFails{DB: db, err: err}
	m := &fakeModel{}
	w := NewWorker(st, m, "fake", time.Minute)
	s := lifecycle.NewSession("chat:A")
	s.Apply(snap(lifecycle.SourceOutputEvent, row("u1", "user", "", "하나"), row("a1", "char", "g1", "첫째")))
	goOn(s, row("u1", "user", "", "하나"), row("a1", "char", "g1", "첫째"))
	return st, m, w, s
}

// 12-02 live run: a received answer whose save failed with Error 1406 was
// stored again every 60 seconds, forever, and held the chat. A value the
// database refuses is given up at once: no timed retry is left.
func TestReceived1406SaveIsGivenUpNotRetriedForever(t *testing.T) {
	st, m, w, s := received1406Chat(t, &mysql.MySQLError{Number: 1406, Message: "Data too long for column 'kind' at row 1"})
	run(w, s)
	if st.saves != 1 || m.calls() != 1 {
		t.Fatalf("first run: saves %d calls %d", st.saves, m.calls())
	}
	j, _ := st.DB.JobFor(memory.Own(s)[0].Source)
	if j.State != "received" {
		t.Fatalf("job %q, want received (the answer kept)", j.State)
	}
	if retryWaiting(w, s.Key) {
		t.Fatal("a 1406 save failure is retried on a timer")
	}
	if got := w.Chat(s.Key).GivenUp; got != 1 {
		t.Fatalf("given up %d, want 1", got)
	}
	// a new notice (the chat goes on) tries the kept answer once more, without a model call
	run(w, s)
	if st.saves != 2 || m.calls() != 1 || retryWaiting(w, s.Key) {
		t.Fatalf("second notice: saves %d calls %d waiting %v", st.saves, m.calls(), retryWaiting(w, s.Key))
	}
}

// Any other store failure of a received answer is tried again after
// RetryDelays, at most len(RetryDelays) times, then given up.
func TestReceivedSaveFailureRetriesAreBounded(t *testing.T) {
	st, m, w, s := received1406Chat(t, errors.New("database down"))
	base := time.Now()
	for i := 0; i < 10; i++ {
		run(w, s)
		if !retryWaiting(w, s.Key) {
			break
		}
		w.mu.Lock()
		at := w.retryAt[s.Key]
		w.mu.Unlock()
		if want := RetryDelay(i + 1); at.Sub(w.now()) > want+time.Second || at.Sub(w.now()) < want-time.Second {
			t.Fatalf("retry %d waits %v, want %v", i+1, at.Sub(w.now()), want)
		}
		base = base.Add(RetryDelay(i+1) + time.Second)
		now := base
		w.now = func() time.Time { return now }
	}
	if want := len(RetryDelays) + 1; st.saves != want || m.calls() != 1 {
		t.Fatalf("saves %d calls %d, want %d saves and 1 call", st.saves, m.calls(), want)
	}
	if retryWaiting(w, s.Key) {
		t.Fatal("still waiting to retry after the bound")
	}
}

func TestReceivedStoreFailuresCleared(t *testing.T) {
	for _, action := range []string{"success", "forget", "clear"} {
		t.Run(action, func(t *testing.T) {
			st, m, w, s := received1406Chat(t, errors.New("database down"))
			run(w, s)
			key := memory.Own(s)[0].Source.Key()
			if w.storeFails[key] != 1 {
				t.Fatalf("failed stores = %d, want 1", w.storeFails[key])
			}
			switch action {
			case "success":
				st.err = nil
				now := w.now().Add(RetryDelay(1) + time.Second)
				w.now = func() time.Time { return now }
				run(w, s)
				if st.saves != 2 || m.calls() != 1 {
					t.Fatalf("recovery: saves %d calls %d", st.saves, m.calls())
				}
			case "forget":
				w.Forget(s.Key, []string{key})
			case "clear":
				w.Clear()
			}
			if _, ok := w.storeFails[key]; ok {
				t.Fatalf("%s retained the failure counter", action)
			}
		})
	}
}
