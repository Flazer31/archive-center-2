package generate

import (
	"context"
	"strconv"
	"time"
)

// Progress is diagnostic data only; it cannot affect turn acceptance or storage.
// Source and Jobs attach timing to the actual revision being worked on.
type Progress struct {
	Context               context.Context
	Kind, Session, Source string
	Turn                  int
	Jobs                  []int64
	Err                   error
}

func (w *Worker) progress(ctx context.Context, kind, session string, turn int, source string, jobs []int64, err error) {
	if w.Progress != nil {
		w.Progress(Progress{Context: ctx, Kind: kind, Session: session, Source: source, Turn: turn, Jobs: jobs, Err: err})
	}
}

// RetryTurn uses the worker's existing rearm point, between runs. reset is
// the store's scoped rearm, not another model-call or persistence path.
func (w *Worker) RetryTurn(session string, turn int, reset func() error) {
	w.RetryTurnContext(session, turn, func(context.Context) error { return reset() })
}

func (w *Worker) RetryTurnContext(session string, turn int, reset func(context.Context) error) {
	w.mu.Lock()
	if w.turnRearms == nil {
		w.turnRearms = map[string]*turnRearm{}
	}
	w.turnRearms[session+":"+strconv.Itoa(turn)] = &turnRearm{session: session, turn: turn, reset: reset}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// turnRearm is an asked retry; at (w.mu held) is when a failed reset is
// tried again.
type turnRearm struct {
	session string
	turn    int
	reset   func(context.Context) error
	at      time.Time
}

// w.mu held; only this chat pauses for an explicit HUD retry.
func (w *Worker) turnRearmPending(session string) bool {
	for _, ask := range w.turnRearms {
		if ask.session == session {
			return true
		}
	}
	return false
}

// rearmTurnsNow does the asked retries whose chat is idle. A retry stays in
// turnRearms until its reset is stored (which makes the turn the user's), so
// a cancel of the cold start sees it at every point; no lock is held while
// it is stored. One asked again meanwhile is left for the next time.
func (w *Worker) rearmTurnsNow(ctx context.Context) bool {
	w.mu.Lock()
	asks := map[string]*turnRearm{}
	for key, ask := range w.turnRearms {
		if w.running[ask.session] == nil && w.indexing[ask.session] == nil && !w.now().Before(ask.at) {
			asks[key] = ask
		}
	}
	w.mu.Unlock()
	ok := true
	for key, ask := range asks {
		if ctx.Err() != nil {
			return false
		}
		if err := ask.reset(ctx); err != nil {
			if ctx.Err() != nil {
				return false
			}
			w.record(false, err)
			w.mu.Lock()
			ask.at = w.now().Add(RetryDelay(1))
			w.mu.Unlock()
			ok = false
			continue
		}
		w.mu.Lock()
		if w.turnRearms[key] == ask {
			delete(w.turnRearms, key)
		}
		delete(w.retryAt, ask.session)
		delete(w.last, ask.session)
		delete(w.gaveUp, ask.session)
		w.mu.Unlock()
		w.keep(ask.session, notice{reload: true})
	}
	return ok
}

func (w *Worker) RetryLimit() int { return w.retries() }
