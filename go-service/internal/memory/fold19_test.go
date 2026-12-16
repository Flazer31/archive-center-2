package memory

import (
	"slices"
	"testing"
)

// 1.9: only a single-valued state (where someone is) replaces an earlier one
// on its own; body conditions and carried things coexist until the answer
// names the one that changed under "was". Names here are made up.

func stateFact(about, slot, body string) Memory {
	return Memory{Kind: "fact", Mode: "상태", Slot: slot, About: about, Body: body}
}

// store adds a folded answer to k as turn n, keeping the ids of the answer.
func store(k *Known, turn int, out Output) {
	for _, m := range out.Memories {
		k.Memories = append(k.Memories, KnownMemory{ID: m.ID, Turn: turn, Memory: m})
	}
}

func currentIDs(k Known) []string {
	var ids []string
	for _, m := range CurrentFacts(k) {
		ids = append(ids, m.ID)
	}
	slices.Sort(ids)
	return ids
}

func foldOne(t *testing.T, k Known, ms ...Memory) Output {
	t.Helper()
	got, notes := Fold(Output{Memories: ms}, k)
	if len(notes) != 0 {
		t.Fatalf("notes %v", notes)
	}
	return got
}

func TestFold19InjuryStaysAfterIllness(t *testing.T) {
	k := Known{Memories: []KnownMemory{
		{ID: "M1", Turn: 1, Memory: stateFact("N1", "지금/몸", "가람은 왼쪽 어깨를 다쳤다.")},
	}}
	ill := stateFact("N1", "지금/몸", "가람은 감기에 걸렸다.")
	ill.ID = "M2"
	got := foldOne(t, k, ill)
	if len(got.Memories[0].Was) != 0 {
		t.Fatalf("an illness named %v, want the injury kept", got.Memories[0].Was)
	}
	store(&k, 2, got)
	if ids := currentIDs(k); !slices.Equal(ids, []string{"M1", "M2"}) {
		t.Fatalf("current %v, want the injury and the illness", ids)
	}
	// the shoulder heals: the answer names the injury, the illness stays
	healed := stateFact("N1", "지금/몸", "가람의 어깨는 다 나았다.")
	healed.ID, healed.Was = "M3", Refs{"M1"}
	got = foldOne(t, k, healed)
	if w := got.Memories[0].Was; !slices.Equal(w, Refs{"M1"}) {
		t.Fatalf("recovery names %v, want only the injury", w)
	}
	store(&k, 3, got)
	if ids := currentIDs(k); !slices.Equal(ids, []string{"M2", "M3"}) {
		t.Fatalf("current %v, want the illness and the recovery", ids)
	}
}

func TestFold19CarriedKeyStaysAfterCoat(t *testing.T) {
	k := Known{Memories: []KnownMemory{
		{ID: "M1", Turn: 1, Memory: stateFact("N1", "지금/차림·소지", "가람은 은열쇠를 주머니에 지녔다.")},
		{ID: "M2", Turn: 1, Memory: stateFact("N1", "지금/차림·소지", "가람은 회색 망토를 걸쳤다.")},
	}}
	coat := stateFact("N1", "지금/차림·소지", "가람은 검은 외투를 걸쳤다.")
	coat.ID = "M3"
	got := foldOne(t, k, coat)
	if len(got.Memories[0].Was) != 0 {
		t.Fatalf("a new coat named %v on its own", got.Memories[0].Was)
	}
	// the answer names the cloak it replaced: the key stays
	coat.Was = Refs{"M2"}
	got = foldOne(t, k, coat)
	if w := got.Memories[0].Was; !slices.Equal(w, Refs{"M2"}) {
		t.Fatalf("coat names %v, want only the old cloak", w)
	}
	store(&k, 2, got)
	if ids := currentIDs(k); !slices.Equal(ids, []string{"M1", "M3"}) {
		t.Fatalf("current %v, want the key and the coat", ids)
	}
}

