package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestWasSecretProtectionChain(t *testing.T) {
	a := func(target, kind string, turn int) memory.KnownAwareness {
		return memory.KnownAwareness{Target: target, Kind: kind, Turn: turn, Knows: memory.Knows{Who: "도윤"}}
	}
	qualified := func(via, extent string) memory.KnownAwareness {
		k := a("M6", "knows", 6)
		k.Via, k.Extent = via, extent
		return k
	}
	for _, tc := range []struct {
		name   string
		prior  []memory.KnownAwareness
		own    []memory.KnownAwareness
		secret bool
		knows  bool
	}{
		{"hidden", []memory.KnownAwareness{a("M2", "hide_from", 2)}, nil, true, false},
		{"unaware", []memory.KnownAwareness{a("M2", "unaware", 2)}, nil, true, false},
		{"currentReveal", []memory.KnownAwareness{a("M2", "hide_from", 2)}, []memory.KnownAwareness{a("M6", "knows", 6)}, false, true},
		{"chainReveal", []memory.KnownAwareness{a("M2", "hide_from", 2), a("M4", "knows", 4)}, nil, true, false},
		{"sameTurnReveal", []memory.KnownAwareness{a("M2", "unaware", 2), a("M4", "knows", 2)}, nil, true, false},
		{"guessed", []memory.KnownAwareness{a("M2", "hide_from", 2)}, []memory.KnownAwareness{qualified("추측", "")}, true, true},
		{"partial", []memory.KnownAwareness{a("M2", "unaware", 2)}, []memory.KnownAwareness{qualified("", "부분")}, true, true},
		{"olderCurrentKnowledge", []memory.KnownAwareness{a("M2", "hide_from", 2)}, []memory.KnownAwareness{a("M6", "knows", 1)}, true, true},
		{"sameTurnCurrentKnowledge", []memory.KnownAwareness{a("M2", "unaware", 2)}, []memory.KnownAwareness{a("M6", "knows", 2)}, false, true},
		{"otherTargetKnowledge", []memory.KnownAwareness{a("M2", "hide_from", 2)}, []memory.KnownAwareness{a("M8", "knows", 8)}, true, true},
		{"priorKnowledgeOnly", []memory.KnownAwareness{a("M2", "knows", 2)}, nil, false, false},
		{"olderKnowledge", []memory.KnownAwareness{a("M2", "hide_from", 2), a("M4", "knows", 1)}, nil, true, false},
		{"general", nil, nil, false, false},
		{"effect", []memory.KnownAwareness{a("M2.1", "hide_from", 2)}, nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			byID := map[string]*memory.KnownMemory{
				"M2": {ID: "M2", Memory: memory.Memory{Was: []string{"M6"}, Effects: []memory.Effect{{}}}},
				"M4": {ID: "M4", Memory: memory.Memory{Was: []string{"M2.1", "missing"}}},
				"M6": {ID: "M6", Memory: memory.Memory{Was: []string{"M4"}}},
			}
			aware := map[string][]memory.KnownAwareness{}
			for _, a := range tc.prior {
				aware[a.Target] = append(aware[a.Target], a)
			}
			got, secret := inheritWasProtection("M6", tc.own, false, byID, aware)
			if secret != tc.secret {
				t.Fatalf("secret=%v, want %v: %+v", secret, tc.secret, got)
			}
			var knows, hidden bool
			for _, a := range got {
				if (a.Kind == "hide_from" || a.Kind == "unaware") && a.Target != "M6" {
					t.Fatalf("inherited boundary targets predecessor: %+v", a)
				}
				knows = knows || a.Kind == "knows"
				hidden = hidden || a.Kind == "hide_from" || a.Kind == "unaware"
			}
			if knows != tc.knows || hidden != tc.secret {
				t.Fatalf("unexpected awareness: %+v", got)
			}
		})
	}
}

