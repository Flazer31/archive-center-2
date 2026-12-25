package generate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"
)

// m123Run starts the worker's loop; the channel closes when Run returns.
func m123Run(w *Worker) <-chan struct{} {
	ended := make(chan struct{})
	go func() { defer close(ended); w.Run(context.Background()) }()
	return ended
}

// m123Stop stops the worker within ten seconds and waits for its loop.
func m123Stop(t *testing.T, w *Worker, ended <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := w.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("Run went on after Stop returned")
	}
}

// Stop cuts off a call going on: the turn is not a failed one, nothing goes
// on afterwards, and the next start makes it.
func TestM123StopCutsOffACall(t *testing.T) {
	d := m70New()
	s := concurrencySession("A", "first", "second")
	m := concurrencyModel(map[string]string{"first": "A", "second": "A"})
	m.gates["first"] = make(chan struct{}) // never opened
	w := NewWorker(d, m, "synthetic", time.Minute)
	w.Retries = 0
	var mu sync.Mutex
	var heard []string
	w.Event = func(kind, session string, turn int, err error) {
		mu.Lock()
		heard = append(heard, kind)
		mu.Unlock()
	}
	ended := m123Run(w)
	w.Notify(s.Key, memory.Own(s))
	waitUntil(t, "the first call", func() bool { return m.count("first") == 1 })
	m123Stop(t, w, ended)
	if m.count("second") != 0 || len(d.made) != 0 || len(heard) != 0 {
		t.Fatalf("after the stop: second calls %d, made %v, events %v", m.count("second"), d.madeTurns(), heard)
	}
	if j, _ := d.JobFor(concurrencySource(s, 0)); j.Attempts != 1 || !strings.Contains(j.Notes, interruptedParts) {
		t.Fatalf("the call cut off is recorded as %+v", j)
	}

	// again, and with a notice after it, nothing begins
	m123Stop(t, w, ended)
	w.Notify(s.Key, memory.Own(s))
	select {
	case <-m123Run(w):
	case <-time.After(10 * time.Second):
		t.Fatal("a stopped worker ran")
	}
	if m.count("first") != 1 {
		t.Fatal("a stopped worker called the model")
	}

	next := concurrencyModel(m.want)
	w2 := NewWorker(d, next, "synthetic", time.Minute)
	w2.Retries = 0
	chatNow(w2, s.Key, notice{turns: memory.Own(s)})
	if !slices.Equal(d.madeTurns(), []int{1, 2}) {
		t.Fatalf("the next start made %v", d.madeTurns())
	}
}

// m123SavingStore holds a save after it began.
type m123SavingStore struct {
	*m70Store
	saving, release chan struct{}
}

func (d *m123SavingStore) SaveGeneration(j store.Job, g store.Generation) ([]string, error) {
	close(d.saving) // one save only: no later turn may begin
	<-d.release
	return d.m70Store.SaveGeneration(j, g)
}

// A save already started is finished before Stop returns; a Stop whose time
// ends first says so and may be called again.
func TestM123StopWaitsForASaveStarted(t *testing.T) {
	d := &m123SavingStore{m70Store: m70New(), saving: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(d.release) })
	t.Cleanup(release)
	s := concurrencySession("A", "first", "second")
	m := concurrencyModel(map[string]string{"first": "A", "second": "A"})
	w := NewWorker(d, m, "synthetic", time.Minute)
	ended := m123Run(w)
	w.Notify(s.Key, memory.Own(s))
	select {
	case <-d.saving:
	case <-time.After(10 * time.Second):
		t.Fatal("no save began")
	}
	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := w.Stop(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop during a save: %v", err)
	}
	select {
	case <-ended:
		t.Fatal("Run returned during a save")
	default:
	}
	release()
	m123Stop(t, w, ended)
	if !slices.Equal(d.madeTurns(), []int{1}) || m.count("second") != 0 {
		t.Fatalf("made %v, second calls %d", d.madeTurns(), m.count("second"))
	}
}

// Stop ends an index run too, and waits for it.
func TestM123StopEndsAnIndexRun(t *testing.T) {
	d := m70New()
	s := concurrencySession("A", "first")
	w := NewWorker(d, concurrencyModel(map[string]string{"first": "A"}), "synthetic", time.Minute)
	started, finished := make(chan struct{}), make(chan struct{})
	w.Index = func(ctx context.Context, jobs []int64) error {
		close(started)
		<-ctx.Done()
		close(finished)
		return ctx.Err()
	}
	ended := m123Run(w)
	w.Notify(s.Key, memory.Own(s))
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("no index run began")
	}
	m123Stop(t, w, ended)
	select {
	case <-finished:
	default:
		t.Fatal("Stop returned before the index run ended")
	}
}

// A worker stopped before its loop began never runs.
func TestM123StopBeforeRun(t *testing.T) {
	w := NewWorker(m70New(), &m70Model{}, "fake", time.Minute)
	if err := w.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-m123Run(w):
	case <-time.After(10 * time.Second):
		t.Fatal("a stopped worker ran")
	}
}
