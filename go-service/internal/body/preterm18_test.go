package body

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"testing"
)

// T11 (1.8 ⑧): the term's day drawn in 37w0d–42w6d for every new pregnancy,
// a late preterm birth (34w–36w) with the complications setting on, its
// warning signs from 30w, and a slower recovery after an observed preterm
// birth. The model never makes a loss: a preterm birth moves only the
// modeled birth day.

func f64(v float64) *float64 { return &v }

// grid is n uniform draws spread over [0,1).
func grid(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = (float64(i) + .5) / float64(n)
	}
	return out
}

// weekOf is the gestational week of a birth that many days after the
// ovulation (40w0d = 266).
func weekOf(days int) int { return (days + 14) / 7 }

// modeledDrawn is a frozen modeled result (exposure Day 11, ovulation 12,
// implantation 20) with its term draws, the birth drawn with them.
func modeledDrawn(g int, term, pre, preDay float64) *Exposure {
	s := DefaultSpec()
	s.GestationDays = g
	x := implanted(11, 12, 20, 12+termDays(g, term))
	x.Spec = s
	x.TermDraw, x.PretermDraw, x.PretermDayDraw = f64(term), f64(pre), f64(preDay)
	return x
}

func modeledRecs(x *Exposure, shift int) []Record {
	return []Record{{ID: 1, Kind: "period_start", Day: day(0 + shift)},
		{ID: 2, Kind: "conception_exposure", Day: day(11 + shift), Exposure: poss, Partners: []string{"N2"}, Result: x}}
}

func loads(kind string, days ...int) []Load {
	var out []Load
	for _, d := range days {
		out = append(out, Load{Day: day(d), Kind: kind})
	}
	return out
}

var warnWords = regexp.MustCompile(`tightenings that come and go|needs to rest more`)

func TestSameDeliveryDayBounds(t *testing.T) {
	prev := Birth{Day: day(300)}
	for _, tc := range []struct {
		day  int
		want bool
	}{
		{100, false},
		{299, false},
		{300, true},
		{301, true},
		{302, false},
	} {
		if got := sameDelivery(prev, Birth{Day: day(tc.day)}); got != tc.want {
			t.Errorf("sameDelivery for day %d after day %d = %t, want %t", tc.day, prev.Day.N, got, tc.want)
		}
	}
}

