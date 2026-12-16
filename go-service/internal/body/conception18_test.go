package body

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

var levelNames = []string{"none", "mild", "moderate", "severe"}

// T6: a trait as read is a pinned value, else the story's observation,
// else the value kept, else the default; nothing is made up.
func TestT6TraitPrecedence(t *testing.T) {
	for name, c := range map[string]struct {
		p    Person
		want string
	}{
		"pinned over observed":   {Person{Traits: Traits{Fertility: "subfertile", Pinned: []string{"fertility"}}, Observed: map[string]string{"fertility": "infertile"}}, "subfertile"},
		"observed over unpinned": {Person{Traits: Traits{Fertility: "subfertile"}, Observed: map[string]string{"fertility": "infertile"}}, "infertile"},
		"observed over default":  {Person{Observed: map[string]string{"fertility": "subfertile"}}, "subfertile"},
		"kept unpinned":          {Person{Traits: Traits{Fertility: "subfertile"}}, "subfertile"},
		"default: none made up":  {Person{}, ""},
		"an unknown observation": {Person{Observed: map[string]string{"fertility": "sterile"}}, ""},
		"pinned with no value":   {Person{Traits: Traits{Pinned: []string{"fertility"}}, Observed: map[string]string{"fertility": "infertile"}}, "infertile"},
	} {
		if got := EffectiveTrait(c.p, "fertility"); got != c.want {
			t.Fatalf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// T6: intensity as read: pinned > observed > drawn; a 1.7 kept value that
// differs from the draw is read as pinned (review B7).
func TestT6IntensityPrecedence(t *testing.T) {
	drawn := DrawIntensity("seed", "N1")
	if got := EffectiveIntensity("seed", "N1", Person{Who: "N1"}); got != drawn {
		t.Fatalf("nothing kept or observed: %+v, want the draw %+v", got, drawn)
	}
	// kept as drawn (1.7): the story's observation is read
	kept := drawn
	other := (drawn.Cramps + 2) % 4
	p := Person{Who: "N1", Intensity: &kept, Observed: map[string]string{"cramps": levelNames[other], "recovery_speed": "slow"}}
	if got := EffectiveIntensity("seed", "N1", p); got.Cramps != other || got.Recovery != 3 || got.Nausea != drawn.Nausea {
		t.Fatalf("kept as drawn, observed: %+v", got)
	}
	// edited by hand in 1.7 (differs from the draw, nothing pinned): kept
	edited := drawn
	edited.Cramps = (drawn.Cramps + 1) % 4
	p.Intensity = &edited
	if got := EffectiveIntensity("seed", "N1", p); got.Cramps != edited.Cramps {
		t.Fatalf("a 1.7 edit was overwritten by the story: %d, kept %d", got.Cramps, edited.Cramps)
	}
	// 1.8 pins: a pinned field holds; an unpinned one is no longer read as
	// a 1.7 edit, the observation holds over it
	edited.Nausea = (drawn.Nausea + 1) % 4
	p.Observed["nausea"] = levelNames[(drawn.Nausea+2)%4]
	p.Traits.Pinned = []string{"nausea"}
	if got := EffectiveIntensity("seed", "N1", p); got.Nausea != edited.Nausea || got.Cramps != other {
		t.Fatalf("pinned: %+v (kept %+v)", got, edited)
	}
	// a recovery speed kept as 0 (before 1.1.0-test.6) is no edit
	zero := drawn
	zero.Recovery = 0
	if got := EffectiveIntensity("seed", "N1", Person{Who: "N1", Intensity: &zero}); got.Recovery != drawn.Recovery {
		t.Fatalf("recovery 0: %+v", got)
	}
}

// T6: traits and observations change neither the model's start nor the
// cycle's reference (they are read on settings, never as records).
func TestT6TraitsKeepTheReference(t *testing.T) {
	plain := Person{Who: "N1", Spec: DefaultSpec()}
	set := plain
	set.Traits = Traits{Fertility: "infertile", Feeding: "formula", Fragility: "marked", Pinned: []string{"fertility"}}
	set.Observed = map[string]string{"fertility": "subfertile", "cramps": "severe"}
	// a record that is not an exposure (no pregnancy drawn to hide the cycle)
	recs := []Record{{ID: 1, Kind: "emergency_contraception", Day: day(30)}}
	a, refA, _ := Assess(on, "seed", plain, recs, day(40))
	b, refB, _ := Assess(on, "seed", set, recs, day(40))
	if refA != refB || !refA.Known() || a.CycleRef != b.CycleRef || a.RefKind != b.RefKind || a.RefKind != "model_initialization" {
		t.Fatalf("model start %v / %v, reference %v %s / %v %s", refA, refB, a.CycleRef, a.RefKind, b.CycleRef, b.RefKind)
	}
}

// T11: the 1.8 per-act factors, a condom's peak 0.784%, magic none.
func TestT11ContraceptionFactors(t *testing.T) {
	want := map[string]float64{"condom": 0.028, "pill": 0.015, "patch": 0.015, "withdrawal": 0.10, "injection": 0.008, "iud": 0.002, "implant": 0.0003, "magic": 0, "other": 0.03}
	if len(ContraceptionFactors) != len(want) {
		t.Fatalf("factors: %v", ContraceptionFactors)
	}
	for m, f := range want {
		if got, ok := ContraceptionFactors[m]; !ok || got != f {
			t.Fatalf("%s: %v, want %v", m, got, f)
		}
	}
	s := DefaultSpec()
	for m, peak := range map[string]float64{"condom": 0.00784, "magic": 0} {
		best := 0.0
		for d := 0; d < 40; d++ {
			in := exposureOn(d)
			in.Contraception, in.Method = "present", m
			best = math.Max(best, Conceive(s, "seed", "N1", 0, in).DayProbability)
		}
		if math.Abs(best-peak) > 1e-12 {
			t.Fatalf("%s peak %.6f, want %.6f", m, best, peak)
		}
	}
}

// T11: infertile (set or observed) is its own reason, read again: undone,
// the exposure is drawn.
func TestT11Infertile(t *testing.T) {
	base := Person{Who: "N1", Spec: DefaultSpec()}
	for name, p := range map[string]Person{
		"set":      {Who: "N1", Spec: DefaultSpec(), Traits: Traits{Fertility: "infertile"}},
		"observed": {Who: "N1", Spec: DefaultSpec(), Observed: map[string]string{"fertility": "infertile"}},
	} {
		recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 2, Kind: "conception_exposure", Day: day(12), Exposure: poss}}
		_, _, frozen := Assess(on, "seed", p, recs, day(20))
		x, ok := frozen[2]
		if !ok || x.Status != "not_applicable" || x.Reason != InfertileReason || !Redrawn[x.Reason] || x.Implanted {
			t.Fatalf("%s: %v %+v", name, ok, x)
		}
		// the observation rerolled away: drawn, and kept as drawn
		recs[1].Result = &x
		_, _, frozen = Assess(on, "seed", base, recs, day(20))
		if y, kept := frozen[2]; !kept || y.Status != "evaluated" || y.Reason != "" {
			t.Fatalf("%s undone: %v %+v", name, kept, y)
		}
	}
	// the world setting says she cannot conceive: its own (kept) reason
	never := Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Fertility: "infertile"}}
	never.Spec.CanConceive = false
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 2, Kind: "conception_exposure", Day: day(12), Exposure: poss}}
	if _, _, frozen := Assess(on, "seed", never, recs, day(20)); frozen[2].Reason != "explicit_exposure_or_world_setting" {
		t.Fatalf("cannot conceive: %+v", frozen[2])
	}
}

