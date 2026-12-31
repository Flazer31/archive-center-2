package store

import (
	"cmp"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

// What a delivery says about change (2.3), read from the memory already in
// hand: no stored text, vector, table or model call is involved.
//
//   - a state an event set and a later turn set again is written as the state
//     of then ("그때 위치"), in the same length, before selection;
//   - the change ledger, the closing effects, the causes and who was absent
//     are written last, in the room the records, names, labels and earlier
//     values left in their own lane. They never move or drop a record, but for
//     the few ledger lines the scene asks for (heldLines), which trailing
//     records give up room for.
//
// Whatever joins the text of two records needs both unprotected, or under
// exactly the same protection.

// sameAudience reports two texts that may stand on one line: neither is
// protected, or both carry exactly the same protection.
func sameAudience(a, b []memory.KnownAwareness) bool {
	return len(a) == 0 && len(b) == 0 || sameBoundary(a, b)
}

// lineAudience is what a delivered line, or a record's text, is kept from.
func lineAudience(rows []memory.KnownAwareness) []memory.KnownAwareness {
	return distinctAwareness(slices.DeleteFunc(slices.Clone(rows), func(a memory.KnownAwareness) bool { return !isAwarenessBoundary(a) }))
}

func coversBoundaries(carried, needed []memory.KnownAwareness) bool {
	for i := range needed {
		if !slices.ContainsFunc(carried, func(a memory.KnownAwareness) bool {
			return sameBoundary([]memory.KnownAwareness{a}, needed[i:i+1])
		}) {
			return false
		}
	}
	return true
}

type nameProtector func(*memory.KnownMemory, []memory.KnownAwareness) []memory.KnownAwareness

// Rebuild the delivery indexes until no concealed relation can affect them.
// Keep all awareness rows and names so removed relations can still be rendered
// under their own protection.
func deliveryAwarenessBook(k memory.Known, names map[string]string, basisText func(string) string) (*AwarenessBook, nameProtector, map[string]map[string]bool, map[string]map[string]bool) {
	filtered := k
	fullBook := NewAwarenessBook(k)
	book := fullBook
	allOtherWas, allInvalidDirectWas := fullBook.otherWas, fullBook.invalidDirectWas
	for {
		protect := protectedNameLookup(k, book, names, basisText)
		protection := func(m *memory.KnownMemory) RecordProtection {
			p, _ := recordProtectionWithNames(m, book, protect, AwarenessPlacement{})
			return p
		}
		concealed := func(rel memory.KnownRelation) bool {
			p := book.relationProtection(rel, protection)
			return p.Protected() || p.Retained
		}
		first := slices.IndexFunc(filtered.Relations, concealed)
		if first < 0 {
			return book, protect, allOtherWas, allInvalidDirectWas
		}
		public := make([]memory.KnownRelation, first, len(filtered.Relations)-1)
		copy(public, filtered.Relations[:first])
		for _, rel := range filtered.Relations[first+1:] {
			if !concealed(rel) {
				public = append(public, rel)
			}
		}
		filtered.Relations = public
		book = NewAwarenessBook(filtered)
		book.full = fullBook
		// An edge can carry protection if either relation set accepts it.
		for src, targets := range book.otherWas {
			for dst := range targets {
				if !allOtherWas[src][dst] {
					delete(targets, dst)
				}
			}
			if len(targets) == 0 {
				delete(book.otherWas, src)
			}
		}
	}
}

// A protected name carries its own boundaries when spelled out or cited.
func protectedNameLookup(k memory.Known, book *AwarenessBook, names map[string]string, basisText func(string) string) nameProtector {
	type protectedName struct {
		id, name, collapsed string
		boundaries          []memory.KnownAwareness
	}
	var protected []protectedName
	for _, n := range k.Names {
		p, _ := book.deliveryRecordProtection(n.ID, AwarenessPlacement{})
		if p.Protected() && n.Name != "" {
			protected = append(protected, protectedName{n.ID, n.Name, strings.Join(strings.Fields(n.Name), " "), p.Unresolved})
		}
	}
	if len(protected) == 0 {
		return nil
	}
	match := func(m *memory.KnownMemory, awareness []memory.KnownAwareness, quote string) []memory.KnownAwareness {
		text := []string{memory.DocText(*m, names), m.Setting, m.Time, m.Scope, m.Terms, m.Outcome,
			m.Expressed, m.Differs, m.Q, m.Slot, m.Mode, m.Aspect, m.Status}
		text = append(text, m.Changed...)
		text = append(text, m.Unlike...)
		refs := memory.NameRefs(m.Memory)
		if m.Basis != nil {
			text = append(text, m.Basis.Via, m.Basis.From, m.Basis.Confidence)
			for _, part := range memory.SourceParts(m.Basis.From) {
				refs = append(refs, memory.PersistentCase(part))
				text = append(text, memory.ReferenceName(names, part))
			}
			text = append(text, quote)
		}
		if m.Affect != nil {
			text = append(text, m.Affect.Intensity, m.Affect.Persistence)
		}
		// DocText and ltm_index omit Delta. effectNotes checks each delta,
		// and ledgerSource.entry checks the raw values it renders.
		for _, e := range m.Effects {
			text = append(text, e.Slot, e.Before, e.Value, e.Status, e.How)
		}
		for _, a := range awareness {
			refs = append(refs, a.Who, a.From, memory.PersistentCase(a.Who), memory.PersistentCase(a.From))
			text = append(text, a.Part, a.Via, a.Extent, a.Who, a.From, a.Q,
				memory.ReferenceName(names, a.Who), memory.ReferenceName(names, a.From))
			if a.Target != "" && a.Target != m.ID && basisText != nil {
				text = append(text, basisText(a.Target))
			}
		}
		fields := strings.Join(text, "\n")
		collapsed := strings.Join(strings.Fields(fields), " ")
		var rows []memory.KnownAwareness
		for _, n := range protected {
			if slices.Contains(refs, n.id) || mentions(fields, n.name) || mentions(collapsed, n.collapsed) {
				rows = append(rows, n.boundaries...)
			}
		}
		return rows
	}

	return func(m *memory.KnownMemory, awareness []memory.KnownAwareness) []memory.KnownAwareness {
		var rows []memory.KnownAwareness
		var seenRows map[memory.KnownAwareness]bool
		add := func(found []memory.KnownAwareness) {
			if len(found) > 0 && seenRows == nil {
				seenRows = make(map[memory.KnownAwareness]bool)
			}
			for _, a := range found {
				if !seenRows[a] {
					seenRows[a] = true
					rows = append(rows, a)
				}
			}
		}
		var seen map[string]bool
		for {
			var quote string
			if m.Basis != nil && m.Basis.Ref != "" && basisText != nil {
				quote = basisText(m.Basis.Ref)
			}
			add(match(m, awareness, quote))
			if quote == "" {
				break
			}
			srcID, _, _ := strings.Cut(m.Basis.Ref, ".")
			src := book.byID[srcID]
			if src == nil || src.ID == m.ID || seen[src.ID] {
				break
			}
			if seen == nil {
				seen = map[string]bool{m.ID: true}
			}
			seen[src.ID] = true
			_, line := book.deliveryRecordProtection(src.ID, AwarenessPlacement{})
			m, awareness = src, line.rows
		}
		var empty memory.KnownMemory
		for start := 0; start < len(rows); {
			end := len(rows)
			add(match(&empty, rows[start:end], ""))
			start = end
		}
		return rows
	}
}

func (find nameProtector) boundaries(m *memory.KnownMemory, rows []memory.KnownAwareness) []memory.KnownAwareness {
	if find == nil {
		return nil
	}
	return find(m, rows)
}

func recordProtectionWithNames(m *memory.KnownMemory, book *AwarenessBook, names nameProtector, placement AwarenessPlacement) (RecordProtection, recordAwareness) {
	evaluator := AwarenessEvaluator{book: book, nameProtection: names}
	return evaluator.evaluate(m, placement)
}

// conflictingKnowledge also checks the full book's aliases and protection
// when delivery uses filtered relations. boundaryRows are the original rows.
func (b *AwarenessBook) conflictingKnowledge(id string, placement AwarenessPlacement, unresolved, boundaryRows []memory.KnownAwareness) func(memory.KnownAwareness) bool {
	return func(a memory.KnownAwareness) bool {
		if a.Kind != "knows" || b.secret[a.Target] || slices.Contains(b.refs(id), a.Target) ||
			b.full != nil && (b.full.secret[a.Target] || slices.Contains(b.full.refs(id), a.Target)) {
			return false
		}
		if !slices.ContainsFunc(unresolved, func(boundary memory.KnownAwareness) bool {
			return b.whoKey(a.Who) == b.whoKey(boundary.Who) ||
				b.full != nil && b.full.whoKey(a.Who) == b.full.whoKey(boundary.Who)
		}) {
			return false
		}
		if slices.ContainsFunc(boundaryRows, func(row memory.KnownAwareness) bool {
			return row.Target == a.Target && isAwarenessBoundary(row)
		}) {
			return false
		}
		base, _, _ := strings.Cut(id, ".")
		if m := b.byID[base]; !placement.OmitBasis && m != nil && m.Basis != nil {
			ref := m.Basis.Ref
			source, _, _ := strings.Cut(ref, ".")
			refs := b.carried[ref]
			if len(refs) == 0 {
				refs = b.refs(source)
			}
			if quoted := b.byID[source]; quoted != nil && quoted.Body != "" && slices.Contains(refs, a.Target) {
				if _, secret := b.basisSource(ref, m.Turn, awarenessPath{base: true}); secret {
					return false
				}
				if b.full != nil {
					_, secret := b.full.basisSource(ref, m.Turn, awarenessPath{base: true})
					return !secret
				}
			}
		}
		return true
	}
}

// Resolve each book's boundaries with its own identity and knowledge indexes
// before merging them. Knowledge in one book cannot undo protection in the other.
func (b *AwarenessBook) deliveryRecordProtection(id string, placement AwarenessPlacement) (RecordProtection, recordAwareness) {
	line := b.resolveRecordAwareness(id, placement)
	p := b.recordProtection(id, placement, line)
	if b.full != nil {
		fullLine := b.full.resolveRecordAwareness(id, placement)
		fullP := b.full.recordProtection(id, placement, fullLine)
		p.SecretLane = p.SecretLane || fullP.SecretLane
		p.Retained = p.Retained || fullP.Retained
		p.Inherited = p.Retained && !p.SecretLane
		p.Unresolved = distinctAwareness(append(p.Unresolved, fullP.Unresolved...))
		rows := slices.Concat(line.rows, fullLine.rows)
		conflicts := b.conflictingKnowledge(id, placement, p.Unresolved, rows)
		line.beforeWas = distinctAwareness(slices.DeleteFunc(slices.Concat(line.beforeWas, fullLine.beforeWas), conflicts))
		line.rows = slices.DeleteFunc(slices.Clone(line.rows), conflicts)
		for _, a := range fullLine.rows {
			if !slices.Contains(line.rows, a) && !conflicts(a) {
				line.rows = append(line.rows, a)
			}
		}
		line.shownSecret = line.shownSecret || fullLine.shownSecret
		line.secretLane = line.secretLane || fullLine.secretLane
		line.secretBeforeWas = line.secretBeforeWas || fullLine.secretBeforeWas
	}
	return p, line
}

func (b *AwarenessBook) formerlyProtectionUnion(id string) ([]memory.KnownAwareness, bool) {
	rows, protected := b.formerlyProtection(id)
	if b.full != nil {
		fullRows, fullProtected := b.full.formerlyProtection(id)
		rows = append(rows, fullRows...)
		protected = protected || fullProtected
	}
	return rows, protected
}

func deliveryBasisBodies(k memory.Known, standing map[string]bool, holds map[string]string) map[string]string {
	bodies := map[string]string{}
	for _, m := range k.Memories {
		if holds[m.ID] == HoldMute || m.InvalidKind {
			continue
		}
		bodies[m.ID] = m.Body
		for i, e := range m.Effects {
			if e, keep := memory.FilterStandingEffect(standing, e); keep {
				bodies[m.EffectRef(i)] = deliveryEffectBasis(m.Body, e)
			}
		}
	}
	return bodies
}

func deliveryEffectBasis(body string, e memory.Effect) string {
	value := strings.TrimSpace(strings.TrimSpace(e.Slot+": "+e.Before+" -> "+e.Value) + " " + e.Status)
	return body + " [" + value + "]"
}

// pastSlots are the current-state slots as a line writes them once a later
// turn set the state again.
var pastSlots = map[string]string{
	"지금": "그때", "지금/위치": "그때 위치", "지금/상태": "그때 상태",
	"now": "then", "now/location": "then/location", "now/state": "then/state",
}

// replacedValues is what later records replaced, as one audience may read it:
// the replaced records and effects, and the events a fact or view named by was
// (memory.Superseded, memory.KeptEvents).
type replacedValues struct {
	sup, kept        map[string]bool
	partly           map[string][]string
	invalidWas       map[string]map[string]bool
	invalidDirectWas map[string]map[string]bool
}

// secretUpdate is a protected record that may replace an earlier value.
type secretUpdate struct {
	id     string
	hidden []string // the people it is kept from
}

// audienceReplaced gives each line the replaced values it may show (2.3 RC2).
// On a line that is not kept from everybody the secret is kept from, a value
// only a secret record replaced is written as if that record did not exist: a
// past label there would tell that something changed.
type audienceReplaced struct {
	k                   memory.Known
	all                 replacedValues // every record read
	public              memory.Known
	publicValues        replacedValues
	publicClosed        map[string]memory.StatusEffect
	publicProjection    memory.KnownProjection
	hasPublicProjection bool
	protected           map[string]bool
	hidden              map[string][]string // the audience of each protected memory
	secrets             []secretUpdate
	sets                map[string]replacedValues // by the secret updates left out
}

func relationProtectionRecord(rel memory.KnownRelation) *memory.KnownMemory {
	return &memory.KnownMemory{ID: rel.ID, Memory: memory.Memory{
		To: memory.Who{rel.Name, rel.SameAs}, Body: rel.How, Q: rel.Q,
	}}
}

func (b *AwarenessBook) relationProtection(rel memory.KnownRelation, protection func(*memory.KnownMemory) RecordProtection) RecordProtection {
	p := protection(relationProtectionRecord(rel))
	for _, id := range append(memory.SplitAbout(rel.Name), memory.SplitAbout(rel.SameAs)...) {
		endpoint, _ := b.deliveryRecordProtection(id, AwarenessPlacement{})
		p.Retained = p.Retained || endpoint.Retained || endpoint.Protected()
		p.Unresolved = append(p.Unresolved, endpoint.Unresolved...)
	}
	return p
}

// supersededForAudience prepares the check. protection is a record's as
// delivery classifies its own line.
func supersededForAudience(k memory.Known, all replacedValues, book *AwarenessBook, protection func(*memory.KnownMemory) RecordProtection) *audienceReplaced {
	r := &audienceReplaced{k: k, all: all, sets: map[string]replacedValues{}, protected: map[string]bool{}}
	anyProtected := false
	hidden := func(p RecordProtection) []string {
		var who []string
		for _, a := range p.Unresolved {
			who = append(who, book.whoKey(a.Who))
		}
		return who
	}
	for i := range k.Memories {
		m := &k.Memories[i]
		p := protection(m)
		r.protected[m.ID] = p.Protected() || p.Retained
		anyProtected = anyProtected || r.protected[m.ID]
		if !r.protected[m.ID] {
			continue
		}
		if r.hidden == nil {
			r.hidden = map[string][]string{}
		}
		who := hidden(p)
		r.hidden[m.ID] = who
		if slices.Contains(who, "") {
			r.hidden[m.ID] = slices.DeleteFunc(slices.Clone(who), func(key string) bool { return key == "" })
		}
		_, single := memory.SingleValueSlot(m.Slot)
		if !(len(m.Was) > 0 || m.Kind == "fact" && single || slices.ContainsFunc(m.Effects, func(e memory.Effect) bool {
			_, single := memory.SingleValueSlot(e.Slot)
			return len(e.Was) > 0 || single && e.Value != ""
		})) {
			continue // it replaces nothing
		}
		r.secrets = append(r.secrets, secretUpdate{id: m.ID, hidden: who})
	}
	for _, rel := range k.Relations {
		p := book.relationProtection(rel, protection)
		r.protected[rel.ID] = p.Protected() || p.Retained
		anyProtected = anyProtected || r.protected[rel.ID]
		if r.protected[rel.ID] {
			r.secrets = append(r.secrets, secretUpdate{id: rel.ID, hidden: hidden(p)})
		}
	}
	for _, link := range k.Links {
		p := protection(&memory.KnownMemory{ID: link.ID, Memory: memory.Memory{To: memory.Who{link.From, link.To}}})
		r.protected[link.ID] = p.Protected() || p.Retained
		anyProtected = anyProtected || r.protected[link.ID]
	}
	r.public = k
	if !anyProtected {
		r.publicValues, r.publicClosed = all, book.closed
		return r
	}
	r.public.Memories = slices.DeleteFunc(slices.Clone(k.Memories), func(m memory.KnownMemory) bool { return r.protected[m.ID] })
	r.public.Relations = slices.DeleteFunc(slices.Clone(k.Relations), func(rel memory.KnownRelation) bool { return r.protected[rel.ID] })
	r.public.Links = slices.DeleteFunc(slices.Clone(k.Links), func(link memory.KnownLink) bool { return r.protected[link.ID] })
	if len(k.Scenes) > 0 {
		// Read marks in the same story order as memory.openScene. A segment
		// is identified by its starting mark's story index plus one.
		marks := make([]int, len(k.Scenes))
		for i := range marks {
			marks[i] = i
		}
		slices.SortStableFunc(marks, func(a, b int) int { return cmp.Compare(k.Scenes[a].Turn, k.Scenes[b].Turn) })
		markSeg := make([]int, len(marks)) // indexed in original order
		active := make([]int, len(marks))  // after each mark in story order
		segments := map[string][]int{}
		activeSeg := 0
		for i, idx := range marks {
			sc := k.Scenes[idx]
			if sc.Change == "open" || sc.Change == "continue" && activeSeg == 0 {
				activeSeg = i + 1
				segments[sc.ID] = append(segments[sc.ID], activeSeg)
			}
			if starts := segments[sc.ID]; len(starts) > 0 {
				markSeg[idx] = starts[len(starts)-1]
			}
			if sc.Change == "close" && markSeg[idx] == activeSeg {
				activeSeg = 0
			}
			active[i] = activeSeg
		}
		hasProtectedSeg, hasPublicSeg := make([]bool, len(marks)+1), make([]bool, len(marks)+1)
		for _, m := range k.Memories {
			seg := 0
			if m.Scene == "" {
				if i := sort.Search(len(marks), func(i int) bool { return k.Scenes[marks[i]].Turn > m.Turn }); i > 0 {
					seg = active[i-1]
				}
			} else if starts := segments[m.Scene]; len(starts) > 0 {
				i := sort.Search(len(starts), func(i int) bool { return k.Scenes[marks[starts[i]-1]].Turn > m.Turn })
				seg = starts[max(0, i-1)]
			}
			if seg == 0 {
				continue
			}
			if r.protected[m.ID] {
				hasProtectedSeg[seg] = true
			} else {
				hasPublicSeg[seg] = true
			}
		}
		r.public.Scenes = make([]memory.KnownScene, 0, len(k.Scenes))
		for i, sc := range k.Scenes {
			if seg := markSeg[i]; !hasProtectedSeg[seg] || hasPublicSeg[seg] {
				r.public.Scenes = append(r.public.Scenes, sc)
			}
		}
	}
	r.publicClosed = memory.StatusEffects(r.public)
	r.publicProjection = memory.ProjectKnown(r.public, r.publicClosed)
	r.hasPublicProjection = true
	invalidWas, invalidDirectWas := all.invalidWas, all.invalidDirectWas
	if len(k.Relations) != len(r.public.Relations) || len(k.Memories) != len(r.public.Memories) {
		invalidWas, invalidDirectWas = memory.InvalidWasEdges(r.public)
	}
	r.publicValues = replacedValues{r.publicProjection.Superseded, memory.KeptEvents(r.public), r.publicProjection.PartlyChanged, invalidWas, invalidDirectWas}
	return r
}

// line gives what a line kept from hidden (whoKeys) shows as replaced. secret
// says the line itself is shown as protected: a line that is not is public and
// reads no secret update at all; one that is reads those kept from nobody the
// line is not already kept from.
func (r *audienceReplaced) line(hidden []string, secret bool) replacedValues {
	if !secret {
		return r.publicValues
	}
	left := map[string]bool{}
	var key strings.Builder
	for _, s := range r.secrets {
		if slices.ContainsFunc(s.hidden, func(who string) bool { return !slices.Contains(hidden, who) }) {
			left[s.id] = true
			key.WriteString(s.id + " ")
		}
	}
	if len(left) == 0 {
		return r.all
	}
	if set, ok := r.sets[key.String()]; ok {
		return set
	}
	k := r.k
	k.Memories = make([]memory.KnownMemory, 0, len(r.k.Memories))
	for _, m := range r.k.Memories {
		if !left[m.ID] {
			k.Memories = append(k.Memories, m)
		}
	}
	k.Relations = slices.DeleteFunc(slices.Clone(k.Relations), func(rel memory.KnownRelation) bool { return left[rel.ID] })
	projection := memory.ProjectKnown(k, nil)
	invalidWas, invalidDirectWas := memory.InvalidWasEdges(k)
	set := replacedValues{projection.Superseded, memory.KeptEvents(k), projection.PartlyChanged, invalidWas, invalidDirectWas}
	r.sets[key.String()] = set
	return set
}

// whole uses the public projection for public records and keeps replacements
// from both the full projection and the record's own audience for protected records.
func (r *audienceReplaced) whole() map[string]bool {
	public := r.line(nil, false).sup
	var out map[string]bool
	for i := range r.k.Memories {
		m := &r.k.Memories[i]
		protected := r.protected[m.ID]
		visible := public
		if protected {
			if r.all.sup[m.ID] {
				continue
			}
			visible = r.line(r.hidden[m.ID], true).sup
		}
		if r.all.sup[m.ID] == visible[m.ID] {
			continue
		}
		if out == nil {
			out = maps.Clone(r.all.sup)
		}
		if visible[m.ID] {
			out[m.ID] = true
			if protected {
				for j := range m.Effects {
					if ref := m.EffectRef(j); visible[ref] {
						out[ref] = true
					}
				}
			}
		} else {
			delete(out, m.ID)
			for j := range m.Effects {
				if ref := m.EffectRef(j); !visible[ref] {
					delete(out, ref)
				}
			}
		}
	}
	if out == nil {
		return r.all.sup
	}
	return out
}

// general also reads whether an event's value still holds as a public line does.
func (r *audienceReplaced) general(whole map[string]bool) map[string]bool {
	if len(r.secrets) == 0 {
		return whole
	}
	public, out := r.line(nil, false).sup, maps.Clone(whole)
	for i := range r.k.Memories {
		m := &r.k.Memories[i]
		if m.Kind != "event" || out[m.ID] {
			continue
		}
		for j := range m.Effects {
			if ref := m.EffectRef(j); public[ref] {
				out[ref] = true
			} else {
				delete(out, ref)
			}
		}
	}
	return out
}

// pastStates relabels the replaced state values of an event's delivery copy.
func pastStates(m memory.KnownMemory, sup map[string]bool) memory.KnownMemory {
	if m.Kind != "event" {
		return m
	}
	cloned := false
	for i := range m.Effects {
		past, ok := pastSlots[strings.TrimSpace(m.Effects[i].Slot)]
		if !ok || !sup[m.EffectRef(i)] {
			continue
		}
		if !cloned {
			m.Effects, cloned = slices.Clone(m.Effects), true
		}
		m.Effects[i].Slot = past
	}
	return m
}

// inheritPins gives a pinned record's pin to the record that replaced it
// (2.3): the user pinned the thing, not the wording of one turn. The chain is
// followed only between records of one audience, and a mute on the way ends it.
func inheritPins(k memory.Known, place map[int64]int, cut int, sup map[string]bool, holds map[string]string, book *AwarenessBook, names nameProtector, replaced *audienceReplaced) {
	audience := func(m *memory.KnownMemory) RecordProtection {
		p, _ := recordProtectionWithNames(m, book, names, AwarenessPlacement{})
		return p
	}
	isSup := func(m *memory.KnownMemory, p RecordProtection) bool {
		if replaced == nil {
			return sup[m.ID]
		}
		return replaced.line(book.Hidden(p), p.Retained).sup[m.ID]
	}
	var pins []string
	for id, h := range holds {
		if m := book.byID[id]; h == HoldPin && m != nil && isSup(m, audience(m)) {
			pins = append(pins, id)
		}
	}
	if len(pins) == 0 {
		return
	}
	sort.Strings(pins)
	by := map[string][]*memory.KnownMemory{}
	for i := range k.Memories {
		m := &k.Memories[i]
		if m.InvalidKind {
			continue
		}
		for _, w := range memoryWasIDs(m) {
			if w != "" && w != m.ID {
				by[w] = append(by[w], m)
			}
		}
	}
	for _, id := range pins {
		at, passed := book.byID[id], map[string]bool{}
		for at != nil && !passed[at.ID] {
			from := audience(at)
			if !isSup(at, from) {
				break
			}
			passed[at.ID] = true
			var next *memory.KnownMemory
			for _, successor := range by[at.ID] {
				if successor.Turn < at.Turn {
					continue
				}
				to := audience(successor)
				if from.Retained != to.Retained || !sameAudience(from.Unresolved, to.Unresolved) {
					continue
				}
				invalidWas := book.otherWas
				if replaced != nil {
					invalidWas = replaced.line(book.Hidden(to), to.Retained).invalidWas
				}
				if invalidWas[successor.ID][at.ID] {
					continue
				}
				if next == nil || successor.Turn >= next.Turn {
					next = successor
				}
			}
			if next != nil && holds[next.ID] == HoldMute {
				break
			}
			at = next
		}
		if at == nil || holds[at.ID] != "" || isSup(at, audience(at)) {
			continue
		}
		if p, ok := place[at.Job]; ok && p < cut {
			holds[at.ID] = HoldPin
		}
	}
}

// deicticRunes is the longest input read as pointing at the turn before it
// ("그거 어떻게 됐어?").
const deicticRunes = 20

// blendedQuery is the direction between the input and the preceding turn, for
// a request that asks for it with a short input. Anything else is ranked by
// the input alone.
func blendedQuery(req DeliveryRequest) []float32 {
	if !req.BlendRecent || utf8.RuneCountInString(strings.TrimSpace(req.Input)) > deicticRunes ||
		len(req.Query) == 0 || len(req.Query) != len(req.RecentQuery) {
		return req.Query
	}
	norm := func(v []float32) float64 {
		var sum float64
		for _, x := range v {
			sum += float64(x) * float64(x)
		}
		return math.Sqrt(sum)
	}
	usable := func(n float64) bool { return n > 0 && !math.IsNaN(n) && !math.IsInf(n, 0) }
	a, b := norm(req.Query), norm(req.RecentQuery)
	if !usable(a) || !usable(b) {
		return req.Query
	}
	out := make([]float32, len(req.Query))
	for i := range out {
		out[i] = float32(float64(req.Query[i])/a + float64(req.RecentQuery[i])/b)
	}
	if !usable(norm(out)) {
		return req.Query
	}
	return out
}

// ledgerChange is one stored value of a subject's slot.
type ledgerChange struct {
	m                    *memory.KnownMemory
	ref                  string
	pos                  int  // its turn's place in the read scope
	fact                 bool // stated by a fact, not set by an event
	replaced             bool
	protection           RecordProtection
	before, value, delta string
	was                  memory.Refs
	how, status          string
}

func (c ledgerChange) canSummarize() bool {
	return c.m.Scope == "" && c.m.Terms == "" &&
		(c.fact || !carriesCondition(c.m.Body, c.how, c.status)) &&
		!slices.ContainsFunc([]string{c.before, c.value, c.delta}, func(text string) bool {
			return text != "" && clipRunes(text) == ""
		})
}

func (c ledgerChange) follows(prior ledgerChange) bool {
	return !slices.ContainsFunc(c.was, func(ref string) bool {
		ref = canonicalRecordID(ref)
		return ref != prior.ref && ref != prior.m.ID
	})
}

// A non-numeric bridge may repeat independently shown changes when an
// additional, unresolved reference names no readable predecessor. An explicit
// competing predecessor rules out the bridge.
func (c ledgerChange) followsOrdinary(prior ledgerChange, book *AwarenessBook) bool {
	if c.follows(prior) {
		return true
	}
	matched := false
	for _, ref := range c.was {
		ref = canonicalRecordID(ref)
		if ref == prior.ref || ref == prior.m.ID {
			matched = true
		} else if base, _, _ := strings.Cut(ref, "."); book.byID[base] != nil || len(book.retiredLinks[base])+len(book.retiredBases[base]) > 0 {
			return false
		}
	}
	return matched
}

// shown is what the change says of the value: the value and how much it
// changed, or only how much.
func (c ledgerChange) shown() string {
	value, delta := clipRunes(c.value), clipRunes(c.delta)
	switch {
	case value == "":
		return delta
	case delta == "":
		return value
	}
	return value + " (" + delta + ")"
}

// ledgerEntry is one line of the change ledger.
type ledgerEntry struct {
	// the records of the latest change and of the value before it
	latest, base string
	priorID      string // the earlier record whose value appears on a non-bridge line
	// bridge: the latest change is in the turns the request holds, and the
	// value it started from is not
	bridge bool
	// A delivered base can still leave a verified result unsaid.
	missingResult bool
	pastEffects   []string
	bridgeRecords []string
	// mentioned: the input or the latest shown turn names the slot
	mentioned bool
	// text is the line in Korean and in English; said the stored words in it,
	// for the language check
	text   [2]string
	said   string
	secret bool
	aware  []memory.KnownAwareness
}

func (e ledgerEntry) line(english bool, names map[string]string) string {
	text := e.text[0]
	if english {
		text = e.text[1]
	}
	return text + awarenessText(e.aware, names)
}

// wanted reports an entry the delivered records do not already say. A record
// left out for anything but its length stays out: the ledger never brings
// back what a chosen set, the contrast or a mute took away.
func (e ledgerEntry) wanted(delivered map[string]bool, results map[string]string, kept, only map[string]bool, holds map[string]string) bool {
	if e.bridge {
		return (only == nil || only[e.base] || holds[e.base] == HoldPin) &&
			(!delivered[e.base] || kept[e.base] || e.missingResult) &&
			!slices.ContainsFunc(e.bridgeRecords, func(id string) bool { return holds[id] == HoldMute || results[id] == "contrast_removed" })
	}
	if !e.mentioned || delivered[e.latest] || only != nil && !only[e.latest] || holds[e.latest] == HoldMute || holds[e.priorID] == HoldMute {
		return false
	}
	if result, considered := results[e.latest]; considered {
		return result == "over_ceiling"
	}
	return only == nil
}

type ledgerSource struct {
	k                      memory.Known
	place                  map[int64]int
	cut, n                 int
	shown                  []string // the input and the texts of the turns the request holds
	sup, publicSup         map[string]bool
	holds                  map[string]string
	anchors, publicAnchors sceneAnchors
	book                   *AwarenessBook
	names                  map[string]string
	nameProtection         nameProtector
	awareness              *AwarenessEvaluator
	publicWhoKey           func(string) string
	standing               map[string]bool
	replaced               *audienceReplaced
}

var literalSubjectID = regexp.MustCompile(`(?i)^[nmrls][0-9]+(?:\.[0-9]+)?$`)

func (s ledgerSource) literalSubject(about string) bool {
	if about == "" || literalSubjectID.MatchString(about) || memory.CompositeAbout(about) || strings.ContainsAny(about, "/&·;，、") {
		return false
	}
	for _, word := range strings.Fields(about) {
		switch strings.ToLower(word) {
		case "and", "or", "및", "이랑", "하고", "와", "과":
			return false
		}
	}
	return slices.ContainsFunc(s.shown, func(text string) bool { return showsLiteralSubject(text, about) })
}

// Read a literal on the same word boundaries as a delivered name, including
// particles such as 에서 in 작업실 통장에서.
func showsLiteralSubject(text, subject string) bool {
	for from := 0; from < len(text); {
		offset := strings.Index(text[from:], subject)
		if offset < 0 {
			return false
		}
		start := from + offset
		if nameBoundaryBefore(text, start) && nameBoundaryAfter(text, start+len(subject)) {
			return true
		}
		_, size := utf8.DecodeRuneInString(text[start:])
		from = start + size
	}
	return false
}

func sameChangeAudience(a, b ledgerChange) bool {
	return a.protection.Retained == b.protection.Retained && sameAudience(a.protection.Unresolved, b.protection.Unresolved)
}

// numericBridge checks the adjacent values of one slot, in one audience.
// An effect's own was takes precedence over a record-level reference.
func (s ledgerSource) numericBridge(chain []ledgerChange, from int) (past []string) {
	if from < 0 || from == len(chain)-1 || strings.TrimSpace(chain[len(chain)-1].value) == "" {
		return nil
	}
	numeric := false
	for i := from + 1; i < len(chain); i++ {
		prev, curr := chain[i-1], chain[i]
		if prev.fact || curr.fact || prev.pos >= curr.pos || prev.m.Turn >= curr.m.Turn ||
			i >= 2 && (chain[i-2].pos == prev.pos || chain[i-2].m.Turn == prev.m.Turn) ||
			!sameChangeAudience(prev, curr) ||
			s.holds[prev.m.ID] == HoldMute || s.holds[curr.m.ID] == HoldMute {
			return nil
		}
		matches := memory.NumericContinuity(prev.value, curr.before, curr.value, curr.delta)
		if len(curr.was) > 0 {
			if slices.ContainsFunc(curr.was, func(ref string) bool { return ref != prev.ref && ref != prev.m.ID }) {
				return nil
			}
		} else if !matches {
			return nil
		}
		numeric = numeric || matches
		past = append(past, prev.ref)
	}
	if !numeric {
		return nil
	}
	return past
}

// changeLedger lists, latest change first, the values events changed for the
// subjects of the scene. A value is only ever the stored one: nothing is
// added up. When the latest value is not usable (replaced, muted, stated by a
// fact) there is no entry in that audience. The public chain sees only public
// records, while the full chain carries the union of its protected records.
func changeLedger(s ledgerSource) []ledgerEntry {
	if s.awareness == nil {
		s.awareness = &AwarenessEvaluator{book: s.book, nameProtection: s.nameProtection, holds: s.holds}
	}
	type key struct {
		who, slot string
		literal   bool
	}
	type chains struct{ public, full []ledgerChange }
	bySlot := map[key]chains{}
	protections := map[string]RecordProtection{}
	literals := map[string]bool{}
	add := func(about, slot string, c ledgerChange) {
		original := memory.Effect{About: about, Slot: slot, Before: c.before, Value: c.value, Delta: c.delta, Was: c.was}
		if _, suffix, ok := strings.Cut(c.ref, "."); ok {
			original.EffectUID, _ = strconv.Atoi(suffix)
		}
		about, slot = strings.TrimSpace(about), memory.NormalizeMemorySlot(strings.TrimSpace(slot))
		if slot == "" {
			return
		}
		literal := s.names[about] == ""
		if literal {
			if s.cut >= s.n {
				return
			}
			eligible, checked := literals[about]
			if !checked {
				eligible = s.literalSubject(about)
				if eligible {
					for _, name := range s.names {
						if normalForm(name) == normalForm(about) {
							eligible = false
							break
						}
					}
				}
				literals[about] = eligible
			}
			if !eligible {
				return
			}
		}
		if p, ok := protections[c.m.ID]; ok {
			c.protection = p
		} else {
			c.protection, _ = s.awareness.evaluate(c.m, AwarenessPlacement{})
			protections[c.m.ID] = c.protection
		}
		if (c.before != "" || c.delta != "") && !s.awareness.beforeAllowed(c.m, original, c.protection) {
			c.before, c.delta = "", ""
		}
		at := key{s.book.whoKey(about), slot, literal}
		pair := bySlot[at]
		c.replaced = s.sup[c.ref]
		pair.full = append(pair.full, c)
		bySlot[at] = pair
		if !c.protection.Retained {
			at = key{s.publicWhoKey(about), slot, literal}
			pair = bySlot[at]
			c.replaced = s.publicSup[c.ref]
			pair.public = append(pair.public, c)
			bySlot[at] = pair
		}
	}
	for i := range s.k.Memories {
		m := &s.k.Memories[i]
		p, ok := s.place[m.Job]
		if !ok || p >= s.n || m.InvalidKind || strings.TrimSpace(m.Scope) != "" {
			continue
		}
		switch m.Kind {
		case "fact":
			add(m.About, m.Slot, ledgerChange{m: m, ref: m.ID, pos: p, fact: true, value: m.Body})
		case "event":
			for i, e := range m.Effects {
				if _, keep := memory.FilterStandingEffect(s.standing, e); !keep {
					continue
				}
				was := e.Was
				if len(was) == 0 {
					was = m.Was
				}
				add(e.About, e.Slot, ledgerChange{m: m, ref: m.EffectRef(i), pos: p, before: e.Before, value: e.Value, delta: e.Delta, was: was, how: e.How, status: e.Status})
			}
		}
	}
	type found struct {
		key   key
		pos   int
		entry ledgerEntry
	}
	var order []found
	collect := func(at key, chain []ledgerChange, secret, numericOnly bool) bool {
		emptyValue := func(c ledgerChange) bool { return c.value == "" && c.delta == "" }
		if !numericOnly && slices.ContainsFunc(chain, emptyValue) {
			chain = slices.DeleteFunc(slices.Clone(chain), emptyValue)
		}
		if len(chain) == 0 || numericOnly && len(chain) < 2 {
			return false
		}
		latest := chain[len(chain)-1]
		if latest.fact || numericOnly && latest.pos < s.cut || s.holds[latest.m.ID] == HoldMute || !at.literal && s.names[at.who] == "" {
			return false
		}
		replaced := latest.replaced
		if secret && numericOnly && s.replaced != nil {
			replaced = s.replaced.line(s.book.Hidden(latest.protection), true).sup[latest.ref]
		}
		if replaced {
			return false
		}
		anchors := s.publicAnchors
		if secret {
			anchors = s.anchors
		}
		e, ok := s.entry(anchors, at.who, at.slot, chain, numericOnly)
		if ok && e.secret == secret {
			order = append(order, found{at, latest.pos, e})
			return true
		}
		return false
	}
	for at, pair := range bySlot {
		for _, chain := range [][]ledgerChange{pair.public, pair.full} {
			slices.SortStableFunc(chain, func(a, b ledgerChange) int { return cmp.Compare(a.pos, b.pos) })
		}
		numeric := s.cut < s.n && collect(at, pair.public, false, true)
		if !at.literal && !numeric {
			collect(at, pair.public, false, false)
		}
		// A numeric chain reads only its own retained audience. A change
		// kept from someone else cannot advance or interrupt the chain.
		var audiences [][]ledgerChange
		if s.cut < s.n {
			for _, c := range pair.full {
				if !c.protection.Retained || !c.protection.Protected() {
					continue
				}
				i := slices.IndexFunc(audiences, func(chain []ledgerChange) bool { return sameChangeAudience(chain[0], c) })
				if i < 0 {
					audiences = append(audiences, []ledgerChange{c})
				} else {
					audiences[i] = append(audiences[i], c)
				}
			}
		}
		numeric = false
		for _, chain := range audiences {
			if collect(at, chain, true, true) {
				numeric = true
			}
		}
		if !at.literal && !numeric {
			collect(at, pair.full, true, false)
		}
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a.pos != b.pos {
			return a.pos > b.pos
		}
		if a.key.who != b.key.who {
			return a.key.who < b.key.who
		}
		if a.key.slot != b.key.slot {
			return a.key.slot < b.key.slot
		}
		if a.entry.secret != b.entry.secret {
			return !a.entry.secret
		}
		return a.entry.latest < b.entry.latest
	})
	var out []ledgerEntry
	for _, f := range order {
		out = append(out, f.entry)
	}
	return out
}

