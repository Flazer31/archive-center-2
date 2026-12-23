package body

import (
	"fmt"
	"math"
	"slices"
)

// Record is one stored body event of a person with its story day.
type Record struct {
	ID         int64
	User       bool // recorded by the user, not read from a turn
	Kind       string
	When       string
	Scope      string // flashback | planned | hypothetical: history only
	Visibility string
	Q          string
	Partners   []string
	Exposure   ExposureInput // Day is the record's day
	Paternity  string        // confirmed | candidates | unknown
	Outcome    string        // a pregnancy_ended's: birth | loss | unknown
	Candidates []string
	// Unaware are the people the text shows not knowing who the father is;
	// Child is the child a birth brings (1.1)
	Unaware []string
	Child   string
	Learns  []string // the people who learn who the father is (1.1)
	// Aware is who the story shows knowing, not knowing or to be kept from
	// the pregnancy itself (1.7; not the father: that is Unaware), read on
	// a pregnancy_confirmed or a paternity_learned of the pregnancy under way
	Aware  []Aware
	Day    Day
	Result *Exposure // the pregnancy model's frozen result
}

// Aware is one awareness row about a pregnancy: kind knows | unaware |
// hide_from, the person, and the turn that recorded it (0 when unknown).
type Aware struct {
	Kind, Who string
	Turn      int
}

// current reports an event that happens now in the story (AC1: a flashback,
// a plan or a hypothesis is history only).
func (r Record) current() bool { return r.Scope == "" }

// Person is a tracked person's settings.
type Person struct {
	Who  string
	Spec Spec
	// Ref is the model's own cycle start when no period start was seen
	// (AC1 model_initialization), kept once chosen.
	Ref Day
	// Intensity is how strongly she feels body changes (drawn once, kept)
	Intensity *Intensity
	// Traits are the person's manual body settings (1.8), kept with Spec
	Traits Traits
	// Observed are the story's latest constitution observations by field
	// (TraitFields names: fertility, cramps, recovery_speed, ...; 1.8 ④⑦),
	// read at read time only and never kept in Spec or the settings.
	Observed map[string]string
	// Loads are the story's body_load observations during a pregnancy, in
	// story order (1.8 ⑧), read at read time only and never kept.
	Loads []Load
}

// Load is one body_load observation: its day and kind (strain | injury |
// rest).
type Load struct {
	Day  Day
	Kind string
}

// loadKinds are the body_load kinds a story observation may give.
var loadKinds = []string{"strain", "injury", "rest"}

// ValidLoad reports a body_load kind the model reads.
func ValidLoad(load string) bool { return slices.Contains(loadKinds, load) }

// constitutionTraits are the traits a constitution observation may give:
// the intensity fields and the traits of the constitution (1.8 ④⑦).
var constitutionTraits = []string{"fertility", "fragility"}

// ValidConstitution reports a constitution observation's trait and level
// the model reads (the same tables EffectiveTrait and EffectiveIntensity
// read Observed with).
func ValidConstitution(trait, level string) bool {
	if levels, ok := intensityKinds[trait]; ok {
		_, ok := levels[level]
		return ok
	}
	return slices.Contains(constitutionTraits, trait) && slices.Contains(traitValues[trait], level)
}

func (p Person) pinned(field string) bool { return slices.Contains(p.Traits.Pinned, field) }

// EffectiveTrait is a trait as read (1.8 D4): a value the user pinned, else
// the story's latest observation, else the value kept unpinned, else ""
// (the default: usual fertility, unknown feeding, ...). Nothing the story
// did not observe is made up (no unobserved infertility).
func EffectiveTrait(p Person, field string) string {
	v := p.Traits.values()[field]
	if v != "" && p.pinned(field) {
		return v
	}
	if o := p.Observed[field]; o != "" && slices.Contains(traitValues[field], o) {
		return o
	}
	return v
}

// SubfertileViability scales the viability of cycles drawn for a subfertile
// person (1.8 ⑦, D5).
const SubfertileViability = 0.5

// conceptionSpec is the settings new cycles are drawn with and whether the
// person is infertile (1.8 ⑦): subfertile halves Viability; Person.Spec is
// never changed. A cycle already stored keeps the settings it was drawn
// with, and a result already kept keeps its outcome.
func conceptionSpec(p Person) (Spec, bool) {
	s := p.Spec
	switch EffectiveTrait(p, "fertility") {
	case "infertile":
		return s, true
	case "subfertile":
		s.Viability *= SubfertileViability
	}
	return s, false
}

// intensityKinds are the intensity fields by their JSON names, with the
// levels a story observation may give.
var intensityKinds = map[string]map[string]int{
	"cramps":               {"none": 0, "mild": 1, "moderate": 2, "severe": 3},
	"premenstrual":         {"none": 0, "mild": 1, "moderate": 2, "severe": 3},
	"nausea":               {"none": 0, "mild": 1, "moderate": 2, "severe": 3},
	"pregnancy_discomfort": {"none": 0, "mild": 1, "moderate": 2, "severe": 3},
	"recovery_speed":       {"fast": 1, "usual": 2, "slow": 3},
}

func (i *Intensity) field(kind string) *int {
	switch kind {
	case "cramps":
		return &i.Cramps
	case "premenstrual":
		return &i.PMS
	case "nausea":
		return &i.Nausea
	case "pregnancy_discomfort":
		return &i.Discomfort
	case "recovery_speed":
		return &i.Recovery
	}
	return nil
}

// EffectiveIntensity is a person's intensity as read (1.8 D4): per field, a
// pinned kept value, else the story's latest observation, else the draw
// (DrawIntensity of the owner's settings). A 1.7 manual edit is kept: when
// no intensity field is pinned, a kept value that differs from the draw is
// read as pinned (1.7 kept edits and draws alike; review B7), so a story
// observation never overwrites it. A recovery speed kept as 0 (before
// 1.1.0-test.6) is not drawn yet and not an edit.
func EffectiveIntensity(seed, owner string, p Person) Intensity {
	out, _ := effectiveIntensity(seed, owner, p)
	return out
}

// effectiveIntensity is EffectiveIntensity with each field's source (1.8
// ⑫): manual (pinned, or a 1.7 edit), story (observed) or drawn.
func effectiveIntensity(seed, owner string, p Person) (Intensity, map[string]string) {
	drawn := DrawIntensity(seed, owner)
	out := drawn
	src := map[string]string{}
	implicit := ImplicitEdits(seed, owner, p)
	for kind, levels := range intensityKinds {
		dst := out.field(kind)
		src[kind] = "drawn"
		if p.Intensity != nil {
			stored := *p.Intensity
			kept := *stored.field(kind)
			if kept != 0 || kind != "recovery_speed" {
				if p.pinned(kind) || slices.Contains(implicit, kind) {
					*dst, src[kind] = kept, "manual"
					continue
				}
			}
		}
		if lv, ok := levels[p.Observed[kind]]; ok {
			*dst, src[kind] = lv, "story"
		}
	}
	return out, src
}

