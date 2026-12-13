package body

import (
	"slices"
	"strings"
	"testing"
)

// RP2-P1: a pregnancy she keeps from her husband names him on the body
// line as not knowing and not to be told, apart from the father's secret.
// RP2-P2: once he is told (a later knows), he moves to those who know.
func TestPregnancyKeptFromSomeone(t *testing.T) {
	name := func(id string) string { return map[string]string{"N1": "소연", "NM": "민호"}[id] }
	lines := func(recs []Record, now int) (State, string) {
		st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, recs, day(now))
		return st, strings.Join(Lines([]State{st}, name), "\n")
	}
	confirmed := Record{ID: 2, Kind: "pregnancy_confirmed", Day: day(40), Paternity: "candidates", Candidates: []string{"NM"}, Visibility: "private",
		Aware: []Aware{{Kind: "knows", Who: "N1", Turn: 1}, {Kind: "unaware", Who: "NM", Turn: 1}, {Kind: "hide_from", Who: "NM", Turn: 1}}}
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)}, confirmed}

	st, before := lines(recs, 45)
	if !strings.HasSuffix(before, "parent candidates: 민호 | knows: 소연 | unaware, hide from: 민호") {
		t.Fatalf("before telling him:\n%s", before)
	}
	// the father's secret is another matter: he is not unaware of the father
	if len(st.Pregnancy.Unaware) != 0 || strings.Contains(before, "do not know who the father is") {
		t.Fatalf("the father's secret: %+v\n%s", st.Pregnancy.Unaware, before)
	}
	if refs := strings.Join(st.Refs(), ","); !strings.Contains(refs, "NM") || !strings.Contains(refs, "N1") {
		t.Fatalf("refs %s", refs)
	}

	// T4: she tells him (the same pregnancy confirmed again with his knows)
	told := append(recs[:2:2], Record{ID: 3, Kind: "pregnancy_confirmed", Day: day(50), Aware: []Aware{{Kind: "knows", Who: "NM", Turn: 4}}})
	_, after := lines(told, 55)
	if !strings.Contains(after, " | knows: 소연, 민호") || strings.Contains(after, "hide from") {
		t.Fatalf("after telling him:\n%s", after)
	}
	// the modeled term stays the model's, known to no one
	if !strings.Contains(after, "(modeled, not known to anyone)") {
		t.Fatalf("modeled term note:\n%s", after)
	}

	// a knows written on a paternity_learned of the pregnancy under way
	// counts too; an older knows does not undo a later hide_from
	learned := append(recs[:2:2], Record{ID: 3, Kind: "paternity_learned", Day: day(50), Learns: []string{"NM"}, Aware: []Aware{{Kind: "knows", Who: "NM", Turn: 4}}})
	if _, l := lines(learned, 55); !strings.Contains(l, " | knows: 소연, 민호") || strings.Contains(l, "hide from") {
		t.Fatalf("told on a learning:\n%s", l)
	}
	again := append(told[:3:3], Record{ID: 4, Kind: "pregnancy_confirmed", Day: day(60), Aware: []Aware{{Kind: "hide_from", Who: "NM", Turn: 6}}})
	if _, l := lines(again, 65); !strings.HasSuffix(l, " | knows: 소연 | unaware, hide from: 민호") {
		t.Fatalf("a later hide_from:\n%s", l)
	}
}

// On one turn a hide_from or unaware stands against a knows of the same
// person, in either order; a strictly later knows still tells him.
func TestAwareSameTurnSecretWins(t *testing.T) {
	for _, rows := range [][]Aware{
		{{Kind: "knows", Who: "NM", Turn: 3}, {Kind: "hide_from", Who: "NM", Turn: 3}},
		{{Kind: "hide_from", Who: "NM", Turn: 3}, {Kind: "knows", Who: "NM", Turn: 3}},
		{{Kind: "unaware", Who: "NM", Turn: 3}, {Kind: "knows", Who: "NM", Turn: 3}},
	} {
		if known, hidden := awareOf(rows); len(known) != 0 || len(hidden) != 1 || hidden[0] != "NM" {
			t.Fatalf("%+v: known %v hidden %v", rows, known, hidden)
		}
	}
	later := []Aware{{Kind: "knows", Who: "NM", Turn: 3}, {Kind: "hide_from", Who: "NM", Turn: 3}, {Kind: "knows", Who: "NM", Turn: 4}}
	if known, hidden := awareOf(later); len(known) != 1 || len(hidden) != 0 {
		t.Fatalf("later knows: known %v hidden %v", known, hidden)
	}

	// on the line: the pregnancy confirmed with his knows and hide_from on
	// one turn keeps it from him
	name := func(id string) string { return map[string]string{"N1": "소연", "NM": "민호"}[id] }
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)},
		{ID: 2, Kind: "pregnancy_confirmed", Day: day(40), Visibility: "private",
			Aware: []Aware{{Kind: "knows", Who: "N1", Turn: 1}, {Kind: "knows", Who: "NM", Turn: 1}, {Kind: "hide_from", Who: "NM", Turn: 1}}}}
	st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, recs, day(45))
	if l := strings.Join(Lines([]State{st}, name), "\n"); !strings.HasSuffix(l, " | knows: 소연 | unaware, hide from: 민호") {
		t.Fatalf("same-turn line:\n%s", l)
	}
	if p := st.Pregnancy; len(p.HiddenFrom) != 1 || p.HiddenFrom[0] != "NM" || slices.Contains(p.KnownBy, "NM") {
		t.Fatalf("pregnancy %+v", p)
	}
}

// A pregnancy with no awareness rows is written as before.
func TestPregnancyWithoutAwarenessUnchanged(t *testing.T) {
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)},
		{ID: 2, Kind: "pregnancy_confirmed", Day: day(40), Paternity: "confirmed", Candidates: []string{"NB"}, Unaware: []string{"N1"}, Visibility: "private"}}
	st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, recs, day(60))
	if len(st.Pregnancy.KnownBy) != 0 || len(st.Pregnancy.HiddenFrom) != 0 {
		t.Fatalf("pregnancy %+v", st.Pregnancy)
	}
	got := strings.Join(Lines([]State{st}, func(id string) string { return id }), "\n")
	// (1.8: the weeks since the confirmation follow the term)
	want := "- body N1 [story fact, private]: pregnancy confirmed Day 40; modeled term ends " + st.Pregnancy.BirthDay.Text() +
		" (modeled, not known to anyone); confirmed 2 weeks ago; parent established: NB (secret: N1 do not know who the father is)"
	if got != want {
		t.Fatalf("lines:\n%s\nwant:\n%s", got, want)
	}
}

// A modeled pregnancy is known to no one: rows never reach its line.
func TestModeledPregnancyTakesNoAwareness(t *testing.T) {
	pg := &Pregnancy{Stage: "modeled_implanted_pregnancy", Since: day(20), BirthDay: day(278), KnownBy: []string{"N1"}, HiddenFrom: []string{"NM"}}
	got := strings.Join(Lines([]State{{Who: "N1", Pregnancy: pg}}, func(id string) string { return id }), "\n")
	if strings.Contains(got, " | ") {
		t.Fatalf("modeled line:\n%s", got)
	}
}
