package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"

	"github.com/go-sql-driver/mysql"
)

// chatOpResponse is a chat operation's result with the source chat's
// trailing turn (1.10): pending_trailing when its latest turn has a reply
// but is not confirmed and has no memory (left out when none), and
// confirmed_trailing when confirm_trailing confirmed it and its memory was
// made before the copy or move.
type chatOpResponse struct {
	store.ChatOpResult
	PendingTrailing   []pipeline.PendingTrailing `json:"pending_trailing,omitempty"`
	ConfirmedTrailing []pipeline.PendingTrailing `json:"confirmed_trailing,omitempty"`
	// UnfinishedTrailing reports the already confirmed final turn whose
	// memory was not made. Preview only reads it; opt-in apply retries it.
	UnfinishedTrailing []pipeline.PendingTrailing `json:"unfinished_trailing,omitempty"`
}

// errTrailingFailed: the confirmed trailing turn's memory was not made in
// time (the call failed, no critic is set, or the wait ran out).
var errTrailingFailed = errors.New("trailing_confirm_failed")

// chatOpRetries is how often a chat operation runs again when MariaDB
// answers 1020 (a row it read changed meanwhile) or 1213 (deadlock). The
// chat operation locks keep chat operations apart, but a write outside them
// (a memory edit, a generation's save) can commit while its transaction is
// open; the transaction rolled back, so running it again reads the newer rows
// (as store.againOnConflict does for management writes).
const chatOpRetries = 3

func chatOperation(db *store.DB, op, from, to string, dry, trailing bool) (store.ChatOpResult, error) {
	for i := 0; ; i++ {
		var result store.ChatOpResult
		var err error
		if trailing {
			result, err = db.ChatOperationTrailing(op, from, to, dry)
		} else {
			result, err = db.ChatOperation(op, from, to, dry)
		}
		var my *mysql.MySQLError
		if err == nil || i >= chatOpRetries || !errors.As(err, &my) || (my.Number != 1020 && my.Number != 1213) {
			return result, err
		}
	}
}

// trailingWait bounds the wait for a confirmed trailing turn's memory, and
// trailingPoll is how often it is read (a test shortens them).
var trailingWait, trailingPoll = 90 * time.Second, 250 * time.Millisecond

// waitTrailing waits, holding no lock, until the turn's memory is made: an
// error when the worker stopped making the chat without it, the wait ran
// out or the request ended. A test replaces it.
var waitTrailing = func(ctx context.Context, db *store.DB, worker *generate.Worker, key string, t memory.ScopedTurn) error {
	if worker == nil {
		return errTrailingFailed
	}
	ctx, cancel := context.WithTimeout(ctx, trailingWait)
	defer cancel()
	idle := 0
	for {
		made, err := trailingMade(db, t)
		if err != nil {
			return err
		}
		if made {
			return nil
		}
		// read idle twice in a row (a run handed on reads as making): the
		// worker gave the turn up, waits after a failed call or has no critic
		if worker.Making(key) {
			idle = 0
		} else if idle++; idle >= 2 {
			return errTrailingFailed
		}
		select {
		case <-ctx.Done():
			return errTrailingFailed
		case <-time.After(trailingPoll):
		}
	}
}