// IntensityFields are the intensity fields by their JSON names.
var IntensityFields = []string{"cramps", "premenstrual", "nausea", "pregnancy_discomfort", "recovery_speed"}

// IntensityField is a pointer to the intensity field named kind (its JSON
// name), nil for another name.
func IntensityField(i *Intensity, kind string) *int { return i.field(kind) }

// ImplicitEdits are the intensity fields a 1.7 edit kept (review B7, N5):
// while no intensity field is pinned, each kept value that differs from the
// owner's draw (a recovery speed kept as 0 is not drawn yet, no edit).
func ImplicitEdits(seed, owner string, p Person) []string {
	if p.Intensity == nil || slices.ContainsFunc(p.Traits.Pinned, func(f string) bool { _, ok := intensityKinds[f]; return ok }) {
		return nil
	}
	drawn, kept := DrawIntensity(seed, owner), *p.Intensity
	var out []string
	for _, kind := range IntensityFields {
		if v := *kept.field(kind); (v != 0 || kind != "recovery_speed") && v != *drawn.field(kind) {
			out = append(out, kind)
		}
	}
	return out
}

// Reading is a person's settings as read (1.8 ⑫, D4), for the screen: the
// effective intensity and traits (the pins kept) and each field's source —
// manual, story (with its turn, "story T3"), drawn or default. Never kept.
type Reading struct {
	Intensity *Intensity
	Traits    Traits
	Sources   map[string]string
}

// specFields are the Spec fields by their JSON names.
var specFields = TraitFields[10:]

// Read is p as read with the owner's draw (EffectiveIntensity and
// EffectiveTrait, the same functions Assess reads with); turns are the turns
// of the story observations by field. With no intensity kept or drawn (a
// child not tracked) the intensity is not read.
func Read(seed, owner string, p Person, turns map[string]int) Reading {
	r := Reading{Sources: map[string]string{}}
	story := func(field string) string {
		if n := turns[field]; n > 0 {
			return fmt.Sprintf("story T%d", n)
		}
		return "story"
	}
	if p.Intensity != nil {
		in, src := effectiveIntensity(seed, owner, p)
		r.Intensity = &in
		for k, s := range src {
			if s == "story" {
				s = story(k)
			}
			r.Sources[k] = s
		}
	}
	vals := p.Traits.values()
	eff := map[string]string{}
	for field, v := range vals {
		eff[field] = EffectiveTrait(p, field)
		switch o := p.Observed[field]; {
		case v != "" && p.pinned(field):
			r.Sources[field] = "manual"
		case o != "" && slices.Contains(traitValues[field], o):
			r.Sources[field] = story(field)
		case v != "":
			r.Sources[field] = "manual"
		default:
			r.Sources[field] = "default"
		}
	}
	r.Traits = Traits{Fertility: eff["fertility"], Fragility: eff["fragility"], Complications: eff["complications"], Feeding: eff["feeding"], Tracking: eff["tracking"], Pinned: p.Traits.Pinned}
	// the cycle settings: no story observes them
	got, def := specValues(p.Spec), specValues(DefaultSpec())
	for _, f := range specFields {
		r.Sources[f] = "default"
		if p.pinned(f) || got[f] != def[f] {
			r.Sources[f] = "manual"
		}
	}
	return r
}

// specValues are a Spec's fields by their JSON names.
func specValues(s Spec) map[string]any {
	return map[string]any{"cycle_days": s.CycleDays, "variation_days": s.VariationDays, "period_days": s.PeriodDays, "luteal_min_days": s.LutealMinDays,
		"luteal_max_days": s.LutealMaxDays, "viability": s.Viability, "peak": s.Peak, "gestation_days": s.GestationDays, "can_conceive": s.CanConceive, "cycle_enabled": s.CycleEnabled}
}

// ResetSpec is s with the field named f (its JSON name) back to DefaultSpec;
// false for a name that is no Spec field.
func ResetSpec(s Spec, f string) (Spec, bool) {
	d := DefaultSpec()
	switch f {
	case "cycle_days":
		s.CycleDays = d.CycleDays
	case "variation_days":
		s.VariationDays = d.VariationDays
	case "period_days":
		s.PeriodDays = d.PeriodDays
	case "luteal_min_days":
		s.LutealMinDays = d.LutealMinDays
	case "luteal_max_days":
		s.LutealMaxDays = d.LutealMaxDays
	case "viability":
		s.Viability = d.Viability
	case "peak":
		s.Peak = d.Peak
	case "gestation_days":
		s.GestationDays = d.GestationDays
	case "can_conceive":
		s.CanConceive = d.CanConceive
	case "cycle_enabled":
		s.CycleEnabled = d.CycleEnabled
	default:
		return s, false
	}
	return s, true
}

// CopySpecField sets dst's field named f (its JSON name) to src's; false
// for a name that is no Spec field (an edit takes only the fields changed).
func CopySpecField(dst *Spec, src Spec, f string) bool {
	switch f {
	case "cycle_days":
		dst.CycleDays = src.CycleDays
	case "variation_days":
		dst.VariationDays = src.VariationDays
	case "period_days":
		dst.PeriodDays = src.PeriodDays
	case "luteal_min_days":
		dst.LutealMinDays = src.LutealMinDays
	case "luteal_max_days":
		dst.LutealMaxDays = src.LutealMaxDays
	case "viability":
		dst.Viability = src.Viability
	case "peak":
		dst.Peak = src.Peak
	case "gestation_days":
		dst.GestationDays = src.GestationDays
	case "can_conceive":
		dst.CanConceive = src.CanConceive
	case "cycle_enabled":
		dst.CycleEnabled = src.CycleEnabled
	default:
		return false
	}
	return true
}

// SetTrait is t with the trait named f set to v; false for a name that is
// no trait.
func SetTrait(t Traits, f, v string) (Traits, bool) {
	switch f {
	case "fertility":
		t.Fertility = v
	case "fragility":
		t.Fragility = v
	case "complications":
		t.Complications = v
	case "feeding":
		t.Feeding = v
	case "tracking":
		t.Tracking = v
	default:
		return t, false
	}
	return t, true
}

// TraitValue is the trait named f of t ("" for another name).
func TraitValue(t Traits, f string) string { return t.values()[f] }

// Traits are a person's manual body settings, kept in body_settings.spec
// (1.8; one contract for ⑤ tracking, ④⑦ constitution and fertility, ⑧
// complications, ⑩ feeding and ⑫ the settings screen). An empty value is
// the default: what the story observed, else what is drawn. Pinned names
// the fields the user fixed on the screen: a pinned value holds over what
// the story observed, which holds over a drawn one.
type Traits struct {
	Fertility     string   `json:"fertility,omitempty"`     // "" | usual | subfertile | infertile
	Fragility     string   `json:"fragility,omitempty"`     // "" | none | mild | marked
	Complications string   `json:"complications,omitempty"` // "" | off | on
	Feeding       string   `json:"feeding,omitempty"`       // "" | unknown | breastfeeding | formula
	Tracking      string   `json:"tracking,omitempty"`      // "" | auto | on | off
	Pinned        []string `json:"pinned,omitempty"`        // field names: fertility, fragility, ...
}