// 1. The term weeks 37..42 by 10/20/30/25/12/3%, every day of 37w0d–42w6d.
func TestT11TermDistribution(t *testing.T) {
	want := map[int]float64{37: .10, 38: .20, 39: .30, 40: .25, 41: .12, 42: .03}
	// the mapping itself, on an even grid, and the seeded draw
	for name, us := range map[string][]float64{"grid": grid(6000), "seeded": func() []float64 {
		var out []float64
		for i := range 6000 {
			u, _ := random("seed", fmt.Sprint("N", i), "term_test", 0, "term", 0)
			out = append(out, u)
		}
		return out
	}()} {
		count := map[int]int{}
		days := map[int]bool{}
		for _, u := range us {
			d := termDays(humanGestation, u)
			if d < 245 || d > 286 {
				t.Fatalf("%s: u %.4f gives %d days", name, u, d)
			}
			count[weekOf(d)]++
			days[d] = true
		}
		tol := .002
		if name == "seeded" {
			tol = .02
		}
		for w, p := range want {
			if got := float64(count[w]) / float64(len(us)); math.Abs(got-p) > tol {
				t.Fatalf("%s: week %d %.4f, want %.2f", name, w, got, p)
			}
		}
		if name == "grid" && len(days) != 42 {
			t.Fatalf("not every day of 37w0d–42w6d: %d days", len(days))
		}
	}
	// a term not human varies around itself, never 266
	sum := 0
	for _, u := range grid(6000) {
		d := termDays(150, u)
		if d < 138 || d > 161 {
			t.Fatalf("150-day term: %d", d)
		}
		sum += d
	}
	// the table's mean is 39w3d (263.3 days, -2.7 from 266): 148.5 scaled
	if mean := float64(sum) / 6000; math.Abs(mean-150) > 3 {
		t.Fatalf("150-day term mean %.2f", mean)
	}
	// drawn with every implanted result, the birth placed by it; the
	// settings' GestationDays kept as set
	for _, g := range []int{266, 150} {
		s := DefaultSpec()
		s.GestationDays = g
		lo, hi := scaledDays(g, -21), scaledDays(g, 20)
		n := 0
		for i := 0; n < 200 && i < 400; i++ {
			for d := 0; d < 30; d++ {
				x := Conceive(s, fmt.Sprint("s", i), "N1", 0, exposureOn(d))
				if !x.Implanted {
					continue
				}
				n++
				if x.TermDraw == nil || x.PretermDraw == nil || x.PretermDayDraw == nil {
					t.Fatalf("no term draws: %+v", x)
				}
				if term := x.BirthDay - x.OvulationDay; term != termDays(g, *x.TermDraw) || term < lo || term > hi || x.Spec.GestationDays != g {
					t.Fatalf("g %d: term %d (%d..%d) %+v", g, term, lo, hi, x)
				}
			}
		}
		if n < 200 {
			t.Fatalf("g %d: only %d implanted", g, n)
		}
	}
	// a confirmed pregnancy's term is drawn and kept; a term kept before 1.8
	// (no draw) keeps its 266 days
	p := Person{Who: "N1", Spec: DefaultSpec()}
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 2, Kind: "pregnancy_confirmed", Day: day(40)}}
	st, _, frozen := Assess(on, "seed", p, recs, day(50))
	k := frozen[2]
	if k.Status != TermStatus || k.TermDraw == nil || k.PretermDraw == nil || k.PretermDayDraw == nil || k.Spec.GestationDays != 266 ||
		st.Pregnancy.BirthDay != day(40+termDays(266, *k.TermDraw)) {
		t.Fatalf("confirmed term: %+v %+v", k, st.Pregnancy)
	}
	recs[1].Result = &Exposure{Version: ModelVersion, Status: TermStatus, ExposureDay: 40, Spec: Spec{GestationDays: 266}}
	if st, _, again := Assess(on, "seed", p, recs, day(50)); st.Pregnancy.BirthDay != day(306) || len(again) != 0 {
		t.Fatalf("a term kept before 1.8 moved: %+v %v", st.Pregnancy, again)
	}
	// a modeled result kept before 1.8 keeps its birth day
	if st, _, _ := Assess(on, "seed", p, modeledRecs(implanted(11, 12, 20, 278), 0), day(100)); st.Pregnancy.BirthDay != day(278) {
		t.Fatalf("a modeled result kept before 1.8 moved: %+v", st.Pregnancy)
	}
}

// 2. Complications off (the default): no preterm birth and no warning,
// whatever the constitution and loads.
func TestT11ComplicationsOffDefault(t *testing.T) {
	x := modeledDrawn(266, .5, .001, .5)
	term := day(12 + termDays(266, .5))
	for _, c := range []string{"", "off"} {
		p := Person{Who: "N1", Spec: DefaultSpec(), Intensity: &Intensity{2, 2, 2, 3, 2},
			Traits: Traits{Fragility: "marked", Complications: c}, Loads: loads("strain", 30, 40, 50, 60, 70)}
		for _, n := range []int{12 + 215, 12 + 250, 12 + 260} {
			st, _, _ := Assess(on, "seed", p, modeledRecs(x, 0), day(n))
			if st.Pregnancy == nil || st.Pregnancy.BirthDay != term || st.Pregnancy.pretermWarn {
				t.Fatalf("%q day %d: %+v", c, n, st.Pregnancy)
			}
			if tn := st.Tendency; tn != nil && warnWords.MatchString(strings.Join(tn.Words, ",")) {
				t.Fatalf("%q day %d: warning %v", c, n, tn.Words)
			}
		}
	}
}

// pretermAt reads whether the modeled birth moved to the candidate day.
func pretermAt(t *testing.T, p Person, x *Exposure, shift, now int) bool {
	t.Helper()
	st, _, _ := Assess(on, "seed", p, modeledRecs(x, shift), day(now+shift))
	if st.Pregnancy == nil {
		t.Fatalf("no pregnancy on Day %d", now+shift)
	}
	cand := day(12 + shift + pretermDays(266, *x.PretermDayDraw))
	term := day(12 + shift + termDays(266, *x.TermDraw))
	switch st.Pregnancy.BirthDay {
	case cand:
		return true
	case term:
		return false
	}
	t.Fatalf("birth %v, neither candidate %v nor term %v", st.Pregnancy.BirthDay, cand, term)
	return false
}

