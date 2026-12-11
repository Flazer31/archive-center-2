package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestDeliverSecretObjectBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, typ, entity, about, body, reveal, via, extent string
		job                                                 int64
		hidden, reverse                                     bool
	}{
		{"objectMention", "object", "은열쇠", "person", "은열쇠를 숨김", "", "", "", 1, true, false},
		{"sameAbout", "thing", "은열쇠", "E", "안감에 있음", "", "", "", 1, true, false},
		{"koreanObject", "물건", "은열쇠", "E", "안감에 있음", "", "", "", 1, true, false},
		{"person", "person", "이안", "E", "이안은 여관에 투숙했다", "", "", "", 1, false, false},
		{"koreanPerson", "인물", "이안", "E", "이안은 여관에 투숙했다", "", "", "", 1, false, false},
		{"unknownType", "", "은열쇠", "E", "은열쇠를 숨김", "", "", "", 1, false, false},
		{"shortName", "object", "쇠", "E", "쇠를 숨김", "", "", "", 1, false, false},
		{"otherJob", "object", "은열쇠", "E", "은열쇠를 숨김", "", "", "", 2, false, false},
		{"unrelated", "object", "은열쇠", "person", "여관에 투숙했다", "", "", "", 1, false, false},
		{"sourceReveal", "object", "은열쇠", "E", "은열쇠를 숨김", "S", "", "", 1, false, false},
		{"siblingReveal", "object", "은열쇠", "E", "은열쇠를 숨김", "M", "", "", 1, false, false},
		{"guessed", "object", "은열쇠", "E", "은열쇠를 숨김", "S", "추측", "", 1, true, false},
		{"partial", "object", "은열쇠", "E", "은열쇠를 숨김", "M", "", "부분", 1, true, false},
		{"reverseObject", "thing", "은열쇠", "E", "왼쪽 안감에 은열쇠를 숨기고 있다", "", "", "", 1, true, true},
		{"reverseLiteralAbout", "thing", "은열쇠", "은열쇠", "은열쇠를 숨김", "", "", "", 1, true, true},
		{"reverseAmbiguousAbout", "thing", "도윤", "도윤", "도윤을 숨김", "", "", "", 1, false, true},
		{"reverseDisclosure/source", "thing", "은열쇠", "E", "은열쇠를 숨김", "S", "", "", 1, false, true},
		{"reverseDisclosure/target", "thing", "은열쇠", "E", "은열쇠를 숨김", "M", "", "", 1, false, true},
		{"reversePersonExcluded", "person", "세라", "E", "세라를 숨김", "", "", "", 1, false, true},
		{"reverseKoreanPersonExcluded", "인물", "세라", "E", "세라를 숨김", "", "", "", 1, false, true},
		{"reverseUnknownType", "", "은열쇠", "E", "은열쇠를 숨김", "", "", "", 1, false, true},
		{"reverseShortName", "thing", "쇠", "E", "쇠를 숨김", "", "", "", 1, false, true},
		{"reverseOtherJob", "thing", "은열쇠", "E", "은열쇠를 숨김", "", "", "", 2, false, true},
		{"reverseEmbeddedName", "thing", "은열쇠", "E", "작은은열쇠를 숨김", "", "", "", 1, false, true},
		{"reverseOtherAbout", "thing", "은열쇠", "N2", "은열쇠를 숨김", "", "", "", 1, false, true},
		{"reverseGuessed", "thing", "은열쇠", "E", "은열쇠를 숨김", "S", "추측", "", 1, true, true},
		{"reversePartial", "thing", "은열쇠", "E", "은열쇠를 숨김", "M", "", "부분", 1, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, kind := range []string{"hide_from", "unaware"} {
				for _, who := range []string{"도윤", "N2"} {
					src := memory.KnownMemory{ID: "S", Job: 1, Memory: memory.Memory{Kind: "fact", About: "E"}}
					m := memory.KnownMemory{ID: "M", Job: tc.job, Memory: memory.Memory{Kind: "fact", About: tc.about, Body: tc.body}}
					if tc.reverse {
						src.About, src.Body = "N1", tc.body
						m.Body = "금고를 여는 열쇠이다"
					}
					aware := map[string][]memory.KnownAwareness{"S": {{Target: "S", Kind: kind, Turn: 1, Knows: memory.Knows{Who: who}}}}
					if tc.reveal != "" {
						revealedWho := "도윤"
						if who == "도윤" {
							revealedWho = "N2"
						}
						aware[tc.reveal] = append(aware[tc.reveal], memory.KnownAwareness{Target: tc.reveal, Kind: "knows", Turn: 2, Knows: memory.Knows{Who: revealedWho, Via: tc.via, Extent: tc.extent}})
					}
					names := []memory.KnownName{{ID: "E", Name: tc.entity, Type: tc.typ}, {ID: "N1", Name: "이안", Type: "person"}, {ID: "N2", Name: "도윤", Type: "person"}}
					protect := secretObjectProtection(memory.Known{Names: names, Memories: []memory.KnownMemory{src, m}}, aware)
					rows, hidden := protect(&m, nil, false)
					wantRows := 0
					if tc.hidden {
						wantRows = 1
					}
					if hidden != tc.hidden || len(rows) != wantRows {
						t.Fatalf("%s: hidden=%v rows=%+v, want %v", kind, hidden, rows, tc.hidden)
					}
					for _, a := range rows {
						if a.Target != m.ID || a.Kind != kind || a.Who != who {
							t.Fatalf("wrong inherited boundary: %+v", a)
						}
					}
					if rows, hidden := protect(&src, nil, false); hidden || len(rows) != 0 {
						t.Fatalf("source inherited itself: %+v", rows)
					}
				}
			}
		})
	}
}