// traitValues are each field's allowed values ("" is always allowed).
var traitValues = map[string][]string{
	"fertility":     {"usual", "subfertile", "infertile"},
	"fragility":     {"none", "mild", "marked"},
	"complications": {"off", "on"},
	"feeding":       {"unknown", "breastfeeding", "formula"},
	"tracking":      {"auto", "on", "off"},
}

// TraitFields are the field names Pinned may hold: the traits, and the
// settings kept with them by their JSON names (Intensity and Spec: the
// screen pins those too, 1.8 ⑫).
var TraitFields = []string{"fertility", "fragility", "complications", "feeding", "tracking",
	"cramps", "premenstrual", "nausea", "pregnancy_discomfort", "recovery_speed",
	"cycle_days", "variation_days", "period_days", "luteal_min_days", "luteal_max_days",
	"viability", "peak", "gestation_days", "can_conceive", "cycle_enabled"}

func (t Traits) values() map[string]string {
	return map[string]string{"fertility": t.Fertility, "fragility": t.Fragility, "complications": t.Complications, "feeding": t.Feeding, "tracking": t.Tracking}
}

// Valid reports every value allowed and every pinned name known.
func (t Traits) Valid() bool {
	for k, v := range t.values() {
		if v != "" && !slices.Contains(traitValues[k], v) {
			return false
		}
	}
	for _, f := range t.Pinned {
		if !slices.Contains(TraitFields, f) {
			return false
		}
	}
	return true
}

// IsZero reports no value and no pin.
func (t Traits) IsZero() bool {
	return t.Fertility == "" && t.Fragility == "" && t.Complications == "" && t.Feeding == "" && t.Tracking == "" && len(t.Pinned) == 0
}

// Pregnancy is the person's pregnancy as read on a day.
type Pregnancy struct {
	Observed   bool   // the story established it
	Stage      string // observed, or the model's stage
	Since      Day    // confirmation day, or the modeled implantation day
	BirthDay   Day    // modeled birth day, never an observed birth
	Paternity  string // confirmed | candidates | modeled_link | unknown
	Candidates []string
	Visibility string // a story fact: public | private
	// ModeledParent: an observed pregnancy took its parent link from the
	// model (private, modeled; AC1 basis modeled_exposure), not the story
	ModeledParent bool
	// Unaware are the people the story shows not knowing who the father is
	// (1.1): the father is their secret
	Unaware []string
	// KnownBy and HiddenFrom are who the story shows knowing of the
	// pregnancy and who does not know it or must not be told (1.7), each
	// person by their latest row: a later knows moves one out of HiddenFrom
	KnownBy    []string
	HiddenFrom []string
	aware      []Aware // the rows read so far, in story order
	// the model's ovulation day and whether an exposure of it named no
	// partner (AC1 unidentified_partner), for partners in the same cycle
	ovulation    int
	unidentified bool
	// start: the modeled ovulation (startModeled), or the confirmation day
	// as the latest start; the pregnancy's time counts from it (tendencies)
	start        Day
	startModeled bool
	// gestDays: the term the modeled start was drawn with (0 when not
	// known); a term not human gives no gestational week (1.8 ①)
	gestDays int
	// expected: the day the period after the modeled ovulation was due (the
	// end of the stored cycle it fell in, moved by the same shift as the
	// ovulation); unknown when the result stores no such cycle (1.8 ⑨)
	expected Day
	// pretermWarn: complications on and her risk of a late preterm birth at
	// least twice the base by now (1.8 ⑧ tier 3): warning tendencies from 30w
	pretermWarn bool
}

// Birth is a child born in the story (1.1: after a birth the mother and
// the father are kept; a father the mother does not know is a secret):
// the mother is the person read, the father as the pregnancy had it, or
// as the birth names it.
type Birth struct {
	Day        Day
	Child      string // the child's name id, when the text names it
	Visibility string // the birth's: public | private
	Paternity  string // confirmed | candidates | modeled_link | unknown
	Candidates []string
	// ModeledParent: the father is the model's (known to no one, the mother
	// too); Unaware: the people the story shows not knowing who he is
	ModeledParent bool
	Unaware       []string
	// of numbers the delivery: the children of one delivery (twins, also
	// born across midnight) share their parents
	of int
}

// RecoveryEpisode is one recovery after a pregnancy ended: its outcome
// (birth | loss | unknown) and the days it counts from — the end, and a
// recovery the story started after it.
type RecoveryEpisode struct {
	Outcome string
	Ended   Day // the pregnancy's end
	Started Day // a recovery_started on or after it
	// preterm: an observed birth before 37w of the pregnancy it ended (1.8
	// ⑧): her recovery is one step slower
	preterm bool
}

// fragilityMult scales the preterm chance by the constitution (1.8 ⑧ tier 1).
var fragilityMult = map[string]float64{"": 1, "none": 1, "mild": 1.5, "marked": 2.5}

// loadMult is one body_load's factor on the preterm chance (tier 2); the
// product is clamped to [loadMin, loadMax].
var loadMult = map[string]float64{"strain": 1.3, "injury": 1.3, "rest": 0.8}

const loadMin, loadMax = 0.5, 3.0

// termAt37 is the days from a pregnancy's start to 37w0d for a term of g
// days (human, or scaled to g).
func termAt37(g int) int {
	if g == 0 || g == humanGestation {
		return 245
	}
	return int(math.Round(245 * float64(g) / humanGestation))
}