// 3. The three tiers: constitution × loads, the ceiling, the weeks 34..36.
func TestT11PretermTiers(t *testing.T) {
	const preDay = .5 // 36w0d: 238 days after the ovulation
	cand := 12 + pretermDays(266, preDay)
	if cand != 12+238 {
		t.Fatalf("candidate %d", cand)
	}
	// loads inside the pregnancy, before the candidate day
	at := func(n int) []int {
		var out []int
		for i := range n {
			out = append(out, 30+10*i)
		}
		return out
	}
	for _, c := range []struct {
		name      string
		fragility string
		ls        []Load
		prob      float64
	}{
		{"none", "", nil, .06},
		{"none set", "none", nil, .06},
		{"mild", "mild", nil, .09},
		{"marked", "marked", nil, .15},
		{"strain", "", loads("strain", at(1)...), .06 * 1.3},
		{"injury", "", loads("injury", at(1)...), .06 * 1.3},
		{"strain ×2 rest", "", append(loads("strain", 30, 40), loads("rest", 50)...), .06 * 1.3 * 1.3 * .8},
		{"strain ×5 capped ×3", "", loads("strain", at(5)...), .18},
		{"rest ×4 floored ×.5", "", loads("rest", at(4)...), .03},
		{"marked × 3 capped .45", "marked", loads("strain", at(6)...), .45},
	} {
		p := Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Fragility: c.fragility, Complications: "on"}, Loads: c.ls}
		below := modeledDrawn(266, .5, c.prob-.001, preDay)
		above := modeledDrawn(266, .5, c.prob+.001, preDay)
		if !pretermAt(t, p, below, 0, cand+5) || pretermAt(t, p, above, 0, cand+5) {
			t.Fatalf("%s: chance not %.4f", c.name, c.prob)
		}
	}
	// the ceiling: never certain, the highest risk included
	p := Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Fragility: "marked", Complications: "on"}, Loads: loads("strain", at(10)...)}
	if pretermAt(t, p, modeledDrawn(266, .5, .46, preDay), 0, cand+5) {
		t.Fatal("above the .45 ceiling")
	}
	// the weeks 34/35/36 by 15/30/55%, never before 34w
	count := map[int]int{}
	for _, u := range grid(6000) {
		d := pretermDays(humanGestation, u)
		if d < 224 || d > 244 {
			t.Fatalf("u %.4f: preterm %d days", u, d)
		}
		count[weekOf(d)]++
	}
	for w, want := range map[int]float64{34: .15, 35: .30, 36: .55} {
		if got := float64(count[w]) / 6000; math.Abs(got-want) > .002 {
			t.Fatalf("week %d: %.4f want %.2f", w, got, want)
		}
	}
	if len(count) != 3 {
		t.Fatalf("weeks %v", count)
	}
}

// 3. Loads are not retroactive: only those before the candidate day count;
// removing one restores the term; an earlier pregnancy's never leak; a past
// attached before moves the birth by the same days.
func TestT11PretermNonRetroactive(t *testing.T) {
	const preDay = .2 // 35w
	cand := 12 + pretermDays(266, preDay)
	x := modeledDrawn(266, .5, .17, preDay) // marked .15 < .17 < .195 with one strain
	base := Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Fragility: "marked", Complications: "on"}}
	with := func(d int) Person {
		p := base
		p.Loads = loads("strain", d)
		return p
	}
	if pretermAt(t, base, x, 0, cand+5) {
		t.Fatal("no load: preterm")
	}
	if !pretermAt(t, with(cand-1), x, 0, cand+5) {
		t.Fatal("a load the day before the candidate: no preterm")
	}
	for _, d := range []int{cand, cand + 1} {
		if pretermAt(t, with(d), x, 0, cand+5) {
			t.Fatalf("a load on Day %d (candidate %d) moved the birth back", d, cand)
		}
	}
	// a load not reached yet does not count; reached, it does
	if pretermAt(t, with(cand-1), x, 0, cand-2) || !pretermAt(t, with(cand-1), x, 0, cand-1) {
		t.Fatal("a load counted before it was reached")
	}
	// a load before the pregnancy's start does not count
	if pretermAt(t, with(5), x, 0, cand+5) {
		t.Fatal("a load before the pregnancy counted")
	}
	// attached past: every day +50, the birth +50
	if !pretermAt(t, Person{Who: "N1", Spec: DefaultSpec(), Traits: base.Traits, Loads: loads("strain", cand-1+50)}, x, 50, cand+5) {
		t.Fatal("shifted: no preterm")
	}
	// an earlier pregnancy's loads never reach a later one
	first := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 2, Kind: "pregnancy_confirmed", Day: day(40)},
		{ID: 3, Kind: "pregnancy_ended", Day: day(300), Outcome: "birth"}}
	second := modeledDrawn(266, .5, .17, preDay)
	second.ExposureDay, second.OvulationDay, second.ImplantationDay = 411, 412, 420
	second.BirthDay = 412 + termDays(266, .5)
	recs := append(first, Record{ID: 4, Kind: "conception_exposure", Day: day(411), Exposure: poss, Result: second})
	c2 := 412 + pretermDays(266, preDay)
	for name, c := range map[string]struct {
		ls   []Load
		want int
	}{
		"earlier only":   {loads("strain", 100, 150, 200, 250, 299, 300), second.BirthDay},
		"this one's own": {loads("strain", 100, 150, 450), c2},
	} {
		p := base
		p.Loads = c.ls
		st, _, _ := Assess(on, "seed", p, recs, day(c2+5))
		if st.Pregnancy == nil || st.Pregnancy.BirthDay != day(c.want) {
			t.Fatalf("%s: %+v, want birth %d", name, st.Pregnancy, c.want)
		}
	}
}

