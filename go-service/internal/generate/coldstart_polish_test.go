package generate

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

// The user's remake of a history turn is kept as the user's in the database:
// a cancel after a restart leaves it, with or without a cold start asking
// for the chat's turns too, and the turn is made.
func TestColdStartPolishRemakeIsKept(t *testing.T) {
	for name, started := range map[string]bool{"remake alone": false, "a start after it": true} {
		t.Run(name, func(t *testing.T) {
			db := testDB(t)
			s := history(t, db)
			own := memory.Own(s)
			if own[1].Confirmed {
				t.Fatal("fixture: turn 2 is confirmed")
			}
			if err := db.RemakeGeneration(own[1].Source); err != nil {
				t.Fatal(err)
			}
			want := 0
			if started {
				m70Tick()
				want = 2
				if asked, err := NewWorker(db, nil, "", time.Minute).Backfill(s.Key, own, 0, false); err != nil || len(asked) != 3 {
					t.Fatalf("asked %v %v", asked, err)
				}
			}
			m70Tick()
			w := NewWorker(db, &fakeModel{}, "fake", time.Minute) // the restart
			if n, err := w.CancelBackfill(s.Key); err != nil || n != want {
				t.Fatalf("dropped %d %v, want %d", n, err, want)
			}
			if g := m70Grants(t, db, s.Key); !slices.Equal(g, []int{2}) {
				t.Fatalf("still asked for %v, want the user's turn 2", g)
			}
			chatNow(w, s.Key, notice{turns: own})
			if got := bodies(t, db, s); len(got) != 1 || len(got[2]) != 1 {
				t.Fatalf("made %v, want turn 2 alone", got)
			}
		})
	}
}

// coldStartPolishCancel cancels a chat's cold start while something else
// goes on, which must not hold it up.
func coldStartPolishCancel(t *testing.T, w *Worker, session string, want int) {
	t.Helper()
	type answer struct {
		n   int
		err error
	}
	done := make(chan answer, 1)
	go func() {
		n, err := w.CancelBackfill(session)
		done <- answer{n, err}
	}()
	select {
	case a := <-done:
		if a.err != nil || a.n != want {
			t.Fatalf("dropped %d %v, want %d", a.n, a.err, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the cancel waits for the retry")
	}
}

// A cancel that comes after a retry was picked up and before it is stored
// keeps the retried turn, as one before and one after that do.
func TestColdStartPolishCancelWhileARetryIsStored(t *testing.T) {
	d := m70New()
	s := a30Session("chat:A", a30Rows(3)...)
	d.sessions[s.Key] = s
	own := memory.Own(s)
	w := NewWorker(d, &m70Model{}, "fake", time.Minute)
	if asked, err := w.Backfill(s.Key, own, 0, false); err != nil || len(asked) != 3 {
		t.Fatalf("asked %v %v", asked, err)
	}
	entered, open := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(open) })
	defer release()
	w.RetryTurn(s.Key, 3, func() error {
		close(entered)
		<-open
		d.own(own[2].Source, false)
		return nil
	})
	stored := make(chan bool, 1)
	go func() { stored <- w.rearmTurnsNow(context.Background()) }()
	<-entered
	coldStartPolishCancel(t, w, s.Key, 2)
	release()
	if !<-stored {
		t.Fatal("the retry was not stored")
	}
	if len(w.turnRearms) != 0 {
		t.Fatalf("the stored retry is left to do again: %v", w.turnRearms)
	}
	coldStartPolishCancel(t, w, s.Key, 0)
	if g := m70Grants(t, d, s.Key); !slices.Equal(g, []int{3}) {
		t.Fatalf("still asked for %v, want the retried turn 3", g)
	}
	chatNow(w, s.Key, notice{turns: own})
	if !slices.Equal(d.madeTurns(), []int{3}) {
		t.Fatalf("made %v, want the retried turn 3", d.madeTurns())
	}
}

