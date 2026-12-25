package generate

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// m70Store is the memory-only fake with what a cancel and the turn states
// read: which turns the cold start asked for, and how far each job's calls
// went.
type m70Store struct {
	*a30Store
	cold map[string]map[int]bool
}

func m70New() *m70Store {
	return &m70Store{a30Store: a30New(), cold: map[string]map[int]bool{}}
}

// own notes who asked for a turn now: the cold start takes no grant over.
func (d *m70Store) own(src memory.Source, cold bool) {
	if d.cold[src.Session] == nil {
		d.cold[src.Session] = map[int]bool{}
	}
	if !cold || !d.grants[src.Session][src.Turn] {
		d.cold[src.Session][src.Turn] = cold
	}
}

func (d *m70Store) GrantColdStart(session string, srcs []memory.Source) error {
	for _, src := range srcs {
		d.own(src, true)
	}
	return d.Grant(session, srcs)
}

func (d *m70Store) DropColdStartGrants(session string, keep func(turn int) bool) (int, error) {
	n := 0
	for turn := range d.grants[session] {
		if d.cold[session][turn] && !keep(turn) {
			delete(d.grants[session], turn)
			n++
		}
	}
	return n, nil
}

func (d *m70Store) SourceJobs(session string) (map[string]store.Job, error) {
	out := map[string]store.Job{}
	for key, j := range d.jobs {
		if j.Session == session {
			out[key] = j
		}
	}
	return out, nil
}

func (d *m70Store) RemakeGeneration(src memory.Source) error { return d.remake(src, false) }
func (d *m70Store) RemakeColdStart(src memory.Source) error  { return d.remake(src, true) }

func (d *m70Store) remake(src memory.Source, cold bool) error {
	j, _ := d.JobFor(src)
	j.State, j.Attempts, j.NextAt, j.Notes = "requested", 0, time.Time{}, ""
	d.jobs[src.Key()] = j
	d.own(src, cold)
	return d.Grant(src.Session, []memory.Source{src})
}

func (d *m70Store) StartAttempt(j store.Job) error {
	cur := d.jobs[j.SourceKey]
	cur.Attempts++
	cur.NextAt = time.Time{}
	d.jobs[j.SourceKey] = cur
	return nil
}

func (d *m70Store) FailJob(j store.Job, model, request, read, reason string, at time.Time) error {
	notes, _ := json.Marshal([]string{reason})
	cur := d.jobs[j.SourceKey]
	cur.State, cur.Notes, cur.NextAt = "failed", string(notes), at
	d.jobs[j.SourceKey] = cur
	return nil
}

// failed leaves a turn's job as failed calls left it.
func (d *m70Store) failed(src memory.Source, calls int, reason string, next time.Time) {
	j, _ := d.JobFor(src)
	notes, _ := json.Marshal([]string{reason})
	j.State, j.Attempts, j.Notes, j.NextAt = "failed", calls, string(notes), next
	d.jobs[src.Key()] = j
}

func (d *m70Store) madeTurns() []int {
	var out []int
	for _, src := range d.made {
		out = append(out, src.Turn)
	}
	return out
}

// m70Model calls before where a call waits for its slot: the turn was chosen
// and its call has not begun yet.
type m70Model struct {
	fakeModel
	before func(reply string)
}

func (m *m70Model) ChatWithStart(ctx context.Context, prompt string, start func() error) (provider.Result, error) {
	if m.before != nil {
		m.before(turnLine.FindStringSubmatch(prompt)[1])
	}
	if err := start(); err != nil {
		return provider.Result{}, err
	}
	return m.Chat(ctx, prompt)
}

// m70Tick waits until the clock shows a later time: two askings of one turn
// are told apart by when they were stored.
func m70Tick() {
	from := time.Now().Round(0)
	for !time.Now().Round(0).After(from.Add(time.Millisecond)) {
		time.Sleep(time.Millisecond)
	}
}

// m70Grants are the turns of a chat still asked for, in order.
func m70Grants(t *testing.T, st Store, session string) []int {
	t.Helper()
	granted, err := st.Grants(session)
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for turn := range granted {
		out = append(out, turn)
	}
	slices.Sort(out)
	return out
}

func m70States(t *testing.T, w *Worker, s *lifecycle.Session) map[int]TurnStatus {
	t.Helper()
	states, err := w.TurnStates(s.Key, memory.Own(s))
	if err != nil {
		t.Fatal(err)
	}
	return states
}

