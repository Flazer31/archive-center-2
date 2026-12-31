package store

import (
	"cmp"
	"fmt"
	"maps"
	"math/bits"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

// IsFullKnowledge reports whether a knows row can resolve a knowledge boundary.
// A guessed or rumored knower, a partial extent, or a named part without an
// explicit whole extent is partial awareness: it is kept as written and never
// promoted to full knowledge (M-01; memory.Knows.Partial is the one rule).
func IsFullKnowledge(a memory.KnownAwareness) bool {
	return a.Kind == "knows" && !a.Knows.Partial()
}

// AwarenessPlacement describes the text shown with the record. Zero represents
// a standalone line with its available basis.
type AwarenessPlacement struct {
	Completes       string // absent parent whose protection this line carries
	AlongsideParent bool   // parent is shown separately on the same delivery
	Pinned          bool
	OmitBasis       bool // its source text is muted or unavailable
	omitClosing     bool // delivery checks a goal's closing status separately
}

// AwarenessEvaluator applies the delivery rules to one scoped Known snapshot.
// Pass the snapshot's memory holds so muted basis text and pinned placement
// are evaluated the same way as in Deliver.
type AwarenessEvaluator struct {
	book                 *AwarenessBook
	nameProtection       nameProtector
	relations            map[string]memory.KnownRelation
	links                map[string]memory.KnownLink
	otherWas, invalidWas map[string]map[string]bool
	bodies               map[string]string
	holds                map[string]string
	noAwareness          bool
	hasProtectedPriors   bool
	zeroMu               sync.Mutex
	zero                 map[zeroAwarenessKey]zeroAwareness
	fullPriors           func() priorValueIndex
	blockedPriors        func() priorValueIndex
	groundingPriors      func() map[priorGroundingKey][]priorValue
}

// NewAwarenessEvaluator builds the shared evaluator for a scoped snapshot.
func NewAwarenessEvaluator(k memory.Known, holds map[string]string) *AwarenessEvaluator {
	bodies := deliveryBasisBodies(k, memory.StandingTargets(k), holds)
	return newAwarenessEvaluator(k, awarenessNames(k), bodies, maps.Clone(holds))
}

func newAwarenessEvaluator(k memory.Known, names, bodies, holds map[string]string) *AwarenessEvaluator {
	book, protectedNames, otherWas, invalidWas := deliveryAwarenessBook(k, names, func(ref string) string { return bodies[ref] })
	relations := make(map[string]memory.KnownRelation, len(k.Relations))
	for _, rel := range k.Relations {
		relations[rel.ID] = rel
	}
	links := make(map[string]memory.KnownLink, len(k.Links))
	for _, link := range k.Links {
		links[link.ID] = link
	}
	e := &AwarenessEvaluator{book: book, nameProtection: protectedNames, relations: relations, links: links, otherWas: otherWas, invalidWas: invalidWas, bodies: bodies, holds: holds}
	// Body boundaries can supply awareness even when there are no stored rows.
	e.noAwareness = len(book.aware) == 0 && len(book.secret) == 0 && protectedNames == nil && len(k.BodyBoundaries) == 0
	e.hasProtectedPriors = !e.noAwareness || e.hasMutedOrInvalidPrior()
	e.fullPriors = sync.OnceValue(func() priorValueIndex { return e.indexPriorValues(false) })
	e.blockedPriors = sync.OnceValue(func() priorValueIndex { return e.indexPriorValues(true) })
	e.groundingPriors = sync.OnceValue(e.indexGroundingValues)
	return e
}

func (e *AwarenessEvaluator) hasMutedOrInvalidPrior() bool {
	for _, m := range e.book.byID {
		if m.InvalidKind || e.holds[m.ID] == HoldMute {
			return true
		}
	}
	return false
}

func (e *AwarenessEvaluator) placement(m *memory.KnownMemory, p AwarenessPlacement) AwarenessPlacement {
	p.Pinned = p.Pinned || e.holds[m.ID] == HoldPin
	p.OmitBasis = p.OmitBasis || e.bodies != nil && m.Basis != nil && e.bodies[canonicalReference(m.Basis.Ref)] == ""
	return p
}

// RecordProtection evaluates a memory in the supplied placement. Retained is
// the transport and charging decision used by Deliver. The boolean reports
// whether the ID belongs to the scoped snapshot.
func (e *AwarenessEvaluator) RecordProtection(id string, p AwarenessPlacement) (RecordProtection, bool) {
	m := e.book.byID[canonicalReference(id)]
	if m == nil {
		return RecordProtection{}, false
	}
	protection, _ := e.evaluate(m, p)
	protection.Unresolved = slices.Clone(protection.Unresolved)
	return protection, true
}

// PersonKey resolves public identities while keeping concealed aliases apart.
func (e *AwarenessEvaluator) PersonKey(who string) string { return e.book.PersonKey(who) }

// PersonAwareness projects people's knowledge using the same evaluated rows and
// unresolved boundaries as delivery. People and references use PersonKey.
func (e *AwarenessEvaluator) PersonAwareness(id string, people, references []string, p AwarenessPlacement) (map[string]string, bool) {
	m := e.book.byID[canonicalReference(id)]
	if m == nil {
		return nil, false
	}
	protection, line := e.evaluate(m, p)
	return e.book.PersonAwareness(m.ID, people, references, protection, line.rows), true
}

type zeroAwarenessKey struct {
	id string
	// A projected copy can have different text for protected-name matching.
	named                          *memory.KnownMemory
	pinned, omitBasis, omitClosing bool
}

type zeroAwareness struct {
	protection RecordProtection
	line       recordAwareness
}

func (e *AwarenessEvaluator) evaluate(m *memory.KnownMemory, p AwarenessPlacement) (RecordProtection, recordAwareness) {
	if e.noAwareness {
		return RecordProtection{}, recordAwareness{}
	}
	zero := p == (AwarenessPlacement{}) && e.bodies != nil
	p = e.placement(m, p)
	p.omitClosing = m.Kind == "view"
	if !zero {
		return e.evaluatePlaced(m, p)
	}
	// Delivery can transfer a pin after the standalone protection pass.
	key := zeroAwarenessKey{id: m.ID, pinned: p.Pinned, omitBasis: p.OmitBasis, omitClosing: p.omitClosing}
	if e.nameProtection != nil {
		key.named = m
	}
	e.zeroMu.Lock()
	defer e.zeroMu.Unlock()
	result, found := e.zero[key]
	if !found {
		result.protection, result.line = e.evaluatePlaced(m, p)
		result.protection.Unresolved = slices.Clip(result.protection.Unresolved)
		result.line.rows = slices.Clip(result.line.rows)
		if e.zero == nil {
			e.zero = make(map[zeroAwarenessKey]zeroAwareness)
		}
		e.zero[key] = result
	}
	return result.protection, result.line
}

// Only delivery preparation edits basis text. Redacting Before leaves a
// nonempty quotation, but can change which protected names it carries.
func (e *AwarenessEvaluator) setEffectBasis(ref, body string) {
	e.bodies[ref] = body
	if e.nameProtection != nil {
		clear(e.zero)
		e.blockedPriors = sync.OnceValue(func() priorValueIndex { return e.indexPriorValues(true) })
	}
}

func (e *AwarenessEvaluator) evaluatePlaced(m *memory.KnownMemory, p AwarenessPlacement) (RecordProtection, recordAwareness) {
	protection, line := e.book.deliveryRecordProtection(m.ID, p)
	e.protectNamedCoordinate(m.ID, m, nil, p, &protection, &line)
	return protection, line
}

func (e *AwarenessEvaluator) protectNamedCoordinate(id string, m *memory.KnownMemory, effect *memory.Effect, p AwarenessPlacement, protection *RecordProtection, line *recordAwareness) {
	rows := line.rows
	if e.nameProtection != nil && p.OmitBasis {
		rows = slices.Concat(rows, protection.Unresolved)
	}
	named := e.nameProtection.boundaries(m, rows)
	if effect != nil {
		// Delta is omitted from the record's document text, but detail
		// can render it on the exact effect coordinate.
		named = slices.Concat(named, e.nameProtection.boundaries(
			&memory.KnownMemory{Memory: memory.Memory{About: effect.About, Body: effect.Delta}}, nil))
	}
	if len(named) != 0 {
		protection.Retained = true
		protection.Unresolved = distinctAwareness(append(protection.Unresolved, named...))
		conflicts := e.book.conflictingKnowledge(id, p, protection.Unresolved, line.rows)
		line.rows = slices.DeleteFunc(slices.Clone(line.rows), conflicts)
		line.beforeWas = slices.DeleteFunc(slices.Clone(line.beforeWas), conflicts)
	}
}

// A was edge can carry a restriction without authorizing the earlier text.
func (e *AwarenessEvaluator) canQuoteWas(m *memory.KnownMemory, refs memory.Refs, audience RecordProtection) bool {
	for _, ref := range refs {
		ref = canonicalReference(ref)
		id, _, _ := strings.Cut(ref, ".")
		prior := e.book.byID[id]
		if prior == nil || prior.Turn > m.Turn || !e.canQuotePrior(prior, audience) ||
			e.book.otherWas[m.ID][id] || e.book.invalidDirectWas[m.ID][ref] {
			return false
		}
	}
	return true
}

func (e *AwarenessEvaluator) canQuotePrior(prior *memory.KnownMemory, audience RecordProtection) bool {
	if prior.InvalidKind || e.holds[prior.ID] == HoldMute {
		return false
	}
	p, _ := e.evaluate(prior, AwarenessPlacement{})
	return !p.Retained || audience.Retained && sameBoundary(p.Unresolved, audience.Unresolved)
}

func (e *AwarenessEvaluator) canQuotePriorRef(prior *memory.KnownMemory, ref string, audience RecordProtection) bool {
	if ref == prior.ID {
		return e.canQuotePrior(prior, audience)
	}
	if prior.InvalidKind || e.holds[prior.ID] == HoldMute {
		return false
	}
	p, ok := e.Project(ref, nil, nil, AwarenessPlacement{})
	return ok && (!p.Protection.Retained || audience.Retained && sameBoundary(p.Protection.Unresolved, audience.Unresolved))
}

type priorValue struct {
	record *memory.KnownMemory
	ref    string
	about  string
	raw    string
	text   string
}

type priorValueKey struct{ subject, slot string }

type priorGroundingKey struct {
	priorValueKey
	text string
}

type priorValueIndex struct {
	values, memberValues map[priorValueKey][]priorValue
	literals, slotValues map[string][]priorValue
	allLiterals          []priorValue
}

func priorSlot(slot string) string {
	return memory.NormalizeMemorySlot(strings.ToLower(strings.TrimSpace(slot)))
}

func (e *AwarenessEvaluator) eachPriorValue(add func(*memory.KnownMemory, string, string, string, string)) {
	for _, prior := range e.book.byID {
		if prior.Kind == "fact" || prior.Slot != "" {
			add(prior, prior.ID, prior.About, prior.Slot, prior.Body)
		}
		for i, effect := range prior.Effects {
			add(prior, prior.EffectRef(i), effect.About, effect.Slot, effect.Value)
		}
	}
}

func (e *AwarenessEvaluator) indexPriorValues(blockedOnly bool) priorValueIndex {
	index := priorValueIndex{
		values: make(map[priorValueKey][]priorValue), memberValues: make(map[priorValueKey][]priorValue),
		literals: make(map[string][]priorValue), slotValues: make(map[string][]priorValue),
	}
	e.eachPriorValue(func(m *memory.KnownMemory, ref, subject, slot, value string) {
		if blockedOnly && e.canQuotePrior(m, RecordProtection{}) &&
			(ref == m.ID || e.canQuotePriorRef(m, ref, RecordProtection{})) {
			return
		}
		canonical, members := e.priorSubjectKeys(subject)
		key := priorValueKey{canonical, priorSlot(slot)}
		prior := priorValue{record: m, ref: ref, about: subject, raw: value, text: normalForm(value)}
		if refKey := e.priorSubjectKey(ref); refKey != "" && refKey != canonical && !slices.Contains(members, refKey) {
			members = append(members, refKey)
		}
		index.values[key] = append(index.values[key], prior)
		index.slotValues[key.slot] = append(index.slotValues[key.slot], prior)
		for _, member := range members {
			memberKey := priorValueKey{member, key.slot}
			index.memberValues[memberKey] = append(index.memberValues[memberKey], prior)
		}
		if utf8.RuneCountInString(prior.text) >= 4 {
			index.allLiterals = append(index.allLiterals, prior)
			index.literals[canonical] = append(index.literals[canonical], prior)
			for _, member := range members {
				if member != canonical {
					index.literals[member] = append(index.literals[member], prior)
				}
			}
		}
	})
	return index
}

// Grounding only needs the exact coordinate and Before text. Index that text
// too so one blocked value in a popular slot cannot trigger repeated scans.
func (e *AwarenessEvaluator) indexGroundingValues() map[priorGroundingKey][]priorValue {
	values := make(map[priorGroundingKey][]priorValue)
	e.eachPriorValue(func(m *memory.KnownMemory, ref, subject, slot, value string) {
		text := normalForm(value)
		if text == "" {
			return
		}
		canonical, _ := e.priorSubjectKeys(subject)
		key := priorGroundingKey{priorValueKey{canonical, priorSlot(slot)}, text}
		values[key] = append(values[key], priorValue{record: m, ref: ref, raw: value, text: text})
	})
	return values
}

func (e *AwarenessEvaluator) priorSubjectKey(subject string) string {
	return e.PersonKey(canonicalReference(subject))
}

func (e *AwarenessEvaluator) priorSubjectKeys(about string) (canonical string, members []string) {
	if !memory.CompositeAbout(about) {
		key := e.priorSubjectKey(about)
		if key != "" {
			members = []string{key}
		}
		return key, members
	}
	for _, part := range memory.AboutMembers(about) {
		if key := e.priorSubjectKey(part); key != "" {
			members = append(members, key)
		}
	}
	slices.Sort(members)
	members = slices.Compact(members)
	return strings.Join(members, "\x1f"), members
}

func containsPriorLiteral(text, literal string) bool {
	unspaced := func(r rune) bool { return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana) }
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	first, size := utf8.DecodeRuneInString(literal)
	last, _ := utf8.DecodeLastRuneInString(literal)
	for offset := 0; size > 0 && offset < len(text); {
		i := strings.Index(text[offset:], literal)
		if i < 0 {
			return false
		}
		start := offset + i
		end := start + len(literal)
		left, _ := utf8.DecodeLastRuneInString(text[:start])
		right, _ := utf8.DecodeRuneInString(text[end:])
		before := start == 0 || !word(left) || unspaced(left) || unspaced(first)
		after := end == len(text) || !word(right) || unspaced(right) || unspaced(last) ||
			unicode.Is(unicode.Hangul, last) || unicode.Is(unicode.Hangul, right)
		if unicode.IsDigit(first) && (left == ',' || left == '.') {
			digit, _ := utf8.DecodeLastRuneInString(text[:start-1])
			before = !unicode.IsDigit(digit)
		}
		if unicode.IsDigit(last) && (right == ',' || right == '.') {
			digit, _ := utf8.DecodeRuneInString(text[end+1:])
			after = !unicode.IsDigit(digit)
		}
		if before && after {
			return true
		}
		offset = start + size // The next occurrence may overlap this one.
	}
	return false
}