func (s ledgerSource) entry(anchors sceneAnchors, who, slot string, chain []ledgerChange, numericOnly bool) (ledgerEntry, bool) {
	latest := chain[len(chain)-1]
	var e ledgerEntry
	if !latest.canSummarize() {
		return e, false
	}
	leaf := slot[strings.LastIndex(slot, "/")+1:]
	e.mentioned = slices.ContainsFunc(anchors.said, func(text string) bool { return mentions(text, leaf) })
	name := s.names[who]
	if name == "" {
		name = who // exact displayed literal, already checked against the shown text
	} else if x := anchors.resolve(who, latest.m.Turn); !anchors.called[x] && !anchors.here[x] && !(anchors.roster[x] && e.mentioned) {
		return e, false
	}
	e.latest, e.bridge = latest.m.ID, latest.pos >= s.cut

	// the value before: for a change the request shows, the last one it does not
	from := len(chain) - 2
	for from >= 0 && (chain[from].value == "" || e.bridge && chain[from].pos >= s.cut) {
		from--
	}
	var base *ledgerChange
	if from >= 0 && s.holds[chain[from].m.ID] != HoldMute && chain[from].canSummarize() {
		base = &chain[from]
	}

	audience := map[string][]memory.KnownAwareness{}
	var rows []memory.KnownAwareness
	for _, c := range chain {
		if _, read := audience[c.m.ID]; read {
			continue
		}
		p := c.protection
		audience[c.m.ID] = distinctAwareness(p.Unresolved)
		rows = append(rows, p.Unresolved...)
		e.secret = e.secret || p.Protected() || p.Retained
	}
	joins := func(a, b ledgerChange) bool { return sameAudience(audience[a.m.ID], audience[b.m.ID]) }

	var ko, en string
	label := slot
	if l, ok := deliverySlotLabel(slot); ok {
		label = l
	}
	head := func(turn int) (string, string) {
		at := "- (T" + strconv.Itoa(turn) + ") " + name + " "
		return at + slot + ": ", at + label + ": "
	}
	if e.bridge {
		if base == nil || latest.value != "" && s.shows(latest.value) {
			return e, false
		}
		if numericOnly {
			e.pastEffects = s.numericBridge(chain, from)
			e.missingResult = len(e.pastEffects) > 0
		}
		if !(base.replaced || e.missingResult) || numericOnly && !e.missingResult {
			return e, false
		}
		var changes []string
		e.bridgeRecords = []string{base.m.ID}
		for i := from + 1; i < len(chain); i++ {
			c := chain[i]
			if s.holds[c.m.ID] == HoldMute || !joins(*base, c) || !c.canSummarize() || !c.followsOrdinary(chain[i-1], s.book) || c.shown() == "" {
				return e, false
			}
			changes = append(changes, c.shown())
			e.bridgeRecords = append(e.bridgeRecords, c.m.ID)
		}
		e.base = base.m.ID
		value, turn := clipRunes(base.value), "T"+strconv.Itoa(base.m.Turn)
		if value == "" {
			return e, false
		}
		all := strings.Join(changes, ", ")
		ko, en = head(base.m.Turn)
		ko += value + " [" + turn + " 이후 변화: " + all + ", 최근 대화]"
		en += value + " [changed after " + turn + ": " + all + ", recent turns]"
		e.said = strings.Join([]string{name, value, all}, " ")
	} else {
		value, before := clipRunes(latest.value), clipRunes(latest.before)
		if latest.value != "" && value == "" {
			return e, false
		}
		protectedChange := base != nil && !joins(latest, *base)
		if protectedChange || base == nil && from >= 0 || base != nil && !latest.follows(*base) ||
			len(latest.was) > 0 && (base == nil || s.awareness != nil && !s.awareness.canQuoteWas(latest.m, latest.was, latest.protection)) {
			base, before = nil, ""
		}
		delta := clipRunes(latest.delta)
		earlier, stamp := before, "formerly: "
		if base != nil {
			earlier, stamp = clipRunes(base.value), "formerly T"+strconv.Itoa(base.m.Turn)+": "
		}
		if normalForm(earlier) == normalForm(value) {
			earlier = ""
		}
		if delta == "" && earlier == "" && !(protectedChange && e.secret && value != "") {
			return e, false // nothing changed
		}
		var koNotes, enNotes []string
		if value == "" {
			koNotes, enNotes = append(koNotes, "총액 미상"), append(enNotes, "total unknown")
		}
		if earlier != "" {
			koNotes, enNotes = append(koNotes, stamp+earlier), append(enNotes, stamp+earlier)
			if base != nil {
				e.priorID = base.m.ID
			}
		}
		shown := value
		if value == "" {
			shown = delta
		} else if delta != "" {
			koNotes, enNotes = append(koNotes, delta), append(enNotes, delta)
		}
		ko, en = head(latest.m.Turn)
		ko, en = ko+shown, en+shown
		if len(koNotes) > 0 {
			ko += " (" + strings.Join(koNotes, "; ") + ")"
			en += " (" + strings.Join(enNotes, "; ") + ")"
		}
		e.said = strings.Join([]string{name, shown, earlier, delta}, " ")
	}
	if _, controlled := deliverySlotLabel(slot); !controlled {
		e.said += " " + slot
	}
	e.text = [2]string{ko, en}
	if p, _ := s.book.deliveryRecordProtection(who, AwarenessPlacement{}); p.Protected() {
		e.secret, rows = true, append(rows, p.Unresolved...)
	}
	if s.nameProtection != nil {
		raw := []string{ko, latest.value, latest.before, latest.delta}
		if base != nil {
			raw = append(raw, base.value)
		}
		if e.bridge {
			for _, c := range chain[from+1:] {
				raw = append(raw, c.value, c.delta)
				if e.missingResult {
					raw = append(raw, c.before)
				}
			}
		}
		if e.missingResult {
			raw = append(raw, en)
		}
		text := memory.KnownMemory{Memory: memory.Memory{Kind: "fact", About: who, Body: strings.Join(raw, "\n")}}
		if named := s.nameProtection.boundaries(&text, rows); len(named) > 0 {
			e.secret, rows = true, append(rows, named...)
		}
	}
	e.aware = distinctAwareness(rows)
	return e, true
}