func TestDeliverSecretObject(t *testing.T) {
	db := testDB(t)
	const coat = "비에 젖은 외투를 입고 있으며, 왼쪽 안감에 은열쇠를 숨기고 있다."
	for _, tc := range []struct {
		name, typ, entity, body, kind, reveal string
		hidden, reverse                       bool
	}{
		{"object", "object", "은열쇠", "이안 지금/차림·소지: 외투 안감에 은열쇠를 숨김", "hide_from", "", true, false},
		{"unaware", "object", "은열쇠", "이안 지금/차림·소지: 외투 안감에 은열쇠를 숨김", "unaware", "", true, false},
		{"person", "person", "이안", "이안은 여관에 투숙했다", "hide_from", "", false, false},
		{"personKorean", "인물", "이안", "이안은 여관에 투숙했다", "hide_from", "", false, false},
		{"sourceDisclosure", "object", "은열쇠", "이안 지금/차림·소지: 외투 안감에 은열쇠를 숨김", "hide_from", "source", false, false},
		{"siblingDisclosure", "object", "은열쇠", "이안 지금/차림·소지: 외투 안감에 은열쇠를 숨김", "unaware", "sibling", false, false},
		{"reverseObject/unaware", "thing", "은열쇠", coat, "unaware", "", true, true},
		{"reverseObject/hideFrom", "thing", "은열쇠", coat, "hide_from", "", true, true},
		{"reverseDisclosure/source", "thing", "은열쇠", coat, "unaware", "source", false, true},
		{"reverseDisclosure/target", "thing", "은열쇠", coat, "hide_from", "sibling", false, true},
		{"reversePersonExcluded", "person", "세라", "세라를 여관에서 몰래 만났다.", "hide_from", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pairs [][2]string
			for i := 0; i < 12; i++ {
				pairs = append(pairs, [2]string{fmt.Sprintf("장면 %d", i), fmt.Sprintf("대답 %d", i)})
			}
			input := "이안과 " + tc.entity + "의 상태는?"
			s := chatOf(t, pairs, input)
			s.Key = "chat:" + tc.name
			entities := fmt.Sprintf(`{"id":"n1","name":%q,"type":%q},{"id":"n2","name":"도윤","type":"person"}`, tc.entity, tc.typ)
			source := fmt.Sprintf(`{"id":"m1","kind":"fact","mode":"정체","about":"n1","body":"왕실의 추적 표식이다",%q:["n2"]}`, tc.kind)
			target := fmt.Sprintf(`{"id":"m2","kind":"fact","mode":"상태","about":"이안","slot":"지금/차림·소지","body":%q}`, tc.body)
			if tc.reverse {
				entities += `,{"id":"n3","name":"이안","type":"person"}`
				source = fmt.Sprintf(`{"id":"m1","kind":"fact","mode":"상태","about":"n3","slot":"지금/차림·소지","body":%q,%q:["n2"]}`, tc.body, tc.kind)
				targetBody := "밀수 조직 '검은 돛'의 금고를 여는 열쇠이다."
				if tc.typ == "person" {
					targetBody = "여관의 주인이다."
				}
				target = fmt.Sprintf(`{"id":"m2","kind":"fact","mode":"정체","about":"n1","body":%q}`, targetBody)
			}
			_, saved, _ := a24Save(t, db, turnSource(s, 1), fmt.Sprintf(`{"entities":[%s],"memories":[%s,%s]}`, entities, source, target))
			id := saved.Memories[1].ID
			if tc.reveal != "" {
				ref := saved.Memories[0].ID
				if tc.reveal == "sibling" {
					ref = id
				}
				a24Save(t, db, turnSource(s, 5), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":"도윤"}]}]}`, ref))
			}
			for _, budget := range []int{4000, 0} {
				d, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: input, Payload: printsOf(turnSource(s, 11)), Chars: 4000, Secret: budget})
				if err != nil {
					t.Fatal(err)
				}
				at := slices.Index(d.IDs, id)
				if tc.hidden && budget == 0 {
					if at >= 0 {
						t.Fatalf("sibling leaked into general lane: %s", d.Block)
					}
					continue
				}
				if at < 0 || d.SecretIDs[id] != tc.hidden {
					t.Fatalf("wrong sibling lane: %v %s", d.IDs, d.Block)
				}
				line := d.Lines[at]
				label := "hide from: 도윤"
				if tc.kind == "unaware" {
					label = "unaware: 도윤"
				}
				if tc.hidden && (!strings.Contains(line, label) || d.SecretChars == 0) {
					t.Fatalf("missing rendered protection: %s", line)
				}
				if !tc.hidden && (strings.Contains(line, "hide from:") || strings.Contains(line, "unaware:")) {
					t.Fatalf("over-hidden sibling: %s", line)
				}
			}
		})
	}
}
