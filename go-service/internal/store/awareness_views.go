package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// AwarenessProjection carries the shared evaluator's results for a read view.
type AwarenessProjection struct {
	Protection RecordProtection
	People     map[string]string
	Rows       []memory.KnownAwareness
	Hidden     []string
	Inherited  bool
}

// Project evaluates a memory, effect, link or named entity in the given placement.
func (e *AwarenessEvaluator) Project(id string, people, references []string, placement AwarenessPlacement) (AwarenessProjection, bool) {
	id = canonicalReference(id)
	base, part, _ := strings.Cut(id, ".")
	m := e.book.byID[base]
	rel, relation := e.relations[id]
	link, linked := e.links[id]
	var p RecordProtection
	var line recordAwareness
	switch {
	case m != nil && id == base:
		p, line = e.evaluate(m, placement)
		p.Unresolved = slices.Clone(p.Unresolved)
	case m != nil && slices.Contains(e.book.refs(base), id):
		placement = e.placement(m, placement)
		p, line = e.book.deliveryRecordProtection(id, placement)
		slot, _ := strconv.Atoi(part)
		effect, _ := m.EffectAtSlot(slot)
		coordinate := *m
		coordinate.Effects = []memory.Effect{effect}
		e.protectNamedCoordinate(id, &coordinate, &effect, placement, &p, &line)
	case relation:
		p = e.book.relationProtection(rel, func(m *memory.KnownMemory) RecordProtection {
			protection, evaluated := e.evaluate(m, placement)
			line = evaluated
			return protection
		})
	case linked:
		p, line = e.book.deliveryRecordProtection(id, placement)
		e.protectNamedCoordinate(id, &memory.KnownMemory{ID: id, Memory: memory.Memory{To: memory.Who{link.From, link.To}}}, nil, placement, &p, &line)
		for _, ref := range []string{link.From, link.To} {
			base, ok := detailReferenceBase(canonicalReference(ref))
			if !ok || base[0] != 'M' && base[0] != 'N' && base[0] != 'R' {
				return AwarenessProjection{}, false
			}
			endpoint, ok := e.Project(ref, nil, nil, placement)
			if !ok {
				return AwarenessProjection{}, false
			}
			p.Retained = p.Retained || endpoint.protected()
			p.Unresolved = distinctAwareness(append(p.Unresolved, endpoint.Protection.Unresolved...))
		}
	case e.book.names[id] != "":
		p, line = e.book.deliveryRecordProtection(id, placement)
		if e.nameProtection != nil {
			p.Unresolved = distinctAwareness(append(p.Unresolved, e.nameProtection.boundaries(
				&memory.KnownMemory{Memory: memory.Memory{Owner: id}}, line.rows)...))
		}
	default:
		return AwarenessProjection{}, false
	}
	return AwarenessProjection{
		Protection: p, People: e.book.PersonAwareness(id, people, references, p, line.rows),
		Rows: slices.Clone(line.rows), Hidden: e.book.Hidden(p),
		Inherited: p.Inherited || slices.ContainsFunc(p.Unresolved, func(a memory.KnownAwareness) bool {
			return !slices.Contains(e.book.refs(id), a.Target)
		}),
	}, true
}

func (p AwarenessProjection) protected() bool {
	return p.Protection.Retained || p.Protection.Protected() || slices.ContainsFunc(p.Rows, isAwarenessBoundary)
}

type personKnowledge struct {
	Concealed, Partial, Confirmed bool
	Evidence                      memory.KnownAwareness
}

func (k personKnowledge) state() string {
	switch {
	case k.Confirmed:
		return "confirmed"
	case k.Partial:
		return "partial"
	case k.Concealed:
		return "concealed"
	default:
		return "absent"
	}
}

// explicitKnowledge keeps the evidence on its exact target and retains
// concealment independently of partial knowledge.
func (b *AwarenessBook) explicitKnowledge(p RecordProtection, rows []memory.KnownAwareness, id, who string) personKnowledge {
	var result personKnowledge
	var restrictedAt int
	var blocked bool
	for _, a := range rows {
		if isAwarenessBoundary(a) && canonicalReference(a.Target) == id && b.whoKey(a.Who) == who {
			restrictedAt = max(restrictedAt, a.Turn)
		}
	}
	for _, a := range p.Unresolved {
		if b.whoKey(a.Who) != who {
			continue
		}
		blocked = true
		restrictedAt = max(restrictedAt, a.Turn)
		if a.Kind == "hide_from" {
			result.Concealed = true
		}
	}
	var partial, full memory.KnownAwareness
	for _, a := range rows {
		if a.Kind != "knows" || a.Turn < restrictedAt || canonicalReference(a.Target) != id || b.whoKey(a.Who) != who {
			continue
		}
		if IsFullKnowledge(a) {
			if full.Kind == "" || a.Turn < full.Turn {
				full = a
			}
		} else if partial.Kind == "" || a.Turn < partial.Turn {
			partial = a
		}
	}
	result.Partial, result.Confirmed = partial.Kind != "", !blocked && full.Kind != ""
	if result.Confirmed {
		result.Evidence = full
	} else if result.Partial {
		result.Evidence = partial
	}
	return result
}

// SpoilerRole is a request-scoped view of the selected players. Unknown
// coordinates cannot grant access to protected material.
type SpoilerRole struct {
	evaluator    *AwarenessEvaluator
	players      []string
	visible      map[spoilerCoordinate]bool
	targetMeta   map[string]bool
	checkingMeta map[string]bool
	metaCycles   uint64
}

type spoilerCoordinate struct {
	id        string
	placement AwarenessPlacement
	secret    bool
}

func firstSpoilerRole(roles []*SpoilerRole) *SpoilerRole {
	if len(roles) > 0 {
		return roles[0]
	}
	return nil
}

// NewSpoilerRole constructs a filter with the scope's shared evaluator.
func NewSpoilerRole(e *AwarenessEvaluator, refs []string) *SpoilerRole {
	if len(refs) == 0 {
		return nil
	}
	role := &SpoilerRole{
		evaluator: e, visible: map[spoilerCoordinate]bool{},
		targetMeta: map[string]bool{}, checkingMeta: map[string]bool{},
	}
	for _, ref := range refs {
		if e.book.names[ref] != "" {
			if key := e.PersonKey(ref); !slices.Contains(role.players, key) {
				role.players = append(role.players, key)
			}
		}
	}
	return role
}

// Allows reports whether the role may read a scoped coordinate.
func (r *SpoilerRole) Allows(id string) bool {
	return r.AllowsPlacement(id, AwarenessPlacement{}, false)
}

