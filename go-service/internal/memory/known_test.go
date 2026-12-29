package memory

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func shownIDs(sel Selection) []string {
	var out []string
	for _, m := range sel.Memories {
		out = append(out, m.ID)
	}
	return out
}

func TestHoldsValueThousandsBoundary(t *testing.T) {
	for _, tc := range []struct {
		text, value string
		want        bool
	}{
		{"1,420", "1", false},
		{"잔액 12,500원", "잔액 12", false},
		{"잔액 12, 내일", "잔액 12", true},
	} {
		if got := holdsValue(tc.text, tc.value); got != tc.want {
			t.Errorf("holdsValue(%q, %q) = %t, want %t", tc.text, tc.value, got, tc.want)
		}
	}
}

func TestForwardWasDoesNotStealRecall(t *testing.T) {
	earlier := KnownMemory{ID: "M1", Turn: 1, Memory: Memory{Kind: "event", Body: "Sapphire clasp", Was: Refs{"M7"}}}
	later := KnownMemory{ID: "M7", Turn: 3, Memory: Memory{Kind: "event", Body: "Sapphire clasp"}}
	for _, effect := range []bool{false, true} {
		old := earlier
		if effect {
			old.Was = nil
			old.Effects = []Effect{{Was: Refs{"M7.1"}}}
		}
		k := Known{Memories: []KnownMemory{old, later}}
		if ids := shownIDs(Select(k, "Sapphire clasp", nil)); !slices.Contains(ids, "M7") {
			t.Errorf("forward was via effect=%t: recall omitted M7, got %v", effect, ids)
		}
	}
}

func TestKeptEventsIgnoresForwardWas(t *testing.T) {
	k := Known{Memories: []KnownMemory{
		{ID: "M1", Turn: 1, Memory: Memory{Kind: "fact", Body: "The lock is open", Was: Refs{"M2"}}},
		{ID: "M2", Turn: 2, Memory: Memory{Kind: "event", Body: "The lock opened", Effects: []Effect{{Slot: "lock", Value: "open"}}}},
		{ID: "M3", Turn: 3, Memory: Memory{Kind: "fact", Body: "The lock is closed", Was: Refs{"M2.1"}}},
	}}
	if !Superseded(k)["M2.1"] {
		t.Fatal("fixture must replace the effect of M2")
	}
	if KeptEvents(k)["M2"] {
		t.Fatal("a forward was edge kept M2")
	}
	k.Memories[2].Was = Refs{"M2"}
	if !KeptEvents(k)["M2"] {
		t.Fatal("a backward was edge should still keep M2")
	}
}

// A goal or intent an effect closed is over: it is read only when recalled.
// Its boundaries stay as they were.
func TestKnownClosesGoalViews(t *testing.T) {
	// the goal is of the open scene S2, what closed it of the scene before
	base := func(view Memory, effects ...Effect) Known {
		view.Scene = "S2"
		k := Known{
			Names:  []KnownName{{ID: "N1", Name: "세아"}, {ID: "N2", Name: "지우"}},
			Scenes: []KnownScene{{ID: "S1", Change: "open", Turn: 1}, {ID: "S2", Change: "open", Turn: 9}},
			Memories: []KnownMemory{
				{ID: "M1", Turn: 1, Memory: view},
			},
			Awareness: []KnownAwareness{{Target: "M1", Kind: "hide_from", Turn: 1, Knows: Knows{Who: "N2"}}},
		}
		for i, e := range effects {
			k.Memories = append(k.Memories, KnownMemory{ID: fmt.Sprintf("M%d", i+2), Turn: i + 2,
				Memory: Memory{Kind: "event", Body: "일이 있었다", Effects: []Effect{e}}})
		}
		return k
	}
	goal := Memory{Kind: "view", Owner: "N1", Aspect: "goal", Body: "공연 티켓을 구하려 한다"}
	if ids := shownIDs(Select(base(goal), "모두 웃었다", nil)); !slices.Contains(ids, "M1") {
		t.Fatalf("an open goal of the scene is not shown: %v", ids)
	}
	for _, status := range []string{"closed", "fulfilled", "cancelled", "abandoned"} {
		k := base(goal, Effect{About: "M1", Status: status, How: "표를 샀다"})
		if got := StatusEffects(k)["M1"]; got != (StatusEffect{Status: status, Ref: "M2.1"}) {
			t.Errorf("%s: status %+v", status, got)
		}
		if ids := shownIDs(Select(k, "모두 웃었다", nil)); slices.Contains(ids, "M1") {
			t.Errorf("%s: a closed goal is still shown: %v", status, ids)
		}
		if ids := shownIDs(Select(k, "공연 티켓 이야기를 꺼냈다", nil)); !slices.Contains(ids, "M1") {
			t.Errorf("%s: a closed goal is not recalled: %v", status, ids)
		}
		if !ProjectKnown(k, StatusEffects(k)).ClosedViews["M1"] {
			t.Errorf("%s: not read as closed", status)
		}
		// closing it tells nobody anything
		if told := toldInFull(k.Awareness); told(k.Awareness[0]) {
			t.Errorf("%s: closing a goal cleared who it is hidden from", status)
		}
	}
	for _, m := range []Memory{
		{Kind: "view", Aspect: "intent"}, {Kind: "view", Mode: "계획"}, {Kind: "view", Aspect: "목표"}, {Kind: "view", Aspect: "의도"},
	} {
		if !goalView(m) {
			t.Errorf("not a goal view: %+v", m)
		}
	}
	// a belief is not a goal, and a goal taken up again is open
	belief := base(Memory{Kind: "view", Owner: "N1", Aspect: "belief", Body: "지우가 안다고 믿는다"}, Effect{About: "M1", Status: "fulfilled"})
	reopened := base(goal, Effect{About: "M1", Status: "cancelled"}, Effect{About: "M1", Status: "active"})
	for name, k := range map[string]Known{"belief": belief, "reopened": reopened} {
		if len(ProjectKnown(k, StatusEffects(k)).ClosedViews) != 0 {
			t.Errorf("%s was closed: %v", name, StatusEffects(k))
		}
	}
}