// T11: subfertile halves the viability of cycles drawn now; a stored cycle
// keeps its own, a kept result its outcome, Person.Spec is unchanged.
func TestT11Subfertile(t *testing.T) {
	usual := Person{Who: "N1", Spec: DefaultSpec()}
	sub := usual
	sub.Traits = Traits{Fertility: "subfertile"}
	if s, inf := conceptionSpec(sub); inf || s.Viability != usual.Spec.Viability*SubfertileViability || sub.Spec != DefaultSpec() {
		t.Fatalf("spec %+v infertile %v (kept %+v)", s, inf, sub.Spec)
	}
	for d := 8; d < 20; d++ {
		recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 2, Kind: "conception_exposure", Day: day(d), Exposure: poss}}
		_, _, a := Assess(on, "seed", usual, recs, day(30))
		_, _, b := Assess(on, "seed", sub, recs, day(30))
		if math.Abs(b[2].DayProbability-a[2].DayProbability*SubfertileViability) > 1e-15 || b[2].Spec.Viability != 0.2 {
			t.Fatalf("Day %d: %.6f vs %.6f (%+v)", d, b[2].DayProbability, a[2].DayProbability, b[2].Spec)
		}
	}
	// a cycle stored before is read with its own viability; a later one is
	// drawn halved; the kept result is not drawn again
	first := Conceive(DefaultSpec(), "seed", "N1", 0, exposureOn(5))
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)},
		{ID: 2, Kind: "conception_exposure", Day: day(5), Exposure: poss, Result: &first},
		{ID: 3, Kind: "conception_exposure", Day: day(first.CycleEnd - 1), Exposure: poss},
		{ID: 4, Kind: "conception_exposure", Day: day(first.CycleEnd + 1), Exposure: poss}}
	_, _, frozen := Assess(on, "seed", sub, recs, day(first.CycleEnd+2))
	if _, again := frozen[2]; again {
		t.Fatal("a kept result was drawn again")
	}
	if x := frozen[3]; x.CycleStart != first.CycleStart || x.Spec.Viability != DefaultSpec().Viability {
		t.Fatalf("stored cycle: %+v", x)
	}
	if x := frozen[4]; x.CycleStart != first.CycleEnd || x.Spec.Viability != 0.2 {
		t.Fatalf("cycle drawn now: %+v", x)
	}
}

