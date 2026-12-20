package store

import (
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// 1.10 first encounter != first chat turn: a woman first recorded at chat
// turn 100 (a tendency turn) gets no calculated tendency in delivery while
// nothing of her body is observed; a woman whose period start the story
// recorded at turn 1 keeps hers on the same turn; the body screen reads both
// whole. 1.11: the newcomer stays held back at offsets 1, 2, 5 and 10, and
// her observed period start delivers her lines at once.
func TestBodyFirstEncounterAtTurn100(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Cycle: true, Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:first-encounter-110"
	var turns []memory.Source
	ids := map[string]string{}
	save := func(n int, raw string) {
		t.Helper()
		src := c18Turn(chat, n, "2026/03/01")
		_, it, _ := a24Save(t, db, src, raw)
		for _, nm := range it.Names {
			ids[nm.Name] = nm.ID
		}
		turns = append(turns, src)
	}
	plain := `{"memories":[{"id":"m1","kind":"event","body":"아침","q":"장면"}]}`
	// 1.11: the known woman's body is observed (her period start), so she is
	// not held back; a profile alone no longer delivers a calculation
	save(1, `{"entities":[{"id":"n1","name":"미나"}],"memories":[{"id":"m1","kind":"event","body":"미나가 왔다","q":"장면"}],`+
		`"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"period_start","who":"n1","q":"장면"}]}`)
	for n := 2; n < 100; n++ {
		save(n, plain)
	}
	save(100, `{"entities":[{"id":"n1","name":"리나"}],"memories":[{"id":"m1","kind":"event","body":"리나를 처음 만났다","q":"장면"}],`+
		`"body_events":[{"kind":"profile","who":"n1","sex":"female"}]}`)
	mina, rina := ids["미나"], ids["리나"]
	if mina == "" || rina == "" || len(turns) != 100 {
		t.Fatalf("fixture: %v, %d turns", ids, len(turns))
	}
	read := func(screen bool) map[string]body.State {
		t.Helper()
		var scope []memory.ScopedTurn
		for _, s := range turns {
			scope = append(scope, memory.ScopedTurn{Source: s, Confirmed: true})
		}
		get := db.BodyStates
		if screen {
			get = db.BodyScreenStates
		}
		states, err := get(chat, scope)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]body.State{}
		for _, s := range states {
			out[s.Who] = s
		}
		return out
	}
	if !body.TendencyTurn(len(turns)) {
		t.Fatalf("fixture: turn %d carries the tendencies", len(turns))
	}
	got := read(false)
	newcomer, known := got[rina], got[mina]
	if newcomer.Who == "" || known.Who == "" || newcomer.Tendency == nil || known.Tendency == nil {
		t.Fatalf("fixture: both modeled with a tendency: %+v / %+v", newcomer, known)
	}
	if !newcomer.FirstEncounter || known.FirstEncounter {
		t.Fatalf("first encounter: newcomer %v, known %v", newcomer.FirstEncounter, known.FirstEncounter)
	}
	name := func(id string) string {
		for n, x := range ids {
			if x == id {
				return n
			}
		}
		return id
	}
	lines := body.TendencyLines([]body.State{newcomer, known}, name)
	all := strings.Join(lines, "\n")
	if strings.Contains(all, "- body tendency 리나 ") || !strings.Contains(all, "- body tendency 미나 ") {
		t.Fatalf("delivered tendencies:\n%s", all)
	}
	// 1.10 contract change: her calculated cycle line is held back with her
	// tendency while she is newly met (before, the cycle line stayed); her
	// state keeps the calculation, and the known woman keeps her line
	if facts := strings.Join(body.Lines([]body.State{newcomer}, name), "\n"); strings.Contains(facts, "- body 리나 [calculated, private") || newcomer.Cycle == nil {
		t.Fatalf("the newcomer's calculated cycle line delivered (or her state lost it): %s", facts)
	}
	if facts := strings.Join(body.Lines([]body.State{known}, name), "\n"); !strings.Contains(facts, "- body 미나 [calculated, private") {
		t.Fatalf("the known woman's cycle line: %s", facts)
	}
	if screen := read(true)[rina]; screen.FirstEncounter || len(body.TendencyLines([]body.State{screen}, name)) == 0 ||
		!strings.Contains(strings.Join(body.Lines([]body.State{screen}, name), "\n"), "- body 리나 [calculated, private") {
		t.Fatalf("the screen reads her whole: %+v", screen)
	}
	// 1.11 contract change (PRECODE #12, RP v3 S4-P1/P4/P7/P8): with nothing
	// of her body observed she stays held back however many turns go by
	// (1.10 delivered her cycle and tendency from offset 2 on); the known
	// woman is held back too since the story never observed her body
	for _, offset := range []int{1, 2, 5, 10} {
		for len(turns) < 100+offset {
			save(len(turns)+1, plain)
		}
		again := read(false)[rina]
		if !again.FirstEncounter || again.Cycle == nil || strings.Contains(strings.Join(body.Lines([]body.State{again}, name), "\n"), "[calculated, private") ||
			len(body.TendencyLines([]body.State{again}, name)) != 0 {
			t.Fatalf("offset %d: %+v", offset, again)
		}
	}
	// an observed body event of hers ends the hold at once
	save(len(turns)+1, `{"body_events":[{"kind":"period_start","who":"`+rina+`","q":"장면"}]}`)
	again := read(false)[rina]
	if again.FirstEncounter || !strings.Contains(strings.Join(body.Lines([]body.State{again}, name), "\n"), "- body 리나 ") {
		t.Fatalf("observed fact at turn %d: %+v", len(turns), again)
	}
}

