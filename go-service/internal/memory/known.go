package memory

import (
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var storedQuantity = regexp.MustCompile(`^([+-]?)\s*([$€£¥₩]?)\s*([0-9]{1,3}(?:,[0-9]{3})+|[0-9]+)(\.[0-9]+)?\s*([\p{L}%]+(?:\s+[\p{L}%]+)*)?$`)

// NumericContinuity compares stored quantities for the delivery ledger. It
// does not use delta to derive a value or convert between units.
func NumericContinuity(previous, before, value, delta string) bool {
	return numericContinuity(previous, before, value, delta, false)
}

// ExactNumericContinuity also requires the signed delta to account for the
// entire change, using exact arithmetic in the stored unit.
func ExactNumericContinuity(previous, before, value, delta string) bool {
	return numericContinuity(previous, before, value, delta, true)
}

func numericContinuity(previous, before, value, delta string, exact bool) bool {
	type quantity struct {
		number       *big.Rat
		sign, prefix string
		unit         string
	}
	parse := func(text string) quantity {
		parts := storedQuantity.FindStringSubmatch(strings.Join(strings.Fields(text), " "))
		if parts == nil {
			return quantity{}
		}
		number, _ := new(big.Rat).SetString(parts[1] + strings.ReplaceAll(parts[3], ",", "") + parts[4])
		unit := parts[5]
		// Written Hangul units can be spaced or joined ("만 원", "만원").
		// Spaces between other unit symbols can change their meaning.
		if strings.IndexFunc(unit, func(r rune) bool { return r != ' ' && !unicode.Is(unicode.Hangul, r) }) < 0 {
			unit = strings.ReplaceAll(unit, " ", "")
		}
		return quantity{number, parts[1], parts[2], unit}
	}
	prior, start, end, change := parse(previous), parse(before), parse(value), parse(delta)
	for _, q := range []quantity{prior, end, change} {
		if q.number == nil || q.prefix != start.prefix || q.unit != start.unit {
			return false
		}
	}
	if start.number == nil || prior.number.Cmp(start.number) != 0 || change.number.Sign() == 0 {
		return false
	}
	direction := end.number.Cmp(start.number)
	if !(direction > 0 && change.sign == "+" || direction < 0 && change.sign == "-") {
		return false
	}
	return !exact || new(big.Rat).Add(start.number, change.number).Cmp(end.number) == 0
}

// nameInText reports whether a name is written in text. A literal substring
// always matches (Korean/CJK names attach particles: "서라희가"). A name
// differing only in letter case also matches, but where the name starts or
// ends with a Latin letter or digit, the case-folded match must not run on
// into another Latin letter or digit: "Academy" matches "the academy." and
// "academy의", while "Ann" does not match "annual" or "banner". This is for
// reading KNOWN only; identity reuse and automatic merges stay case-sensitive.
func nameInText(text string) func(name string) bool {
	return matchNameInText(text, true)
}

func matchNameInText(text string, allowLiteralSubstring bool) func(name string) bool {
	var folded string
	foldedDone := false
	return func(name string) bool {
		if name == "" {
			return false
		}
		first, _ := utf8.DecodeRuneInString(name)
		last, _ := utf8.DecodeLastRuneInString(name)
		literal := strings.Contains(text, name)
		if literal && (allowLiteralSubstring || (!latinWordRune(first) && !latinWordRune(last))) {
			return true
		}
		lname := strings.Map(unicode.ToLower, name)
		if !literal && lname == name && strings.Map(unicode.ToUpper, name) == name {
			return false // no letter case to fold
		}
		if !foldedDone {
			folded, foldedDone = strings.Map(unicode.ToLower, text), true
		}
		for from := 0; from <= len(folded); {
			i := strings.Index(folded[from:], lname)
			if i < 0 {
				return false
			}
			start, end := from+i, from+i+len(lname)
			before, _ := utf8.DecodeLastRuneInString(folded[:start])
			after, _ := utf8.DecodeRuneInString(folded[end:])
			if (!latinWordRune(first) || start == 0 || !latinWordRune(before)) && (!latinWordRune(last) || end == len(folded) || !latinWordRune(after)) {
				return true
			}
			_, size := utf8.DecodeRuneInString(folded[start:])
			from = start + size
		}
		return false
	}
}

func latinWordRune(r rune) bool {
	return unicode.Is(unicode.Latin, r) || (r >= '0' && r <= '9')
}

// Known is the stored memory a generation can read: current items of the
// chat (current jobs only), each with the turn it came from.
type Known struct {
	Names     []KnownName
	Relations []KnownRelation
	Memories  []KnownMemory
	Awareness []KnownAwareness
	Links     []KnownLink
	Scenes    []KnownScene // in story order: by turn, then as stored

	BodyBoundaries []KnownBodyBoundary `json:"-"`
}

type KnownName struct {
	ID, Name, Type, Q string
	PersonUID         string
	Turn              int
	// Body is the person's latest recorded profile ("female, 악마"), shown
	// so the model does not record it again (1.1)
	Body string
}

type KnownRelation struct {
	ID, Name, SameAs, How, Q string
	Turn                     int
}

type KnownMemory struct {
	LogicalID   string
	OriginJob   *int64
	RevisionSeq int
	DocRevision int64 `json:"-"`
	ID          string
	Turn        int
	Job         int64  // the generation job that wrote it
	Date        string // the turn's story date (chat variables), when known
	Memory
	// BodyWords is the stored, name-independent Words(Body) projection.
	// nil means a legacy/in-memory record; names are still filtered per read.
	BodyWords []string `json:"-"`
	// Changed is set by a selection (and a delivery) for a fact later records
	// changed in part (PartlyChanged): the slots they changed, shown on its
	// line by RenderKnown and the delivery line.
	Changed []string `json:"-"`
}

type KnownAwareness struct {
	Target, Kind string
	Turn         int
	Knows
}

// KnownBodyBoundary carries the audience of a stored pregnancy confirmation.
type KnownBodyBoundary struct {
	Job          int64
	Who          string
	EpisodeID    string
	EpisodeStart int
	EpisodeEnd   int
	EpisodeAfter int
	Awareness    []KnownAwareness
}

type KnownLink struct {
	ID, From, Rel, To string
	Turn              int
}

type KnownScene struct {
	ID, Change string
	Turn       int
}

// KnownEffect is one effect of an event shown without its event: the
// current value it set.
type KnownEffect struct {
	Ref  string // M<n>.<k>
	Turn int
	// Subject is whose value it is, when About names a record (M12) instead
	// of a name
	Subject string
	Effect
}

// Superseded returns the memories and effects a later record replaced: the
// targets of every was (a memory's was, or an effect's was); the effects of
// a replaced memory are replaced with it. A record nobody points to is the
// end of its chain.
//
// A was replaces a value, not everything the record it names holds (a
// turn-1 fact of a person's age, money and place was named by later changes
// of the money, the place and a skill, and the age nobody changed was never
// read again; an event that introduced a person was named
// by a later change of the money it had cost):
//   - a fact that records of two or more other slots name, and none of its
//     own slot, stays: it held several values and each record changed its
//     own. It is partly changed (PartlyChanged lists the slots). Named under
//     one other slot it is replaced as before: the model often writes the
//     same value's slot differently ("외형/상태" then "상태/표정"; keeping
//     those brought a replaced fact or its source event back in 6 of 21
//     stored scenes), unless the change itself says which clause it changed
//     (changesOneClause, 2.3): the other clauses are still true;
//   - an event named by an effect stays: the values it set for that slot are
//     replaced (all the values it set, when none has that slot);
//   - an event named by was of a fact or view stays (11-14: in two re-asks
//     of 68 stored turns every such was was a later place, clothes or
//     state, not a change of what happened); all the values it set are
//     replaced, as before.
//
// A value an event set in a slot that holds one value at a time (whole state,
// place) is also replaced by a later turn's value of the same subject and
// slot when no was names it (staleStates, 2.3).
func Superseded(k Known) map[string]bool {
	out, _ := replaced(k)
	return out
}

// PartlyChanged lists, for a fact that later records changed in part (they
// name it by was under two or more other slots, or under one whose earlier
// value is one clause of the fact), the slots they changed, in stored order.
func PartlyChanged(k Known) map[string][]string {
	_, partly := replaced(k)
	return partly
}

// KeptEvents lists the events a fact or view named by was: they stay, and
// all the values they set are replaced (Superseded).
func KeptEvents(k Known) map[string]bool {
	byID := make(map[string]*KnownMemory, len(k.Memories))
	for i := range k.Memories {
		byID[k.Memories[i].ID] = &k.Memories[i]
	}
	forwardWas := forwardWasCheck(k, byID)
	out := map[string]bool{}
	for i := range k.Memories {
		m := &k.Memories[i]
		for _, w := range m.Was {
			if target := byID[w]; target != nil && eventStays(target.Kind, m.Kind) && !forwardWas(i, m, w) {
				out[w] = true
			}
		}
	}
	return out
}

// eventStays: a record of this kind that names an event of that kind by
// was does not replace it (11-14: a later place, clothes or state).
func eventStays(target, by string) bool {
	return target == "event" && by != "event"
}

// forwardWasCheck uses story turns when known and slice order for undated records.
func forwardWasCheck(k Known, byID map[string]*KnownMemory) func(int, *KnownMemory, string) bool {
	order := make(map[string]int, len(k.Memories))
	for i := range k.Memories {
		order[k.Memories[i].ID] = i
	}
	return func(i int, m *KnownMemory, ref string) bool {
		base, _, _ := strings.Cut(ref, ".")
		target := byID[base]
		if target == nil || target.Turn == m.Turn || (m.Job != 0 && target.Job == m.Job) {
			return false
		}
		if (m.Turn == 0 && m.Job == 0) || (target.Turn == 0 && target.Job == 0) {
			return order[base] > i
		}
		return target.Turn > m.Turn
	}
}

func replaced(k Known) (map[string]bool, map[string][]string) {
	out, partly := map[string]bool{}, map[string][]string{}
	byID := make(map[string]*KnownMemory, len(k.Memories))
	for i := range k.Memories {
		byID[k.Memories[i].ID] = &k.Memories[i]
	}
	forwardWas := forwardWasCheck(k, byID)
	// otherSlot: the named record is a fact of a slot other than the one
	// the naming record changes
	otherSlot := func(t *KnownMemory, slot string) bool {
		return t != nil && t.Kind == "fact" && t.Slot != "" && slot != "" && t.Slot != slot
	}
	part := func(id, slot string) {
		for _, s := range partly[id] {
			if s == slot {
				return
			}
		}
		partly[id] = append(partly[id], slot)
	}
	oneClause := map[string]bool{} // facts a change of one clause names
	subjects := newSubjectClasses(k)
	for i := range k.Memories {
		m := &k.Memories[i]
		for _, w := range m.Was {
			if forwardWas(i, m, w) {
				continue
			}
			// a was that cannot replace what it names replaces nothing
			// (wasNamesOther): another person's fact, or a current state
			// named by a state of a scope
			if subjects.wasNamesOther(m.Memory, wasTarget(byID, w)) {
				continue
			}
			// a record that is not an event does not replace an event: what
			// happened stays (a later place, clothes or state named the
			// event by was); the values the event set are replaced
			if t := byID[w]; t != nil && eventStays(t.Kind, m.Kind) {
				for i := range t.Effects {
					out[t.EffectRef(i)] = true
				}
				continue
			}
			// a state replaces the earlier state it names whole, whatever its
			// aspect (1.4: two aspects naming one whole 지금 state left it
			// current as changed in part)
			if t := byID[w]; m.Kind == "fact" && m.Mode == "상태" && stateSlot(m.Slot) && t != nil && t.Kind == "fact" && t.Mode == "상태" && stateSlot(t.Slot) {
				out[w] = true
				continue
			}
			if m.Kind == "fact" && otherSlot(byID[w], m.Slot) {
				part(w, m.Slot)
				continue
			}
			out[w] = true
		}
		for _, e := range m.Effects {
			target := byID[e.About]
			rejected := target != nil && standingObligation(target.Memory) &&
				rejectsStandingStatus(true, e.Status) && !hasEffectValueChange(e)
			for _, w := range e.Was {
				if (rejected && w == e.About) || forwardWas(i, m, w) {
					continue
				}
				t := byID[w]
				switch {
				case subjects.wasNamesOther(effectWasMemory(m.Memory, e), wasTarget(byID, w)):
					// a value of one person does not replace another's fact
				case otherSlot(t, e.Slot):
					part(w, e.Slot)
					if changesOneClause(t.Memory, e) {
						oneClause[w] = true
					}
				case t != nil && t.Kind == "event":
					same := false
					for i, te := range t.Effects {
						if te.Slot == e.Slot {
							out[t.EffectRef(i)], same = true, true
						}
					}
					for i := range t.Effects {
						if !same {
							out[t.EffectRef(i)] = true
						}
					}
				default:
					out[w] = true
				}
			}
		}
	}
	// a fact replaced whole, or named under one other slot only, is replaced
	// (unless that change is of one of its clauses)
	for id, slots := range partly {
		if out[id] || len(slots) < 2 && !oneClause[id] {
			delete(partly, id)
			out[id] = true
		}
	}
	for _, m := range k.Memories {
		if out[m.ID] {
			for i := range m.Effects {
				out[m.EffectRef(i)] = true
			}
		}
	}
	for _, ref := range staleStates(k, subjects, out) {
		out[ref] = true
	}
	return out, partly
}

// SingleValueSlot reports a slot whose subject has one value at a time (its
// whole state, its place) and the slot's stored name. A body or gear state
// holds several values: only a was replaces one of those.
func SingleValueSlot(slot string) (string, bool) {
	switch s := NormalizeMemorySlot(strings.TrimSpace(slot)); s {
	case StateSlot, PlaceStateSlot:
		return s, true
	}
	return "", false
}

// staleStates lists the values events set in a single-value slot that a later
// turn set again, for the same subject, without naming them by was. A value of
// a scope (a flashback, a plan) neither replaces nor is replaced, a replaced
// record sets nothing, and two values of one turn are left as they are: their
// order in the story is not known.
func staleStates(k Known, subjects subjectClasses, sup map[string]bool) []string {
	key := func(about, slot string) string {
		s, ok := SingleValueSlot(slot)
		if who := subjects.key(about); ok && who != "" {
			return who + "\x00" + s
		}
		return ""
	}
	latest := map[string]int{}
	set := func(key string, turn int) {
		if key != "" && turn > latest[key] {
			latest[key] = turn
		}
	}
	counts := func(m KnownMemory) bool {
		return !m.InvalidKind && strings.TrimSpace(m.Scope) == "" && !sup[m.ID]
	}
	for _, m := range k.Memories {
		if !counts(m) {
			continue
		}
		if m.Kind == "fact" && (m.Mode == "" || NormalizeMemoryMode(m.Mode) == "상태") {
			set(key(m.About, m.Slot), m.Turn)
		}
		if m.Kind == "event" {
			for i, e := range m.Effects {
				if e.Value != "" && !sup[m.EffectRef(i)] {
					set(key(e.About, e.Slot), m.Turn)
				}
			}
		}
	}
	var stale []string
	for _, m := range k.Memories {
		if m.Kind != "event" || !counts(m) {
			continue
		}
		for i, e := range m.Effects {
			if at := key(e.About, e.Slot); e.Value != "" && at != "" && m.Turn < latest[at] {
				stale = append(stale, m.EffectRef(i))
			}
		}
	}
	return stale
}

// changesOneClause reports an effect whose earlier value is written in one
// clause of the fact it names while another clause does not hold it ("고료는
// 420만 원, 마감은 금요일" and a change of 420만 원): the fact is not over. A
// current state is always replaced whole.
func changesOneClause(t Memory, e Effect) bool {
	before := strings.TrimSpace(e.Before)
	if before == "" || stateSlot(t.Slot) || stateSlot(e.Slot) {
		return false
	}
	with, without := false, false
	for _, c := range clausesOf(t.Body) {
		if holdsValue(c, before) {
			with = true
		} else {
			without = true
		}
	}
	return with && without
}

// clausesOf splits a text at its written punctuation; a comma or period
// inside a number ("1,200", "3.5") does not split it.
func clausesOf(text string) []string {
	var out []string
	r := []rune(text)
	from := 0
	cut := func(to int) {
		if c := strings.TrimSpace(string(r[from:to])); c != "" {
			out = append(out, c)
		}
		from = to + 1
	}
	for i, c := range r {
		switch c {
		case ',', '.':
			if i > 0 && i+1 < len(r) && unicode.IsDigit(r[i-1]) && unicode.IsDigit(r[i+1]) {
				continue
			}
			cut(i)
		case ';', '·', '/', '\n', '、', '，', '；', '。':
			cut(i)
		}
	}
	cut(len(r))
	return out
}

// holdsValue reports value written in text, not as part of a longer number
// ("5냥" is not in "15냥").
func holdsValue(text, value string) bool {
	for from := 0; from <= len(text); {
		i := strings.Index(text[from:], value)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(value)
		first, size := utf8.DecodeRuneInString(value)
		last, _ := utf8.DecodeLastRuneInString(value)
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, afterSize := utf8.DecodeRuneInString(text[end:])
		next := rune(0)
		if after == ',' {
			next, _ = utf8.DecodeRuneInString(text[end+afterSize:])
		}
		if !(unicode.IsDigit(first) && start > 0 && (unicode.IsDigit(before) || before == ',')) &&
			!(unicode.IsDigit(last) && (unicode.IsDigit(after) || after == ',' && unicode.IsDigit(next))) {
			return true
		}
		from = start + size
	}
	return false
}

// subjectClasses reads the names of a Known as people (1.11): names a stated
// identity relation links (same_as: an alias, a disguise, a true name) are
// one, and that one is a person when any of its names is of type person.
type subjectClasses struct {
	root   map[string]string // name id -> its class
	person map[string]bool   // class -> a person
}

func newSubjectClasses(k Known) subjectClasses {
	return newSubjectClassesWith(k, nil)
}

// PersonType reports a name type that is a person, however the model or the
// user wrote it ("person", "Person", "인물"): generation, management and
// reading tell people apart by the same rule (M-62: a stored "Person" was not
// a person, and one person's state replaced another's by was).
func PersonType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "person", "인물", "사람":
		return true
	}
	return false
}

