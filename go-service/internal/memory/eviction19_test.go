package memory

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestKnownRecallOutlastsPlainNamesAtKoreanRuneCeilings(t *testing.T) {
	k := Known{
		Names:  []KnownName{{ID: "N1", Name: "민재"}},
		Scenes: []KnownScene{{ID: "S1", Turn: 5, Change: "open"}},
		Memories: []KnownMemory{
			{ID: "M1", Turn: 1, Memory: Memory{Kind: "event", Body: "청동열쇠 분실"}},
			{ID: "M2", Turn: 2, Memory: Memory{Kind: "fact", About: "N1", Body: "은빛나침반 첫 소유자"}},
			{ID: "M3", Turn: 3, Memory: Memory{Kind: "fact", About: "N1", Body: "민재는 장학생이다"}},
			{ID: "M4", Turn: 4, Memory: Memory{Kind: "fact", About: "N1", Body: "민재는 열한 살이다"}},
			{ID: "M5", Turn: 5, Memory: Memory{Kind: "event", Body: "비밀통로 발견"}},
			{ID: "M6", Turn: 1, Memory: Memory{Kind: "fact", About: "N1", Mode: "의무", Standing: true, Body: "안전수칙 준수"}},
		},
	}
	text := "민재가 청동열쇠, 은빛나침반, 비밀통로, 안전수칙을 언급했다"
	full, why := selectKnown(k, text, nil, nil, nil, true, true)
	for id, want := range map[string]int{"M1": shownRecall, "M2": shownRecall, "M3": shownByName, "M4": shownByName, "M5": shownScene, "M6": shownKept} {
		if got, ok := why[id]; !ok || got != want {
			t.Errorf("%s tier = %d, shown = %v, want %d", id, got, ok, want)
		}
	}
	sup := Superseded(k)
	all := RenderKnown(full, sup)
	size := utf8.RuneCountInString(all)
	if len(all) <= size {
		t.Fatal("fixture must have multibyte text")
	}
	for _, max := range []int{0, size} {
		sel, omitted := SelectWithin(k, text, nil, max)
		if shown := RenderKnown(sel, sup); omitted != 0 || shown != all {
			t.Fatalf("max %d left out %d:\n%s", max, omitted, shown)
		}
	}

	one, omitted := SelectWithin(k, text, nil, size-1)
	if got := knownMemoryIDs(one); omitted != 1 || !slices.Equal(got, []string{"M1", "M2", "M4", "M5", "M6"}) {
		t.Fatalf("one rune below full size retained %v and omitted %d", got, omitted)
	}
	two, omitted := SelectWithin(k, text, nil, utf8.RuneCountInString(RenderKnown(one, sup))-1)
	if got := knownMemoryIDs(two); omitted != 2 || !slices.Equal(got, []string{"M1", "M2", "M5", "M6"}) {
		t.Fatalf("tight ceiling retained %v and omitted %d", got, omitted)
	}
	max := utf8.RuneCountInString(RenderKnown(two, sup))
	sel, omitted := SelectWithin(k, text, nil, max)
	if shown := RenderKnown(sel, sup); omitted != 2 || utf8.RuneCountInString(shown) != max || len(shown) <= max {
		t.Fatalf("max %d omitted %d, rendered %d runes and %d bytes", max, omitted, utf8.RuneCountInString(shown), len(shown))
	}
}

func TestKnownCeilingKeepsOversizedProtectedContent(t *testing.T) {
	text := "민재가 봉인문서를 찾는다"
	k := Known{
		Names: []KnownName{{ID: "N1", Name: "민재"}, {ID: "N2", Name: "서윤"}},
		Memories: []KnownMemory{
			{ID: "M1", Turn: 1, Memory: Memory{Kind: "fact", About: "N1", Body: "봉인문서 " + strings.Repeat("가", 50000)}},
			{ID: "M2", Turn: 2, Memory: Memory{Kind: "fact", About: "N1", Body: "민재는 장학생이다"}},
		},
		Awareness: []KnownAwareness{{Target: "M1", Kind: "hide_from", Knows: Knows{Who: "N2"}}},
	}
	sel, omitted := SelectWithin(k, text, nil, 50000)
	got := RenderKnown(sel, Superseded(k))
	if shown := knownMemoryIDs(sel); omitted != 1 || !slices.Equal(shown, []string{"M1"}) || utf8.RuneCountInString(got) <= 50000 {
		t.Fatalf("protected set retained %v and omitted %d, rendered %d runes", shown, omitted, utf8.RuneCountInString(got))
	}
	if !strings.Contains(got, k.Memories[0].Body) || !strings.Contains(got, "hide_from") {
		t.Fatal("protected record lost text or awareness")
	}
}

func TestKnownSupersededRecallLeavesBeforeCurrentNamedValue(t *testing.T) {
	k := Known{
		Names: []KnownName{{ID: "N1", Name: "민재"}},
		Memories: []KnownMemory{
			{ID: "M2", Turn: 2, Memory: Memory{Kind: "fact", About: "N1", Slot: "보관함", Body: "은빛나침반 보관"}},
			{ID: "M3", Turn: 3, Memory: Memory{Kind: "fact", About: "N1", Body: "봉인문서 소유"}},
			{ID: "M9", Turn: 9, Memory: Memory{Kind: "fact", About: "N1", Slot: "보관함", Body: "붉은열쇠 보관", Was: Refs{"M2"}}},
		},
	}
	const input = "민재가 은빛나침반, 봉인문서 이야기를 꺼냈다"
	full, _ := SelectWithin(k, input, nil, 0)
	sup := Superseded(k)
	rendered := RenderKnown(full, sup)
	if ids := knownMemoryIDs(full); !slices.Equal(ids, []string{"M2", "M3", "M9"}) || !strings.Contains(rendered, "earlier value") {
		t.Fatalf("full selection %v:\n%s", ids, rendered)
	}
	one, omitted := SelectWithin(k, input, nil, utf8.RuneCountInString(rendered)-1)
	if ids := knownMemoryIDs(one); omitted != 1 || !slices.Equal(ids, []string{"M3", "M9"}) {
		t.Fatalf("first eviction retained %v, omitted %d", ids, omitted)
	}
	two, omitted := SelectWithin(k, input, nil, utf8.RuneCountInString(RenderKnown(one, sup))-1)
	if ids := knownMemoryIDs(two); omitted != 2 || !slices.Equal(ids, []string{"M3"}) {
		t.Fatalf("second eviction retained %v, omitted %d", ids, omitted)
	}
}

func knownMemoryIDs(sel Selection) []string {
	ids := make([]string, 0, len(sel.Memories))
	for _, m := range sel.Memories {
		ids = append(ids, m.ID)
	}
	return ids
}
