package memory

import (
	"fmt"
	"slices"
	"strings"
)

// IdentityMode is the fact mode of what someone or something is and stays
// (true nature, group, role, an alias and whose it is). A state does not
// replace it (1.3).
const IdentityMode = "정체"

// StateSlot is the slot of a subject's current state (1.3). Only states
// written under it are replaced by the next one; states of other slots
// (every state before 1.3) are left as they are. Since 1.4 a state is
// written per aspect, "지금/위치", "지금/몸", "지금/차림·소지" (1.4: a whole
// state replaced together lost what stayed, L-085's usual clothes).
//
// Since 1.9 only a single-valued state is replaced on its own:
//   - "지금/위치" (where someone is and what they are doing) replaces the
//     subject's earlier "지금/위치" and an earlier whole "지금" state;
//   - a whole "지금" state replaces only an earlier whole "지금" state, never
//     an aspect;
//   - "지금/몸" and "지금/차림·소지" hold several things at once (an injury
//     and an illness, a key and a coat): a new one replaces nothing on its
//     own; the answer names the earlier one that changed under "was".
//
// A state of another scope (a flashback, a plan) replaces nothing on its own.
const StateSlot = "지금"

// PlaceStateSlot is the aspect of where someone is now and what they are
// doing; it holds one value at a time (1.9).
const PlaceStateSlot = StateSlot + "/위치"

// stateSlot tells a current-state slot, whole or one aspect.
func stateSlot(s string) bool {
	return s == StateSlot || strings.HasPrefix(s, StateSlot+"/")
}

// replacesState tells whether a new state under slot replaces, without being
// named, an earlier state of the same subject under old (both state slots).
func replacesState(slot, old string) bool {
	switch slot {
	case StateSlot:
		return old == StateSlot
	case PlaceStateSlot:
		return old == PlaceStateSlot || old == StateSlot
	}
	return false
}

// PlaceSlot is the slot of an identity fact saying where a place is (1.3).
const PlaceSlot = "위치"