// The same through the dispatcher and the database: the retry goes on to its
// end and makes its turn alone.
func TestColdStartPolishStoredRetryCompletes(t *testing.T) {
	db := testDB(t)
	s := history(t, db)
	own := memory.Own(s)
	if _, err := db.JobFor(own[2].Source); err != nil {
		t.Fatal(err)
	}
	m := &m70Model{}
	w := NewWorker(db, m, "fake", time.Minute)
	if asked, err := w.Backfill(s.Key, own, 0, false); err != nil || len(asked) != 3 {
		t.Fatalf("asked %v %v", asked, err)
	}
	entered, open := make(chan struct{}), make(chan struct{})
	enter, release := sync.OnceFunc(func() { close(entered) }), sync.OnceFunc(func() { close(open) })
	w.RetryTurn(s.Key, 3, func() error {
		enter()
		<-open
		return db.RearmHUDTurn(own[2].Source)
	})
	runFor(t, w)
	t.Cleanup(release) // before the worker is waited for
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the retry was not picked up")
	}
	coldStartPolishCancel(t, w, s.Key, 2)
	release()
	waitUntil(t, "the retried turn", func() bool { return len(bodies(t, db, s)[3]) == 1 })
	waitUntil(t, "the run's end", func() bool { return !w.Making(s.Key) })
	if got := bodies(t, db, s); len(got) != 1 || m.calls() != 1 {
		t.Fatalf("made %v with %d calls, want turn 3 alone", got, m.calls())
	}
}

// coldStartPolishStore calls during once, while the jobs of its chat are
// being read.
type coldStartPolishStore struct {
	*m70Store
	chat   string
	during func()
}

func (d *coldStartPolishStore) DoneKeys(session string) (map[string]bool, error) {
	if session == d.chat && d.during != nil {
		during := d.during
		d.during = nil
		during()
	}
	return d.m70Store.DoneKeys(session)
}

// A turn whose last call a crash cut off is given up, also when another chat
// begins a turn while its jobs are read, so a start makes it again. A turn
// of its own chat begun meanwhile may be that very call: it is not judged
// given up yet.
func TestColdStartPolishAnotherChatsTurnDoesNotHideAGivenUpOne(t *testing.T) {
	d := &coldStartPolishStore{m70Store: m70New(), chat: "chat:A"}
	a, b := a30Session("chat:A", a30Rows(1)...), a30Session("chat:B", a30Rows(1)...)
	ownA, ownB := memory.Own(a), memory.Own(b)
	w := NewWorker(d, &m70Model{}, "fake", time.Minute)
	w.Retries = 1
	key := ownA[0].Source.Key()
	j, _ := d.JobFor(ownA[0].Source)
	j.State, j.Attempts, j.NextAt = "requested", 2, time.Time{}
	d.jobs[key] = j
	d.Grant(a.Key, []memory.Source{ownA[0].Source})
	d.Grant(b.Key, []memory.Source{ownB[0].Source})

	d.during = func() { chatNow(w, b.Key, notice{turns: ownB}) }
	if st := m70States(t, w, a); st[1].State != TurnGivenUp {
		t.Fatalf("the turn is %q while chat B made one, want given up", st[1].State)
	}
	if len(d.made) != 1 || d.made[0].Session != b.Key {
		t.Fatalf("fixture: made %v, want chat B's turn", d.made)
	}

	own := func() { // a call of this chat begins and ends
		w.beginMaking(a.Key, key)
		w.endMaking(a.Key)
	}
	d.during = own
	if st := m70States(t, w, a); st[1].State != TurnWaiting {
		t.Fatalf("the turn is %q while its own chat began one, want waiting", st[1].State)
	}

	other := func() { // a call of chat B begins and ends
		w.beginMaking(b.Key, ownB[0].Source.Key())
		w.endMaking(b.Key)
	}
	d.during = other
	plan, err := w.BackfillPreview(a.Key, ownA, 0, false)
	if err != nil || plan.Remake != 1 || plan.InProgress != 0 || !slices.Equal(plan.Turns, []int{1}) {
		t.Fatalf("preview %+v %v, want turn 1 made again", plan, err)
	}
	d.during = other
	if asked, err := w.Backfill(a.Key, ownA, 0, false); err != nil || !slices.Equal(asked, []int{1}) {
		t.Fatalf("asked %v %v", asked, err)
	}
	if d.jobs[key].Attempts != 0 {
		t.Fatalf("the job was not made anew: %+v", d.jobs[key])
	}
	if d.during != nil || len(w.reading) != 0 {
		t.Fatalf("reads left: %d", len(w.reading))
	}
}