func TestWasSecretBoundaryDoesNotQuotePriorBody(t *testing.T) {
	for _, kind := range []string{"hide_from", "unaware"} {
		t.Run(kind, func(t *testing.T) {
			old := &memory.KnownMemory{ID: "M1", Memory: memory.Memory{Body: "private prior value"}}
			cur := &memory.KnownMemory{ID: "M2", Memory: memory.Memory{Body: "replacement value", Was: []string{"M1"}}}
			own, secret := inheritWasProtection(cur.ID, nil, false,
				map[string]*memory.KnownMemory{old.ID: old, cur.ID: cur},
				map[string][]memory.KnownAwareness{old.ID: {{Target: old.ID, Kind: kind, Knows: memory.Knows{Who: "도윤"}}}})
			if !secret {
				t.Fatal("lost inherited protection")
			}
			label := namedBoundary(renderedRecord{memory: cur, carried: own}, nil,
				map[string]bool{old.ID: true, cur.ID: true}, map[string]string{old.ID: old.Body, cur.ID: cur.Body})
			if strings.Contains(label.header+label.suffix+label.compact, old.Body) || strings.Contains(label.suffix, "(what:") {
				t.Fatalf("inherited boundary quotes prior value: %+v", label)
			}
		})
	}
}

func TestDeliverBasisInheritsWasSecret(t *testing.T) {
	db := testDB(t)
	for _, kind := range []string{"hide_from", "unaware"} {
		t.Run(kind, func(t *testing.T) {
			var pairs [][2]string
			for i := 0; i < 12; i++ {
				pairs = append(pairs, [2]string{"장면 " + strconv.Itoa(i), "응답 " + strconv.Itoa(i)})
			}
			input := "부두 밀수 장부 탈취 계획에 대한 리나의 생각은?"
			s := chatOf(t, pairs, input)
			s.Key = "chat:" + kind
			_, old, _ := a24Save(t, db, turnSource(s, 1), `{"memories":[{"id":"m1","kind":"fact","about":"부두","slot":"계획","body":"부두 3번 창고 밀수 장부 탈취","`+kind+`":["도윤"]}]}`)
			_, cur, _ := a24Save(t, db, turnSource(s, 3), `{"memories":[{"id":"m1","kind":"fact","about":"부두","slot":"계획","body":"부두 밀수 장부 탈취는 금요일 새벽 4번 창고로 변경","was":["`+old.Memories[0].ID+`"]}]}`)
			ref := cur.Memories[0].ID
			_, view, _ := a24Save(t, db, turnSource(s, 4), `{"memories":[{"id":"m1","kind":"view","owner":"리나","about":"부두","body":"부두 밀수 장부 탈취 계획이 위험하다고 생각한다","basis":{"via":"추론","ref":"`+ref+`"}}]}`)
			id := view.Memories[0].ID
			for _, budget := range []int{4000, 0} {
				d, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: input, Payload: printsOf(turnSource(s, 11)), Chars: 4000, Secret: budget})
				if err != nil {
					t.Fatal(err)
				}
				if budget == 0 {
					if has(d.IDs, id) {
						t.Fatalf("basis quote escaped secret lane: %q", d.Block)
					}
					continue
				}
				at := slices.Index(d.IDs, id)
				label := "hide from: 도윤"
				if kind == "unaware" {
					label = "unaware: 도윤"
				}
				if at < 0 || !d.SecretIDs[id] || d.SecretChars == 0 {
					t.Fatalf("basis view missing from secret lane: %v, %q", d.IDs, d.Block)
				}
				if !strings.Contains(d.Lines[at], "based on") || !strings.Contains(d.Lines[at], label) {
					t.Fatalf("basis protection missing: %q", d.Lines[at])
				}
			}
		})
	}
}

