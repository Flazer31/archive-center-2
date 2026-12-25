package main

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

// The cold start (AC1's session normalize): a chat's earlier turns without
// memories, and those whose calls were used up, are made
// on the backend, in the background.
//
//	POST /memory/backfill {"chat_id", "max_turns" (0 = all), "order":
//	  "oldest" | "recent"} asks for the turns and answers them.
//	GET  /memory/backfill?chat_id= answers the run's progress: each asked
//	  turn made, waiting (or retrying) or failed (its calls used up).
//	POST /memory/backfill/cancel {"chat_id"} drops the turns asked for and
//	  not made yet; a turn being made now finishes, and turns to be made for
//	  another reason (the chat went on past them, the user's own remake) stay.
//	GET  /memory/backfill/preview?chat_id=&max_turns=&order= and
//	POST /memory/backfill/preview (the same fields as a JSON body) answer
//	  what Start would ask now and its estimated input (1.7 라). Strictly
//	  read-only: an "observation" sent with it is ignored (not applied, no
//	  worker notice), and nothing is asked, granted, remade or called; the
//	  chat is read as last observed. resend_text is always false.
//
// The turns of a run are kept in memory; after a restart the turns still
// asked for (stored) are the run.
type coldRun struct {
	turns   []int
	started time.Time
}