// shows reports a value written in the input or the turns the request holds,
// not as part of a longer number.
func (s ledgerSource) shows(value string) bool {
	value = strings.Join(strings.Fields(value), "")
	if value == "" {
		return false
	}
	first, size := utf8.DecodeRuneInString(value)
	last, _ := utf8.DecodeLastRuneInString(value)
	next, _ := utf8.DecodeRuneInString(value[size:])
	startsNumber := unicode.IsDigit(first) || unicode.Is(unicode.Sc, first) && unicode.IsDigit(next)
	return slices.ContainsFunc(s.shown, func(text string) bool {
		fields := strings.Fields(text)
		grouped := map[int]bool{}
		fieldStart := map[int]bool{}
		at := 0
		for _, field := range fields {
			fieldStart[at] = true
			for i, c := range field {
				if c != ',' {
					continue
				}
				left, _ := utf8.DecodeLastRuneInString(field[:i])
				right, _ := utf8.DecodeRuneInString(field[i+1:])
				grouped[at+i] = unicode.IsDigit(left) && unicode.IsDigit(right)
			}
			at += len(field)
		}
		text = strings.Join(fields, "")
		for from := 0; from < len(text); {
			i := strings.Index(text[from:], value)
			if i < 0 {
				return false
			}
			start, end := from+i, from+i+len(value)
			before, _ := utf8.DecodeLastRuneInString(text[:start])
			after, _ := utf8.DecodeRuneInString(text[end:])
			continuesNumber := unicode.IsDigit(first) && (unicode.IsDigit(before) || grouped[start-1])
			if startsNumber && !fieldStart[start] {
				switch before {
				case '-', '+', '−', '－', '＋':
					continuesNumber = true
				}
				if before == '.' && !fieldStart[start-1] {
					integer, _ := utf8.DecodeLastRuneInString(text[:start-1])
					continuesNumber = continuesNumber || unicode.IsDigit(integer)
				}
			}
			if unicode.IsDigit(last) {
				continuesNumber = continuesNumber || unicode.IsDigit(after) || grouped[end]
				if after == '.' && !fieldStart[end] && end+1 < len(text) && !fieldStart[end+1] {
					afterDot, _ := utf8.DecodeRuneInString(text[end+1:])
					continuesNumber = continuesNumber || unicode.IsDigit(afterDot)
				}
			}
			if !continuesNumber {
				return true
			}
			from = start + size
		}
		return false
	})
}

