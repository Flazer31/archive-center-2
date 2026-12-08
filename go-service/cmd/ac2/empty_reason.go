package main

import (
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"
)

// emptyReason says why a request got no record (1.6, REQ-v2 7.4), so the
// HUD tells a normal empty result apart from a failure (a failed delivery
// answers 500 and never comes here). "" when records went.
//
//   - none_selected: there were candidates; none was chosen (a ceiling, a
//     preprocessing mode)
//   - no_history: the chat has no finished turn before this input
//   - all_in_window: every finished turn is in the request already
//   - no_candidates: turns outside the window have memory; none fits the
//     scene
//   - generation_pending: their memory is still to be made
//   - generation_failed: their memory could not be made (yet)
//   - no_stored_memory: they have no memory (never made, turned off)
//   - reason_read_failed: reading the turns' state failed; the delivery
//     itself went as chosen
//
// It reads the turns' latest job state, one query per chat in the scope,
// only for a request that got nothing.
func emptyReason(db *store.DB, scope []memory.ScopedTurn, d store.Delivery) string {
	if len(d.IDs) > 0 {
		return ""
	}
	if d.Candidates > 0 {
		return "none_selected"
	}
	n := len(scope)
	for n > 0 && len(scope[n-1].Source.Responses) == 0 {
		n--
	}
	if n == 0 {
		return "no_history"
	}
	outside := scope[:max(n-d.Window, 0)]
	jobs := map[string]map[int]store.TurnJob{}
	state := func(src memory.Source) (string, error) {
		m, ok := jobs[src.Session]
		if !ok {
			var err error
			if m, err = db.TurnJobs(src.Session); err != nil {
				return "", err
			}
			jobs[src.Session] = m
		}
		return m[src.Turn].State, nil
	}
	done, pending, failed, asked := false, false, false, false
	for _, t := range outside {
		if t.Off {
			continue
		}
		asked = true
		s, err := state(t.Source)
		if err != nil {
			return "reason_read_failed"
		}
		if t.Inherited && s != "done" {
			// a branch's copy the parent has not made: made as the branch's
			if s, err = state(t.OwnSource()); err != nil {
				return "reason_read_failed"
			}
		}
		switch s {
		case "done":
			done = true
		case "failed", "unreadable":
			failed = true
		case "":
		default: // requested, received: on the way
			pending = true
		}
	}
	switch {
	case !asked && len(outside) == 0:
		return "all_in_window"
	case done:
		return "no_candidates"
	case pending:
		return "generation_pending"
	case failed:
		return "generation_failed"
	}
	return "no_stored_memory"
}