// State is a person's body as read on day Now.
type State struct {
	Who string
	// Owner is the name whose settings the state was read with (Who, or a
	// name merged into Who); Species is from the latest profile (1.1)
	Owner   string
	Species string
	// Joined are the other names read as this person (merged by the user or
	// linked by the story), for the screen and for finding her in a scene
	Joined    []string
	Now       Day
	Cycle     *Cycle
	CycleRef  Day
	RefKind   string // observed_period_start | model_initialization | model_postpartum_resume (1.8 ⑩)
	Pregnancy *Pregnancy
	Recovery  bool // a recovery started and has not ended
	// RecoveryVisibility is the recovery fact's visibility (public | private)
	RecoveryVisibility string
	RecoverySince      Day // the recovery's start, as recorded
	// Recovering is the recovery after a pregnancy ended, followed in story
	// order (1.1: it follows an end by itself; a recovery end or a new
	// pregnancy closes it, whatever their dates); nil when none is open
	Recovering *RecoveryEpisode
	Facts      []Record // the events of the story, in order (for the screen)
	// Births are the children born, in story order (1.1)
	Births []Birth
	// Pending: the latest reply's memory is not made yet, so the days it
	// moved on and the body events in it are not counted
	Pending  bool
	Tendency *Tendency // typical body changes on Now (1.1)
	// Excluded: a child (born in the story, or a child by her profile) is
	// not tracked (1.8 ⑤): her observed facts only, no cycle, no pregnancy
	// model, no tendency
	Excluded bool
	// FirstEncounter (1.10, 1.11 PRECODE #12): nothing of the person's body
	// is observed yet: no body fact, constitution or load the story recorded
	// of her, and the screen's tracking is not "on". Delivery holds back her
	// calculated cycle line and tendency for as long as that lasts, however
	// many turns she has been in the story (1.10 held them back only for her
	// first two turns); an observed fact or tracking "on" clears it. The
	// state and the screen are unchanged. Set by the store for delivery only.
	FirstEncounter bool
	// Read is the settings as the state was read with them, for the screen
	// (1.8 ⑫); set by the reader, never kept
	Read *Reading
}

