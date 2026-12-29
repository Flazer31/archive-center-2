package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeRawStore records the upkeep's calls in order; it stands in for the
// database boundary only.
type fakeRawStore struct {
	mu        sync.Mutex
	calls     []string
	indexErrs []error // returned by successive index builds, then nil
	block     bool    // the index build waits for ctx
}

func (f *fakeRawStore) record(name string) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.mu.Unlock()
}

func (f *fakeRawStore) EnsureRawObservationIndexes(ctx context.Context) error {
	f.record("index")
	if f.block {
		<-ctx.Done()
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.indexErrs) > 0 {
		e := f.indexErrs[0]
		f.indexErrs = f.indexErrs[1:]
		return e
	}
	return nil
}

func (f *fakeRawStore) ProcessPendingObservationScrubs(ctx context.Context, chunkLimit int) (int, bool, error) {
	f.record("scrub")
	return 0, false, nil
}

func (f *fakeRawStore) PruneRawObservations(ctx context.Context, keepPerChat, keepBare, deleteLimit int) (int64, error) {
	f.record("prune")
	return 0, nil
}

func (f *fakeRawStore) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func runUpkeep(t *testing.T, f *fakeRawStore, until func([]string) bool) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { rawUpkeep(ctx, f, nil); close(stopped) }()
	deadline := time.Now().Add(10 * time.Second)
	for !until(f.snapshot()) {
		if time.Now().After(deadline) {
			cancel()
			c := f.snapshot()
			t.Fatal("upkeep calls", len(c), c[:min(len(c), 12)])
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("upkeep did not stop on cancel")
	}
	return f.snapshot()
}

func shortUpkeepWaits(t *testing.T) {
	oldPrune, oldIdle := pruneEvery, scrubIdleWait
	pruneEvery, scrubIdleWait = 20*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { pruneEvery, scrubIdleWait = oldPrune, oldIdle })
}

func countOf(calls []string, name string) int {
	n := 0
	for _, c := range calls {
		if c == name {
			n++
		}
	}
	return n
}

// The index build is the upkeep's first step; once built it is not run again.
func TestRawUpkeepBuildsIndexesFirst(t *testing.T) {
	shortUpkeepWaits(t)
	calls := runUpkeep(t, &fakeRawStore{}, func(c []string) bool { return countOf(c, "prune") >= 2 })
	if len(calls) == 0 || calls[0] != "index" {
		t.Fatal("first step", calls)
	}
	if countOf(calls, "index") != 1 {
		t.Fatal("index build repeated after success", calls)
	}
}

// A failed build does not stop the scrub and prune; it is tried again at the
// next prune time until it succeeds.
func TestRawUpkeepRetriesFailedIndexBuild(t *testing.T) {
	shortUpkeepWaits(t)
	f := &fakeRawStore{indexErrs: []error{errors.New("transient"), errors.New("transient")}}
	calls := runUpkeep(t, f, func(c []string) bool { return countOf(c, "index") >= 3 && countOf(c, "prune") >= 3 })
	if calls[0] != "index" || calls[1] != "scrub" {
		t.Fatal("upkeep did not go on after a failed build", calls)
	}
	// after the third (successful) build no further builds
	n := countOf(calls, "index")
	more := runUpkeep(t, f, func(c []string) bool { return countOf(c, "prune") >= countOf(calls, "prune")+3 })
	if countOf(more, "index") != n+1 {
		t.Fatal("build retried after success", n, countOf(more, "index"))
	}
}

// A build still running when the backend stops ends the upkeep at once.
func TestRawUpkeepStopsDuringIndexBuild(t *testing.T) {
	f := &fakeRawStore{block: true}
	calls := runUpkeep(t, f, func(c []string) bool { return len(c) > 0 })
	if len(calls) != 1 || calls[0] != "index" {
		t.Fatal("upkeep went on after cancel", calls)
	}
}
