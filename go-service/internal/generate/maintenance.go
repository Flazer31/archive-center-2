package generate

import (
	"context"
	"time"

	"archivecenter2/goservice/internal/provider"
)

// Maintain drains worker writes before running fn. Background Host calls
// yield so the drain can finish independently of the tab.
func (w *Worker) Maintain(fn func() error) error {
	return w.maintain(fn, false)
}

// Reset cancels the active run and waits for it to stop writing before the
// callback deletes data. Holding startMu prevents a new run from starting in
// the gap between cancellation and taking workMu.
func (w *Worker) Reset(fn func() error) error {
	w.startMu.Lock()
	defer w.startMu.Unlock()
	return w.maintain(fn, true)
}

func (w *Worker) maintain(fn func() error, reset bool) error {
	w.mu.Lock()
	w.maintenance++
	for _, preempt := range w.hostCalls {
		preempt(provider.ErrHostRelayPreempted)
	}
	if reset {
		for _, cancel := range w.running {
			cancel()
		}
		for _, cancel := range w.indexing {
			cancel()
		}
	}
	w.mu.Unlock()

	w.workMu.Lock()
	defer func() {
		w.workMu.Unlock()
		w.mu.Lock()
		w.maintenance--
		w.mu.Unlock()
		w.signal()
	}()
	return fn()
}

func (w *Worker) criticContext(ctx context.Context, session string, p Provider) (context.Context, context.CancelFunc) {
	if !provider.IsHostRelay(p) {
		return context.WithCancel(ctx)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	w.mu.Lock()
	// A runner admitted before maintenance may still be building its
	// prompt. Register under the same lock as the maintenance preempt.
	w.hostCalls[session] = cancel
	if w.maintenance > 0 {
		cancel(provider.ErrHostRelayPreempted)
	}
	w.mu.Unlock()
	return ctx, func() {
		w.mu.Lock()
		delete(w.hostCalls, session)
		w.mu.Unlock()
		cancel(nil)
	}
}

// Clear forgets runtime work after a successful database reset. The caller
// holds Maintain and the observation/pipeline locks; configured providers stay.
func (w *Worker) Clear() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = map[string]notice{}
	w.order, w.resumed = nil, nil
	w.inOrder = map[string]bool{}
	w.resumeAt, w.rearmAt = time.Time{}, time.Time{}
	w.lastError, w.rearm = "", false
	w.running = map[string]context.CancelFunc{}
	w.indexing = map[string]context.CancelFunc{}
	w.indexQueue = map[string][][]int64{}
	w.indexRetry = map[string]time.Time{}
	w.indexJobs = map[int64]chan struct{}{}
	w.turnRearms = nil
	w.making = map[string]string{}
	w.backfills = map[string]*backfillAsks{}
	w.done, w.failed, w.indexFailed = 0, 0, 0
	w.backlog = map[string]bool{}
	w.held = map[string]map[int64]*Answer{}
	w.storeFails = map[string]int{}
	w.retryAt = map[string]time.Time{}
	w.last = map[string]notice{}
	w.gaveUp = map[string]map[string]bool{}
}
