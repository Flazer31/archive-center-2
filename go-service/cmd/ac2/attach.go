package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

// attachedChat is one stored chat of an attached past, in story order.
type attachedChat struct {
	ChatID   string `json:"chat_id"`
	Turns    int    `json:"turns"`
	Memories int    `json:"memories"`
}

// attachResult is a chat's attached past: the stored chats it reads, in
// order, and how many turns and memories in all.
type attachResult struct {
	Chats    []attachedChat `json:"chats"`
	Turns    int            `json:"turns"`
	Memories int            `json:"memories"`
	DryRun   bool           `json:"dry_run,omitempty"`
	// PendingTrailing (1.10): the chats read whose latest turn has a reply
	// but is not confirmed and has no memory made yet; read only, left out
	// when there is none
	PendingTrailing []pipeline.PendingTrailing `json:"pending_trailing,omitempty"`
	// ConfirmedTrailing: those confirmed by this attach (confirm_trailing);
	// their memory is made after it, by the worker
	ConfirmedTrailing []pipeline.PendingTrailing `json:"confirmed_trailing,omitempty"`
}

// pendingTrailing is a chat's pending trailing turn (pipeline.TrailingOf)
// whose memory is not made yet: a turn made before its confirmation (a
// cold start's grant) loses nothing and is not pending. It returns the
// turn's read item too; it writes nothing.
func pendingTrailing(db *store.DB, s *lifecycle.Session) (pipeline.PendingTrailing, memory.ScopedTurn, bool, error) {
	pt, ok := pipeline.TrailingOf(s)
	if !ok {
		return pt, memory.ScopedTurn{}, false, nil
	}
	own := memory.Own(s)
	if len(own) == 0 {
		return pt, memory.ScopedTurn{}, false, nil
	}
	last := own[len(own)-1]
	made, err := trailingMade(db, last)
	if err != nil || made {
		return pt, last, false, err
	}
	return pt, last, true, nil
}

// unfinishedTrailing is a chat's final active turn with a reply that is
// confirmed already but whose memory is not made (pipeline.FinalOf): a
// confirm_trailing copy or move that failed confirmed it and left it so. It
// writes nothing.
func unfinishedTrailing(db *store.DB, s *lifecycle.Session) (pipeline.PendingTrailing, memory.ScopedTurn, bool, error) {
	pt, confirmed, ok := pipeline.FinalOf(s)
	if !ok || !confirmed {
		return pt, memory.ScopedTurn{}, false, nil
	}
	own := memory.Own(s)
	if len(own) == 0 {
		return pt, memory.ScopedTurn{}, false, nil
	}
	last := own[len(own)-1]
	made, err := trailingMade(db, last)
	if err != nil || made {
		return pt, last, false, err
	}
	return pt, last, true, nil
}

// trailingMade reports whether a turn's memory is made: its job, read as
// the chat reads it or as its own (a branch's copy), is done.
func trailingMade(db *store.DB, t memory.ScopedTurn) (bool, error) {
	for _, src := range []memory.Source{t.Source, t.OwnSource()} {
		state, err := db.SourceJobState(src)
		if err != nil {
			return false, err
		}
		if state == "done" {
			return true, nil
		}
	}
	return false, nil
}