func TestFold19PlaceStillReplaced(t *testing.T) {
	k := Known{}
	for i, body := range []string{"가람은 성문 앞에 있다.", "가람은 시장에 있다.", "가람은 여관에 있다."} {
		m := stateFact("N1", "지금/위치", body)
		m.ID = []string{"MA", "MB", "MC"}[i]
		got := foldOne(t, k, m)
		if i > 0 {
			prev := []string{"MA", "MB"}[i-1]
			if w := got.Memories[0].Was; !slices.Equal(w, Refs{prev}) {
				t.Fatalf("place %s names %v, want %s", m.ID, w, prev)
			}
		}
		store(&k, i+1, got)
	}
	if ids := currentIDs(k); !slices.Equal(ids, []string{"MC"}) {
		t.Fatalf("current %v, want only the last place", ids)
	}
	// a place named under "was" by the answer is not named twice
	m := stateFact("N1", "지금/위치", "가람은 부엌에 있다.")
	m.ID, m.Was = "MD", Refs{"MC"}
	if w := foldOne(t, k, m).Memories[0].Was; !slices.Equal(w, Refs{"MC"}) {
		t.Fatalf("explicit place names %v", w)
	}
	// a flashback place does not replace where someone is now
	fb := stateFact("N1", "지금/위치", "어릴 적 가람은 바닷가에 살았다.")
	fb.ID, fb.Scope = "ME", "flashback"
	if w := foldOne(t, k, fb).Memories[0].Was; len(w) != 0 {
		t.Fatalf("a flashback place names %v", w)
	}
}

func TestFold19WholeStateKeepsAspects(t *testing.T) {
	k := Known{Memories: []KnownMemory{
		{ID: "M1", Turn: 1, Memory: stateFact("N1", "지금/몸", "가람은 왼쪽 어깨를 다쳤다.")},
		{ID: "M2", Turn: 1, Memory: stateFact("N1", "지금/차림·소지", "가람은 은열쇠를 주머니에 지녔다.")},
		{ID: "M3", Turn: 1, Memory: stateFact("N1", "지금/위치", "가람은 침실에 있다.")},
		{ID: "M4", Turn: 1, Memory: stateFact("N1", StateSlot, "가람은 깨어 있다.")},
	}}
	sleep := stateFact("N1", StateSlot, "가람은 잠들었다.")
	sleep.ID = "M5"
	got := foldOne(t, k, sleep)
	// a legacy whole state is still replaced by the next whole state
	if w := got.Memories[0].Was; !slices.Equal(w, Refs{"M4"}) {
		t.Fatalf("sleep names %v, want only the earlier whole state", w)
	}
	store(&k, 2, got)
	if ids := currentIDs(k); !slices.Equal(ids, []string{"M1", "M2", "M3", "M5"}) {
		t.Fatalf("current %v, want every aspect kept", ids)
	}
	// the answer may still retire an aspect it names
	drop := stateFact("N1", StateSlot, "가람은 열쇠를 베개 밑에 두고 잠들었다.")
	drop.ID, drop.Was = "M6", Refs{"M2"}
	got = foldOne(t, k, drop)
	if w := got.Memories[0].Was; !slices.Equal(w, Refs{"M2", "M5"}) {
		t.Fatalf("named whole state names %v", w)
	}
	store(&k, 3, got)
	if ids := currentIDs(k); !slices.Equal(ids, []string{"M1", "M3", "M6"}) {
		t.Fatalf("current %v", ids)
	}
	// a body or carried state never replaces a whole state on its own
	k2 := Known{Memories: []KnownMemory{
		{ID: "W1", Turn: 1, Memory: stateFact("N1", StateSlot, "가람은 복도에 있고 튜닉을 입었다.")},
	}}
	body := stateFact("N1", "지금/몸", "가람은 지쳤다.")
	carry := stateFact("N1", "지금/차림·소지", "가람은 등불을 들었다.")
	place := stateFact("N1", "지금/위치", "가람은 침실에 있다.")
	got = foldOne(t, k2, body, carry, place)
	if len(got.Memories[0].Was)+len(got.Memories[1].Was) != 0 || !slices.Equal(got.Memories[2].Was, Refs{"W1"}) {
		t.Fatalf("was %v %v %v", got.Memories[0].Was, got.Memories[1].Was, got.Memories[2].Was)
	}
}

func TestFold19SubjectsAndSiblingsIndependent(t *testing.T) {
	k := Known{Memories: []KnownMemory{
		{ID: "M1", Turn: 1, Memory: stateFact("N1", "지금/위치", "가람은 성문 앞에 있다.")},
		{ID: "M2", Turn: 1, Memory: stateFact("N2", "지금/위치", "다온은 여관에 있다.")},
		{ID: "M3", Turn: 1, Memory: stateFact("N2", "지금/몸", "다온은 발목을 삐었다.")},
	}}
	a := stateFact("N1", "지금/위치", "가람은 시장에 있다.")
	a.ID = "m1"
	b := stateFact("N1", "지금/위치", "가람은 시장 북쪽 좌판 앞에 서 있다.")
	b.ID = "m2"
	c := stateFact("N1", "지금/몸", "가람은 숨이 차다.")
	c.ID = "m3"
	got := foldOne(t, k, a, b, c)
	// same-turn place siblings both name only the prior turn's place, never
	// each other; another subject is untouched
	for i, want := range []Refs{{"M1"}, {"M1"}, nil} {
		if w := got.Memories[i].Was; !slices.Equal(w, want) {
			t.Fatalf("memories[%d] names %v, want %v", i, w, want)
		}
	}
	store(&k, 2, got)
	if ids := currentIDs(k); !slices.Equal(ids, []string{"M2", "M3", "m1", "m2", "m3"}) {
		t.Fatalf("current %v", ids)
	}
	// the answer's own list is not changed
	if len(a.Was) != 0 {
		t.Fatal("caller's memory changed")
	}
}

