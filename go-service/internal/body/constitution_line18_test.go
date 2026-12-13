package body

import (
	"strings"
	"testing"
)

// RP7-P1 C1: a recurring trait the story stated (severe cramps) is told on
// the person's body lines also when she is not menstruating; nothing is told
// of a drawn, default, usual or pinned value, nor of a child not tracked.
func TestConstitutionLine(t *testing.T) {
	name := func(id string) string { return map[string]string{"N1": "이솔"}[id] }
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)}}
	// as the store reads a person: Read, then the effective intensity, then Assess
	read := func(p Person, now int) string {
		p = Person{Who: p.Who, Spec: DefaultSpec(), Traits: p.Traits, Observed: p.Observed, Intensity: p.Intensity}
		turns := map[string]int{}
		for f := range p.Observed {
			turns[f] = 1
		}
		if p.Intensity == nil {
			in := DrawIntensity("seed", "N1")
			p.Intensity = &in
		}
		rd := Read("seed", "N1", p, turns)
		eff := EffectiveIntensity("seed", "N1", p)
		p.Intensity = &eff
		st, _, _ := Assess(on, "seed", p, recs, day(now))
		st.Read = &rd
		return strings.Join(Lines([]State{st}, name), "\n")
	}
	// day 20: luteal, not menstruating
	got := read(Person{Who: "N1", Observed: map[string]string{"cramps": "severe", "recovery_speed": "usual", "fertility": "subfertile"}}, 20)
	want := "- body 이솔 [story fact, private]: constitution: fertility subfertile; period cramps severe"
	if !strings.Contains(got, want) || strings.Contains(got, "recovery usual") {
		t.Fatalf("observed traits:\n%s", got)
	}
	// nothing observed: no constitution line (ordinary chats unchanged)
	if got := read(Person{Who: "N1"}, 20); strings.Contains(got, "constitution") {
		t.Fatalf("no observation:\n%s", got)
	}
	// a pinned manual value holds over the story: not told as a story fact
	pinned := Person{Who: "N1", Observed: map[string]string{"cramps": "severe"}, Traits: Traits{Pinned: []string{"cramps"}}}
	if got := read(pinned, 20); strings.Contains(got, "constitution") {
		t.Fatalf("pinned:\n%s", got)
	}
	// a manual trait never observed is not a story fact
	if got := read(Person{Who: "N1", Traits: Traits{Fertility: "infertile"}}, 20); strings.Contains(got, "constitution") {
		t.Fatalf("manual:\n%s", got)
	}
	// a child not tracked: nothing
	st := State{Who: "N1", Excluded: true, Read: &Reading{Traits: Traits{Fragility: "marked"}, Sources: map[string]string{"fragility": "story T1"}}}
	if l := constitutionLine(st, "이솔"); l != "" {
		t.Fatalf("excluded: %s", l)
	}
	st.Excluded = false
	if l := constitutionLine(st, "이솔"); l != "- body 이솔 [story fact, private]: constitution: frailty marked" {
		t.Fatalf("tracked: %s", l)
	}
}
