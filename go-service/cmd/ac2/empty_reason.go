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
//   - generation_pending: the memory of a turn outside the window is still
//     to be made
//   - generation_failed: none is on the way, and the memory of a turn
//     outside the window could not be made (yet)
//   - no_candidates: the turns outside the window that were asked for have
//     their memory; none fits the scene
//   - no_stored_memory: they have no memory (never made, turned off)
//   - reason_read_failed: reading the turns' state failed; the delivery
//     itself went as chosen
//
// A turn counts by the job of the text it has now: a job of a text it no
// longer has says nothing about it (2.2, M-143). It reads the states only
// for a request that got nothing.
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
	if len(outside) == 0 {
		return "all_in_window"
	}
	var sources []memory.Source
	for _, t := range outside {
		if t.Off {
			continue
		}
		sources = append(sources, t.Source)
		if t.Inherited {
			sources = append(sources, t.OwnSource())
		}
	}
	states, err := db.SourceStates(sources)
	if err != nil {
		return "reason_read_failed"
	}
	done, pending, failed := false, false, false
	note := func(state string) {
		switch state {
		case "done":
			done = true
		case "failed", "unreadable":
			failed = true
		case "":
		default: // requested, received: on the way
			pending = true
		}
	}
	for _, t := range outside {
		if t.Off {
			continue
		}
		state := states[t.Source.Key()]
		if t.Inherited && state != "done" {
			// a branch's copy the parent has not made: made as the branch's
			own := states[t.OwnSource().Key()]
			if own == "done" {
				state = ""
			}
			note(own)
		}
		note(state)
	}
	switch {
	case pending:
		return "generation_pending"
	case failed:
		return "generation_failed"
	case done:
		return "no_candidates"
	}
	return "no_stored_memory"
}