// newSubjectClassesWith reads k's names as people with the names an answer
// itself introduces (entities): a new alias, disguise or true name linked by
// same_as joins its person's class in the same answer (M-63), and its own
// type counts as a stored name's would.
func newSubjectClassesWith(k Known, entities []Entity) subjectClasses {
	if len(entities) > 0 {
		extra := k
		extra.Relations = append([]KnownRelation(nil), k.Relations...)
		extra.Names = append([]KnownName(nil), k.Names...)
		for _, e := range entities {
			if e.ID == "" {
				continue
			}
			extra.Names = append(extra.Names, KnownName{ID: e.ID, Name: e.Name, Type: e.Type})
			if e.SameAs != "" {
				extra.Relations = append(extra.Relations, KnownRelation{Name: e.ID, SameAs: e.SameAs, How: e.How})
			}
		}
		k = extra
	}
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		p, ok := parent[x]
		if !ok || p == x {
			return x
		}
		r := find(p)
		parent[x] = r
		return r
	}
	for _, r := range k.Relations {
		if r.Name == "" || r.SameAs == "" {
			continue
		}
		a, b := find(r.Name), find(r.SameAs)
		if a == b {
			continue
		}
		if b < a {
			a, b = b, a
		}
		parent[b] = a
	}
	c := subjectClasses{root: map[string]string{}, person: map[string]bool{}}
	for id := range parent {
		c.root[id] = find(id)
	}
	for _, n := range k.Names {
		r := find(n.ID)
		c.root[n.ID] = r
		if PersonType(n.Type) {
			c.person[r] = true
		}
	}
	return c
}

