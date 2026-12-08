package store

import (
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

// UP10, the end of a connection (deliver_general.go byNameOnly): a person's
// name alone does not bring that person's unrelated past events. The stored
// records are invented: one person with six past events of work, a quarrel
// and a contract, and the three kinds a name keeps reaching (a current state
// and relation, an event whose result still holds, an open promise).

func up10Known() memory.Known {
	mem := func(id, kind, body string, set func(*memory.Memory)) memory.KnownMemory {
		m := memory.KnownMemory{ID: id, Turn: 1, Job: 1, Memory: memory.Memory{ID: id, Kind: kind, Body: body}}
		if set != nil {
			set(&m.Memory)
		}
		return m
	}
	actor := func(who ...string) func(*memory.Memory) {
		return func(m *memory.Memory) { m.Roles = &memory.Roles{Actor: who} }
	}
	return memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "리나", Type: "person", Turn: 1}, {ID: "N2", Name: "마크", Type: "person", Turn: 1}},
		Memories: []memory.KnownMemory{
			mem("M1", "event", "리나가 마크의 물레방아 톱니를 갈아 끼웠다", actor("N1", "N2")),
			mem("M2", "event", "리나가 마크와 품삯을 두고 크게 다퉜다", actor("N1", "N2")),
			mem("M3", "event", "리나가 대장간 풀무의 가죽을 새로 기웠다", actor("N1")),
			mem("M4", "event", "리나가 상단과 쇠못 납품 계약서에 서명했다", actor("N1")),
			mem("M5", "event", "리나가 녹슨 쟁기 날을 벼려 세웠다", actor("N1")),
			mem("M6", "event", "리나가 우물 도르래의 굴대를 바꿨다", actor("N1")),
			mem("M7", "fact", "리나는 마을 대장간을 운영한다", func(m *memory.Memory) { m.About, m.Slot, m.Mode = "N1", "일", "상태" }),
			mem("M8", "fact", "리나와 마크는 동업자다", func(m *memory.Memory) { m.About, m.To, m.Slot, m.Mode = "N1", memory.Who{"N2"}, "관계", "상태" }),
			mem("M9", "event", "리나가 마크에게 은화 열 닢을 빌렸다", func(m *memory.Memory) {
				m.Roles = &memory.Roles{Actor: []string{"N1"}, Target: []string{"N2"}}
				m.Effects = []memory.Effect{{About: "N1", Slot: "빚", Value: "은화 열 닢"}}
			}),
			mem("M10", "fact", "리나는 보름까지 마크에게 은화를 갚기로 했다", func(m *memory.Memory) { m.About, m.To, m.Mode = "N1", memory.Who{"N2"}, "의무" }),
			// the shown turn: she is in the scene now (not a returning person)
			{ID: "M11", Turn: 2, Job: 2, Memory: memory.Memory{ID: "M11", Kind: "event", Body: "리나가 식탁에 앉았다", Roles: &memory.Roles{Actor: []string{"N1"}}}},
		},
		Links: []memory.KnownLink{{ID: "L1", From: "M1", Rel: "causes", To: "M2", Turn: 1}},
	}
}

var (
	up10Past = []string{"M1", "M2", "M3", "M4", "M5", "M6"}
	up10Kept = []string{"M7", "M8", "M9", "M10"} // state, relation, lasting result, open promise
)

// up10Order runs the general lane's order over the fixture (one shown turn,
// Select found nothing). sims gives the input similarities a vector read
// returns; reads records each read's ids.
func up10Order(t *testing.T, input string, sims map[string]float64, reads *[][]string) []string {
	t.Helper()
	return up10SceneOrder(t, up10Known(), make([]memory.ScopedTurn, 2), input, sims, nil, reads)
}

func up10SceneOrder(t *testing.T, k memory.Known, scope []memory.ScopedTurn, input string, sims map[string]float64, selected map[string]bool, reads *[][]string) []string {
	t.Helper()
	current := map[string]bool{}
	for _, f := range memory.CurrentFacts(k) {
		current[f.ID] = true
	}
	similar := func(ids []string) (map[string]float64, []float64, int, error) {
		if reads != nil {
			*reads = append(*reads, append([]string(nil), ids...))
		}
		out := map[string]float64{}
		for _, id := range ids {
			if v, ok := sims[id]; ok {
				out[id] = v
			}
		}
		if len(out) == 0 {
			return out, nil, 0, nil
		}
		return out, []float64{0}, len(out), nil
	}
	order, _, _, _, _, _, err := generalOrder(k, map[int64]int{1: 0, 2: 1}, scope, 1, 2, input, memory.Superseded(k), map[string]string{},
		selected, current, func(*memory.KnownMemory) bool { return false }, similar)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range order {
		ids = append(ids, c.id)
	}
	return ids
}

