package main

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
	"archivecenter2/goservice/internal/store"
)

// rawMaintainer is the part of store.DB the raw observation upkeep uses.
type rawMaintainer interface {
	EnsureRawObservationIndexes(ctx context.Context) error
	ProcessPendingObservationScrubs(ctx context.Context, chunkLimit int) (int, bool, error)
	PruneRawObservations(ctx context.Context, keepPerChat, keepBare, deleteLimit int) (int64, error)
}

// upkeepGate lets reset cancel and drain the current upkeep call before
// touching the raw tables. The upkeep loop runs one step at a time.
type upkeepGate struct {
	work   sync.Mutex
	mu     sync.Mutex
	pauses int
	cancel context.CancelFunc
}

func (g *upkeepGate) step(ctx context.Context, fn func(context.Context) error) error {
	if g == nil {
		return fn(ctx)
	}
	g.work.Lock()
	defer g.work.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	g.mu.Lock()
	if g.pauses > 0 {
		cancel()
	}
	g.cancel = cancel
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.cancel = nil
		g.mu.Unlock()
		cancel()
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(ctx)
}

func (g *upkeepGate) pause(fn func() error) error {
	if g == nil {
		return fn()
	}
	g.mu.Lock()
	g.pauses++
	if g.cancel != nil {
		g.cancel()
	}
	g.mu.Unlock()
	g.work.Lock()
	defer g.work.Unlock()
	defer func() {
		g.mu.Lock()
		g.pauses--
		g.mu.Unlock()
	}()
	return fn()
}

const scrubBusyWait = 100 * time.Millisecond

// pruneEvery is how often old observations are deleted (and a failed index
// build tried again); tests shorten it and the idle wait.
var (
	scrubIdleWait = 15 * time.Second // no queued scrub due
	pruneEvery    = 60 * time.Second
)

// rawUpkeep clears the queued dropped replies from the raw observations
// (one after another while there are some) and deletes old observations a
// few at a time, until ctx ends (backend shutdown). First it builds the
// indexes an older raw_observations table lacks (started after the backend
// is ready: on a large table this takes long); a failed build is tried again
// at the next prune time.
func rawUpkeep(ctx context.Context, db rawMaintainer, gate *upkeepGate) {
	var indexed bool
	buildIndexes := func(stepCtx context.Context) error {
		indexed = ensureRawIndexes(stepCtx, db)
		return nil
	}
	gate.step(ctx, buildIndexes)
	if ctx.Err() != nil {
		return
	}
	nextPrune := time.Now().Add(pruneEvery)
	for {
		if !indexed && !time.Now().Before(nextPrune) {
			gate.step(ctx, buildIndexes)
			if ctx.Err() != nil {
				return
			}
		}
		wait := scrubIdleWait
		var done int
		var more bool
		err := gate.step(ctx, func(stepCtx context.Context) error {
			var err error
			done, more, err = db.ProcessPendingObservationScrubs(stepCtx, store.DefaultScrubChunk)
			return err
		})
		if ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("raw observations: scrub of a dropped reply put off: %s", diagnostics.ErrorSummary(err.Error()))
		} else if done > 0 && !more {
			log.Printf("raw observations: queued scrubs of dropped replies done")
		}
		if more && err == nil {
			wait = scrubBusyWait
		}
		if !time.Now().Before(nextPrune) {
			var n int64
			err := gate.step(ctx, func(stepCtx context.Context) error {
				var err error
				n, err = db.PruneRawObservations(stepCtx, store.DefaultKeepPerChat, store.DefaultKeepBare, store.DefaultPruneLimit)
				return err
			})
			if ctx.Err() != nil {
				return
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("raw observations: prune: %s", diagnostics.ErrorSummary(err.Error()))
			} else if n > 0 {
				log.Printf("raw observations: %d old observations deleted", n)
			}
			nextPrune = time.Now().Add(pruneEvery)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// ensureRawIndexes reports whether the raw_observations indexes are in place.
func ensureRawIndexes(ctx context.Context, db rawMaintainer) bool {
	if ctx.Err() != nil {
		return false
	}
	start := time.Now()
	err := db.EnsureRawObservationIndexes(ctx)
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		log.Printf("raw observations: index build put off: %s", diagnostics.ErrorSummary(err.Error()))
		return false
	}
	log.Printf("raw observations: indexes ready (%d ms)", time.Since(start).Milliseconds())
	return true
}