// AllowsAwarenessTarget checks both coordinate access and effect visibility.
func (r *SpoilerRole) AllowsAwarenessTarget(target string) bool {
	if r == nil {
		return true
	}
	if !r.Allows(target) {
		return false
	}
	base, tail, effect := strings.Cut(canonicalReference(target), ".")
	if effect && strings.HasPrefix(base, "M") {
		m := r.evaluator.book.byID[base]
		slot, err := strconv.Atoi(tail)
		if m == nil || err != nil {
			return false
		}
		eff, found := m.EffectAtSlot(slot)
		return found && !r.hiddenSubject(eff.About) && r.allowsEffectText(eff)
	}
	return true
}

// AllowsTargetMeta also checks the stored details of a memory or effect's parent.
func (r *SpoilerRole) AllowsTargetMeta(id string) bool {
	if r == nil {
		return true
	}
	key := canonicalReference(id)
	if allowed, cached := r.targetMeta[key]; cached {
		return allowed
	}
	if r.checkingMeta[key] {
		r.metaCycles++
		return false
	}
	r.checkingMeta[key] = true
	defer delete(r.checkingMeta, key)
	cycles := r.metaCycles
	allowed := r.AllowsAwarenessTarget(key)
	if allowed {
		base, _, _ := strings.Cut(key, ".")
		if m := r.evaluator.book.byID[base]; m != nil {
			allowed = r.AllowsMemoryDetail(MemoryDetail{ID: m.ID, Memory: m.Memory})
		} else if link, ok := r.evaluator.links[key]; ok {
			allowed = r.AllowsTargetMeta(link.From) && r.AllowsTargetMeta(link.To)
		}
	}
	// A result cut short by an active dependency does not belong in the cache.
	if r.metaCycles == cycles {
		r.targetMeta[key] = allowed
	}
	return allowed
}

// AllowsText applies the evaluator's protected-name rules to projection text
// that has no record ID of its own.
func (r *SpoilerRole) AllowsText(text string) bool {
	if r == nil || text == "" || r.evaluator.nameProtection == nil {
		return true
	}
	e := r.evaluator
	rows := e.nameProtection.boundaries(&memory.KnownMemory{Memory: memory.Memory{Body: text}}, nil)
	return !slices.ContainsFunc(rows, func(a memory.KnownAwareness) bool { return !r.Allows(a.Target) })
}

// AllowsPlacement evaluates observed protection, including historical secret
// lanes and a delivery's completing-parent placement.
func (r *SpoilerRole) AllowsPlacement(id string, placement AwarenessPlacement, recordedSecret bool) bool {
	if r == nil {
		return true
	}
	key := spoilerCoordinate{canonicalReference(id), placement, recordedSecret}
	if allowed, ok := r.visible[key]; ok {
		return allowed
	}
	allowed := r.allows(key)
	r.visible[key] = allowed
	return allowed
}

func (r *SpoilerRole) allows(key spoilerCoordinate) bool {
	p, found := r.evaluator.Project(key.id, nil, nil, key.placement)
	if !found {
		return false
	}
	if !key.secret && !p.protected() {
		return true
	}
	return slices.ContainsFunc(r.players, func(who string) bool {
		e := r.evaluator
		base, _, effect := strings.Cut(key.id, ".")
		if !effect {
			return e.book.explicitKnowledge(p.Protection, p.Rows, key.id, who).Confirmed
		}
		confirmed := func(target string) bool {
			projection := p
			if target != key.id {
				var ok bool
				projection, ok = e.Project(target, nil, nil, key.placement)
				if !ok {
					return false
				}
			}
			protection := projection.Protection
			protection.Unresolved = slices.DeleteFunc(slices.Clone(protection.Unresolved), func(a memory.KnownAwareness) bool {
				return canonicalReference(a.Target) != target
			})
			return e.book.explicitKnowledge(protection, projection.Rows, target, who).Confirmed
		}
		baseProjection, baseOK := e.Project(base, nil, nil, key.placement)
		inherited := make(map[string]bool, len(baseProjection.Protection.Unresolved))
		baseConfirmed := baseOK && e.book.explicitKnowledge(baseProjection.Protection, baseProjection.Rows, base, who).Confirmed
		if baseConfirmed {
			for _, boundary := range baseProjection.Protection.Unresolved {
				target := canonicalReference(boundary.Target)
				if record, ok := detailReferenceBase(target); ok && record[0] == 'M' {
					inherited[target] = true
				}
			}
			if m := e.book.byID[base]; m != nil {
				// Only a name carried by the parent itself can inherit its knowledge.
				parent := memory.KnownMemory{Memory: memory.Memory{Body: m.Body, About: m.About, Owner: m.Owner}}
				for _, boundary := range e.nameProtection.boundaries(&parent, nil) {
					target := canonicalReference(boundary.Target)
					if record, ok := detailReferenceBase(target); ok && record[0] == 'N' {
						inherited[target] = true
					}
				}
			}
		}
		for _, boundary := range p.Protection.Unresolved {
			target := canonicalReference(boundary.Target)
			if !inherited[target] && !confirmed(target) {
				return false
			}
		}
		if confirmed(key.id) {
			return true
		}
		// A boundary explicitly written on this effect requires its own knowledge,
		// even when its original audience has since learned the effect.
		if slices.ContainsFunc(p.Rows, func(a memory.KnownAwareness) bool {
			return isAwarenessBoundary(a) && canonicalReference(a.Target) == key.id
		}) {
			return false
		}
		return baseConfirmed
	})
}

// VisibleEffects keeps the current effects whose coordinates, subjects and text the role can read.
func (r *SpoilerRole) VisibleEffects(m memory.KnownMemory) []memory.Effect {
	if r == nil || len(m.Effects) == 0 {
		return m.Effects
	}
	out := make([]memory.Effect, 0, len(m.Effects))
	for i, effect := range m.Effects {
		if r.Allows(m.EffectRef(i)) && !r.hiddenSubject(effect.About) && r.allowsEffectText(effect) {
			effect.EffectUID = m.EffectSlot(i)
			out = append(out, effect)
		}
	}
	return out
}

// ProjectMemoryView filters a rendered memory before matching, grouping or counting.
// The second result reports whether historical prose for the record needs masking.
func (r *SpoilerRole) ProjectMemoryView(m ListedMemory) (ListedMemory, bool, bool) {
	if !r.AllowsMemoryView(m) {
		return ListedMemory{}, false, false
	}
	effects, refs, redacted := r.projectEffects(m.ID, m.Effects, m.EffectRefs)
	m.Effects, m.EffectRefs = effects, refs
	if r != nil {
		was, removed := r.projectWas(m.Was)
		m.Was, redacted = was, redacted || removed
		m.Aware = r.projectListedAwareness(m.ID, m.Aware)
		m.Secret = r.projectedMemorySecret(m.ID)
	}
	return m, true, redacted
}