// a modeled pregnancy drawn with its cycles, for the overdue checks
func drawnPregnancy(t *testing.T) (Exposure, int) {
	t.Helper()
	for i := 0; i < 2000; i++ {
		seed := fmt.Sprint("seed", i)
		for d := 8; d < 20; d++ {
			x := Conceive(DefaultSpec(), seed, "N1", 0, exposureOn(d))
			if due, ok := x.expectedPeriod(); x.Implanted && ok && due > x.ImplantationDay {
				return x, d
			}
		}
	}
	t.Fatal("no modeled pregnancy drawn")
	return Exposure{}, 0
}

func lateWord(st State) string {
	if st.Tendency == nil {
		return ""
	}
	for _, w := range st.Tendency.Words {
		if strings.HasPrefix(w, "late period") {
			return w
		}
	}
	return ""
}

// T11: the late period counts from the end of the cycle the ovulation fell
// in, the same after a past is attached before it; no pregnancy word.
func TestT11OverdueDays(t *testing.T) {
	x, d := drawnPregnancy(t)
	due, _ := x.expectedPeriod()
	p := Person{Who: "N1", Spec: DefaultSpec(), Intensity: &Intensity{2, 2, 2, 2, 2}}
	for _, move := range []int{0, 100} {
		recs := []Record{{ID: 1, Kind: "period_start", Day: day(move)},
			{ID: 2, Kind: "conception_exposure", Day: day(d + move), Exposure: poss, Result: &x}}
		for after, want := range map[int]string{0: "", 1: "late period: overdue by 1 day", 3: "late period: overdue by 3 days", 20: "late period: overdue by 20 days"} {
			st, _, _ := Assess(on, "seed", p, recs, day(due+after+move))
			if got := lateWord(st); got != want {
				t.Fatalf("moved %d, %d days after due: %q, want %q (%+v)", move, after, got, want, st.Tendency)
			}
			if st.Tendency == nil || !st.Tendency.CauseUnknown {
				t.Fatalf("moved %d: %+v", move, st.Tendency)
			}
			l := strings.ToLower(st.Tendency.Phase + " " + strings.Join(st.Tendency.Words, " "))
			for _, w := range []string{"pregnan", "baby", "birth", "conceiv", "fetus"} {
				if strings.Contains(l, w) {
					t.Fatalf("spoiler %q: %s", w, l)
				}
			}
		}
	}
}