// The run's request may carry the plugin's fresh snapshot of the chat with
// its texts ("observation", as a memory request does): it is applied first,
// so a chat the backend has no record of (after a database reset, or never
// observed) is read from the host as it is now.
func backfillHandlers(pipe *pipeline.Pipeline, worker *generate.Worker, db *store.DB, server *observe.Server) (http.HandlerFunc, func()) {
	var mu sync.Mutex
	runs := map[string]*coldRun{}
	return func(w http.ResponseWriter, r *http.Request) {
		cancel := strings.HasSuffix(r.URL.Path, "/cancel")
		preview := strings.HasSuffix(r.URL.Path, "/preview")
		var req struct {
			ChatID      string         `json:"chat_id"`
			MaxTurns    int            `json:"max_turns"`
			Order       string         `json:"order"`
			Observation *observe.Batch `json:"observation"`
		}
		switch {
		case r.Method == http.MethodGet && !cancel:
			q := r.URL.Query()
			req.ChatID = q.Get("chat_id")
			req.MaxTurns, _ = strconv.Atoi(q.Get("max_turns"))
			req.Order = q.Get("order")
		case r.Method == http.MethodPost:
			if r.ContentLength > observe.MaxBodyBytes {
				http.Error(w, "body too large", http.StatusBadRequest)
				return
			}
			body := io.LimitReader(r.Body, observe.MaxBodyBytes+1).(*io.LimitedReader)
			if err := json.NewDecoder(body).Decode(&req); err != nil {
				http.Error(w, "invalid or oversized JSON body", http.StatusBadRequest)
				return
			}
			// A decoded object can end before the request body does.
			if _, err := io.Copy(io.Discard, body); err != nil || body.N == 0 {
				http.Error(w, "body unreadable or too large", http.StatusBadRequest)
				return
			}
		default:
			http.Error(w, "GET or POST", http.StatusMethodNotAllowed)
			return
		}
		if req.ChatID == "" {
			http.Error(w, "chat_id required", http.StatusBadRequest)
			return
		}
		key := "chat:" + req.ChatID
		answer := func(status int, v map[string]any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(v)
		}
		answerBackfill := func(v map[string]any) {
			if obs := server.ObservationState(); obs.Failing {
				v["observation_failing"] = true
				v["observation_failures"] = obs.ConsecutiveFailures
				v["observation_error"] = obs.LastError
				v["observation_packet_too_large"] = obs.PacketTooLarge
			}
			answer(http.StatusOK, v)
		}
		switch {
		case cancel:
			// takes its turn with a start of the chat: a start that came
			// before asks nothing after this answer
			n, err := worker.CancelBackfill(key)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			answer(http.StatusOK, map[string]any{"chat": key, "cancelled": n})
		case preview:
			// 1.7 라: what Start would ask now and its estimated input, read
			// with the cold start's own choice. Strictly read-only (review
			// BLOCK #1·#2): a POST's observation is NOT applied (no write, no
			// worker notice; the chat is read as last observed), and nothing
			// is granted, remade or called (the start stays the user's). Only
			// the chat's scope is copied under the observation lock; the
			// reads and the estimate run after it is released (review note #2).
			scope, err := chatScope(pipe, key)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			plan, err := worker.BackfillPreview(key, scope, req.MaxTurns, req.Order == "recent")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			order := "oldest"
			if req.Order == "recent" {
				order = "recent"
			}
			answerBackfill(map[string]any{"chat": key, "order": order, "max_turns": req.MaxTurns, "preview": plan, "resend_text": false})
		case r.Method == http.MethodPost:
			// before the observation is stored, which can take a while: a
			// cancel answered meanwhile stops this start
			mark := worker.BackfillMark(key)
			if b := req.Observation; server != nil && b != nil && len(b.Events) > 0 {
				if b.Contract != observe.ContractVersion {
					http.Error(w, "observation contract", http.StatusBadRequest)
					return
				}
				_, resend, code, err := server.Apply(*b)
				if err != nil {
					answer(http.StatusInternalServerError, map[string]any{
						"code": code, "message": diagnostics.ErrorSummary(err.Error()),
						"packet_too_large": observe.IsPacketTooLargeError(err.Error()),
					})
					return
				}
				if resend {
					answerBackfill(map[string]any{"chat": key, "turns": []int{}, "resend_text": true})
					return
				}
			}
			var asked []int
			var berr error
			offTurns := 0
			// under the observation lock: the request reads the chat as last
			// observed, and its notice cannot replace a newer one
			err := pipe.WithSession(key, func(s *lifecycle.Session) {
				scope := memory.WithPast(s)
				offTurns = countOwnOffTurns(scope)
				asked, berr = worker.BackfillSince(key, scope, req.MaxTurns, req.Order == "recent", mark)
			})
			if err == nil {
				err = berr
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if len(asked) > 0 {
				mu.Lock()
				runs[key] = &coldRun{turns: asked, started: time.Now()}
				mu.Unlock()
			}
			answerBackfill(map[string]any{"chat": key, "turns": asked, "resend_text": false, "off_turns": offTurns})
		default:
			mu.Lock()
			run := runs[key]
			mu.Unlock()
			v, err := coldProgress(pipe, db, worker, key, run)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			answer(http.StatusOK, v)
		}
	}, func() { mu.Lock(); runs = map[string]*coldRun{}; mu.Unlock() }

}

// countOwnOffTurns counts the chat's own turns turned off in the host
// (disabled / OOC): the cold start never makes them, and says so.
func countOwnOffTurns(scope []memory.ScopedTurn) int {
	n := 0
	for _, t := range scope {
		if t.Off && !t.Inherited {
			n++
		}
	}
	return n
}

// chatScope copies a chat's read scope as last observed, to be read after
// the observation lock is released.
func chatScope(pipe *pipeline.Pipeline, key string) ([]memory.ScopedTurn, error) {
	var scope []memory.ScopedTurn
	err := pipe.WithSession(key, func(s *lifecycle.Session) {
		scope = memory.WithPast(s)
		for i := range scope {
			scope[i].Source.Dates = maps.Clone(scope[i].Source.Dates)
		}
	})
	return scope, err
}

// coldProgress counts a run's turns by how each stands now, judged as the
// worker and the preview judge it (generate.TurnStates: by the text the turn
// has now): made, failed with its calls used up, still to be made (asked, or
// failed and retrying; "making" is how many of them are being made now), or
// not made any more (cancelled, or no longer the chat's). A turn turned off
// or not readable now ("not_eligible") is left out of the total.
func coldProgress(pipe *pipeline.Pipeline, db *store.DB, worker *generate.Worker, key string, run *coldRun) (map[string]any, error) {
	grants, err := db.Grants(key)
	if err != nil {
		return nil, err
	}
	var turns []int
	var started any
	if run != nil {
		turns, started = run.turns, run.started.UTC().Format(time.RFC3339)
	} else {
		for t := range grants {
			turns = append(turns, t)
		}
		sort.Ints(turns)
	}
	var states map[int]generate.TurnStatus
	if len(turns) > 0 {
		scope, err := chatScope(pipe, key)
		if err != nil {
			return nil, err
		}
		if states, err = worker.TurnStates(key, scope); err != nil {
			return nil, err
		}
	}
	n := countRun(turns, states)
	cs := worker.Chat(key)
	// waiting after a failed call (bug report 11-12: shown as running while
	// nothing ran): the panel tells it apart, with the next call's time
	var retryAt any
	if cs.RetryWaiting && !cs.RetryAt.IsZero() {
		retryAt = cs.RetryAt.UTC().Format(time.RFC3339)
	}
	return map[string]any{"chat": key, "total": n.total(), "done": n.done, "failed": n.failed, "waiting": n.waiting, "making": n.making, "cancelled": n.cancelled, "not_eligible": n.notEligible,
		"asked": len(grants), "running": cs.Running || cs.Waiting, "retry_waiting": cs.RetryWaiting, "retry_at": retryAt, "started_at": started, "failures": n.failures}, nil
}

// runCounts is how the turns of a run stand. making is part of waiting; a
// turn turned off or not readable now is counted by itself and is no part of
// the total, as the choice of turns leaves it out.
type runCounts struct {
	done, failed, waiting, making, cancelled, notEligible int
	failures                                              []map[string]any
}

func (n runCounts) total() int { return n.done + n.failed + n.waiting + n.cancelled }

func countRun(turns []int, states map[int]generate.TurnStatus) runCounts {
	n := runCounts{failures: []map[string]any{}}
	for _, t := range turns {
		switch st := states[t]; st.State {
		case generate.TurnDone:
			n.done++
		case generate.TurnGivenUp:
			n.failed++
			n.failures = append(n.failures, map[string]any{"turn": t, "error": st.Reason})
		case generate.TurnRunning:
			n.making++
			n.waiting++ // not made yet
		case generate.TurnWaiting:
			n.waiting++ // asked, or failed and called again
		case generate.TurnNotEligible:
			n.notEligible++ // off or not readable, not cancelled
		default:
			n.cancelled++ // dropped by a cancel before it was made, or gone
		}
	}
	return n
}