func (r *SpoilerRole) projectListedAwareness(id string, aware []ListedAwareness) []ListedAwareness {
	if len(aware) == 0 {
		return aware
	}
	b := r.evaluator.book
	used := map[string][]bool{}
	consume := func(target string, a ListedAwareness) bool {
		rows := b.aware[target]
		if len(rows) == 0 {
			return false
		}
		if used[target] == nil {
			used[target] = make([]bool, len(rows))
		}
		for i, row := range rows {
			name := cmp.Or(b.names[row.Who], row.Who)
			if !used[target][i] && row.Kind == a.Kind && (row.Who == a.Who || name == a.Who) && r.Allows(row.Who) {
				used[target][i] = true
				return true
			}
		}
		return false
	}
	// Reserve exact targets before matching rows that lost their target in JSON.
	keep := make([]bool, len(aware))
	for i, a := range aware {
		if a.Target != "" && !r.hidesEffectAwareness(a.Target) && r.AllowsText(a.Who) {
			keep[i] = consume(canonicalReference(a.Target), a)
		}
	}
	out := make([]ListedAwareness, 0, len(aware))
	for i, a := range aware {
		if a.Target == "" && r.AllowsText(a.Who) {
			keep[i] = slices.ContainsFunc(b.refs(canonicalReference(id)), func(target string) bool {
				return r.AllowsAwarenessTarget(target) && consume(target, a)
			})
		}
		if keep[i] {
			out = append(out, a)
		}
	}
	return out
}

func (r *SpoilerRole) hidesEffectAwareness(target string) bool {
	target = canonicalReference(target)
	base, ok := detailReferenceBase(target)
	return ok && base[0] == 'M' && strings.Contains(target, ".") && !r.AllowsAwarenessTarget(target)
}

// Historical edges can be removed from a readable record's evidence.
func (r *SpoilerRole) projectWas(refs memory.Refs) (memory.Refs, bool) {
	if !slices.ContainsFunc(refs, r.hiddenReference) {
		return refs, false
	}
	return slices.DeleteFunc(slices.Clone(refs), r.hiddenReference), true
}

func (r *SpoilerRole) projectedMemorySecret(id string) bool {
	base, _ := r.evaluator.Project(id, nil, nil, AwarenessPlacement{})
	return r.ProjectAwarenessView(id, nil, nil, base).protected()
}

// ProjectedMemorySecret reports protection on coordinates visible to the role.
func (r *SpoilerRole) ProjectedMemorySecret(id string) bool {
	return r.projectedMemorySecret(id)
}

// ProjectAwarenessView removes metadata for coordinates hidden from the role.
// Record access is decided separately using the complete evaluation.
func (r *SpoilerRole) ProjectAwarenessView(id string, people, refs []string, p AwarenessProjection) AwarenessProjection {
	if r == nil {
		return p
	}
	parent := canonicalReference(id)
	hiddenTarget := func(a memory.KnownAwareness) bool {
		return r.hidesEffectAwareness(a.Target) || canonicalReference(a.Target) != parent && !r.AllowsAwarenessTarget(a.Target)
	}
	hadBoundaries := p.Protection.Protected() || slices.ContainsFunc(p.Rows, isAwarenessBoundary)
	p.Rows = slices.DeleteFunc(slices.Clone(p.Rows), hiddenTarget)
	p.Protection.Unresolved = slices.DeleteFunc(slices.Clone(p.Protection.Unresolved), hiddenTarget)
	if hadBoundaries && !p.Protection.Protected() && !slices.ContainsFunc(p.Rows, isAwarenessBoundary) {
		p.Protection = RecordProtection{}
		p.Inherited = false
	}
	b := r.evaluator.book
	p.Hidden = b.Hidden(p.Protection)
	p.People = b.PersonAwareness(parent, people, refs, p.Protection, p.Rows)
	return p
}

// RedactsPriorValues reports whether historical prose can safely quote this
// record's original effects, even if the trace predates its memory projection.
func (r *SpoilerRole) RedactsPriorValues(id string) bool {
	if r == nil {
		return false
	}
	base, _, _ := strings.Cut(canonicalReference(id), ".")
	m := r.evaluator.book.byID[base]
	if m == nil {
		return false
	}
	if slices.ContainsFunc(m.Was, r.hiddenReference) {
		return true
	}
	_, redacted := r.projectPriorEffects(base, m.Effects)
	return redacted
}

func (r *SpoilerRole) projectPriorEffects(id string, effects []memory.Effect) ([]memory.Effect, bool) {
	projected, _, redacted := r.projectEffects(id, effects, nil)
	return projected, redacted
}

// projectEffects keeps the list view's subject references aligned with the
// effects that survive projection.
func (r *SpoilerRole) projectEffects(id string, effects []memory.Effect, refs []string) ([]memory.Effect, []string, bool) {
	if r == nil || len(effects) == 0 {
		return effects, refs, false
	}
	e := r.evaluator
	m := e.book.byID[canonicalReference(id)]
	var audience RecordProtection
	if m != nil {
		audience, _ = e.evaluate(m, AwarenessPlacement{})
	}
	out := make([]memory.Effect, 0, len(effects))
	var outRefs []string
	redacted := false
	for i, effect := range effects {
		var ref string
		if i < len(refs) {
			ref = refs[i]
		}
		var original memory.Effect
		if m != nil {
			var slot int
			var ok bool
			original, slot, ok = r.currentEffect(m, i, effect, ref)
			if !ok || !r.Allows(m.ID+"."+strconv.Itoa(slot)) {
				redacted = true
				continue
			}
			if r.hiddenSubject(original.About) {
				redacted = true
				continue
			}
			original.EffectUID = slot
			effect.EffectUID = slot
		}
		if !r.allowsEffectText(effect) {
			redacted = true
			continue
		}
		if !r.allowsPriorEffect(m, original, effect, audience) {
			effect = withoutPriorEffect(effect)
			redacted = true
		}
		out = append(out, effect)
		if i < len(refs) {
			outRefs = append(outRefs, refs[i])
		}
	}
	return out, outRefs, redacted
}

func (r *SpoilerRole) allowsEffectText(effect memory.Effect) bool {
	return r.allowsTextFields(effect.About, effect.Slot, effect.Value, effect.Status, effect.How)
}

func (r *SpoilerRole) currentEffect(m *memory.KnownMemory, index int, effect memory.Effect, ref string) (memory.Effect, int, bool) {
	slot := effect.EffectUID
	subjectRef := canonicalReference(ref)
	effectAbout := canonicalReference(effect.About)
	var coordinateRef bool
	// Listed refs normally carry the subject. A coordinate on this memory
	// can also identify the effect if it is separate from the subject.
	if suffix, ok := strings.CutPrefix(subjectRef, m.ID+"."); ok && subjectRef != effectAbout {
		referenced, err := strconv.Atoi(suffix)
		if err != nil || referenced <= 0 || slot != 0 && slot != referenced {
			return memory.Effect{}, 0, false
		}
		slot = referenced
		coordinateRef = true
	}
	if slot == 0 {
		if index >= len(m.Effects) {
			return memory.Effect{}, 0, false
		}
		slot = m.EffectSlot(index)
	}
	original, found := m.EffectAtSlot(slot)
	about := canonicalReference(original.About)
	if ref != "" && !coordinateRef && subjectRef != about {
		return memory.Effect{}, 0, false
	}
	name := r.evaluator.book.names[about]
	sameSubject := effect.About == original.About ||
		about != "" && (effectAbout == about ||
			name != "" && name == effect.About || subjectRef == about && name == "")
	// Prior fields are checked separately so a changed prior can be stripped.
	return original, slot, found && sameSubject && original.Slot == effect.Slot &&
		original.Value == effect.Value && original.Status == effect.Status && original.How == effect.How
}