// postpartum: a birth on Day 300, the cycle read on each day after it
func postpartumRecs(extra ...Record) []Record {
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 2, Kind: "pregnancy_confirmed", Day: day(40)},
		{ID: 3, Kind: "pregnancy_ended", Outcome: "birth", Day: day(300)}}
	return append(recs, extra...)
}

func resumeDay(t *testing.T, p Person, recs []Record) int {
	t.Helper()
	for n := 300; n <= 500; n++ {
		st, _, _ := Assess(on, "seed", p, recs, day(n))
		if st.Cycle != nil {
			if st.RefKind != "model_postpartum_resume" || st.CycleRef != day(n) {
				t.Fatalf("Day %d: the cycle comes back from %v %s", n, st.CycleRef, st.RefKind)
			}
			return n
		}
	}
	t.Fatal("the cycle never came back")
	return 0
}

// T11: the cycle pauses after an observed birth by the feeding setting;
// an exposure in the pause is read again; once it ends, the displayed
// cycle and the pregnancy model read the same start.
func TestT11PostpartumPause(t *testing.T) {
	for feeding, r := range map[string]Range{"formula": {42, 84}, "breastfeeding": {60, 180}, "": {60, 180}, "unknown": {60, 180}} {
		for _, seed := range []string{"seed", "s2", "s3"} {
			p := Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Feeding: feeding}}
			// keyed by the delivery's ordinal (the first birth), not its day
			want := 300 + integer(seed, "N1", "postpartum_resume.v1", 1, "resume_days", r.Min, r.Max)
			if want-300 < r.Min || want-300 > r.Max {
				t.Fatalf("%s: %d days", feeding, want-300)
			}
			if seed != "seed" {
				continue
			}
			resume := resumeDay(t, p, postpartumRecs())
			if resume != want {
				t.Fatalf("%q: resumes Day %d, want %d", feeding, resume, want)
			}
			// an exposure in the pause, and one after it
			recs := postpartumRecs(Record{ID: 4, Kind: "conception_exposure", Day: day(resume - 1), Exposure: poss},
				Record{ID: 5, Kind: "conception_exposure", Day: day(resume + 3), Exposure: poss})
			st, _, frozen := Assess(on, "seed", p, recs, day(resume+3))
			if x := frozen[4]; x.Status != "not_applicable" || x.Reason != PausedReason || !Redrawn[x.Reason] {
				t.Fatalf("%q in the pause: %+v", feeding, x)
			}
			if x := frozen[5]; x.Status != "evaluated" || x.Ref != resume || st.CycleRef != day(resume) || st.RefKind != "model_postpartum_resume" {
				t.Fatalf("%q after the pause: model %+v, cycle %v %s", feeding, x, st.CycleRef, st.RefKind)
			}
			// the same cycle on both: the cycle shown is the model's
			if c := CycleOn(p.Spec, "seed", "N1", resume, nil, resume+3); st.Cycle == nil || *st.Cycle != c || frozen[5].CycleStart != resume {
				t.Fatalf("%q: shown %+v, model's %+v / %+v", feeding, st.Cycle, c, frozen[5])
			}
		}
	}
	p := Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Feeding: "formula"}}
	// an observed period start ends the pause at once (formula: 42 days at least)
	recs := postpartumRecs(Record{ID: 4, Kind: "period_start", Day: day(320)}, Record{ID: 5, Kind: "conception_exposure", Day: day(325), Exposure: poss})
	st, _, frozen := Assess(on, "seed", p, recs, day(325))
	if x := frozen[5]; x.Status != "evaluated" || x.Ref != 320 || st.RefKind != "observed_period_start" || st.CycleRef != day(320) {
		t.Fatalf("a period start in the pause: %+v, cycle %v %s", x, st.CycleRef, st.RefKind)
	}
	// a birth undated or on another axis: no pause is read
	for name, b := range map[string]Day{"undated": {}, "another axis": {"calendar", 300}} {
		recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 3, Kind: "pregnancy_ended", Outcome: "birth", Day: b},
			{ID: 4, Kind: "conception_exposure", Day: day(310), Exposure: poss}}
		st, _, frozen := Assess(on, "seed", p, recs, day(310))
		if x := frozen[4]; x.Reason == PausedReason || st.RefKind == "model_postpartum_resume" {
			t.Fatalf("%s: %+v %s", name, x, st.RefKind)
		}
	}
	// a modeled birth alone never resumes the cycle
	recs = []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 2, Kind: "conception_exposure", Day: day(11), Exposure: poss, Result: implanted(11, 12, 20, 278)}}
	for _, n := range []int{279, 400, 600} {
		st, _, _ := Assess(on, "seed", p, recs, day(n))
		if st.Pregnancy == nil || st.Pregnancy.Stage != "modeled_birth_completed" || st.Cycle != nil || st.RefKind == "model_postpartum_resume" {
			t.Fatalf("Day %d after a modeled birth: %+v cycle %+v %s", n, st.Pregnancy, st.Cycle, st.RefKind)
		}
	}
}