func TestDeliverWasSecret(t *testing.T) {
	for _, tc := range []struct {
		name, prior, current string
		revealTurn           int
		secret               bool
	}{
		{"hidden", `,"hide_from":["도윤"]`, "", 0, true},
		{"unaware", `,"unaware":["도윤"]`, "", 0, true},
		{"both", `,"hide_from":["도윤"],"unaware":["도윤"]`, "", 0, true},
		{"currentReveal", `,"hide_from":["도윤"]`, `,"knows":[{"who":"도윤"}]`, 0, false},
		{"laterReveal", `,"hide_from":["도윤"]`, "", 6, false},
		{"predecessorReveal", `,"hide_from":["도윤"]`, "", 3, true},
		{"guessed", `,"hide_from":["도윤"]`, `,"knows":[{"who":"도윤","via":"추측"}]`, 0, true},
		{"partial", `,"unaware":["도윤"]`, `,"knows":[{"who":"도윤","extent":"부분"}]`, 0, true},
		{"general", "", "", 0, false},
	} {
		db := testDB(t)
		t.Run(tc.name, func(t *testing.T) {
			var pairs [][2]string
			for i := 1; i <= 12; i++ {
				pairs = append(pairs, [2]string{"장면 " + strconv.Itoa(i), "응답 " + strconv.Itoa(i)})
			}
			input := "부두 밀수 장부 탈취 계획은?"
			s := chatOf(t, pairs, input)
			_, old, _ := a24Save(t, db, turnSource(s, 1), `{"memories":[{"id":"m1","kind":"fact","about":"부두","slot":"계획","body":"부두 3번 창고 밀수 장부 탈취"`+tc.prior+`}]}`)
			prior := old.Memories[0].ID
			if tc.revealTurn == 3 {
				a24Save(t, db, turnSource(s, 2), `{"memories":[{"ref":"`+prior+`","knows":[{"who":"도윤"}]}]}`)
			}
			_, cur, _ := a24Save(t, db, turnSource(s, 3), `{"memories":[{"id":"m1","kind":"fact","about":"부두","slot":"계획","body":"부두 밀수 장부 탈취는 금요일 새벽 4번 창고로 변경","was":["`+prior+`"]`+tc.current+`}]}`)
			id := cur.Memories[0].ID
			if tc.revealTurn == 6 {
				a24Save(t, db, turnSource(s, 5), `{"memories":[{"ref":"`+id+`","knows":[{"who":"도윤"}]}]}`)
			}
			for _, secretBudget := range []int{4000, 0} {
				d, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: input, Payload: printsOf(turnSource(s, 11)), Chars: 4000, Secret: secretBudget})
				if err != nil {
					t.Fatal(err)
				}
				if tc.secret && secretBudget == 0 {
					if has(d.IDs, id) {
						t.Fatalf("secret escaped into general budget: %q", d.Block)
					}
					continue
				}
				if !has(d.IDs, id) || has(d.IDs, prior) || d.SecretIDs[id] != tc.secret {
					t.Fatalf("replacement lane mismatch: %+v, %q", d.Trace, d.Block)
				}
				line := d.Lines[slices.Index(d.IDs, id)]
				if tc.secret {
					label := "hide from: 도윤"
					if tc.name == "unaware" || tc.name == "partial" {
						label = "unaware: 도윤"
					}
					protected := strings.Contains(line, label)
					if tc.name == "partial" {
						protected = protected || strings.Contains(line, "unaware at T2: 도윤") || strings.Contains(line, "hide from: 도윤")
					}
					if !protected || d.SecretChars == 0 {
						t.Fatalf("missing explicit protection: %q", line)
					}
					if strings.Contains(d.Block, "(what: 부두 3번 창고 밀수 장부 탈취)") {
						t.Fatalf("inherited boundary dumped prior body: %q", d.Block)
					}
				} else if strings.Contains(line, "hide from:") || strings.Contains(line, "unaware:") {
					t.Fatalf("disclosure falsely hidden: %q", line)
				}
				if tc.current != "" || tc.revealTurn == 6 {
					if !(strings.Contains(line, "knows: 도윤") || strings.Contains(line, "knows at T4: 도윤") || strings.Contains(line, "knows at T6: 도윤")) {
						t.Fatalf("disclosure lost: %q", line)
					}
				}
				if tc.revealTurn == 3 && strings.Contains(line, "knows: 도윤") {
					t.Fatalf("predecessor knowledge copied to replacement: %q", line)
				}
			}
		})
	}
}
