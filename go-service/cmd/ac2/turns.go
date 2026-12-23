package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

type chatTurn struct {
	Turn        int    `json:"turn"`
	DisplayTurn int    `json:"display_turn"`
	TurnID      int    `json:"turn_id"`
	User        string `json:"user"`
	Reply       string `json:"reply"`
	Memories    int    `json:"memories"`
	State       string `json:"state"` // made | waiting | failed | none
	Inherited   bool   `json:"inherited"`
	Off         bool   `json:"off"`
}

func turnsHandler(pipe *pipeline.Pipeline, db *store.DB, worker *generate.Worker, st *status) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatID string `json:"chat_id"`
			Turn   int    `json:"turn"`
			TurnID *int   `json:"turn_id"`
		}
		get := r.Method == http.MethodGet && r.URL.Path == "/chats/turns"
		remake := r.Method == http.MethodPost && r.URL.Path == "/memory/turn/remake"
		switch {
		case get:
			req.ChatID = r.URL.Query().Get("chat_id")
		case remake:
			if json.NewDecoder(r.Body).Decode(&req) != nil || (req.TurnID == nil && req.Turn < 1) || (req.TurnID != nil && *req.TurnID < 1) {
				settingsError(w, 400, "bad_request")
				return
			}
		default:
			settingsError(w, 405, "method_not_allowed")
			return
		}
		if req.ChatID == "" {
			settingsError(w, 400, "chat_required")
			return
		}
		key := "chat:" + req.ChatID
		var result any
		var actionErr error
		err := pipe.WithSession(key, func(s *lifecycle.Session) {
			scope := memory.Own(s)
			if get {
				offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
				limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
				if limit <= 0 || limit > memoriesPageMax {
					limit = memoriesPageMax
				}
				offset = min(max(offset, 0), len(scope))
				end := min(offset+limit, len(scope))
				counts, e := db.MemoryCounts(scope[offset:end])
				if e != nil {
					actionErr = e
					return
				}
				grants, e := db.Grants(key)
				if e != nil {
					actionErr = e
					return
				}
				rows := []chatTurn{}
				turns := s.ActiveTurns()
				for i := offset; i < end; i++ {
					t := scope[i]
					state, e := db.SourceJobState(t.Source)
					if e != nil {
						actionErr = e
						return
					}
					inherited := t.Inherited && state == "done"
					if t.Inherited && !inherited {
						state, e = db.SourceJobState(t.OwnSource())
					}
					if e != nil {
						actionErr = e
						return
					}
					label := "none"
					switch state {
					case "done":
						label = "made"
					case "failed", "unreadable":
						label = "failed"
					case "requested", "received":
						label = "waiting"
					default:
						if t.Confirmed || grants[t.OwnSource().Turn] {
							label = "waiting"
						}
					}
					if t.Off {
						label = "none"
					}
					u, a, _ := turnTexts(turns[i])
					rows = append(rows, chatTurn{Turn: i + 1, DisplayTurn: i + 1, TurnID: t.OwnSource().Turn, User: u, Reply: a, Memories: counts[i-offset+1], State: label, Inherited: inherited, Off: t.Off})
				}
				result = map[string]any{"chat": req.ChatID, "total": len(scope), "offset": offset, "turns": rows}
				return
			}
			id := 0
			if req.TurnID != nil {
				id = *req.TurnID
			}
			position := turnPosition(scope, id, req.Turn)
			if position < 0 {
				actionErr = errors.New("turn_not_found")
				return
			}
			t := scope[position]
			req.Turn = position + 1
			// Use the same inherited-memory ownership as the memory screen.
			if t.Inherited {
				state, e := db.SourceJobState(t.Source)
				if e != nil {
					actionErr = e
					return
				}
				if state == "done" {
					actionErr = store.ErrInheritedOnly
					return
				}
			}
			// a turn off in the host (disabled / OOC) is never made: say
			// so instead of queueing a remake that would do nothing
			if t.Off {
				actionErr = errTurnOff
				return
			}
			actionErr = db.RemakeGeneration(t.OwnSource())
			if actionErr == nil && worker != nil {
				worker.Notify(key, memory.WithPast(s))
			}
			result = map[string]any{"status": "ok", "turn_id": t.OwnSource().Turn, "display_turn": req.Turn}
		})
		if err == nil {
			err = actionErr
		}
		if err != nil {
			code, status := "store_failed", 500
			if errors.Is(err, store.ErrInheritedOnly) {
				code, status = err.Error(), 403
			} else if err.Error() == "turn_not_found" {
				code, status = err.Error(), 404
			} else if errors.Is(err, errTurnOff) {
				code, status = "turn_off", 409
			}
			settingsError(w, status, code)
			return
		}
		if !get && st != nil {
			st.add(event{Kind: "turn_memory_changed", Chat: req.ChatID, Turn: req.Turn, Detail: r.URL.Path})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	}
}

