package store

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

// IsFullKnowledge reports whether a knows row can resolve a knowledge boundary.
func IsFullKnowledge(a memory.KnownAwareness) bool {
	if a.Kind != "knows" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(a.Via)) {
	case "추측", "추정", "짐작", "의심", "guess", "guessed", "speculation", "suspect", "suspected", "inferred", "rumor", "rumour", "소문":
		return false
	}
	switch strings.ToLower(strings.TrimSpace(a.Extent)) {
	case "부분", "일부", "부분적", "partial", "partially", "incomplete", "fragment", "vague":
		return false
	}
	return true
}

type EpistemicStatus string

const (
	Known           EpistemicStatus = "Known"
	PartialOrGuess  EpistemicStatus = "PartialOrGuess"
	HiddenOrUnaware EpistemicStatus = "HiddenOrUnaware"
	PublicDefault   EpistemicStatus = "PublicDefault"
)

// AwarenessPlacement describes the text shown with the record. Zero represents
// a standalone line with its available basis.
type AwarenessPlacement struct {
	Completes       string // absent parent whose protection this line carries
	AlongsideParent bool   // parent is shown separately on the same delivery
	Pinned          bool
	OmitBasis       bool // its source text is muted or unavailable
}

// RecordAwareness describes one person's knowledge and the line's delivery
// classification. Unresolved contains the effective boundaries for all people.
// Secret includes historical annotations; SecretLane says which budget pays.
type RecordAwareness struct {
	Status     EpistemicStatus
	Unresolved []memory.KnownAwareness
	Secret     bool
	SecretLane bool
}

// AwarenessBook indexes one active, alias-hydrated Known snapshot. The caller
// should keep the snapshot immutable while using the book.
type AwarenessBook struct {
	names               map[string]string
	aware               map[string][]memory.KnownAwareness
	secret              map[string]bool
	byID                map[string]*memory.KnownMemory
	carried             map[string][]string
	secretBelow         map[string][]string
	atChildren          map[string][]string
	jobQuotes           map[jobQuoteKey][]string
	retiredLinks        map[string][]retiredSourceLink
	closed              map[string]memory.StatusEffect
	retiredBases        map[string][]memory.KnownAwareness
	whoKey              func(string) string
	protectObjectForJob objectProtector
}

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
	b := &AwarenessBook{
		names:        awarenessNames(k),
		aware:        make(map[string][]memory.KnownAwareness),
		secret:       make(map[string]bool),
		byID:         make(map[string]*memory.KnownMemory, len(k.Memories)),
		carried:      make(map[string][]string),
		secretBelow:  make(map[string][]string),
		atChildren:   make(map[string][]string),
		jobQuotes:    make(map[jobQuoteKey][]string),
		retiredLinks: make(map[string][]retiredSourceLink),
		closed:       memory.StatusEffects(k),
	}
	var retired []memory.KnownAwareness
	for _, a := range k.Awareness {
		if a.Kind == retiredSourceKind {
			if id, ok := strings.CutPrefix(a.Target, retiredBasisPrefix); ok {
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
			ref := m.ID + "." + strconv.Itoa(i+1)
			refs = append(refs, ref)
			b.carried[ref] = []string{m.ID, ref}
		}
		b.carried[m.ID] = refs
		if m.At != "" {
			at, _, _ := strings.Cut(m.At, ".")
			b.atChildren[at] = append(b.atChildren[at], m.ID)
			if slices.ContainsFunc(refs, func(ref string) bool { return b.secret[ref] }) {
				b.secretBelow[at] = append(b.secretBelow[at], m.ID)
			}
		}
	}
	if len(retired) != 0 {
		b.indexRetiredBases(k, retired)
	}
	b.protectObjectForJob = secretObjectProtectionWithKey(k, b.aware, b.whoKey, publicIDs)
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
			a.Target = ref
			if !slices.Contains(b.retiredBases[ref], a) {
				b.retiredBases[ref] = append(b.retiredBases[ref], a)
			}
		}
	}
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
		if _, ok := names[who]; ok {
			return key(who)
		}
		if canonical, ok := literals[who]; ok && !ambiguous[who] {
			return canonical
		}
		return who
	}
}