var lossWords = regexp.MustCompile(`(?i)miscarr|stillb|loss|death|dead|died|disab`)

// 3. A modeled preterm birth stays modeled: never observed, never a loss,
// no birth or recovery recorded.
func TestT11PretermStaysModeled(t *testing.T) {
	x := modeledDrawn(266, .5, .001, .5)
	cand := 12 + pretermDays(266, .5)
	p := Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Complications: "on"}}
	for _, n := range []int{cand - 1, cand, cand + 30} {
		st, _, _ := Assess(on, "seed", p, modeledRecs(x, 0), day(n))
		pg := st.Pregnancy
		if pg == nil || pg.Observed || pg.BirthDay != day(cand) || len(st.Births) != 0 || st.Recovering != nil {
			t.Fatalf("Day %d: %+v births %v recovering %+v", n, pg, st.Births, st.Recovering)
		}
		if want := map[bool]string{false: "modeled_implanted_pregnancy", true: "modeled_birth_completed"}[n >= cand]; pg.Stage != want {
			t.Fatalf("Day %d: stage %s", n, pg.Stage)
		}
		l := strings.Join(Lines([]State{st}, ids), "\n")
		if !strings.Contains(l, "[modeled") || lossWords.MatchString(l) {
			t.Fatalf("Day %d: %s", n, l)
		}
	}
	// over every draw, the birth is a modeled term or a late preterm day
	for _, u := range grid(200) {
		y := modeledDrawn(266, u, u, u)
		st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec(), Traits: Traits{Fragility: "marked", Complications: "on"}, Loads: loads("strain", 30, 40, 50)}, modeledRecs(y, 0), day(400))
		if d := st.Pregnancy.BirthDay.N - 12; st.Pregnancy.Observed || d < 224 || d > 286 || st.Pregnancy.Stage != "modeled_birth_completed" {
			t.Fatalf("u %.3f: %+v", u, st.Pregnancy)
		}
	}
}