func withoutPriorEffect(effect memory.Effect) memory.Effect {
	effect.Before, effect.Delta, effect.Was = "", "", nil
	return effect
}

func (r *SpoilerRole) allowsPriorEffect(m *memory.KnownMemory, original, effect memory.Effect, audience RecordProtection) bool {
	if effect.Before == "" && effect.Delta == "" && len(effect.Was) == 0 {
		return true
	}
	// Listed effects replace the subject ref with a display name. Use the
	// stored coordinate, and verify the historical fields before reusing it.
	if m == nil || effect.Slot != original.Slot || effect.Before != original.Before || effect.Delta != original.Delta ||
		!slices.Equal(effect.Was, original.Was) || !r.AllowsText(effect.Before+"\n"+effect.Delta) {
		return false
	}
	return r.evaluator.beforeAllowed(m, original, audience, r)
}

func (r *SpoilerRole) projectRelatedEffect(id string, effect memory.Effect) (memory.Effect, bool) {
	base, part, _ := strings.Cut(canonicalReference(id), ".")
	m := r.evaluator.book.byID[base]
	if m != nil {
		slot, err := strconv.Atoi(part)
		if original, ok := m.EffectAtSlot(slot); err == nil && ok {
			if r.hiddenSubject(original.About) {
				return memory.Effect{}, false
			}
			original.EffectUID = slot
			audience, _ := r.evaluator.evaluate(m, AwarenessPlacement{})
			if r.allowsPriorEffect(m, original, effect, audience) {
				return effect, true
			}
		}
	}
	return withoutPriorEffect(effect), true
}

// AllowsMemoryView checks whether the record and its explicit coordinates are visible.
func (r *SpoilerRole) AllowsMemoryView(m ListedMemory) bool {
	if r == nil {
		return true
	}
	if !r.AllowsPlacement(m.ID, AwarenessPlacement{}, m.Secret) || !r.matchesMemoryText(m.ID, m.Body, m.Q) {
		return false
	}
	stored := r.evaluator.book.byID[canonicalReference(m.ID)]
	refs := []string{m.Ref, m.PersonRef, m.Scene}
	if m.Basis != nil {
		refs = append(refs, m.Basis.Ref)
		refs = append(refs, memory.SourceParts(m.Basis.From)...)
	}
	return r.allowsStoredMemoryFields(m.ID, stored.Memory) &&
		!r.hiddenEventAnchor(m.At) && !slices.ContainsFunc(refs, r.hiddenReference) &&
		!slices.ContainsFunc(m.Was, r.hiddenCoordinate) && r.allowsTextFields(m.Was...) &&
		r.AllowsText(m.At) && r.allowsTextFields(refs...) && r.allowsTextFields(m.Changed...) &&
		r.allowsTextFields(m.About, m.Owner, m.Person, m.Time, m.Setting, m.Scope, m.Terms,
			m.Slot, m.Mode, m.Status, m.Outcome, m.Aspect, m.Expressed, m.Differs, m.Date, m.When.Text,
			m.About+"\n"+m.Owner+"\n"+m.Person) &&
		r.allowsMemoryFieldGroups(m.Roles, m.SeenBy, m.To, m.Basis, m.Affect)
}

func (r *SpoilerRole) hiddenReference(ref string) bool {
	return spoilerReference(ref) && !r.AllowsTargetMeta(ref)
}

func (r *SpoilerRole) hiddenCoordinate(ref string) bool {
	return spoilerReference(ref) && !r.Allows(ref)
}

// An at edge can retain a readable event coordinate. Time and related detail
// are projected separately before the event can contribute any content.
func (r *SpoilerRole) hiddenEventAnchor(ref string) bool {
	if m := r.evaluator.book.byID[canonicalReference(ref)]; m != nil && m.Kind == "event" {
		return r.hiddenCoordinate(ref)
	}
	return r.hiddenReference(ref)
}

func spoilerReference(ref string) bool {
	ref = canonicalReference(ref)
	base, coordinate := detailReferenceBase(ref)
	return coordinate && (base[0] == 'M' || base[0] == 'N' || base[0] == 'R')
}

func (r *SpoilerRole) hiddenSubject(ref string) bool {
	return slices.ContainsFunc(memory.AboutMembers(ref), r.hiddenReference)
}

// AllowsMemoryDetail checks the record and its embedded coordinates. Source
// dialogue and independent related nodes are filtered by the HTTP projection.
func (r *SpoilerRole) AllowsMemoryDetail(d MemoryDetail) bool {
	if r == nil {
		return true
	}
	return r.AllowsPlacement(d.ID, AwarenessPlacement{}, d.Secret) &&
		r.matchesMemoryText(d.ID, d.Memory.Body, d.Memory.Q) && r.allowsStoredMemoryFields(d.ID, d.Memory)
}

func (r *SpoilerRole) allowsStoredMemoryFields(id string, noEff memory.Memory) bool {
	noEff.Effects = nil // Effects are checked individually during projection.
	was, at := noEff.Was, noEff.At
	noEff.Was = nil // Historical effect references can be projected out of the evidence.
	noEff.At = ""   // Event anchors have a coordinate-only projection.
	return !r.hiddenReference(noEff.Ref) && !r.hiddenEventAnchor(at) &&
		!slices.ContainsFunc(memory.NameRefs(noEff), r.hiddenReference) &&
		!slices.ContainsFunc(detailRefs(id, noEff), func(ref detailRef) bool { return r.hiddenReference(ref.id) }) &&
		!slices.ContainsFunc(noEff.Unlike, r.hiddenReference) && r.allowsTextFields(noEff.Unlike...) &&
		!slices.ContainsFunc(was, r.hiddenCoordinate) && r.allowsTextFields(was...) &&
		r.allowsTextFields(noEff.About, noEff.Owner, noEff.Time, noEff.Setting, noEff.Scope, noEff.Terms,
			noEff.Slot, noEff.Mode, noEff.Status, noEff.Outcome, noEff.Aspect, noEff.Expressed, noEff.Differs,
			noEff.Ref, at, noEff.Scene) &&
		r.allowsMemoryFieldGroups(noEff.Roles, noEff.SeenBy, noEff.To, noEff.Basis, noEff.Affect)
}

func (r *SpoilerRole) allowsTextFields(fields ...string) bool {
	return !slices.ContainsFunc(fields, func(field string) bool { return !r.AllowsText(field) })
}

