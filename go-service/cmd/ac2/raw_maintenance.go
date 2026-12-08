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
	ProcessPendingObservationScrubs(ctx context.Context, chunkLimit int) (int, bool, error)
	PruneRawObservations(ctx context.Context, keepPerChat, keepBare, deleteLimit int) (int64, error)
}

const (
	scrubIdleWait = 15 * time.Second // no queued scrub due
	scrubBusyWait = 100 * time.Millisecond
	pruneEvery    = 60 * time.Second
)

// rawUpkeep clears the queued dropped replies from the raw observations
// (one after another while there are some) and deletes old observations a
// few at a time, until ctx ends (backend shutdown).
func rawUpkeep(ctx context.Context, db rawMaintainer) {
	nextPrune := time.Now().Add(pruneEvery)
	for {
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