// A change that says which clause of a fact it changed leaves the others.
func TestSupersededKeepsTheOtherClause(t *testing.T) {
	terms := func(body, slot string) KnownMemory {
		return KnownMemory{ID: "M1", Turn: 1, Memory: Memory{Kind: "fact", About: "N1", Slot: slot, Body: body}}
	}
	fee := func(before string) KnownMemory {
		return KnownMemory{ID: "M2", Turn: 2, Memory: Memory{Kind: "event", Body: "고료를 다시 정했다", Effects: []Effect{
			{About: "N1", Slot: "고료", Before: before, Value: "380만 원", Was: Refs{"M1"}}}}}
	}
	const body = "고료는 1,420만 원이고, 마감은 금요일이다"
	for _, tc := range []struct {
		name string
		old  KnownMemory
		by   KnownMemory
		kept bool
	}{
		{"one clause changed", terms(body, "계약 조건"), fee("1,420만 원"), true},
		{"the change names no earlier value", terms(body, "계약 조건"), fee(""), false},
		{"part of a longer number", terms(body, "계약 조건"), fee("20만 원"), false},
		{"a single clause", terms("고료 1,420만 원에 금요일 마감", "계약 조건"), fee("1,420만 원"), false},
		{"a current state is replaced whole", terms(body, StateSlot), fee("1,420만 원"), false},
		{"its own slot", terms(body, "고료"), fee("1,420만 원"), false},
	} {
		k := Known{Names: []KnownName{{ID: "N1", Name: "세아", Type: "person"}}, Memories: []KnownMemory{tc.old, tc.by}}
		if got := !Superseded(k)["M1"]; got != tc.kept {
			t.Errorf("%s: kept %t, want %t", tc.name, got, tc.kept)
		}
		if got := slices.Equal(PartlyChanged(k)["M1"], []string{"고료"}); got != tc.kept {
			t.Errorf("%s: partly changed %v", tc.name, PartlyChanged(k))
		}
	}
}

func TestToldInFull(t *testing.T) {
	row := func(kind, target, who string, turn int, k Knows) KnownAwareness {
		k.Who = who
		return KnownAwareness{Target: target, Kind: kind, Turn: turn, Knows: k}
	}
	hidden := row("hide_from", "M1", "N2", 3, Knows{})
	for _, tc := range []struct {
		name string
		row  KnownAwareness
		want bool
	}{
		{"told later", row("knows", "M1", "N2", 4, Knows{}), true},
		{"knew before it was hidden", row("knows", "M1", "N2", 2, Knows{}), false},
		{"told in part", row("knows", "M1", "N2", 4, Knows{Extent: "부분"}), false},
		{"guessed", row("knows", "M1", "N2", 4, Knows{Via: "추측"}), false},
		{"another person", row("knows", "M1", "N3", 4, Knows{}), false},
		{"one value of it", row("knows", "M1.1", "N2", 4, Knows{}), false},
	} {
		if got := toldInFull([]KnownAwareness{hidden, tc.row})(hidden); got != tc.want {
			t.Errorf("%s: %t", tc.name, got)
		}
	}
	if toldInFull(nil)(KnownAwareness{Target: "M1", Kind: "hide_from"}) {
		t.Error("a boundary without a person was resolved")
	}
}