func TestFold19FlashbacksDoNotReplaceEachOther(t *testing.T) {
	k := Known{}
	fb1 := stateFact("N1", "지금/위치", "어릴 적 가람은 바닷가에 살았다.")
	fb1.ID, fb1.Scope = "F1", "flashback"
	store(&k, 1, foldOne(t, k, fb1))
	fb2 := stateFact("N1", "지금/위치", "소년 시절 가람은 산속 절에 있었다.")
	fb2.ID, fb2.Scope = "F2", "flashback"
	got := foldOne(t, k, fb2)
	if w := got.Memories[0].Was; len(w) != 0 {
		t.Fatalf("a flashback place names %v, want the earlier flashback kept", w)
	}
	store(&k, 2, got)
	if ids := currentIDs(k); !slices.Equal(ids, []string{"F1", "F2"}) {
		t.Fatalf("current %v, want both flashbacks", ids)
	}
	// two plans of the same subject coexist too
	pl1 := stateFact("N2", "지금/위치", "내일 나래는 항구에 간다.")
	pl1.ID, pl1.Scope = "P1", "plan"
	store(&k, 3, foldOne(t, k, pl1))
	pl2 := stateFact("N2", "지금/위치", "모레 나래는 성에 간다.")
	pl2.ID, pl2.Scope = "P2", "plan"
	if w := foldOne(t, k, pl2).Memories[0].Was; len(w) != 0 {
		t.Fatalf("a plan names %v, want the earlier plan kept", w)
	}
	// an explicit "was" still retires the flashback it names
	fb3 := stateFact("N1", "지금/위치", "그 무렵 가람은 바닷가를 떠났다.")
	fb3.ID, fb3.Scope, fb3.Was = "F3", "flashback", Refs{"F1"}
	got = foldOne(t, k, fb3)
	if w := got.Memories[0].Was; !slices.Equal(w, Refs{"F1"}) {
		t.Fatalf("explicit flashback names %v, want F1", w)
	}
	store(&k, 4, got)
	if ids := currentIDs(k); !slices.Equal(ids, []string{"F2", "F3", "P1"}) {
		t.Fatalf("current %v, want F2, F3 and the plan", ids)
	}
}

func TestFold19CurrentAndFlashbackIndependent(t *testing.T) {
	old := stateFact("N1", "지금/위치", "어릴 적 가람은 바닷가에 살았다.")
	old.Scope = "flashback"
	k := Known{Memories: []KnownMemory{{ID: "F1", Turn: 1, Memory: old}}}
	// a current place does not replace the flashback
	now := stateFact("N1", "지금/위치", "가람은 여관에 있다.")
	now.ID = "C1"
	got := foldOne(t, k, now)
	if w := got.Memories[0].Was; len(w) != 0 {
		t.Fatalf("a current place names %v, want the flashback kept", w)
	}
	store(&k, 2, got)
	// a flashback place does not replace the current one
	fb := stateFact("N1", "지금/위치", "소년 시절 가람은 산속 절에 있었다.")
	fb.ID, fb.Scope = "F2", "flashback"
	got = foldOne(t, k, fb)
	if w := got.Memories[0].Was; len(w) != 0 {
		t.Fatalf("a flashback place names %v, want the current place kept", w)
	}
	store(&k, 3, got)
	if ids := currentIDs(k); !slices.Equal(ids, []string{"C1", "F1", "F2"}) {
		t.Fatalf("current %v", ids)
	}
	// the next current place still replaces only the current one
	next := stateFact("N1", "지금/위치", "가람은 시장에 있다.")
	next.ID = "C2"
	if w := foldOne(t, k, next).Memories[0].Was; !slices.Equal(w, Refs{"C1"}) {
		t.Fatalf("next current place names %v, want C1", w)
	}
}