// The screen's tracking on for a newly met woman: not held back (her cycle
// line is delivered at once).
func TestBodyFirstEncounterTrackingOnKept(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Cycle: true, Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:first-encounter-on-110"
	t1 := c18Turn(chat, 1, "2026/03/01")
	a24Save(t, db, t1, `{"memories":[{"id":"m1","kind":"event","body":"아침","q":"장면"}]}`)
	t2 := c18Turn(chat, 2, "2026/03/01")
	_, it, _ := a24Save(t, db, t2, `{"entities":[{"id":"n1","name":"리나"}],"memories":[{"id":"m1","kind":"event","body":"리나를 처음 만났다","q":"장면"}],`+
		`"body_events":[{"kind":"profile","who":"n1","sex":"female"}]}`)
	_, byName := p17Names(it)
	rina := byName["리나"]
	scope := []memory.ScopedTurn{{Source: t1, Confirmed: true}, {Source: t2, Confirmed: true}}
	read := func() body.State {
		t.Helper()
		states, err := db.BodyStates(chat, scope)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range states {
			if st.Who == rina {
				return st
			}
		}
		t.Fatalf("리나 not read: %+v", states)
		return body.State{}
	}
	name := func(id string) string { return id }
	if st := read(); !st.FirstEncounter || strings.Contains(strings.Join(body.Lines([]body.State{st}, name), "\n"), "[calculated, private") {
		t.Fatalf("fixture: newly met and held back: %+v", st)
	}
	if err := db.SetBodyPerson(chat, body.Person{Who: rina, Spec: body.DefaultSpec(), Traits: body.Traits{Tracking: "on"}}); err != nil {
		t.Fatal(err)
	}
	if st := read(); st.FirstEncounter || !strings.Contains(strings.Join(body.Lines([]body.State{st}, name), "\n"), "[calculated, private") {
		t.Fatalf("tracking on: %+v", st)
	}
}

// A newcomer whose first turn already records a body fact of hers (an
// observed period start) is not held back: what the story shows is told.
func TestBodyFirstEncounterWithObservedFactKept(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Cycle: true, Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:first-encounter-fact-110"
	t1 := c18Turn(chat, 1, "2026/03/01")
	a24Save(t, db, t1, `{"memories":[{"id":"m1","kind":"event","body":"아침","q":"장면"}]}`)
	t2 := c18Turn(chat, 2, "2026/03/01")
	_, it, _ := a24Save(t, db, t2, `{"entities":[{"id":"n1","name":"소연"}],"memories":[{"id":"m1","kind":"event","body":"소연의 생리가 시작됐다","q":"장면"}],`+
		`"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"period_start","who":"n1","q":"장면"}]}`)
	_, byName := p17Names(it)
	states, err := db.BodyStates(chat, []memory.ScopedTurn{{Source: t1, Confirmed: true}, {Source: t2, Confirmed: true}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, st := range states {
		if st.Who != byName["소연"] {
			continue
		}
		found = true
		if st.FirstEncounter {
			t.Fatalf("an observed fact on the first turn is not held back: %+v", st)
		}
		// her cycle line (from the observed start) is delivered
		if l := strings.Join(body.Lines([]body.State{st}, func(id string) string { return id }), "\n"); st.Cycle != nil && !strings.Contains(l, "cycle day") {
			t.Fatalf("observed fact: cycle line held back:\n%s", l)
		}
	}
	if !found {
		t.Fatal("소연 not read")
	}
}