func (b *AwarenessBook) aboutKeys(about string) []string {
	if parts := compositeAbout(about, b.names); len(parts) > 0 {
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

// compositeAbout accepts a list only when every token identifies a named entity.
func compositeAbout(about string, entities map[string]string) []string {
	if !strings.Contains(about, ",") {
		return nil
	}
	parts := strings.Split(about, ",")
	for i, part := range parts {
		id := strings.TrimSpace(part)
		if id == "" || strings.TrimSpace(entities[id]) == "" {
			return nil
		}
		parts[i] = id
	}
	return parts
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
	turn, ok := turns[knowledgeCoordinate{target, who}]
	return ok && turn >= hidden.Turn
}

// PersonKnowsRecord reads the supplied placement using Deliver's awareness rules.
func (b *AwarenessBook) PersonKnowsRecord(person, record string, placement AwarenessPlacement) RecordAwareness {
	line := b.resolveRecordAwareness(record, placement)
	result := RecordAwareness{Status: PublicDefault, Secret: line.shownSecret, SecretLane: line.secretLane}
	who := b.whoKey(person)
	turns := fullKnowledgeTurns(line.rows, b.whoKey)
	for _, a := range line.rows {
		key := b.whoKey(a.Who)
		if isAwarenessBoundary(a) && !resolvesBoundary(turns, a.Target, key, a) {
			result.Unresolved = append(result.Unresolved, a)
			if key == who {
				result.Status = HiddenOrUnaware
			}
		}
	}
	if result.Status != HiddenOrUnaware {
		for _, ref := range b.refs(record) {
			for _, a := range b.aware[ref] {
				if a.Kind != "knows" || b.whoKey(a.Who) != who {
					continue
				}
				if IsFullKnowledge(a) {
					result.Status = Known
				} else if result.Status == PublicDefault {
					result.Status = PartialOrGuess
				}
			}
		}
	}
	return result
}

func (b *AwarenessBook) refs(id string) []string {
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

func (b *AwarenessBook) protectAt(id string, rows []memory.KnownAwareness, secret bool, path awarenessPath) ([]memory.KnownAwareness, bool) {
	seen := map[string]bool{id: true}
	for m := b.byID[id]; m != nil && m.At != ""; m = b.byID[id] {
		id, _, _ = strings.Cut(m.At, ".")
		if path[id] || seen[id] {
			break
		}
		seen[id] = true
		rows, secret = b.protect(b.carried[m.At], rows, secret)
	}
	return rows, secret
}

func (b *AwarenessBook) protectBelow(id string, rows []memory.KnownAwareness, secret bool, path awarenessPath) ([]memory.KnownAwareness, bool) {
	for _, below := range b.secretBelow[id] {
		if !path[below] {
			rows, secret = b.protect(b.carried[below], rows, secret)
		}
	}
	return rows, secret
}

// A holder's obligation can inherit a sibling fact's boundary through a
// shared event reference or a shared quotation from the same generation.
func (b *AwarenessBook) obligationProtection(m *memory.KnownMemory, path awarenessPath) []memory.KnownAwareness {
	if m.Kind != "fact" || (m.Mode != "의무" && m.Slot != "의무") {
		return nil
	}
	var atSiblings, quoteSiblings []string
	if m.At != "" {
		event, _, _ := strings.Cut(m.At, ".")
		if parent := b.byID[event]; parent != nil && parent.Kind == "event" {
			atSiblings = b.atChildren[event]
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
	for _, id := range slices.Concat(atSiblings, quoteSiblings) {
		if id == m.ID || path[id] || seen[id] {
			continue
		}
		seen[id] = true
		source := b.byID[id]
		sourceKey, sourceHasQuote := obligationQuoteKey(source)
		sameQuote := hasQuote && sourceHasQuote && sourceKey == key
		if source.Kind != "fact" || (!sameQuote && source.At != m.At) {
			continue
		}
		sameSubject := sameQuote && slices.ContainsFunc(b.aboutKeys(source.About), func(who string) bool {
			return slices.Contains(about, who)
		})
		hasHolder := false
		for _, ref := range b.refs(id) {
			rows := b.aware[ref]
			knows := slices.ContainsFunc(rows, func(a memory.KnownAwareness) bool {
				who := b.whoKey(a.Who)
				return who != "" && IsFullKnowledge(a) && (slices.Contains(about, who) || slices.ContainsFunc(m.To, func(to string) bool {
					return b.whoKey(to) == who
				}))
			})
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
			path[id] = true
			// Each sibling is inspected once. Explicit graph links still apply
			// their own inheritance rules, including any obligations they reach.
			rows := b.contextSource(source, path, false)
			rows = b.contextAt(source.At, source.Turn, path, rows, source.At != m.At)
			turns := fullKnowledgeTurns(rows, b.whoKey)
			for _, a := range rows {
				if isAwarenessBoundary(a) && !resolvesBoundary(turns, a.Target, b.whoKey(a.Who), a) {
					addBoundary(a)
				}
			}
			delete(path, id)
		}
	}
	return result
}

type retiredSourceLink struct {
	ref, field string
	turn       int
}

// The path is shared only by ancestors of the current edge. A second route
// to the same record can select another effect or apply another audience rule.
type awarenessPath map[string]bool

func (b *AwarenessBook) protectWas(id string, own []memory.KnownAwareness, path awarenessPath) []memory.KnownAwareness {
	m := b.byID[id]
	if m == nil {
		return nil
	}
	was := memoryWasIDs(m)
	if len(was) == 0 {
		return nil
	}
	var prior []memory.KnownAwareness
	for _, ref := range was {
		prior = b.wasSource(ref, m.Turn, m, path, prior)
	}
	return b.replacementBoundaries(id, own, prior)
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

func (b *AwarenessBook) wasSource(ref string, before int, current *memory.KnownMemory, path awarenessPath, rows []memory.KnownAwareness) []memory.KnownAwareness {
	id, _, _ := strings.Cut(ref, ".")
	if path[id] {
		return rows
	}
	path[id] = true
	defer delete(path, id)
	m := b.byID[id]
	if m == nil {
		retired, _ := b.retiredProtection(id, before, path, true, current)
		return append(rows, retired...)
	}
	// The new value needs its own disclosure, even if the previous value
	// had already been disclosed. Preserve the previous value's history here.
	rows = append(rows, b.aware[id]...)
	if current != nil && isStateSlot(current.Slot) && isStateSlot(m.Slot) &&
		b.whoKey(current.About) != "" && b.whoKey(current.About) == b.whoKey(m.About) {
		// Only a renewed reference to the object carries its boundary forward.
		rows, _ = b.protectObjectForJob(current, m.Job, rows, false)
	} else {
		rows, _ = b.protectObject(m, rows, false)
	}
	for _, effect := range b.refs(id)[1:] {
		rows = append(rows, b.aware[effect]...)
	}
	basis := b.basisProtection(m, path, false)
	rows = append(rows, basis.rows...)
	rows = append(rows, b.obligationProtection(m, path)...)
	// follow the record's own was and its effects' was alike (hotfix 1.8.3:
	// a chain through an effect lost the first secret's boundary)
	for _, previous := range memoryWasIDs(m) {
		rows = b.wasSource(previous, m.Turn, current, path, rows)
	}
	return rows
}

// memoryWasIDs lists the records a memory replaces: its own was, then each
// effect's was, without repeats. An effect that replaces a value also
// carries the earlier value's boundary.
func memoryWasIDs(m *memory.KnownMemory) []string {
	if m == nil {
		return nil
	}
	was := slices.Clone(m.Was)
	for _, e := range m.Effects {
		for _, ref := range e.Was {
			if !slices.Contains(was, ref) {
				was = append(was, ref)
			}
		}
	}
	return was
}

func isStateSlot(slot string) bool {
	return slot == memory.StateSlot || strings.HasPrefix(slot, memory.StateSlot+"/")
}

func (b *AwarenessBook) formerlyProtection(id string) ([]memory.KnownAwareness, bool) {
	rows, secret := b.protect(b.carried[id], nil, false)
	m := b.byID[id]
	if m == nil {
		return rows, secret
	}
	rows, secret = b.protectObject(m, rows, secret)
	if closing, ok := b.closed[id]; ok {
		rows, secret = b.protect(b.carried[closing.Ref], rows, secret)
	}
	path := awarenessPath{id: true}
	rows, secret = b.protectAt(id, rows, secret, path)
	rows, secret = b.protectBelow(id, rows, secret, path)
	was := b.protectWas(id, rows, path)
	context := b.contextInheritance(m, path, b.obligationProtection(m, path), true)
	basis := b.basisProtection(m, path, false)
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

func (b *AwarenessBook) retiredProtection(id string, before int, path awarenessPath, replacing bool, current *memory.KnownMemory) ([]memory.KnownAwareness, bool) {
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
			inherited = b.wasSource(link.ref, link.turn, current, path, nil)
			if !replacing {
				inherited = b.replacementBoundaries(id, b.aware[id], inherited)
			}
		case "at":
			if replacing {
				continue
			}
			inherited = b.appendUnresolved(nil, b.contextAt(link.ref, link.turn, path, nil, true))
		default:
			source, _ := b.basisSource(link.ref, link.turn, path)
			inherited = b.appendUnresolved(nil, source)
		}
		rows = append(rows, inherited...)
		secret = secret || len(inherited) > 0
	}
	return rows, secret
}

func (b *AwarenessBook) basisSource(ref string, before int, path awarenessPath) ([]memory.KnownAwareness, bool) {
	id, _, _ := strings.Cut(ref, ".")
	source := b.byID[id]
	key := id
	if source != nil && len(b.carried[ref]) > 0 {
		key = ref
	}
	if ref == "" || path[id] || path[key] {
		return nil, false
	}
	path[key] = true
	defer delete(path, key)
	if source == nil {
		// A live non-memory record (a secret name relation R<id>) carries its
		// own boundary; a retired record carries what it had before.
		var live []memory.KnownAwareness
		relation := strings.HasPrefix(id, "R") && b.secret[id]
		if relation {
			live = slices.Clone(b.aware[id])
		}
		retired, secret := b.retiredProtection(id, before, path, false, nil)
		for _, a := range retired {
			if !slices.Contains(live, a) {
				live = append(live, a)
			}
		}
		return live, secret || relation
	}
	rows, secret := b.protect(b.carried[key], nil, false)
	rows, secret = b.protectObject(source, rows, secret)
	was := b.protectWas(id, rows, path)
	rows = append(rows, was...)
	rows, secret = b.protectAt(id, rows, secret || len(was) > 0, path)
	rows, secret = b.protectBelow(id, rows, secret, path)
	basis := b.basisProtection(source, path, false)
	context := b.contextInheritance(source, path, b.obligationProtection(source, path), true)
	inherited := b.appendUnresolved(basis.rows, context)
	return append(rows, inherited...), secret || len(inherited) > 0
}

type basisAwareness struct {
	rows           []memory.KnownAwareness
	secret         bool
	protectedQuote []string
}

func (b *AwarenessBook) basisProtection(m *memory.KnownMemory, path awarenessPath, quote bool) basisAwareness {
	about, _ := b.basisSource(strings.TrimSpace(m.About), m.Turn, path)
	rows := b.appendUnresolved(nil, about)
	if bs := m.Basis; bs != nil {
		for _, ref := range memory.SourceParts(bs.From) {
			source, _ := b.basisSource(ref, m.Turn, path)
			rows = b.appendUnresolved(rows, source)
		}
		source, secret := b.basisSource(bs.Ref, m.Turn, path)
		id, _, _ := strings.Cut(bs.Ref, ".")
		if ref := b.byID[id]; quote && ref != nil && ref.Body != "" {
			result := basisAwareness{rows: append(rows, source...), secret: len(rows) > 0 || secret}
			if secret {
				result.protectedQuote = b.carried[bs.Ref]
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
func (b *AwarenessBook) contextInheritance(m *memory.KnownMemory, path awarenessPath, rows []memory.KnownAwareness, below bool) []memory.KnownAwareness {
	rows = b.contextAt(m.At, m.Turn, path, rows, false)
	if below {
		for _, id := range b.atChildren[m.ID] {
			child := b.byID[id]
			// A view or replacement keeps its inherited audience on its own line.
			if path[id] || child.Kind == "view" || len(child.Was) > 0 {
				continue
			}
			path[id] = true
			rows = append(rows, b.basisProtection(child, path, false).rows...)
			delete(path, id)
		}
	}
	return rows
}

func (b *AwarenessBook) contextAt(ref string, before int, path awarenessPath, rows []memory.KnownAwareness, includeDirect bool) []memory.KnownAwareness {
	id, _, _ := strings.Cut(ref, ".")
	if id == "" || path[id] {
		return rows
	}
	path[id] = true
	defer delete(path, id)
	parent := b.byID[id]
	if parent == nil {
		retired, _ := b.retiredProtection(id, before, path, false, nil)
		return b.appendUnresolved(rows, retired)
	}
	// For a retired child there is no active record for protectAt to start from.
	if includeDirect {
		rows, _ = b.protect(b.carried[ref], rows, false)
		rows, _ = b.protectAt(id, rows, false, path)
	}
	rows = append(rows, b.contextSource(parent, path, true)...)
	return b.contextInheritance(parent, path, rows, false)
}

func (b *AwarenessBook) contextSource(m *memory.KnownMemory, path awarenessPath, siblings bool) []memory.KnownAwareness {
	own, _ := b.protect(b.refs(m.ID), nil, false)
	object, _ := b.protectObject(m, nil, false)
	rows := b.protectWas(m.ID, append(own, object...), path)
	rows = append(rows, object...)
	if siblings {
		rows = append(rows, b.obligationProtection(m, path)...)
	}
	basis := b.basisProtection(m, path, false)
	return append(rows, basis.rows...)
}

type recordAwareness struct {
	rows, beforeWas         []memory.KnownAwareness
	secretLane, shownSecret bool
	secretBeforeWas         bool
}

func (b *AwarenessBook) resolveRecordAwareness(id string, p AwarenessPlacement) recordAwareness {
	rows, secret := b.protect(b.refs(id), nil, false)
	base, _, _ := strings.Cut(id, ".")
	m := b.byID[base]
	if m == nil {
		return recordAwareness{rows: rows, beforeWas: rows, secretLane: secret, shownSecret: secret, secretBeforeWas: secret}
	}
	rows, secret = b.protectObject(m, rows, secret)
	path := awarenessPath{base: true}
	obligation := b.obligationProtection(m, path)
	rows = append(rows, obligation...)
	secret = secret || len(obligation) > 0
	was := b.protectWas(base, rows, path)
	var inherited bool
	switch {
	case p.Completes != "":
		rows, secret = b.protect(b.carried[p.Completes], rows, secret)
		rows, secret = b.protectAt(p.Completes, rows, secret, path)
	case p.Pinned:
		rows, secret = b.protectAt(base, rows, secret, path)
	default:
		// An independent line retains its event's labels and general budget.
		// A line shown alongside its parent keeps them too: the parent may go
		// to the secret block while this line would otherwise go out bare.
		rows, inherited = b.protectAt(base, rows, false, path)
	}
	if m.Kind == "event" {
		var below bool
		rows, below = b.protectBelow(base, rows, false, path)
		inherited = inherited || below
	}
	if closing, ok := b.closed[base]; ok {
		rows, secret = b.protect(b.carried[closing.Ref], rows, secret)
	}
	// The placement controls only the direct quotation. Every other edge
	// carries unresolved boundaries and leaves source history behind.
	basis := b.basisProtection(m, path, !p.OmitBasis)
	context := b.appendUnresolved(nil, b.contextInheritance(m, path, nil, m.Kind == "event"))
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

type objectProtector func(*memory.KnownMemory, int64, []memory.KnownAwareness, bool) ([]memory.KnownAwareness, bool)

func (b *AwarenessBook) protectObject(m *memory.KnownMemory, rows []memory.KnownAwareness, secret bool) ([]memory.KnownAwareness, bool) {
	return b.protectObjectForJob(m, m.Job, rows, secret)
}

// secretObjectProtection carries unresolved audience boundaries between facts
// about a known non-person entity and records from the same job that mention it.
// An owner's view may also inherit a boundary from a fact or a body event.
func secretObjectProtection(k memory.Known, aware map[string][]memory.KnownAwareness) func(*memory.KnownMemory, []memory.KnownAwareness, bool) ([]memory.KnownAwareness, bool) {
	names := awarenessNames(k)
	publicIDs := awarenessPublicIDs(k, aware, names)
	protect := secretObjectProtectionWithKey(k, aware, awarenessWhoKey(names, publicIDs), publicIDs)
	return func(m *memory.KnownMemory, rows []memory.KnownAwareness, secret bool) ([]memory.KnownAwareness, bool) {
		return protect(m, m.Job, rows, secret)
	}
}

func secretObjectProtectionWithKey(k memory.Known, aware map[string][]memory.KnownAwareness, whoKey func(string) string, publicIDs map[string]string) objectProtector {
	entities := map[string]memory.KnownName{}
	knownNames := map[string]memory.KnownName{}
	idsByName := map[string]string{}
	publicNames := map[string][]string{}
	for _, e := range k.Names {
		name := strings.TrimSpace(e.Name)
		knownNames[e.ID] = e
		if id, ok := idsByName[name]; ok && id != e.ID {
			idsByName[name] = "" // A literal name must identify a single entity.
		} else {
			idsByName[name] = e.ID
		}
		if e.Type != "" && e.Type != "person" && e.Type != "인물" && utf8.RuneCountInString(name) >= 2 {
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
		id        string
		subjectID string
		entity    memory.KnownName
		body      string
		pregnancy bool
		rows      []memory.KnownAwareness
	}
	jobs := map[int64][]boundary{}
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
			subjectID := resolveID(sec.About)
			jobs[sec.Job] = append(jobs[sec.Job], boundary{
				id: sec.ID, subjectID: cmp.Or(publicIDs[subjectID], subjectID), entity: entities[subjectID], body: sec.Body,
				pregnancy: pregnancyTopic(sec.Body), rows: rows,
			})
		}
	}
	if len(k.BodyBoundaries) > 0 {
		turns, public := pregnancyKnowledgeTurns(k, aware, whoKey)
		for _, body := range k.BodyBoundaries {
			subject := whoKey(body.Who)
			target := pregnancyAwarenessTarget(subject)
			var rows []memory.KnownAwareness
			for _, a := range body.Awareness {
				if isAwarenessBoundary(a) && public[target] <= a.Turn && turns[knowledgeCoordinate{target, whoKey(a.Who)}] <= a.Turn {
					rows = append(rows, a)
				}
			}
			if len(rows) > 0 {
				jobs[body.Job] = append(jobs[body.Job], boundary{subjectID: subject, pregnancy: true, rows: rows})
			}
		}
	}
	return func(m *memory.KnownMemory, sourceJob int64, own []memory.KnownAwareness, secret bool) ([]memory.KnownAwareness, bool) {
		boundaries := jobs[sourceJob]
		if len(boundaries) == 0 {
			return own, secret
		}
		aboutID := resolveID(m.About)
		ownerID := resolveID(m.Owner)
		ownerID = cmp.Or(publicIDs[ownerID], ownerID)
		aboutBase, _, _ := strings.Cut(strings.TrimSpace(m.About), ".")
		aboutJob, aboutMemory := memoryJobs[aboutBase]
		selfOrSameJob := (aboutID != "" && whoKey(aboutID) == ownerID) || (aboutMemory && aboutJob == m.Job)
		object, isObject := entities[aboutID]
		turns := fullKnowledgeTurns(aware[m.ID], whoKey)
		for _, b := range boundaries {
			if m.ID == b.id {
				continue
			}
			forward := b.entity.ID != "" && (aboutID == b.entity.ID || strings.Contains(m.Body, b.entity.Name))
			reverse := m.Kind == "fact" && isObject && mentions(b.body, strings.TrimSpace(object.Name))
			ownerView := sourceJob == m.Job && m.Kind == "view" && b.subjectID != "" && ownerID == b.subjectID
			if !forward && !reverse && !ownerView {
				continue
			}
			for _, a := range b.rows {
				viewer := whoKey(a.Who)
				if !forward && !reverse {
					targetsViewer := aboutID != "" && whoKey(aboutID) == viewer
					mentionsViewer := slices.ContainsFunc(publicNames[viewer], func(name string) bool {
						return mentions(m.Body, name)
					})
					linksToBoundary := func(ref string) bool {
						base, _, _ := strings.Cut(ref, ".")
						return b.id != "" && base == b.id
					}
					linked := linksToBoundary(m.At) || (m.Basis != nil &&
						(linksToBoundary(m.Basis.Ref) || slices.ContainsFunc(memory.SourceParts(m.Basis.From), linksToBoundary)))
					topic := (b.pregnancy && pregnancyTopic(m.Body)) || (b.body != "" && strings.Contains(m.Body, b.body))
					if !targetsViewer && !(selfOrSameJob && (linked || (mentionsViewer && topic))) {
						continue
					}
				}
				if resolvesBoundary(turns, m.ID, viewer, a) {
					continue
				}
				a.Target = m.ID
				own = append(own, a)
				secret = true
			}
		}
		return own, secret
	}
}

func pregnancyAwarenessTarget(subject string) string { return "body:pregnancy:" + subject }

func pregnancyTopic(body string) bool {
	text := strings.ToLower(body)
	return slices.ContainsFunc(pregnancyTerms, func(term string) bool { return strings.Contains(text, term) })
}

// The active snapshot supplies disclosure from confirmations and from
// facts that carry a pregnancy audience boundary for the same person.
func pregnancyKnowledgeTurns(k memory.Known, aware map[string][]memory.KnownAwareness, whoKey func(string) string) (map[knowledgeCoordinate]int, map[string]int) {
	subjects := make(map[string]string)
	public := make(map[string]int)
	var rows []memory.KnownAwareness
	for _, b := range k.BodyBoundaries {
		subject := whoKey(b.Who)
		target := pregnancyAwarenessTarget(subject)
		subjects[subject] = target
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
		target := subjects[whoKey(m.About)]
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

func inheritWasProtection(id string, own []memory.KnownAwareness, isSecret bool, byID map[string]*memory.KnownMemory, aware map[string][]memory.KnownAwareness) ([]memory.KnownAwareness, bool) {
	var k memory.Known
	for _, m := range byID {
		k.Memories = append(k.Memories, *m)
	}
	for _, rows := range aware {
		k.Awareness = append(k.Awareness, rows...)
	}
	was := NewAwarenessBook(k).protectWas(id, own, awarenessPath{id: true})
	return append(own, was...), isSecret || len(was) > 0
}