// Assess reads a person's body on day now from their records, given in
// story order (the order the story has them, not sorted by day: days on
// different axes cannot be compared).
// It returns the state, the person's model start when one was chosen now
// (to keep), and pregnancy results computed now (to freeze by record id).
func Assess(t Toggles, seed string, p Person, records []Record, now Day) (State, Day, map[int64]Exposure) {
	st := State{Who: p.Who, Now: now}
	frozen := map[int64]Exposure{}
	cspec, infertile := conceptionSpec(p)
	recs := append([]Record(nil), records...)
	st.Facts = recs
	originalRef := p.Ref
	p.Ref = alignedRef(p.Ref, recs)
	// Moving the model's start moves its dates, but keeps the seed family
	// of the original start for both the displayed and conception cycles.
	familyRef := func(ref Day, kind string) int {
		if kind == "model_initialization" && originalRef.Same(ref) {
			return originalRef.N
		}
		return ref.N
	}
	// a fact the story has reached: not dated after now on the same axis
	// (a fact on another axis or undated keeps its place in story order;
	// AC1: a missing optional date never removes an observed fact)
	seen := func(d Day) bool { return !d.Same(now) || d.N <= now.N }
	// the latest period start seen before a day
	periodBefore := func(day Day) (Day, bool) {
		var ref Day
		found := false
		for _, r := range recs {
			if r.Kind == "period_start" && r.current() && r.Day.Same(day) && r.Day.N <= day.N && (!found || r.Day.N > ref.N) {
				ref, found = r.Day, true
			}
		}
		return ref, found
	}
	// the model's own start, when no period was seen (AC1: a seeded phase
	// back from the first day known)
	newRef := Day{}
	modelRef := func() (Day, bool) {
		if p.Ref.Same(now) {
			return p.Ref, true
		}
		if seed == "" || !now.Known() || !p.Spec.Valid() {
			return Day{}, false
		}
		anchor := now
		for _, r := range recs {
			// only a record the story has reached now moves it (M-90): a
			// flashback, plan or hypothesis is history only
			if r.current() && r.Day.Same(now) && r.Day.N < anchor.N {
				anchor = r.Day
			}
		}
		phase := integer(seed, p.Who, "automatic_initial_cycle.v1", 0, "initial_phase", 0, p.Spec.CycleDays-1)
		newRef = Day{now.Axis, anchor.N - phase}
		p.Ref = newRef
		return newRef, true
	}
	// emergency contraception after an exposure (1.1): read with its result,
	// on the result's days, never frozen into it
	stoppedByEC := func(r Record, x *Exposure) bool {
		for _, e := range recs {
			if e.Kind == "emergency_contraception" && e.current() && e.Day.Same(r.Day) && x.EmergencyStops(e.Day.N-(r.Day.N-x.ExposureDay)) {
				return true
			}
		}
		return false
	}
	// the cycle's pause after an observed birth (1.8 ⑩): the latest end of a
	// pregnancy on day's axis (read on that axis, whatever now's) is a birth
	// and no period start was observed on or after it. Its length is drawn
	// once per delivery, by its ordinal among the births on that axis (the
	// same when a past is attached before it, which moves only its day), and
	// by the feeding setting; an observed period start ends it at once. ok
	// is false when there is no such pause to read: no birth (a modeled
	// birth alone never resumes the cycle), a birth undated or on another
	// axis, or no seed.
	pause := func(day Day) (resume Day, paused, ok bool) {
		if seed == "" || !day.Known() {
			return Day{}, false, false
		}
		var end Day
		found, birth := false, false
		for _, r := range recs {
			if r.Kind == "pregnancy_ended" && r.current() && r.Day.Same(day) && r.Day.N <= day.N && (!found || r.Day.N >= end.N) {
				end, found, birth = r.Day, true, r.Outcome == "birth"
			}
		}
		if !birth {
			return Day{}, false, false
		}
		if pr, ok := periodBefore(day); ok && pr.N >= end.N {
			return Day{}, false, false
		}
		lo, hi := 60, 180 // breastfeeding, or unknown
		if EffectiveTrait(p, "feeding") == "formula" {
			lo, hi = 42, 84
		}
		// the delivery's ordinal: the deliveries of the births on day's axis
		// up to the end, in story order, by the rule the births' delivery is
		// read with below (of): a birth is another child of the delivery
		// before it (twins, also across midnight) when no pregnancy was
		// confirmed since the last end and it is born the same day or the next
		ordinal, preg := 0, false
		var last *Birth
		for _, r := range recs {
			if !r.current() || (r.Day.Same(day) && r.Day.N > end.N) {
				continue
			}
			switch r.Kind {
			case "pregnancy_confirmed":
				preg = true
			case "conception_exposure":
				// a modeled pregnancy, as the births below are read (frozen result)
				if x := r.Result; t.Pregnancy && x != nil && x.Implanted && r.Day.Same(day) && !stoppedByEC(r, x) {
					preg = true
				}
			case "pregnancy_ended":
				if r.Outcome == "birth" {
					b := Birth{Day: r.Day}
					if (preg || last == nil || !sameDelivery(*last, b)) && r.Day.Same(day) {
						ordinal++
					}
					last = &b
				}
				preg = false
			}
		}
		resume = Day{end.Axis, end.N + integer(seed, p.Who, "postpartum_resume.v1", ordinal, "resume_days", lo, hi)}
		return resume, day.N < resume.N, true
	}
	// the cycle's start a day is read from: the latest period start, else
	// after a birth the pause's end (the displayed cycle and the pregnancy
	// model read the same), else the model's own start. While the cycle is
	// paused there is none (kind PausedReason).
	refFor := func(day Day) (Day, string, bool) {
		if resume, paused, ok := pause(day); ok {
			if paused {
				return Day{}, PausedReason, false
			}
			return resume, "model_postpartum_resume", true
		}
		if r, ok := periodBefore(day); ok {
			return r, "observed_period_start", true
		}
		r, ok := modelRef()
		return r, "model_initialization", ok
	}
	// pregnancies, recovery and the pregnancy model, in story order (1.1,
	// AC1 parity): the story's latest pregnancy is the one read on now.
	// A confirmed pregnancy takes the model's dates and link when the model
	// has one under way that day, else the confirmation day as its latest
	// start, and its configured term (AC1 bodyPregnancyConfirmedTerm). Once
	// the term has passed in story time the birth is complete in the model
	// only; no birth is observed. A stated end ends the pregnancy current at
	// that point of the story. The model starts a new pregnancy only when
	// none is under way; an exposure in the same cycle adds its partners.
	var latest *Pregnancy // the pregnancy current at this point of the story
	var modelX *Exposure  // the model's result behind latest, when latest is modeled
	// termEnd: the term end of a pregnancy that a later one replaced, so the
	// cycle stays unknown until a period start after it (AC1
	// cycle_reference_after_pregnancy_unresolved); freeFrom: the first record
	// after the last stated end
	termEnd, freeFrom := Day{}, 0
	elapsed := func(pg *Pregnancy, d Day) bool {
		return pg != nil && pg.BirthDay.Same(d) && pg.BirthDay.N <= d.N
	}
	replace := func(pg *Pregnancy, d Day) {
		if elapsed(latest, d) && (!termEnd.Same(latest.BirthDay) || latest.BirthDay.N > termEnd.N) {
			termEnd = latest.BirthDay
		}
		latest = pg
	}
	// the children the births come to have, with the names given later:
	// a learning about a child reaches its birth whether the name comes
	// before or after it in the story. Learnings change no birth or
	// name, so the births are read once without them.
	var named []string
	var namedOf []int // the delivery of each of those births
	if slices.ContainsFunc(recs, func(r Record) bool { return r.Kind == "paternity_learned" && r.Child != "" }) {
		var rest []Record
		for _, r := range recs {
			if r.Kind != "paternity_learned" {
				rest = append(rest, r)
			}
		}
		pre, _, _ := Assess(t, seed, p, rest, now)
		for _, b := range pre.Births {
			named, namedOf = append(named, b.Child), append(namedOf, b.of)
		}
	}
	learn := func(births []*Birth, r Record) {
		for _, b := range births {
			b.Unaware = unawareAfter(b.Unaware, b.Candidates, r)
			if r.Paternity != "" {
				b.Paternity, b.Candidates, b.ModeledParent = r.Paternity, r.Candidates, false
			}
		}
	}
	// the births of one delivery so far: of the child's (named then or
	// later, born or yet to be born), else of the latest birth
	birthsOf := func(child string) []*Birth {
		of := -1
		for k := range max(len(st.Births), len(named)) {
			switch {
			case k < len(st.Births) && (child == "" || st.Births[k].Child == child):
				of = st.Births[k].of
			case child != "" && k < len(named) && named[k] == child:
				of = namedOf[k]
			}
		}
		var out []*Birth
		for k := range st.Births {
			if of >= 0 && st.Births[k].of == of {
				out = append(out, &st.Births[k])
			}
		}
		return out
	}
	// the settings an exposure result was drawn with (results from before 1.1
	// carry none: the person's settings now)
	specOf := func(x *Exposure) Spec {
		if x != nil && x.Spec.Valid() {
			return x.Spec
		}
		return p.Spec
	}
	// an exposure in the fertile window of the model's ovulation day, read
	// with the settings the pregnancy was drawn with (an exposure whose
	// contraception never conceives — magic — is no parent of it)
	// M-89: the same check for every exposure of the window, before or after
	// the one that conceived: an incompatible partner is never a candidate
	inWindow := func(e Record, x *Exposure, ovulation int) bool {
		return e.Exposure.Classification != "not_potentially_conceiving" && e.Exposure.Compatibility != "incompatible" &&
			!e.Exposure.neverConceives() && conditional(specOf(x), float64(e.Day.N-ovulation)) > 0
	}
	addPartners := func(pg *Pregnancy, r Record) {
		if len(r.Partners) == 0 {
			pg.unidentified = true
		}
		for _, who := range r.Partners {
			if !slices.Contains(pg.Candidates, who) {
				pg.Candidates = append(pg.Candidates, who)
			}
		}
		switch {
		case len(pg.Candidates) == 1 && !pg.unidentified:
			pg.Paternity = "modeled_link"
		case len(pg.Candidates) > 0:
			pg.Paternity = "candidates"
		default:
			pg.Paternity = "unknown"
		}
	}
	// a late preterm birth (1.8 ⑧), read with the complications setting (off
	// by default) and the loads at read time, never frozen: the draws kept
	// with the result decide, the constitution and this pregnancy's loads
	// scale the chance. A load counts from the pregnancy's start (after an
	// earlier end) and before the candidate day, once reached: a later load
	// never moves a birth back. The birth stays modeled; nothing else is.
	complications := EffectiveTrait(p, "complications") == "on"
	frag, fragOK := fragilityMult[EffectiveTrait(p, "fragility")]
	if !fragOK {
		frag = 1
	}
	lastEnd, lastEndOK := Day{}, false // the latest stated end so far
	loadFactor := func(pg *Pregnancy, before int) float64 {
		lower := min(pg.start.N, pg.Since.N)
		f := 1.0
		for _, l := range p.Loads {
			if !l.Day.Same(pg.start) || l.Day.N < lower || l.Day.N >= before || !seen(l.Day) ||
				(lastEndOK && lastEnd.Same(l.Day) && l.Day.N <= lastEnd.N) {
				continue
			}
			if m, ok := loadMult[l.Kind]; ok {
				f *= m
			}
		}
		return min(max(f, loadMin), loadMax)
	}
	preterm := func(pg *Pregnancy, x *Exposure, g int) {
		if !complications || !pg.start.Known() {
			return
		}
		pg.pretermWarn = frag*loadFactor(pg, math.MaxInt) >= 2
		if x == nil || x.PretermDraw == nil || x.PretermDayDraw == nil || g <= 0 {
			return
		}
		cand := pg.start.N + pretermDays(g, *x.PretermDayDraw)
		if !pg.BirthDay.Same(pg.start) || cand >= pg.BirthDay.N {
			return
		}
		if *x.PretermDraw < math.Min(PretermMaxProb, PretermBaseProb*frag*loadFactor(pg, cand)) {
			pg.BirthDay = Day{pg.start.Axis, cand}
		}
	}
	for i, r := range recs {
		if !r.current() {
			continue
		}
		switch r.Kind {
		case "pregnancy_confirmed":
			if !seen(r.Day) {
				continue
			}
			if latest != nil && latest.Observed && !elapsed(latest, r.Day) {
				// the same pregnancy confirmed again: an omitted parent keeps
				// the one established (AC1); a stated one replaces it
				if r.Paternity != "" {
					latest.Unaware = unawareAfter(latest.Unaware, latest.Candidates, r)
					latest.Paternity, latest.Candidates, latest.ModeledParent = r.Paternity, r.Candidates, false
				} else if len(r.Unaware) > 0 || len(r.Learns) > 0 {
					// the father omitted: the people not knowing him are added
					// to (M-16), a learns lifts one
					latest.Unaware = unawareAfter(latest.Unaware, latest.Candidates, r)
				}
				if r.Visibility != "" {
					latest.Visibility = r.Visibility
				}
				latest.aware = append(latest.aware, r.Aware...)
			} else {
				pg := &Pregnancy{Observed: true, Stage: "observed", Since: r.Day, Paternity: r.Paternity, Candidates: r.Candidates, Visibility: r.Visibility, Unaware: r.Unaware, aware: r.Aware}
				if modelX != nil && latest != nil && !latest.Observed && r.Day.Same(latest.Since) &&
					(modelX.Stage(r.Day.N) == "modeled_pre_implantation" || modelX.Stage(r.Day.N) == "modeled_implanted_pregnancy") {
					// the model's pregnancy under way: its dates, and its link
					// when the story names no parent (AC1 existing_modeled_conception)
					pg.BirthDay, pg.start, pg.startModeled, pg.gestDays, pg.pretermWarn = latest.BirthDay, latest.start, latest.startModeled, latest.gestDays, latest.pretermWarn
					if r.Paternity == "" {
						pg.Paternity, pg.Candidates = latest.Paternity, latest.Candidates
						pg.ModeledParent = len(pg.Candidates) > 0
					}
					// the model's pregnancy becomes the observed one; its term is
					// not a pregnancy ended before this one
					latest = nil
				} else if r.Day.Known() {
					// AC1 confirmation_as_latest_start, with the term kept as first
					// read (AC1 stores modeled_birth_time): a later settings change
					// does not move a confirmed pregnancy's term
					// 1.8 ⑧: the term's day drawn in 37w0d–42w6d and kept with it;
					// a term kept before 1.8 (no draw) keeps its days
					g := p.Spec.GestationDays
					var tx *Exposure
					if x := r.Result; x != nil && x.Status == TermStatus && x.Spec.GestationDays > 0 {
						g, tx = x.Spec.GestationDays, x
					} else if g > 0 {
						kept := Exposure{Version: ModelVersion, Status: TermStatus, ExposureDay: r.Day.N, Spec: Spec{GestationDays: g}}
						if seed != "" {
							kept.drawTerm(seed, p.Who, "confirmed_term.v1", 0, fmt.Sprint(r.ID))
						}
						frozen[r.ID], tx = kept, &kept
					}
					if g > 0 {
						term := g
						if tx != nil && tx.TermDraw != nil {
							term = termDays(g, *tx.TermDraw)
						}
						pg.BirthDay, pg.start, pg.gestDays = Day{r.Day.Axis, r.Day.N + term}, r.Day, g
						preterm(pg, tx, g)
					}
				}
				replace(pg, r.Day)
				st.Recovery, st.Recovering = false, nil // a new pregnancy ends the prior recovery
				modelX = nil
			}
			if latest.Paternity == "" || (latest.Paternity != "unknown" && len(latest.Candidates) == 0) {
				latest.Paternity = "unknown"
			}
		case "pregnancy_ended":
			if seen(r.Day) {
				// twinOf: the recovery of the delivery this birth is another
				// child of (its preterm reading stays with the delivery)
				var twinOf *RecoveryEpisode
				if r.Outcome == "birth" {
					// the parents stay after the birth: the father as the
					// pregnancy had him, or as the birth names him
					b := Birth{Day: r.Day, Child: r.Child, Visibility: r.Visibility, of: len(st.Births)}
					if latest != nil {
						b.Paternity, b.Candidates, b.Unaware = latest.Paternity, latest.Candidates, latest.Unaware
						b.ModeledParent = latest.ModeledParent || (!latest.Observed && len(latest.Candidates) > 0)
					} else if n := len(st.Births); n > 0 && sameDelivery(st.Births[n-1], b) {
						// another child of the same delivery (twins recorded one
						// by one, also across midnight): the same parents; a
						// birth later on is another pregnancy's even when that
						// pregnancy was never recorded
						prev := st.Births[n-1]
						b.of = prev.of
						b.Paternity, b.Candidates, b.Unaware, b.ModeledParent = prev.Paternity, prev.Candidates, prev.Unaware, prev.ModeledParent
						if ep := st.Recovering; ep != nil && ep.Outcome == "birth" && ep.Ended == prev.Day {
							twinOf = ep
						}
					}
					if r.Paternity != "" {
						b.Unaware = unawareAfter(b.Unaware, b.Candidates, r)
						b.Paternity, b.Candidates, b.ModeledParent = r.Paternity, r.Candidates, false
					}
					if b.Paternity == "" || (b.Paternity != "unknown" && len(b.Candidates) == 0) {
						b.Paternity = "unknown"
					}
					st.Births = append(st.Births, b)
				}
				ep := &RecoveryEpisode{Outcome: r.Outcome, Ended: r.Day}
				// an observed birth before 37w of the pregnancy it ends (1.8 ⑧);
				// the gestational age is known only from a modeled start (as
				// GestWeek), never from a confirmation day
				if r.Outcome == "birth" && latest != nil && latest.startModeled && latest.start.Same(r.Day) {
					if d := r.Day.N - latest.start.N; d >= 0 && d < termAt37(latest.gestDays) {
						ep.preterm = true
					}
				}
				if twinOf != nil {
					// the same delivery: a twin born after the first (also
					// past midnight) keeps the first child's preterm reading;
					// the recovery counts from the delivery's last child
					ep.preterm = twinOf.preterm
				}
				latest, modelX, freeFrom = nil, nil, i+1
				st.Recovering = ep
				if r.Day.Known() {
					lastEnd, lastEndOK = r.Day, true
				}
			}
		case "child_named":
			// a child born earlier named later: a child already joined to a
			// birth is not joined again; the unnamed birth of the day the
			// record names (its when: the birth day), else the latest unnamed
			// birth before
			if !seen(r.Day) || r.Child == "" || slices.ContainsFunc(st.Births, func(b Birth) bool { return b.Child == r.Child }) {
				continue
			}
			target := -1
			for k := range st.Births {
				if b := st.Births[k]; b.Child == "" && b.Day == r.Day {
					target = k
					break
				}
			}
			for k := len(st.Births) - 1; k >= 0 && target < 0; k-- {
				if b := st.Births[k]; b.Child == "" && (!b.Day.Same(r.Day) || b.Day.N <= r.Day.N) {
					target = k
				}
			}
			if target >= 0 {
				st.Births[target].Child = r.Child
			}
		case "paternity_learned":
			// someone learns who the father is (a stated father as the text
			// gives him): the record's child and the others of its birth;
			// else the pregnancy under way (also the one the child is yet to
			// be born of); else the latest birth's children
			if seen(r.Day) {
				var births []*Birth
				if r.Child != "" {
					births = birthsOf(r.Child)
				}
				switch {
				case len(births) > 0:
				case r.Child != "" && (latest == nil || !slices.Contains(named[min(len(st.Births), len(named)):], r.Child)):
					// a child no birth comes to have: nothing to change
				case latest != nil:
					latest.aware = append(latest.aware, r.Aware...)
					latest.Unaware = unawareAfter(latest.Unaware, latest.Candidates, r)
					if r.Paternity != "" {
						latest.Paternity, latest.Candidates, latest.ModeledParent = r.Paternity, r.Candidates, false
					}
				default:
					births = birthsOf("")
				}
				learn(births, r)
			}
		case "recovery_started":
			if seen(r.Day) {
				st.Recovery, st.RecoveryVisibility, st.RecoverySince = true, r.Visibility, r.Day
				if st.Recovering == nil {
					st.Recovering = &RecoveryEpisode{}
				}
				st.Recovering.Started = r.Day
			}
		case "recovery_ended":
			if seen(r.Day) {
				st.Recovery, st.RecoveryVisibility, st.Recovering = false, "", nil
			}
		case "conception_exposure":
			if !t.Pregnancy || !r.Day.Known() {
				continue
			}
			x := r.Result
			if x != nil && Redrawn[x.Reason] {
				// skipped by a rule that no longer holds, read again (1.1)
				x = nil
			}
			if x == nil {
				ref, kind, ok := refFor(r.Day)
				in := r.Exposure
				in.Day = r.Day.N
				var got Exposure
				// a pregnancy under way that day: not drawn (AC1
				// observed/modeled_pregnancy_ongoing)
				ongoing := ""
				if latest != nil && !elapsed(latest, r.Day) {
					if latest.Observed && latest.Since.Same(r.Day) && latest.Since.N <= r.Day.N {
						ongoing = "observed_pregnancy_ongoing"
					} else if !latest.Observed && modelX != nil && r.Day.Same(latest.Since) {
						if stage := modelX.Stage(r.Day.N); stage == "modeled_pre_implantation" || stage == "modeled_implanted_pregnancy" {
							ongoing = "modeled_pregnancy_ongoing"
						}
					}
				}
				if ongoing != "" {
					got = Exposure{Version: ModelVersion, Status: "not_applicable", Reason: ongoing, ExposureDay: r.Day.N}
				} else if explicitlyNot(p.Spec, in) {
					// the settings or the story say it cannot conceive (AC1): kept,
					// never read again, also in a pause or when infertile
					got = Exposure{Version: ModelVersion, Status: "not_applicable", Reason: "explicit_exposure_or_world_setting", ExposureDay: r.Day.N}
				} else if infertile {
					// infertile as set or observed (1.8 ⑦): its own reason, read
					// again, so the exposure is drawn once that is undone
					got = Exposure{Version: ModelVersion, Status: "not_applicable", Reason: InfertileReason, ExposureDay: r.Day.N}
				} else if kind == PausedReason {
					// the cycle paused after a birth (1.8 ⑩), read again: the
					// pause follows the feeding setting and a period start
					got = Exposure{Version: ModelVersion, Status: "not_applicable", Reason: PausedReason, ExposureDay: r.Day.N}
				} else if ok && ref.Same(r.Day) {
					// around the cycles already stored, which keep their days and
					// settings; whether the person can conceive is the setting now,
					// and new cycles are drawn with her fertility now
					got = conceiveWithFamily(cspec, seed, p.Who, ref.N, storedCycles(recs, ref, r.Day), in, familyRef(ref, kind))
				} else {
					got = Exposure{Version: ModelVersion, Status: "unknown", Reason: "exact_event_date_or_reference_unresolved"}
				}
				// a reason read again and kept as it was stored is not written again
				same := r.Result != nil && Redrawn[got.Reason] && r.Result.Status == got.Status && r.Result.Reason == got.Reason && r.Result.ExposureDay == got.ExposureDay
				if ongoing != "modeled_pregnancy_ongoing" && !same {
					frozen[r.ID] = got
				}
				x = &got
				recs[i].Result = x
			}
			if !r.Day.Same(now) || r.Day.N > now.N {
				continue
			}
			underway := latest != nil && !elapsed(latest, r.Day)
			if x.Implanted && !underway && !stoppedByEC(r, x) {
				// a frozen result keeps its days relative to its exposure: the
				// story's day numbers move when a past is attached before it
				shift := r.Day.N - x.ExposureDay
				y := *x
				// the pregnancy's settings are those of the cycle it ovulated in,
				// which may be the cycle after the exposure's
				y.Spec = x.ovulationSpec()
				y.OvulationDay, y.ImplantationDay, y.BirthDay = x.OvulationDay+shift, x.ImplantationDay+shift, x.BirthDay+shift
				pg := &Pregnancy{Since: Day{now.Axis, y.ImplantationDay}, BirthDay: Day{now.Axis, y.BirthDay}, Paternity: "unknown", ovulation: y.OvulationDay, start: Day{now.Axis, y.OvulationDay}, startModeled: true, gestDays: y.Spec.GestationDays}
				// the period it was due: the cycle's end on the result's days,
				// moved by the same shift (a past attached moves both alike)
				if due, ok := x.expectedPeriod(); ok {
					pg.expected = Day{now.Axis, due + shift}
				}
				// a late preterm birth moves the modeled birth (1.8 ⑧)
				preterm(pg, &y, y.Spec.GestationDays)
				y.BirthDay = pg.BirthDay.N
				// every exposure of its fertile window adds its partners, the
				// ones before it included (AC1 bodyTrackingModelPaternity reads
				// the whole record): after the last stated end and after the
				// term of the pregnancy it follows
				for j := freeFrom; j < i; j++ {
					e := recs[j]
					if e.Kind == "conception_exposure" && e.current() && e.Day.Same(now) && e.Day.N <= now.N &&
						(latest == nil || !latest.BirthDay.Same(e.Day) || e.Day.N >= latest.BirthDay.N) && inWindow(e, &y, pg.ovulation) {
						addPartners(pg, e)
					}
				}
				addPartners(pg, r)
				replace(pg, r.Day)
				st.Recovery, st.Recovering = false, nil // a new pregnancy ends the prior recovery
				modelX = &y
				continue
			}
			// a later exposure in the cycle of the model's pregnancy under way
			// adds its partners (AC1 bodyTrackingModelPaternity)
			if underway && !latest.Observed && inWindow(r, modelX, latest.ovulation) {
				addPartners(latest, r)
			}
		}
	}
	switch {
	case latest == nil:
	case latest.Observed:
		latest.KnownBy, latest.HiddenFrom = awareOf(latest.aware)
		if elapsed(latest, now) {
			latest.Stage = "modeled_birth_completed"
		}
		st.Pregnancy = latest
	default:
		latest.Stage = modelX.Stage(now.N)
		if latest.Stage != "future_modeled_potential" && latest.Stage != "modeled_pre_implantation" {
			st.Pregnancy = latest
		}
	}
	pregnant := st.Pregnancy != nil && st.Pregnancy.Stage != "modeled_birth_completed"
	if t.Cycle && p.Spec.CycleEnabled && !pregnant && now.Known() {
		// AC1: after a pregnancy ends (stated, or the model's term reached)
		// the cycle is unknown until a new period start follows it; an end
		// on another axis cannot be placed, so the cycle stays unknown
		// in story order: an end on another axis stays unplaced only until a
		// period start on now's axis follows it in the story
		ended, endedOK, unplaced := Day{}, false, false
		for _, r := range recs {
			if !r.current() || !seen(r.Day) {
				continue
			}
			switch {
			case r.Kind == "pregnancy_ended" && r.Day.Same(now):
				ended, endedOK = r.Day, true
			case r.Kind == "pregnancy_ended":
				unplaced = true
			case r.Kind == "period_start" && r.Day.Same(now) && unplaced:
				unplaced = false
				if !endedOK || r.Day.N > ended.N {
					// the end is before this period start in the story
					ended, endedOK = r.Day, true
				}
			}
		}
		if st.Pregnancy != nil && st.Pregnancy.Stage == "modeled_birth_completed" && (!endedOK || st.Pregnancy.BirthDay.N > ended.N) {
			ended, endedOK = st.Pregnancy.BirthDay, true
		}
		if termEnd.Same(now) && (!endedOK || termEnd.N > ended.N) {
			ended, endedOK = termEnd, true
		}
		// a cycle after an end is read from a period start after it, or from
		// the end of the pause after an observed birth (1.8 ⑩: the same start
		// the pregnancy model draws with)
		if ref, kind, ok := refFor(now); ok && !unplaced && ref.Same(now) && (!endedOK || ((kind == "observed_period_start" || kind == "model_postpartum_resume") && ref.N >= ended.N)) {
			// the cycles the pregnancy model draws, one day each (a range of
			// every possible length tells nothing); without a seed, the range
			// of every length
			c := EstimateCycle(p.Spec, ref.N, now.N)
			if seed != "" {
				c = cycleOn(p.Spec, seed, p.Who, ref.N, storedCycles(recs, ref, now), now.N, familyRef(ref, kind))
			}
			st.Cycle, st.CycleRef, st.RefKind = &c, ref, kind
		}
	}
	st.Facts = recs
	st.Tendency = tendencyOf(st, p)
	return st, newRef, frozen
}