// Scenario E: an everyday scene that shares nothing with her past but her
// name brings none of those events; the three kinds that hold now stay.
func TestUP10UnrelatedSceneEndsNameOnlyPast(t *testing.T) {
	got := up10Order(t, "리나는 아침으로 빵과 수프를 주문했다", nil, nil)
	for _, id := range up10Past {
		if slices.Contains(got, id) {
			t.Fatalf("unrelated past event %s delivered by the name alone: %v", id, got)
		}
	}
	for _, id := range up10Kept {
		if !slices.Contains(got, id) {
			t.Fatalf("%s (holds now) lost: %v", id, got)
		}
	}
}

// Scenario A: the same records, an input about the waterwheel: the event
// that shares its words is delivered, and so is the event a stored link ties
// to it; the unrelated ones still are not.
func TestUP10RelatedSceneKeepsConnectedPast(t *testing.T) {
	got := up10Order(t, "리나가 물레방아 톱니를 다시 살폈다", nil, nil)
	for _, id := range []string{"M1", "M2"} {
		if !slices.Contains(got, id) {
			t.Fatalf("connected past event %s not delivered: %v", id, got)
		}
	}
	for _, id := range []string{"M3", "M4", "M5", "M6"} {
		if slices.Contains(got, id) {
			t.Fatalf("unrelated past event %s delivered: %v", id, got)
		}
	}
	for _, id := range up10Kept {
		if !slices.Contains(got, id) {
			t.Fatalf("%s (holds now) lost: %v", id, got)
		}
	}
}

// Positive similarities preserve multi-hop events below the substantive
// average; zero, negative and missing similarities still end name-only past.
func TestUP10VectorSimilarityKeepsEvent(t *testing.T) {
	k := up10Known()
	k.Links = append(k.Links, memory.KnownLink{ID: "L2", From: "M2", Rel: "causes", To: "M3", Turn: 1})
	sims := map[string]float64{"M10": 0.8, "M1": 0.6, "M2": 0.1, "M3": 0.01, "M4": 0, "M5": -0.1}
	var reads [][]string
	got := up10SceneOrder(t, k, make([]memory.ScopedTurn, 2), "리나는 아침으로 빵과 수프를 주문하고 은화를 꺼냈다", sims, nil, &reads)
	for _, id := range []string{"M1", "M2", "M3"} {
		if !slices.Contains(got, id) {
			t.Fatalf("positive multi-hop event %s not delivered: %v", id, got)
		}
	}
	for _, id := range []string{"M4", "M5", "M6"} {
		if slices.Contains(got, id) {
			t.Fatalf("nonpositive or missing similarity event %s delivered: %v", id, got)
		}
	}
	if len(reads) != 2 {
		t.Fatalf("vector reads %v: expected a second read of kept records", reads)
	}
	for _, id := range []string{"M1", "M2", "M3"} {
		if !slices.Contains(reads[1], id) {
			t.Fatalf("positive multi-hop event %s lost from second vector read: %v", id, reads)
		}
	}
	for _, id := range []string{"M4", "M5", "M6"} {
		if slices.Contains(reads[1], id) {
			t.Fatalf("blocked event %s in second vector read: %v", id, reads)
		}
	}
}

// Scenario E with actual zero similarities, including a substantive baseline:
// zero must never qualify an unrelated event via the vector comparison.
func TestUP10ZeroSimilarityEndsUnrelatedPast(t *testing.T) {
	for _, input := range []string{"리나는 아침으로 빵과 수프를 주문했다", "리나는 은화를 꺼내 아침으로 빵과 수프를 주문했다"} {
		t.Run(input, func(t *testing.T) {
			sims := map[string]float64{}
			for _, m := range up10Known().Memories {
				sims[m.ID] = 0
			}
			got := up10Order(t, input, sims, nil)
			for _, id := range up10Past {
				if slices.Contains(got, id) {
					t.Fatalf("zero-similarity unrelated event %s delivered: %v", id, got)
				}
			}
			for _, id := range up10Kept {
				if !slices.Contains(got, id) {
					t.Fatalf("%s (holds now) lost: %v", id, got)
				}
			}
		})
	}
}