// chatOpsHandler copies, moves or deletes a chat's memory (POST
// /chats/copy|move|delete {"chat_id"|"from","to","dry_run","confirm_trailing"}).
//
// 1.10 confirm_trailing (copy and move, not a dry run): the source's latest
// turn, replied and not confirmed (pending_trailing), would be copied or
// moved without memory. It is confirmed in two phases, with the locks in
// one order (the worker's chat operation, then the observation lock, then
// the store's transaction) and none held while waiting:
//  1. under the locks: the operation is previewed (reads only), the turn
//     confirmed and saved, and the worker told; the locks are released;
//  2. the turn's memory is waited for (bounded);
//  3. under the locks again: the source turn (same turn, confirmed, same
//     text and revision), its made memory and the destination's matched
//     turns are read again, and only then is the operation run.
//
// A turn changed meanwhile answers 409 trailing_changed and one not made
// 409 trailing_confirm_failed: the operation is not run, so a move never
// deletes its source then. Without confirm_trailing nothing is confirmed.
func chatOpsHandler(pipe *pipeline.Pipeline, db *store.DB, worker *generate.Worker, st *status) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			settingsError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		var req struct {
			ChatID  string `json:"chat_id"`
			From    string `json:"from"`
			To      string `json:"to"`
			Dry     bool   `json:"dry_run"`
			Confirm bool   `json:"confirm_trailing"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			settingsError(w, http.StatusBadRequest, "bad_request")
			return
		}
		op := strings.TrimPrefix(r.URL.Path, "/chats/")
		if op == "delete" {
			req.From = req.ChatID
		}
		if req.From == "" || (op != "delete" && (req.To == "" || req.From == req.To)) {
			settingsError(w, http.StatusBadRequest, "bad_request")
			return
		}
		from, to := "chat:"+req.From, "chat:"+req.To
		// run is the operation itself, under the observation lock
		// (trailing: the confirm_trailing run, which reads the final turn's
		// pair again in its transaction)
		run := func(l pipeline.Locked, trailing bool) (store.ChatOpResult, error) {
			result, err := chatOperation(db, op, from, to, req.Dry, trailing)
			if err != nil || req.Dry {
				return result, err
			}
			for _, key := range result.Changed {
				l.Forget(key)
				if worker != nil {
					sources := append([]string(nil), result.ForgottenSources...)
					if s, ok, err := db.LoadSession(key); err == nil && ok {
						for _, turn := range memory.Own(s) {
							sources = append(sources, turn.OwnSource().Key())
						}
					}
					worker.Forget(key, sources)
					if key != from || op == "copy" {
						if s, ok, err := db.LoadSession(key); err == nil && ok {
							worker.Notify(key, memory.WithPast(s))
						}
					}
				}
			}
			if op != "copy" && st != nil {
				st.forgetChat(req.From)
			}
			return result, nil
		}
		// pendingOf reads the source's pending trailing turn (copy, move)
		pendingOf := func(l pipeline.Locked) (pipeline.PendingTrailing, memory.ScopedTurn, bool, error) {
			if op == "delete" {
				return pipeline.PendingTrailing{}, memory.ScopedTurn{}, false, nil
			}
			s, ok, err := l.Session(from)
			if err != nil || !ok {
				return pipeline.PendingTrailing{}, memory.ScopedTurn{}, false, err
			}
			return pendingTrailing(db, s)
		}
		// unfinishedOf reads the source's final turn confirmed but not made
		// (copy, move): a retry after a failed confirm_trailing
		unfinishedOf := func(l pipeline.Locked) (pipeline.PendingTrailing, memory.ScopedTurn, bool, error) {
			if op == "delete" {
				return pipeline.PendingTrailing{}, memory.ScopedTurn{}, false, nil
			}
			s, ok, err := l.Session(from)
			if err != nil || !ok {
				return pipeline.PendingTrailing{}, memory.ScopedTurn{}, false, err
			}
			return unfinishedTrailing(db, s)
		}
		// matched are the destination's turn keys over the source's turns
		// (what the copy matches), to read again after the wait
		matched := func(l pipeline.Locked, n int) ([]string, error) {
			dest, ok, err := l.Session(to)
			if err != nil || !ok {
				return nil, err
			}
			var keys []string
			for i, t := range memory.Own(dest) {
				if i >= n {
					break
				}
				keys = append(keys, t.OwnSource().Key())
			}
			return keys, nil
		}
		withLocks := func(fn func(l pipeline.Locked) error) error {
			locked := func() error { return pipe.Locked(fn) }
			if worker != nil {
				return worker.WithChatOperation(locked)
			}
			return locked()
		}
		var out chatOpResponse
		var opErr error
		// phase 1 (or the whole operation without a pending turn to confirm)
		var pt pipeline.PendingTrailing
		var turn memory.ScopedTurn
		var destBefore []string
		var sourceTurns int
		waiting := false
		err := withLocks(func(l pipeline.Locked) error {
			p, t, pending, err := pendingOf(l)
			if err != nil {
				opErr = err
				return nil
			}
			if pending {
				out.PendingTrailing = []pipeline.PendingTrailing{p}
			}
			// with confirm_trailing, a final turn confirmed by an earlier
			// confirm_trailing that failed, its memory still not made, is
			// made and waited for as a pending one: a retried move never
			// skips it and deletes its source without that memory
			unfinished := false
			if !pending && (req.Dry || req.Confirm) {
				if p, t, unfinished, err = unfinishedOf(l); err != nil {
					opErr = err
					return nil
				}
				if unfinished {
					out.UnfinishedTrailing = []pipeline.PendingTrailing{p}
				}
			}
			if (!pending && !unfinished) || !req.Confirm || req.Dry {
				out.ChatOpResult, opErr = run(l, req.Confirm && !req.Dry)
				return nil
			}
			// preview first, by the operation's own turn matching: an
			// operation that cannot run, or whose final turn matches no
			// destination turn (trailing_unmatched: its memory would not be
			// copied), confirms and makes nothing
			if _, opErr = chatOperation(db, op, from, to, true, true); opErr != nil {
				return nil
			}
			if worker == nil {
				opErr = errTrailingFailed // no one to make the memory
				return nil
			}
			s, _, err := l.Session(from)
			if err != nil {
				opErr = err
				return nil
			}
			sourceTurns = len(memory.Own(s))
			if destBefore, opErr = matched(l, sourceTurns); opErr != nil {
				return nil
			}
			if pending {
				confirmed, err := l.ConfirmTrailing(from, p.TurnID)
				if err != nil {
					opErr = err
					return nil
				}
				worker.Notify(from, memory.WithPast(confirmed))
			} else {
				// confirmed already: a failed job (its calls maybe used up)
				// is made again from the start, then the worker is told
				state, err := db.SourceJobState(t.OwnSource())
				if err != nil {
					opErr = err
					return nil
				}
				if state == "failed" || state == "unreadable" {
					if opErr = db.RemakeGeneration(t.OwnSource()); opErr != nil {
						return nil
					}
				}
				worker.Notify(from, memory.WithPast(s))
			}
			pt, turn, waiting = p, t, true
			return nil
		})
		if err == nil && opErr == nil && waiting {
			// phase 2: the memory, no lock held
			opErr = waitTrailing(r.Context(), db, worker, from, turn)
			if opErr == nil {
				// phase 3: read again, then run
				err = withLocks(func(l pipeline.Locked) error {
					s, ok, err := l.Session(from)
					if err != nil {
						opErr = err
						return nil
					}
					if !ok || !sameTrailing(s, pt.TurnID, turn) {
						opErr = pipeline.ErrTrailingChanged
						return nil
					}
					own := memory.Own(s)
					made, err := trailingMade(db, own[len(own)-1])
					if err != nil {
						opErr = err
						return nil
					}
					if !made {
						opErr = errTrailingFailed
						return nil
					}
					destNow, err := matched(l, sourceTurns)
					if err != nil {
						opErr = err
						return nil
					}
					if !slices.Equal(destNow, destBefore) {
						_, opErr = chatOperation(db, op, from, to, true, true)
						if opErr == nil {
							opErr = pipeline.ErrTrailingChanged
						}
						return nil
					}
					// the operation reads the final turn's pair again in its
					// own transaction: unmatched or not done, nothing runs
					out.ChatOpResult, opErr = run(l, true)
					out.PendingTrailing, out.UnfinishedTrailing, out.ConfirmedTrailing = nil, nil, []pipeline.PendingTrailing{pt}
					return nil
				})
			}
		}
		switch {
		case err == nil && errors.Is(opErr, pipeline.ErrTrailingChanged):
			settingsError(w, http.StatusConflict, "trailing_changed")
		case err == nil && errors.Is(opErr, store.ErrTrailingUnmatched):
			settingsError(w, http.StatusConflict, "trailing_unmatched")
		case err == nil && (errors.Is(opErr, errTrailingFailed) || errors.Is(opErr, store.ErrTrailingNotMade)):
			settingsError(w, http.StatusConflict, "trailing_confirm_failed")
		case err != nil || opErr != nil:
			storeFailed(w, http.StatusInternalServerError, errors.Join(err, opErr))
		default:
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(out)
		}
	}
}

// sameTrailing reports whether the chat's latest active turn is still the
// trailing turn confirmed: the same turn, confirmed, and the same text and
// revision read (a reroll or an edit gives another source).
func sameTrailing(s *lifecycle.Session, id int, t memory.ScopedTurn) bool {
	turns := s.ActiveTurns()
	if len(turns) == 0 {
		return false
	}
	last := turns[len(turns)-1]
	if last.ID != id || !last.Confirmed {
		return false
	}
	own := memory.Own(s)
	now := own[len(own)-1]
	return now.Source.Key() == t.Source.Key() && now.OwnSource().Key() == t.OwnSource().Key()
}

func (s *status) forgetChat(chat string) {
	if s.hud != nil {
		s.hud.forget("chat:" + chat)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.last, chat)
	kept := s.events[:0]
	for _, e := range s.events {
		if e.Chat != chat {
			kept = append(kept, e)
		}
	}
	s.events = kept
}