// key is about with each of its subjects read as its class, in a stable
// order: two names of one person give one key ("" for none).
func (c subjectClasses) key(about string) string {
	var parts []string
	for _, p := range SplitAbout(strings.TrimSpace(about)) {
		if r, ok := c.root[p]; ok {
			p = r
		}
		parts = append(parts, p)
	}
	sort.Strings(parts)
	return strings.Join(slices.Compact(parts), ",")
}

// people are the person classes about names; ok only when it names at least
// one subject and every one is a stored name of a person (a place, a thing, a
// group, a record or an unknown id gives no people).
func (c subjectClasses) people(about string) (map[string]bool, bool) {
	parts := SplitAbout(strings.TrimSpace(about))
	if len(parts) == 0 {
		return nil, false
	}
	out := map[string]bool{}
	for _, p := range parts {
		r, ok := c.root[p]
		if !ok || !c.person[r] {
			return nil, false
		}
		out[r] = true
	}
	return out, true
}

// otherPeople reports a value about one set of people (about, with to) that
// names by was a fact about other people only (1.11 PRECODE #4): both name
// people and only people, no person is on both sides, and neither names one
// of the other's people in its to (a promise to, a transfer to). Such a was
// replaces nothing: replacing it hid the other person's true fact and made
// the record inherit the other person's secret. A fact about a thing, a
// place or a group, or one whose subject is not a stored person, is replaced
// as named (a holder or an owner changes).
func (c subjectClasses) otherPeople(about string, to []string, t *KnownMemory) bool {
	if t == nil || t.Kind != "fact" {
		return false
	}
	mine, ok := c.people(about)
	if !ok {
		return false
	}
	theirs, ok := c.people(t.About)
	if !ok {
		return false
	}
	for r := range mine {
		if theirs[r] {
			return false
		}
	}
	names := func(to []string, set map[string]bool) bool {
		for _, w := range to {
			for _, p := range SplitAbout(strings.TrimSpace(w)) {
				r, ok := c.root[p]
				if !ok {
					r = p
				}
				if set[r] {
					return true
				}
			}
		}
		return false
	}
	return !names(to, theirs) && !names(t.To, mine)
}

// wasNamesOther reports a was of fact m that cannot replace t, the record it
// names: t is a fact about other people only (otherPeople), or t is a state
// with no scope (or another scope) and m a state of a scope (a flashback or
// a plan does not end the current state; Fold infers none either).
func (c subjectClasses) wasNamesOther(m Memory, t *KnownMemory) bool {
	if m.Kind != "fact" || t == nil || t.Kind != "fact" {
		return false
	}
	if scope := strings.TrimSpace(m.Scope); scope != "" && m.Mode == "상태" && t.Mode == "상태" && strings.TrimSpace(t.Scope) != scope {
		return true
	}
	return c.otherPeople(m.About, m.To, t)
}

// wasTarget resolves an effect reference to the subject and slot it changes.
func wasTarget(byID map[string]*KnownMemory, ref string) *KnownMemory {
	id, suffix, effect := strings.Cut(CanonicalReference(ref), ".")
	target := byID[id]
	if target == nil || !effect {
		return target
	}
	n, err := strconv.Atoi(suffix)
	if err != nil {
		return nil
	}
	e, found := target.EffectAtSlot(n)
	if !found {
		return nil
	}
	return &KnownMemory{Memory: Memory{Kind: "fact", Mode: "상태", About: e.About, Slot: e.Slot, Scope: target.Scope}}
}

func effectWasMemory(m Memory, e Effect) Memory {
	return Memory{Kind: "fact", Mode: "상태", About: e.About, Slot: e.Slot, Scope: m.Scope, To: m.To}
}

// OtherPeopleWas lists records whose was references are all invalid for
// the source record, including cross-person effects and scoped states.
// Those records are neither replaced nor sources of inherited awareness.
func OtherPeopleWas(k Known) map[string]map[string]bool {
	inherited, _ := InvalidWasEdges(k)
	return inherited
}

// InvalidWasEdges also returns rejected direct edges for consumers such as
// formerly, which must check the specific predecessor even if a valid effect
// on the same source record names that predecessor too.
func InvalidWasEdges(k Known) (inherited, direct map[string]map[string]bool) {
	byID := map[string]*KnownMemory{}
	for i := range k.Memories {
		byID[k.Memories[i].ID] = &k.Memories[i]
	}
	subjects := newSubjectClasses(k)
	out := map[string]map[string]bool{}
	direct = map[string]map[string]bool{}
	for _, m := range k.Memories {
		other, valid := map[string]bool{}, map[string]bool{}
		mark := func(w string, cross bool) {
			id, _, _ := strings.Cut(CanonicalReference(w), ".")
			if cross {
				other[id] = true
			} else {
				valid[id] = true
			}
		}
		for _, w := range m.Was {
			invalid := subjects.wasNamesOther(m.Memory, wasTarget(byID, w))
			mark(w, invalid)
			if invalid {
				if direct[m.ID] == nil {
					direct[m.ID] = map[string]bool{}
				}
				direct[m.ID][w] = true
				direct[m.ID][CanonicalReference(w)] = true
			}
		}
		for _, e := range m.Effects {
			for _, w := range e.Was {
				mark(w, subjects.wasNamesOther(effectWasMemory(m.Memory, e), wasTarget(byID, w)))
			}
		}
		for id := range other {
			if valid[id] {
				continue
			}
			if out[m.ID] == nil {
				out[m.ID] = map[string]bool{}
			}
			out[m.ID][id] = true
		}
	}
	return out, direct
}

