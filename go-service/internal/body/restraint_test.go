package body

import (
	"strings"
	"testing"
)

// 1.10 first-encounter restraint: a calculated line is background, a routine
// cycle day carries no period wording, and a person just met gets no
// calculated tendency, counted from her own first record (not the chat's
// first turn). Observed facts, an active period, a pregnancy, a recovery and
// the story's constitution stay as they were.

func TestRestraintHeaderSaysBackground(t *testing.T) {
	for _, want := range []string{"silent background continuity", "never force or invent menstruation", "naturally relevant or the story shows it", "known to no one"} {
		if !strings.Contains(Header, want) {
			t.Fatalf("header lacks %q: %s", want, Header)
		}
	}
	if len([]rune(Header))+1 >= Budget/4 {
		t.Fatalf("header takes too much of the section: %d of %d", len([]rune(Header)), Budget)
	}
}

// A model-started cycle (a person never seen bleeding) on every day of two
// cycles: a routine day has no period word at all; a period day, a possible
// one or the days before the next keep the period wording as before.
func TestRestraintRoutineCycleLineHasNoPeriodWording(t *testing.T) {
	p := Person{Who: "N1", Spec: DefaultSpec(), Ref: day(0)}
	quiet, loud := 0, 0
	for d := 0; d < 60; d++ {
		st, _, _ := Assess(on, "seed", p, nil, day(d))
		c := st.Cycle
		if c == nil || c.Status != "estimated" {
			t.Fatalf("Day %d: no cycle %+v", d, c)
		}
		l := Lines([]State{st}, func(id string) string { return id })
		if len(l) != 1 {
			t.Fatalf("Day %d: %v", d, l)
		}
		routine := !c.Menstruation && !c.MenstruationPossible && c.NextPeriod.Min-d > premenstrualDays
		if routine != quietCycle(st, c) {
			t.Fatalf("Day %d: quiet %v, want %v (%+v)", d, quietCycle(st, c), routine, c)
		}
		if routine {
			quiet++
			if strings.Contains(l[0], "period") || !strings.Contains(l[0], "next cycle starts ") || !strings.Contains(l[0], "; phase ") {
				t.Fatalf("Day %d routine line: %s", d, l[0])
			}
			continue
		}
		loud++
		if !strings.Contains(l[0], "; period ") || !strings.Contains(l[0], "; next period ") {
			t.Fatalf("Day %d period line lost its wording: %s", d, l[0])
		}
		if c.Menstruation && !strings.Contains(l[0], "; period now") {
			t.Fatalf("Day %d active period not told: %s", d, l[0])
		}
	}
	if quiet == 0 || loud == 0 {
		t.Fatalf("fixture: %d routine and %d period days", quiet, loud)
	}
}

// An observed period start today is told as it was; so is an active period
// from an observed start.
func TestRestraintObservedPeriodKept(t *testing.T) {
	p := Person{Who: "N1", Spec: DefaultSpec()}
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(10)}}
	st, _, _ := Assess(on, "seed", p, recs, day(10))
	l := Lines([]State{st}, func(id string) string { return id })
	if len(l) != 1 || !strings.Contains(l[0], "cycle day 1 (period started Day 10); period now") {
		t.Fatalf("observed start today: %v", l)
	}
	if st.Tendency == nil || !strings.HasPrefix(st.Tendency.Phase, "menstrual") {
		t.Fatalf("observed start tendency: %+v", st.Tendency)
	}
}

func neutralCycle() *Cycle {
	return &Cycle{Status: "estimated", CycleDay: Range{9, 9}, FertilePossible: false, NextPeriod: Range{220, 220}, Ovulation: Range{215, 215}, Fertile: Range{210, 215}, PeriodDays: 5}
}

// A pregnancy, a recovery, or the days before the next period are never a
// routine day: their lines and wording stay.
func TestRestraintNotQuietWhenPregnantRecoveringOrPremenstrual(t *testing.T) {
	name := func(id string) string { return id }
	base := State{Who: "P1", Now: day(200), CycleRef: day(192), RefKind: "observed_period_start", Cycle: neutralCycle()}
	if !quietCycle(base, base.Cycle) {
		t.Fatalf("fixture: day 9 of a drawn cycle is routine")
	}
	preg := base
	preg.Pregnancy = &Pregnancy{Observed: true, Stage: "observed", Since: day(190), Visibility: "private"}
	rec := base
	rec.Recovery, rec.RecoveryVisibility = true, "public"
	pre := base
	pre.Cycle = &Cycle{Status: "estimated", CycleDay: Range{25, 25}, NextPeriod: Range{204, 204}, Ovulation: Range{190, 190}, Fertile: Range{185, 190}, PeriodDays: 5}
	seenToday := base
	seenToday.Facts = []Record{{ID: 9, Kind: "period_start", Day: day(200)}}
	for label, st := range map[string]State{"pregnant": preg, "recovering": rec, "premenstrual": pre, "observed today": seenToday} {
		if quietCycle(st, st.Cycle) {
			t.Fatalf("%s read as routine", label)
		}
		all := strings.Join(Lines([]State{st}, name), "\n")
		if !strings.Contains(all, "; next period ") {
			t.Fatalf("%s lost the period wording:\n%s", label, all)
		}
	}
	if all := strings.Join(Lines([]State{preg}, name), "\n"); !strings.Contains(all, "[story fact, private]: pregnancy confirmed Day 190") {
		t.Fatalf("pregnancy line: %s", all)
	}
	if all := strings.Join(Lines([]State{rec}, name), "\n"); !strings.Contains(all, "[story fact, public]: recovering") {
		t.Fatalf("recovery line: %s", all)
	}
}