// G2 fix 2: an exposure the settings or the story say cannot conceive is
// kept as such in the postpartum pause too, never read again: enabling
// conception and a period start after it leave it as it was.
func TestT11ExplicitInPause(t *testing.T) {
	for name, c := range map[string]struct {
		never bool
		in    func(*ExposureInput)
	}{
		"cannot conceive": {true, func(*ExposureInput) {}},
		"not conceiving":  {false, func(i *ExposureInput) { i.Classification = "not_potentially_conceiving" }},
		"incompatible":    {false, func(i *ExposureInput) { i.Compatibility = "incompatible" }},
	} {
		p := Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Feeding: "formula"}}
		p.Spec.CanConceive = !c.never
		in := poss
		c.in(&in)
		// Day 310 is in the pause (formula: 42 days at least after Day 300)
		recs := postpartumRecs(Record{ID: 4, Kind: "conception_exposure", Day: day(310), Exposure: in})
		_, _, frozen := Assess(on, "seed", p, recs, day(310))
		x, ok := frozen[4]
		if !ok || x.Status != "not_applicable" || x.Reason != "explicit_exposure_or_world_setting" || Redrawn[x.Reason] {
			t.Fatalf("%s in the pause: %v %+v", name, ok, x)
		}
		// replayed with conception enabled and a period start before it
		p.Spec.CanConceive = true
		again := append(postpartumRecs(Record{ID: 6, Kind: "period_start", Day: day(305)}), Record{ID: 4, Kind: "conception_exposure", Day: day(310), Exposure: in, Result: &x})
		st, _, frozen := Assess(on, "seed", p, again, day(320))
		if y, redrawn := frozen[4]; redrawn {
			t.Fatalf("%s: drawn again %+v", name, y)
		}
		if got := st.Facts[4].Result; got != &x {
			t.Fatalf("%s: kept %+v, was %+v", name, got, x)
		}
	}
}

