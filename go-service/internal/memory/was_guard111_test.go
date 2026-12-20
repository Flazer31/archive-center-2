package memory

import (
	"slices"
	"testing"
)

// 1.11 PRECODE #4: a was names a value it replaces, never another person's
// fact. These fixtures share one Known: N1 and N2 are two people, N3 is N1
// under another name (same_as), N4 a thing, N5 a place.
func wasGuardKnown(mems ...KnownMemory) Known {
	return Known{
		Names: []KnownName{
			{ID: "N1", Name: "서라희", Type: "person"},
			{ID: "N2", Name: "윤하", Type: "person"},
			{ID: "N3", Name: "라희", Type: "person"},
			{ID: "N4", Name: "푸른 등불", Type: "thing"},
			{ID: "N5", Name: "봉인된 문", Type: "place"},
		},
		Relations: []KnownRelation{{ID: "R1", Name: "N3", SameAs: "N1", How: "alias"}},
		Memories:  mems,
	}
}

func wasFact(id, about, slot, body string, was ...string) KnownMemory {
	return KnownMemory{ID: id, Turn: len(id), Memory: Memory{Kind: "fact", About: about, Slot: slot, Body: body, Was: Refs(was)}}
}

func TestWasGuardCrossPersonSameSlot111(t *testing.T) {
	k := wasGuardKnown(
		wasFact("M1", "N1", "직업", "서라희는 약사다"),
		wasFact("M2", "N2", "직업", "윤하는 기자다", "M1"),
	)
	if sup := Superseded(k); sup["M1"] {
		t.Fatalf("another person's fact replaced: %v", sup)
	}
	if partly := PartlyChanged(k); len(partly) != 0 {
		t.Fatalf("another person's fact changed in part: %v", partly)
	}
	if got := OtherPeopleWas(k); !got["M2"]["M1"] || len(got) != 1 {
		t.Fatalf("OtherPeopleWas: %v", got)
	}
	// an effect about the other person does not replace her fact either; an
	// effect about the same person does
	ev := KnownMemory{ID: "M3", Turn: 3, Memory: Memory{Kind: "event", Body: "직업이 바뀌었다",
		Effects: []Effect{{About: "N2", Slot: "직업", Value: "작가", Was: Refs{"M1"}}}}}
	k = wasGuardKnown(wasFact("M1", "N1", "직업", "서라희는 약사다"), ev)
	if sup := Superseded(k); sup["M1"] || !OtherPeopleWas(k)["M3"]["M1"] {
		t.Fatalf("effect about another person: sup %v other %v", sup, OtherPeopleWas(k))
	}
	ev.Effects[0].About = "N1"
	k = wasGuardKnown(wasFact("M1", "N1", "직업", "서라희는 약사다"), ev)
	if sup := Superseded(k); !sup["M1"] || len(OtherPeopleWas(k)) != 0 {
		t.Fatalf("effect about the same person: sup %v", sup)
	}
}