func (r *SpoilerRole) allowsMemoryFieldGroups(roles *memory.Roles, seenBy, to memory.Who, basis *memory.Basis, affect *memory.Affect) bool {
	return r.allowsTextFields(seenBy...) && r.allowsTextFields(to...) &&
		(basis == nil || r.allowsTextFields(basis.Via, basis.From, basis.Ref, basis.Confidence)) &&
		(affect == nil || r.allowsTextFields(affect.Intensity, affect.Persistence)) &&
		(roles == nil || r.allowsTextFields(roles.Actor...) && r.allowsTextFields(roles.Target...) &&
			r.allowsTextFields(roles.Object...) && r.allowsTextFields(roles.Place...) &&
			r.allowsTextFields(roles.Speaker...) && r.allowsTextFields(roles.Listener...))
}

func (r *SpoilerRole) matchesMemoryText(id, body, quote string) bool {
	m := r.evaluator.book.byID[canonicalReference(id)]
	return m != nil && m.Body == body && m.Q == quote && r.allowsTextFields(body, quote, body+"\n"+quote)
}

// ReadSpoilerMemoryDetail paginates visible evidence with a role-view offset.
// The stored cursor may contain positions of rows hidden from this view.
func (d *DB) ReadSpoilerMemoryDetail(chat string, turn int, id, cursor string, limit int, role *SpoilerRole) (MemoryDetail, bool, error) {
	offset := 0
	if cursor != "" {
		raw, ok := strings.CutPrefix(cursor, "spoiler:")
		var err error
		offset, err = strconv.Atoi(raw)
		if !ok || err != nil || offset < 0 {
			return MemoryDetail{}, false, ErrDetailCursor
		}
	}
	const readLimit = 100
	if limit < 1 || limit > readLimit {
		limit = readLimit
	}
	page, err := d.MemoryDetail(chat, turn, id, "", readLimit)
	if err != nil {
		return MemoryDetail{}, false, err
	}
	if !role.AllowsMemoryDetail(page) {
		return MemoryDetail{ID: page.ID}, true, nil
	}
	out := page
	out.Secret = role.projectedMemorySecret(out.ID)
	out.Source, out.Related, out.NextCursor = memory.Source{}, []DetailRelated{}, nil
	out.Memory.Awareness = memory.Awareness{}
	wasIndex := make(map[int]int, len(out.Memory.Was))
	for i, ref := range out.Memory.Was {
		if !role.hiddenReference(ref) {
			wasIndex[i] = len(wasIndex)
		}
	}
	out.Memory.Was, _ = role.projectWas(out.Memory.Was)
	out.Memory.Effects, _ = role.projectPriorEffects(out.ID, out.Memory.Effects)
	visibleEffectWas := make(map[int]int, len(out.Memory.Effects))
	for i, effect := range out.Memory.Effects {
		visibleEffectWas[out.Memory.EffectSlot(i)] = len(effect.Was)
	}
	out.Labels = map[string]string{}
	addLabels := func(refs []string) {
		for _, ref := range refs {
			if name, ok := page.Labels[ref]; ok && role.AllowsTargetMeta(ref) {
				out.Labels[ref] = name
			}
		}
	}
	var skipped int
	for {
		addLabels(detailNameRefs(out.Memory))
		for _, node := range page.Related {
			if node.Awareness != nil || !role.AllowsTargetMeta(node.ID) || hiddenDetailEffect(node, visibleEffectWas) ||
				node.Memory != nil && !role.AllowsMemoryDetail(MemoryDetail{ID: node.ID, Memory: *node.Memory, Secret: node.Secret}) ||
				slices.ContainsFunc(node.Endpoints, func(e DetailEndpoint) bool { return !role.AllowsTargetMeta(e.ID) }) {
				continue
			}
			if index, ok := strings.CutPrefix(node.Field, "was."); ok {
				i, err := strconv.Atoi(index)
				projected, found := wasIndex[i]
				if err != nil || !found {
					continue
				}
				node.Field = fmt.Sprintf("was.%d", projected)
			}
			if node.Memory != nil {
				m := *node.Memory
				m.Awareness = memory.Awareness{}
				m.Was, _ = role.projectWas(m.Was)
				m.Effects, _ = role.projectPriorEffects(node.ID, m.Effects)
				node.Memory = &m
				node.Secret = role.projectedMemorySecret(node.ID)
			}
			if node.Effect != nil {
				if role.hiddenSubject(node.Effect.About) {
					continue
				}
				effect, visible := role.projectRelatedEffect(node.ID, *node.Effect)
				if !visible || slices.ContainsFunc([]string{effect.Slot, effect.Value, effect.Status, effect.How, effect.About, effect.Before, effect.Delta},
					func(field string) bool { return !role.AllowsText(field) }) {
					continue
				}
				node.Effect = &effect
				node.Secret = role.projectedMemorySecret(node.ID)
			}
			if node.Link != nil && (!role.AllowsText(node.Link.Q) || !role.AllowsText(node.Link.Rel)) {
				continue
			}
			if skipped < offset {
				skipped++
				continue
			}
			if len(out.Related) == limit {
				next := "spoiler:" + strconv.Itoa(skipped+len(out.Related))
				out.NextCursor = &next
				return out, false, nil
			}
			out.Related = append(out.Related, node)
			if node.Memory != nil {
				addLabels(detailNameRefs(*node.Memory))
			}
			if node.Effect != nil {
				addLabels([]string{node.Effect.About})
			}
		}
		if page.NextCursor == nil {
			return out, false, nil
		}
		page, err = d.MemoryDetail(chat, turn, id, *page.NextCursor, readLimit)
		if err != nil {
			return MemoryDetail{}, false, err
		}
	}
}

// refs with an effects.<slot> prefix originate on the page's memory.
// Link endpoints carry their own coordinates and are checked separately.
func hiddenDetailEffect(node DetailRelated, visibleEffectWas map[int]int) bool {
	field, ok := strings.CutPrefix(node.Field, "effects.")
	if node.Field == "effects" {
		_, field, ok = strings.Cut(node.ID, ".")
	}
	if !ok {
		return false
	}
	slot, suffix, _ := strings.Cut(field, ".")
	n, err := strconv.Atoi(slot)
	wasCount, visible := visibleEffectWas[n]
	if err != nil || !visible {
		return true
	}
	if index, ok := strings.CutPrefix(suffix, "was."); ok {
		i, err := strconv.Atoi(index)
		return err != nil || i < 0 || i >= wasCount
	}
	return false
}

// AwarenessSnapshot is the current story and its delivery awareness policy.
type AwarenessSnapshot struct {
	Known     memory.Known
	Evaluator *AwarenessEvaluator
	TurnIDs   map[int64]int
	locators  map[int]DetailLocator
}