// Refs are the name ids the state names: the person, her other names, the
// partners, parents, children and people who do not know a father in her
// facts and her pregnancy.
func (st State) Refs() []string {
	refs := append([]string{st.Who}, st.Joined...)
	if p := st.Pregnancy; p != nil {
		refs = append(refs, p.Candidates...)
		refs = append(refs, p.Unaware...)
		refs = append(refs, p.KnownBy...)
		refs = append(refs, p.HiddenFrom...)
	}
	for _, f := range st.Facts {
		refs = append(refs, f.Partners...)
		refs = append(refs, f.Candidates...)
		refs = append(refs, f.Unaware...)
		for _, a := range f.Aware {
			refs = append(refs, a.Who)
		}
		if f.Child != "" {
			refs = append(refs, f.Child)
		}
	}
	// (a birth's names come from these facts)
	return refs
}

// alignedRef is the model start kept, on the days the story numbers now
// (M-91). A frozen result keeps its days relative to its exposure, and the
// model start was kept on the days of the first result drawn after it; when
// a past is attached before them the story's day numbers move (+10 days),
// the first frozen exposure on the start's axis shows by how much, and the
// start moves with it, so the cycle read and the frozen result agree before
// and after the attach. With no frozen exposure on that axis it is kept.
func alignedRef(ref Day, recs []Record) Day {
	if !ref.Known() {
		return ref
	}
	for _, r := range recs {
		x := r.Result
		if r.Kind != "conception_exposure" || !r.current() || x == nil || !r.Day.Same(ref) ||
			x.Status != "evaluated" || x.Ref != ref.N {
			continue
		}
		return Day{ref.Axis, ref.N + r.Day.N - x.ExposureDay}
	}
	return ref
}

