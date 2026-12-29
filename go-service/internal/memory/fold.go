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

// ProtectAmbiguousSiblings handles an awareness update ({ref, hide_from}) of
// a temporary id this answer gives to two or more new memories (M-02): the
// store cannot tell which one it is about, so every sibling keeps its
// concealment (unaware, hide_from) and none is given its open knows. The
// update itself is left with no awareness (a quote stays a re-mention).
// Both memories are kept as written. Fold runs it, and the store runs it
// again on what it saves (an answer saved without Fold); a second run
// changes nothing.
func ProtectAmbiguousSiblings(out *Output) []string {
	all := map[string][]int{}
	for i, m := range out.Memories {
		if m.ID != "" {
			all[m.ID] = append(all[m.ID], i)
		}
	}
	var notes []string
	drop := map[int]bool{}
	for n := range out.Memories {
		m := out.Memories[n]
		list := all[m.Ref]
		if m.ID != "" || len(list) < 2 || len(m.Unaware)+len(m.HideFrom)+len(m.Knows) == 0 {
			continue
		}
		for _, i := range list {
			s := &out.Memories[i]
			s.Unaware = append(append(Who{}, s.Unaware...), m.Unaware...)
			s.HideFrom = append(append(Who{}, s.HideFrom...), m.HideFrom...)
		}
		notes = append(notes, fmt.Sprintf("memories[%d]: awareness update of ambiguous temporary id %s: concealment kept on %d items, knows not copied", n, m.Ref, len(list)))
		out.Memories[n].Awareness = Awareness{}
		if strings.TrimSpace(m.Q) == "" {
			drop[n] = true
		}
	}
	if len(drop) > 0 {
		kept := out.Memories[:0:0]
		for i, m := range out.Memories {
			if !drop[i] {
				kept = append(kept, m)
			}
		}
		out.Memories = kept
	}
	return notes
}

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
		// every item of this answer under an id: a temporary id written twice
		// names both items (M-02), and neither loses a boundary on it
		all := map[string][]int{}
		at := map[string]int{}
		for i, m := range out.Memories {
			if m.ID != "" {
				all[m.ID] = append(all[m.ID], i)
				at[m.ID] = i
			}
		}
		// a name of this answer: its awareness goes on the entity, so a name
		// written as another's alias is protected on that relation as the
		// store keeps it (11-17)
		ents := map[string][]int{}
		for i, e := range out.Entities {
			if e.ID != "" {
				ents[e.ID] = append(ents[e.ID], i)
			}
		}
		protectName := func(id string, a Awareness) bool {
			list, ok := ents[id]
			if !ok {
				return false
			}
			if len(list) > 1 {
				// which name is meant is not known: each keeps the concealment,
				// none is given an open knows (M-02)
				a.Knows = nil
				notes = append(notes, fmt.Sprintf("boundary on ambiguous temporary id %s: concealment kept on %d items, knows not copied", id, len(list)))
			}
			for _, i := range list {
				e := &out.Entities[i]
				e.Knows = append(append(KnowsList{}, e.Knows...), a.Knows...)
				e.Unaware = append(append(Who{}, e.Unaware...), a.Unaware...)
				e.HideFrom = append(append(Who{}, e.HideFrom...), a.HideFrom...)
			}
			return true
		}
		// protectItem gives an item of this answer the awareness
		protectItem := func(i int, a Awareness) {
			m := &out.Memories[i]
			m.Knows = append(append(KnowsList{}, m.Knows...), a.Knows...)
			m.Unaware = append(append(Who{}, m.Unaware...), a.Unaware...)
			m.HideFrom = append(append(Who{}, m.HideFrom...), a.HideFrom...)
		}
		for n, b := range out.Boundaries {
			a := Awareness{Unaware: b.Unaware, HideFrom: b.HideFrom}
			for _, k := range b.Knows {
				// via, extent, part, from and ref stay as written (M-01)
				if k.Q == "" {
					k.Q = b.Q
				}
				a.Knows = append(a.Knows, k)
			}
			if list := all[b.On]; len(list) > 1 {
				// a temporary id written twice (M-02): the boundary may be on
				// either item, so both keep the concealment; an open knows is
				// not copied onto a sibling it may not be about. A secret it
				// says (what) is still a fact of its own with the awareness.
				for _, i := range list {
					protectItem(i, Awareness{Unaware: a.Unaware, HideFrom: a.HideFrom})
				}
				notes = append(notes, fmt.Sprintf("boundaries[%d]: on ambiguous temporary id %s: concealment kept on %d items, knows not copied", n, b.On, len(list)))
				if b.What != "" {
					out.Memories = append(out.Memories, Memory{ID: fmt.Sprintf("bd%d", n+1), Kind: "fact", Mode: IdentityMode,
						About: b.Whose, Body: b.What, Q: b.Q, Awareness: a})
				}
				continue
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
	notes = append(notes, ProtectAmbiguousSiblings(&out)...)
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
			statusChanged := filtered.Status != e.Status
			if !statusChanged && e.How == "" {
				continue
			}
			if !cloned {
				out.Memories[i].Effects = slices.Clone(m.Effects)
				cloned = true
			}
			if statusChanged && !keep {
				filtered.Was = slices.DeleteFunc(slices.Clone(e.Was), func(ref string) bool { return ref == e.About })
			}
			// Only a validated Closed entry can supply closure evidence.
			filtered.How = ""
			// Keep the effect slot for references to later effects.
			out.Memories[i].Effects[j] = filtered
			if statusChanged {
				notes = append(notes, fmt.Sprintf("memories[%d].effects[%d]: ignored %q for standing obligation %s", i, j, e.Status, e.About))
			}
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
				e.How = c.How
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
			// a name this answer introduces as another's alias is that
			// person here too (M-63): its new place replaces the old one
			subjects = newSubjectClassesWith(k, out.Entities)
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