func (e *AwarenessEvaluator) beforeAllowed(m *memory.KnownMemory, effect memory.Effect, audience RecordProtection, roles ...*SpoilerRole) bool {
	refs := effect.Was
	if len(refs) == 0 {
		refs = m.Was
	}
	role := firstSpoilerRole(roles)
	if !e.canQuoteWas(m, refs, audience) || role != nil && slices.ContainsFunc(refs, role.hiddenReference) {
		return false
	}
	if effect.Before == "" && effect.Delta == "" || role == nil && !e.hasProtectedPriors {
		return true
	}
	// Legacy effects can repeat prior values without a was edge.
	lookup := e.blockedPriors
	if role != nil {
		lookup = e.fullPriors
	}
	priors := lookup()
	currentRef := m.ID
	if effect.EffectUID > 0 {
		currentRef = fmt.Sprintf("%s.%d", m.ID, effect.EffectUID)
	} else {
		for i, candidate := range m.Effects {
			if reflect.DeepEqual(candidate, effect) {
				currentRef = m.EffectRef(i)
				break
			}
		}
	}
	skip := func(prior priorValue) bool {
		return prior.record.Turn > m.Turn || prior.ref == currentRef ||
			prior.record.ID == m.ID && prior.ref == m.ID
	}
	// The parent line collects its siblings' boundaries. Only the current
	// effect's own placement can authorize quoting a sibling.
	currentAudience := sync.OnceValue(func() RecordProtection {
		if currentRef == m.ID {
			return RecordProtection{}
		}
		p, _ := e.Project(currentRef, nil, nil, AwarenessPlacement{})
		return p.Protection
	})
	blocked := func(prior priorValue) bool {
		if skip(prior) {
			return false
		}
		visibleTo := audience
		if prior.record.ID == m.ID {
			visibleTo = currentAudience()
		} else if prior.ref != prior.record.ID && !e.canQuotePrior(prior.record, audience) {
			return true
		}
		return !e.canQuotePriorRef(prior.record, prior.ref, visibleTo) ||
			role != nil && (!role.AllowsTargetMeta(prior.ref) || role.hiddenSubject(prior.about))
	}
	canonical, members := e.priorSubjectKeys(effect.About)
	before, delta := normalForm(effect.Before), normalForm(effect.Delta)
	matches := func(prior priorValue) bool {
		return (containsPriorLiteral(before, prior.text) || containsPriorLiteral(delta, prior.text)) && blocked(prior)
	}
	if canonical == "" && slices.ContainsFunc(priors.allLiterals, matches) ||
		slices.ContainsFunc(priors.literals[canonical], matches) ||
		(canonical != "" && slices.ContainsFunc(priors.literals[""], matches)) {
		return false
	}
	for _, member := range members {
		if member != canonical && slices.ContainsFunc(priors.literals[member], matches) {
			return false
		}
	}
	// An exact coordinate can carry short values and paraphrases. A visible
	// predecessor can ground Before after literal leakage is ruled out. A
	// delta must also agree with that predecessor as a stored quantity.
	key := priorValueKey{canonical, priorSlot(effect.Slot)}
	matchesGround := func(prior priorValue) bool {
		return before != "" && prior.text == before &&
			(delta == "" || memory.ExactNumericContinuity(prior.raw, effect.Before, effect.Value, effect.Delta))
	}
	var hasBlocked, grounded bool
	for _, prior := range priors.values[key] {
		if skip(prior) {
			continue
		}
		if blocked(prior) {
			hasBlocked = true
			if prior.text != "" && (before == prior.text || delta == prior.text ||
				containsPriorLiteral(before, prior.text) || containsPriorLiteral(delta, prior.text)) {
				return false
			}
		} else if role != nil && matchesGround(prior) {
			grounded = true
		}
	}
	// Overlapping subjects can disclose a short literal without sharing the
	// exact coordinate. Only literal matches block these historical fields.
	blockedLiteral := func(prior priorValue) bool {
		return prior.text != "" && (before == prior.text || delta == prior.text ||
			containsPriorLiteral(before, prior.text) || containsPriorLiteral(delta, prior.text)) && blocked(prior)
	}
	for _, member := range members {
		if slices.ContainsFunc(priors.memberValues[priorValueKey{member, key.slot}], blockedLiteral) {
			return false
		}
	}
	if canonical == "" && slices.ContainsFunc(priors.slotValues[key.slot], blockedLiteral) ||
		canonical != "" && slices.ContainsFunc(priors.values[priorValueKey{"", key.slot}], blockedLiteral) {
		return false
	}
	if !hasBlocked || role != nil {
		return !hasBlocked || grounded
	}
	if before == "" {
		return false
	}
	return slices.ContainsFunc(e.groundingPriors()[priorGroundingKey{key, before}], func(prior priorValue) bool {
		return !skip(prior) && matchesGround(prior) && !blocked(prior)
	})
}

// AwarenessBook indexes one active, alias-hydrated Known snapshot. The caller
// should keep the snapshot immutable while using the book.
type AwarenessBook struct {
	full         *AwarenessBook // delivery's unfiltered snapshot, when relations were removed
	names        map[string]string
	aware        map[string][]memory.KnownAwareness
	secret       map[string]bool
	byID         map[string]*memory.KnownMemory
	carried      map[string][]string
	secretBelow  map[string][]string
	atChildren   map[string][]string
	jobQuotes    map[jobQuoteKey][]string
	jobSecrets   map[int64][]jobSecret
	retiredLinks map[string][]retiredSourceLink
	closed       map[string]memory.StatusEffect
	// otherWas: sources named only by rejected was edges; they carry no
	// inherited awareness. invalidDirectWas validates formerly's direct edge.
	otherWas            map[string]map[string]bool
	invalidDirectWas    map[string]map[string]bool
	retiredBases        map[string][]memory.KnownAwareness
	whoKey              func(string) string
	protectObjectForJob objectProtector
	// objectOrigins is the same protector naming the boundary each row it
	// moves onto a record comes from, read only by RecordProvenance (the
	// exact fact or body boundary that matched, not one holding equal rows).
	objectOrigins objectOriginProtector

	// mu serializes graph evaluations, which share memo. memo holds results
	// that read no record from an outer route (see awarenessEval).
	mu       sync.Mutex
	memo     map[awarenessMemoKey]*awarenessMemo
	keys     map[string]int
	uncached bool // evaluate without memo (reference traversal)
	computed int  // memoized calls evaluated, not reused

	// limits, when set, replaces awarenessScratchVariants and
	// awarenessOverflowBudget.
	limits *awarenessLimits
}

// awarenessLimits replaces the per-traversal variant and overflow limits.
type awarenessLimits struct{ variants, overflow int }

type jobQuoteKey struct {
	job  int64
	turn int
	q    string
}

func obligationQuoteKey(m *memory.KnownMemory) (jobQuoteKey, bool) {
	q := strings.TrimSpace(m.Q)
	if m.Kind != "fact" || q == "" {
		return jobQuoteKey{}, false
	}
	if m.Job > 0 {
		return jobQuoteKey{job: m.Job, q: q}, true
	}
	return jobQuoteKey{turn: m.Turn, q: q}, m.Job == 0 && m.Turn > 0
}

func NewAwarenessBook(k memory.Known) *AwarenessBook {
	otherWas, invalidDirectWas := memory.InvalidWasEdges(k)
	b := &AwarenessBook{
		names:            awarenessNames(k),
		aware:            make(map[string][]memory.KnownAwareness),
		secret:           make(map[string]bool),
		byID:             make(map[string]*memory.KnownMemory, len(k.Memories)),
		carried:          make(map[string][]string),
		secretBelow:      make(map[string][]string),
		atChildren:       make(map[string][]string),
		jobQuotes:        make(map[jobQuoteKey][]string),
		retiredLinks:     make(map[string][]retiredSourceLink),
		closed:           memory.StatusEffects(k),
		otherWas:         otherWas,
		invalidDirectWas: invalidDirectWas,
	}
	var retired []memory.KnownAwareness
	for _, a := range k.Awareness {
		a.Target, a.Ref = canonicalReference(a.Target), canonicalReference(a.Ref)
		if a.Kind == retiredSourceKind {
			if id, ok := strings.CutPrefix(a.Target, retiredBasisPrefix); ok {
				id = canonicalReference(id)
				b.retiredLinks[id] = append(b.retiredLinks[id], retiredSourceLink{a.Ref, a.Part, a.Turn})
			}
			continue
		}
		if a.Kind == retiredBasisKind {
			retired = append(retired, a)
			continue
		}
		b.aware[a.Target] = append(b.aware[a.Target], a)
		if isAwarenessBoundary(a) {
			b.secret[a.Target] = true
		}
	}
	publicIDs := awarenessPublicIDs(k, b.aware, b.names)
	b.whoKey = awarenessWhoKey(b.names, publicIDs)
	for i := range k.Memories {
		m := &k.Memories[i]
		b.byID[m.ID] = m
		if key, ok := obligationQuoteKey(m); ok {
			b.jobQuotes[key] = append(b.jobQuotes[key], m.ID)
		}
		refs := []string{m.ID}
		for i := range m.Effects {
			ref := m.EffectRef(i)
			refs = append(refs, ref)
			b.carried[ref] = []string{m.ID, ref}
		}
		b.carried[m.ID] = refs
		if m.At != "" {
			at, _, _ := strings.Cut(canonicalReference(m.At), ".")
			b.atChildren[at] = append(b.atChildren[at], m.ID)
			if slices.ContainsFunc(refs, func(ref string) bool { return b.secret[ref] }) {
				b.secretBelow[at] = append(b.secretBelow[at], m.ID)
			}
		}
	}
	if len(retired) != 0 {
		b.indexRetiredBases(k, retired)
	}
	b.indexJobSecrets(k)
	objectOrigins := secretObjectProtectionWithOrigins(k, b.aware, b.whoKey, publicIDs)
	b.objectOrigins = objectOrigins
	b.protectObjectForJob = func(m *memory.KnownMemory, sourceJob int64, own []memory.KnownAwareness, secret bool) ([]memory.KnownAwareness, bool) {
		return objectOrigins(m, sourceJob, own, secret, nil)
	}
	return b
}

func (b *AwarenessBook) indexRetiredBases(k memory.Known, retired []memory.KnownAwareness) {
	type boundaryKey struct {
		turn         int
		subject, who string
	}
	active := map[boundaryKey]memory.KnownAwareness{}
	for _, m := range k.Memories {
		if m.Kind != "fact" || !b.secret[m.ID] {
			continue
		}
		subject := basisSubjectKey(m.Memory)
		if subject == "" {
			continue
		}
		rows := b.aware[m.ID]
		turns := fullKnowledgeTurns(rows, b.whoKey)
		for _, a := range rows {
			who := b.whoKey(a.Who)
			if a.Turn == m.Turn && isAwarenessBoundary(a) && !resolvesBoundary(turns, m.ID, who, a) {
				key := boundaryKey{m.Turn, subject, who}
				if _, exists := active[key]; !exists {
					active[key] = a
				}
			}
		}
	}
	b.retiredBases = make(map[string][]memory.KnownAwareness)
	for _, mark := range retired {
		ref, ok := strings.CutPrefix(mark.Target, retiredBasisPrefix)
		if a, found := active[boundaryKey{mark.Turn, mark.Part, b.whoKey(mark.Who)}]; ok && found {
			ref = canonicalReference(ref)
			a.Target = ref
			if !slices.Contains(b.retiredBases[ref], a) {
				b.retiredBases[ref] = append(b.retiredBases[ref], a)
			}
		}
	}
}

// jobSecret is one secret a job recorded about a person: a fact with an
// unresolved audience boundary, or a pregnancy body boundary. An obligation
// of the same job that is about the person and the secret's content keeps it
// (1.11 J343: a promise to the pregnant person not to tell her partner).
type jobSecret struct {
	id        string   // the fact; empty for a body boundary
	subjects  []string // whoKeys of the person the secret is about
	names     []string // their names, for a mention in the obligation
	text      string   // the fact's body and quote
	pregnancy bool
	rows      []memory.KnownAwareness
}