func TestWasGuardAllowsSamePersonAndTransfers111(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  KnownMemory
		new  KnownMemory
	}{
		{"same person", wasFact("M1", "N1", "직업", "약사"), wasFact("M2", "N1", "직업", "기자", "M1")},
		{"alias of the same person", wasFact("M1", "N1", "직업", "약사"), wasFact("M2", "N3", "직업", "기자", "M1")},
		{"alias the other way", wasFact("M1", "N3", "직업", "약사"), wasFact("M2", "N1", "직업", "기자", "M1")},
		{"composite about overlaps", wasFact("M1", "N1", "관계", "혼자"), wasFact("M2", "N1, N2", "관계", "함께 산다", "M1")},
		{"composite with plus", wasFact("M1", "N2+N1", "관계", "친구"), wasFact("M2", "N1", "관계", "혼자", "M1")},
		{"a thing changes holder", wasFact("M1", "N4", "소지", "서라희가 가졌다"), wasFact("M2", "N2", "소지", "윤하가 푸른 등불을 가졌다", "M1")},
		{"a person's value moves to a thing", wasFact("M1", "N1", "소지", "푸른 등불을 가졌다"), wasFact("M2", "N4", "소지", "윤하에게 있다", "M1")},
		{"a place", wasFact("M1", "N5", "상태", "열려 있다"), wasFact("M2", "N2", "상태", "윤하가 닫았다", "M1")},
		{"unresolved subject", wasFact("M1", "N1", "직업", "약사"), wasFact("M2", "N9", "직업", "기자", "M1")},
		{"empty subject", wasFact("M1", "N1", "직업", "약사"), wasFact("M2", "", "직업", "기자", "M1")},
		{"a record as subject", wasFact("M1", "N1", "직업", "약사"), wasFact("M2", "M1", "직업", "기자", "M1")},
	} {
		k := wasGuardKnown(tc.old, tc.new)
		if sup := Superseded(k); !sup["M1"] {
			t.Fatalf("%s: not replaced: %v", tc.name, sup)
		}
		if got := OtherPeopleWas(k); len(got) != 0 {
			t.Fatalf("%s: OtherPeopleWas %v", tc.name, got)
		}
	}
	// a promise to, or a transfer to, the other person: either side's to
	// names the other's person
	owe := wasFact("M1", "N1", "빚", "서라희는 윤하에게 은화를 갚아야 한다")
	owe.Mode, owe.To = "의무", Who{"N2"}
	paid := wasFact("M2", "N2", "빚", "윤하가 은화를 돌려받았다", "M1")
	if sup := Superseded(wasGuardKnown(owe, paid)); !sup["M1"] {
		t.Fatalf("old to names the new subject: %v", sup)
	}
	gave := wasFact("M2", "N2", "소지", "윤하가 등불을 서라희에게 넘겼다", "M1")
	gave.To = Who{"N3"} // the alias of N1
	if sup := Superseded(wasGuardKnown(wasFact("M1", "N1", "소지", "등불"), gave)); !sup["M1"] {
		t.Fatalf("new to names the old subject by an alias: %v", sup)
	}
	// an event that names a fact by was keeps replacing it (only a fact or an
	// effect is guarded)
	ev := KnownMemory{ID: "M2", Turn: 2, Memory: Memory{Kind: "event", About: "N2", Body: "윤하가 대신했다", Was: Refs{"M1"}}}
	if sup := Superseded(wasGuardKnown(wasFact("M1", "N1", "직업", "약사"), ev)); !sup["M1"] {
		t.Fatalf("event was: %v", sup)
	}
}

func TestWasGuardScopedState111(t *testing.T) {
	state := func(id, scope, body string, was ...string) KnownMemory {
		m := wasFact(id, "N1", PlaceStateSlot, body, was...)
		m.Mode, m.Scope = "상태", scope
		return m
	}
	for _, tc := range []struct {
		name       string
		old, new   KnownMemory
		superseded bool
	}{
		{"flashback over the current state", state("M1", "", "집에 있다"), state("M2", "flashback", "어릴 적 바닷가에 있었다", "M1"), false},
		{"plan over the current state", state("M1", "", "집에 있다"), state("M2", "planned", "내일 서울에 간다", "M1"), false},
		{"flashback over another flashback", state("M1", "planned", "내일 서울"), state("M2", "flashback", "바닷가", "M1"), false},
		{"same scope", state("M1", "flashback", "바닷가"), state("M2", "flashback", "산", "M1"), true},
		{"current over a flashback", state("M1", "flashback", "바닷가"), state("M2", "", "집에 있다", "M1"), true},
		{"current over current", state("M1", "", "집"), state("M2", "", "가게", "M1"), true},
	} {
		if got := Superseded(wasGuardKnown(tc.old, tc.new))["M1"]; got != tc.superseded {
			t.Fatalf("%s: superseded %v, want %v", tc.name, got, tc.superseded)
		}
	}
}

// Fold's inferred was reads a subject as its people: a new place state of N3
// (N1's other name) replaces N1's; one of N2 replaces nothing of N1's; a
// composite subject is one subject whatever its order.
func TestFoldInferredWasBySubject111(t *testing.T) {
	cur := wasFact("M1", "N1", PlaceStateSlot, "서라희는 약국에 있다")
	cur.Mode = "상태"
	pair := wasFact("M2", "N1, N2", PlaceStateSlot, "둘은 카페에 있다")
	pair.Mode = "상태"
	k := wasGuardKnown(cur, pair)
	fold := func(about string) Refs {
		t.Helper()
		out, _ := Fold(Output{Memories: []Memory{{ID: "m1", Kind: "fact", Mode: "상태", Slot: PlaceStateSlot, About: about, Body: "어딘가에 있다"}}}, k)
		return out.Memories[0].Was
	}
	if got := fold("N3"); !slices.Equal(got, Refs{"M1"}) {
		t.Fatalf("alias: was %v", got)
	}
	if got := fold("N1"); !slices.Equal(got, Refs{"M1"}) {
		t.Fatalf("same name: was %v", got)
	}
	if got := fold("N2"); len(got) != 0 {
		t.Fatalf("another person: was %v", got)
	}
	if got := fold("N2,N3"); !slices.Equal(got, Refs{"M2"}) {
		t.Fatalf("composite in another order: was %v", got)
	}
}
