package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

// phase4Known stores a folded answer as one job: m<i> becomes M<i>, and each
// item's unaware and hide_from become boundary rows on it.
func phase4Known(t *testing.T, answer string) memory.Known {
	t.Helper()
	out, _ := memory.Parse(answer)
	got, notes := memory.Fold(out, memory.Known{})
	if len(notes) != 0 {
		t.Fatalf("fold notes %v", notes)
	}
	ids := map[string]string{}
	for i, m := range got.Memories {
		ids[m.ID] = fmt.Sprintf("M%d", i+1)
	}
	ref := func(s string) string {
		if id, ok := ids[s]; ok {
			return id
		}
		return s
	}
	k := memory.Known{Names: hotfixPeople()}
	for i, m := range got.Memories {
		id := fmt.Sprintf("M%d", i+1)
		mem := m
		mem.ID, mem.At = "", ref(mem.At)
		mem.Awareness = memory.Awareness{}
		k.Memories = append(k.Memories, memory.KnownMemory{ID: id, Turn: 1, Job: 1, Memory: mem})
		for _, knows := range m.Knows {
			k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: id, Turn: 1, Kind: "knows", Knows: knows})
		}
		for _, w := range m.Unaware {
			k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: id, Turn: 1, Kind: "unaware", Knows: memory.Knows{Who: w}})
		}
		for _, w := range m.HideFrom {
			k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: id, Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: w}})
		}
	}
	return k
}

func TestPhase4RecordedEventConflictingKnowledge(t *testing.T) {
	for _, kind := range []string{"hide_from", "unaware"} {
		k := phase4Known(t, `{"memories":[
		 {"id":"m1","kind":"fact","body":"Earlier provenance."},
		 {"id":"m2","kind":"event","at":"m1","body":"Propositions X and Y were discussed.","knows":["N2","N3"]}],
		 "boundaries":[{"on":"m2","what":"Proposition X","knows":["N2"]},
		 {"on":"m2","what":"Proposition Y","`+kind+`":["N2"]}]}`)
		if len(k.Memories) != 4 || k.Memories[1].At != "M1" {
			t.Fatalf("fixture: %+v", k.Memories)
		}
		book := NewAwarenessBook(k)
		for _, id := range []string{"M2", "M4"} {
			if got := book.PersonKnowsRecord("N2", id, AwarenessPlacement{}); got.Status != HiddenOrUnaware || !got.SecretLane {
				t.Fatalf("%s %s leaked: %+v", kind, id, got)
			}
		}
		for _, row := range k.Awareness {
			if row.Target == "M2" && row.Kind == "knows" && row.Who == "N2" {
				t.Fatalf("conflicting event knowledge retained: %+v", row)
			}
		}
		for _, want := range []memory.KnownAwareness{
			{Target: "M3", Turn: 1, Kind: "knows", Knows: memory.Knows{Who: "N2"}},
			{Target: "M2", Turn: 1, Kind: "knows", Knows: memory.Knows{Who: "N3"}},
		} {
			if !slices.Contains(k.Awareness, want) {
				t.Fatalf("unrelated knowledge lost: %+v", want)
			}
		}
	}
}

// A partial (cover) explanation split as the prompt asks: the public speech
// event, its effect and a public fact recorded at it stay public for the
// listener; the hidden truth, a fact of its own with the boundary, stays a
// secret line hidden from the listener (1.11). Recording the hidden truth at
// the public event instead carries its boundary up to that event.
func TestPhase4PartialConcealmentAwarenessBook(t *testing.T) {
	const speech = `{"id":"m1","kind":"event","body":"Alice told Bob the bridge was closed because it is old.","differs":"yes",
	  "roles":{"speaker":["N1"],"listener":["N2"]},"effects":[{"about":"N1","slot":"지금/위치","value":"at the closed bridge"}]}`
	const child = `{"id":"m3","kind":"fact","mode":"정체","about":"N3","at":"m1","body":"Carol posted the closure notice."}`
	split := phase4Known(t, `{"memories":[`+speech+`,
	 {"id":"m2","kind":"fact","mode":"정체","about":"N1","body":"Alice closed the bridge to hide smuggled goods under it."},`+child+`],
	 "boundaries":[{"on":"m2","unaware":["N2"],"hide_from":["N2"]}]}`)
	if len(split.Memories) != 3 || split.Memories[1].At != "" || split.Memories[2].At != "M1" {
		t.Fatalf("fixture: %+v", split.Memories)
	}
	book := NewAwarenessBook(split)
	for _, id := range []string{"M1", "M1.1", "M3"} {
		got := book.PersonKnowsRecord("N2", id, AwarenessPlacement{})
		if got.Status != PublicDefault || got.Secret || got.SecretLane || len(got.Unresolved) != 0 {
			t.Fatalf("public %s: %+v", id, got)
		}
	}
	hidden := book.PersonKnowsRecord("N2", "M2", AwarenessPlacement{})
	if hidden.Status != HiddenOrUnaware || !hidden.Secret || !hidden.SecretLane || len(hidden.Unresolved) == 0 {
		t.Fatalf("hidden truth: %+v", hidden)
	}
	for _, a := range hidden.Unresolved {
		if a.Who != "N2" || a.Target != "M2" {
			t.Fatalf("hidden truth row: %+v", a)
		}
	}
	if got := book.PersonKnowsRecord("N1", "M2", AwarenessPlacement{}); got.Status == HiddenOrUnaware {
		t.Fatalf("the speaker is not kept from it: %+v", got)
	}

	// the hidden truth recorded at the public event (the pattern the prompt
	// forbids) carries its boundary up to that event
	joined := phase4Known(t, `{"memories":[`+speech+`,
	 {"id":"m2","kind":"fact","mode":"정체","about":"N1","at":"m1","body":"Alice closed the bridge to hide smuggled goods under it."}],
	 "boundaries":[{"on":"m2","unaware":["N2"],"hide_from":["N2"]}]}`)
	if got := NewAwarenessBook(joined).PersonKnowsRecord("N2", "M1", AwarenessPlacement{}); got.Status != HiddenOrUnaware {
		t.Fatalf("hidden truth at the public event: event %+v", got)
	}
}

// A boundary saying a secret on an event already recorded at another item
// keeps that provenance and still stores the secret as its own protected
// fact; the event line stays protected too (1.11).
func TestPhase4BoundaryOnRecordedEventAwarenessBook(t *testing.T) {
	k := phase4Known(t, `{"memories":[
	 {"id":"m1","kind":"fact","mode":"정체","about":"N1","body":"Alice carries a sealed letter."},
	 {"id":"m2","kind":"event","at":"m1","body":"Alice handed Carol the sealed letter."}],
	 "boundaries":[{"on":"m2","what":"The letter is an order from the northern order.","whose":"N1","knows":["N3"],"unaware":["N2"],"hide_from":["N2"]}]}`)
	if len(k.Memories) != 3 || k.Memories[1].At != "M1" || !strings.Contains(k.Memories[2].Body, "northern order") {
		t.Fatalf("fixture: %+v", k.Memories)
	}
	book := NewAwarenessBook(k)
	for _, id := range []string{"M2", "M3"} {
		if got := book.PersonKnowsRecord("N2", id, AwarenessPlacement{}); got.Status != HiddenOrUnaware || !got.Secret {
			t.Fatalf("%s not kept from Bob: %+v", id, got)
		}
	}
	if got := book.PersonKnowsRecord("N2", "M1", AwarenessPlacement{}); got.Status != PublicDefault {
		t.Fatalf("the provenance fact took the event's secret: %+v", got)
	}
}