// unawareAfter is who does not know the father once r speaks of him: the
// people r names as not knowing, else (r names the same father, or none) the
// ones before; less the people r shows learning it. A father named again is
// no sign that anyone learned it.
//
// The same father named again with others not knowing adds them: [A] then
// [B] is [A, B] (M-16); only a learns lifts one. Another father starts over
// from the people r names.
func unawareAfter(before, fathers []string, r Record) []string {
	out := before
	switch {
	case r.Paternity != "" && !sameNames(fathers, r.Candidates):
		out = r.Unaware // another father: what was kept from whom was about the one before
	case len(r.Unaware) > 0:
		out = slices.Clone(before)
		for _, id := range r.Unaware {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	var kept []string
	for _, id := range out {
		if !slices.Contains(r.Learns, id) {
			kept = append(kept, id)
		}
	}
	return kept
}

// awareOf is who knows of a pregnancy and who does not or must not be
// told, each person by their latest row (by turn, then story order, as
// delivery dates a boundary): a knows at a turn after their unaware or
// hide_from puts them among those who know; on one turn the unaware or
// hide_from stands (a secret is kept when a turn says both).
func awareOf(rows []Aware) (known, hidden []string) {
	type last struct {
		turn  int
		knows bool
	}
	latest := map[string]last{}
	var order []string
	for _, a := range rows {
		if a.Who == "" || (a.Kind != "knows" && a.Kind != "unaware" && a.Kind != "hide_from") {
			continue
		}
		l, ok := latest[a.Who]
		if !ok {
			order = append(order, a.Who)
		}
		// a later turn decides; on one turn an unaware or hide_from stands
		// against a knows of that turn
		if !ok || a.Turn > l.turn || (a.Turn == l.turn && a.Kind != "knows") {
			latest[a.Who] = last{a.Turn, a.Kind == "knows"}
		}
	}
	for _, who := range order {
		if latest[who].knows {
			known = append(known, who)
		} else {
			hidden = append(hidden, who)
		}
	}
	return known, hidden
}

func sameNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, id := range a {
		if !slices.Contains(b, id) {
			return false
		}
	}
	return true
}

// sameDelivery: b is a twin of prev, born the same day or the next.
func sameDelivery(prev, b Birth) bool {
	return prev.Day.Same(b.Day) && b.Day.N >= prev.Day.N && b.Day.N-prev.Day.N <= 1
}