// closedLabels name what a closing status did, before the record it closed.
var closedLabels = map[string][2]string{
	"fulfilled": {"끝남", "done"}, "closed": {"끝남", "done"}, "resolved": {"해결됨", "resolved"},
	"cancelled": {"취소됨", "cancelled"}, "canceled": {"취소됨", "cancelled"}, "abandoned": {"포기함", "abandoned"},
	"missed": {"못 지킴", "missed"}, "refused": {"거절됨", "refused"}, "impossible": {"불가능해짐", "impossible"},
}

// closedTarget is what a bare closing status on an event's line closed: the
// record's own words, shortened, and how. "" keeps the status as it is.
func (r *deliveryRendering) closedTarget(line renderedRecord, e memory.Effect) (status, said string) {
	label, closes := closedLabels[strings.ToLower(strings.TrimSpace(e.Status))]
	target := r.book.byID[e.About]
	if !closes || target == nil || target.InvalidKind || r.holds[target.ID] == HoldMute {
		return "", ""
	}
	rows, protected := r.book.formerlyProtectionUnion(target.ID)
	awareness := r.awareness
	if awareness == nil {
		awareness = &AwarenessEvaluator{book: r.book, nameProtection: r.nameProtection, holds: r.holds}
	}
	targetProt, _ := awareness.evaluate(target, AwarenessPlacement{})
	rows = append(rows, targetProt.Unresolved...)
	protected = protected || targetProt.Protected() || targetProt.Retained
	aware := lineAudience(rows)
	if protected && len(aware) == 0 || !sameAudience(aware, lineAudience(line.carried)) {
		return "", ""
	}
	said = clipRunes(target.Body)
	if said == "" || carriesCondition(e.How) && clipRunes(e.How) == "" {
		return "", ""
	}
	for _, qualifier := range []string{target.Scope, target.Terms} {
		if qualifier != "" {
			if utf8.RuneCountInString(qualifier) > formerlyRunes {
				return "", ""
			}
			said += " (" + strings.Join(strings.Fields(qualifier), " ") + ")"
		}
	}
	if len(target.To) > 0 {
		var recipients []string
		for _, who := range target.To {
			recipients = append(recipients, memory.ReferenceName(r.names, who))
		}
		said += " (to " + strings.Join(recipients, ", ") + ")"
	}
	if how := clipRunes(e.How); how != "" {
		said += " (" + how + ")"
	}
	text := memory.KnownMemory{Memory: memory.Memory{Kind: "fact", About: target.About, Owner: target.Owner, Body: said}}
	if len(r.nameProtection.boundaries(&text, nil)) > 0 {
		return "", ""
	}
	if line.english {
		return label[1] + ": " + said, said
	}
	return label[0] + ": " + said, said
}