// A cancel answered while the asked turn's call waits for its slot: the turn
// is not begun. A later turn the chat went on past needs no asking and is
// still made.
func TestM70CancelBeforeTheCallStopsOnlyAskedTurns(t *testing.T) {
	d := m70New()
	s := lifecycle.NewSession("chat:A")
	rows := []lifecycle.Row{row("u1", "user", "", "하나"), row("a1", "char", "g1", "첫째"), row("u2", "user", "", "둘"), row("a2", "char", "g2", "둘째"), row("u3", "user", "", "셋")}
	s.Apply(a28Snap(s.Key, lifecycle.SourceLoad, rows[:4]...))
	s.Apply(a28Snap(s.Key, lifecycle.SourceBeforeRequest, rows...))
	own := memory.Own(s)
	if len(own) < 2 || own[0].Confirmed || !own[1].Confirmed {
		t.Fatalf("fixture: want turn 1 unconfirmed and turn 2 confirmed: %+v", own)
	}
	m := &m70Model{}
	w := NewWorker(d, m, "fake", time.Minute)
	cancels := 0
	m.before = func(reply string) {
		if reply != "첫째" {
			return
		}
		cancels++
		if n, err := w.CancelBackfill(s.Key); err != nil || n != 2 {
			t.Errorf("cancel dropped %d %v, want both asked turns", n, err)
		}
	}
	if asked, err := w.Backfill(s.Key, own, 0, false); err != nil || !slices.Equal(asked, []int{1, 2}) {
		t.Fatalf("asked %v %v", asked, err)
	}
	chatNow(w, s.Key, notice{turns: own})
	if cancels != 1 || m.calls() != 1 || !slices.Equal(d.madeTurns(), []int{2}) {
		t.Fatalf("cancels %d calls %d made %v, want only the confirmed turn 2", cancels, m.calls(), d.madeTurns())
	}
	if g := m70Grants(t, d, s.Key); len(g) != 0 {
		t.Fatalf("still asked for: %v", g)
	}
	if j, _ := d.JobFor(own[0].Source); j.Attempts != 0 || j.State != "requested" {
		t.Fatalf("the turn not begun was recorded: %+v", j)
	}
	if st := m70States(t, w, s); st[1].State != TurnCancelled || st[2].State != TurnDone {
		t.Fatalf("states %v", st)
	}
}

// A start whose request came before a cancel asks nothing after it; one that
// comes after the cancel works as ever.
func TestM70AStartFromBeforeTheCancelAsksNothing(t *testing.T) {
	d := m70New()
	s := a30Session("chat:A", a30Rows(3)...)
	m := &m70Model{}
	w := NewWorker(d, m, "fake", time.Minute)
	mark := w.BackfillMark(s.Key)
	if n, err := w.CancelBackfill(s.Key); err != nil || n != 0 {
		t.Fatalf("cancel with nothing asked: %d %v", n, err)
	}
	asked, err := w.BackfillSince(s.Key, memory.Own(s), 0, false, mark)
	if err != nil || asked == nil || len(asked) != 0 {
		t.Fatalf("the earlier start asked %v %v", asked, err)
	}
	if g := m70Grants(t, d, s.Key); len(g) != 0 || w.Chat(s.Key).Waiting {
		t.Fatalf("the earlier start was scheduled: %v", g)
	}
	if asked, err = w.Backfill(s.Key, memory.Own(s), 0, false); err != nil || len(asked) != 3 {
		t.Fatalf("the later start asked %v %v", asked, err)
	}
	chatNow(w, s.Key, notice{turns: memory.Own(s)})
	if !slices.Equal(d.madeTurns(), []int{1, 2, 3}) {
		t.Fatalf("made %v", d.madeTurns())
	}
}