func (d *DB) awarenessSnapshot(scope []memory.ScopedTurn) (AwarenessSnapshot, error) {
	ids := map[int64]int{}
	known, jobs, err := d.readKnownScopeClock(scope, true, true, nil, ids)
	if err != nil {
		return AwarenessSnapshot{}, err
	}
	holds, err := d.holdsOf(slices.Collect(maps.Keys(jobs)))
	if err != nil {
		return AwarenessSnapshot{}, err
	}
	locators := make(map[int]DetailLocator, len(jobs))
	for job, pos := range jobs {
		t := scope[pos]
		src := t.Source
		if t.Inherited && src.Key() != t.OwnSource().Key() {
			// A branch's own job is the fallback if the parent never made it.
			var session, key string
			var turn int
			if err := d.sql.QueryRow(`SELECT session_key,turn_id,source_key FROM gen_jobs WHERE job_id=?`, job).Scan(&session, &turn, &key); err != nil {
				return AwarenessSnapshot{}, err
			}
			locators[pos+1] = DetailLocator{TurnID: ids[job], Turn: pos + 1, Job: job, SourceSession: session, SourceTurn: turn, SourceKey: key, Inherited: session != t.OwnSource().Session}
			continue
		}
		locators[pos+1] = DetailLocator{TurnID: ids[job], Turn: pos + 1, Job: job, SourceSession: src.Session, SourceTurn: src.Turn, SourceKey: src.Key(), Inherited: t.Inherited}
	}
	return AwarenessSnapshot{known, NewAwarenessEvaluator(known, holds), ids, locators}, nil
}

// ReadAwareness loads a single consistent story snapshot for management reads.
func (d *DB) ReadAwareness(ctx context.Context, chat string) (AwarenessSnapshot, error) {
	tx, err := d.beginPropRead(ctx)
	if err != nil {
		return AwarenessSnapshot{}, err
	}
	defer tx.Rollback()
	return awarenessSnapshotOn(tx, chat)
}

func awarenessSnapshotOn(tx *sql.Tx, chat string) (AwarenessSnapshot, error) {
	s, found, err := loadSessionOn(tx, chat)
	if err != nil {
		return AwarenessSnapshot{}, err
	}
	var scope []memory.ScopedTurn
	if found {
		scope = memory.ScopeOf(s)
	}
	return (&DB{sql: snapshotSQL{tx}}).awarenessSnapshot(scope)
}

// People lists canonical people while keeping concealed aliases distinct.
func (s AwarenessSnapshot) People(role *SpoilerRole) []AwarenessPerson {
	people := []AwarenessPerson{}
	seen := map[string]bool{}
	for _, n := range s.Known.Names {
		if !memory.PersonType(n.Type) || !role.Allows(n.ID) {
			continue
		}
		id := s.Evaluator.PersonKey(n.ID)
		if !seen[id] && role.Allows(id) && role.AllowsText(n.Name) {
			seen[id] = true
			people = append(people, AwarenessPerson{id, n.Name})
		}
	}
	return people
}

type awarenessTarget struct{ id, kind, body string }

func (s AwarenessSnapshot) targets() []awarenessTarget {
	var out []awarenessTarget
	for _, m := range s.Known.Memories {
		out = append(out, awarenessTarget{m.ID, m.Kind, m.Body})
		for _, ref := range s.Evaluator.book.refs(m.ID) {
			if ref != m.ID {
				out = append(out, awarenessTarget{ref, "effect", ""})
			}
		}
	}
	for _, n := range s.Known.Names {
		out = append(out, awarenessTarget{n.ID, "name", n.Name})
	}
	for _, rel := range s.Known.Relations {
		out = append(out, awarenessTarget{rel.ID, "relation", ""})
	}
	return out
}

func (s AwarenessSnapshot) projectTarget(id string) AwarenessProjection {
	p, _ := s.Evaluator.Project(id, nil, nil, AwarenessPlacement{})
	return p
}

// TurnAwarenessItem contains disclosure coordinates, never evidence text.
type TurnAwarenessItem struct {
	PersonRef   string        `json:"person_ref"`
	PersonName  string        `json:"person_name"`
	TargetID    string        `json:"target_id"`
	TargetKind  string        `json:"target_kind"`
	BeforeState string        `json:"before_state"`
	AfterState  string        `json:"after_state"`
	Via         string        `json:"via"`
	Extent      string        `json:"extent"`
	TurnID      int           `json:"turn_id"`
	Turn        int           `json:"turn"`
	Locator     DetailLocator `json:"locator"`
}

// TurnAwarenessDiff is the disclosure change on one active local turn.
type TurnAwarenessDiff struct {
	TurnID int                 `json:"turn_id"`
	Turn   int                 `json:"turn"`
	Items  []TurnAwarenessItem `json:"items"`
}

