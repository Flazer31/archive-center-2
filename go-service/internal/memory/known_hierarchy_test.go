package memory

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestKnownHierarchyAtTurn5000(t *testing.T) {
	k := Known{
		Names: []KnownName{
			{ID: "N1", Name: "레나", Turn: 1}, {ID: "N2", Name: "민서", Turn: 1},
			{ID: "N3", Name: "도윤", Turn: 1}, {ID: "N4", Name: "서아", Turn: 1},
		},
		Scenes: []KnownScene{{ID: "S1", Change: "open", Turn: 500}},
		Memories: []KnownMemory{
			{ID: "M1", Turn: 1, Memory: Memory{Kind: "fact", Mode: "정체", About: "N1", Body: "북항 선박 검사관"}},
			{ID: "M2", Turn: 1, Memory: Memory{Kind: "fact", Mode: "정체", About: "N2", Body: "유리공예 조합원"}},
			{ID: "M3", Turn: 2, Memory: Memory{Kind: "event", Body: "빈 금고에서 업무를 시작했다", Effects: []Effect{
				{About: "N1", Slot: "잔액", Value: "62만 원"}, {About: "N2", Slot: "허가", Value: "유효"},
			}}},
			{ID: "M4", Turn: 3, Memory: Memory{Kind: "fact", Mode: "의무", About: "N3", Standing: true, Body: "개항마다 안전점검"}},
			{ID: "M5", Turn: 4, Memory: Memory{Kind: "fact", Mode: "의무", About: "N3", Body: "기한 전에 선급금 회수"}},
			{ID: "M6", Turn: 5, Memory: Memory{Kind: "fact", Mode: "질문·위험", About: "N3", Body: "격실 잠금장치 파손 원인"}},
			{ID: "M7", Turn: 6, Memory: Memory{Kind: "fact", Mode: "공동 목표", About: "N3+N4", Body: "공동 창고 증축"}},
			{ID: "M8", Turn: 7, Memory: Memory{Kind: "view", Owner: "N3", Aspect: "intent", Body: "갈매기 등대를 매입하려 한다"}},
			{ID: "M9", Turn: 8, Memory: Memory{Kind: "fact", Mode: "경계", About: "N3", Body: "입항 비밀코드"}},
			{ID: "M10", Turn: 9, Memory: Memory{Kind: "fact", Mode: "경계", About: "N3", Body: "이미 공개한 출항 코드"}},
			{ID: "M11", Turn: 9, Memory: Memory{Kind: "view", Owner: "N1", Aspect: "goal", Body: "분실신고를 접수할 생각"}},
			{ID: "M12", Turn: 10, Memory: Memory{Kind: "event", Body: "분실신고 완료", Effects: []Effect{{About: "M11", Status: "fulfilled"}}}},
			{ID: "M13", Turn: 11, Memory: Memory{Kind: "fact", About: "N1", Slot: "세율", Body: "등록 세율 기준은 10%"}},
			{ID: "M14", Turn: 12, Memory: Memory{Kind: "fact", About: "N1", Mode: "상태", Slot: PlaceStateSlot, Body: "동부 제방에 머물고 있다"}},
			{ID: "M15", Turn: 13, Memory: Memory{Kind: "event", Body: "잔액 갱신", Effects: []Effect{
				{About: "N1", Slot: "잔액", Before: "62만 원", Value: "75만 원", Was: Refs{"M3.1"}},
			}}},
		},
		Awareness: []KnownAwareness{
			{Target: "M9", Kind: "hide_from", Turn: 8, Knows: Knows{Who: "N4"}},
			{Target: "M10", Kind: "unaware", Turn: 9, Knows: Knows{Who: "N4"}},
			{Target: "M10", Kind: "knows", Turn: 10, Knows: Knows{Who: "N4"}},
		},
	}
	for turn := 16; turn < 5000; turn++ {
		k.Memories = append(k.Memories, KnownMemory{
			ID: fmt.Sprintf("M%d", turn), Turn: turn,
			Memory: Memory{Kind: "event", Body: "지나가는 소음. " + strings.Repeat("파도와 바람 ", 14)},
		})
	}
	const turnText = "레나가 세율이 변경됐다고 했다. 갈매기 등대는 어떻게 됐지?"
	earlier := make([]string, 4999)
	for i := range earlier {
		earlier[i] = "파도와 바람 소리를 들었다."
	}
	copy(earlier[len(earlier)-5:], []string{"도윤이 오래 전 떠났다.", "고요했다.", "날이 어두워졌다.", "민서가 곁에 다가왔다.", "문이 닫혔다."})
	const ceiling = 50_000
	sup := Superseded(k)
	all, _ := SelectWithin(k, turnText, earlier, 0)
	if utf8.RuneCountInString(RenderKnown(all, sup)) <= ceiling {
		t.Fatal("fixture did not exercise the ceiling")
	}
	sel, left := SelectWithin(k, turnText, earlier, ceiling)
	shown := RenderKnown(sel, sup)
	if used := utf8.RuneCountInString(shown); used > ceiling || left == 0 {
		t.Fatalf("used %d runes, omitted %d memories", used, left)
	}
	for _, id := range []string{"M1", "M2", "M4", "M5", "M6", "M7", "M8", "M9", "M13", "M14", "M4999"} {
		if !slices.Contains(shownIDs(sel), id) {
			t.Errorf("missing %s", id)
		}
	}
	for _, id := range []string{"M10", "M11", "M12", "M500"} {
		if slices.Contains(shownIDs(sel), id) {
			t.Errorf("unexpected %s", id)
		}
	}
	for _, id := range []string{"M4", "M5", "M6", "M7", "M8"} {
		if !sel.Open[id] {
			t.Errorf("%s missing from OPEN", id)
		}
	}
	for _, part := range []string{
		"[M15.1] T13 effect N1", "[M3.2] T2 effect N2", "{M9} hide_from: N4",
		"OPEN (promises, goals and questions not closed yet):", "[M13] T11 | overlap: 세율",
	} {
		if !strings.Contains(shown, part) {
			t.Errorf("missing %q", part)
		}
	}
	if strings.Contains(shown, "[M3.1]") {
		t.Fatal("the superseded detached value resurfaced")
	}
	if len(sel.CheckPairs) != 1 || sel.CheckPairs[0].ID != "M13" {
		t.Fatalf("pairs = %+v", sel.CheckPairs)
	}
	again, otherLeft := SelectWithin(k, turnText, earlier, ceiling)
	if left != otherLeft || shown != RenderKnown(again, sup) {
		t.Fatal("the same reading did not produce the same bytes")
	}

	pinned, _ := SelectWithin(k, turnText, earlier, 50)
	if got := shownIDs(pinned); !slices.Equal(got, []string{"M4", "M5", "M6", "M7", "M9"}) ||
		len(pinned.Effects) != 0 || len(pinned.CheckPairs) != 0 {
		t.Fatalf("overflow included lower tiers or lost a protected record: %v, effects %v, pairs %v",
			got, pinned.Effects, pinned.CheckPairs)
	}
}