// What the user asked for by itself, a remake (before or after the start) or
// a retry, is no part of the cold start: a cancel leaves it.
func TestM70CancelKeepsTheUsersOwnTurns(t *testing.T) {
	t.Run("remade after the start", func(t *testing.T) {
		d := m70New()
		s := a30Session("chat:A", a30Rows(3)...)
		w := NewWorker(d, &m70Model{}, "fake", time.Minute)
		if _, err := w.Backfill(s.Key, memory.Own(s), 0, false); err != nil {
			t.Fatal(err)
		}
		m70Tick()
		if err := d.RemakeGeneration(memory.Own(s)[1].Source); err != nil {
			t.Fatal(err)
		}
		if n, err := w.CancelBackfill(s.Key); err != nil || n != 2 {
			t.Fatalf("dropped %d %v", n, err)
		}
		chatNow(w, s.Key, notice{turns: memory.Own(s)})
		if !slices.Equal(d.madeTurns(), []int{2}) {
			t.Fatalf("made %v, want the remade turn 2", d.madeTurns())
		}
	})
	t.Run("remade before the start", func(t *testing.T) {
		d := m70New()
		s := a30Session("chat:A", a30Rows(3)...)
		w := NewWorker(d, &m70Model{}, "fake", time.Minute)
		m70Tick()
		if err := d.RemakeGeneration(memory.Own(s)[0].Source); err != nil {
			t.Fatal(err)
		}
		m70Tick()
		if _, err := w.Backfill(s.Key, memory.Own(s), 0, false); err != nil {
			t.Fatal(err)
		}
		if _, err := w.CancelBackfill(s.Key); err != nil {
			t.Fatal(err)
		}
		if g := m70Grants(t, d, s.Key); !slices.Equal(g, []int{1}) {
			t.Fatalf("still asked for %v, want the user's turn 1", g)
		}
	})
	t.Run("retried", func(t *testing.T) {
		d := m70New()
		s := a30Session("chat:A", a30Rows(3)...)
		w := NewWorker(d, &m70Model{}, "fake", time.Minute)
		if _, err := w.Backfill(s.Key, memory.Own(s), 0, false); err != nil {
			t.Fatal(err)
		}
		w.RetryTurn(s.Key, 3, func() error { return nil })
		if n, err := w.CancelBackfill(s.Key); err != nil || n != 2 {
			t.Fatalf("dropped %d %v", n, err)
		}
		if g := m70Grants(t, d, s.Key); !slices.Equal(g, []int{3}) {
			t.Fatalf("still asked for %v, want the retried turn 3", g)
		}
	})
}

// After a restart the stored askings are the cold start's run going on: a
// cancel ends it.
func TestM70CancelAfterARestart(t *testing.T) {
	d := m70New()
	s := a30Session("chat:A", a30Rows(3)...)
	if _, err := NewWorker(d, nil, "", time.Minute).Backfill(s.Key, memory.Own(s), 0, false); err != nil {
		t.Fatal(err)
	}
	m70Tick()
	w := NewWorker(d, &m70Model{}, "fake", time.Minute)
	if n, err := w.CancelBackfill(s.Key); err != nil || n != 3 {
		t.Fatalf("dropped %d %v", n, err)
	}
	chatNow(w, s.Key, notice{turns: memory.Own(s)})
	if len(d.made) != 0 {
		t.Fatalf("made %v after the cancel", d.madeTurns())
	}
}

// The same through the dispatcher and the database: a cancel that returned
// while the first call waited for its slot leaves no turn made, and a later
// start makes them all.
func TestM70CancelWhileRunningThenStartAgain(t *testing.T) {
	db := testDB(t)
	s := history(t, db)
	entered, open := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(open) })
	var once sync.Once
	m := &m70Model{before: func(string) {
		once.Do(func() { close(entered) })
		<-open
	}}
	w := NewWorker(db, m, "fake", time.Minute)
	runFor(t, w)
	t.Cleanup(release) // before the worker is waited for
	if asked, err := w.Backfill(s.Key, memory.Own(s), 0, false); err != nil || len(asked) != 3 {
		t.Fatalf("asked %v %v", asked, err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no call came to its slot")
	}
	if st := m70States(t, w, s); st[1].State != TurnRunning || st[2].State != TurnWaiting {
		t.Fatalf("states before the cancel %v", st)
	}
	if n, err := w.CancelBackfill(s.Key); err != nil || n != 3 {
		t.Fatalf("dropped %d %v", n, err)
	}
	release()
	waitUntil(t, "the cancelled run's end", func() bool { return !w.Making(s.Key) })
	if got := bodies(t, db, s); m.calls() != 0 || len(got) != 0 {
		t.Fatalf("made after the cancel: %v, calls %d", got, m.calls())
	}
	for turn, st := range m70States(t, w, s) {
		if st.State != TurnCancelled {
			t.Fatalf("turn %d is %q after the cancel", turn, st.State)
		}
	}
	if asked, err := w.Backfill(s.Key, memory.Own(s), 0, false); err != nil || len(asked) != 3 {
		t.Fatalf("the later start asked %v %v", asked, err)
	}
	waitUntil(t, "the later start's turns", func() bool { return len(bodies(t, db, s)) == 3 })
	if m.calls() != 3 {
		t.Fatalf("calls %d, want 3", m.calls())
	}
}

