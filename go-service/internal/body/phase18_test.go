package body

import (
	"regexp"
	"strings"
	"testing"
)

// 1.8 S2 (①②③): gestational and postpartum weeks and the cycle phase on
// the fact lines, the tendency words, their attribution, and both budgets.

func ids(id string) string { return id }

// T1: gestational weeks from a modeled start, trimesters, and none for a
// pregnancy counted from its confirmation or a term not human.
func TestGestWeekAndTrimester(t *testing.T) {
	pg := Pregnancy{start: day(100), startModeled: true}
	for d, want := range map[int]int{0: 2, 83: 13, 97: 15, 181: 27, 196: 30} {
		if w, ok := GestWeek(pg, day(100+d)); !ok || w != want {
			t.Fatalf("day %d: week %d %v, want %d", d, w, ok, want)
		}
	}
	for w, want := range map[int]string{2: "1st", 13: "1st", 14: "2nd", 27: "2nd", 28: "3rd", 41: "3rd"} {
		if got := Trimester(w); got != want {
			t.Fatalf("week %d: %s, want %s", w, got, want)
		}
	}
	human := pg
	human.gestDays = humanGestation
	if w, ok := GestWeek(human, day(150)); !ok || w != 9 {
		t.Fatalf("266-day term: %d %v", w, ok)
	}
	other := pg
	other.gestDays = 150
	for name, c := range map[string]struct {
		pg  Pregnancy
		now Day
	}{
		"confirmed only": {Pregnancy{Observed: true, start: day(100)}, day(150)},
		"before start":   {pg, day(99)},
		"another axis":   {pg, Day{"calendar", 150}},
		"term not human": {other, day(150)},
	} {
		if w, ok := GestWeek(c.pg, c.now); ok {
			t.Fatalf("%s: week %d", name, w)
		}
	}
	// a modeled pregnancy drawn with a term not human has no week on its line;
	// the human term has
	for g, want := range map[int]bool{150: false, humanGestation: true} {
		x := implanted(11, 12, 20, 278)
		x.Spec = DefaultSpec()
		x.Spec.GestationDays = g
		recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 2, Kind: "conception_exposure", Day: day(11), Exposure: poss, Result: x}}
		st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, recs, day(60))
		l := strings.Join(Lines([]State{st}, ids), "\n")
		if got := strings.Contains(l, "gestational week 8, 1st trimester"); got != want || (!want && strings.Contains(l, "trimester")) {
			t.Fatalf("term %d: %s", g, l)
		}
	}
}

// T2: the week after a birth counts from the birth, not a later recovery.
func TestPostpartumWeek(t *testing.T) {
	ep := &RecoveryEpisode{Outcome: "birth", Ended: day(300), Started: day(315)}
	for d, want := range map[int]int{0: 1, 20: 3, 41: 6} {
		if w, ok := PostpartumWeek(ep, day(300+d)); !ok || w != want {
			t.Fatalf("day %d: week %d %v, want %d", d, w, ok, want)
		}
	}
	for name, c := range map[string]struct {
		ep  *RecoveryEpisode
		now Day
	}{
		"none":         {nil, day(310)},
		"loss":         {&RecoveryEpisode{Outcome: "loss", Ended: day(300)}, day(310)},
		"before":       {ep, day(299)},
		"another axis": {ep, Day{"calendar", 310}},
	} {
		if w, ok := PostpartumWeek(c.ep, c.now); ok {
			t.Fatalf("%s: week %d", name, w)
		}
	}
	recs := []Record{{ID: 1, Kind: "pregnancy_confirmed", Day: day(100)},
		{ID: 2, Kind: "pregnancy_ended", Day: day(300), Outcome: "birth", Visibility: "public"},
		{ID: 3, Kind: "recovery_started", Day: day(315), Visibility: "public"}}
	st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, recs, day(320))
	if l := strings.Join(Lines([]State{st}, ids), "\n"); !strings.Contains(l, "[story fact, public]: recovering; postpartum week 3\n") {
		t.Fatalf("recovery line: %s", l)
	}
}