// The pre-2.3 selection entry point used by the unchanged eviction fixture.
func selectKnown(k Known, text string, earlier []string, exclude, _ map[string]bool, followAt, cite bool) (Selection, map[string]int) {
	return selectProjected(ProjectKnown(k, StatusEffects(k)), text, earlier, exclude, followAt, cite, knownRead{})
}

func TestKnownLegacyOpenGoalCliff(t *testing.T) {
	k := Known{
		Names:  []KnownName{{ID: "N1", Name: "레나"}, {ID: "N2", Name: "도윤"}},
		Scenes: []KnownScene{{ID: "S1", Change: "open", Turn: 501}},
		Memories: []KnownMemory{
			{ID: "M1", Turn: 1, Memory: Memory{Kind: "fact", Mode: "정체", About: "N1", Body: "북항 검사관"}},
			{ID: "M2", Turn: 2, Memory: Memory{Kind: "event", Effects: []Effect{{About: "N1", Slot: "잔액", Value: "75만 원"}}}},
			{ID: "M3", Turn: 3, Memory: Memory{Kind: "fact", Mode: "의무", Standing: true, About: "N2", Body: "출항 전 안전점검"}},
			{ID: "M4", Turn: 4, Memory: Memory{Kind: "fact", Mode: "의무", About: "N2", Body: "선급금을 정산하기로 했다"}},
		},
	}
	for i := range 250 {
		k.Memories = append(k.Memories, KnownMemory{
			ID: fmt.Sprintf("M%d", 5+i), Turn: 5 + i, Memory: Memory{
				Kind: "view", Owner: "N1", Aspect: "goal", Body: strings.Repeat("지나간 계획의 세부 항목 ", 20),
			},
		})
	}
	k.Memories = append(k.Memories,
		KnownMemory{ID: "M255", Turn: 501, Memory: Memory{Kind: "view", Owner: "N1", Aspect: "intent", Body: strings.Repeat("등대 매입 ", 12_000)}},
		KnownMemory{ID: "M256", Turn: 501, Memory: Memory{Kind: "event", Body: "문이 열렸다"}},
	)
	const ceiling = 12_000
	all, _ := SelectWithin(k, "레나가 항구에 왔다", nil, 0)
	if !all.Open["M255"] || all.Open["M5"] || utf8.RuneCountInString(RenderKnown(all, nil)) <= ceiling {
		t.Fatal("fixture needs a selected over-budget goal and unselected historical goals")
	}
	got, omitted := SelectWithin(k, "레나가 항구에 왔다", nil, ceiling)
	ids := shownIDs(got)
	if !slices.Contains(ids, "M1") || !slices.Contains(ids, "M3") || !slices.Contains(ids, "M4") ||
		slices.ContainsFunc(ids, func(id string) bool { return id != "M1" && id != "M3" && id != "M4" && id != "M256" }) ||
		omitted == 0 || utf8.RuneCountInString(RenderKnown(got, nil)) > ceiling {
		t.Fatalf("selection %v, omitted %d", ids, omitted)
	}
	if len(got.Effects) != 1 || got.Effects[0].Ref != "M2.1" || !got.Open["M3"] || !got.Open["M4"] || got.Open["M255"] {
		t.Fatalf("active effects %+v, open %v", got.Effects, got.Open)
	}
}

