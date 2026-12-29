package memory

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestCriticGate2StructureAppendix(t *testing.T) {
	const added = `
- When THIS TURN commits the same participants to an incompatible replacement for the same plan, close each displaced OPEN item by ref with status "changed" and how. Keep alternatives, unfinished parts and standing rules open unless actually ended.
- For a changed balance or progress measure, reuse its exact KNOWN about and slot and set effect.was to the matching prior effect ID or fact ID. Keep distinct accounts, items and measures separate.
- Record the stated prior value in before, the resulting total in value and the signed change in delta. Leave unknown values empty. Record explicit progress counts in effects, preserving their unit and denominator.
- In any language, add a boundary on each item that reveals the same withheld truth, including indirect mentions or plans to tell it later. Use unaware for supported ignorance and hide_from for actual withholding. Keep unrelated public details separate.`
	if !strings.HasSuffix(StructureRules, added) {
		t.Fatal("default structure appendix must end with the four Gate 2 rules")
	}
	for _, rule := range strings.Split(strings.TrimPrefix(added, "\n"), "\n") {
		if strings.Contains(CustomPromptStructureRules, rule) {
			t.Fatalf("custom structure appendix contains Gate 2 rule %q", rule)
		}
	}
}

func TestCriticGate2ReplacementClosesOnlyDisplacedPlan(t *testing.T) {
	for _, tc := range []struct {
		name string
		plan Memory
	}{
		{"joint goal", Memory{Kind: "fact", Mode: "공동 목표", About: "N1", To: Who{"N2"}, Body: "Mina and Dev agreed to hold the workshop indoors."}},
		{"personal goal", Memory{Kind: "view", Aspect: "goal", Owner: "N1", Body: "Mina planned to hold her part of the workshop indoors."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			known := Known{
				Names:  []KnownName{{ID: "N1", Name: "Mina"}, {ID: "N2", Name: "Dev"}},
				Scenes: []KnownScene{{ID: "S1", Change: "open", Turn: 1}},
				Memories: []KnownMemory{
					{ID: "M1", Turn: 1, Memory: tc.plan},
					{ID: "M2", Turn: 1, Memory: Memory{Kind: "view", Aspect: "goal", Owner: "N1", Body: "Mina is considering an evening workshop as a separate option."}},
					{ID: "M3", Turn: 1, Memory: Memory{Kind: "fact", Mode: "공동 목표", About: "N1", To: Who{"N2"}, Body: "Mina and Dev will prepare signs and handouts. The handouts are unfinished."}},
					{ID: "M4", Turn: 1, Memory: Memory{Kind: "fact", Mode: "의무", About: "N1", Standing: true, Body: "Mina must keep the workshop exits clear."}},
				},
			}
			const turn = "Mina and Dev agreed to hold the workshop outdoors instead of indoors."
			before, _ := SelectWithin(known, turn, nil, 0)
			if !maps.Equal(before.Open, map[string]bool{"M1": true, "M2": true, "M3": true, "M4": true}) {
				t.Fatalf("OPEN before replacement = %v", before.Open)
			}
			folded := parseFoldCriticGate2(t, `{
				"memories":[
					{"id":"m1","kind":"event","body":"Mina and Dev agreed to move the workshop outdoors.","roles":{"actor":["N1","N2"]}},
					{"id":"m2","kind":"fact","mode":"공동 목표","about":"N1","to":"N2","body":"Mina and Dev will hold the workshop outdoors."}
				],
				"closed":[{"ref":"M1","status":"changed","how":"Mina and Dev replaced the indoor workshop with an outdoor workshop."}]
			}`, known)
			if len(folded.Closed) != 0 || len(folded.Memories) != 2 {
				t.Fatalf("folded closure = %+v", folded)
			}
			want := []Effect{{About: "M1", Status: "changed", How: "Mina and Dev replaced the indoor workshop with an outdoor workshop."}}
			if got := folded.Memories[0].Effects; !reflect.DeepEqual(got, want) {
				t.Fatalf("closure effects = %+v, want %+v", got, want)
			}
			known.Memories = append(known.Memories,
				KnownMemory{ID: "M5", Turn: 2, Memory: folded.Memories[0]},
				KnownMemory{ID: "M6", Turn: 2, Memory: folded.Memories[1]},
			)
			after, _ := SelectWithin(known, turn, nil, 0)
			if !maps.Equal(after.Open, map[string]bool{"M2": true, "M3": true, "M4": true, "M6": true}) {
				t.Fatalf("OPEN after replacement = %v", after.Open)
			}
		})
	}
}