var forbidden = regexp.MustCompile(`pregnan|baby|birth|womb|conception|trimester|gestation`)

// T3: calculated numbers only under modeled tags, a pregnancy no one knows
// of never named one in its tendency, a private birth's week never on a
// public recovery line, a hidden pregnancy's tendency kept from whom it is.
func TestModeledNumbersAndSecrets(t *testing.T) {
	p := Person{Who: "N1", Spec: DefaultSpec(), Intensity: &Intensity{2, 2, 2, 2, 2}}
	model := []Record{{ID: 1, Kind: "period_start", Day: day(0)},
		{ID: 2, Kind: "conception_exposure", Day: day(11), Exposure: poss, Result: implanted(11, 12, 20, 278)}}
	confirmed := append(model[:2:2], Record{ID: 3, Kind: "pregnancy_confirmed", Day: day(30), Visibility: "private"})
	tagged := regexp.MustCompile(`gestational week \d+, (1st|2nd|3rd) trimester \(modeled, not known to anyone\)`)
	digit := regexp.MustCompile(`\d|week`)
	checked := 0
	for _, recs := range [][]Record{model, confirmed} {
		for now := 20; now < 278; now += 7 {
			st, _, _ := Assess(on, "seed", p, recs, day(now))
			for _, l := range Lines([]State{st}, ids) {
				if strings.Contains(l, "gestational week") {
					checked++
					if !strings.HasPrefix(l, "- body N1 [modeled, private, not known to anyone]: ") && !tagged.MatchString(l) {
						t.Fatalf("Day %d: a week outside a modeled tag: %s", now, l)
					}
				}
			}
			if tn := st.Tendency; tn != nil && tn.ofPregnancy && digit.MatchString(tn.Phase) {
				t.Fatalf("Day %d: calculated time in the tendency: %+v", now, tn)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no gestational week given")
	}
	st, _, _ := Assess(on, "seed", p, confirmed, day(60))
	if l := Lines([]State{st}, ids); !strings.Contains(l[0], "pregnancy confirmed Day 30; modeled term ends Day 278 (modeled, not known to anyone); gestational week 8, 1st trimester (modeled, not known to anyone)") {
		t.Fatalf("observed with a modeled start: %v", l)
	}
	st, _, _ = Assess(on, "seed", p, model, day(60))
	if l := Lines([]State{st}, ids); !strings.HasPrefix(l[0], "- body N1 [modeled, private, not known to anyone]: pregnancy since Day 20, modeled birth Day 278, gestational week 8, 1st trimester") {
		t.Fatalf("modeled: %v", l)
	}
	// a confirmation only: the weeks since it, no gestational week
	only := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, {ID: 2, Kind: "pregnancy_confirmed", Day: day(40)}}
	for now, want := range map[int]string{45: "", 47: "; confirmed 1 week ago", 75: "; confirmed 5 weeks ago"} {
		st, _, _ := Assess(on, "seed", p, only, day(now))
		l := Lines([]State{st}, ids)[0]
		if strings.Contains(l, "gestational") || (want == "" && strings.Contains(l, " ago")) || (want != "" && !strings.Contains(l, want)) {
			t.Fatalf("Day %d: %s", now, l)
		}
	}
	// the model's term reached: no week
	done := State{Who: "N1", Now: day(300), Pregnancy: &Pregnancy{Observed: true, Stage: "modeled_birth_completed", Since: day(30), BirthDay: day(278), Paternity: "unknown", start: day(12), startModeled: true}}
	if l := Lines([]State{done}, ids)[0]; strings.Contains(l, "week") {
		t.Fatalf("term reached: %s", l)
	}

	// CauseUnknown: no pregnancy word in its phase or words, at any level
	seen := 0
	for _, in := range []Intensity{{0, 0, 0, 0, 2}, {1, 1, 1, 1, 2}, {2, 2, 2, 2, 2}, {3, 3, 3, 3, 2}, {0, 3, 0, 3, 2}, {3, 0, 3, 0, 2}} {
		q := p
		q.Intensity = &in
		for now := 12; now < 278; now++ {
			st, _, _ := Assess(on, "seed", q, model, day(now))
			tn := st.Tendency
			if tn == nil || !tn.CauseUnknown {
				continue
			}
			seen++
			if all := strings.ToLower(tn.Phase + " " + strings.Join(tn.Words, " ")); forbidden.MatchString(all) {
				t.Fatalf("Day %d %+v: %q", now, in, all)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no modeled pregnancy tendency read")
	}

	// a private birth on a public recovery line: no week
	rec := func(birth, recovery string, born Day) string {
		st := State{Who: "N1", Now: day(320), Recovery: true, RecoveryVisibility: recovery,
			Recovering: &RecoveryEpisode{Outcome: "birth", Ended: day(300), Started: day(305)},
			Births:     []Birth{{Day: born, Visibility: birth, Paternity: "unknown"}}}
		return Lines([]State{st}, ids)[0]
	}
	for _, c := range []struct {
		birth, recovery string
		born            Day
		week            bool
	}{
		{"private", "public", day(300), false},
		{"", "public", day(300), false},
		{"public", "public", day(300), true},
		{"private", "private", day(300), true},
		{"public", "private", day(300), true},
		{"public", "public", day(250), false}, // no birth of that day
	} {
		if l := rec(c.birth, c.recovery, c.born); strings.Contains(l, "postpartum week") != c.week {
			t.Fatalf("birth %s, recovery %s, born %v: %s", c.birth, c.recovery, c.born, l)
		}
	}
	twins := State{Who: "N1", Now: day(320), Recovery: true, RecoveryVisibility: "public",
		Recovering: &RecoveryEpisode{Outcome: "birth", Ended: day(300)},
		Births:     []Birth{{Day: day(300), Visibility: "public"}, {Day: day(300), Visibility: "private"}}}
	if l := Lines([]State{twins}, ids)[0]; strings.Contains(l, "postpartum week") {
		t.Fatalf("a private twin: %s", l)
	}
	// twins across midnight, read from the records: a private twin on Day
	// 300, a public one on Day 301 (the recovery's end); a public recovery
	// line tells no week, a private one does
	for vis, week := range map[string]bool{"public": false, "private": true} {
		recs := []Record{{ID: 1, Kind: "pregnancy_confirmed", Day: day(100)},
			{ID: 2, Kind: "pregnancy_ended", Day: day(300), Outcome: "birth", Visibility: "private"},
			{ID: 3, Kind: "pregnancy_ended", Day: day(301), Outcome: "birth", Visibility: "public"},
			{ID: 4, Kind: "recovery_started", Day: day(315), Visibility: vis}}
		st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, recs, day(320))
		if len(st.Births) != 2 || st.Births[0].of != st.Births[1].of || st.Recovering == nil || st.Recovering.Ended != day(301) {
			t.Fatalf("midnight twins: %+v %+v", st.Births, st.Recovering)
		}
		l := strings.Join(Lines([]State{st}, ids), "\n")
		if !strings.Contains(l, "[story fact, "+vis+"]: recovering") || strings.Contains(l, "; postpartum week") != week {
			t.Fatalf("midnight twins, %s recovery: %s", vis, l)
		}
	}

	// a hidden observed pregnancy: its tendency line is kept from him too
	name := func(id string) string { return map[string]string{"N1": "소연", "NM": "민호"}[id] }
	hidden := []Record{{ID: 1, Kind: "period_start", Day: day(0)},
		{ID: 2, Kind: "pregnancy_confirmed", Day: day(40), Visibility: "private",
			Aware: []Aware{{Kind: "knows", Who: "N1", Turn: 1}, {Kind: "hide_from", Who: "NM", Turn: 1}}}}
	st, _, _ = Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, hidden, day(100))
	if l := TendencyLines([]State{st}, name); len(l) != 2 || !strings.Contains(l[1], "[felt by her]: early pregnancy — ") || !strings.HasSuffix(l[1], " | unaware, hide from: 민호") {
		t.Fatalf("hidden pregnancy tendency: %v", l)
	}
	told := append(hidden[:2:2], Record{ID: 3, Kind: "pregnancy_confirmed", Day: day(50), Aware: []Aware{{Kind: "knows", Who: "NM", Turn: 4}}})
	st, _, _ = Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, told, day(100))
	if l := TendencyLines([]State{st}, name); len(l) != 2 || strings.Contains(l[1], "hide from") {
		t.Fatalf("told: %v", l)
	}
}