// obligationMode reports a fact that is an obligation, question or shared
// goal; openObligation reports one still open (an empty status is open: not
// recorded as closed).
func obligationMode(m Memory) bool {
	return m.Kind == "fact" && (m.Mode == "의무" || m.Mode == "질문·위험" || m.Mode == "공동 목표")
}

func standingObligation(m Memory) bool {
	return bool(m.Standing) && m.Kind == "fact" && m.Mode == "의무"
}

func rejectsStandingStatus(standing bool, status string) bool {
	return standing && (status == "fulfilled" || status == "missed")
}

// StandingTargets identifies the standing obligations in a stored snapshot.
func StandingTargets(k Known) map[string]bool {
	standing := map[string]bool{}
	for _, m := range k.Memories {
		if standingObligation(m.Memory) {
			standing[m.ID] = true
		}
	}
	return standing
}

func hasEffectValueChange(e Effect) bool {
	return e.Before != "" || e.Value != "" || e.Delta != ""
}

// FilterStandingEffect hides occurrence-only statuses and their folded placeholders while retaining any value change.
func FilterStandingEffect(standing map[string]bool, e Effect) (Effect, bool) {
	if standing[e.About] && e.Status == "" && !hasEffectValueChange(e) {
		return e, false
	}
	if rejectsStandingStatus(standing[e.About], e.Status) {
		e.Status = ""
		return e, hasEffectValueChange(e)
	}
	return e, true
}

// VisibleStandingMemory projects a record for display without changing stored fields.
// Callers that render numbered effects should filter by their original index.
func VisibleStandingMemory(standing map[string]bool, m KnownMemory) KnownMemory {
	if rejectsStandingStatus(standingObligation(m.Memory), m.Status) {
		m.Status = ""
	}
	if len(standing) > 0 && len(m.Effects) > 0 {
		effects := make([]Effect, 0, len(m.Effects))
		for i, e := range m.Effects {
			if e, keep := FilterStandingEffect(standing, e); keep {
				e.EffectUID = m.EffectSlot(i)
				effects = append(effects, e)
			}
		}
		m.Effects = effects
	}
	return m
}

func openObligation(m Memory) bool {
	if !obligationMode(m) {
		return false
	}
	if rejectsStandingStatus(standingObligation(m), m.Status) {
		return true
	}
	switch m.Status {
	case "fulfilled", "missed", "cancelled", "impossible", "refused", "resolved":
		return false
	}
	return true
}

// StatusEffect is the status the latest status effect gave a record and
// the ref of that effect (record id + "." + its number).
type StatusEffect struct {
	Status string
	Ref    string
}

// StatusEffects is, for each promise, shared goal and question (the
// obligation modes), the latest status a status effect gave it, in turn
// order: how a record a later turn closed stands now. CurrentFacts reads it
// for eligibility; delivery shows it on the record's line with the
// protection of the effect that set it (1.4: a closed promise was
// delivered as active).
//
// A goal or intent view an effect closed is here too while it stays closed
// (2.3); a status that does not close it opens it again. Closing one says
// nothing of who knows it: its boundaries are read from awareness alone.
func StatusEffects(k Known) map[string]StatusEffect {
	byID := make(map[string]*Memory, len(k.Memories))
	for i := range k.Memories {
		m := &k.Memories[i]
		byID[m.ID] = &m.Memory
	}
	status := map[string]StatusEffect{}
	var byTurn []*KnownMemory
	for i := range k.Memories {
		if len(k.Memories[i].Effects) != 0 && strings.TrimSpace(k.Memories[i].Scope) == "" {
			byTurn = append(byTurn, &k.Memories[i])
		}
	}
	sort.SliceStable(byTurn, func(i, j int) bool { return byTurn[i].Turn < byTurn[j].Turn })
	for _, m := range byTurn {
		for i, e := range m.Effects {
			target := byID[e.About]
			switch {
			case e.Status == "" || target == nil:
			case goalView(*target):
				if closingStatus(e.Status) {
					status[e.About] = StatusEffect{e.Status, m.EffectRef(i)}
				} else {
					delete(status, e.About)
				}
			case obligationMode(*target) && !rejectsStandingStatus(standingObligation(*target), e.Status):
				status[e.About] = StatusEffect{e.Status, m.EffectRef(i)}
			}
		}
	}
	return status
}

// goalView reports a view of what its owner wants or means to do: like an
// obligation, it can be reached or given up.
func goalView(m Memory) bool {
	if m.Kind != "view" {
		return false
	}
	for _, s := range []string{m.Aspect, m.Mode} {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "goal", "intent", "목표", "의도", "계획":
			return true
		}
	}
	return false
}

// closingStatus reports a status that ends a goal ("changed": another plan
// took its place, as for an obligation).
func closingStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "closed", "fulfilled", "missed", "cancelled", "canceled", "abandoned", "impossible", "refused", "resolved", "changed":
		return true
	}
	return false
}

// CurrentFacts lists the facts eligible for current-state reading. An
// explicitly recalled old value still uses Select's separate recall path.
// Returned records keep their stored text; effects decide eligibility only.
func CurrentFacts(k Known) []KnownMemory {
	return currentFacts(k, Superseded(k), StatusEffects(k))
}

// OpenObligationCount uses the same current-state eligibility as delivery.
func OpenObligationCount(k Known) int {
	count := 0
	for _, m := range CurrentFacts(k) {
		if obligationMode(m.Memory) {
			count++
		}
	}
	return count
}

func currentFacts(k Known, sup map[string]bool, status map[string]StatusEffect) []KnownMemory {
	var out []KnownMemory
	for _, m := range k.Memories {
		now := m.Memory
		// a status effect "changed" ends it too: the closing rule offers it
		// for a plan another replaced (1.4; it used to stay open for good).
		// A record's own status "changed" (a revised promise) stays open.
		ended := false
		if st, ok := status[m.ID]; ok {
			now.Status = st.Status
			ended = st.Status == "changed"
		}
		if m.Kind == "fact" && !sup[m.ID] && (!obligationMode(now) || (openObligation(now) && !ended)) {
			out = append(out, m)
		}
	}
	return out
}

// KnownProjection holds the current-state reading of a single immutable Known.
type KnownProjection struct {
	known         Known
	Superseded    map[string]bool
	PartlyChanged map[string][]string
	CurrentFacts  []KnownMemory
	// ClosedViews are the goal and intent views an effect closed: read only
	// when recalled, as a closed obligation is.
	ClosedViews map[string]bool
}

func ProjectKnown(k Known, status map[string]StatusEffect) KnownProjection {
	sup, partly := replaced(k)
	return KnownProjection{k, sup, partly, currentFacts(k, sup, status), closedViews(k, status)}
}

func closedViews(k Known, status map[string]StatusEffect) map[string]bool {
	closed := map[string]bool{}
	for i := range k.Memories {
		if _, ok := status[k.Memories[i].ID]; ok && k.Memories[i].Kind == "view" {
			closed[k.Memories[i].ID] = true
		}
	}
	return closed
}

func (p KnownProjection) Select(text string, earlier []string) Selection {
	sel, _ := selectProjected(p, text, earlier, nil, true, false, knownRead{})
	return sel
}

// WithSuperseded applies an audience's replacement set to selection and the
// current facts, leaving the underlying records intact.
func (p KnownProjection) WithSuperseded(sup map[string]bool, status map[string]StatusEffect) KnownProjection {
	p.Superseded = sup
	p.CurrentFacts = currentFacts(p.known, sup, status)
	p.ClosedViews = closedViews(p.known, status)
	return p
}

// Selection is the part of Known shown to the model for one turn.
type Selection struct {
	Names      []KnownName
	Relations  []KnownRelation
	Memories   []KnownMemory
	Effects    []KnownEffect // current values of events not shown whole
	Awareness  []KnownAwareness
	Links      []KnownLink
	Scene      string // the open scene, if any
	CheckPairs []ContradictionPair
	// Sections (1.3, a generation call): the open records are shown together
	// under OPEN, the people of the open scene under PRESENT and the
	// awareness lines under BOUNDARIES. Open and Present are set with it.
	Sections bool
	Open     map[string]bool // shown obligations, goals and questions still open
	Present  []string        // name ids of the people in the open scene's events, in stored order

	Standing map[string]bool // standing obligation targets, including those outside the selection
}

// ContradictionPair points to an active claim and the words it shares with
// THIS TURN. The claim itself is rendered with its ordinary boundary context.
type ContradictionPair struct {
	ID      string
	Turn    int
	Overlap string
}