func TestCriticGate2NumericPredecessorsAndUnknownTotal(t *testing.T) {
	known := Known{Memories: []KnownMemory{
		{ID: "M2", Turn: 1, Memory: Memory{Kind: "fact", Mode: "상태", About: "N1", Slot: "savings balance", Body: "Savings held 40 credits."}},
		{ID: "M3", Turn: 1, Memory: Memory{Kind: "fact", Mode: "상태", About: "N2", Slot: "savings balance", Body: "Savings held 40 credits."}},
		{ID: "M84", Turn: 2, Memory: Memory{Kind: "event", Body: "Recorded cash and transit balances.", Effects: []Effect{
			{About: "N1", Slot: "cash balance", Value: "120 credits"},
			{About: "N1", Slot: "transit balance", Value: "120 credits"},
		}}},
	}}
	folded := parseFoldCriticGate2(t, `{"memories":[{
		"id":"m1","kind":"event","body":"Added 15 credits to cash. A savings fee of 5 credits posted, and the resulting balance was unavailable.",
		"effects":[
			{"about":"N1","slot":"cash balance","before":"120 credits","value":"135 credits","delta":"+15 credits","was":"M84.1"},
			{"about":"N1","slot":"savings balance","before":"40 credits","value":"","delta":"-5 credits","was":"M2"}
		]
	}]}`, known)
	want := []Effect{
		{About: "N1", Slot: "cash balance", Before: "120 credits", Value: "135 credits", Delta: "+15 credits", Was: Refs{"M84.1"}},
		{About: "N1", Slot: "savings balance", Before: "40 credits", Delta: "-5 credits", Was: Refs{"M2"}},
	}
	if len(folded.Memories) != 1 || !reflect.DeepEqual(folded.Memories[0].Effects, want) {
		t.Fatalf("folded balance effects = %+v, want %+v", folded.Memories, want)
	}
	known.Memories = append(known.Memories, KnownMemory{ID: "M85", Turn: 3, Memory: folded.Memories[0]})
	if got := Superseded(known); !maps.Equal(got, map[string]bool{"M84.1": true, "M2": true}) {
		t.Fatalf("superseded balances = %v", got)
	}
}

func TestCriticGate2ProgressPreservesUnitsAndDenominators(t *testing.T) {
	folded := parseFoldCriticGate2(t, `{"memories":[{
		"id":"m1","kind":"event","body":"교정은 12/20쪽까지 끝났다. The translation reached 3/5 chapters.",
		"effects":[
			{"about":"N1","slot":"교정 진행","value":"12/20쪽"},
			{"about":"N1","slot":"translation progress","value":"3/5 chapters"}
		]
	}]}`, Known{})
	want := []Effect{
		{About: "N1", Slot: "교정 진행", Value: "12/20쪽"},
		{About: "N1", Slot: "translation progress", Value: "3/5 chapters"},
	}
	if len(folded.Memories) != 1 || !reflect.DeepEqual(folded.Memories[0].Effects, want) {
		t.Fatalf("folded progress effects = %+v, want %+v", folded.Memories, want)
	}
}

func TestCriticGate2MultilingualWithholdingStaysItemScoped(t *testing.T) {
	for _, tc := range []struct {
		lang, secret, indirect, later, public string
	}{
		{"ko", "예비 열쇠는 벽 안에 있다.", "미나는 벽 속의 예비품을 에둘러 언급했다.", "미나는 벽 속 열쇠를 나중에 알려 줄 생각이다.", "작업장은 아홉 시에 문을 연다."},
		{"en", "The spare key is inside the wall.", "Mina alluded to the spare behind the plaster.", "Mina plans to tell Dev about the key in the wall later.", "The workshop opens at nine."},
		{"ja", "予備の鍵は壁の中にある。", "ミナは壁の中の予備の品をほのめかした。", "ミナは壁の中の鍵のことを後で伝えるつもりだ。", "工房は九時に開く。"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			folded := parseFoldCriticGate2(t, fmt.Sprintf(`{
				"memories":[
					{"id":"m1","kind":"fact","about":"N1","body":%q},
					{"id":"m2","kind":"event","body":%q,"roles":{"speaker":["N1"]}},
					{"id":"m3","kind":"view","aspect":"intent","owner":"N1","basis":{"ref":"m1"},"body":%q},
					{"id":"m4","kind":"fact","about":"N1","body":%q}
				],
				"boundaries":[
					{"on":"m1","unaware":["N2"],"hide_from":["N3"]},
					{"on":"m2","unaware":["N2"],"hide_from":["N3"]},
					{"on":"m3","unaware":["N2"],"hide_from":["N3"]}
				]
			}`, tc.secret, tc.indirect, tc.later, tc.public), Known{})
			if len(folded.Boundaries) != 0 || len(folded.Memories) != 4 {
				t.Fatalf("folded boundaries = %+v", folded)
			}
			for i, body := range []string{tc.secret, tc.indirect, tc.later, tc.public} {
				m := folded.Memories[i]
				if m.Body != body {
					t.Errorf("item %d body = %q, want %q", i+1, m.Body, body)
				}
				if i == 3 {
					if len(m.Unaware)+len(m.HideFrom)+len(m.Knows) != 0 {
						t.Errorf("public sibling inherited awareness: %+v", m.Awareness)
					}
				} else if !slices.Equal(m.Unaware, Who{"N2"}) || !slices.Equal(m.HideFrom, Who{"N3"}) || len(m.Knows) != 0 {
					t.Errorf("item %s awareness = %+v", m.ID, m.Awareness)
				}
			}
		})
	}
}

func parseFoldCriticGate2(t *testing.T, raw string, known Known) Output {
	t.Helper()
	parsed, notes := Parse(raw)
	if len(notes) != 0 {
		t.Fatalf("parse notes = %v", notes)
	}
	folded, notes := Fold(parsed, known)
	if len(notes) != 0 {
		t.Fatalf("fold notes = %v", notes)
	}
	return folded
}
