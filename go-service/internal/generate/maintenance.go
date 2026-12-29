package generate

import (
	"context"
	"errors"
	"time"

	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

var errReset = errors.New("the generation worker is resetting")

// Maintain drains worker writes before running fn. Background Host calls
// yield so the drain can finish independently of the tab.
func (w *Worker) Maintain(fn func() error) error {
	return w.maintain(context.Background(), func(context.Context) error { return fn() }, false)
}

// MaintainContext drains worker writes with a wait and callback that the
// caller or Reset can cancel.
func (w *Worker) MaintainContext(ctx context.Context, fn func(context.Context) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	w.mu.Lock()
	if w.resetting > 0 {
		cancel(errReset)
	}
	if cause := context.Cause(ctx); cause != nil {
		w.mu.Unlock()
		return cause
	}
	if w.maintainCancel == nil {
		w.maintainCancel = make(map[context.Context]context.CancelCauseFunc)
	}
	w.maintainCancel[ctx] = cancel
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.maintainCancel, ctx)
		w.mu.Unlock()
	}()
	return w.maintain(ctx, fn, false)
}

// Reset cancels the active run and waits for it to stop writing before the
// callback deletes data. Holding startMu prevents a new run from starting in
// the gap between cancellation and taking workMu.
func (w *Worker) Reset(fn func() error) error {
	return w.maintain(context.Background(), func(context.Context) error { return fn() }, true)
}

func (w *Worker) maintain(ctx context.Context, fn func(context.Context) error, reset bool) error {
	w.mu.Lock()
	if cause := context.Cause(ctx); cause != nil {
		w.mu.Unlock()
		return cause
	}
	w.maintenance++
	if reset {
		w.resetting++
		for _, cancel := range w.maintainCancel {
			cancel(errReset)
		}
		if w.cancelDispatch != nil {
			w.cancelDispatch(errReset)
		}
		for _, cancel := range w.running {
			cancel(errReset)
		}
		for _, cancel := range w.indexing {
			cancel(errReset)
		}
	}
	for _, preempt := range w.hostCalls {
		preempt(provider.ErrHostRelayPreempted)
	}
	w.mu.Unlock()

	defer func() {
		w.mu.Lock()
		w.maintenance--
		if reset {
			w.resetting--
		}
		w.mu.Unlock()
		w.signal()
	}()
	if reset {
		w.startMu.Lock()
		defer w.startMu.Unlock()
	}
	if ctx.Done() == nil {
		w.workMu.Lock()
	} else if err := w.lockWorkContext(ctx); err != nil {
		return err
	}
	defer w.workMu.Unlock()
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	err := fn(ctx)
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if reset && err != nil {
		w.mu.Lock()
		for session := range w.storeReadFails {
			if _, waiting := w.retryAt[session]; waiting {
				w.retryAt[session] = w.now()
			}
		}
		clear(w.storeReadFails)
		clear(w.indexFails)
		clear(w.indexRetry)
		w.mu.Unlock()
	}
	return err
}

// Maintenance already prevents new readers. Poll TryLock so cancellation
// needs neither a waiter goroutine nor an existing runner to release its lock.
func (w *Worker) lockWorkContext(ctx context.Context) error {
	if w.workMu.TryLock() {
		return nil
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ticker.C:
			if w.workMu.TryLock() {
				return nil
			}
		}
	}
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

// A rolled-back reset leaves jobs in place. Restore an interrupted call's
// retry count before admitting another attempt or closing the worker.
func (w *Worker) restoreAttempts(ctx context.Context, session string) error {
	w.mu.Lock()
	restore, interrupted := w.attemptRestores[session]
	w.mu.Unlock()
	if !interrupted {
		return nil
	}
	if db, ok := w.st.(*store.DB); ok {
		if err := db.UndoGenerationAttemptsContext(ctx, restore.job, restore.before); err != nil {
			return err
		}
	}
	w.mu.Lock()
	delete(w.attemptRestores, session)
	w.mu.Unlock()
	return nil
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
	w.running = map[string]context.CancelCauseFunc{}
	w.indexing = map[string]context.CancelCauseFunc{}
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
	w.storeReadFails = map[string]int{}
	w.indexFails = map[string]int{}
	w.retryAt = map[string]time.Time{}
	w.last = map[string]notice{}
	w.gaveUp = map[string]map[string]bool{}
	w.attemptRestores = map[string]attemptRestore{}
}