func TestScopedStatusEffectsLeaveGoalsAndObligationsOpen(t *testing.T) {
	k := Known{Memories: []KnownMemory{
		{ID: "M1", Turn: 1, Memory: Memory{Kind: "view", Aspect: "goal", Body: "recover the cargo"}},
		{ID: "M2", Turn: 1, Memory: Memory{Kind: "fact", Mode: "의무", Body: "return the cargo"}},
		{ID: "M3", Turn: 2, Memory: Memory{Kind: "event", Scope: " planned ", Effects: []Effect{
			{About: "M1", Status: "fulfilled"}, {About: "M2", Status: "fulfilled"},
		}}},
	}, Scenes: []KnownScene{{ID: "S1", Change: "open", Turn: 1}}}
	sel, _ := SelectWithin(k, "cargo", nil, 0)
	if len(StatusEffects(k)) != 0 || !sel.Open["M1"] || !sel.Open["M2"] {
		t.Fatalf("planned effects closed actual targets: %v, open %v", StatusEffects(k), sel.Open)
	}
	k.Memories[2].Scope = " "
	if got := StatusEffects(k); got["M1"].Ref != "M3.1" || got["M2"].Ref != "M3.2" {
		t.Fatalf("unscoped effects should still close the targets: %v", got)
	}
}

func TestChangesOneClauseRequiresWholeNumber(t *testing.T) {
	fact := Memory{Body: "고료는 1,420만 원, 마감은 금요일"}
	if changesOneClause(fact, Effect{Before: "420만 원"}) || !changesOneClause(fact, Effect{Before: "1,420만 원"}) {
		t.Fatal("a partial numeric amount matched, or the complete amount was lost")
	}
}

func TestKnownUnderCeilingBytesAndEmptyCheckPairs(t *testing.T) {
	k := Known{
		Names: []KnownName{{ID: "N1", Name: "레나", Type: "person", Turn: 1}},
		Memories: []KnownMemory{{ID: "M1", Turn: 1, Memory: Memory{
			Kind: "fact", About: "N1", Mode: "정체", Slot: "직업", Body: "선박 검사관",
		}}},
	}
	const want = "[N1] 레나 (person) T1\n[M1] T1 fact/정체 about N1 slot \"직업\": 선박 검사관\n"
	for _, ceiling := range []int{0, utf8.RuneCountInString(want), 50_000} {
		sel, left := SelectWithin(k, "레나가 걸었다.", nil, ceiling)
		if got := RenderKnown(sel, nil); got != want || left != 0 || CheckPairRunes(sel.CheckPairs) != 0 {
			t.Errorf("ceiling %d left %d, got %q", ceiling, left, got)
		}
	}
}