// 4. Warning signs from 30w0d, complications on and the risk at least twice
// the base; seven words at most; no pregnancy word when no one knows.
func TestT11PretermWarning(t *testing.T) {
	x := modeledDrawn(266, .99, .99, .5) // no preterm birth: the term late
	read := func(p Person, n int) *Tendency {
		st, _, _ := Assess(on, "seed", p, modeledRecs(x, 0), day(12+n))
		return st.Tendency
	}
	warned := func(tn *Tendency) bool { return tn != nil && warnWords.MatchString(strings.Join(tn.Words, ",")) }
	person := func(fragility, comp string, in Intensity, ls []Load) Person {
		return Person{Who: "N1", Spec: DefaultSpec(), Intensity: &in, Traits: Traits{Fragility: fragility, Complications: comp}, Loads: ls}
	}
	mid := Intensity{2, 2, 2, 2, 2}
	for _, c := range []struct {
		name string
		p    Person
		want bool
	}{
		{"marked ×2.5", person("marked", "on", mid, nil), true},
		{"mild ×1.5", person("mild", "on", mid, nil), false},
		{"mild + 2 strain ×2.5", person("mild", "on", mid, loads("strain", 40, 50)), true},
		{"strain ×3 = 2.197", person("", "on", mid, loads("strain", 40, 50, 60)), true},
		{"strain ×2 = 1.69", person("", "on", mid, loads("strain", 40, 50)), false},
		{"marked, off", person("marked", "off", mid, nil), false},
		{"marked, unset", person("marked", "", mid, nil), false},
		{"marked, no discomfort", person("marked", "on", Intensity{2, 2, 2, 0, 2}, nil), false},
	} {
		if warned(read(c.p, 195)) {
			t.Fatalf("%s: warned at 29w6d", c.name)
		}
		if got := warned(read(c.p, 196)); got != c.want {
			t.Fatalf("%s: warned %v at 30w0d", c.name, got)
		}
	}
	// a load after now does not warn yet
	if late := person("mild", "on", mid, loads("strain", 40, 12+250)); warned(read(late, 200)) {
		t.Fatal("a load not reached warned")
	}
	// seven words at most, no pregnancy word, at every level
	for _, in := range []Intensity{{1, 1, 1, 1, 2}, {2, 2, 2, 2, 2}, {3, 3, 3, 3, 3}, {0, 3, 0, 3, 2}, {3, 0, 3, 1, 2}} {
		for n := 196; n < 260; n += 3 {
			tn := read(person("marked", "on", in, nil), n)
			if !warned(tn) || len(tn.Words) > maxWords || !tn.CauseUnknown {
				t.Fatalf("%+v day %d: %+v", in, n, tn)
			}
			if all := strings.ToLower(tn.Phase + " " + strings.Join(tn.Words, " ")); forbidden.MatchString(all) {
				t.Fatalf("%+v day %d: spoiler %q", in, n, all)
			}
		}
	}
	// a term not human: from 30w scaled (150 days: 111)
	y := modeledDrawn(150, .99, .99, .5)
	for n, want := range map[int]bool{110: false, 111: true} {
		st, _, _ := Assess(on, "seed", person("marked", "on", mid, nil), modeledRecs(y, 0), day(12+n))
		if got := warned(st.Tendency); got != want {
			t.Fatalf("150-day term, day %d: %v", n, got)
		}
	}
}

// 5b. Twins recorded one by one: the second child of the same delivery (the
// same day or past midnight) keeps the delivery's preterm reading; the
// recovery counts from the delivery's last child. A birth that is not the
// same delivery is read on its own (P2-6, 6.3 ultra audit).
func TestT11PretermTwinRecovery(t *testing.T) {
	in := Intensity{2, 2, 2, 2, 2}
	p := Person{Who: "N1", Spec: DefaultSpec(), Intensity: &in}
	words := func(st State) string {
		if st.Tendency == nil {
			return "none"
		}
		switch strings.Join(st.Tendency.Words, ",") {
		case strings.Join(in.words(birthEarlyWords), ","):
			return "early"
		case strings.Join(in.words(birthMidWords), ","):
			return "mid"
		}
		return "other"
	}
	// a modeled start, the first child on 12+235 (35w): 16 days after the
	// delivery is "early" at speed 2 only when read as preterm (16 < 14×1.4)
	for _, confirmed := range []bool{false, true} {
		for _, gap := range []int{0, 1} {
			recs := modeledRecs(modeledDrawn(266, .5, .99, .5), 0)
			if confirmed {
				recs = append(recs, Record{ID: 3, Kind: "pregnancy_confirmed", Day: day(20)})
			}
			recs = append(recs,
				Record{ID: 4, Kind: "pregnancy_ended", Day: day(12 + 235), Outcome: "birth"},
				Record{ID: 5, Kind: "pregnancy_ended", Day: day(12 + 235 + gap), Outcome: "birth"})
			st, _, _ := Assess(on, "seed", p, recs, day(12+235+gap+16))
			if len(st.Births) != 2 || st.Births[1].of != st.Births[0].of {
				t.Fatalf("confirmed %v gap %d: not one delivery: %+v", confirmed, gap, st.Births)
			}
			if st.Recovering == nil || !st.Recovering.preterm || st.Recovering.Ended != day(12+235+gap) || words(st) != "early" {
				t.Fatalf("confirmed %v gap %d: twin lost the preterm recovery: %+v %s", confirmed, gap, st.Recovering, words(st))
			}
		}
	}
	// negative: a later birth not of the same delivery (two days on) is read
	// on its own, with no modeled start: not preterm
	recs := append(modeledRecs(modeledDrawn(266, .5, .99, .5), 0),
		Record{ID: 4, Kind: "pregnancy_ended", Day: day(12 + 235), Outcome: "birth"},
		Record{ID: 5, Kind: "pregnancy_ended", Day: day(12 + 237), Outcome: "birth"})
	if st, _, _ := Assess(on, "seed", p, recs, day(12+237+16)); st.Recovering == nil || st.Recovering.preterm || words(st) != "mid" {
		t.Fatalf("a birth two days on read as the preterm delivery: %+v %s", st.Recovering, words(st))
	}
	// negative: a later pregnancy confirmed and born at term (a confirmation
	// gives no gestational age): not preterm
	recs = append(modeledRecs(modeledDrawn(266, .5, .99, .5), 0),
		Record{ID: 4, Kind: "pregnancy_ended", Day: day(12 + 235), Outcome: "birth"},
		Record{ID: 5, Kind: "pregnancy_confirmed", Day: day(12 + 400)},
		Record{ID: 6, Kind: "pregnancy_ended", Day: day(12 + 600), Outcome: "birth"})
	if st, _, _ := Assess(on, "seed", p, recs, day(12+600+16)); st.Recovering == nil || st.Recovering.preterm || words(st) != "mid" {
		t.Fatalf("a later term birth read as preterm: %+v %s", st.Recovering, words(st))
	}
}