// knownEffect hides occurrence-only statuses while retaining any value change
// on the same line. The caller keeps the original effect number.
func (sel Selection) knownEffect(e Effect) (Effect, bool) {
	return FilterStandingEffect(sel.Standing, e)
}

// KnownSections turns the sections of a generation call's KNOWN on (1.3).
var KnownSections = true

// Select picks what the model needs to tell new from known for a turn.
// The starting points are the stored names written in the turn text (and
// names linked to them by a stated identity). For them it shows current
// facts and open obligations and the current values events set. Events and
// views of the open scene are shown. An earlier value, a closed obligation,
// or an event or view outside the scene is shown when the turn recalls it
// (shares words that are uncommon in the chat: earlier holds the text of the
// turns before this one). Shown records bring the records they point to;
// earlier values they replaced are not brought. There is no count limit.
// Generation reads with SelectWithin instead.
func Select(k Known, text string, earlier []string) Selection {
	sel, _ := selectProjected(ProjectKnown(k, StatusEffects(k)), text, earlier, nil, true, false, knownRead{findPairs: true})
	return sel
}

// What a record is shown for, from what goes last when the reading range
// is over its ceiling to what always stays.
const (
	shownKept      = iota // an open obligation, a record kept from someone (hide_from, unaware)
	shownScene            // in the open scene
	shownRecall           // recalled by the turn's words
	shownByName           // a current fact of a name in the turn
	shownOldRecall        // a superseded record recalled by the turn's words
	shownLinked           // pointed to by a shown record or a meaning link
)

const (
	retainProtected = iota
	retainCurrent
	retainCheck
	retainOpenGoal
	retainOther
)

type knownRead struct {
	findPairs bool
	pairs     []ContradictionPair
	// Set only when the normal reading is over budget.
	recent  map[string]bool
	reasons map[string]int
}

// SelectWithin is what a generation call reads: Select under a ceiling on
// the rendered reading range (chars; 0 = none; the critic setting
// known_chars). Under the ceiling it is Select exactly. Over it, a fact
// first stops bringing the event it came from (its "at" stays on its line
// as an id; the event is still shown when it is in the open scene or
// recalled; 11-01: the source events were 17% of what the model read).
// Still over, discard other memories before check pairs, and check pairs
// before current identity and state. Open obligations, standing
// rules and unresolved boundaries can exceed the ceiling. The second result
// counts records omitted from the normal reading.
// (11-09: leaving the source events out under the ceiling too lost 4 of
// 41 references the critic made over 21 stored scenes, so a chat under its
// ceiling reads as before.)
func SelectWithin(k Known, text string, earlier []string, max int) (Selection, int) {
	// what replaced what, the statuses and the current facts are read from all
	// of k: the same for every reading range measured below, whatever is left
	// out, pinned or followed
	p := ProjectKnown(k, StatusEffects(k))
	all, _ := selectProjected(p, text, earlier, nil, true, true, knownRead{findPairs: true})
	if max <= 0 {
		return all, 0
	}
	sup := p.Superseded
	size := func(sel Selection) int { return utf8.RuneCountInString(RenderKnown(sel, sup)) }
	if size(all) <= max {
		return all, 0
	}
	// Only nearby prose supplies recent names; the whole history still
	// supplies word frequencies and the records of those names.
	const recentTurns = 4
	recent := matchNameInText(strings.Join(earlier[len(earlier)-min(len(earlier), recentTurns):], "\n"), false)
	read := knownRead{recent: mentionedNames(k, recent), pairs: all.CheckPairs, reasons: map[string]int{}}
	full, tiers := selectProjected(p, text, earlier, nil, false, true, read)
	reasons := read.reasons
	read.reasons = nil
	fit := full
	if size(full) > max {
		// Exclusions are prefixes of this order. Re-render each probe to
		// account for names, boundaries and effects detached from an event.
		type candidate struct {
			id, pair   string
			tier, turn int
		}
		var candidates []candidate
		for _, m := range k.Memories {
			if tier, ok := tiers[m.ID]; ok && tier != retainProtected {
				candidates = append(candidates, candidate{id: m.ID, tier: tier, turn: m.Turn})
			}
			for i := range m.Effects {
				ref := m.EffectRef(i)
				if tier, ok := tiers[ref]; ok && tier != retainProtected {
					candidates = append(candidates, candidate{id: ref, tier: tier, turn: m.Turn})
				}
			}
		}
		for i, pair := range full.CheckPairs {
			candidates = append(candidates, candidate{pair: pair.ID, tier: retainCheck, turn: -i})
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].tier != candidates[j].tier {
				return candidates[i].tier > candidates[j].tier
			}
			if candidates[i].tier == retainOther && reasons[candidates[i].id] != reasons[candidates[j].id] {
				return reasons[candidates[i].id] > reasons[candidates[j].id]
			}
			return candidates[i].turn < candidates[j].turn
		})
		without := func(n int) Selection {
			exclude, droppedPairs := map[string]bool{}, map[string]bool{}
			for _, c := range candidates[:n] {
				if c.pair != "" {
					droppedPairs[c.pair] = true
				} else {
					exclude[c.id] = true
				}
			}
			trimmed := read
			trimmed.pairs = nil
			for _, pair := range read.pairs {
				if !droppedPairs[pair.ID] && !exclude[pair.ID] {
					trimmed.pairs = append(trimmed.pairs, pair)
				}
			}
			sel, _ := selectProjected(p, text, earlier, exclude, false, true, trimmed)
			return sel
		}
		// Check the end of each tier before cutting into the next. Within
		// a tier, retain the measured fit since detaching effects can
		// increase the size of an intermediate probe.
		for start := 0; start < len(candidates); {
			end := start + 1
			for end < len(candidates) && candidates[end].tier == candidates[start].tier {
				end++
			}
			fit = without(end)
			if size(fit) > max {
				start = end
				continue
			}
			for lo, hi := start+1, end-1; lo <= hi; {
				mid := (lo + hi) / 2
				sel := without(mid)
				if size(sel) <= max {
					fit, hi = sel, mid-1
				} else {
					lo = mid + 1
				}
			}
			break
		}
	}
	shown := make(map[string]bool, len(fit.Memories))
	for _, m := range fit.Memories {
		shown[m.ID] = true
	}
	left := 0
	for _, m := range all.Memories {
		if !shown[m.ID] {
			left++
		}
	}
	return fit, left
}

func mentionedNames(k Known, named func(string) bool) map[string]bool {
	ids := map[string]bool{}
	for _, n := range k.Names {
		if named(n.Name) {
			ids[n.ID] = true
		}
	}
	// Names linked by a stated identity relation.
	for changed := true; changed; {
		changed = false
		for _, r := range k.Relations {
			if ids[r.Name] != ids[r.SameAs] {
				ids[r.Name], ids[r.SameAs] = true, true
				changed = true
			}
		}
	}
	return ids
}