// T4: mood follows the premenstrual level; none drops the words and says
// so once, severe marks them; seven words at most in every group.
func TestMoodWordsAndWordCap(t *testing.T) {
	if (Intensity{PMS: 3}).level("mood") != 3 || (Intensity{PMS: 0, Cramps: 3}).level("mood") != 0 {
		t.Fatal("mood is not the premenstrual level")
	}
	none := strings.Join(Intensity{0, 0, 0, 0, 2}.words(menstrualWords), "|")
	if none != "no cramps|fatigue|low energy|steady mood" {
		t.Fatalf("none: %s", none)
	}
	strong := Intensity{3, 3, 3, 3, 2}
	for _, c := range []struct {
		ws   []tword
		want []string
	}{
		{menstrualWords, []string{"shorter temper when the cramps are bad (strong)", "wants rest and comfort (strong)", "cramps (strong)"}},
		{premenstrualWords, []string{"more easily hurt or tearful (strong)"}},
		{veryEarlyWords, []string{"emotions closer to the surface (strong)"}},
		{earlyWords, []string{"emotions closer to the surface (strong)", "nausea makes her short-tempered (strong)"}},
		{lateWords, []string{"restless and uneasy (strong)", "tires and gets frustrated easily (strong)"}},
		{birthEarlyWords, []string{"tearful, up-and-down days (strong)"}},
	} {
		got := strings.Join(strong.words(c.ws), "|")
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Fatalf("%q not in %s", w, got)
			}
		}
	}
	if got := strings.Join(Intensity{2, 2, 0, 2, 2}.words(earlyWords), "|"); strings.Contains(got, "short-tempered") || strings.Count(got, "no nausea") != 1 {
		t.Fatalf("no nausea: %s", got)
	}
	// late: no birth named; no loss mood word
	for _, w := range lateWords {
		if strings.Contains(w.text, "birth") {
			t.Fatalf("late word names birth: %+v", w)
		}
	}
	for _, w := range append(append([]tword(nil), lossEarlyWords...), lossLateWords...) {
		if w.kind == "mood" {
			t.Fatalf("loss mood word: %+v", w)
		}
	}
	// every group fits whole, at every level
	groups := map[string][]tword{"menstrual": menstrualWords, "follicular": follicularWords, "ovulatory": ovulatoryWords, "luteal": lutealWords,
		"premenstrual": premenstrualWords, "very early": veryEarlyWords, "early": earlyWords, "mid": midWords, "late": lateWords,
		"recovery": recoveryWords, "birth early": birthEarlyWords, "birth mid": birthMidWords, "birth late": birthLateWords,
		"loss early": lossEarlyWords, "loss late": lossLateWords}
	levels := []int{0, 1, 2, 3}
	for name, g := range groups {
		if len(g) > maxWords {
			t.Fatalf("%s: %d words", name, len(g))
		}
		for _, a := range levels {
			for _, b := range levels {
				for _, c := range levels {
					for _, d := range levels {
						if n := len(Intensity{a, b, c, d, 2}.words(g)); n > maxWords {
							t.Fatalf("%s at %d%d%d%d: %d words", name, a, b, c, d, n)
						}
					}
				}
			}
		}
	}
	// the early weeks with a late period
	p := Person{Who: "N1", Spec: DefaultSpec(), Intensity: &strong}
	model := []Record{{ID: 1, Kind: "period_start", Day: day(0)},
		{ID: 2, Kind: "conception_exposure", Day: day(11), Exposure: poss, Result: implanted(11, 12, 20, 278)}}
	late := 0
	for now := 20; now < 12+84; now++ {
		st, _, _ := Assess(on, "seed", p, model, day(now))
		if tn := st.Tendency; tn != nil && tn.CauseUnknown {
			if len(tn.Words) > maxWords {
				t.Fatalf("Day %d: %d words %v", now, len(tn.Words), tn.Words)
			}
			if strings.Contains(strings.Join(tn.Words, ","), "late period") {
				late++
			}
		}
	}
	if late == 0 {
		t.Fatal("no late period read")
	}
	// Either: each group whole and within the cap
	either := 0
	for d := 0; d < 120; d++ {
		tn := phaseOn(t, d, &strong)
		if tn == nil || !tn.Either {
			continue
		}
		for _, w := range tn.Words {
			name, rest, ok := strings.Cut(strings.TrimPrefix(w, "if "), ": ")
			want := strong.words(phaseWords[name])
			if !ok || rest != strings.Join(want, ", ") || len(want) > maxWords {
				t.Fatalf("Day %d group %q", d, w)
			}
			either++
		}
	}
	if either == 0 {
		t.Fatal("no Either read")
	}
}