// Positive name-only events survive zero, negative, or higher substantive averages.
func TestUP10PositiveVectorIndependentOfSubstantiveBaseline(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		baseline    float64
	}{
		{"zero baseline", "리나는 마을을 운영한다", 0},
		{"negative baseline", "리나는 마을을 운영한다", -0.2},
		{"name-only records cannot lower baseline", "리나는 마을을 운영한다", 0.8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := up10Known()
			// A selected view and open promise stay, but neither has a
			// substantive connection and neither may lower the baseline.
			k.Memories = append(k.Memories, memory.KnownMemory{ID: "M12", Turn: 1, Job: 1,
				Memory: memory.Memory{Kind: "view", Body: "리나는 마크를 신뢰한다", Owner: "N1"}})
			sims := map[string]float64{"M7": tc.baseline, "M10": 0.01, "M12": 0.01, "M3": 0.6}
			got := up10SceneOrder(t, k, make([]memory.ScopedTurn, 2), tc.input, sims, map[string]bool{"M12": true}, nil)
			if !slices.Contains(got, "M3") {
				t.Fatalf("positive event lost against baseline %v: %v", tc.baseline, got)
			}
			for _, id := range []string{"M7", "M10", "M12"} {
				if !slices.Contains(got, id) {
					t.Fatalf("kept record %s lost: %v", id, got)
				}
			}
		})
	}
}

// With no substantive baseline, positive events stay even at or below maxKept.
// Nonpositive events end.
func TestUP10NoSubstantiveBaselineKeepsPositiveVectors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kept, sim float64
		want      bool
	}{
		{"strictly above maxKept", 0.1, 0.6, true},
		{"equal to maxKept", 0.1, 0.1, true},
		{"below maxKept", 0.1, 0.05, true},
		{"zero similarity", 0.1, 0, false},
		{"negative similarity", 0.1, -0.1, false},
		{"all zero", 0, 0, false},
		{"negative kept, zero event", -0.2, 0, false},
		{"negative kept, positive event", -0.2, 0.3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := up10Known()
			k.Memories = append(k.Memories, memory.KnownMemory{ID: "M12", Turn: 1, Job: 1,
				Memory: memory.Memory{Kind: "view", Body: "리나는 마크를 신뢰한다", Owner: "N1"}})
			sims := map[string]float64{"M7": tc.kept, "M10": min(tc.kept, 0.01), "M12": min(tc.kept, 0.01), "M3": tc.sim}
			for _, id := range []string{"M1", "M2", "M4", "M5", "M6"} {
				sims[id] = 0
			}
			got := up10SceneOrder(t, k, make([]memory.ScopedTurn, 2), "리나는 아침으로 빵과 수프를 주문했다", sims, map[string]bool{"M12": true}, nil)
			if slices.Contains(got, "M3") != tc.want {
				t.Fatalf("M3 at %v against maxKept %v: kept=%v, want %v: %v", tc.sim, tc.kept, !tc.want, tc.want, got)
			}
			for _, id := range []string{"M1", "M2", "M4", "M5", "M6"} {
				if slices.Contains(got, id) {
					t.Fatalf("zero-similarity past event %s delivered: %v", id, got)
				}
			}
			for _, id := range []string{"M7", "M10", "M12"} {
				if !slices.Contains(got, id) {
					t.Fatalf("kept record %s lost: %v", id, got)
				}
			}
		})
	}
}

func TestUP10EntityNameInBodyConnectsPast(t *testing.T) {
	for _, typ := range []string{"thing", "place", "person", "group"} {
		t.Run(typ, func(t *testing.T) {
			k := up10Known()
			k.Names = append(k.Names, memory.KnownName{ID: "N3", Name: "물레방아", Type: typ, Turn: 1})
			// N3 is absent from the record's structured references. Only
			// its body and the input share the name, without another word.
			got := up10SceneOrder(t, k, make([]memory.ScopedTurn, 2), "리나는 물레방아를 살폈다", nil, nil, nil)
			want := typ == "thing" || typ == "place"
			for _, id := range []string{"M1", "M2"} {
				if slices.Contains(got, id) != want {
					t.Fatalf("%s body connection for %s: want kept=%v, got %v", typ, id, want, got)
				}
			}
		})
	}
}