// The database tells the user's later remake from the cold start's asking.
func TestM70StoredRemakeSurvivesACancel(t *testing.T) {
	db := testDB(t)
	s := history(t, db)
	w := NewWorker(db, nil, "", time.Minute)
	if _, err := w.Backfill(s.Key, memory.Own(s), 0, false); err != nil {
		t.Fatal(err)
	}
	m70Tick()
	if err := db.RemakeGeneration(memory.Own(s)[1].Source); err != nil {
		t.Fatal(err)
	}
	if n, err := w.CancelBackfill(s.Key); err != nil || n != 2 {
		t.Fatalf("dropped %d %v", n, err)
	}
	if g := m70Grants(t, db, s.Key); !slices.Equal(g, []int{2}) {
		t.Fatalf("still asked for %v", g)
	}
}

// One judgement for every state a turn can be in, by its current text.
func TestM71TurnStates(t *testing.T) {
	turn := memory.Own(a30Session("chat:A", a30Rows(1)...))[0]
	if turn.Confirmed || turn.Source.Turn != 1 || !turn.Source.Readable() {
		t.Fatalf("fixture %+v", turn)
	}
	confirmed, off, inherited, unreadable := turn, turn, turn, turn
	confirmed.Confirmed = true
	off.Off = true
	inherited.Inherited = true
	unreadable.Source.Responses = nil
	key := turn.Source.Key()
	now := time.Now()
	granted := map[int]bool{1: true}
	job := func(state string, calls int, note string, next time.Time) map[string]store.Job {
		j := store.Job{ID: 1, Session: "chat:A", Turn: 1, SourceKey: key, State: state, Attempts: calls, NextAt: next}
		if note != "" {
			j.Notes = `["` + note + `"]`
		}
		return map[string]store.Job{key: j}
	}
	old := map[string]store.Job{"an earlier text": {ID: 1, Session: "chat:A", Turn: 1, SourceKey: "an earlier text", State: "failed", Attempts: 1, NextAt: now.Add(time.Hour)}}
	for _, c := range []struct {
		name   string
		turn   memory.ScopedTurn
		jobs   chatJobs
		state  TurnState
		reason string
		remake bool
	}{
		{"never asked for", turn, chatJobs{}, TurnCancelled, "", false},
		{"asked for", turn, chatJobs{granted: granted}, TurnWaiting, "", false},
		{"the chat went on", confirmed, chatJobs{}, TurnWaiting, "", false},
		{"made", turn, chatJobs{done: map[string]bool{key: true}}, TurnDone, "", false},
		{"made meanwhile", turn, chatJobs{jobs: job("done", 1, "", time.Time{})}, TurnDone, "", false},
		{"being made", turn, chatJobs{granted: granted, making: map[string]bool{key: true}, jobs: job("requested", 1, "", time.Time{})}, TurnRunning, "", false},
		{"waits for its next call", turn, chatJobs{granted: granted, retries: 3, jobs: job("failed", 1, "provider down", now.Add(time.Hour))}, TurnWaiting, "", false},
		{"cancelled while it waited to retry", turn, chatJobs{retries: 3, jobs: job("failed", 1, "provider down", now.Add(time.Hour))}, TurnCancelled, "", false},
		{"only an earlier text's job", turn, chatJobs{retries: 3, jobs: old}, TurnCancelled, "", false},
		{"an earlier text's job, asked for", turn, chatJobs{granted: granted, retries: 3, jobs: old}, TurnWaiting, "", false},
		{"calls used up", turn, chatJobs{granted: granted, retries: 1, jobs: job("failed", 2, "provider down", now.Add(-time.Hour))}, TurnGivenUp, "provider down", true},
		{"calls used up just now", turn, chatJobs{granted: granted, jobs: job("failed", 1, "provider down", now.Add(time.Hour))}, TurnGivenUp, "provider down", false},
		{"last call cut off by a crash", turn, chatJobs{granted: granted, retries: 3, jobs: job("requested", 4, "", time.Time{})}, TurnGivenUp, "", true},
		{"last call begun while it was read", turn, chatJobs{granted: granted, retries: 3, moved: true, jobs: job("requested", 4, "", time.Time{})}, TurnWaiting, "", false},
		{"last call interrupted from this side", turn, chatJobs{granted: granted, jobs: job("failed", 1, interruptedParts, now.Add(-time.Hour))}, TurnWaiting, "", false},
		{"answer never stored", turn, chatJobs{granted: granted, gaveUp: map[string]bool{key: true}, jobs: job("received", 1, "", time.Time{})}, TurnGivenUp, "", false},
		{"turned off", off, chatJobs{granted: granted}, TurnNotEligible, "", false},
		{"another chat's", inherited, chatJobs{granted: granted}, TurnNotEligible, "", false},
		{"no reply to read", unreadable, chatJobs{granted: granted}, TurnNotEligible, "", false},
	} {
		c.jobs.now = now
		got := c.jobs.standing(c.turn)
		if got.State != c.state || got.Reason != c.reason || got.remake != c.remake {
			t.Errorf("%s: %q %q remake=%v, want %q %q remake=%v", c.name, got.State, got.Reason, got.remake, c.state, c.reason, c.remake)
		}
	}
}