func (b *AwarenessBook) indexJobSecrets(k memory.Known) {
	if len(b.secret) == 0 && len(k.BodyBoundaries) == 0 {
		return
	}
	b.jobSecrets = make(map[int64][]jobSecret)
	namesOf := func(subjects []string) []string {
		var out []string
		for id, name := range b.names {
			if utf8.RuneCountInString(name) >= 2 && slices.Contains(subjects, b.whoKey(id)) && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
		slices.Sort(out)
		return out
	}
	for i := range k.Memories {
		sec := &k.Memories[i]
		if sec.Kind != "fact" || !slices.ContainsFunc(b.refs(sec.ID), func(ref string) bool { return b.secret[ref] }) {
			continue
		}
		var rows []memory.KnownAwareness
		for _, ref := range b.refs(sec.ID) {
			rows = append(rows, b.aware[ref]...)
		}
		rows = b.appendUnresolved(nil, rows)
		subjects := b.aboutKeys(sec.About)
		if len(rows) == 0 || len(subjects) == 0 {
			continue
		}
		b.jobSecrets[sec.Job] = append(b.jobSecrets[sec.Job], jobSecret{
			id: sec.ID, subjects: subjects, names: namesOf(subjects), text: sec.Body + " " + sec.Q,
			pregnancy: pregnancyTopic(sec.Body), rows: rows,
		})
	}
	if len(k.BodyBoundaries) == 0 {
		return
	}
	turns, public := pregnancyKnowledgeTurns(k, b.aware, b.whoKey)
	for _, body := range k.BodyBoundaries {
		subject := b.whoKey(body.Who)
		target := pregnancyAwarenessTarget(subject, body.EpisodeID)
		var rows []memory.KnownAwareness
		for _, a := range body.Awareness {
			if isAwarenessBoundary(a) && public[target] <= a.Turn && turns[knowledgeCoordinate{target, b.whoKey(a.Who)}] <= a.Turn {
				a.Target = target
				rows = append(rows, a)
			}
		}
		if len(rows) > 0 && subject != "" {
			subjects := []string{subject}
			b.jobSecrets[body.Job] = append(b.jobSecrets[body.Job], jobSecret{
				subjects: subjects, names: namesOf(subjects), pregnancy: true, rows: rows,
			})
		}
	}
}

// obligationSecrets gives the boundaries of the same job's secrets that
// obligation m keeps: m links to the secret's subject or explicitly targets
// its concealed audience, and states the secret's content. A pregnancy secret
// may also be paraphrased in a promise to conceal it from that audience.
// The secrets are read directly from the index: a bounded pass with no recursion.
func (e *awarenessEval) obligationSecrets(m *memory.KnownMemory, words []string) []memory.KnownAwareness {
	b := e.b
	secrets := b.jobSecrets[m.Job]
	if m.Job <= 0 || len(secrets) == 0 {
		return nil
	}
	holders := b.aboutKeys(m.About)
	var linked []string
	for _, to := range m.To {
		if key := b.whoKey(to); key != "" && !slices.Contains(linked, key) {
			linked = append(linked, key)
		}
	}
	text := m.Body + " " + m.Q
	pregnancy := pregnancyTopic(text)
	conceals := concealmentCue.MatchString(text)
	var out []memory.KnownAwareness
	for _, sec := range secrets {
		targetsBoundary := conceals && slices.ContainsFunc(sec.rows, func(a memory.KnownAwareness) bool {
			if !isAwarenessBoundary(a) {
				return false
			}
			who := b.whoKey(a.Who)
			if slices.Contains(linked, who) || mentions(text, a.Who) {
				return true
			}
			for id, name := range b.names {
				if b.whoKey(id) == who && mentions(text, name) {
					return true
				}
			}
			return false
		})
		// A holder's own secret is read through the same quote or event
		// (obligationSiblings), unless the obligation explicitly targets its audience.
		if sec.id == m.ID || !targetsBoundary && slices.ContainsFunc(sec.subjects, func(s string) bool { return slices.Contains(holders, s) }) {
			continue
		}
		if !targetsBoundary && !slices.ContainsFunc(sec.subjects, func(s string) bool { return slices.Contains(linked, s) }) &&
			!slices.ContainsFunc(sec.names, func(name string) bool { return mentions(text, name) }) {
			continue
		}
		content := sec.pregnancy && (pregnancy || targetsBoundary)
		if !content && sec.text != "" && len(words) > 0 {
			// Count canonical words only once even when their raw and
			// particle-stripped forms both appear in the intersection.
			shared := map[string]bool{}
			for _, w := range b.obligationContentWords(sec.text) {
				if slices.Contains(words, w) {
					key := w
					for {
						stems := memory.Words(key)
						if len(stems) != 1 || stems[0] == key {
							break
						}
						key = stems[0]
					}
					shared[key] = true
				}
			}
			content = len(shared) >= 2 || len(shared) >= 1 && conceals
		}
		if !content {
			continue
		}
		for _, a := range sec.rows {
			// The person the secret is about is not hidden from it, unless the
			// story says she does not know it herself (M-12: an unaware
			// pregnancy a doctor keeps): the knower is read apart from the
			// subject, and her own unaware stays.
			if !slices.Contains(sec.subjects, b.whoKey(a.Who)) || a.Kind == "unaware" {
				out = append(out, a)
			}
		}
	}
	return out
}

func isAwarenessBoundary(a memory.KnownAwareness) bool {
	return a.Kind == "hide_from" || a.Kind == "unaware"
}

func awarenessNames(k memory.Known) map[string]string {
	names := make(map[string]string, len(k.Names))
	for _, n := range k.Names {
		names[n.ID] = strings.TrimSpace(n.Name)
	}
	return names
}

func awarenessPublicIDs(k memory.Known, aware map[string][]memory.KnownAwareness, names map[string]string) map[string]string {
	var links []bodyLink
	for _, r := range k.Relations {
		switch how := strings.ToLower(strings.TrimSpace(r.How)); how {
		case "alias", "true_name", "disguise":
			if !slices.ContainsFunc(aware[r.ID], isAwarenessBoundary) && names[r.Name] != "" && names[r.SameAs] != "" {
				links = append(links, bodyLink{r.Name, r.SameAs, how})
			}
		}
	}
	return bodySets(nil, links)
}

func awarenessWhoKey(names, publicIDs map[string]string) func(string) string {
	key := func(id string) string {
		return cmp.Or(publicIDs[id], id)
	}
	literals := make(map[string]string, len(names))
	ambiguous := make(map[string]bool)
	for id, name := range names {
		if old, ok := literals[name]; ok && old != key(id) {
			ambiguous[name] = true
		} else {
			literals[name] = key(id)
		}
	}
	return func(who string) string {
		who = strings.TrimSpace(who)
		canonical := canonicalReference(who)
		if _, ok := names[who]; ok {
			return key(who)
		}
		if _, ok := names[canonical]; ok {
			return key(canonical)
		}
		if canonical, ok := literals[who]; ok && !ambiguous[who] {
			return canonical
		}
		if _, isName := detailID(canonical, 'N'); isName {
			return key(canonical)
		}
		return canonical
	}
}

// awarenessAboutParts are the subjects a joint about names, read by
// memory.SplitAbout as every reader reads them (M-09): "N1+N2" names both
// as "N1,N2" does, so a secret about two people never reads as about no
// one. nil unless about is composite and every part is a known name (a
// single about is read by the caller).
func awarenessAboutParts(about string, names map[string]string) []string {
	if !memory.CompositeAbout(about) {
		return nil
	}
	parts := memory.AboutMembers(about)
	if len(parts) == 0 {
		return nil
	}
	for i, part := range parts {
		canonical := canonicalReference(part)
		if strings.TrimSpace(names[canonical]) == "" {
			return nil
		}
		parts[i] = canonical
	}
	return parts
}

func (b *AwarenessBook) aboutKeys(about string) []string {
	if parts := awarenessAboutParts(about, b.names); len(parts) > 0 {
		keys := parts[:0]
		for _, part := range parts {
			if key := b.whoKey(part); key != "" && !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
		return keys
	}
	if key := b.whoKey(about); key != "" {
		return []string{key}
	}
	return nil
}

type knowledgeCoordinate struct{ target, who string }

// fullKnowledgeTurns indexes the latest full knowledge by record and person.
func fullKnowledgeTurns(rows []memory.KnownAwareness, whoKey func(string) string) map[knowledgeCoordinate]int {
	var turns map[knowledgeCoordinate]int
	for _, a := range rows {
		if IsFullKnowledge(a) {
			key := knowledgeCoordinate{a.Target, whoKey(a.Who)}
			if turns == nil {
				turns = make(map[knowledgeCoordinate]int)
			}
			if old, ok := turns[key]; !ok || old < a.Turn {
				turns[key] = a.Turn
			}
		}
	}
	return turns
}

func resolvesBoundary(turns map[knowledgeCoordinate]int, target, who string, hidden memory.KnownAwareness) bool {
	if hidden.Who == unresolvedSecret {
		return false
	}
	turn, ok := turns[knowledgeCoordinate{target, who}]
	return ok && turn >= hidden.Turn
}

func (b *AwarenessBook) refs(id string) []string {
	id = canonicalReference(id)
	if refs := b.carried[id]; len(refs) > 0 {
		return refs
	}
	return []string{id}
}

func (b *AwarenessBook) protect(refs []string, rows []memory.KnownAwareness, secret bool) ([]memory.KnownAwareness, bool) {
	for _, ref := range refs {
		rows = append(rows, b.aware[ref]...)
		secret = secret || b.secret[ref]
	}
	return rows, secret
}

// The path is shared only by ancestors of the current edge. A second route
// to the same record can select another effect or apply another audience rule.
type awarenessPath map[string]bool

// awarenessEval is one top-level traversal of the protection graph. A
// memoized call records every path read it depends on: deps were absent
// (including the records it entered itself) and blocked were present from an
// outer route. A stored result is reused only when the current path answers
// all of those reads the same way, so a reused result equals the traversal it
// replaces. Results with no blocked read stay on the book; the others hold
// only for this traversal. Only a traversal past awarenessOverflowBudget
// takes a covering result, which can add boundaries but never drops one.
type awarenessEval struct {
	b        *AwarenessBook
	path     awarenessPath
	onPath   awarenessKeys
	root     awarenessKeys // the path the traversal started from
	order    map[int]int   // entry sequence of keys this traversal entered
	seq      int
	frames   []*awarenessFrame
	scratch  map[awarenessMemoKey][]*awarenessMemo
	overflow int // calls evaluated after their key ran out of variants
	uncache  bool

	// cover holds this traversal's root-only results (see coverFor); settled
	// marks those that reached their fixed point. pass is set while one runs.
	cover   map[awarenessMemoKey]*awarenessMemo
	settled map[awarenessMemoKey]bool
	pass    *awarenessCoverPass
}

// awarenessCoverPass is one round of a cover fixed point: each call it
// reaches is evaluated once; a call met again reads the last round's value.
type awarenessCoverPass struct {
	active, done map[awarenessMemoKey]bool
	changed      bool
}

type awarenessFrame struct {
	start         int
	deps, blocked awarenessKeys
	covered       bool // used a covering result (see covering)
}

type awarenessMemo struct {
	rows          []memory.KnownAwareness
	secret        bool
	deps, blocked awarenessKeys
	covered       bool
	parts         []wasPart // a replaced record's walk (see wasWalk)
}

// awarenessKeys is a set of path keys interned by AwarenessBook.keyIndex.
type awarenessKeys []uint64

func (s awarenessKeys) has(i int) bool {
	w := i >> 6
	return w < len(s) && s[w]&(1<<(uint(i)&63)) != 0
}

func (s *awarenessKeys) add(i int) {
	w := i >> 6
	for len(*s) <= w {
		*s = append(*s, 0)
	}
	(*s)[w] |= 1 << (uint(i) & 63)
}

func (s *awarenessKeys) remove(i int) {
	if w := i >> 6; w < len(*s) {
		(*s)[w] &^= 1 << (uint(i) & 63)
	}
}

func (s *awarenessKeys) union(o awarenessKeys) {
	for len(*s) < len(o) {
		*s = append(*s, 0)
	}
	for w, x := range o {
		(*s)[w] |= x
	}
}

func (s awarenessKeys) meets(o awarenessKeys) bool {
	for w := range min(len(s), len(o)) {
		if s[w]&o[w] != 0 {
			return true
		}
	}
	return false
}

func (s awarenessKeys) within(o awarenessKeys) bool {
	for w, x := range s {
		if w >= len(o) {
			if x != 0 {
				return false
			}
		} else if x&^o[w] != 0 {
			return false
		}
	}
	return true
}

// without returns the keys of s that are not in o.
func (s awarenessKeys) without(o awarenessKeys) awarenessKeys {
	out := slices.Clone(s)
	for w := range min(len(out), len(o)) {
		out[w] &^= o[w]
	}
	return out
}

func (s awarenessKeys) empty() bool {
	for _, x := range s {
		if x != 0 {
			return false
		}
	}
	return true
}

func (s awarenessKeys) each(f func(int)) {
	for w, x := range s {
		for x != 0 {
			f(w<<6 + bits.TrailingZeros64(x))
			x &= x - 1
		}
	}
}

func (b *AwarenessBook) keyIndex(key string) int {
	i, ok := b.keys[key]
	if !ok {
		i = len(b.keys)
		b.keys[key] = i
	}
	return i
}

type awarenessMemoKind uint8

const (
	memoWas awarenessMemoKind = iota + 1
	memoRetired
	memoBasis
	memoContextAt
	memoContextSource
	memoObligation
	memoBasisHead
	memoBasisTail
)

// awarenessMemoKey holds every argument a memoized call reads besides the
// path. A turn cutoff applies only to a retired record.
type awarenessMemoKey struct {
	kind    awarenessMemoKind
	id, ref string
	before  int
	flag    bool
}

// A cyclic record can have several results within one traversal, one per
// set of outer records it meets. More are recomputed rather than stored.
const awarenessScratchVariants = 32

// Recomputing past awarenessScratchVariants is exact but can grow with the
// number of routes through a cycle. After this many such calls in one
// traversal, a call takes a covering result instead (see covering and
// coverFor).
const awarenessOverflowBudget = 1024

func (b *AwarenessBook) newEval(path awarenessPath) *awarenessEval {
	if b.memo == nil {
		b.memo = make(map[awarenessMemoKey]*awarenessMemo)
		b.keys = make(map[string]int)
	}
	e := &awarenessEval{
		b:       b,
		path:    path,
		order:   make(map[int]int),
		frames:  []*awarenessFrame{{}},
		scratch: make(map[awarenessMemoKey][]*awarenessMemo),
		uncache: b.uncached,
	}
	for key, on := range path {
		if on {
			e.onPath.add(b.keyIndex(key))
		}
	}
	e.root = slices.Clone(e.onPath)
	return e
}

func (e *awarenessEval) top() *awarenessFrame { return e.frames[len(e.frames)-1] }

// outer reports whether key i, on the path, was entered before frame f began.
func (e *awarenessEval) outer(i int, f *awarenessFrame) bool {
	at, inner := e.order[i]
	return !inner || at < f.start
}

// has reads the path and records the read on the innermost memoized call.
// A cover fixed point reads only the root (see coverFor).
func (e *awarenessEval) has(key string) bool {
	i := e.b.keyIndex(key)
	if e.pass != nil {
		return e.root.has(i)
	}
	f := e.top()
	if !e.onPath.has(i) {
		f.deps.add(i)
		return false
	}
	if e.outer(i, f) {
		f.blocked.add(i)
	}
	return true
}

func (e *awarenessEval) enter(key string) {
	if e.pass != nil {
		return
	}
	i := e.b.keyIndex(key)
	e.path[key] = true
	e.onPath.add(i)
	e.order[i] = e.seq
	e.seq++
	e.top().deps.add(i)
}

func (e *awarenessEval) leave(key string) {
	if e.pass != nil {
		return
	}
	i := e.b.keyIndex(key)
	delete(e.path, key)
	e.onPath.remove(i)
	delete(e.order, i)
}

// absorb passes a finished call's reads to its caller. A blocked key the
// caller entered itself belongs to the caller's own route.
func (e *awarenessEval) absorb(m *awarenessMemo, deps, blocked awarenessKeys) {
	f := e.top()
	f.deps.union(deps)
	blocked.each(func(i int) {
		if e.outer(i, f) {
			f.blocked.add(i)
		}
	})
	f.covered = f.covered || m.covered
}

func (e *awarenessEval) fits(m *awarenessMemo) bool {
	return !m.deps.meets(e.onPath) && m.blocked.within(e.onPath)
}

// memo returns compute's result for key. The stored rows are a deduplicated
// copy with no spare capacity: callers append into their own slices.
func (e *awarenessEval) memo(key awarenessMemoKey, compute func() ([]memory.KnownAwareness, bool)) ([]memory.KnownAwareness, bool) {
	if e.uncache {
		return compute()
	}
	m := e.memoEntry(key, func() *awarenessMemo {
		rows, secret := compute()
		return &awarenessMemo{rows: uniqueAwareness(rows), secret: secret}
	})
	return m.rows, m.secret
}

// memoEntry returns compute's result for key, reusing one whose reads the
// current path answers the same way.
func (e *awarenessEval) memoEntry(key awarenessMemoKey, compute func() *awarenessMemo) *awarenessMemo {
	if e.uncache {
		return compute()
	}
	if e.pass != nil {
		return e.coverEntry(key, compute)
	}
	if m := e.b.memo[key]; m != nil && e.fits(m) {
		e.absorb(m, m.deps, nil)
		return m
	}
	variants := e.scratch[key]
	for _, m := range variants {
		if e.fits(m) {
			e.absorb(m, m.deps, m.blocked)
			return m
		}
	}
	maxVariants, budget := awarenessScratchVariants, awarenessOverflowBudget
	if l := e.b.limits; l != nil {
		maxVariants, budget = l.variants, l.overflow
	}
	full := len(variants) >= maxVariants
	if full {
		if e.overflow >= budget {
			if m := e.covering(key); m != nil {
				// Reads of records the route now holds are not this call's.
				e.absorb(m, m.deps.without(e.onPath), m.blocked)
				e.top().covered = true
				return m
			}
			// The cover reads only the root, which stays on the path for the
			// whole traversal: it has no read to pass on. Being covered, it
			// keeps every caller off the book.
			m := e.coverFor(key, compute)
			e.absorb(m, nil, nil)
			return m
		}
		e.overflow++
	}
	e.b.computed++
	f := &awarenessFrame{start: e.seq}
	e.frames = append(e.frames, f)
	m := compute()
	e.frames = e.frames[:len(e.frames)-1]
	m.deps, m.blocked, m.covered = f.deps, f.blocked, f.covered
	e.absorb(m, m.deps, m.blocked)
	if m.blocked.empty() && !m.covered {
		e.b.memo[key] = m
	} else if !full {
		e.scratch[key] = append(e.scratch[key], m)
	}
	return m
}

// covering returns a stored result for key that skipped only records the
// current path also holds and never entered the traversal's root. It may
// still carry a record the path holds now, so it keeps every boundary the
// exact result has and possibly more, and none of the root's own. A result
// built on a covering one stays in this traversal.
func (e *awarenessEval) covering(key awarenessMemoKey) *awarenessMemo {
	if m := e.b.memo[key]; m != nil && !m.deps.meets(e.root) {
		return m
	}
	for _, m := range e.scratch[key] {
		if m.blocked.within(e.onPath) && !m.deps.meets(e.root) {
			return m
		}
	}
	return nil
}

// coverFor returns a result for key that holds every boundary the exact
// result has on any route of this traversal, when no stored result covers
// it. It is evaluated with only the root on the path, so it never enters the
// root and skips no record an outer route holds; a cycle is cut by reading
// the value its call had in the round before. Rounds repeat until no value
// grows. Values only grow and are drawn from finitely many rows and
// records, so this ends, and then every call's value holds what its edges
// read from the values of the calls they reach: by induction on an exact
// route, each exact result lies within the cover. Each round evaluates a
// call at most once. The values stay in this traversal and are covered,
// so nothing built on them is stored on the book.
func (e *awarenessEval) coverFor(key awarenessMemoKey, compute func() *awarenessMemo) *awarenessMemo {
	if e.settled[key] {
		return e.cover[key]
	}
	if e.cover == nil {
		e.cover = make(map[awarenessMemoKey]*awarenessMemo)
		e.settled = make(map[awarenessMemoKey]bool)
	}
	for {
		e.pass = &awarenessCoverPass{active: map[awarenessMemoKey]bool{}, done: map[awarenessMemoKey]bool{}}
		e.coverEntry(key, compute)
		pass := e.pass
		e.pass = nil
		if !pass.changed {
			for k := range pass.done {
				e.settled[k] = true
			}
			return e.cover[key]
		}
	}
}

// coverEntry evaluates key once per round and joins the result into its cover.
func (e *awarenessEval) coverEntry(key awarenessMemoKey, compute func() *awarenessMemo) *awarenessMemo {
	p := e.pass
	if e.settled[key] || p.done[key] || p.active[key] {
		if m := e.cover[key]; m != nil {
			return m
		}
		return &awarenessMemo{covered: true}
	}
	p.active[key] = true
	e.b.computed++
	m := compute()
	delete(p.active, key)
	p.done[key] = true
	if next, grew := joinCover(e.cover[key], m, key.kind == memoWas); grew {
		e.cover[key] = next
		p.changed = true
	}
	return e.cover[key]
}

// joinCover adds m to the cover prev and reports whether it grew. A walk is
// kept flat, as its rows and the records whose object check applies, so a
// cover holds no link to another one.
func joinCover(prev, m *awarenessMemo, walk bool) (*awarenessMemo, bool) {
	if !walk {
		var rows []memory.KnownAwareness
		secret := m.secret
		if prev != nil {
			rows, secret = prev.rows, secret || prev.secret
		}
		next := &awarenessMemo{rows: uniqueAwareness(slices.Concat(rows, m.rows)), secret: secret, covered: true}
		return next, prev == nil || len(next.rows) > len(prev.rows) || next.secret != prev.secret
	}
	rows, objects := flatWalk(prev, m)
	next := &awarenessMemo{rows: rows, covered: true, parts: []wasPart{{rows: rows}}}
	for _, object := range objects {
		next.parts = append(next.parts, wasPart{object: object})
	}
	if prev == nil {
		return next, true
	}
	prevRows, prevObjects := flatWalk(prev)
	return next, len(rows) > len(prevRows) || len(objects) > len(prevObjects)
}

// flatWalk lists the distinct rows and object records of the walks.
func flatWalk(walks ...*awarenessMemo) ([]memory.KnownAwareness, []*memory.KnownMemory) {
	var rows []memory.KnownAwareness
	var objects []*memory.KnownMemory
	seen := make(map[*awarenessMemo]bool)
	var visit func(*awarenessMemo)
	visit = func(w *awarenessMemo) {
		if w == nil || seen[w] {
			return
		}
		seen[w] = true
		for _, p := range w.parts {
			rows = append(rows, p.rows...)
			if p.object != nil && !slices.Contains(objects, p.object) {
				objects = append(objects, p.object)
			}
			visit(p.sub)
		}
	}
	for _, w := range walks {
		visit(w)
	}
	return uniqueAwareness(rows), objects
}

// uniqueAwareness keeps the first of equal rows, in order, in a new slice.
func uniqueAwareness(rows []memory.KnownAwareness) []memory.KnownAwareness {
	if len(rows) == 0 {
		return nil
	}
	out := make([]memory.KnownAwareness, 0, len(rows))
	seen := make(map[memory.KnownAwareness]bool, len(rows))
	for _, a := range rows {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return slices.Clip(out)
}

func (e *awarenessEval) protectAt(id string, rows []memory.KnownAwareness, secret bool) ([]memory.KnownAwareness, bool) {
	b := e.b
	seen := map[string]bool{id: true}
	for m := b.byID[id]; m != nil && m.At != ""; m = b.byID[id] {
		at := canonicalReference(m.At)
		id, _, _ = strings.Cut(at, ".")
		if e.has(id) || seen[id] {
			break
		}
		seen[id] = true
		rows, secret = b.protect(b.carried[at], rows, secret)
	}
	return rows, secret
}

func (e *awarenessEval) protectBelow(id string, rows []memory.KnownAwareness, secret bool) ([]memory.KnownAwareness, bool) {
	for _, below := range e.b.secretBelow[id] {
		if !e.has(below) {
			rows, secret = e.b.protect(e.b.carried[below], rows, secret)
		}
	}
	return rows, secret
}

func (b *AwarenessBook) obligationProtection(m *memory.KnownMemory, path awarenessPath) []memory.KnownAwareness {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.newEval(path).obligationProtection(m)
}

func isObligation(m *memory.KnownMemory) bool {
	slot := memory.NormalizeMemoryMode(m.Slot)
	return m.Kind == "fact" && (m.Mode == "의무" || slot == "의무" || m.Mode == "공동 목표" || slot == "공동 목표")
}

// A holder's obligation can inherit a sibling fact's boundary through a
// shared event reference or a shared quotation from the same generation.
func (e *awarenessEval) obligationProtection(m *memory.KnownMemory) []memory.KnownAwareness {
	if !isObligation(m) {
		return nil
	}
	rows, _ := e.memo(awarenessMemoKey{kind: memoObligation, id: m.ID}, func() ([]memory.KnownAwareness, bool) {
		return e.obligationSiblings(m), false
	})
	return rows
}

func (e *awarenessEval) obligationSiblings(m *memory.KnownMemory) []memory.KnownAwareness {
	b := e.b
	var atSiblings, quoteSiblings []string
	eventAt := false
	at := canonicalReference(m.At)
	if at != "" {
		event, _, _ := strings.Cut(at, ".")
		if parent := b.byID[event]; parent != nil && parent.Kind == "event" {
			atSiblings = b.atChildren[event]
			eventAt = true
		}
	}
	key, hasQuote := obligationQuoteKey(m)
	if hasQuote {
		quoteSiblings = b.jobQuotes[key]
	}
	about := b.aboutKeys(m.About)
	var result []memory.KnownAwareness
	seen := make(map[string]bool)
	boundaries := make(map[memory.KnownAwareness]bool)
	addBoundary := func(a memory.KnownAwareness) {
		if !slices.Contains(about, b.whoKey(a.Who)) && !boundaries[a] {
			boundaries[a] = true
			result = append(result, a)
		}
	}
	holderKnows := func(rows []memory.KnownAwareness) bool {
		return slices.ContainsFunc(rows, func(a memory.KnownAwareness) bool {
			who := b.whoKey(a.Who)
			return who != "" && IsFullKnowledge(a) && (slices.Contains(about, who) || slices.ContainsFunc(m.To, func(to string) bool {
				return b.whoKey(to) == who
			}))
		})
	}
	var words []string // the obligation's content words, read once
	wordsRead := false
	if len(b.jobSecrets[m.Job]) > 0 {
		words, wordsRead = b.obligationContentWords(m.Body, m.Q), true
		for _, a := range e.obligationSecrets(m, words) {
			addBoundary(a)
		}
	}
	for _, id := range slices.Concat(atSiblings, quoteSiblings) {
		if id == m.ID || e.has(id) || seen[id] {
			continue
		}
		seen[id] = true
		source := b.byID[id]
		sourceAt := canonicalReference(source.At)
		if source.Kind == "view" {
			// A private view under the same event carries its direct boundary
			// to the holder's obligation only when the obligation is about the
			// view's content. The view is read directly and never entered: its
			// own graph links stay on its own line.
			if !eventAt || sourceAt != at {
				continue
			}
			if !wordsRead {
				words, wordsRead = b.obligationContentWords(m.Body, m.Q), true
			}
			if !b.obligationViewLinked(m, source, words) {
				continue
			}
			for _, ref := range b.refs(id) {
				rows := b.aware[ref]
				if !holderKnows(rows) {
					continue
				}
				turns := fullKnowledgeTurns(rows, b.whoKey)
				for _, a := range rows {
					if isAwarenessBoundary(a) && !resolvesBoundary(turns, a.Target, b.whoKey(a.Who), a) {
						addBoundary(a)
					}
				}
			}
			continue
		}
		sourceKey, sourceHasQuote := obligationQuoteKey(source)
		sameQuote := hasQuote && sourceHasQuote && sourceKey == key
		if source.Kind != "fact" || (!sameQuote && sourceAt != at) {
			continue
		}
		sameSubject := sameQuote && slices.ContainsFunc(b.aboutKeys(source.About), func(who string) bool {
			return slices.Contains(about, who)
		})
		hasHolder := false
		for _, ref := range b.refs(id) {
			rows := b.aware[ref]
			knows := holderKnows(rows)
			if !knows && !sameSubject {
				continue
			}
			hasHolder = hasHolder || knows
			turns := fullKnowledgeTurns(rows, b.whoKey)
			for _, a := range rows {
				viewer := b.whoKey(a.Who)
				if isAwarenessBoundary(a) && !resolvesBoundary(turns, a.Target, viewer, a) {
					addBoundary(a)
				}
			}
		}
		if hasHolder || sameSubject {
			e.enter(id)
			// Each sibling is inspected once. Explicit graph links still apply
			// their own inheritance rules, including any obligations they reach.
			rows := e.contextSource(source, false)
			rows = append(rows, e.contextAt(sourceAt, source.Turn, sourceAt != at)...)
			turns := fullKnowledgeTurns(rows, b.whoKey)
			for _, a := range rows {
				if isAwarenessBoundary(a) && !resolvesBoundary(turns, a.Target, b.whoKey(a.Who), a) {
					addBoundary(a)
				}
			}
			e.leave(id)
		}
	}
	return result
}

// obligationViewLinked reports whether obligation m is about view's content:
// it names the view as its basis, or it shares a content word with the
// view's body or quote, or with the quote of a knows or boundary row on the
// view. A view with no direct unresolved boundary has nothing to carry.
func (b *AwarenessBook) obligationViewLinked(m, view *memory.KnownMemory, words []string) bool {
	if !slices.ContainsFunc(b.refs(view.ID), func(ref string) bool {
		return slices.ContainsFunc(b.aware[ref], isAwarenessBoundary)
	}) {
		return false
	}
	if m.Basis != nil {
		if ref, _, _ := strings.Cut(canonicalReference(m.Basis.Ref), "."); ref == view.ID {
			return true
		}
	}
	if len(words) == 0 {
		return false
	}
	texts := []string{view.Body, view.Q}
	for _, ref := range b.refs(view.ID) {
		for _, a := range b.aware[ref] {
			if a.Kind == "knows" || isAwarenessBoundary(a) {
				texts = append(texts, a.Q)
			}
		}
	}
	for _, w := range b.obligationContentWords(texts...) {
		if slices.Contains(words, w) {
			return true
		}
	}
	return false
}

var obligationWordPattern = regexp.MustCompile(`[\p{L}\p{N}]+`)

// obligationContentWords keeps both the original and particle-stripped forms
// of content words so a noun ending in a particle-like syllable can still match.
func (b *AwarenessBook) obligationContentWords(texts ...string) []string {
	var out []string
	excluded := func(w string) bool { return genericObligationWord(w) || b.nameWord(w) }
	for _, raw := range obligationWordPattern.FindAllString(strings.ToLower(strings.Join(texts, " ")), -1) {
		if utf8.RuneCountInString(raw) < 2 || excluded(raw) {
			continue
		}
		stripped := memory.Words(raw)
		// A name or generic word must not become a match by keeping its particle.
		if slices.ContainsFunc(stripped, func(w string) bool { return w != raw && excluded(w) }) {
			continue
		}
		if !slices.Contains(out, raw) {
			out = append(out, raw)
		}
		for _, w := range stripped {
			if !slices.Contains(out, w) {
				out = append(out, w)
			}
		}
	}
	return out
}

// nameWord reports a word that is a name: the name itself, or the name with
// only particles, a vocative or an honorific after it ("준혁이한테", "은비씨").
// A longer word that merely contains a name ("진주목걸이" with 진주) is a
// content word of its own.
func (b *AwarenessBook) nameWord(w string) bool {
	matches := func(stem string) bool {
		rest, ok := strings.CutPrefix(w, stem)
		return ok && nameSuffix(rest, 3)
	}
	for _, name := range b.names {
		name = strings.ToLower(name)
		if utf8.RuneCountInString(name) < 2 {
			continue
		}
		if matches(name) {
			return true
		}
		if parts := strings.Fields(name); len(parts) > 1 {
			for _, part := range parts {
				if utf8.RuneCountInString(part) >= 2 && matches(part) {
					return true
				}
			}
			continue
		}
		runes := []rune(name)
		if (len(runes) == 3 || len(runes) == 4) &&
			!slices.ContainsFunc(runes, func(r rune) bool { return !unicode.Is(unicode.Hangul, r) }) &&
			matches(string(runes[len(runes)-2:])) {
			return true
		}
	}
	return false
}

// nameSuffixes are what may follow a name in the same word: particles,
// vocatives and honorifics.
var nameSuffixes = []string{"에게서", "한테서", "에게", "한테", "이랑", "이", "가", "은", "는", "을", "를", "의", "에",
	"께", "와", "과", "랑", "도", "만", "씨", "님", "아", "야", "여",
	"오빠", "형", "누나", "언니", "선배", "이라고", "라고", "에겐", "한텐", "께서", "하고", "으로", "로", "보다", "처럼", "까지", "부터"}

// nameSuffix reports whether s is empty or a run of at most n name suffixes.
func nameSuffix(s string, n int) bool {
	if s == "" {
		return true
	}
	if n == 0 {
		return false
	}
	for _, p := range nameSuffixes {
		if rest, ok := strings.CutPrefix(s, p); ok && nameSuffix(rest, n-1) {
			return true
		}
	}
	return false
}

// genericObligationWord reports a word that states a promise or its tense
// rather than what the promise is about, an intensifier any promise may use,
// or a time, deictic or function word any sentence may use. Words of secrecy
// ("비밀", "secret") are content: they tie a promise to what it keeps.
func genericObligationWord(w string) bool {
	switch w {
	case "약속", "약속함", "약속하", "약속한", "약속할", "약속해", "약속했", "약속했다", "약속한다", "약속했음",
		"약속을", "약속이", "약속은", "약속도", "약속만", "약속의", "약속에", "약속드리", "약속드림", "약속드렸",
		"약속하기로", "약속하겠", "약속하다", "약속합니다", "약속했습니다", "약속해요", "약속했어요",
		"약속했지만", "약속했지", "약속했고", "약속했어", "약속하고", "약속하며", "약속하면서", "약속대로",
		"약속하자", "약속할게", "약속할게요", "약속드릴게", "약속드릴게요", "약속드려요", "약속드립니다",
		"맹세", "맹세함", "맹세하", "맹세한", "맹세할", "맹세해", "맹세했", "맹세했다", "맹세하기로", "맹세할게", "맹세코",
		"다짐", "다짐함", "다짐하", "다짐한", "다짐할", "다짐해", "다짐했", "다짐했다", "다짐하기로", "다짐할게",
		"하기로", "않기로", "했다", "한다", "하다", "했음", "함", "절대", "반드시", "꼭",
		"오늘", "내일", "어제", "모레", "내년", "올해", "작년", "이번", "다음", "지난", "지금", "나중", "당장", "당분간",
		"아침", "오전", "오후", "저녁", "새벽", "시간", "하루", "매일", "계속", "다시", "함께", "같이",
		"그냥", "정말", "진짜", "사실", "사람", "여기", "거기", "저기", "까지", "부터", "에서", "으로", "하고", "위해", "대한", "관한":
		return true
	}
	return englishObligationStopword[strings.ToLower(w)]
}

var englishObligationStopword = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`to of in on at by as is be it an or if so do up we he me my us
		the and for with from that this these those will would could should can may might must
		have has had was were are been being not but you your her his she him they them their our its
		about into onto over under after before until while when where what who why how
		today tomorrow yesterday tonight next last now then soon later here there
		very just only also even still never always promise promised promises agree agreed swore swear
		vow vowed pledge pledged ll ve re don won didn doesn isn aren wasn weren haven hasn hadn
		couldn wouldn shouldn mustn cannot`) {
		m[w] = true
	}
	return m
}()

type retiredSourceLink struct {
	ref, field string
	turn       int
}

func (e *awarenessEval) protectWas(id string, own []memory.KnownAwareness) []memory.KnownAwareness {
	m := e.b.byID[id]
	if m == nil {
		return nil
	}
	was := e.b.wasIDs(m)
	if len(was) == 0 {
		return nil
	}
	var prior []memory.KnownAwareness
	for _, ref := range was {
		prior = append(prior, e.wasSource(ref, m.Turn, m)...)
	}
	return e.b.replacementBoundaries(id, own, prior)
}

func (b *AwarenessBook) replacementBoundaries(id string, own, prior []memory.KnownAwareness) []memory.KnownAwareness {
	turns := fullKnowledgeTurns(own, b.whoKey)
	var rows []memory.KnownAwareness
	for _, a := range prior {
		if isAwarenessBoundary(a) && !resolvesBoundary(turns, id, b.whoKey(a.Who), a) {
			a.Target = id
			rows = append(rows, a)
		}
	}
	return rows
}

// wasPart is one step of a replaced record's walk: rows that hold for every
// replacing record, then the object check of a live record (the one step
// that depends on the replacing record), then a nested walk.
type wasPart struct {
	rows   []memory.KnownAwareness
	object *memory.KnownMemory
	sub    *awarenessMemo
}

// wasSource returns what a replaced record carries to current. A replaced
// record contributes as a whole: the effect a reference names does not
// narrow it. Its turn cutoff applies only once it is retired.
func (e *awarenessEval) wasSource(ref string, before int, current *memory.KnownMemory) []memory.KnownAwareness {
	walk := e.wasWalk(ref, before)
	if walk == nil {
		return nil
	}
	b := e.b
	var rows []memory.KnownAwareness
	// A walk reached twice adds the same rows again: one visit is enough.
	seen := make(map[*awarenessMemo]bool)
	var visit func(*awarenessMemo)
	visit = func(w *awarenessMemo) {
		if seen[w] {
			return
		}
		seen[w] = true
		for _, p := range w.parts {
			rows = append(rows, p.rows...)
			if p.object != nil {
				rows = b.wasObject(current, p.object, rows)
			}
			if p.sub != nil {
				visit(p.sub)
			}
		}
	}
	visit(walk)
	if e.uncache {
		return rows
	}
	return uniqueAwareness(rows)
}

// wasObject adds the object boundary a replaced record m carries to current.
// The new value needs its own disclosure, even if the previous value had
// already been disclosed. Preserve the previous value's history here.
func (b *AwarenessBook) wasObject(current, m *memory.KnownMemory, rows []memory.KnownAwareness) []memory.KnownAwareness {
	if current != nil && isStateSlot(current.Slot) && isStateSlot(m.Slot) &&
		b.whoKey(current.About) != "" && b.whoKey(current.About) == b.whoKey(m.About) {
		// Only a renewed reference to the object carries its boundary forward.
		rows, _ = b.protectObjectForJob(current, m.Job, rows, false)
	} else {
		rows, _ = b.protectObject(m, rows, false)
	}
	return rows
}

// wasWalk follows a replaced record and what it replaces in turn. The walk
// does not depend on the replacing record, so a chain of n records keeps n
// walks; wasSource applies the replacing record's object check to each.
func (e *awarenessEval) wasWalk(ref string, before int) *awarenessMemo {
	b := e.b
	id, _, _ := strings.Cut(canonicalReference(ref), ".")
	if e.has(id) {
		return nil
	}
	m := b.byID[id]
	key := awarenessMemoKey{kind: memoWas, id: id}
	if m == nil {
		key.before = before
	}
	return e.memoEntry(key, func() *awarenessMemo {
		e.enter(id)
		defer e.leave(id)
		if m == nil {
			return &awarenessMemo{parts: e.retiredWalk(id, before)}
		}
		parts := []wasPart{{rows: b.aware[id], object: m}}
		var rows []memory.KnownAwareness
		for _, effect := range b.refs(id)[1:] {
			rows = append(rows, b.aware[effect]...)
		}
		rows = append(rows, e.basisProtection(m, false).rows...)
		rows = append(rows, e.obligationProtection(m)...)
		parts = append(parts, wasPart{rows: rows})
		// follow the record's own was and its effects' was alike (hotfix 1.8.3:
		// a chain through an effect lost the first secret's boundary)
		for _, previous := range b.wasIDs(m) {
			if sub := e.wasWalk(previous, m.Turn); sub != nil {
				parts = append(parts, wasPart{sub: sub})
			}
		}
		return &awarenessMemo{parts: parts}
	})
}

// retiredWalk is the walk of a retired record that a later record replaces.
func (e *awarenessEval) retiredWalk(id string, before int) []wasPart {
	b := e.b
	rows := b.retiredSource(id, before)
	if len(rows) > 0 {
		rows = append(rows, b.aware[id]...)
	}
	parts := []wasPart{{rows: rows}}
	for _, link := range b.retiredLinks[id] {
		if link.turn >= before {
			continue
		}
		switch link.field {
		case "was":
			if sub := e.wasWalk(link.ref, link.turn); sub != nil {
				parts = append(parts, wasPart{sub: sub})
			}
		case "at":
			// The replacing record does not take over the retired record's event.
		default:
			source, _ := e.basisSource(link.ref, link.turn)
			parts = append(parts, wasPart{rows: b.appendUnresolved(nil, source)})
		}
	}
	return parts
}

// memoryWasIDs lists the records a memory replaces: its own was, then each
// effect's was, once per record. An effect that replaces a value also
// carries the earlier value's boundary. A replaced record contributes all of
// its effects, so M10.1 and M10.2 name the same source M10.
func memoryWasIDs(m *memory.KnownMemory) []string {
	if m == nil {
		return nil
	}
	var was []string
	add := func(refs []string) {
		for _, ref := range refs {
			if id, _, _ := strings.Cut(canonicalReference(ref), "."); !slices.Contains(was, id) {
				was = append(was, id)
			}
		}
	}
	add(m.Was)
	for _, effect := range m.Effects {
		add(effect.Was)
	}
	return was
}

// wasIDs is memoryWasIDs without the records m's was names that are facts
// about other people only (1.11 PRECODE #4): such a was replaces nothing
// (memory.Superseded), so m takes over none of their awareness.
func (b *AwarenessBook) wasIDs(m *memory.KnownMemory) []string {
	was := memoryWasIDs(m)
	if m == nil || len(b.otherWas[m.ID]) == 0 {
		return was
	}
	return slices.DeleteFunc(was, func(id string) bool { return b.otherWas[m.ID][id] })
}

func isStateSlot(slot string) bool {
	return slot == memory.StateSlot || strings.HasPrefix(slot, memory.StateSlot+"/")
}

func (b *AwarenessBook) formerlyProtection(id string) ([]memory.KnownAwareness, bool) {
	id = canonicalReference(id)
	rows, secret := b.protect(b.carried[id], nil, false)
	m := b.byID[id]
	if m == nil {
		return rows, secret
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rows, secret = b.protectObject(m, rows, secret)
	if closing, ok := b.closed[id]; ok {
		rows, secret = b.protect(b.carried[canonicalReference(closing.Ref)], rows, secret)
	}
	e := b.newEval(awarenessPath{id: true})
	rows, secret = e.protectAt(id, rows, secret)
	rows, secret = e.protectBelow(id, rows, secret)
	was := e.protectWas(id, rows)
	context := e.contextInheritance(m, e.obligationProtection(m), true)
	basis := e.basisProtection(m, false)
	inherited := b.appendUnresolved(basis.rows, context)
	rows = append(rows, was...)
	return append(rows, inherited...), secret || len(was) > 0 || len(inherited) > 0
}

func (b *AwarenessBook) appendUnresolved(dst, rows []memory.KnownAwareness) []memory.KnownAwareness {
	turns := fullKnowledgeTurns(rows, b.whoKey)
	for _, a := range rows {
		if isAwarenessBoundary(a) && !resolvesBoundary(turns, a.Target, b.whoKey(a.Who), a) && !slices.Contains(dst, a) {
			dst = append(dst, a)
		}
	}
	return dst
}

func (b *AwarenessBook) retiredSource(id string, before int) []memory.KnownAwareness {
	var rows []memory.KnownAwareness
	for _, a := range b.retiredBases[id] {
		if a.Turn < before {
			rows = append(rows, a)
		}
	}
	return rows
}

// retiredProtection is what a retired record carries as a source or an
// event; retiredWalk covers a retired record that is replaced.
func (e *awarenessEval) retiredProtection(id string, before int) ([]memory.KnownAwareness, bool) {
	key := awarenessMemoKey{kind: memoRetired, id: id, before: before}
	return e.memo(key, func() ([]memory.KnownAwareness, bool) {
		b := e.b
		rows := b.retiredSource(id, before)
		if len(rows) > 0 {
			rows = append(rows, b.aware[id]...)
		}
		secret := len(rows) > 0
		for _, link := range b.retiredLinks[id] {
			if link.turn >= before {
				continue
			}
			var inherited []memory.KnownAwareness
			switch link.field {
			case "was":
				inherited = b.replacementBoundaries(id, b.aware[id], e.wasSource(link.ref, link.turn, nil))
			case "at":
				inherited = b.appendUnresolved(nil, e.contextAt(link.ref, link.turn, true))
			default:
				source, _ := e.basisSource(link.ref, link.turn)
				inherited = b.appendUnresolved(nil, source)
			}
			rows = append(rows, inherited...)
			secret = secret || len(inherited) > 0
		}
		return rows, secret
	})
}

func (b *AwarenessBook) basisSource(ref string, before int, path awarenessPath) ([]memory.KnownAwareness, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.newEval(path).basisSource(ref, before)
}

// basisSource keeps an effect reference (M10.1) apart from its record: each
// effect carries its own audience. A turn cutoff applies only once retired.
func (e *awarenessEval) basisSource(ref string, before int) ([]memory.KnownAwareness, bool) {
	b := e.b
	ref = canonicalReference(ref)
	id, _, _ := strings.Cut(ref, ".")
	source := b.byID[id]
	key := id
	if source != nil && len(b.carried[ref]) > 0 {
		key = ref
	}
	if ref == "" || e.has(id) || e.has(key) {
		return nil, false
	}
	if source == nil {
		return e.memo(awarenessMemoKey{kind: memoBasis, id: key, before: before}, func() ([]memory.KnownAwareness, bool) {
			e.enter(key)
			defer e.leave(key)
			// A live non-memory record (a secret name relation R<id>) carries its
			// own boundary; a retired record carries what it had before.
			var live []memory.KnownAwareness
			relation := strings.HasPrefix(id, "R") && b.secret[id]
			if relation {
				live = slices.Clone(b.aware[id])
			}
			retired, secret := e.retiredProtection(id, before)
			for _, a := range retired {
				if !slices.Contains(live, a) {
					live = append(live, a)
				}
			}
			return live, secret || relation
		})
	}
	// The record's own edges and its inherited edges are stored apart. The
	// records at it are checked in between, on the caller's route: which of
	// them that route holds is not a property of this record. Each part runs
	// with the record on the path, as one call would.
	head, secret := e.memo(awarenessMemoKey{kind: memoBasisHead, id: key}, func() ([]memory.KnownAwareness, bool) {
		e.enter(key)
		defer e.leave(key)
		rows, secret := b.protect(b.carried[key], nil, false)
		rows, secret = b.protectObject(source, rows, secret)
		was := e.protectWas(id, rows)
		rows = append(rows, was...)
		return e.protectAt(id, rows, secret || len(was) > 0)
	})
	e.enter(key)
	below, belowSecret := e.protectBelow(id, nil, false)
	e.leave(key)
	inherited, _ := e.memo(awarenessMemoKey{kind: memoBasisTail, id: key}, func() ([]memory.KnownAwareness, bool) {
		e.enter(key)
		defer e.leave(key)
		basis := e.basisProtection(source, false)
		context := e.contextInheritance(source, e.obligationProtection(source), true)
		inherited := b.appendUnresolved(basis.rows, context)
		return inherited, len(inherited) > 0
	})
	rows := slices.Concat(head, below, inherited)
	if !e.uncache {
		rows = uniqueAwareness(rows)
	}
	return rows, secret || belowSecret || len(inherited) > 0
}

type basisAwareness struct {
	rows           []memory.KnownAwareness
	secret         bool
	protectedQuote []string
}

func (e *awarenessEval) basisProtection(m *memory.KnownMemory, quote bool) basisAwareness {
	b := e.b
	var rows []memory.KnownAwareness
	if about := strings.TrimSpace(m.About); memory.CompositeAbout(about) {
		// a joint about of records ("M1+M2") carries each record's
		// protection, read by the same split as a joint subject (M-09)
		for _, part := range memory.AboutMembers(about) {
			source, _ := e.basisSource(part, m.Turn)
			rows = b.appendUnresolved(rows, source)
		}
	} else {
		source, _ := e.basisSource(about, m.Turn)
		rows = b.appendUnresolved(nil, source)
	}
	if bs := m.Basis; bs != nil {
		for _, ref := range memory.SourceParts(bs.From) {
			source, _ := e.basisSource(ref, m.Turn)
			rows = b.appendUnresolved(rows, source)
		}
		basisRef := canonicalReference(bs.Ref)
		source, secret := e.basisSource(basisRef, m.Turn)
		id, _, _ := strings.Cut(basisRef, ".")
		if ref := b.byID[id]; quote && ref != nil && ref.Body != "" {
			result := basisAwareness{rows: append(rows, source...), secret: len(rows) > 0 || secret}
			if secret {
				result.protectedQuote = b.carried[basisRef]
				if len(result.protectedQuote) == 0 {
					result.protectedQuote = b.refs(id)
				}
			}
			return result
		}
		rows = b.appendUnresolved(rows, source)
	}
	return basisAwareness{rows: rows, secret: len(rows) > 0}
}

// Event context keeps the direct at/below rules. These edges add protection
// reached via derivation without routing a sibling through its parent event.
func (e *awarenessEval) contextInheritance(m *memory.KnownMemory, rows []memory.KnownAwareness, below bool) []memory.KnownAwareness {
	rows = append(rows, e.contextAt(m.At, m.Turn, false)...)
	if below {
		for _, id := range e.b.atChildren[m.ID] {
			child := e.b.byID[id]
			// A view or replacement keeps its inherited audience on its own line.
			if e.has(id) || child.Kind == "view" || len(child.Was) > 0 {
				continue
			}
			e.enter(id)
			rows = append(rows, e.basisProtection(child, false).rows...)
			e.leave(id)
		}
	}
	return rows
}

// contextAt returns what an at reference adds. A direct reference keeps the
// effect it names (M10.1 and M10.2 carry their own audiences); a turn cutoff
// applies only to a retired record.
func (e *awarenessEval) contextAt(ref string, before int, includeDirect bool) []memory.KnownAwareness {
	b := e.b
	ref = canonicalReference(ref)
	id, _, _ := strings.Cut(ref, ".")
	if id == "" || e.has(id) {
		return nil
	}
	parent := b.byID[id]
	key := awarenessMemoKey{kind: memoContextAt, id: id, flag: includeDirect}
	if parent == nil {
		key.before = before
	}
	if includeDirect {
		key.ref = ref
	}
	rows, _ := e.memo(key, func() ([]memory.KnownAwareness, bool) {
		e.enter(id)
		defer e.leave(id)
		if parent == nil {
			retired, _ := e.retiredProtection(id, before)
			return b.appendUnresolved(nil, retired), false
		}
		var rows []memory.KnownAwareness
		// For a retired child there is no active record for protectAt to start from.
		if includeDirect {
			rows, _ = b.protect(b.carried[ref], rows, false)
			rows, _ = e.protectAt(id, rows, false)
		}
		rows = append(rows, e.contextSource(parent, true)...)
		return e.contextInheritance(parent, rows, false), false
	})
	return rows
}

func (e *awarenessEval) contextSource(m *memory.KnownMemory, siblings bool) []memory.KnownAwareness {
	key := awarenessMemoKey{kind: memoContextSource, id: m.ID, flag: siblings}
	rows, _ := e.memo(key, func() ([]memory.KnownAwareness, bool) {
		b := e.b
		own, _ := b.protect(b.refs(m.ID), nil, false)
		object, _ := b.protectObject(m, nil, false)
		rows := e.protectWas(m.ID, append(own, object...))
		rows = append(rows, object...)
		if siblings {
			rows = append(rows, e.obligationProtection(m)...)
		}
		basis := e.basisProtection(m, false)
		return append(rows, basis.rows...), false
	})
	return rows
}

type recordAwareness struct {
	rows, beforeWas         []memory.KnownAwareness
	secretLane, shownSecret bool
	secretBeforeWas         bool
}

func (b *AwarenessBook) resolveRecordAwareness(id string, p AwarenessPlacement) recordAwareness {
	id = canonicalReference(id)
	rows, secret := b.protect(b.refs(id), nil, false)
	base, _, _ := strings.Cut(id, ".")
	m := b.byID[base]
	if m == nil {
		return recordAwareness{rows: rows, beforeWas: rows, secretLane: secret, shownSecret: secret, secretBeforeWas: secret}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rows, secret = b.protectObject(m, rows, secret)
	e := b.newEval(awarenessPath{base: true})
	obligation := e.obligationProtection(m)
	rows = append(rows, obligation...)
	secret = secret || len(obligation) > 0
	was := e.protectWas(base, rows)
	var inherited bool
	switch {
	case p.Completes != "":
		ref := canonicalReference(p.Completes)
		rows, secret = b.protect(b.carried[ref], rows, secret)
		rows, secret = e.protectAt(ref, rows, secret)
	case p.Pinned:
		rows, secret = e.protectAt(base, rows, secret)
	default:
		// An independent line retains its event's labels and general budget.
		// A line shown alongside its parent keeps them too: the parent may go
		// to the secret block while this line would otherwise go out bare.
		rows, inherited = e.protectAt(base, rows, false)
	}
	if m.Kind == "event" {
		var below bool
		rows, below = e.protectBelow(base, rows, false)
		inherited = inherited || below
	}
	if closing, ok := b.closed[base]; ok && !p.omitClosing {
		rows, secret = b.protect(b.carried[canonicalReference(closing.Ref)], rows, secret)
	}
	// The placement controls only the direct quotation. Every other edge
	// carries unresolved boundaries and leaves source history behind.
	basis := e.basisProtection(m, !p.OmitBasis)
	context := b.appendUnresolved(nil, e.contextInheritance(m, nil, m.Kind == "event"))
	// A boundary the placement already inherited keeps its existing charge.
	context = slices.DeleteFunc(context, func(a memory.KnownAwareness) bool { return slices.Contains(rows, a) })
	rows = append(rows, basis.rows...)
	rows = append(rows, context...)
	secret = secret || basis.secret || len(context) > 0
	// An unqualified label from a public source must not contradict an
	// unresolved boundary on this line. Keep the secret target's history.
	hadWas := len(was) > 0
	all := append(rows, was...)
	turns := fullKnowledgeTurns(all, b.whoKey)
	hidden := map[string]bool{}
	boundaryTargets := map[string]bool{}
	for _, a := range all {
		if isAwarenessBoundary(a) {
			boundaryTargets[a.Target] = true
			who := b.whoKey(a.Who)
			if !resolvesBoundary(turns, a.Target, who, a) {
				hidden[who] = true
			}
		}
	}
	if len(hidden) > 0 {
		conflicts := func(a memory.KnownAwareness) bool {
			return a.Kind == "knows" && hidden[b.whoKey(a.Who)] && !b.secret[a.Target] && !boundaryTargets[a.Target] &&
				!slices.Contains(b.refs(id), a.Target) && !slices.Contains(basis.protectedQuote, a.Target)
		}
		rows = slices.DeleteFunc(rows, conflicts)
		was = slices.DeleteFunc(was, conflicts)
	}
	result := recordAwareness{beforeWas: slices.Clone(rows), secretBeforeWas: secret || inherited}
	result.rows = append(rows, was...)
	result.secretLane = secret || hadWas
	result.shownSecret = result.secretLane || inherited
	return result
}

// RecordProtection is one record's protection as delivery classifies it,
// for every reader of a line (M-14, M-78): the general cost, the secret
// budget, the retained block and a grouped quote read it from here, never
// apart.
type RecordProtection struct {
	// Unresolved is every unresolved boundary the line carries, each once
	// in the order read: its own, an inherited one and a basis's alike
	// (a direct boundary A on a view and a boundary B on the fact its basis
	// names are both here), whatever the placement. OmitBasis never drops
	// one: it controls only whether the quotation is shown (M-14).
	Unresolved []memory.KnownAwareness
	// SecretLane: the secret budget pays for the line.
	SecretLane bool
	// Inherited: the line is protected only by a boundary it inherits from
	// its event or the records below it; the general budget pays, and the
	// line still goes out with its protection (Retained), never bare (M-78).
	Inherited bool
	// Retained: the line is shown with protection labels (SecretLane or
	// Inherited).
	Retained bool
}

// Protected reports whether the line carries any unresolved boundary.
func (p RecordProtection) Protected() bool { return len(p.Unresolved) > 0 }

// Hidden lists the people (whoKey) an unresolved boundary keeps the line
// from, each once, in order.
func (b *AwarenessBook) Hidden(p RecordProtection) []string {
	var out []string
	for _, a := range p.Unresolved {
		if who := b.whoKey(a.Who); who != "" && !slices.Contains(out, who) {
			out = append(out, who)
		}
	}
	return out
}

// PersonKey returns the evaluator's public identity for a person reference.
// A concealed identity relation does not unite the two names.
func (b *AwarenessBook) PersonKey(who string) string { return b.whoKey(who) }

// RecordAwarenessRows is the evaluated audience including inherited knowledge.
// The returned slice is a copy owned by the management projection.
func (b *AwarenessBook) RecordAwarenessRows(id string) []memory.KnownAwareness {
	return slices.Clone(b.resolveRecordAwareness(id, AwarenessPlacement{}).rows)
}

// PersonAwareness projects the evaluated audience for the graph. Public
// references can imply participation only when no protection is unresolved.
// An unaware boundary records absence; hide_from records concealment.
func (b *AwarenessBook) PersonAwareness(id string, people, references []string, p RecordProtection, rows []memory.KnownAwareness) map[string]string {
	status := make(map[string]string, len(people))
	targetFull := map[knowledgeCoordinate]bool{}
	targetPartial := map[knowledgeCoordinate]bool{}
	refs := b.refs(id)
	for _, who := range people {
		status[who] = "absent"
		if !p.Protected() && slices.Contains(references, who) {
			status[who] = "full"
		}
	}
	for _, a := range rows {
		who := b.whoKey(a.Who)
		if _, ok := status[who]; !ok || a.Kind != "knows" || !slices.Contains(refs, a.Target) {
			continue
		}
		key := knowledgeCoordinate{a.Target, who}
		if IsFullKnowledge(a) {
			status[who] = "full"
			targetFull[key] = true
		} else {
			targetPartial[key] = true
		}
	}
	for key := range targetFull {
		if p.Protected() && !targetFull[knowledgeCoordinate{id, key.who}] {
			status[key.who] = "partial"
		}
	}
	for key := range targetPartial {
		if !targetFull[key] {
			status[key.who] = "partial"
		}
	}
	for _, a := range p.Unresolved {
		who := b.whoKey(a.Who)
		if _, ok := status[who]; ok {
			knowledge := b.explicitKnowledge(p, rows, id, who)
			if knowledge.Partial {
				status[who] = "partial"
			} else if knowledge.Concealed {
				status[who] = "concealed"
			} else {
				status[who] = "absent"
			}
		}
	}
	return status
}

// RecordProtection reads record id's protection with placement p on the
// same rules as delivery (resolveRecordAwareness). With OmitBasis the
// boundaries the full placement reads are kept too, so muting a source
// never erases protection (M-14).
func (b *AwarenessBook) RecordProtection(id string, p AwarenessPlacement) RecordProtection {
	return b.recordProtection(id, p, b.resolveRecordAwareness(id, p))
}

func (b *AwarenessBook) recordProtection(id string, p AwarenessPlacement, line recordAwareness) RecordProtection {
	rows := line.rows
	if p.OmitBasis {
		full := p
		full.OmitBasis = false
		rows = slices.Concat(rows, b.resolveRecordAwareness(id, full).rows)
	}
	out := RecordProtection{SecretLane: line.secretLane, Retained: line.shownSecret}
	turns := fullKnowledgeTurns(rows, b.whoKey)
	seen := map[memory.KnownAwareness]bool{}
	for _, a := range rows {
		if isAwarenessBoundary(a) && !seen[a] && !resolvesBoundary(turns, a.Target, b.whoKey(a.Who), a) {
			seen[a] = true
			out.Unresolved = append(out.Unresolved, a)
		}
	}
	if len(out.Unresolved) > 0 {
		out.Retained = true
	}
	out.Inherited = out.Retained && !out.SecretLane
	return out
}

type objectProtector func(*memory.KnownMemory, int64, []memory.KnownAwareness, bool) ([]memory.KnownAwareness, bool)

// objectOriginProtector is the object protector that also names, when
// origins is not nil, the boundary each row it adds comes from (appended to
// *origins in the order the rows are added): the fact's id, or the body
// boundary's pregnancy target. With origins nil it is the protector.
type objectOriginProtector func(m *memory.KnownMemory, sourceJob int64, own []memory.KnownAwareness, secret bool, origins *[]string) ([]memory.KnownAwareness, bool)

func (b *AwarenessBook) protectObject(m *memory.KnownMemory, rows []memory.KnownAwareness, secret bool) ([]memory.KnownAwareness, bool) {
	return b.protectObjectForJob(m, m.Job, rows, secret)
}

// secretObjectProtectionWithOrigins is the object protector with the origin
// of each row it adds (objectOriginProtector); the rows and the secret flag
// are the same whether origins is asked for or not.
func secretObjectProtectionWithOrigins(k memory.Known, aware map[string][]memory.KnownAwareness, whoKey func(string) string, publicIDs map[string]string) objectOriginProtector {
	if len(aware) == 0 && len(k.BodyBoundaries) == 0 {
		return func(_ *memory.KnownMemory, _ int64, rows []memory.KnownAwareness, secret bool, _ *[]string) ([]memory.KnownAwareness, bool) {
			return rows, secret
		}
	}
	entities := map[string]memory.KnownName{}
	people := map[string]bool{}
	knownNames := map[string]string{}
	idsByName := map[string]string{}
	publicNames := map[string][]string{}
	personNames := map[string][]string{}
	for _, e := range k.Names {
		name := strings.TrimSpace(e.Name)
		knownNames[e.ID] = name
		if id, ok := idsByName[name]; ok && id != e.ID {
			idsByName[name] = "" // A literal name must identify a single entity.
		} else {
			idsByName[name] = e.ID
		}
		if strings.TrimSpace(e.Type) == "" || memory.PersonType(e.Type) {
			people[e.ID] = true
			if name != "" && whoKey(name) == whoKey(e.ID) {
				id := whoKey(e.ID)
				personNames[id] = append(personNames[id], name)
			}
		} else if utf8.RuneCountInString(name) >= 2 {
			entities[e.ID] = e
		}
		if utf8.RuneCountInString(name) >= 2 && whoKey(name) == whoKey(e.ID) {
			id := whoKey(e.ID)
			publicNames[id] = append(publicNames[id], name)
		}
	}
	resolveID := func(ref string) string {
		ref = strings.TrimSpace(ref)
		if _, ok := knownNames[ref]; ok {
			return ref
		}
		return idsByName[ref]
	}
	type boundary struct {
		id         string
		origin     string // its own record (id) or body target, for provenance only
		subjectIDs []string
		objectIDs  []string
		body       string
		pregnancy  bool
		rows       []memory.KnownAwareness
	}
	jobs := map[int64][]boundary{}
	type pregnancyBoundary struct {
		job             int64
		subject         string
		target          string
		row             memory.KnownAwareness
		priorDisclosure int
		episodeAfter    int

		// the episode's start and end turns (end 0: under way), M-10
		episodeStart, episodeEnd int
	}
	var pregnancies []pregnancyBoundary
	memoryJobs := make(map[string]int64, len(k.Memories))
	for _, sec := range k.Memories {
		memoryJobs[sec.ID] = sec.Job
		if sec.Kind != "fact" || len(aware[sec.ID]) == 0 {
			continue
		}
		var rows []memory.KnownAwareness
		turns := fullKnowledgeTurns(aware[sec.ID], whoKey)
		for _, a := range aware[sec.ID] {
			if isAwarenessBoundary(a) && !resolvesBoundary(turns, sec.ID, whoKey(a.Who), a) {
				rows = append(rows, a)
			}
		}
		if len(rows) > 0 {
			objectIDs := awarenessAboutParts(sec.About, knownNames)
			var subjectIDs []string
			if len(objectIDs) == 0 {
				subjectID := resolveID(sec.About)
				subjectIDs = []string{cmp.Or(publicIDs[subjectID], subjectID)}
				// the entity is looked up by the resolved id, as a name
				// about reads (hotfix 1.8.3)
				objectIDs = []string{subjectID}
			} else {
				subjectIDs = make([]string, 0, len(objectIDs))
				for _, id := range objectIDs {
					subjectIDs = append(subjectIDs, cmp.Or(publicIDs[id], id))
				}
			}
			jobs[sec.Job] = append(jobs[sec.Job], boundary{
				id: sec.ID, origin: sec.ID, subjectIDs: subjectIDs, objectIDs: objectIDs, body: sec.Body,
				pregnancy: pregnancyTopic(sec.Body), rows: rows,
			})
		}
	}
	if len(k.BodyBoundaries) > 0 {
		turns, public := pregnancyKnowledgeTurns(k, aware, whoKey)
		for _, body := range k.BodyBoundaries {
			subject := whoKey(body.Who)
			target := pregnancyAwarenessTarget(subject, body.EpisodeID)
			var rows []memory.KnownAwareness
			for _, a := range body.Awareness {
				disclosure := max(public[target], turns[knowledgeCoordinate{target, whoKey(a.Who)}])
				if subject != "" && isAwarenessBoundary(a) && disclosure <= a.Turn {
					pregnancies = append(pregnancies, pregnancyBoundary{body.Job, subject, target, a, disclosure, body.EpisodeAfter, body.EpisodeStart, body.EpisodeEnd})
					rows = append(rows, a)
				}
			}
			if len(rows) > 0 {
				jobs[body.Job] = append(jobs[body.Job], boundary{origin: target, subjectIDs: []string{subject}, pregnancy: true, rows: rows})
			}
		}
	}
	// Where a job's boundaries can be reached from: the stored objects they are
	// about (by id, or by a name written in a record's prose) and the people
	// they are about (an owner's view). The places are in the boundaries' order.
	type boundaryIndex struct {
		objects   []string         // each object once
		byObject  map[string][]int // object id -> places
		bySubject map[string][]int // person -> places
	}
	index := make(map[int64]*boundaryIndex, len(jobs))
	for job, list := range jobs {
		x := &boundaryIndex{byObject: map[string][]int{}, bySubject: map[string][]int{}}
		for i, b := range list {
			for _, id := range b.objectIDs {
				if _, ok := entities[id]; !ok || id == "" {
					continue
				}
				if x.byObject[id] == nil {
					x.objects = append(x.objects, id)
				}
				x.byObject[id] = append(x.byObject[id], i)
			}
			for _, id := range b.subjectIDs {
				x.bySubject[id] = append(x.bySubject[id], i)
			}
		}
		index[job] = x
	}
	return func(m *memory.KnownMemory, sourceJob int64, own []memory.KnownAwareness, secret bool, origins *[]string) ([]memory.KnownAwareness, bool) {
		boundaries := jobs[sourceJob]
		if len(boundaries) == 0 && len(pregnancies) == 0 {
			return own, secret
		}
		compositeIDs := awarenessAboutParts(m.About, knownNames)
		aboutIDs := compositeIDs
		if len(aboutIDs) == 0 {
			if id := resolveID(m.About); id != "" {
				aboutIDs = []string{id}
			}
		}
		targets := func(who string) bool {
			return slices.ContainsFunc(aboutIDs, func(id string) bool { return id != "" && whoKey(id) == who })
		}
		ownerID := resolveID(m.Owner)
		ownerID = cmp.Or(publicIDs[ownerID], ownerID)
		// The boundaries below that can reach the record: about an object it is
		// about or its prose names, about its owner (a view), and, for a fact
		// about an object, every one, since their own prose may name it. The
		// checks themselves are the loop's, in the boundaries' order.
		var reach []int
		if len(boundaries) > 0 {
			x := index[sourceJob]
			if m.Kind == "fact" && slices.ContainsFunc(aboutIDs, func(id string) bool { _, ok := entities[id]; return ok }) {
				for i := range boundaries {
					reach = append(reach, i)
				}
			} else {
				for _, id := range x.objects {
					if slices.Contains(aboutIDs, id) || strings.Contains(m.Body, entities[id].Name) {
						reach = append(reach, x.byObject[id]...)
					}
				}
				if m.Kind == "view" && ownerID != "" {
					reach = append(reach, x.bySubject[ownerID]...)
				}
				slices.Sort(reach)
				reach = slices.Compact(reach)
			}
		}
		pregnant := pregnancyTopic(m.Body)
		if len(reach) == 0 && (!pregnant || len(pregnancies) == 0) {
			return own, secret
		}
		// whose pregnancy the text describes, once for each subject and viewer
		type subjectViewer struct{ subject, viewer string }
		elsewhere := map[subjectViewer]bool{}
		attributed := func(subject, viewer string) bool {
			key := subjectViewer{subject, viewer}
			v, ok := elsewhere[key]
			if !ok {
				v = pregnancyAttributedElsewhere(m.Body, subject, viewer, personNames)
				elsewhere[key] = v
			}
			return v
		}
		aboutBase, _, _ := strings.Cut(strings.TrimSpace(m.About), ".")
		aboutJob, aboutMemory := memoryJobs[aboutBase]
		selfOrSameJob := targets(ownerID) || (aboutMemory && aboutJob == m.Job)
		turns := fullKnowledgeTurns(aware[m.ID], whoKey)
		type appliedBoundary struct{ target, viewer, kind string }
		applied := map[appliedBoundary]bool{}
		if pregnant {
			for _, b := range pregnancies {
				a := b.row
				if b.episodeAfter > 0 && m.Turn <= b.episodeAfter {
					continue
				}
				// M-10: a later record of the same episode ("8주째", a turn
				// after the secret confirmation) stays inside the episode's
				// boundary until it is disclosed; an undisclosed boundary is
				// the only one listed here (disclosure <= a.Turn), and a
				// record after the episode ended is another time's
				laterInEpisode := m.Turn > a.Turn && b.episodeStart <= m.Turn &&
					(b.episodeEnd == 0 || m.Turn <= b.episodeEnd)
				if m.Job != b.job && !laterInEpisode && (m.Turn > a.Turn || a.Turn-m.Turn > 5 ||
					(b.priorDisclosure > 0 && b.priorDisclosure >= m.Turn)) {
					continue
				}
				viewer := whoKey(a.Who)
				// M-13: a joint about naming the subject with another person
				// ("미나,소라") is still about the subject; whose pregnancy
				// each clause is decides (attributedElsewhere), so the second
				// party's boundary is never dropped for the first's
				otherPerson := !targets(b.subject) && slices.ContainsFunc(aboutIDs, func(id string) bool {
					return people[id] && whoKey(id) != b.subject
				})
				attributedElsewhere := attributed(b.subject, viewer)
				subjectMatch := false
				switch m.Kind {
				case "fact":
					subjectMatch = targets(b.subject) && !otherPerson && !attributedElsewhere
				case "view":
					otherThirdPerson := !targets(b.subject) && slices.ContainsFunc(aboutIDs, func(id string) bool {
						return people[id] && whoKey(id) != b.subject && whoKey(id) != viewer
					})
					subjectMatch = !otherThirdPerson && !attributedElsewhere && (targets(b.subject) ||
						ownerID == b.subject && (len(aboutIDs) == 0 || targets(viewer)))
				case "event":
					subjectMatch = targets(b.subject) && !otherPerson && !attributedElsewhere
					if !subjectMatch && !otherPerson && !attributedElsewhere && !slices.ContainsFunc(aboutIDs, func(id string) bool { return people[id] }) {
						subjectMatch = slices.ContainsFunc(publicNames[b.subject], func(name string) bool { return mentions(m.Body, name) })
						if r := m.Roles; r != nil {
							isSubject := func(id string) bool { return whoKey(id) == b.subject }
							subjectMatch = subjectMatch || slices.ContainsFunc(r.Actor, isSubject) || slices.ContainsFunc(r.Target, isSubject)
						}
					}
				}
				isViewer := func(id string) bool { return whoKey(id) == viewer }
				if !subjectMatch || resolvesBoundary(turns, m.ID, viewer, a) ||
					slices.ContainsFunc(m.SeenBy, isViewer) {
					continue
				}
				// M-12: the subject taking part in the scene does not tell her
				// a pregnancy the story says she does not know herself
				selfUnaware := viewer == b.subject && a.Kind == "unaware"
				if r := m.Roles; r != nil && !selfUnaware && (slices.ContainsFunc(r.Actor, isViewer) ||
					slices.ContainsFunc(r.Target, isViewer) || slices.ContainsFunc(r.Speaker, isViewer) ||
					slices.ContainsFunc(r.Listener, isViewer)) {
					continue
				}
				key := appliedBoundary{b.target, viewer, a.Kind}
				if applied[key] {
					continue
				}
				applied[key] = true
				a.Target = m.ID
				own = append(own, a)
				if origins != nil {
					*origins = append(*origins, b.target)
				}
				secret = true
			}
		}
		for _, i := range reach {
			b := boundaries[i]
			if m.ID == b.id {
				continue
			}
			forward := slices.ContainsFunc(b.objectIDs, func(id string) bool {
				object, ok := entities[id]
				return ok && id != "" && (slices.Contains(aboutIDs, id) || strings.Contains(m.Body, object.Name))
			})
			reverse := m.Kind == "fact" && slices.ContainsFunc(aboutIDs, func(id string) bool {
				object, ok := entities[id]
				return ok && mentions(b.body, strings.TrimSpace(object.Name))
			})
			ownerView := sourceJob == m.Job && m.Kind == "view" && ownerID != "" && slices.Contains(b.subjectIDs, ownerID)
			if !forward && !reverse && !ownerView {
				continue
			}
			for _, a := range b.rows {
				viewer := whoKey(a.Who)
				if !forward && !reverse {
					targetsViewer := targets(viewer)
					mentionsViewer := slices.ContainsFunc(publicNames[viewer], func(name string) bool {
						return mentions(m.Body, name)
					})
					linksToBoundary := func(ref string) bool {
						base, _, _ := strings.Cut(canonicalReference(ref), ".")
						return b.id != "" && base == b.id
					}
					linked := linksToBoundary(m.At) || (m.Basis != nil &&
						(linksToBoundary(m.Basis.Ref) || slices.ContainsFunc(memory.SourceParts(m.Basis.From), linksToBoundary)))
					topic := (b.pregnancy && pregnant) || (b.body != "" && strings.Contains(m.Body, b.body))
					if !targetsViewer && !(selfOrSameJob && (linked || (mentionsViewer && topic))) {
						continue
					}
				}
				if b.id == "" && b.pregnancy {
					subject := b.subjectIDs[0]
					if pregnant && (!targets(subject) && slices.ContainsFunc(aboutIDs, func(id string) bool { return people[id] && whoKey(id) != subject && whoKey(id) != viewer }) || attributed(subject, viewer)) {
						continue
					}
					key := appliedBoundary{b.origin, viewer, a.Kind}
					if applied[key] {
						continue
					}
					applied[key] = true
				}
				if resolvesBoundary(turns, m.ID, viewer, a) {
					continue
				}
				a.Target = m.ID
				own = append(own, a)
				if origins != nil {
					*origins = append(*origins, b.origin)
				}
				secret = true
			}
		}
		return own, secret
	}
}

// A possessive or grammatical subject directly attached to pregnancy
// phrasing identifies whose pregnancy the text describes.
var otherPregnancyPrefix = regexp.MustCompile(`^(?:['’]s\s+pregnancy\b|\s+is\s+pregnan|의\s*임신|[가이]\s*임신\s*(?:(?:했다|했음|하였다|중이다|이다|되었다|됐다|했어|했어요|됐어|됐어요)(?:$|[\s.,!?])|중(?:$|[.,!?])))`)
var relativePregnancy = regexp.MustCompile(`^(?:의\s*(?:언니|누나|동생|여동생|딸|어머니|엄마|아내|친구|형수|며느리)[가이은는]?\s*임신|['’]s\s+(?:sister|daughter|mother|wife|friend)\s+(?:is\s+)?pregnan)`)

func pregnancyAttributedElsewhere(body, subject, viewer string, names map[string][]string) bool {
	text := strings.ToLower(body)
	masked := make([]bool, len(text))
	matched := false
	for id, aliases := range names {
		if id == viewer {
			continue
		}
		for _, name := range aliases {
			name = strings.ToLower(name)
			for from := 0; from < len(text); {
				i := strings.Index(text[from:], name)
				if i < 0 {
					break
				}
				at := from + i
				end := at + len(name)
				tail := text[end:]
				if nameBoundaryBefore(text, at) {
					loc := relativePregnancy.FindStringIndex(tail)
					if loc == nil && id != subject {
						loc = otherPregnancyPrefix.FindStringIndex(tail)
					}
					if loc != nil {
						matched = true
						spanEnd := end + loc[1]
						for j := at; j < spanEnd; j++ {
							masked[j] = true
						}
					}
				}
				from = end
			}
		}
	}
	if !matched {
		return false
	}
	var residual strings.Builder
	for i, isMasked := range masked {
		if !isMasked {
			residual.WriteByte(text[i])
		} else if i == 0 || !masked[i-1] {
			residual.WriteByte(' ')
		}
	}
	return !pregnancyTopic(residual.String())
}

func pregnancyAwarenessTarget(subject string, episode ...string) string {
	target := "body:pregnancy:" + subject
	if len(episode) > 0 && episode[0] != "" {
		target += ":" + episode[0]
	}
	return target
}

var concealmentCue = regexp.MustCompile(`(?i)비밀|숨기|숨겼|말하지|밝히지|알리지|드러내지|입을\s*다물|누설|발설|\b(?:never|don['’]?t|do\s+not|not|mustn['’]?t|must\s+not|can['’]?t|cannot|shouldn['’]?t|should\s+not|without)\s+(?:ever\s+)?(?:reveal|disclose|divulge|mention|tell|speak\s+of|say\s+anything)\b|\b(?:secret|hide|hiding|conceal|keep\s+(?:it\s+|this\s+)?(?:secret|quiet|mum)|keep\b[^\n]*\bfrom|stay\s+silent|breathe\s+a\s+word)\b`)

var pregnancyParaphrases = []string{"아기가 생겼", "아기를 가졌", "애가 생겼", "애를 가졌", "아이가 생겼", "아이를 가졌", "뱃속", "입덧", "산부인과", "출산", "분만", "유산했", "유산하", "유산된", "자연유산", "유산 위기", "유산 위험", "유산 기미", "유산 징후", "유산 가능성", "유산 후", "유산을 겪", "계류유산", "절박유산", "expecting a baby", "having a baby"}

func pregnancyTopic(body string) bool {
	text := strings.ToLower(body)
	return slices.ContainsFunc(pregnancyTerms, func(term string) bool { return strings.Contains(text, term) }) ||
		slices.ContainsFunc(pregnancyParaphrases, func(term string) bool { return strings.Contains(text, term) }) ||
		(strings.Contains(text, "테스트기") && strings.Contains(text, "두 줄"))
}

// The active snapshot supplies disclosure from confirmations and from
// facts that carry a pregnancy audience boundary for the same person.
func pregnancyKnowledgeTurns(k memory.Known, aware map[string][]memory.KnownAwareness, whoKey func(string) string) (map[knowledgeCoordinate]int, map[string]int) {
	subjects := make(map[string][]memory.KnownBodyBoundary)
	public := make(map[string]int)
	var rows []memory.KnownAwareness
	for _, b := range k.BodyBoundaries {
		subject := whoKey(b.Who)
		target := pregnancyAwarenessTarget(subject, b.EpisodeID)
		subjects[subject] = append(subjects[subject], b)
		for _, a := range b.Awareness {
			if a.Kind == "public" {
				public[target] = max(public[target], a.Turn)
				continue
			}
			a.Target = target
			rows = append(rows, a)
		}
	}
	for _, m := range k.Memories {
		subject := whoKey(m.About)
		var target string
		var start int
		for _, b := range subjects[subject] {
			if target == "" || (b.EpisodeStart <= m.Turn && b.EpisodeStart >= start) {
				target = pregnancyAwarenessTarget(subject, b.EpisodeID)
				start = b.EpisodeStart
			}
		}
		if m.Kind != "fact" || target == "" || !slices.ContainsFunc(aware[m.ID], isAwarenessBoundary) || !pregnancyTopic(m.Body) {
			continue
		}
		for _, a := range aware[m.ID] {
			a.Target = target
			rows = append(rows, a)
		}
	}
	return fullKnowledgeTurns(rows, whoKey), public
}

// AwarenessProvenance is one boundary a record carries from another record
// (1.10, the memory screen's inherited awareness): the stored boundary row
// (its Target is the record it comes from, its Turn that record's turn)
// and why the record carries it.
type AwarenessProvenance struct {
	memory.KnownAwareness
	// Reason: object | obligation | was | at | secret_below | closed | basis
	// | context, or retired when the record it comes from is retired
	Reason string
}

// RecordProvenance lists the unresolved boundaries record id carries from
// other records, as a line of its own (the default placement) reads them
// in resolveRecordAwareness; the record's own and its effects' rows are not
// listed. Read only: it evaluates with the same memo keys and never changes
// an entry or a slice the memo holds (every result is copied before use).
// A knows row resolves only a boundary on its own target, as in delivery,
// so a record's own knows never clears what it inherits.
func (b *AwarenessBook) RecordProvenance(id string) []AwarenessProvenance {
	base, _, _ := strings.Cut(canonicalReference(id), ".")
	m := b.byID[base]
	if m == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	own := map[string]bool{}
	for _, ref := range b.refs(base) {
		own[ref] = true
	}
	type part struct {
		reason string
		rows   []memory.KnownAwareness
	}
	var parts []part
	add := func(reason string, rows []memory.KnownAwareness) {
		if len(rows) > 0 {
			parts = append(parts, part{reason, slices.Clone(rows)})
		}
	}
	direct, _ := b.protect(b.refs(base), nil, false)
	direct = slices.Clone(direct)
	// The object protector moves the rows it carries onto m (delivery
	// resolves them against m's own knows); here each keeps its origin, the
	// exact boundary that matched (two facts of one job holding equal rows
	// are told apart by which one protects the object m names).
	var objectFrom []string
	object, _ := b.objectOrigins(m, m.Job, nil, false, &objectFrom)
	add("object", provenanceTargets(slices.Clone(object), 0, objectFrom))
	e := b.newEval(awarenessPath{base: true})
	obligation := slices.Clone(e.obligationProtection(m))
	add("obligation", obligation)
	// protectWas moves every replaced record's boundary onto base and drops
	// the ones base's own rows (its knows, the object and obligation rows,
	// as resolveRecordAwareness passes them) resolve on base; the listing
	// applies the same filter but keeps the record each row comes from.
	ownRows := slices.Concat(direct, object, obligation)
	ownTurns := fullKnowledgeTurns(ownRows, b.whoKey)
	var was []memory.KnownAwareness
	for _, ref := range b.wasIDs(m) {
		for _, a := range e.wasSourceOrigins(ref, m.Turn, m) {
			if isAwarenessBoundary(a) && !resolvesBoundary(ownTurns, base, b.whoKey(a.Who), a) {
				was = append(was, a)
			}
		}
	}
	add("was", was)
	at, _ := e.protectAt(base, nil, false)
	add("at", at)
	if m.Kind == "event" {
		below, _ := e.protectBelow(base, nil, false)
		add("secret_below", below)
	}
	if closing, ok := b.closed[base]; ok {
		closed, _ := b.protect(b.carried[canonicalReference(closing.Ref)], nil, false)
		add("closed", closed)
	}
	add("basis", e.basisProtection(m, true).rows)
	add("context", e.contextInheritance(m, nil, m.Kind == "event"))
	all := slices.Clone(direct)
	for _, p := range parts {
		all = append(all, p.rows...)
	}
	turns := fullKnowledgeTurns(all, b.whoKey)
	var out []AwarenessProvenance
	seen := map[memory.KnownAwareness]bool{}
	for _, p := range parts {
		for _, a := range p.rows {
			if !isAwarenessBoundary(a) || own[a.Target] || seen[a] || resolvesBoundary(turns, a.Target, b.whoKey(a.Who), a) {
				continue
			}
			seen[a] = true
			reason := p.reason
			if origin, _, _ := strings.Cut(a.Target, "."); b.byID[origin] == nil && len(b.retiredBases[origin]) > 0 {
				reason = "retired"
			}
			out = append(out, AwarenessProvenance{KnownAwareness: a, Reason: reason})
		}
	}
	return out
}

// provenanceTargets gives the rows the object protector added, from index
// from on, the origin it named for each (origins in the same order); a row
// without one keeps its target. rows is a copy the caller owns.
func provenanceTargets(rows []memory.KnownAwareness, from int, origins []string) []memory.KnownAwareness {
	for i, origin := range origins {
		if at := from + i; at < len(rows) && origin != "" {
			rows[at].Target = origin
		}
	}
	return rows
}

// wasSourceOrigins is wasSource for RecordProvenance: the same walk (read
// from the same memo, never changed), with each object row a replaced
// record moves onto current given the boundary it comes from, as the
// object protector matched it. The rows are new; delivery uses wasSource.
func (e *awarenessEval) wasSourceOrigins(ref string, before int, current *memory.KnownMemory) []memory.KnownAwareness {
	walk := e.wasWalk(ref, before)
	if walk == nil {
		return nil
	}
	b := e.b
	var rows []memory.KnownAwareness
	seen := make(map[*awarenessMemo]bool)
	var visit func(*awarenessMemo)
	visit = func(w *awarenessMemo) {
		if seen[w] {
			return
		}
		seen[w] = true
		for _, p := range w.parts {
			rows = append(rows, p.rows...)
			if p.object != nil {
				m := p.object
				if current != nil && isStateSlot(current.Slot) && isStateSlot(m.Slot) &&
					b.whoKey(current.About) != "" && b.whoKey(current.About) == b.whoKey(m.About) {
					// as wasObject: the object boundary moved onto current
					var from []string
					at := len(rows)
					rows, _ = b.objectOrigins(current, m.Job, rows, false, &from)
					rows = provenanceTargets(rows, at, from)
				} else {
					rows, _ = b.protectObject(m, rows, false)
				}
			}
			if p.sub != nil {
				visit(p.sub)
			}
		}
	}
	visit(walk)
	return uniqueAwareness(rows)
}