// selectProjected follows a fact's "at" when followAt is set. In a Critic
// request cite also keeps awareness on IDs that the selection only cites.
func selectProjected(p KnownProjection, text string, earlier []string, exclude map[string]bool, followAt, cite bool, read knownRead) (Selection, map[string]int) {
	k := p.known
	sel := Selection{Standing: StandingTargets(k)}
	why := map[string]int{}
	ids := mentionedNames(k, nameInText(text))
	hierarchical := read.recent != nil
	currentNames := map[string]bool{}
	if hierarchical {
		currentNames = mentionedNames(k, matchNameInText(text, false))
		for id := range read.recent {
			currentNames[id] = true
		}
	}
	for _, r := range k.Relations {
		if ids[r.Name] || ids[r.SameAs] {
			ids[r.ID] = true
		}
	}
	sup, partly := p.Superseded, p.PartlyChanged
	sceneID, sceneStart := openScene(k.Scenes)
	// a record names its scene when the model wrote one; otherwise it belongs
	// to the scene open when it was written
	inScene := func(m KnownMemory) bool {
		if sceneID == "" {
			return false
		}
		if m.Scene != "" {
			return m.Scene == sceneID
		}
		return m.Turn >= sceneStart
	}
	var names []string
	for _, n := range k.Names {
		names = append(names, n.Name)
	}
	byID := make(map[string]*KnownMemory, len(k.Memories))
	for i := range k.Memories {
		m := &k.Memories[i]
		byID[m.ID] = m
	}
	// whose value an effect changes: an effect may name the record it
	// changes (M12, or an effect M12.1) instead of the name; that record's
	// subject is followed (a view's is its owner), up to a record already
	// passed
	subjects := map[string]string{}
	subject := func(about string) string {
		passed := map[string]bool{}
		for !passed[about] {
			if s, ok := subjects[about]; ok {
				about = s
				break
			}
			passed[about] = true
			p := strings.SplitN(about, ".", 2)
			m, ok := byID[p[0]]
			if !ok {
				break
			}
			next := m.About
			if len(p) == 2 {
				i, err := strconv.Atoi(p[1])
				if err != nil {
					break
				}
				effect, found := m.EffectAtSlot(i)
				if !found {
					break
				}
				next = effect.About
			} else if m.Kind == "view" && m.Owner != "" {
				next = m.Owner
			}
			if next == "" {
				break
			}
			about = next
		}
		// every record on the way has the same end
		for p := range passed {
			subjects[p] = about
		}
		return about
	}
	involves := func(m Memory) bool {
		if ids[m.About] || ids[m.Owner] || aboutIn(ids, m.About) {
			return true
		}
		for _, s := range m.To {
			if ids[s] {
				return true
			}
		}
		for _, s := range m.SeenBy {
			if ids[s] {
				return true
			}
		}
		if m.Roles != nil {
			for _, l := range [][]string{m.Roles.Actor, m.Roles.Target, m.Roles.Object, m.Roles.Place, m.Roles.Speaker, m.Roles.Listener} {
				for _, s := range l {
					if ids[s] {
						return true
					}
				}
			}
		}
		for _, e := range m.Effects {
			if ids[e.About] || ids[subject(e.About)] || aboutIn(ids, e.About) {
				return true
			}
		}
		return false
	}
	// how common each word is: in how many turns of the chat (this one and
	// the earlier ones; a word the chat uses every turn recalls nothing,
	// KNOWN-DIAG-73), and the words of the records that replaced each earlier
	// one
	words := map[string][]string{}
	var all []string
	nameWord := memoizedNames(names)
	for _, m := range k.Memories {
		ws := m.BodyWords
		if ws == nil {
			ws = Words(m.Body)
		}
		for _, w := range ws {
			if !nameWord(w) {
				words[m.ID] = append(words[m.ID], w)
			}
		}
		all = append(all, words[m.ID]...)
	}
	// which of the records' words are in this text: the text is read once
	// for all of them, not once per word (CAND-91: per-word reading of a
	// long request took 91% of the time)
	inText := map[string]int{}
	countTurns(all, []string{text}, inText)
	// the earlier turns are read once each, for all the words of the stored
	// records that are in this turn together (not each word through every
	// turn): a word is in a turn's text where a turn position starts it
	var df map[string]int
	turnsWith := func(w string) int {
		if df == nil {
			df = map[string]int{}
			var asked []string
			for _, ws := range words {
				for _, x := range ws {
					if _, ok := df[x]; !ok && inText[x] > 0 {
						df[x] = 0
						asked = append(asked, x)
					}
				}
			}
			countTurns(asked, earlier, df)
		}
		return 1 + df[w] // this turn and the earlier ones that have the word
	}
	later := map[string]map[string]bool{}
	forwardWas := forwardWasCheck(k, byID)
	for i := range k.Memories {
		m := &k.Memories[i]
		var replaced []string
		for _, w := range m.Was {
			// an event a fact or view names stays (replaced): its words are
			// not an earlier value's
			if t, ok := byID[w]; !ok || !eventStays(t.Kind, m.Kind) {
				replaced = append(replaced, w)
			}
		}
		for _, e := range m.Effects {
			replaced = append(replaced, e.Was...)
		}
		for _, w := range replaced {
			if forwardWas(i, m, w) {
				continue
			}
			id := strings.SplitN(w, ".", 2)[0]
			if later[id] == nil {
				later[id] = map[string]bool{}
			}
			for _, x := range words[m.ID] {
				later[id][x] = true
			}
		}
	}
	recalls := func(m KnownMemory) bool {
		score := 0.0
		for _, w := range words[m.ID] {
			// an earlier value is recalled by what only it has, not by what
			// the current value repeats
			if later[m.ID][w] || inText[w] == 0 {
				continue
			}
			score += 1 / float64(turnsWith(w))
		}
		return score >= 1
	}
	currentFacts := make(map[string]bool, len(p.CurrentFacts))
	for _, m := range p.CurrentFacts {
		currentFacts[m.ID] = true
	}
	// an obligation still open, and a record someone must not be told of
	// or does not know (its protection), stay whatever brought them; a
	// boundary whose person was since told all of it protects nothing
	guarded := map[string]bool{}
	// Keep an unresolved boundary on a superseded value without bringing
	// back its old carrier just to show who did not know it.
	activeBoundary := map[string]bool{}
	told := toldInFull(k.Awareness)
	for _, a := range k.Awareness {
		if (a.Kind == "hide_from" || a.Kind == "unaware") && !told(a) {
			id, _, _ := strings.Cut(a.Target, ".")
			guarded[id] = true
			if !sup[a.Target] {
				activeBoundary[id] = true
			}
		}
	}
	openGoal := func(m KnownMemory) bool { return goalView(m.Memory) && !sup[m.ID] && !p.ClosedViews[m.ID] }
	openNow := func(m KnownMemory) bool {
		return obligationMode(m.Memory) && currentFacts[m.ID]
	}
	protected := func(m KnownMemory) bool {
		return sel.Standing[m.ID] || openNow(m) || guarded[m.ID]
	}
	picked := map[string]bool{}
	for _, m := range k.Memories {
		current := !sup[m.ID]
		var show bool
		switch m.Kind {
		case "fact":
			show = currentFacts[m.ID] && (involves(m.Memory) || inScene(m))
		case "view":
			show = current && inScene(m) && !p.ClosedViews[m.ID]
		default:
			show = inScene(m)
		}
		if exclude[m.ID] {
			continue
		}
		switch {
		case hierarchical && (sel.Standing[m.ID] || openNow(m) || activeBoundary[m.ID] && !openGoal(m)):
			picked[m.ID], why[m.ID] = true, shownKept
		case show && (openNow(m) || guarded[m.ID]):
			picked[m.ID], why[m.ID] = true, shownKept
		case hierarchical && currentFacts[m.ID] && (m.Mode == "정체" || m.Mode == "상태") &&
			(aboutIn(currentNames, subject(m.About)) || currentNames[subject(m.About)]):
			picked[m.ID], why[m.ID] = true, shownByName
		case show && inScene(m):
			picked[m.ID], why[m.ID] = true, shownScene
		case recalls(m):
			picked[m.ID], why[m.ID] = true, shownRecall
			if !current {
				why[m.ID] = shownOldRecall
			}
			if openNow(m) || guarded[m.ID] {
				why[m.ID] = shownKept
			}
		case show:
			picked[m.ID], why[m.ID] = true, shownByName
		}
	}
	// records the shown ones point to (where a fact came from when followAt,
	// what a view is about, a basis, the obligation an effect closes),
	// followed until nothing is added, and the
	// other end of a meaning link from a record shown for itself (one link,
	// not chains of links). The result does not depend on the stored order.
	direct := map[string]bool{}
	for id := range picked {
		direct[id] = true
	}
	linked := map[string]bool{}
	for changed := true; changed; {
		changed = false
		add := func(ref string) {
			id := strings.SplitN(ref, ".", 2)[0]
			if m, ok := byID[id]; ok && !picked[id] && !exclude[id] {
				picked[id], why[id] = true, shownLinked
				if openNow(*m) || guarded[id] {
					why[id] = shownKept
				}
				changed = true
			}
		}
		for id := range picked {
			m := byID[id].Memory
			if followAt {
				add(m.At)
			}
			add(m.About)
			for _, a := range aboutParts(m.About) {
				add(a)
			}
			if m.Basis != nil {
				add(m.Basis.Ref)
			}
			for _, e := range m.Effects {
				add(e.About)
				for _, a := range aboutParts(e.About) {
					add(a)
				}
			}
		}
		for _, l := range k.Links {
			if linked[l.ID] {
				continue
			}
			from, to := strings.SplitN(l.From, ".", 2)[0], strings.SplitN(l.To, ".", 2)[0]
			if hierarchical && (exclude[from] || exclude[to]) && !guarded[l.ID] {
				continue
			}
			if direct[from] || direct[to] || (hierarchical && guarded[l.ID]) {
				linked[l.ID] = true
				changed = true
				add(l.From)
				add(l.To)
			}
		}
	}
	pairs := read.pairs
	if read.findPairs {
		named := mentionedNames(k, matchNameInText(text, false))
		pairs = contradictionPairs(p, picked, named, currentFacts, subject, openGoal, text, words)
	}
	pairIDs := map[string]bool{}
	for _, pair := range pairs {
		if !exclude[pair.ID] {
			picked[pair.ID], pairIDs[pair.ID] = true, true
			sel.CheckPairs = append(sel.CheckPairs, pair)
		}
	}
	if hierarchical {
		// Effects may target a picked record of any turn, including a
		// later one. Resolve their eligibility from the whole selection.
		for id := range picked {
			ids[id] = true
		}
	}
	source := map[string]bool{} // events whose effects are shown alone
	for _, m := range k.Memories {
		if hierarchical && picked[m.ID] {
			if read.reasons != nil {
				read.reasons[m.ID] = why[m.ID]
			}
			s := subject(m.About)
			switch {
			case openGoal(m):
				why[m.ID] = retainOpenGoal
			case protected(m):
				why[m.ID] = retainProtected
			case currentFacts[m.ID] && (m.Mode == "정체" || m.Mode == "상태") && (currentNames[s] || aboutIn(currentNames, s)):
				why[m.ID] = retainCurrent
			case pairIDs[m.ID]:
				why[m.ID] = retainCheck
			default:
				why[m.ID] = retainOther
			}
		}
		if picked[m.ID] {
			m.Changed = partly[m.ID] // shown with the slots later records changed
			sel.Memories = append(sel.Memories, m)
			ids[m.ID] = true
			if !hierarchical {
				continue
			}
		}
		// an event not shown whole still gives the current values it set and
		// the status it gave a shown obligation; its awareness comes with them
		var currentEffects []KnownEffect
		for i, e := range m.Effects {
			e, keep := sel.knownEffect(e)
			ref := m.EffectRef(i)
			if !keep || sup[ref] || exclude[ref] {
				continue
			}
			s := subject(e.About)
			activeValue := e.Value != "" && (currentNames[s] || aboutIn(currentNames, s))
			// a joint effect (N1+N2) is a value of each member it names (M-64)
			shownValue := e.Value != "" && (ids[e.About] || ids[s] || aboutIn(ids, e.About))
			shownStatus := e.Status != "" && picked[e.About]
			if !activeValue && !shownValue && !shownStatus {
				continue
			}
			if hierarchical {
				switch {
				case protected(m):
					why[ref] = retainProtected
				case activeValue:
					why[ref] = retainCurrent
				default:
					why[ref] = retainOther
				}
			}
			ke := KnownEffect{Ref: ref, Turn: m.Turn, Effect: e}
			if s != e.About {
				ke.Subject = s
			}
			if picked[m.ID] {
				if activeValue && why[m.ID] == retainOther {
					currentEffects = append(currentEffects, ke)
				}
				continue
			}
			sel.Effects = append(sel.Effects, ke)
			source[m.ID] = true
		}
		if len(currentEffects) != 0 {
			// A short event can be the cheapest rendering of its current
			// values because detached effects repeat the turn number.
			detached := Selection{Effects: currentEffects, Standing: sel.Standing}
			whole := Selection{Memories: []KnownMemory{m}, Standing: sel.Standing}
			if utf8.RuneCountInString(RenderKnown(detached, sup)) >= utf8.RuneCountInString(RenderKnown(whole, sup)) {
				why[m.ID] = retainCurrent
			}
		}
	}
	for _, l := range k.Links {
		if linked[l.ID] {
			sel.Links = append(sel.Links, l)
			ids[l.ID] = true
		}
	}
	// names the shown records use, so every id shown has its name
	for _, m := range sel.Memories {
		for _, r := range refsOf(m.Memory) {
			ids[r] = true
		}
	}
	for _, e := range sel.Effects {
		ids[e.About], ids[e.Subject] = true, true
		for _, a := range aboutParts(e.About) {
			ids[a] = true
		}
	}
	// awareness on what is shown, with the names of who knows or must not
	// be told; for a generation call also on a record a shown one cites only
	// by id (its basis, an earlier value it replaced), so a shown record
	// never loses the protection of what it points to
	cited := map[string]bool{}
	if cite {
		for _, m := range sel.Memories {
			refs := append([]string{}, m.Was...)
			for _, e := range m.Effects {
				refs = append(refs, e.Was...)
			}
			if m.Basis != nil {
				refs = append(refs, m.Basis.Ref)
			}
			for _, r := range refs {
				cited[strings.SplitN(r, ".", 2)[0]] = true
			}
		}
		// a value shown on its own line keeps the protection of the
		// earlier value it replaced
		for _, e := range sel.Effects {
			for _, r := range e.Was {
				cited[strings.SplitN(r, ".", 2)[0]] = true
			}
		}
	}
	for _, a := range k.Awareness {
		t, _, _ := strings.Cut(a.Target, ".")
		if ids[t] || source[t] || cited[t] || (hierarchical && guarded[t]) {
			sel.Awareness = append(sel.Awareness, a)
			if hierarchical && guarded[t] {
				ids[t] = true
			}
		}
	}
	for _, a := range sel.Awareness {
		ids[a.Who], ids[a.From] = true, true
	}
	// a name's quote is what tells it from another entity of the same name;
	// a name no other entity has is shown without it
	sameName := map[string]int{}
	for _, n := range k.Names {
		sameName[n.Name]++
	}
	for _, n := range k.Names {
		if ids[n.ID] {
			if sameName[n.Name] < 2 {
				n.Q = ""
			}
			sel.Names = append(sel.Names, n)
		}
	}
	for _, r := range k.Relations {
		if ids[r.ID] {
			sel.Relations = append(sel.Relations, r)
		}
	}
	sel.Scene = sceneID
	if cite && KnownSections {
		sel.Sections = true
		sel.Open = map[string]bool{}
		person := map[string]bool{}
		for _, n := range sel.Names {
			if n.Type == "" || PersonType(n.Type) {
				person[n.ID] = true
			}
		}
		there := map[string]bool{}
		for _, m := range sel.Memories {
			if openNow(m) || openGoal(m) {
				sel.Open[m.ID] = true
			}
			if m.Kind != "event" || !inScene(m) {
				continue
			}
			who := append([]string{}, m.SeenBy...)
			if r := m.Roles; r != nil {
				who = append(append(append(append(who, r.Actor...), r.Target...), r.Speaker...), r.Listener...)
			}
			for _, w := range who {
				if person[w] && !there[w] {
					there[w] = true
					sel.Present = append(sel.Present, w)
				}
			}
		}
	}
	return sel, why
}