// ReadTurnAwarenessDiff compares two prefixes of the same active story.
func (d *DB) ReadTurnAwarenessDiff(ctx context.Context, chat string, turnID int, roles ...*SpoilerRole) (TurnAwarenessDiff, error) {
	out := TurnAwarenessDiff{Items: []TurnAwarenessItem{}}
	tx, err := d.beginPropRead(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	s, found, err := loadSessionOn(tx, chat)
	if err != nil || !found {
		return out, err
	}
	if turnID != 0 {
		for i, t := range memory.Own(s) {
			if t.Off && t.OwnSource().Turn == turnID {
				out.TurnID, out.Turn = turnID, i+1
				return out, nil
			}
		}
	}
	scope := memory.ScopeOf(s)
	for i := len(scope) - 1; i >= 0; i-- {
		t := scope[i]
		id := t.OwnSource().Turn
		if t.Past || (turnID != 0 && turnID != id) {
			continue
		}
		out.TurnID, out.Turn = id, displayAwarenessTurn(s, id)
		before, err := (&DB{sql: snapshotSQL{tx}}).awarenessSnapshot(scope[:i])
		if err != nil {
			return out, err
		}
		after, err := (&DB{sql: snapshotSQL{tx}}).awarenessSnapshot(scope[:i+1])
		if err != nil {
			return out, err
		}
		out.Items = awarenessAdvances(before, after, out, i+1, firstSpoilerRole(roles))
		break
	}
	return out, nil
}

func displayAwarenessTurn(s *lifecycle.Session, id int) int {
	for i, t := range memory.Own(s) {
		if t.OwnSource().Turn == id {
			return i + 1
		}
	}
	return 0
}

func awarenessAdvances(before, after AwarenessSnapshot, turn TurnAwarenessDiff, ordinal int, roles ...*SpoilerRole) []TurnAwarenessItem {
	items := []TurnAwarenessItem{}
	role := firstSpoilerRole(roles)
	people := after.People(role)
	for _, target := range after.targets() {
		id := target.id
		if role.hidesEffectAwareness(id) || target.kind == "name" && (!role.Allows(id) || !role.AllowsText(target.body)) {
			continue
		}
		a := after.projectTarget(id)
		b := before.projectTarget(id)
		if role != nil {
			a = role.ProjectAwarenessView(id, nil, nil, a)
			b = role.ProjectAwarenessView(id, nil, nil, b)
		}
		if !a.protected() && !b.protected() {
			continue
		}
		for _, person := range people {
			bKnowledge := before.Evaluator.book.explicitKnowledge(b.Protection, b.Rows, id, before.Evaluator.PersonKey(person.ID))
			aKnowledge := after.Evaluator.book.explicitKnowledge(a.Protection, a.Rows, id, person.ID)
			bState, aState, evidence := bKnowledge.state(), aKnowledge.state(), aKnowledge.Evidence
			if evidence.Turn != ordinal || bKnowledge.Confirmed || bState == aState {
				continue
			}
			targetID, locator := id, after.locators[ordinal]
			if !role.AllowsTargetMeta(id) {
				// A visible learner's advance can be reported without its
				// hidden target or a link to the source.
				targetID, locator = "", DetailLocator{}
			}
			items = append(items, TurnAwarenessItem{person.ID, person.Name, targetID, target.kind,
				bState, aState, AwarenessVia(evidence.Via), AwarenessExtent(evidence.Extent), turn.TurnID, turn.Turn, locator})
		}
	}
	return items
}

// CharacterSecret describes knowledge with evidence coordinates.
type CharacterSecret struct {
	TargetID   string         `json:"target_id"`
	TargetKind string         `json:"target_kind"`
	State      string         `json:"state"`
	Via        string         `json:"via"`
	Extent     string         `json:"extent"`
	Turn       int            `json:"turn"`
	Locator    *DetailLocator `json:"locator"`
	Preview    string         `json:"preview"`
}

// CharacterKnowledge lists a character's known and unknown protected targets.
func (s AwarenessSnapshot) CharacterKnowledge(person string, includeSecret bool, role *SpoilerRole) (known, unknown []CharacterSecret) {
	known, unknown = []CharacterSecret{}, []CharacterSecret{}
	for _, target := range s.targets() {
		if role.hidesEffectAwareness(target.id) || target.kind == "name" && (!role.Allows(target.id) || !role.AllowsText(target.body)) {
			continue
		}
		p := role.ProjectAwarenessView(target.id, nil, nil, s.projectTarget(target.id))
		if !p.protected() {
			continue
		}
		knowledge := s.Evaluator.book.explicitKnowledge(p.Protection, p.Rows, target.id, person)
		state, a := knowledge.state(), knowledge.Evidence
		item := CharacterSecret{TargetKind: target.kind, State: state, Via: AwarenessVia(a.Via), Extent: AwarenessExtent(a.Extent)}
		if role.AllowsTargetMeta(target.id) {
			item.TargetID = target.id
			if loc, ok := s.locators[a.Turn]; ok {
				item.Turn, item.Locator = a.Turn, &loc
			}
			if includeSecret && role.AllowsText(target.body) {
				runes := []rune(strings.Join(strings.Fields(target.body), " "))
				item.Preview = string(runes[:min(96, len(runes))])
			}
		}
		if state == "confirmed" || state == "partial" {
			known = append(known, item)
		} else {
			unknown = append(unknown, item)
		}
	}
	return known, unknown
}

// AwarenessVia returns the wire classification of validated disclosure evidence.
func AwarenessVia(via string) string {
	switch via = strings.ToLower(strings.TrimSpace(via)); via {
	case "직접":
		return "direct"
	case "전언":
		return "hearsay"
	case "추측", "짐작", "의심", "guessed", "speculation", "suspect", "suspected":
		return "guess"
	case "추정", "추론":
		return "inferred"
	case "소문", "rumor", "rumour":
		return "hearsay"
	case "", "direct", "hearsay", "guess", "inferred", "other":
		return via
	default:
		return "other"
	}
}

// AwarenessExtent returns the wire classification of disclosure scope.
func AwarenessExtent(extent string) string {
	switch extent = strings.ToLower(strings.TrimSpace(extent)); extent {
	case "전부", "전체", "모두", "완전", "all", "whole", "complete", "entire":
		return "full"
	case "부분", "일부", "부분적", "일부분", "partially", "incomplete", "fragment", "vague", "part", "some":
		return "partial"
	case "", "full", "partial", "none", "other":
		return extent
	default:
		return "other"
	}
}

var ErrSpoilerPlayer = errors.New("invalid_player_ref")

// SpoilerPlayerRefs reads the saved role even when the views are off.
func (d *DB) SpoilerPlayerRefs(ctx context.Context, chat string) ([]string, error) {
	refs := []string{}
	err := eachOnContext(ctx, d.sql, `SELECT name_ref FROM chat_spoiler_roles WHERE session_key=? ORDER BY id`, []any{chat}, func(rows *sql.Rows) error {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return err
		}
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
		return nil
	})
	return refs, err
}