// effectNotes are what an event line writes after each of its effects: what
// it closed, how much it changed, or that the value is past. changed is false
// when that is the stored status everywhere.
func (r *deliveryRendering) effectNotes(line renderedRecord, numericPast []string, observe ...func(string)) (out []string, words string, changed bool) {
	if line.memory.Kind != "event" {
		return nil, "", false
	}
	var said []string
	for i, e := range line.memory.Effects {
		var notes []string
		ref := line.memory.EffectRef(i)
		// A state's slot may already say it (pastStates).
		if (line.replaced[ref] || slices.Contains(numericPast, ref)) &&
			e.Value != "" && !strings.HasPrefix(e.Slot, "그때") && !strings.HasPrefix(e.Slot, "then") {
			if line.english {
				notes = append(notes, "(past value)")
			} else {
				notes = append(notes, "(지난 값)")
			}
		}
		if line.replaced[ref] {
			if e.Status != "" {
				notes = append(notes, e.Status)
			}
		} else {
			if delta := clipRunes(e.Delta); delta != "" && !strings.Contains(line.memory.Body, delta) &&
				!(carriesCondition(e.Value, e.Before, e.How, e.Status) && !carriesCondition(e.Delta)) {
				text := memory.KnownMemory{Memory: memory.Memory{Kind: "event", About: e.About, Body: e.Delta + "\n" + delta}}
				if named := r.nameProtection.boundaries(&text, line.carried); coversBoundaries(lineAudience(line.carried), named) {
					notes, said = append(notes, "("+delta+")"), append(said, delta)
				}
			}
			if status, words := r.closedTarget(line, e); status != "" {
				notes, said = append(notes, status), append(said, words)
				if len(observe) > 0 {
					observe[0](e.About)
				}
			} else if e.Status != "" {
				notes = append(notes, e.Status)
			}
		}
		out = append(out, strings.Join(notes, " "))
		changed = changed || out[i] != e.Status
	}
	return out, strings.Join(said, " "), changed
}