// attachHandler attaches stored chats as a chat's earlier story (C22 AC1's
// archived-session attach; C25 AC1's
// stitch: several chats in the order chosen, the chat itself last):
//   - GET /chats/attach?chat_id= : the attached past (chats empty: none)
//   - POST /chats/attach {"chat_id","chats":[...],"dry_run","confirm_trailing"} :
//     attach the chats' read scopes as they are now, in that order (their
//     later turns are not read); replaces an earlier attachment
//   - POST /chats/attach {"chat_id","detach":true} : detach
//
// The past is read before the chat's own turns by injection and generation;
// the chat's host observation, turn identity and its own memory are not
// changed, and no memory is copied.
//
// 1.10: every answer lists pending_trailing, the chats read whose latest
// turn has a reply but is not confirmed (no memory yet). With
// confirm_trailing (not a dry run, not a detach) those turns are confirmed
// in their own chats, after every chat was found and the cycle check
// passed, and their memory is made by the worker after the attach; the
// past read is frozen as it is then. Nothing is written otherwise.
func attachHandler(pipe *pipeline.Pipeline, db *store.DB, worker *generate.Worker) http.HandlerFunc {
	count := func(s *lifecycle.Session) (attachResult, error) {
		out := attachResult{Chats: []attachedChat{}}
		// the past in runs of turns from one chat, in order
		for i := 0; i < len(s.Past); {
			j := i
			for j < len(s.Past) && s.Past[j].From == s.Past[i].From {
				j++
			}
			part := memory.On(memory.Past(&lifecycle.Session{Past: s.Past[i:j]}))
			n, err := db.ScopeMemoryCount(part)
			if err != nil {
				return out, err
			}
			out.Chats = append(out.Chats, attachedChat{ChatID: strings.TrimPrefix(s.Past[i].From, "chat:"), Turns: len(part), Memories: n})
			out.Turns += len(part)
			out.Memories += n
			i = j
		}
		return out, nil
	}
	// pendingOf reads the pending trailing turns of the chats, once each
	pendingOf := func(l pipeline.Locked, keys []string) ([]pipeline.PendingTrailing, error) {
		var out []pipeline.PendingTrailing
		seen := map[string]bool{}
		for _, key := range keys {
			if seen[key] {
				continue
			}
			seen[key] = true
			src, ok, err := l.Session(key)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue // a chat no longer stored has nothing pending
			}
			pt, _, pending, err := pendingTrailing(db, src)
			if err != nil {
				return nil, err
			}
			if pending {
				out = append(out, pt)
			}
		}
		return out, nil
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			chat := r.URL.Query().Get("chat_id")
			if chat == "" {
				settingsError(w, http.StatusBadRequest, "chat_required")
				return
			}
			var out attachResult
			err := pipe.Locked(func(l pipeline.Locked) error {
				s, err := l.Chat("chat:" + chat)
				if err != nil {
					return err
				}
				if out, err = count(s); err != nil {
					return err
				}
				var from []string
				for _, p := range s.Past {
					from = append(from, p.From)
				}
				out.PendingTrailing, err = pendingOf(l, from)
				return err
			})
			if err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(out)
			return
		}
		if r.Method != http.MethodPost {
			settingsError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		var req struct {
			ChatID  string   `json:"chat_id"`
			Chats   []string `json:"chats"`
			Detach  bool     `json:"detach"`
			Dry     bool     `json:"dry_run"`
			Confirm bool     `json:"confirm_trailing"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ChatID == "" || (!req.Detach && len(req.Chats) == 0) {
			settingsError(w, http.StatusBadRequest, "bad_request")
			return
		}
		// the order chosen, each chat once
		var chats []string
		seen := map[string]bool{}
		for _, c := range req.Chats {
			if c == "" {
				settingsError(w, http.StatusBadRequest, "bad_request")
				return
			}
			if c == req.ChatID {
				settingsError(w, http.StatusBadRequest, "past_cycle")
				return
			}
			if !seen[c] {
				seen[c] = true
				chats = append(chats, c)
			}
		}
		if req.Detach {
			chats = nil
		}
		confirm := req.Confirm && !req.Dry && !req.Detach
		var out attachResult
		var opErr error
		missing, changed := false, false
		locked := func() error {
			return pipe.Locked(func(l pipeline.Locked) error {
				s, err := l.Chat("chat:" + req.ChatID)
				if err != nil {
					return err
				}
				// preflight: every chat found, and the past they give read
				// as they are now
				keys := make([]string, 0, len(chats))
				for _, c := range chats {
					_, ok, err := l.Session("chat:" + c)
					if err != nil {
						opErr = err
						return nil
					}
					if !ok {
						missing = true
						return nil
					}
					keys = append(keys, "chat:"+c)
				}
				// pastOf reads the past the chats give now; false when it
				// cannot be read (opErr), or when one of them is not stored
				// (missing): the attached past is then left as it is, never
				// replaced by what the others give, or by nothing
				pastOf := func() ([]lifecycle.PastTurn, bool) {
					var past []lifecycle.PastTurn
					for _, key := range keys {
						src, ok, err := l.Session(key)
						if err != nil {
							opErr = err
							return nil, false
						}
						if !ok {
							missing = true
							return nil, false
						}
						past = append(past, memory.PastOf(src)...)
					}
					return memory.UniquePast(past), true
				}
				past, ok := pastOf()
				if !ok {
					return nil
				}
				// a past reading this chat itself, directly or through another
				// chat's attached past, is refused (dry run too), before any
				// turn is confirmed
				if opErr = db.CheckPastCycle(s.Key, past); opErr != nil {
					return nil
				}
				pending, err := pendingOf(l, keys)
				if err != nil {
					opErr = err
					return nil
				}
				var confirmed []pipeline.PendingTrailing
				var told []*lifecycle.Session
				// a confirmed chat makes its memory after the attach, also
				// when a later step fails (its confirmation is saved)
				defer func() {
					if worker != nil {
						for _, src := range told {
							worker.Notify(src.Key, memory.WithPast(src))
						}
					}
				}()
				if confirm {
					for _, pt := range pending {
						src, err := l.ConfirmTrailing("chat:"+pt.ChatID, pt.TurnID)
						if errors.Is(err, pipeline.ErrTrailingChanged) {
							changed = true
							return nil
						}
						if err != nil {
							opErr = err
							return nil
						}
						confirmed = append(confirmed, pt)
						told = append(told, src)
					}
					// the past frozen as the chats are now, their latest
					// turns confirmed (a confirmation keeps every source)
					if past, ok = pastOf(); !ok {
						return nil
					}
					if opErr = db.CheckPastCycle(s.Key, past); opErr != nil {
						return nil
					}
				}
				next := *s
				next.Past = past
				if out, opErr = count(&next); opErr != nil || req.Dry {
					out.DryRun = req.Dry
					out.PendingTrailing = pending
					return nil
				}
				// every pending turn was confirmed, or none was asked to be
				out.PendingTrailing, out.ConfirmedTrailing = pending, confirmed
				if confirm {
					out.PendingTrailing = nil
				}
				if opErr = db.SetPast(s.Key, past); opErr != nil {
					return nil
				}
				s.Past = past
				if worker != nil {
					worker.Notify(s.Key, memory.WithPast(s))
					worker.Reindex(s.Key)
				}
				return nil
			})
		}
		var err error
		if worker != nil {
			err = worker.WithChatOperation(locked)
		} else {
			err = locked()
		}
		switch {
		case missing:
			settingsError(w, http.StatusNotFound, "chat_not_found")
		case changed:
			settingsError(w, http.StatusConflict, "trailing_changed")
		case err == nil && errors.Is(opErr, store.ErrPastCycle):
			settingsError(w, http.StatusBadRequest, "past_cycle")
		case err != nil || opErr != nil:
			storeFailed(w, http.StatusInternalServerError, errors.Join(err, opErr))
		default:
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(out)
		}
	}
}