const maxCheckPairs, maxCheckPairRunes = 2, 2000

// A cue allows an already visible claim to be highlighted. A pair is a
// prompt reference only; it does not change the claim or its status.
var changeOrNegation = regexp.MustCompile(`(?i)\b(no|not|never|no longer|can't|cannot|won't|\w+n['’]t|instead|rather|wrong|false|chang(e|ed|es|ing)|became|replac(e|ed|es)|renamed|lost|sold|moved|stopped|increased|decreased)\b|아니|않[는았아다고]|없[는었어음다고]|바뀌|바뀐|바꿨|변경|대신|취소|그만|늘었|줄었|もう|ではない|なくな|不再|不是|改为`)

func contradictionPairs(p KnownProjection, picked, named, currentFacts map[string]bool, subject func(string) string,
	openGoal func(KnownMemory) bool, text string, bodyWords map[string][]string) []ContradictionPair {
	if len(named) == 0 {
		return nil
	}
	turnWords := map[string]bool{}
	for _, w := range wordPattern.FindAllString(strings.ToLower(text), -1) {
		turnWords[stem(w)] = true
	}
	cue := changeOrNegation.MatchString(text)
	type match struct {
		pair               ContradictionPair
		slotHits, bodyHits int
	}
	var best []match
	for _, m := range p.known.Memories {
		if (!currentFacts[m.ID] && !openGoal(m)) || (picked[m.ID] && !cue) {
			continue
		}
		about := m.About
		if m.Kind == "view" && m.Owner != "" {
			about = m.Owner
		}
		s := subject(about)
		if !named[s] && !aboutIn(named, s) {
			continue
		}
		var hits []string
		add := func(w string) {
			if len(hits) < 3 && utf8.RuneCountInString(w) <= 80 && !slices.Contains(hits, w) {
				hits = append(hits, w)
			}
		}
		var slotHits, bodyHits int
		for _, w := range wordPattern.FindAllString(strings.ToLower(m.Slot), -1) {
			if w = stem(w); w != "지금" && turnWords[w] {
				slotHits++
				add(w)
			}
		}
		for _, w := range bodyWords[m.ID] {
			w = strings.ToLower(w)
			switch w {
			case "the", "is", "was", "has", "had", "are", "and", "with", "that", "this", "not", "never":
				continue
			}
			if turnWords[w] {
				bodyHits++
				add(w)
			}
		}
		if len(hits) == 0 {
			continue
		}
		pair := ContradictionPair{ID: m.ID, Turn: m.Turn, Overlap: strings.Join(hits, ", ")}
		if CheckPairRunes([]ContradictionPair{pair}) > maxCheckPairRunes {
			continue
		}
		best = append(best, match{pair: pair, slotHits: slotHits, bodyHits: bodyHits})
	}
	sort.SliceStable(best, func(i, j int) bool {
		a, b := best[i], best[j]
		if a.slotHits != b.slotHits {
			return a.slotHits > b.slotHits
		}
		if a.bodyHits != b.bodyHits {
			return a.bodyHits > b.bodyHits
		}
		if a.pair.Turn != b.pair.Turn {
			return a.pair.Turn > b.pair.Turn
		}
		return a.pair.ID < b.pair.ID
	})
	var pairs []ContradictionPair
	for _, m := range best {
		if CheckPairRunes(append(pairs, m.pair)) <= maxCheckPairRunes {
			pairs = append(pairs, m.pair)
		}
		if len(pairs) == maxCheckPairs {
			break
		}
	}
	return pairs
}