// causalRels are the stored links whose cause a line names by its turn.
var causalRels = map[string]bool{"causes": true, "fulfills": true, "changes": true, "condition_of": true}

// causalTies lists, both ways, the records an unprotected cause or condition
// link joins.
func causalTies(publicLinks []memory.KnownLink) map[string][]string {
	out := map[string][]string{}
	for _, l := range publicLinks {
		if l.Rel != "causes" && l.Rel != "condition_of" {
			continue
		}
		from, _, _ := strings.Cut(l.From, ".")
		to, _, _ := strings.Cut(l.To, ".")
		if from != to {
			out[from], out[to] = append(out[from], to), append(out[to], from)
		}
	}
	return out
}

// causeTurns gives, for each delivered line, the turns of the delivered
// records it came from: both chosen for themselves, on lines of one audience.
func (r *deliveryRendering) causeTurns(rendered []renderedRecord, secret map[string]bool, observe ...func(int, string)) map[int][]int {
	at := map[string]int{}
	for i, line := range rendered {
		at[line.memory.ID] = i
	}
	out := map[int][]int{}
	for _, l := range r.replaced.public.Links {
		if !causalRels[l.Rel] {
			continue
		}
		from, _, _ := strings.Cut(l.From, ".")
		to, _, _ := strings.Cut(l.To, ".")
		i, okFrom := at[from]
		j, okTo := at[to]
		if !okFrom || !okTo || i == j || secret[from] != secret[to] {
			continue
		}
		turn := rendered[i].memory.Turn
		if turn == rendered[j].memory.Turn || slices.Contains(out[j], turn) ||
			!sameAudience(lineAudience(rendered[i].carried), lineAudience(rendered[j].carried)) {
			continue
		}
		out[j] = append(out[j], turn)
		if len(observe) > 0 {
			observe[0](j, from)
		}
	}
	for _, turns := range out {
		slices.Sort(turns)
	}
	return out
}

