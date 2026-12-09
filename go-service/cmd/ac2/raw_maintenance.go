package main

import (
	"context"
	"log"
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
func rawUpkeep(ctx context.Context, db rawMaintainer) {
	indexed := ensureRawIndexes(ctx, db)
	if ctx.Err() != nil {
		return
	}
	nextPrune := time.Now().Add(pruneEvery)
	for {
		if !indexed && !time.Now().Before(nextPrune) {
			if indexed = ensureRawIndexes(ctx, db); ctx.Err() != nil {
				return
			}
		}
		wait := scrubIdleWait
		done, more, err := db.ProcessPendingObservationScrubs(ctx, store.DefaultScrubChunk)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("raw observations: scrub of a dropped reply put off: %s", diagnostics.ErrorSummary(err.Error()))
		} else if done > 0 && !more {
			log.Printf("raw observations: queued scrubs of dropped replies done")
		}
		if more && err == nil {
			wait = scrubBusyWait
		}
		if !time.Now().Before(nextPrune) {
			n, err := db.PruneRawObservations(ctx, store.DefaultKeepPerChat, store.DefaultKeepBare, store.DefaultPruneLimit)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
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