// The story's constitution line is not touched by the restraint.
func TestRestraintConstitutionKept(t *testing.T) {
	st := State{Who: "P1", Now: day(200), Cycle: neutralCycle(), CycleRef: day(192), RefKind: "observed_period_start",
		Read: &Reading{Traits: Traits{Fertility: "subfertile"}, Sources: map[string]string{"fertility": "story T3"}}}
	all := strings.Join(Lines([]State{st}, func(id string) string { return id }), "\n")
	if !strings.Contains(all, "[story fact, private]: constitution: fertility subfertile") {
		t.Fatalf("constitution: %s", all)
	}
}

// First encounter is per person: a woman first recorded at chat turn 100
// meets the tendency cadence (turn 100 is a tendency turn), yet her
// tendency waits; a person known for longer keeps hers on the same turn.
func TestRestraintFirstEncounterAtTurn100(t *testing.T) {
	if !TendencyTurn(100) {
		t.Fatalf("fixture: turn 100 carries the tendencies")
	}
	for _, tc := range []struct {
		first, now int
		want       bool
	}{{100, 100, true}, {100, 101, true}, {100, 102, false}, {99, 100, true}, {98, 100, false}, {1, 100, false}, {0, 100, false}, {101, 100, false}} {
		if got := NewlyMet(tc.first, tc.now); got != tc.want {
			t.Fatalf("NewlyMet(%d, %d) = %v", tc.first, tc.now, got)
		}
	}
	p := Person{Who: "NEW", Spec: DefaultSpec(), Ref: day(0)}
	newcomer, _, _ := Assess(on, "seed", p, nil, day(100))
	p.Who = "OLD"
	old, _, _ := Assess(on, "seed", p, nil, day(100))
	if newcomer.Tendency == nil || old.Tendency == nil {
		t.Fatalf("fixture: both have a calculated tendency")
	}
	newcomer.FirstEncounter = NewlyMet(100, 100)
	name := func(id string) string { return id }
	got := TendencyLines([]State{newcomer, old}, name)
	if len(got) != 2 || got[0] != TendencyHeader || !strings.HasPrefix(got[1], "- body tendency OLD ") {
		t.Fatalf("tendencies: %v", got)
	}
	if l := TendencyLines([]State{newcomer}, name); l != nil {
		t.Fatalf("only a newcomer: no header, no line: %v", l)
	}
	// 1.10 contract change: her calculated cycle line is held back too while
	// she is newly met (before, only the tendency was and her cycle line
	// stayed); her state is unchanged (the screen reads her whole)
	if l := Lines([]State{newcomer}, name); len(l) != 0 {
		t.Fatalf("newcomer calculated cycle line delivered: %v", l)
	}
	if newcomer.Cycle == nil || newcomer.Tendency == nil {
		t.Fatal("the state lost her calculation")
	}
	// two turns on she is no longer new
	newcomer.FirstEncounter = NewlyMet(100, 103)
	if l := TendencyLines([]State{newcomer}, name); len(l) != 2 {
		t.Fatalf("after the first encounter: %v", l)
	}
	if l := Lines([]State{newcomer}, name); len(l) != 1 || !strings.HasPrefix(l[0], "- body NEW [calculated, private, not known to anyone]: on Day 100 cycle day ") {
		t.Fatalf("newcomer cycle line after the first encounter: %v", l)
	}
}

// 1.10: the calculated cycle line, routine (quiet) or not, phase included,
// waits while a person is newly met (offsets 0 and 1) and returns at offset
// 2; an observed period start is not a first encounter (the store never sets
// it then), and her story facts are told meanwhile.
func TestFirstEncounterHoldsCalculatedCycleLine(t *testing.T) {
	name := func(id string) string { return id }
	quiet := State{Who: "P1", Now: day(200), Cycle: neutralCycle(), CycleRef: day(192), RefKind: "model_start"}
	period := quiet
	pc := *neutralCycle()
	pc.Menstruation, pc.MenstruationPossible = true, true
	period.Cycle = &pc
	if quietCycle(period, period.Cycle) {
		t.Fatal("fixture: the period day is not routine")
	}
	for label, st := range map[string]State{"routine": quiet, "period": period} {
		for _, tc := range []struct {
			offset int
			held   bool
		}{{0, true}, {1, true}, {2, false}} {
			st.FirstEncounter = NewlyMet(100, 100+tc.offset)
			all := strings.Join(Lines([]State{st}, name), "\n")
			if held := !strings.Contains(all, "[calculated, private"); held != tc.held {
				t.Fatalf("%s offset %d: held %v:\n%s", label, tc.offset, held, all)
			}
			if tc.held && (strings.Contains(all, "cycle day") || strings.Contains(all, "phase ")) {
				t.Fatalf("%s offset %d: cycle text delivered:\n%s", label, tc.offset, all)
			}
		}
	}
	// a birth of hers (a story fact) is told while newly met; the
	// calculation is not
	withBirth := quiet
	withBirth.Births = []Birth{{Day: day(150), Child: "C", Visibility: "public"}}
	withBirth.FirstEncounter = true
	all := strings.Join(Lines([]State{withBirth}, name), "\n")
	if !strings.Contains(all, "gave birth") || strings.Contains(all, "[calculated, private") {
		t.Fatalf("newly met with a story fact:\n%s", all)
	}
}