// attendance reads who was at an event and which of the scene's people were
// somewhere else on that turn.
type attendance struct {
	k              memory.Known
	book           *AwarenessBook
	anchors        sceneAnchors
	names          map[string]string
	nameProtection nameProtector
	holds          map[string]string
	people         []string                        // the scene's people, each under one name only
	events         map[int64][]*memory.KnownMemory // by turn's job
}

func newAttendance(k memory.Known, book *AwarenessBook, anchors sceneAnchors, names, holds map[string]string, nameProtection nameProtector) attendance {
	t := attendance{k: k, book: book, anchors: anchors, names: names, holds: holds, nameProtection: nameProtection, events: map[int64][]*memory.KnownMemory{}}
	// a person with another name may be the one a line shows under it: nothing
	// is said of them
	known := map[string]int{}
	for _, nm := range k.Names {
		known[anchors.resolve(nm.ID, nm.Turn)]++
	}
	scene := map[string]bool{}
	for _, x := range anchors.inputs {
		scene[x] = true
	}
	for x := range anchors.roster {
		scene[x] = true
	}
	for x := range scene {
		if known[x] == 1 && names[x] != "" && memory.PersonType(anchors.kind[x]) {
			t.people = append(t.people, x)
		}
	}
	sort.Strings(t.people)
	for i := range k.Memories {
		if m := &k.Memories[i]; m.Kind == "event" && !m.InvalidKind && strings.TrimSpace(m.Scope) == "" {
			t.events[m.Job] = append(t.events[m.Job], m)
		}
	}
	return t
}

// observers are the people an event itself puts there: who acted, spoke, was
// spoken to or saw it.
func (t attendance) observers(m *memory.KnownMemory) (ids []string, there map[string]bool) {
	there = map[string]bool{}
	add := func(list []string) {
		for _, id := range list {
			if x := t.anchors.resolve(id, m.Turn); id != "" && !there[x] {
				there[x] = true
				ids = append(ids, id)
			}
		}
	}
	if r := m.Roles; r != nil {
		for _, list := range [][]string{r.Actor, r.Target, r.Speaker, r.Listener} {
			add(list)
		}
	}
	add(m.SeenBy)
	return ids, there
}

// roomKinds are the words that name a room and no venue, written without
// spaces: which room each is, or "" for one that may be any room.
var roomKinds = map[string]string{
	"방": "", "room": "",
	"거실": "living", "livingroom": "living",
	"부엌": "kitchen", "주방": "kitchen", "kitchen": "kitchen",
	"화장실": "bath", "욕실": "bath", "bathroom": "bath", "restroom": "bath",
	"복도": "hall", "hallway": "hall", "corridor": "hall",
	"침실": "bed", "bedroom": "bed",
}

// placesApart reports two place names that cannot be one place or a place and
// a part of it. A name written inside the other ("숙소", "숙소 거실") may be
// its venue, and a bare room word ("거실") names no venue, so it is apart only
// from a bare word for another room.
func placesApart(a, b string) bool {
	key := func(name string) string {
		return strings.ReplaceAll(strings.TrimPrefix(normalForm(name), "the "), " ", "")
	}
	a, b = key(a), key(b)
	if a == "" || b == "" || strings.Contains(a, b) || strings.Contains(b, a) {
		return false
	}
	x, roomA := roomKinds[a]
	y, roomB := roomKinds[b]
	if roomA || roomB {
		return x != "" && y != "" && x != y
	}
	return true
}

// apart reports events at places neither of which lies in the other.
func (t attendance) apart(a, b *memory.KnownMemory) bool {
	if a.Roles == nil || b.Roles == nil || len(a.Roles.Place) == 0 || len(b.Roles.Place) == 0 {
		return false
	}
	for _, p := range a.Roles.Place {
		for _, q := range b.Roles.Place {
			x, y := t.anchors.resolve(p, a.Turn), t.anchors.resolve(q, b.Turn)
			if x == y || t.anchors.inside[x][y] || t.anchors.inside[y][x] {
				return false
			}
			// by the names written, and by those they are read as
			if !placesApart(cmp.Or(t.names[p], p), cmp.Or(t.names[q], q)) ||
				!placesApart(cmp.Or(t.names[x], x), cmp.Or(t.names[y], y)) {
				return false
			}
		}
	}
	return true
}

// absent are the scene's people a public event was not seen by and who were
// not told of it. Not being named among its observers proves nothing: only a
// public event of the same turn that puts the person at another place, with
// nobody in both, does.
func (t attendance) absent(m *memory.KnownMemory) (present, absent []string) {
	if m == nil || strings.TrimSpace(m.Scope) != "" {
		return nil, nil
	}
	ids, there := t.observers(m)
	for _, id := range ids {
		if t.names[id] == "" {
			return nil, nil
		}
		present = append(present, t.names[id])
	}
	if len(present) == 0 {
		return nil, nil
	}
	named := t.anchors.entities[m.ID]
	for _, x := range t.people {
		if there[x] || named[x] || mentions(m.Body, t.names[x]) || t.told(m, x) {
			continue
		}
		if slices.ContainsFunc(t.events[m.Job], func(other *memory.KnownMemory) bool {
			if other.ID == m.ID || t.holds[other.ID] == HoldMute || !t.apart(m, other) {
				return false
			}
			_, elsewhere := t.observers(other)
			if !elsewhere[x] {
				return false
			}
			for y := range there {
				if elsewhere[y] {
					return false
				}
			}
			p, _ := recordProtectionWithNames(other, t.book, t.nameProtection, AwarenessPlacement{})
			return !p.Protected() && !p.Retained
		}) {
			absent = append(absent, t.names[x])
		}
	}
	return present, absent
}

// told reports any stored knowledge x has of the event, a value it set or a
// record made at it, whole or in part.
func (t attendance) told(m *memory.KnownMemory, x string) bool {
	return slices.ContainsFunc(t.k.Awareness, func(a memory.KnownAwareness) bool {
		if a.Kind != "knows" || t.anchors.resolve(a.Who, a.Turn) != x && t.book.whoKey(a.Who) != t.book.whoKey(x) {
			return false
		}
		id, _, _ := strings.Cut(a.Target, ".")
		if id == m.ID {
			return true
		}
		target := t.book.byID[id]
		if target == nil {
			return false
		}
		at, _, _ := strings.Cut(target.At, ".")
		return at == m.ID
	})
}

// attendanceSuffix distinguishes witnesses of a public event from the people
// in the current scene, adding proven absences when there are any.
func (r *deliveryRendering) attendanceSuffix(line renderedRecord) (suffix, said string) {
	if line.memory.Kind != "event" || len(lineAudience(line.carried)) > 0 {
		return "", ""
	}
	m := r.book.byID[line.memory.ID]
	present, absent := r.attendance.absent(m)
	if len(present) == 0 {
		return "", ""
	}
	if len(absent) == 0 {
		_, there := r.attendance.observers(m)
		visible := deliveryEcholessWith(*line.memory, r.names, line.echo)
		_, shown := r.attendance.observers(&visible)
		if len(m.SeenBy) == 0 && len(there) == len(shown) || !slices.ContainsFunc(r.attendance.people, func(who string) bool {
			return !there[who] && !r.attendance.told(m, who)
		}) {
			return "", ""
		}
	}
	who := strings.Join(present, ", ")
	said = strings.Join(slices.Concat(present, absent), ", ")
	text := memory.KnownMemory{Memory: memory.Memory{Kind: "event", Body: said}}
	if len(r.nameProtection.boundaries(&text, nil)) > 0 {
		return "", ""
	}
	suffix, absence := " | 참석: "+who, " 부재·미전달)"
	if line.english {
		suffix, absence = " | present: "+who, " absent, not told)"
	}
	if len(absent) > 0 {
		suffix += " (" + strings.Join(absent, ", ") + absence
	}
	return suffix, said
}

// A crowded lane keeps room for ledger lines the scene asks for (a bridge, or
// a slot the input or the latest turn names): at most heldLedgerLines of them,
// within one part in heldLedgerShare of the lane's ceiling. Both are ceilings:
// nothing is held for a line that has room anyway.
const (
	heldLedgerLines = 3
	heldLedgerShare = 5
)

// heldLine is a ledger line a selection keeps room for.
type heldLine struct {
	text   string
	size   int
	secret bool
	// record says what the line says once it is delivered itself: the room is
	// free again. "" when no record does.
	record string
}

// said reports what a finished selection delivered and what became of each
// candidate, for ledgerEntry.wanted.
func (d *Delivery) said() (delivered map[string]bool, results map[string]string) {
	delivered, results = map[string]bool{}, map[string]string{}
	for _, id := range d.IDs {
		delivered[id] = true
	}
	for _, row := range d.Trace {
		results[row.ID] = row.Result
		if row.Result == "confirmed_duplicate" {
			delivered[row.ID] = true
		}
	}
	return delivered, results
}