// The preview, the start and the progress tell the same of a chat with a
// cancelled retry, an edited turn and a turn given up.
func TestM71PreviewStartAndProgressAgree(t *testing.T) {
	d := m70New()
	s := a30Session("chat:A", a30Rows(3)...)
	own := memory.Own(s)
	w := NewWorker(d, &m70Model{}, "fake", time.Minute)
	w.Retries = 1
	d.failed(own[0].Source, 1, "provider down", time.Now().Add(time.Hour)) // its cold start was cancelled
	d.jobs["an earlier text"] = store.Job{ID: 90, Session: s.Key, Turn: 2, SourceKey: "an earlier text", State: "done", Attempts: 1}
	d.failed(own[2].Source, 2, "provider down", time.Now().Add(-time.Hour)) // calls used up

	st := m70States(t, w, s)
	if st[1].State != TurnCancelled || st[2].State != TurnCancelled || st[3] != (TurnStatus{TurnGivenUp, "provider down"}) {
		t.Fatalf("states %v", st)
	}
	plan, err := w.BackfillPreview(s.Key, own, 0, false)
	if err != nil || !slices.Equal(plan.Turns, []int{1, 2, 3}) || plan.InProgress != 0 || plan.AlreadyMade != 0 || plan.Remake != 1 {
		t.Fatalf("preview %+v %v", plan, err)
	}
	asked, err := w.Backfill(s.Key, own, 0, false)
	if err != nil || !slices.Equal(asked, plan.Turns) {
		t.Fatalf("asked %v %v, previewed %v", asked, err, plan.Turns)
	}
	for turn, got := range m70States(t, w, s) {
		if got.State != TurnWaiting {
			t.Fatalf("turn %d is %q once asked for", turn, got.State)
		}
	}
	// turn 1 is on its way to its next call: neither asks it twice
	if plan, err = w.BackfillPreview(s.Key, own, 0, false); err != nil || plan.InProgress != 1 || slices.Contains(plan.Turns, 1) {
		t.Fatalf("preview of a run going on %+v %v", plan, err)
	}
	if _, err := w.CancelBackfill(s.Key); err != nil {
		t.Fatal(err)
	}
	for turn, got := range m70States(t, w, s) {
		if got.State != TurnCancelled {
			t.Fatalf("turn %d is %q after the cancel", turn, got.State)
		}
	}
}

// A turn being made reads as running, the ones after it as waiting.
func TestM71TheTurnBeingMadeIsRunning(t *testing.T) {
	d := m70New()
	s := a30Session("chat:A", a30Rows(2)...)
	m := &m70Model{}
	w := NewWorker(d, m, "fake", time.Minute)
	var first map[int]TurnStatus
	m.before = func(string) {
		if first == nil {
			first = m70States(t, w, s)
		}
	}
	if _, err := w.Backfill(s.Key, memory.Own(s), 0, false); err != nil {
		t.Fatal(err)
	}
	chatNow(w, s.Key, notice{turns: memory.Own(s)})
	if first[1].State != TurnRunning || first[2].State != TurnWaiting {
		t.Fatalf("states during turn 1's call %v", first)
	}
	if st := m70States(t, w, s); st[1].State != TurnDone || st[2].State != TurnDone {
		t.Fatalf("states after the run %v", st)
	}
}