func TestContradictionPairsAreActiveBoundedAndDeterministic(t *testing.T) {
	k := Known{
		Names: []KnownName{{ID: "N1", Name: "Lena"}, {ID: "N2", Name: "Tess"}},
		Memories: []KnownMemory{
			{ID: "M1", Turn: 1, Memory: Memory{Kind: "event", About: "N1", Body: "Received the licensing notice."}},
			{ID: "M2", Turn: 2, Memory: Memory{Kind: "fact", About: "M1", Slot: "quota", Body: "Ten"}},
			{ID: "M3", Turn: 3, Memory: Memory{Kind: "fact", About: "N1", Slot: "quota", Body: "Eleven"}},
			{ID: "M4", Turn: 3, Memory: Memory{Kind: "fact", About: "N1", Slot: "quota", Body: "Twelve"}},
			{ID: "M5", Turn: 9, Memory: Memory{Kind: "fact", About: "N2", Slot: "quota", Body: "Fourteen"}},
			{ID: "M6", Turn: 5, Memory: Memory{Kind: "fact", About: "N1", Slot: "quota", Body: "Fifteen"}},
			{ID: "M7", Turn: 7, Memory: Memory{Kind: "fact", About: "N1", Slot: "license", Body: "New terms", Was: Refs{"M6"}}},
			{ID: "M8", Turn: 8, Memory: Memory{Kind: "view", Aspect: "goal", Owner: "N1", Body: "Negotiate quota"}},
			{ID: "M9", Turn: 9, Memory: Memory{Kind: "event", Effects: []Effect{{About: "M8", Status: "cancelled"}}}},
		},
	}
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"Lena asks about the quota.", []string{"M2"}},
		{"Lena says the quota changed.", []string{"M3", "M4"}},
		{"Lena says the quota is not thirteen.", []string{"M3", "M4"}},
		{"The quota changed.", nil},
		{"Tessera says the quota changed.", nil},
	} {
		sel := Select(k, tc.text, nil)
		critic, _ := SelectWithin(k, tc.text, nil, 50_000)
		for _, selection := range []Selection{sel, critic} {
			var got []string
			for _, pair := range selection.CheckPairs {
				got = append(got, pair.ID)
				if !slices.Contains(shownIDs(selection), pair.ID) {
					t.Errorf("%s: missing claim %s", tc.text, pair.ID)
				}
			}
			if !slices.Equal(got, tc.want) || CheckPairRunes(selection.CheckPairs) > 2_000 {
				t.Errorf("%s: pairs %v, want %v", tc.text, got, tc.want)
			}
		}
		if critic.Open["M8"] {
			t.Error("cancelled goal is still open")
		}
	}
}

func TestParseOptionalSceneTitleAndEffectDelta(t *testing.T) {
	for _, tc := range []struct {
		raw, title       string
		scenes, memories int
	}{
		{`{}`, "", 0, 0},
		{`{"scenes":[{"id":"s1","change":"open"}],"memories":[{"kind":"event","body":"Received the payment.","effects":[{"value":"75","before":"40"}]}]}`, "", 1, 1},
		{`{"scenes":[{"id":"s1","change":"open","title":"  At the docks\n after dark  "}]}`, "At the docks after dark", 1, 0},
		{`{"scenes":[{"id":"s1","change":"open","title":[]}]}`, "", 1, 0},
		{`{"scenes":[{"change":"open"}],"memories":[{"kind":"event","body":"Received the payment.","effects":[{"value":"75"}]}`, "", 1, 1},
	} {
		out, notes := Parse(tc.raw)
		if Unreadable(notes) || Damaged(out, notes) || len(out.Scenes) != tc.scenes || len(out.Memories) != tc.memories {
			t.Fatalf("%s: got %+v (%v)", tc.raw, out, notes)
		}
		if tc.scenes != 0 && (out.Scenes[0].Title != tc.title || out.Scenes[0].Change != "open") {
			t.Errorf("%s: scene %+v", tc.raw, out.Scenes[0])
		}
		if tc.memories != 0 && (len(out.Memories[0].Effects) != 1 || out.Memories[0].Effects[0].Delta != "" || out.Memories[0].Effects[0].Value != "75") {
			t.Errorf("%s: effects %+v", tc.raw, out.Memories[0].Effects)
		}
	}
}