// heldLines are the ledger lines of each lane (general, secret) to keep room
// for after a selection that did not say all of that lane's, latest change
// first. The lanes are read apart: what the general one holds never depends
// on a secret.
func (r *deliveryRendering) heldLines(req DeliveryRequest, out *Delivery, english bool) (held [2][]heldLine) {
	if len(r.ledger) == 0 {
		return held
	}
	delivered, results := out.said()
	rooms := [2]int{req.Chars / heldLedgerShare, req.Secret / heldLedgerShare}
	for _, e := range r.ledger {
		kept := r.ledgerKept(e)
		if !e.bridge && (!e.mentioned || r.contrasted && r.removed(e.latest)) ||
			!r.ledgerWanted(e, req, delivered, results, kept) {
			continue
		}
		h := heldLine{text: e.line(english, r.names), secret: e.secret, record: e.latest}
		h.size = lineSize(h.text)
		if e.bridge {
			h.record = e.base
			if kept[e.base] || e.missingResult {
				h.record = "" // its line does not say the value
			}
		}
		lane := 0
		if h.secret {
			lane = 1
		}
		if len(held[lane]) == heldLedgerLines || h.size > rooms[lane] {
			continue
		}
		rooms[lane] -= h.size
		held[lane] = append(held[lane], h)
	}
	for lane := range held {
		if !unsaid(out, held[lane]) {
			held[lane] = nil
		}
	}
	return held
}

func (r *deliveryRendering) ledgerKept(e ledgerEntry) map[string]bool {
	if e.secret {
		return r.kept
	}
	return r.replaced.publicValues.kept
}

func (r *deliveryRendering) ledgerWanted(e ledgerEntry, req DeliveryRequest, delivered map[string]bool, results map[string]string, kept map[string]bool) bool {
	return e.wanted(delivered, results, kept, req.Only, r.holds) &&
		!(r.contrasted && slices.ContainsFunc(e.bridgeRecords, r.removed))
}

// unsaid reports a held line that a selection neither wrote nor made needless.
func unsaid(out *Delivery, held []heldLine) bool {
	return slices.ContainsFunc(held, func(h heldLine) bool {
		lines := out.Ledger
		if h.secret {
			lines = out.SecretLedger
		}
		return !slices.Contains(lines, h.text) && !(h.record != "" && slices.Contains(out.IDs, h.record))
	})
}

// keepsCore reports that a selection with room held in a lane still has what
// the scene rests on there: the lane's first record, the pinned records and
// their facts, the facts of what the input names and the open obligations.
// Nor is a record longer than all the room a ledger may hold given up for a
// line of it.
func (r *deliveryRendering) keepsCore(req DeliveryRequest, lane int, before, after *Delivery) bool {
	share := [2]int{req.Chars / heldLedgerShare, req.Secret / heldLedgerShare}[lane]
	closed := r.book.closed
	if lane == 0 {
		closed = r.replaced.publicClosed
	}
	first := true
	for _, row := range before.Trace {
		if row.Result != "taken" || before.SecretIDs[row.ID] != (lane == 1) {
			continue
		}
		_, over := closed[row.ID]
		m := r.book.byID[row.ID]
		core := first || row.Hold == HoldPin || r.pinnedChild[row.ID] || row.Why == WhyInputFact || row.Size > share ||
			m != nil && m.Kind == "fact" && openModes[m.Mode] && !over
		first = false
		if core && !slices.Contains(after.IDs, row.ID) {
			return false
		}
	}
	return true
}

// sayChanges writes the ledger and the notes on the delivered lines into the
// room each lane has left: the lines room was held for first, then the others
// the scene asks for. docs holds the record text of a line an earlier step
// already rewrote (its text as first written, and now).
func (r *deliveryRendering) sayChanges(req DeliveryRequest, out *Delivery, english bool, lines []string, rendered []renderedRecord, counted map[string]bool, docs map[int][2]string, held []heldLine) {
	var pastByRecord map[string][]ledgerEntry
	if len(r.ledger) > 0 {
		delivered, results := out.said()
		written := make([]string, len(r.ledger))
		for turn := range 3 {
			for i, e := range r.ledger {
				if !r.ledgerWanted(e, req, delivered, results, r.ledgerKept(e)) {
					continue
				}
				line := e.line(english, r.names)
				at := 2
				if slices.ContainsFunc(held, func(h heldLine) bool { return h.text == line }) {
					at = 0
				} else if e.bridge || e.mentioned {
					at = 1
				}
				if at != turn {
					continue
				}
				used, room := &out.Chars, req.Chars
				if e.secret {
					used, room = &out.SecretChars, req.Secret
				}
				if size := lineSize(line); *used+size <= room {
					*used += size
					written[i] = line
				}
			}
		}
		for i, e := range r.ledger {
			if written[i] == "" {
				continue
			}
			if e.secret {
				out.SecretLedger = append(out.SecretLedger, written[i])
				out.secretLedgerSaid += " " + e.said
			} else {
				out.Ledger = append(out.Ledger, written[i])
				out.ledgerSaid += " " + e.said
			}
			ids := e.bridgeRecords
			if !e.bridge {
				ids = []string{e.latest}
				if e.priorID != "" {
					ids = append(ids, e.priorID)
				}
			}
			lane := 0
			if e.secret {
				lane = 1
			}
			out.ledgerMemoryIDs[lane] = append(out.ledgerMemoryIDs[lane], ids)
			if len(e.pastEffects) > 0 {
				if pastByRecord == nil {
					pastByRecord = map[string][]ledgerEntry{}
				}
				for _, id := range e.bridgeRecords[:len(e.bridgeRecords)-1] {
					pastByRecord[id] = append(pastByRecord[id], e)
				}
			}
		}
	}
	// rewrite puts the text change gives in place of line i's record text when
	// its lane has the room
	rewrite := func(i int, said string, sources []string, change func(now, prefix string, m memory.KnownMemory) string) {
		line := rendered[i]
		if line.textMark != "" {
			return // its body is shared by a mark: left as it is
		}
		prefix, m := deliveryDocRecordWith(line.today, *line.memory, r.names, line.echo, line.english)
		doc := prefix + memory.DocText(m, r.names)
		was, ok := docs[i]
		if !ok {
			was = [2]string{doc, doc}
		}
		now := was[1]
		with := change(now, prefix, m)
		if with == now || !strings.HasPrefix(lines[i], now) {
			return
		}
		extra := utf8.RuneCountInString(with) - utf8.RuneCountInString(now)
		if counted[line.memory.ID] {
			// a secret line may be charged more than its length: never less
			extra = max(0, extra)
			if extra > req.Secret-out.SecretChars {
				return
			}
			out.SecretChars += extra
		} else {
			if extra > req.Chars-out.Chars {
				return
			}
			out.Chars += extra
		}
		lines[i] = with + strings.TrimPrefix(lines[i], now)
		docs[i] = [2]string{was[0], with}
		rendered[i].formerly += " " + said
		rendered[i].sourceIDs = append(rendered[i].sourceIDs, sources...)
	}
	for i := range rendered {
		line := rendered[i]
		var past []string
		var sources []string
		for _, entry := range pastByRecord[line.memory.ID] {
			if entry.secret == out.SecretIDs[line.memory.ID] && sameAudience(entry.aware, lineAudience(line.carried)) {
				past = append(past, entry.pastEffects...)
				for j, effect := range line.memory.Effects {
					ref := line.memory.EffectRef(j)
					if slices.Contains(entry.pastEffects, ref) && !line.replaced[ref] && effect.Value != "" &&
						!strings.HasPrefix(effect.Slot, "그때") && !strings.HasPrefix(effect.Slot, "then") {
						sources = append(sources, entry.bridgeRecords...)
						break
					}
				}
			}
		}
		if notes, said, changed := r.effectNotes(line, past, func(id string) { sources = append(sources, id) }); changed {
			rewrite(i, said, sources, func(now, prefix string, m memory.KnownMemory) string {
				if len(notes) != len(m.Effects) {
					return now
				}
				m.Effects = slices.Clone(m.Effects) // the slots as the line writes them
				for j := range m.Effects {
					m.Effects[j].Status = notes[j]
				}
				return prefix + memory.DocText(m, r.names)
			})
		}
	}
	causeIDs := map[int][]string{}
	causes := r.causeTurns(rendered, out.SecretIDs, func(i int, id string) {
		causeIDs[i] = append(causeIDs[i], id)
	})
	for i := range rendered {
		if turns := causes[i]; len(turns) > 0 {
			var from []string
			for _, turn := range turns {
				from = append(from, "T"+strconv.Itoa(turn))
			}
			rewrite(i, "", causeIDs[i], func(now, _ string, _ memory.KnownMemory) string { return now + " ← " + strings.Join(from, ", ") })
		}
		if out.SecretIDs[rendered[i].memory.ID] {
			continue
		}
		if suffix, said := r.attendanceSuffix(rendered[i]); suffix != "" {
			rewrite(i, said, nil, func(now, _ string, _ memory.KnownMemory) string { return now + suffix })
		}
	}
}