func TestUP10ShownTurnCommonWordsDoNotConnectPast(t *testing.T) {
	for _, tc := range []struct {
		name, input, shown string
		want               bool
	}{
		{"common shown word", "리나는 빵과 수프를 주문했다", "조용히", false},
		{"rare shown word", "리나는 빵과 수프를 주문했다", "물레방아", true},
		{"explicit input word", "리나는 조용히 빵과 수프를 주문했다", "조용히", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := up10Known()
			for i := range k.Memories {
				k.Memories[i].Body += " 조용히"
			}
			// Repetitions across fields in one memory still count once.
			k.Memories[0].Q, k.Memories[0].Scope = "물레방아", "물레방아"
			s := chatOf(t, [][2]string{{"처음", "첫 답"}, {"오늘", strings.Repeat(tc.shown+" ", 100) + "리나는 식탁에 앉았다"}}, tc.input)
			scope := memory.ScopeOf(s)
			got := up10SceneOrder(t, k, scope, tc.input, nil, nil, nil)
			for _, id := range []string{"M1", "M2"} {
				if slices.Contains(got, id) != tc.want {
					t.Fatalf("shown-turn connection for %s: want kept=%v, got %v", id, tc.want, got)
				}
			}
			if !tc.want {
				for _, id := range up10Past {
					if slices.Contains(got, id) {
						t.Fatalf("common shown word admitted unrelated event %s: %v", id, got)
					}
				}
			}
		})
	}
}

// Through production Deliver (Select included): the same fixture saved and
// read back, scenario E then A.
func TestUP10DeliverEndsNameOnlyPast(t *testing.T) {
	raw := `{"entities":[{"id":"n1","name":"리나","type":"person"},{"id":"n2","name":"마크","type":"person"}],"memories":[
	 {"id":"m1","kind":"event","body":"리나가 마크의 물레방아 톱니를 갈아 끼웠다","roles":{"actor":["n1","n2"]}},
	 {"id":"m2","kind":"event","body":"리나가 마크와 품삯을 두고 크게 다퉜다","roles":{"actor":["n1","n2"]}},
	 {"id":"m3","kind":"event","body":"리나가 대장간 풀무의 가죽을 새로 기웠다","roles":{"actor":["n1"]}},
	 {"id":"m4","kind":"event","body":"리나가 상단과 쇠못 납품 계약서에 서명했다","roles":{"actor":["n1"]}},
	 {"id":"m5","kind":"event","body":"리나가 녹슨 쟁기 날을 벼려 세웠다","roles":{"actor":["n1"]}},
	 {"id":"m6","kind":"event","body":"리나가 우물 도르래의 굴대를 바꿨다","roles":{"actor":["n1"]}},
	 {"id":"m7","kind":"fact","about":"n1","slot":"일","mode":"상태","body":"리나는 마을 대장간을 운영한다"},
	 {"id":"m8","kind":"fact","about":"n1","to":["n2"],"slot":"관계","mode":"상태","body":"리나와 마크는 동업자다"},
	 {"id":"m9","kind":"event","body":"리나가 마크에게 은화 열 닢을 빌렸다","roles":{"actor":["n1"],"target":["n2"]},"effects":[{"about":"n1","slot":"빚","value":"은화 열 닢"}]},
	 {"id":"m10","kind":"fact","about":"n1","to":["n2"],"mode":"의무","body":"리나는 보름까지 마크에게 은화를 갚기로 했다"}],
	 "links":[{"id":"l1","from":"m1","rel":"causes","to":"m2"}]}`
	for _, tc := range []struct {
		input          string
		want, unwanted []int
	}{
		{"리나는 아침으로 빵과 수프를 주문했다", []int{6, 7, 8, 9}, []int{0, 1, 2, 3, 4, 5}},
		{"리나가 물레방아 톱니를 다시 살폈다", []int{0, 1, 6, 7, 8, 9}, []int{2, 3, 4, 5}},
	} {
		db := testDB(t)
		s := chatOf(t, [][2]string{{"처음", "첫 답"}, {"둘째", "두 번째 답"}, {"오늘", "식탁에 앉았다"}}, tc.input)
		_, it, _ := a24Save(t, db, turnSource(s, 0), raw)
		// she is in the shown turn (the scene now), not returning to it
		a24Save(t, db, turnSource(s, 2), `{"memories":[{"id":"m1","kind":"event","body":"리나가 식탁에 앉았다","roles":{"actor":["`+it.Names[0].ID+`"]}}]}`)
		d, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: tc.input, Payload: printsOf(turnSource(s, 2)), Chars: 2000, Secret: 4000})
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range tc.want {
			if !has(d.IDs, it.Memories[i].ID) {
				t.Fatalf("%q: m%d (%s) not delivered: %v", tc.input, i+1, it.Memories[i].ID, d.IDs)
			}
		}
		for _, i := range tc.unwanted {
			if has(d.IDs, it.Memories[i].ID) {
				t.Fatalf("%q: unrelated m%d (%s) delivered: %v", tc.input, i+1, it.Memories[i].ID, d.IDs)
			}
		}
	}
}