// G2 fix 3: the pause's length is keyed by the delivery's ordinal: a past
// attached before the birth moves the resume by the same days and keeps
// the cycles stored from it; twins across midnight are one delivery; a
// later birth is the second.
func TestT11PauseShiftInvariant(t *testing.T) {
	p := Person{Who: "N1", Spec: DefaultSpec()}
	draw := func(ordinal int) int {
		return integer("seed", "N1", "postpartum_resume.v1", ordinal, "resume_days", 60, 180)
	}
	resume := resumeDay(t, p, postpartumRecs())
	if resume != 300+draw(1) {
		t.Fatalf("resumes Day %d, want %d", resume, 300+draw(1))
	}
	recs := postpartumRecs(Record{ID: 4, Kind: "conception_exposure", Day: day(resume + 3), Exposure: poss})
	_, _, frozen := Assess(on, "seed", p, recs, day(resume+3))
	x := frozen[4]
	if x.Status != "evaluated" || x.Ref != resume || len(x.Cycles) == 0 || x.CycleEnd <= resume+4 {
		t.Fatalf("after the pause: %+v", x)
	}
	// 50 earlier days attached: every day and now move by 50
	const move = 50
	var shifted []Record
	for _, r := range recs {
		r.Day.N += move
		shifted = append(shifted, r)
	}
	shifted[3].Result = &x
	shifted = append(shifted, Record{ID: 5, Kind: "conception_exposure", Day: day(resume + 4 + move), Exposure: poss})
	st, _, frozen := Assess(on, "seed", p, shifted, day(resume+4+move))
	if st.CycleRef != day(resume+move) || st.RefKind != "model_postpartum_resume" {
		t.Fatalf("shifted: cycle %v %s, want Day %d", st.CycleRef, st.RefKind, resume+move)
	}
	if _, again := frozen[4]; again {
		t.Fatal("the kept result was drawn again")
	}
	if len(storedCycles(st.Facts, day(resume+move), day(resume+4+move))) == 0 {
		t.Fatal("the stored cycle was lost after the shift")
	}
	if y := frozen[5]; y.Status != "evaluated" || y.CycleStart != resume+move || y.CycleEnd != x.CycleEnd+move {
		t.Fatalf("same cycle after the shift: %+v (kept %d~%d)", y, x.CycleStart, x.CycleEnd)
	}
	// twins across midnight: one delivery, the first
	if got := resumeDay(t, p, postpartumRecs(Record{ID: 4, Kind: "pregnancy_ended", Outcome: "birth", Day: day(301)})); got != 301+draw(1) {
		t.Fatalf("twins resume Day %d, want %d", got, 301+draw(1))
	}
	// a later birth: the second delivery
	second := postpartumRecs(Record{ID: 4, Kind: "pregnancy_ended", Outcome: "birth", Day: day(700)})
	got := 0
	for n := 700; n <= 900 && got == 0; n++ {
		if st, _, _ := Assess(on, "seed", p, second, day(n)); st.Cycle != nil {
			if st.RefKind != "model_postpartum_resume" || st.CycleRef != day(n) {
				t.Fatalf("Day %d: %v %s", n, st.CycleRef, st.RefKind)
			}
			got = n
		}
	}
	if got != 700+draw(2) {
		t.Fatalf("second birth resumes Day %d, want %d", got, 700+draw(2))
	}
}