// toldInFull reports whether the person a boundary keeps something from has
// since been told all of exactly that. A partial or guessed knowledge,
// another person's, an earlier one, and one of another record or value never
// count, so any doubt keeps the boundary.
func toldInFull(rows []KnownAwareness) func(boundary KnownAwareness) bool {
	latest := map[[2]string]int{}
	for _, a := range rows {
		if a.Kind != "knows" || a.Who == "" || a.Target == "" || a.Partial() {
			continue
		}
		at := [2]string{a.Target, a.Who}
		if t, ok := latest[at]; !ok || a.Turn > t {
			latest[at] = a.Turn
		}
	}
	return func(b KnownAwareness) bool {
		t, ok := latest[[2]string{b.Target, b.Who}]
		return ok && t >= b.Turn
	}
}

// countTurns adds to n[w], for each word, the number of texts it is in. The
// words make one matching automaton (Aho-Corasick over bytes: a UTF-8 word
// found in UTF-8 text is found at character boundaries), and each text is
// read once, byte by byte, whatever it repeats.
func countTurns(words []string, texts []string, n map[string]int) {
	type node struct {
		next map[byte]*node
		fail *node
		word string // a word ending here
		out  *node  // the nearest shorter word ending here (by fail links)
		seen int    // the last text that counted this node's word
	}
	newNode := func() *node { return &node{next: map[byte]*node{}, seen: -1} }
	counted := map[string]bool{}
	root := newNode()
	for _, w := range words {
		at := root
		for i := 0; i < len(w); i++ {
			nx := at.next[w[i]]
			if nx == nil {
				nx = newNode()
				at.next[w[i]] = nx
			}
			at = nx
		}
		at.word = w
	}
	// fail links, breadth first: the longest proper suffix that is a prefix
	queue := []*node{}
	for _, c := range root.next {
		c.fail = root
		queue = append(queue, c)
	}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		for b, c := range at.next {
			f := at.fail
			for f != root && f.next[b] == nil {
				f = f.fail
			}
			if g := f.next[b]; g != nil && g != c {
				c.fail = g
			} else {
				c.fail = root
			}
			if c.fail.word != "" {
				c.out = c.fail
			} else {
				c.out = c.fail.out
			}
			queue = append(queue, c)
		}
	}
	distinct := 0
	for _, w := range words {
		if !counted[w] {
			counted[w] = true
			distinct++
		}
	}
	for ti, t := range texts {
		at, found := root, 0
		for i := 0; i < len(t) && found < distinct; i++ { // a text with every word is done
			for at != root && at.next[t[i]] == nil {
				at = at.fail
			}
			if nx := at.next[t[i]]; nx != nil {
				at = nx
			}
			// every word ending here, once per text; a word already counted
			// in this text has counted the shorter ones after it too
			for m := at; m != nil; m = m.out {
				if m.word == "" {
					continue
				}
				if m.seen == ti {
					break
				}
				m.seen = ti
				n[m.word]++
				found++
			}
		}
	}
}

// openScene reads the scene marks in story order: the scene opened last and
// not closed since, and the turn it opened at. A continue with no open
// scene starts one there.
func openScene(marks []KnownScene) (string, int) {
	ms := append([]KnownScene(nil), marks...)
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].Turn < ms[j].Turn })
	id, start := "", 0
	for _, sc := range ms {
		switch sc.Change {
		case "open":
			id, start = sc.ID, sc.Turn
		case "continue":
			if id == "" {
				id, start = sc.ID, sc.Turn
			}
		case "close":
			if sc.ID == id {
				id = ""
			}
		}
	}
	return id, start
}

// aboutParts lists the subjects of a composite about; nil for a single one
// (which callers already use whole).
func aboutParts(about string) []string {
	if !CompositeAbout(about) {
		return nil
	}
	return SplitAbout(about)
}

// aboutIn reports whether a composite about names one of ids.
func aboutIn(ids map[string]bool, about string) bool {
	for _, a := range aboutParts(about) {
		if ids[a] {
			return true
		}
	}
	return false
}

// refsOf lists the ids a memory refers to (names and records); a composite
// about gives each subject it names.
func refsOf(m Memory) []string {
	out := []string{m.About}
	if parts := aboutParts(m.About); parts != nil {
		out = parts
	}
	out = append(out, m.Owner, m.At)
	out = append(out, m.To...)
	out = append(out, m.SeenBy...)
	if m.Roles != nil {
		for _, l := range [][]string{m.Roles.Actor, m.Roles.Target, m.Roles.Object, m.Roles.Place, m.Roles.Speaker, m.Roles.Listener} {
			out = append(out, l...)
		}
	}
	for _, e := range m.Effects {
		if parts := aboutParts(e.About); parts != nil {
			out = append(out, parts...)
		} else {
			out = append(out, e.About)
		}
	}
	if m.Basis != nil {
		out = append(out, SourceParts(m.Basis.From)...)
	}
	return out
}

var wordPattern = regexp.MustCompile(`[\p{L}\p{N}]+`)

// particles are Korean postpositions stripped from a word's end to get the
// word itself ("거지일" stays, "거지를" -> "거지").
var particles = []string{"에게서", "으로서", "으로써", "이라는", "에서는", "에게는", "까지", "부터", "에서", "에게", "한테", "으로", "보다", "처럼", "마다", "이나", "라는", "은", "는", "이", "가", "을", "를", "에", "의", "와", "과", "도", "만", "로", "께"}

func stem(w string) string {
	for _, p := range particles {
		if strings.HasSuffix(w, p) && len([]rune(w))-len([]rune(p)) >= 2 {
			return strings.TrimSuffix(w, p)
		}
	}
	return w
}

func memoizedNames(names []string) func(string) bool {
	seen := map[string]bool{}
	return func(word string) bool {
		match, ok := seen[word]
		if !ok {
			match = isName(word, names)
			seen[word] = match
		}
		return match
	}
}

func isName(s string, names []string) bool {
	for _, n := range names {
		if n != "" && (strings.Contains(s, n) || strings.Contains(n, s)) {
			return true
		}
	}
	return false
}

// When is when a memory happened as it is read (C12: every memory has a
// date, so later features read dates without error): Text is the time and
// From names where it came from — "time" (its own time), "at" (the time of
// the event it comes from), "turn" (the recorded date of the turn that
// event or the memory itself was written in). Both are empty only when no
// date is known at all (a turn whose passage of days is not known, made
// before 0.0.4).
type When struct {
	Text string `json:"when,omitempty"`
	From string `json:"when_from,omitempty"`
}

// WhenOf gives each memory its When by id: its own time, else the time of
// the event it comes from (at), else that event's recorded date, else its
// own recorded date. Only the memories given are read.
func WhenOf(mems []KnownMemory) map[string]When {
	byID := make(map[string]KnownMemory, len(mems))
	for _, m := range mems {
		byID[m.ID] = m
	}
	out := make(map[string]When, len(mems))
	for _, m := range mems {
		switch {
		case m.Time != "":
			out[m.ID] = When{m.Time, "time"}
		case m.At != "" && byID[m.At].Time != "":
			out[m.ID] = When{byID[m.At].Time, "at"}
		case m.At != "" && byID[m.At].Date != "":
			out[m.ID] = When{byID[m.At].Date, "turn"}
		case m.Date != "":
			out[m.ID] = When{m.Date, "turn"}
		}
	}
	return out
}