// errTurnOff: a turn remake asked for a turn off in the host (disabled /
// OOC), which is never made.
var errTurnOff = errors.New("turn_off")

// turnPosition resolves an explicit immutable local turn ID. Legacy callers
// supplying only turn retain their display-position contract.
func turnPosition(scope []memory.ScopedTurn, id, display int) int {
	if id > 0 {
		for i, t := range scope {
			if t.OwnSource().Turn == id {
				return i
			}
		}
		return -1
	}
	if display > 0 && display <= len(scope) {
		return display - 1
	}
	return -1
}

// remakeTurns makes the given immutable local turn IDs again, as
// /memory/turn/remake does; a turn turned off or out of range is skipped.
// It returns the turns remade.
func remakeTurns(pipe *pipeline.Pipeline, db *store.DB, worker *generate.Worker, chat string, turns []int) ([]int, error) {
	done := []int{}
	if len(turns) == 0 {
		return done, nil
	}
	key := "chat:" + chat
	var err error
	if e := pipe.WithSession(key, func(s *lifecycle.Session) {
		scope := memory.Own(s)
		for _, n := range turns {
			i := turnPosition(scope, n, 0)
			if i < 0 || scope[i].Off {
				continue
			}
			if err = db.RemakeGeneration(scope[i].OwnSource()); err != nil {
				return
			}
			done = append(done, n)
		}
		if len(done) > 0 && worker != nil {
			worker.Notify(key, memory.WithPast(s))
		}
	}); e != nil {
		return nil, e
	}
	return done, err
}

// remakeFailedTurns finds failed, unreadable, or exhausted jobs and remakes
// them under the worker operation lock. Dry runs leave the jobs untouched.
func remakeFailedTurns(pipe *pipeline.Pipeline, db *store.DB, worker *generate.Worker, chat string, dry bool) ([]int, error) {
	failed := []int{}
	var readErr error
	turns := failed
	// the list and the remake run as one chat operation of the worker:
	// a retry the worker saves meanwhile is not undone
	op := func() error {
		if err := pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) {
			for _, t := range memory.Own(s) {
				if t.Off {
					continue
				}
				src := t.Source
				if t.Inherited {
					state, e := db.SourceJobState(src)
					if e != nil {
						readErr = e
						return
					}
					if state == "done" {
						continue // the parent's memory
					}
					src = t.OwnSource()
				}
				state, e := db.SourceJobState(src)
				if e != nil {
					readErr = e
					return
				}
				if state == "failed" || state == "unreadable" {
					failed = append(failed, t.OwnSource().Turn)
				}
			}
		}); err != nil {
			return err
		}
		if readErr != nil {
			return readErr
		}
		turns = failed
		if !dry && len(failed) > 0 {
			var err error
			if turns, err = remakeTurns(pipe, db, worker, chat, failed); err != nil {
				return err
			}
		}
		return nil
	}
	var err error
	if worker != nil {
		err = worker.WithChatOperation(op)
	} else {
		err = op()
	}
	return turns, err
}