// T5: six people with long names at their longest stages, every tail and
// the pending line: both sections stay within their own 3,000 and drop no
// one, and the last person's secret stays on her lines.
func TestBodyBudgetsSixPeople(t *testing.T) {
	long := map[string]string{
		"P1": "Seraphina Valentine", "P2": "Anastasia Moonbrook", "P3": "Evangeline Ashworth",
		"P4": "Gwendolyn Thornfield", "P5": "Rosalind Blackwood", "P6": "Isadora Fairweather",
		"FA": "Maximilian Ravencroft", "FB": "Bartholomew Sinclair", "FC": "Cornelius Whitmore", "KID": "Ophelia Ravencroft",
	}
	name := func(id string) string { return long[id] }
	strong := Intensity{3, 3, 3, 3, 2}
	person := Person{Spec: DefaultSpec(), Intensity: &strong}
	observed := func(who string, start Day, modeled bool) State {
		return State{Who: who, Now: day(200), Pregnancy: &Pregnancy{Observed: true, Stage: "observed", Since: day(30), BirthDay: day(278), Visibility: "private",
			Paternity: "candidates", Candidates: []string{"FA", "FB"}, Unaware: []string{"FC"},
			KnownBy: []string{who, "FA"}, HiddenFrom: []string{"FB", "FC"}, start: start, startModeled: modeled}}
	}
	p1 := observed("P1", day(12), true)
	p2 := State{Who: "P2", Now: day(60), Pregnancy: &Pregnancy{Stage: "modeled_implanted_pregnancy", Since: day(20), BirthDay: day(278),
		Paternity: "candidates", Candidates: []string{"FA", "FB"}, start: day(12), startModeled: true}}
	p3 := State{Who: "P3", Now: day(200), Recovery: true, RecoveryVisibility: "public",
		Recovering: &RecoveryEpisode{Outcome: "birth", Ended: day(190)},
		Births:     []Birth{{Day: day(190), Child: "KID", Visibility: "public", Paternity: "candidates", Candidates: []string{"FA", "FB"}, Unaware: []string{"FC"}}}}
	p4 := State{Who: "P4", Now: day(200), Species: "highland moon elf", CycleRef: day(181), RefKind: "observed_period_start",
		Cycle: &Cycle{Status: "estimated", CycleDay: Range{20, 20}, FertilePossible: true, NextPeriod: Range{209, 209}, Ovulation: Range{195, 195}, Fertile: Range{190, 195}, PeriodDays: 5}}
	p5 := observed("P5", day(100), false)
	p5.Pregnancy.Since, p5.Pregnancy.BirthDay = day(100), day(366)
	p6 := observed("P6", day(12), true)
	states := []State{p1, p2, p3, p4, p5, p6}
	for i := range states {
		person.Who = states[i].Who
		states[i].Tendency = tendencyOf(states[i], person)
	}
	states[0].Pending = true
	tn := &Tendency{Phase: "menstrual or luteal or premenstrual (cycle day 20~23 or 25~28 or 1~3)", Either: true}
	for _, n := range []string{"menstrual", "luteal", "premenstrual"} {
		tn.Words = append(tn.Words, "if "+n+": "+strings.Join(strong.words(phaseWords[n]), ", "))
	}
	states[3].Tendency = tn
	for i, st := range states {
		if st.Tendency == nil {
			t.Fatalf("person %d has no tendency", i+1)
		}
	}
	if !strings.Contains(states[1].Tendency.Phase, "early") || !strings.Contains(strings.Join(states[1].Tendency.Words, ","), "late period") ||
		!strings.HasPrefix(states[2].Tendency.Phase, "after the birth") {
		t.Fatalf("not the longest stages: %+v %+v", states[1].Tendency, states[2].Tendency)
	}
	hide := " | unaware, hide from: Bartholomew Sinclair, Cornelius Whitmore"
	runes := func(l []string) int {
		n := 0
		for _, x := range l {
			n += len([]rune(x)) + 1
		}
		return n
	}
	kept := func(l []string, prefix string) []string {
		var out []string
		for _, id := range []string{"P1", "P2", "P3", "P4", "P5", "P6"} {
			for _, x := range l {
				if strings.HasPrefix(x, prefix+name(id)+" ") {
					out = append(out, id)
					break
				}
			}
		}
		return out
	}

	facts := Lines(states, name)
	used := len([]rune(Header)) + 1 + runes(facts)
	if used > Budget || facts[0] != PendingLine || len(kept(facts, "- body ")) != 6 {
		t.Fatalf("facts: %d chars, kept %v\n%s", used, kept(facts, "- body "), strings.Join(facts, "\n"))
	}
	all := strings.Join(facts, "\n")
	for _, tail := range []string{"gestational week 28, 3rd trimester (modeled, not known to anyone)", ", gestational week 8, 1st trimester",
		"recovering; postpartum week 2", "; phase luteal", "; confirmed 14 weeks ago"} {
		if !strings.Contains(all, tail) {
			t.Fatalf("tail %q missing:\n%s", tail, all)
		}
	}
	if last := facts[len(facts)-1]; !strings.HasPrefix(last, "- body Isadora Fairweather ") || !strings.HasSuffix(last, hide) {
		t.Fatalf("last person's secret: %s", last)
	}
	// 1.7's lines: the same without the 1.8 tails
	old := regexp.MustCompile(`; gestational week \d+, \w+ trimester \(modeled, not known to anyone\)|, gestational week \d+, \w+ trimester|; confirmed \d+ weeks? ago|; postpartum week \d+|; phase \w+`)
	before := len([]rune(Header)) + 1 + len([]rune(old.ReplaceAllString(all, ""))) + 1
	t.Logf("Lines: %d of %d chars (1.7 form %d), %d lines, 6 of 6 people", used, Budget, before, len(facts))

	tend := TendencyLines(states, name)
	tused := runes(tend)
	if tused > TendencyBudget || tend[0] != TendencyHeader || len(kept(tend, "- body tendency ")) != 6 {
		t.Fatalf("tendencies: %d chars, kept %v\n%s", tused, kept(tend, "- body tendency "), strings.Join(tend, "\n"))
	}
	if last := tend[len(tend)-1]; !strings.HasPrefix(last, "- body tendency Isadora Fairweather ") || !strings.HasSuffix(last, hide) {
		t.Fatalf("last person's tendency secret: %s", last)
	}
	if !strings.Contains(tend[1], "hide from") || strings.Contains(tend[2], "hide from") {
		t.Fatalf("hide marks: %s / %s", tend[1], tend[2])
	}
	t.Logf("TendencyLines: %d of %d chars, %d lines, 6 of 6 people", tused, TendencyBudget, len(tend))
}
