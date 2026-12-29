package generate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"archivecenter2/goservice/internal/memory"
)

func (w *Worker) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run dispatches one transient runner per active chat and per index lane.
// The shared read lock lives until a runner has stopped all writes. Reset
// cancels every registered runner before acquiring the exclusive lock.
//
// It returns when ctx ends or Stop is called, after its runners have ended.
func (w *Worker) Run(ctx context.Context) {
	ctx, leave, ok := w.enter(ctx)
	if !ok {
		return
	}
	defer leave() // after runs.Wait
	var runs sync.WaitGroup
	defer runs.Wait()
	for ctx.Err() == nil {
		var maintenance bool
		for ctx.Err() == nil {
			var started bool
			started, maintenance = w.dispatch(ctx, &runs)
			if !started {
				break
			}
		}
		var due <-chan time.Time
		var timer *time.Timer
		if at, ok := w.nextRetry(); ok && !maintenance {
			timer = time.NewTimer(time.Until(at))
			due = timer.C
		}
		select {
		case <-ctx.Done():
		case <-w.wake:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// runLoop is one Run going on; done closes once its last runner has ended.
type runLoop struct {
	cancel context.CancelCauseFunc
	done   chan struct{}
}

// enter registers a Run for Stop; ok is false once the worker stops.
func (w *Worker) enter(parent context.Context) (ctx context.Context, leave func(), ok bool) {
	ctx, cancel := context.WithCancelCause(parent)
	loop := &runLoop{cancel: cancel, done: make(chan struct{})}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopping {
		cancel(errStopped)
		return ctx, nil, false
	}
	if w.loops == nil {
		w.loops = map[*runLoop]struct{}{}
	}
	w.loops[loop] = struct{}{}
	return ctx, func() {
		cancel(nil)
		w.mu.Lock()
		delete(w.loops, loop)
		w.mu.Unlock()
		close(loop.done)
	}, true
}

// Stop ends the worker for good before the store closes: no run is admitted
// any more, waits and provider calls going on are cut off (the turn is not
// recorded as failed), an answer already received is still stored, and Stop
// returns once every runner has ended. When ctx ends first it returns its
// error with the runners still going. It may be called again; a Notify after
// it is only recorded, and the stored chats go on at the next start.
func (w *Worker) Stop(ctx context.Context) error {
	w.mu.Lock()
	w.stopping = true
	loops := make([]*runLoop, 0, len(w.loops))
	for loop := range w.loops {
		loops = append(loops, loop)
	}
	w.mu.Unlock()
	for _, loop := range loops {
		loop.cancel(errStopped)
	}
	for _, loop := range loops {
		select {
		case <-loop.done:
		case <-ctx.Done():
			return fmt.Errorf("memory generation is still running: %w", ctx.Err())
		}
	}
	w.mu.Lock()
	restores := slices.Collect(maps.Keys(w.attemptRestores))
	w.mu.Unlock()
	for _, session := range restores {
		if err := w.restoreAttempts(ctx, session); err != nil {
			return fmt.Errorf("restore interrupted generation attempts: %w", err)
		}
	}
	return nil
}

// dispatch never waits for a maintenance writer while holding startMu:
// Reset must remain able to cancel runners even while Maintain waits.
func (w *Worker) dispatch(ctx context.Context, runs *sync.WaitGroup) (started, maintenance bool) {
	w.startMu.Lock()
	defer w.startMu.Unlock()
	dispatchCtx, cancelDispatch := context.WithCancelCause(ctx)
	defer cancelDispatch(nil)
	w.mu.Lock()
	maintenance = w.maintenance > 0
	if !maintenance {
		w.cancelDispatch = cancelDispatch
	}
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.cancelDispatch = nil
		w.mu.Unlock()
	}()
	if ctx.Err() != nil {
		return false, false // ended since Run looked: nothing is begun
	}
	if maintenance || !w.workMu.TryRLock() {
		// Maintain signals after releasing its writer lock. An expired retry
		// timer must not spin while that callback is still running.
		return false, true
	}
	w.retryDueContext(dispatchCtx)
	w.rearmTurnsNow(dispatchCtx)
	w.mu.Lock()
	rearm, idle := w.rearm, len(w.running) == 0
	w.mu.Unlock()
	ready := !rearm
	if rearm && idle {
		ready = w.rearmNow(dispatchCtx)
	}
	if dispatchCtx.Err() != nil {
		w.workMu.RUnlock()
		return false, errors.Is(context.Cause(dispatchCtx), errReset)
	}
	// Backlog is admitted before new generation. Its store reads and vector
	// work execute in the index runner, so neither delays another chat.
	session, n, jobs, indexing := w.nextIndex()
	if !indexing && ready {
		if p, _ := w.active(); p != nil {
			var ok bool
			session, n, ok = w.next(true)
			if !ok {
				session = ""
			}
		}
	}
	if session == "" {
		w.workMu.RUnlock()
		return false, false
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	w.mu.Lock()
	if dispatchCtx.Err() != nil {
		cancel(context.Cause(dispatchCtx))
	}
	lane := w.running
	if indexing {
		lane = w.indexing
	}
	lane[session] = cancel
	w.mu.Unlock()
	runs.Add(1)
	go func() {
		defer runs.Done()
		defer w.workMu.RUnlock()
		defer w.signal()
		defer cancel(nil)
		defer func() {
			w.mu.Lock()
			delete(lane, session)
			w.mu.Unlock()
		}()
		if indexing {
			// Restore the exact request if reset fails. A successful reset
			// clears these queues once the runners have drained.
			defer func() {
				if errors.Is(context.Cause(runCtx), errReset) {
					w.mu.Lock()
					if jobs == nil {
						w.backlog[session] = true
					} else {
						w.indexQueue[session] = append([][]int64{jobs}, w.indexQueue[session]...)
					}
					w.mu.Unlock()
				}
			}()
			if jobs == nil {
				w.indexScope(runCtx, session, n)
			} else {
				w.index(runCtx, session, jobs)
			}
		} else {
			w.chat(runCtx, session, n)
		}
	}()
	return true, false
}

func (w *Worker) queueIndex(session string, jobs []int64) {
	if w.Index == nil || len(jobs) == 0 {
		return
	}
	w.mu.Lock()
	w.indexQueue[session] = append(w.indexQueue[session], append([]int64(nil), jobs...))
	w.mu.Unlock()
	w.signal()
}

// SetMaxIndexRunners bounds how many chats are indexed at once (0 = no
// bound). Runs under way go on when it is lowered.
func (w *Worker) SetMaxIndexRunners(n int) {
	w.mu.Lock()
	w.maxIndex = max(n, 0)
	w.mu.Unlock()
	w.signal()
}

// SetMaxChatRunners bounds how many chats are generated at once (0 = no
// bound), so a chat waits here and not inside a call whose timeout runs.
// Runs under way go on when it is lowered.
func (w *Worker) SetMaxChatRunners(n int) {
	w.mu.Lock()
	w.maxRunners = max(n, 0)
	w.mu.Unlock()
	w.signal()
}

// LimitAutomaticRunners leaves seven connections in the managed pool for
// foreground work, dispatcher SQL and raw upkeep during a resume burst.
// Explicit provider lane counts retain their normal runner admission.
func (w *Worker) LimitAutomaticRunners(chat, index bool) {
	w.mu.Lock()
	w.autoChat, w.autoIndex = chat, index
	w.mu.Unlock()
	w.signal()
}

// automaticRunnersFull is called with w.mu held.
func (w *Worker) automaticRunnersFull() bool {
	const automaticRunners = 5
	n := 0
	if w.autoChat {
		n += len(w.running)
	}
	if w.autoIndex {
		n += len(w.indexing)
	}
	return n >= automaticRunners
}

// nextIndex takes a backlog request exactly once. A newer request made
// during its execution stays set and is processed after the current index.
// At the bound the requests stay queued; an ending run wakes the dispatcher.
func (w *Worker) nextIndex() (string, notice, []int64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.maxIndex > 0 && len(w.indexing) >= w.maxIndex || w.autoIndex && w.automaticRunnersFull() {
		return "", notice{}, nil, false
	}
	for session, queue := range w.indexQueue {
		if w.indexing[session] != nil || w.turnRearmPending(session) || w.now().Before(w.indexRetry[session]) {
			continue
		}
		jobs := queue[0]
		if len(queue) == 1 {
			delete(w.indexQueue, session)
		} else {
			queue[0] = nil
			w.indexQueue[session] = queue[1:]
		}
		return session, notice{}, jobs, true
	}
	for session := range w.backlog {
		if w.Index == nil || w.indexing[session] != nil || w.turnRearmPending(session) || w.now().Before(w.indexRetry[session]) {
			continue
		}
		n, ok := w.pending[session]
		if !ok {
			n = notice{reload: true}
		}
		delete(w.backlog, session)
		delete(w.indexRetry, session)
		return session, n, nil, true
	}
	return "", notice{}, nil, false
}

func (w *Worker) indexScope(ctx context.Context, session string, n notice) {
	if n.reload {
		s, ok, err := loadSession(ctx, w.st, session)
		if err != nil {
			w.indexReadFailed(ctx, session, err)
			return
		}
		if !ok {
			w.indexSucceeded(session)
			return
		}
		n = notice{turns: memory.WithPast(s)}
	}
	jobs, err := currentJobs(ctx, w.st, scopeSources(memory.On(n.turns)))
	if err != nil {
		w.indexReadFailed(ctx, session, err)
		return
	}
	w.index(ctx, session, jobs)
}

func (w *Worker) indexReadFailed(ctx context.Context, session string, err error) {
	if ctx.Err() != nil {
		return
	}
	w.event("index_failed", session, 0, err)
	w.mu.Lock()
	w.indexFailed++
	w.lastError = err.Error()
	w.waitIndexRetry(session)
	w.mu.Unlock()
}

func (w *Worker) waitIndexRetry(session string) { // w.mu held
	w.indexFails[session]++
	w.backlog[session] = true
	w.indexRetry[session] = w.now().Add(RetryDelay(w.indexFails[session]))
}

func (w *Worker) indexSucceeded(session string) {
	w.mu.Lock()
	delete(w.indexFails, session)
	w.mu.Unlock()
}

// Branches may index the same inherited job. Claim the entire batch atomically
// and wait on its owner without holding any worker lock; disjoint jobs run in
// parallel. Claims disappear after use. The indexer itself reuses stored vectors.
func (w *Worker) claimIndex(ctx context.Context, jobs []int64) bool {
	for ctx.Err() == nil {
		w.mu.Lock()
		var wait chan struct{}
		for _, job := range jobs {
			if wait = w.indexJobs[job]; wait != nil {
				break
			}
		}
		if wait == nil {
			for _, job := range jobs {
				if w.indexJobs[job] == nil {
					w.indexJobs[job] = make(chan struct{})
				}
			}
			w.mu.Unlock()
			return true
		}
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return false
		case <-wait:
		}
	}
	return false
}

func (w *Worker) releaseIndex(jobs []int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, job := range jobs {
		if done := w.indexJobs[job]; done != nil {
			delete(w.indexJobs, job)
			close(done)
		}
	}
}