// SetSpoilerPlayerRefs replaces the role after validating the names in scope.
func (d *DB) SetSpoilerPlayerRefs(ctx context.Context, chat string, refs []string) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(refs) > 0 {
		s, found, err := loadSessionOn(tx, chat)
		if err != nil {
			return err
		}
		if !found {
			return ErrSpoilerPlayer
		}
		k, _, err := (&DB{sql: snapshotSQL{tx}}).knownScope(memory.ScopeOf(s), true)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if !slices.ContainsFunc(k.Names, func(n memory.KnownName) bool { return n.ID == ref && memory.PersonType(n.Type) }) {
				return ErrSpoilerPlayer
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM name_ref_changes WHERE session_key=? AND row_table='chat_spoiler_roles'`, chat); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_spoiler_roles WHERE session_key=?`, chat); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		if _, err := tx.ExecContext(ctx, `INSERT INTO chat_spoiler_roles(session_key,name_ref) VALUES (?,?)`, chat, ref); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func copySpoilerRoleRefs(tx *sql.Tx, chat string, needed map[string]bool) error {
	rows, err := spoilerRoleCopyRows(tx, chat)
	for _, row := range rows {
		needed[row.ref] = true
		needed[row.origin] = true
	}
	return err
}

type spoilerRoleRef struct{ ref, origin string }

func spoilerRoleCopyRows(tx *sql.Tx, chat string) ([]spoilerRoleRef, error) {
	rows, err := tx.Query(`SELECT s.name_ref,
		COALESCE((SELECT IF(c.after_ref=s.name_ref,c.origin_ref,s.name_ref)
			FROM name_ref_changes c WHERE c.row_table='chat_spoiler_roles' AND c.row_id=s.id
			AND c.path='name_ref' ORDER BY c.id DESC LIMIT 1),s.name_ref)
		FROM chat_spoiler_roles s WHERE s.session_key=? ORDER BY s.id`, chat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []spoilerRoleRef
	for rows.Next() {
		var row spoilerRoleRef
		if err := rows.Scan(&row.ref, &row.origin); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func copySpoilerRoles(tx *sql.Tx, from, to string, r *resolver, _ bool) error {
	dest, err := spoilerRoleCopyRows(tx, to)
	if err != nil || len(dest) != 0 {
		return err
	}
	rows, err := spoilerRoleCopyRows(tx, from)
	if err != nil {
		return err
	}
	var scopedPeople map[string]bool
	mapPlayer := func(ref string) (string, error) {
		id := canonicalReference(ref)
		if _, isName := detailID(id, 'N'); !isName {
			return ref, nil
		}
		if r != nil {
			mapped := r.ids[id]
			if _, isName := detailID(mapped, 'N'); isName {
				return mapped, nil
			}
		}
		if scopedPeople == nil {
			var err error
			scopedPeople, err = copyScopedPeople(tx, to)
			if err != nil {
				return "", err
			}
		}
		if scopedPeople[id] {
			return id, nil
		}
		return "", nil
	}
	for _, row := range rows {
		ref, err := mapPlayer(row.ref)
		if err != nil {
			return err
		}
		if ref == "" {
			continue
		}
		origin, err := mapPlayer(row.origin)
		if err != nil {
			return err
		}
		origin = cmp.Or(origin, ref)
		res, err := tx.Exec(`INSERT INTO chat_spoiler_roles(session_key,name_ref) VALUES (?,?)`, to, ref)
		if err != nil {
			return err
		}
		if origin != ref {
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			if err := recordNameRef(tx, 0, to, 0, "chat_spoiler_roles", id, "name_ref", origin, origin, ref); err != nil {
				return err
			}
		}
	}
	return nil
}

func remapSpoilerRoles(tx *sql.Tx, chat string, r *resolver) error {
	return eachSpoilerRole(tx, "session_key=?", []any{chat}, func(id int64, _, ref string) (string, error) {
		return mapStoredReference(r, ref), nil
	})
}

func eachSpoilerRole(tx *sql.Tx, where string, args []any, resolve func(int64, string, string) (string, error)) error {
	rows, err := chatRows(tx, "chat_spoiler_roles", where+" ORDER BY id FOR UPDATE", args...)
	if err != nil {
		return err
	}
	for _, row := range rows {
		id, ref := rowInt(row["id"]), rowString(row["name_ref"])
		next, err := resolve(id, rowString(row["session_key"]), ref)
		if err != nil {
			return err
		}
		if next != ref {
			if _, err := tx.Exec(`UPDATE chat_spoiler_roles SET name_ref=? WHERE id=?`, next, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func replaySpoilerRoles(tx *sql.Tx, job int64, opFor func(string) int64, r *resolver) error {
	if job != 0 {
		return nil
	}
	ids, err := tableReplayCandidates(tx, "chat_spoiler_roles", []string{"name_ref"}, slices.Collect(maps.Keys(r.ids)))
	if err != nil {
		return err
	}
	for _, batch := range chunkIDs(ids, replayLockBatch) {
		origins, err := referenceOriginsPage(tx, "chat_spoiler_roles", batch)
		if err != nil {
			return err
		}
		err = eachSpoilerRole(tx, "id IN ("+placeholders(len(batch))+")", idArgs(batch), func(id int64, chat, ref string) (string, error) {
			return referenceValue(tx, r, origins[id], opFor, chat, 0, "chat_spoiler_roles", id, "name_ref", ref, false)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func previewSpoilerRoles(d *DB, ref string, scope map[referenceJob]bool) error {
	return d.each(`SELECT DISTINCT session_key FROM chat_spoiler_roles WHERE name_ref=?`, []any{ref}, func(rows *sql.Rows) error {
		var item referenceJob
		if err := rows.Scan(&item.session); err != nil {
			return err
		}
		scope[item] = true
		return nil
	})
}

// ReadSpoilerTrace reads one full attempt for role filtering before row pagination.
func (d *DB) ReadSpoilerTrace(chat string, id int64) (*DeliveryTrace, error) {
	var t DeliveryTrace
	var summary, trace string
	err := d.sql.QueryRow(`SELECT d.id,d.at,JSON_REMOVE(d.summary,'$.candidate_outcomes'),x.block,x.trace
		FROM delivery_traces d JOIN delivery_trace_details x ON x.trace_id=d.id WHERE d.session_key=? AND d.id=?`, chat, id).
		Scan(&t.ID, &t.At, &summary, &t.Block, &trace)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(summary), &t.Summary); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(trace), &t.Trace); err != nil {
		return nil, err
	}
	return &t, nil
}

// SpoilerTraceChanges groups the role-filtered attempts using the existing
// delivery comparison. Its input is newest first.
func SpoilerTraceChanges(traces []DeliveryTrace, limit int) DeliveryChanges {
	rows := make([]deliveryChangeRow, 0, len(traces))
	for _, t := range slices.Backward(traces) {
		results := make(map[string]string, len(t.Trace))
		for _, row := range t.Trace {
			results[row.ID] = row.Result
		}
		rows = append(rows, deliveryChangeRow{DeliveryChangeTurn: DeliveryChangeTurn{
			DeliveryID: t.ID, At: t.At, Locator: t.Summary.Locator, IDs: t.Summary.IDs,
		}, results: results})
	}
	if limit == 0 {
		limit = deliveryTracesKept
	}
	return compareDeliveryChanges(rows, min(max(limit, 1), deliveryTracesKept))
}

// SpoilerTraceCandidateWindow aggregates role-filtered candidates across attempts.
func SpoilerTraceCandidateWindow(traces []DeliveryTrace) DeliveryCandidateWindow {
	out := DeliveryCandidateWindow{deliveryTracesKept, len(traces), map[string]*DeliveryCandidateStats{}}
	selected := map[string]int{}
	for _, t := range slices.Backward(traces) {
		ids := map[string]bool{}
		for _, id := range t.Summary.IDs {
			if !ids[id] {
				selected[id]++
				ids[id] = true
			}
		}
		for _, row := range t.Trace {
			stats := out.Candidates[row.ID]
			if stats == nil {
				stats = &DeliveryCandidateStats{Reasons: map[string]int{}}
				out.Candidates[row.ID] = stats
			}
			result := row.Result
			if result == "confirmed_duplicate" {
				if !ids[row.ID] {
					selected[row.ID]++
					ids[row.ID] = true
				}
			} else if ids[row.ID] {
				result = "taken"
			} else if result == "taken" {
				result = "not_chosen"
			}
			stats.SeenCount++
			stats.LastResult = "unknown"
			switch result {
			case "over_ceiling", "contrast_removed", "parent_not_taken", "not_chosen", "taken", "confirmed_duplicate", "empty_record":
				stats.Reasons[result]++
				stats.LastResult = result
			}
		}
	}
	for id, stats := range out.Candidates {
		stats.SelectedCount = selected[id]
		stats.NeverSelectedInWindow = stats.SelectedCount == 0
	}
	return out
}