// S4 (Gate 2 blocker): the pause's ordinal counts deliveries by the rule
// the births' delivery is read with: a pregnancy confirmed between two
// births a day apart makes the second another delivery (ordinal 2, as its
// own delivery id); midnight twins with nothing between stay the first,
// also after a past is attached before them.
func TestT11PauseDeliveryBoundary(t *testing.T) {
	p := Person{Who: "N1", Spec: DefaultSpec()}
	draw := func(ordinal int) int {
		return integer("seed", "N1", "postpartum_resume.v1", ordinal, "resume_days", 60, 180)
	}
	if draw(1) == draw(2) {
		t.Skip("the two ordinals draw the same length with this seed")
	}
	resumeFrom := func(recs []Record, from int) int {
		for n := from; n <= from+250; n++ {
			if st, _, _ := Assess(on, "seed", p, recs, day(n)); st.Cycle != nil {
				if st.RefKind != "model_postpartum_resume" || st.CycleRef != day(n) {
					t.Fatalf("Day %d: %v %s", n, st.CycleRef, st.RefKind)
				}
				return n
			}
		}
		t.Fatal("the cycle never came back")
		return 0
	}
	for _, confirmed := range []int{300, 301} {
		recs := postpartumRecs(Record{ID: 4, Kind: "pregnancy_confirmed", Day: day(confirmed)},
			Record{ID: 5, Kind: "pregnancy_ended", Outcome: "birth", Day: day(301)})
		st, _, _ := Assess(on, "seed", p, recs, day(301))
		if len(st.Births) != 2 || st.Births[0].of == st.Births[1].of {
			t.Fatalf("confirmed Day %d: births %+v are not two deliveries", confirmed, st.Births)
		}
		if got := resumeFrom(recs, 301); got != 301+draw(2) {
			t.Fatalf("confirmed Day %d: resumes Day %d, want %d (ordinal 2)", confirmed, got, 301+draw(2))
		}
	}
	// midnight twins, nothing between: one delivery, the first, shifted too
	for _, move := range []int{0, 50} {
		var recs []Record
		for _, r := range postpartumRecs(Record{ID: 4, Kind: "pregnancy_ended", Outcome: "birth", Day: day(301)}) {
			r.Day.N += move
			recs = append(recs, r)
		}
		st, _, _ := Assess(on, "seed", p, recs, day(301+move))
		if len(st.Births) != 2 || st.Births[0].of != st.Births[1].of {
			t.Fatalf("+%d twins: births %+v", move, st.Births)
		}
		if got := resumeFrom(recs, 301+move); got != 301+move+draw(1) {
			t.Fatalf("+%d twins: resumes Day %d, want %d (ordinal 1)", move, got, 301+move+draw(1))
		}
	}
	// S3 (review):an exposure between the births with a frozen implanted
	// result is a modeled pregnancy: the Day 301 birth is the second delivery
	// in Births and in the pause alike; stopped by emergency contraception it
	// is not, and the births stay twins
	x := Exposure{Version: ModelVersion, Status: "evaluated", Implanted: true, ExposureDay: 300,
		OvulationDay: 300, ImplantationDay: 300, BirthDay: 300 + DefaultSpec().GestationDays}
	recs := postpartumRecs(Record{ID: 4, Kind: "conception_exposure", Day: day(300), Exposure: poss, Result: &x},
		Record{ID: 5, Kind: "pregnancy_ended", Outcome: "birth", Day: day(301)})
	st, _, _ := Assess(on, "seed", p, recs, day(301))
	if len(st.Births) != 2 || st.Births[0].of == st.Births[1].of {
		t.Fatalf("frozen implanted exposure: births %+v are not two deliveries", st.Births)
	}
	if got := resumeFrom(recs, 301); got != 301+draw(2) {
		t.Fatalf("frozen implanted exposure: resumes Day %d, want %d (ordinal 2)", got, 301+draw(2))
	}
	y := x
	y.Implanted = false
	recs[3].Result = &y
	st, _, _ = Assess(on, "seed", p, recs, day(301))
	if len(st.Births) != 2 || st.Births[0].of != st.Births[1].of {
		t.Fatalf("not implanted: births %+v", st.Births)
	}
	if got := resumeFrom(recs, 301); got != 301+draw(1) {
		t.Fatalf("not implanted: resumes Day %d, want %d (ordinal 1)", got, 301+draw(1))
	}
}