// A record nobody is kept from any more goes like any other when the reading
// range is over its ceiling; one still hidden from anybody stays.
func TestSelectWithinReleasesAToldSecret(t *testing.T) {
	k := Known{
		Names: []KnownName{{ID: "N1", Name: "세아"}, {ID: "N2", Name: "지우"}, {ID: "N3", Name: "민재"}},
		Memories: []KnownMemory{{ID: "M1", Turn: 1, Memory: Memory{Kind: "fact", About: "N1", Slot: "비밀",
			Body: strings.Repeat("세아는 오래 숨긴 사정이 있다. ", 20)}}},
		Awareness: []KnownAwareness{
			{Target: "M1", Kind: "hide_from", Turn: 1, Knows: Knows{Who: "N2"}},
			{Target: "M1", Kind: "unaware", Turn: 1, Knows: Knows{Who: "N3"}},
			{Target: "M1", Kind: "knows", Turn: 2, Knows: Knows{Who: "N2"}},
		},
	}
	shown := func() bool {
		sel, _ := SelectWithin(k, "세아가 앉았다", nil, 60)
		return slices.Contains(shownIDs(sel), "M1")
	}
	if !shown() {
		t.Fatal("a record one person still does not know was left out")
	}
	k.Awareness = append(k.Awareness, KnownAwareness{Target: "M1", Kind: "knows", Turn: 3, Knows: Knows{Who: "N3", Extent: "부분"}})
	if !shown() {
		t.Fatal("partial knowledge released the record")
	}
	k.Awareness = append(k.Awareness, KnownAwareness{Target: "M1", Kind: "knows", Turn: 4, Knows: Knows{Who: "N3"}})
	if shown() {
		t.Fatal("a record everybody was told of is still pinned over the ceiling")
	}
}

// A place an event set is over once a later turn sets the place again, even
// when the later record names nothing by was.
func TestSupersededStalePlaceEffects(t *testing.T) {
	event := func(id string, turn int, scope string, effects ...Effect) KnownMemory {
		return KnownMemory{ID: id, Turn: turn, Memory: Memory{Kind: "event", Body: "움직였다", Scope: scope, Effects: effects}}
	}
	place := func(who, value string) Effect { return Effect{About: who, Slot: PlaceStateSlot, Value: value} }
	k := Known{
		Names:     []KnownName{{ID: "N1", Name: "세아", Type: "person"}, {ID: "N2", Name: "흑발의 여인", Type: "person"}, {ID: "N3", Name: "지우", Type: "person"}},
		Relations: []KnownRelation{{ID: "R1", Name: "N2", SameAs: "N1"}},
		Memories: []KnownMemory{
			event("M1", 1, "", place("N1", "항구"), Effect{About: "N1", Slot: "지금/몸", Value: "지침"}, place("N3", "여관")),
			event("M2", 2, "", place("N2", "시장"), Effect{About: "N1", Slot: "지금/몸", Value: "배고픔"}),
			event("M3", 3, "", Effect{About: "N1", Slot: "now/location", Value: "성문"}),
			event("M4", 4, "어린 시절", place("N1", "바닷가")),
		},
	}
	sup := Superseded(k)
	for _, ref := range []string{"M1.1", "M2.1"} {
		if !sup[ref] {
			t.Errorf("%s is still read as the current place", ref)
		}
	}
	// the latest place, the body states (several values at once), another
	// person's place, a scope's own place and what happened all stay
	for _, ref := range []string{"M3.1", "M1.2", "M2.2", "M1.3", "M4.1", "M1"} {
		if sup[ref] {
			t.Errorf("%s was replaced without a was", ref)
		}
	}
	if len(KeptEvents(k)) != 0 {
		t.Errorf("no was names an event: %v", KeptEvents(k))
	}
	// a current state fact ends the earlier value too; one turn's two do not
	// order each other
	k.Memories = append(k.Memories, KnownMemory{ID: "M5", Turn: 5, Memory: Memory{Kind: "fact", Mode: "상태", About: "N1", Slot: PlaceStateSlot, Body: "세아는 배에 있다"}},
		event("M6", 5, "", place("N1", "갑판")))
	sup = Superseded(k)
	if !sup["M3.1"] || sup["M5"] || sup["M6.1"] {
		t.Errorf("after a later state: %v", sup)
	}
}