// 5. An observed birth before 37w slows the recovery one step; at term
// it does not. The gestational age is known only from a modeled start: a
// pregnancy known from its confirmation alone is never read as preterm.
func TestT11PretermRecovery(t *testing.T) {
	// a modeled start (ovulation Day 12, implanted Day 20), confirmed or
	// not; the birth observed on 12+235 (35w) or 12+266 (40w); read 12 to
	// 20 days after the birth
	stage := func(speed, born, after int, confirmed bool) string {
		in := Intensity{2, 2, 2, 2, speed}
		p := Person{Who: "N1", Spec: DefaultSpec(), Intensity: &in}
		recs := modeledRecs(modeledDrawn(266, .5, .99, .5), 0)
		if confirmed {
			recs = append(recs, Record{ID: 3, Kind: "pregnancy_confirmed", Day: day(20)})
		}
		recs = append(recs, Record{ID: 4, Kind: "pregnancy_ended", Day: day(12 + born), Outcome: "birth"})
		st, _, _ := Assess(on, "seed", p, recs, day(12+born+after))
		if st.Recovering == nil || st.Recovering.preterm != (born < 245) || st.Tendency == nil {
			t.Fatalf("speed %d born %d confirmed %v: %+v %+v", speed, born, confirmed, st.Recovering, st.Tendency)
		}
		switch strings.Join(st.Tendency.Words, ",") {
		case strings.Join(in.words(birthEarlyWords), ","):
			return "early"
		case strings.Join(in.words(birthMidWords), ","):
			return "mid"
		}
		return "other"
	}
	for _, c := range []struct {
		speed, after  int
		term, preterm string
	}{
		{1, 12, "mid", "early"},   // fast → usual: 12 < 14×1, not < 14×.7
		{2, 16, "mid", "early"},   // usual → slow: 16 < 14×1.4, not < 14
		{3, 16, "early", "early"}, // slow stays slow
		{3, 20, "mid", "mid"},
		{0, 16, "mid", "early"}, // not drawn yet: usual → slow
	} {
		for _, confirmed := range []bool{false, true} {
			if got := stage(c.speed, 266, c.after, confirmed); got != c.term {
				t.Fatalf("speed %d, term birth, day %d, confirmed %v: %s", c.speed, c.after, confirmed, got)
			}
			if got := stage(c.speed, 235, c.after, confirmed); got != c.preterm {
				t.Fatalf("speed %d, preterm birth, day %d, confirmed %v: %s", c.speed, c.after, confirmed, got)
			}
		}
	}
	// a confirmation alone gives no gestational age: confirmed 200 days
	// before the birth (a full term confirmed at ~11w) is not preterm, and
	// the usual speed keeps its usual stages
	in := Intensity{2, 2, 2, 2, 2}
	p := Person{Who: "N1", Spec: DefaultSpec(), Intensity: &in}
	recs := []Record{{ID: 1, Kind: "pregnancy_confirmed", Day: day(100)},
		{ID: 2, Kind: "pregnancy_ended", Day: day(300), Outcome: "birth"}}
	st, _, _ := Assess(on, "seed", p, recs, day(316))
	if st.Recovering == nil || st.Recovering.preterm || st.Tendency == nil ||
		strings.Join(st.Tendency.Words, ",") != strings.Join(in.words(birthMidWords), ",") {
		t.Fatalf("confirmation-only birth read as preterm: %+v %+v", st.Recovering, st.Tendency)
	}
}