// G2 fix 4: a now on another axis does not lift the pause of an exposure:
// the pause is read on the exposure's own axis.
func TestT11PauseOtherAxisNow(t *testing.T) {
	rel := func(n int) Day { return Day{"relative", n} }
	p := Person{Who: "N1", Spec: DefaultSpec()}
	recs := []Record{{ID: 1, Kind: "period_start", Day: rel(0)},
		{ID: 2, Kind: "pregnancy_ended", Outcome: "birth", Day: rel(300)},
		{ID: 3, Kind: "conception_exposure", Day: rel(305), Exposure: poss}}
	_, _, frozen := Assess(on, "seed", p, recs, Day{"calendar", 20000})
	x, ok := frozen[3]
	if !ok || x.Status != "not_applicable" || x.Reason != PausedReason {
		t.Fatalf("read with a calendar now: %v %+v", ok, x)
	}
	recs[2].Result = &x
	st, _, _ := Assess(on, "seed", p, recs, rel(310))
	if got := st.Facts[2].Result; got == nil || got.Reason != PausedReason {
		t.Fatalf("read with a relative now: %+v", got)
	}
	// after the pause, a later exposure is drawn from its end
	resume := 300 + integer("seed", "N1", "postpartum_resume.v1", 1, "resume_days", 60, 180)
	recs = append(recs, Record{ID: 4, Kind: "conception_exposure", Day: rel(resume + 3), Exposure: poss})
	st, _, frozen = Assess(on, "seed", p, recs, rel(resume+3))
	if y := frozen[4]; y.Status != "evaluated" || y.Ref != resume || st.RefKind != "model_postpartum_resume" {
		t.Fatalf("after the pause: %+v %s", y, st.RefKind)
	}
	if got := st.Facts[2].Result; got == nil || got.Reason != PausedReason {
		t.Fatalf("Day 305 after the pause: %+v", got)
	}
}

// G2 fix 5: a reason read again and unchanged is not written again; once it
// no longer holds, the new result is.
func TestT11RedrawnNotRewritten(t *testing.T) {
	// infertile
	inf := Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Fertility: "infertile"}}
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 2, Kind: "conception_exposure", Day: day(12), Exposure: poss}}
	_, _, frozen := Assess(on, "seed", inf, recs, day(20))
	x, ok := frozen[2]
	if !ok || x.Reason != InfertileReason {
		t.Fatalf("first read: %v %+v", ok, x)
	}
	recs[1].Result = &x
	st, _, frozen := Assess(on, "seed", inf, recs, day(20))
	if _, again := frozen[2]; again || st.Facts[1].Result == nil || st.Facts[1].Result.Reason != InfertileReason {
		t.Fatalf("second read: written %v, fact %+v", again, st.Facts[1].Result)
	}
	if _, _, frozen = Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, recs, day(20)); frozen[2].Status != "evaluated" {
		t.Fatalf("infertility undone: %+v", frozen[2])
	}
	// the postpartum pause
	p := Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Feeding: "formula"}}
	recs = postpartumRecs(Record{ID: 4, Kind: "conception_exposure", Day: day(310), Exposure: poss})
	_, _, frozen = Assess(on, "seed", p, recs, day(310))
	x, ok = frozen[4]
	if !ok || x.Reason != PausedReason {
		t.Fatalf("first read in the pause: %v %+v", ok, x)
	}
	recs[3].Result = &x
	st, _, frozen = Assess(on, "seed", p, recs, day(310))
	if _, again := frozen[4]; again || st.Facts[3].Result == nil || st.Facts[3].Result.Reason != PausedReason {
		t.Fatalf("second read in the pause: written %v, fact %+v", again, st.Facts[3].Result)
	}
	// a period start before it ends the pause: written as drawn
	ended := append(postpartumRecs(Record{ID: 6, Kind: "period_start", Day: day(305)}), recs[3])
	if _, _, frozen = Assess(on, "seed", p, ended, day(310)); frozen[4].Status != "evaluated" || frozen[4].Ref != 305 {
		t.Fatalf("pause ended: %+v", frozen[4])
	}
}