// Fold reads the lists of their own (boundaries, closed) into the items the
// store already keeps, and names the earlier current state a new one
// replaces (1.3). Unusable entries are noted and the rest of the answer is
// stored.
//
//   - a boundary on an event of this answer that says the secret (what) is
//     a new identity fact with the awareness, the event recorded at it; when
//     the event is already recorded at another item, that stays and the
//     event keeps the awareness as well;
//   - a boundary on another item of this answer is that item's awareness; on a
//     stored item it is an awareness update of it ({ref}); with no item it is
//     a new identity fact that says the hidden thing, with the awareness;
//   - a closed record is a status effect on the first event of the answer;
//     with no event, an event that says how it ended carries it;
//   - a new single-valued state (replacesState) with no scope replaces the
//     current state with no scope of the same subject in k (was); a state
//     of a scope replaces and is replaced by nothing on its own; a state the
//     answer names under "was" is replaced as named.
func Fold(out Output, k Known) (Output, []string) {
	var notes []string
	// the caller's answer is left as it was read
	out.Memories = append([]Memory(nil), out.Memories...)
	out.Entities = append([]Entity(nil), out.Entities...)
	if len(out.Boundaries) > 0 {
		at := map[string]int{}
		for i, m := range out.Memories {
			if m.ID != "" {
				at[m.ID] = i
			}
		}
		// a name of this answer: its awareness goes on the entity, so a name
		// written as another's alias is protected on that relation as the
		// store keeps it (11-17)
		ent := map[string]int{}
		for i, e := range out.Entities {
			if e.ID != "" {
				ent[e.ID] = i
			}
		}
		protectName := func(id string, a Awareness) bool {
			i, ok := ent[id]
			if !ok {
				return false
			}
			e := &out.Entities[i]
			e.Knows = append(append([]Knows{}, e.Knows...), a.Knows...)
			e.Unaware = append(append(Who{}, e.Unaware...), a.Unaware...)
			e.HideFrom = append(append(Who{}, e.HideFrom...), a.HideFrom...)
			return true
		}
		// protectItem gives an item of this answer the awareness
		protectItem := func(i int, a Awareness) {
			m := &out.Memories[i]
			m.Knows = append(append([]Knows{}, m.Knows...), a.Knows...)
			m.Unaware = append(append(Who{}, m.Unaware...), a.Unaware...)
			m.HideFrom = append(append(Who{}, m.HideFrom...), a.HideFrom...)
		}
		for n, b := range out.Boundaries {
			a := Awareness{Unaware: b.Unaware, HideFrom: b.HideFrom}
			for _, w := range b.Knows {
				a.Knows = append(a.Knows, Knows{Who: w, Q: b.Q})
			}
			i, here := at[b.On]
			switch {
			case b.On != "" && here && b.What != "" && out.Memories[i].Kind == "event" && out.Memories[i].At == "":
				// the secret is the sentence that says it, not the whole event:
				// a fact of its own keeps the awareness, and the event is
				// recorded at it, so its line keeps that protection (11-17)
				id := fmt.Sprintf("bd%d", n+1)
				out.Memories[i].At = id
				out.Memories = append(out.Memories, Memory{ID: id, Kind: "fact", Mode: IdentityMode,
					About: b.Whose, Body: b.What, Q: b.Q, Awareness: a})
			case b.On != "" && here && b.What != "" && out.Memories[i].Kind == "event":
				// the event is already recorded at another item (its own
				// provenance or an earlier secret of it): that stays, the secret
				// is still a fact of its own with its awareness, and the event
				// keeps the awareness too, as it may say the secret (1.11)
				out.Memories = append(out.Memories, Memory{ID: fmt.Sprintf("bd%d", n+1), Kind: "fact", Mode: IdentityMode,
					About: b.Whose, Body: b.What, Q: b.Q, Awareness: a})
				protectItem(i, Awareness{Unaware: a.Unaware, HideFrom: a.HideFrom})
				m := &out.Memories[i]
				m.Knows = slices.DeleteFunc(slices.Clone(m.Knows), func(k Knows) bool {
					return slices.Contains(a.Unaware, k.Who) || slices.Contains(a.HideFrom, k.Who)
				})
			case b.On != "" && here:
				protectItem(i, a)
			case b.On != "":
				// a stored item, a name or an identity relation: an awareness
				// update of it (no quote: not counted as a re-mention)
				if len(a.Knows)+len(a.Unaware)+len(a.HideFrom) == 0 {
					notes = append(notes, fmt.Sprintf("boundaries[%d]: names nobody", n))
					break
				}
				if !protectName(b.On, a) {
					out.Memories = append(out.Memories, Memory{Ref: b.On, Awareness: a})
				}
			case b.What != "":
				out.Memories = append(out.Memories, Memory{ID: fmt.Sprintf("bd%d", n+1), Kind: "fact", Mode: IdentityMode,
					About: b.Whose, Body: b.What, Q: b.Q, Awareness: a})
			default:
				notes = append(notes, fmt.Sprintf("boundaries[%d]: names no item and says nothing", n))
			}
		}
		out.Boundaries = nil
	}
	standing := StandingTargets(k)
	carrier := -1
	for i, m := range out.Memories {
		if m.ID != "" && standingObligation(m) {
			standing[m.ID] = true
		}
		if carrier < 0 && m.ID != "" && m.Kind == "event" {
			carrier = i
		}
	}
	for i, m := range out.Memories {
		if rejectsStandingStatus(standingObligation(m), m.Status) {
			out.Memories[i].Status = ""
			notes = append(notes, fmt.Sprintf("memories[%d]: ignored %q for standing obligation %s", i, m.Status, m.ID))
		}
		cloned := false
		for j, e := range m.Effects {
			filtered, keep := FilterStandingEffect(standing, e)
			if filtered.Status == e.Status {
				continue
			}
			if !cloned {
				out.Memories[i].Effects = slices.Clone(m.Effects)
				cloned = true
			}
			if !keep {
				filtered.Was = slices.DeleteFunc(slices.Clone(e.Was), func(ref string) bool { return ref == e.About })
			}
			// Keep the effect slot for references to later effects.
			out.Memories[i].Effects[j] = filtered
			notes = append(notes, fmt.Sprintf("memories[%d].effects[%d]: ignored %q for standing obligation %s", i, j, e.Status, e.About))
		}
	}
	if len(out.Closed) > 0 {
		for n, c := range out.Closed {
			if c.Ref == "" || c.Status == "" {
				notes = append(notes, fmt.Sprintf("closed[%d]: no record or status", n))
				continue
			}
			if rejectsStandingStatus(standing[c.Ref], c.Status) {
				notes = append(notes, fmt.Sprintf("closed[%d]: ignored %q for standing obligation %s", n, c.Status, c.Ref))
				continue
			}
			e := Effect{About: c.Ref, Status: c.Status}
			if carrier >= 0 {
				out.Memories[carrier].Effects = append(append([]Effect{}, out.Memories[carrier].Effects...), e)
				continue
			}
			body := c.How
			if body == "" {
				body = c.Q
			}
			if body == "" {
				notes = append(notes, fmt.Sprintf("closed[%d]: no event to carry it", n))
				continue
			}
			out.Memories = append(out.Memories, Memory{ID: fmt.Sprintf("cl%d", n+1), Kind: "event", Body: body, Q: c.Q, Effects: []Effect{e}})
			carrier = len(out.Memories) - 1
		}
		out.Closed = nil
	}
	// a fact written under the slot of a current state or of where a place
	// is, with its mode left out (or "위치" written as a mode), reads as
	// that mode (11-17: a shorter thinking left the mode out of 43 facts,
	// and their states were not replaced)
	for i, m := range out.Memories {
		if m.Kind != "fact" {
			continue
		}
		switch {
		case stateSlot(m.Slot) && m.Mode == "":
			out.Memories[i].Mode = "상태"
		case m.Slot == PlaceSlot && (m.Mode == "" || m.Mode == PlaceSlot):
			out.Memories[i].Mode = IdentityMode
		}
	}
	// Replace prior-turn single-valued states (replacesState). Facts emitted
	// together can describe different details of the same aspect; a state
	// the answer names under "was" is replaced as named.
	// A subject is read as its people (1.11): two names of one person (an
	// alias, a disguise, a true name) are one subject, two people never are.
	type state struct{ id, slot string }
	var current map[string][]state // subject -> its current states in k
	var subjects subjectClasses
	for i, m := range out.Memories {
		// a state of a scope (a flashback, a plan) replaces nothing and is
		// replaced by nothing on its own, even by one of the same scope
		if m.Kind != "fact" || m.Mode != "상태" || !stateSlot(m.Slot) || m.About == "" || strings.TrimSpace(m.Scope) != "" {
			continue
		}
		if current == nil {
			current = map[string][]state{}
			subjects = newSubjectClasses(k)
			sup := Superseded(k)
			for _, km := range k.Memories {
				if km.Kind == "fact" && km.Mode == "상태" && stateSlot(km.Slot) && strings.TrimSpace(km.Scope) == "" && !sup[km.ID] && km.About != "" {
					key := subjects.key(km.About)
					current[key] = append(current[key], state{km.ID, km.Slot})
				}
			}
		}
		for _, st := range current[subjects.key(m.About)] {
			if !replacesState(m.Slot, st.slot) {
				continue
			}
			id := st.id
			named := false
			for _, w := range m.Was {
				named = named || w == id
			}
			if !named {
				out.Memories[i].Was = append(append(Refs{}, out.Memories[i].Was...), id)
			}
		}
	}
	return out, notes
}
