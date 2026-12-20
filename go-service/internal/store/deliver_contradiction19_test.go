package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestDeliverContradiction19Order(t *testing.T) {
	wasGrouped := GroupAwareness
	t.Cleanup(func() { GroupAwareness = wasGrouped })
	for _, grouped := range []bool{false, true} {
		GroupAwareness = grouped
		t.Run("grouped="+strconv.FormatBool(grouped), func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				unlike memory.Refs
				links  []memory.KnownLink
				block  string
				want   []int
			}{
				{name: "unlike", unlike: memory.Refs{"M1"}, want: []int{1, 2, 0}},
				{name: "link", links: []memory.KnownLink{{From: "M3", To: "M1", Rel: "contradicts"}}, want: []int{1, 2, 0}},
				{name: "reverse link", links: []memory.KnownLink{{From: "M1", To: "M3", Rel: "contradicts"}}, want: []int{0, 2, 1}},
				{name: "reciprocal descriptions", unlike: memory.Refs{"M1"}, links: []memory.KnownLink{{From: "M1", To: "M3", Rel: "contradicts"}}, want: []int{0, 2, 1}},
				{name: "unselected target", unlike: memory.Refs{"M9"}, want: []int{0, 1, 2}},
				{name: "differs only", want: []int{0, 1, 2}},
				{name: "multiple targets", unlike: memory.Refs{"M1", "M2"}, want: []int{1, 2, 0}},
				{name: "transport lane", unlike: memory.Refs{"M1"}, block: "lane", want: []int{0, 1, 2}},
				{name: "awareness group", unlike: memory.Refs{"M1"}, block: "awareness", want: []int{1, 2, 0}},
				{name: "basis before reference", unlike: memory.Refs{"M1"}, block: "basis", want: []int{0, 1, 2}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					records := []renderedRecord{
						{memory: &memory.KnownMemory{ID: "M1", Turn: 1}},
						{memory: &memory.KnownMemory{ID: "M2", Turn: 2}},
						{memory: &memory.KnownMemory{ID: "M3", Turn: 3, Memory: memory.Memory{Unlike: tc.unlike, Differs: "yes"}}},
					}
					lines := []string{"- (T1) target", "- (T2) unrelated", "- (T3) opposite"}
					labels := make([]boundaryLabel, len(lines))
					secret := map[string]bool{}
					want := tc.want
					switch tc.block {
					case "lane":
						secret["M3"] = true
					case "awareness":
						labels[2].targets = "different audience"
						if grouped {
							want = []int{0, 1, 2}
						}
					case "basis":
						records[0].textMark, records[0].textDefines = "B1", true
						records[1].textMark, records[1].textDefines = "B2", true
						records[1].basis, records[2].basis = `based on B1`, "based on B2"
					}
					got := contradictionOrder(records, tc.links, secret, lines, labels)
					if !slices.Equal(got, want) {
						t.Fatalf("indices %v, want %v", got, want)
					}
					if tc.name == "differs only" && deliveryBlock(deliveryLinesAt(lines, labels, got)) != deliveryBlock(lines) {
						t.Fatal("block without a pair changed")
					}
				})
			}
		})
	}
}

func TestDeliverContradiction19Transport(t *testing.T) {
	db := testDB(t)
	s := chatOf(t, [][2]string{{"장면 1", "응답 1"}, {"장면 2", "응답 2"}, {"장면 3", "응답 3"}, {"장면 4", "응답 4"}}, "지난 기록을 봐")
	var ids []string
	for i, body := range []string{"반대 관측", "별개 사건", "처음 관측"} {
		_, items, _ := a24Save(t, db, turnSource(s, i), `{"memories":[{"id":"m1","kind":"event","body":"`+body+`"}]}`)
		id := items.Memories[0].ID
		ids = append(ids, id)
		if _, err := db.SetMemoryHold(s.Key, id, HoldPin); err != nil {
			t.Fatal(err)
		}
	}
	req := DeliveryRequest{Input: "지난 기록을 봐", Payload: []TextPrint{{Role: "user"}}, Chars: 1000, Secret: 0}
	scope := memory.ScopeOf(s)
	before, err := db.Deliver(scope, req)
	if err != nil || !slices.Equal(before.IDs, []string{ids[2], ids[1], ids[0]}) {
		t.Fatalf("before IDs %v, err %v", before.IDs, err)
	}
	_, links, notes := a24Save(t, db, turnSource(s, 3), `{"links":[{"from":"`+ids[0]+`","rel":"contradicts","to":"`+ids[2]+`"}]}`)
	if len(links.Links) != 1 {
		t.Fatalf("link missing: %v", notes)
	}
	after, err := db.Deliver(scope, req)
	if err != nil || !slices.Equal(before.IDs, after.IDs) || !slices.Equal(before.Lines, after.Lines) ||
		!slices.Equal(before.Whole, after.Whole) || before.Chars != after.Chars || before.SecretChars != after.SecretChars ||
		before.BlockChars != after.BlockChars || after.RetainedBlock != "" {
		t.Fatalf("selection or charges changed: before %+v, after %+v, err %v", before, after, err)
	}
	want := []sentRecord{{line: before.Lines[1]}, {line: before.Lines[2]}, {line: before.Lines[0]}}
	for _, block := range []string{after.Block, after.PDFBlock} {
		if got := sentLines(block); !slices.Equal(got, want) {
			t.Errorf("transport %q, want %q", got, want)
		}
	}
}

func TestDeliverContradiction19MultiplePairs(t *testing.T) {
	wasGrouped := GroupAwareness
	t.Cleanup(func() { GroupAwareness = wasGrouped })
	for _, grouped := range []bool{false, true} {
		GroupAwareness = grouped
		for _, tc := range []struct {
			name   string
			edges  [][2]int
			secret map[string]bool
			want   int
		}{
			{name: "two_targets", edges: [][2]int{{4, 0}, {4, 2}}, want: 2},
			{name: "shared_target", edges: [][2]int{{2, 0}, {4, 0}}, want: 2},
			{name: "chain", edges: [][2]int{{2, 0}, {4, 2}}, want: 2},
			{name: "cycle", edges: [][2]int{{0, 2}, {2, 4}, {4, 0}}, want: 2},
			{name: "cross_lane_target", edges: [][2]int{{4, 1}, {4, 0}}, secret: map[string]bool{"X": true}, want: 1},
			{name: "already_adjacent", edges: [][2]int{{1, 0}}, want: 1},
			{name: "already_adjacent_preserved", edges: [][2]int{{0, 2}, {2, 3}}, want: 2},
		} {
			t.Run(tc.name+"/grouped="+strconv.FormatBool(grouped), func(t *testing.T) {
				ids := []string{"A", "X", "B", "Y", "C"}
				records := make([]renderedRecord, len(ids))
				for i, id := range ids {
					records[i].memory = &memory.KnownMemory{ID: id}
				}
				for _, edge := range tc.edges {
					m := records[edge[0]].memory
					m.Unlike = append(m.Unlike, ids[edge[1]])
				}
				got := contradictionOrder(records, nil, tc.secret, ids, make([]boundaryLabel, len(ids)))
				n := 0
				for _, edge := range tc.edges {
					u, v := slices.Index(got, edge[0]), slices.Index(got, edge[1])
					if tc.secret[ids[edge[0]]] == tc.secret[ids[edge[1]]] && (u == v+1 || v == u+1) {
						n++
					}
				}
				if n != tc.want || tc.name == "already_adjacent" && !slices.Equal(got, []int{0, 1, 2, 3, 4}) {
					t.Fatalf("order %v achieved %d adjacencies, want %d", got, n, tc.want)
				}
			})
		}
	}
}

func TestDeliverContradiction19JoinComponents(t *testing.T) {
	wasGrouped := GroupAwareness
	t.Cleanup(func() { GroupAwareness = wasGrouped })
	for _, grouped := range []bool{false, true} {
		GroupAwareness = grouped
		for _, tc := range []struct {
			name string
			ids  []string
		}{
			{name: "forward", ids: []string{"A", "B", "X", "C", "D"}},
			{name: "reversed", ids: []string{"B", "A", "X", "D", "C"}},
			{name: "opposite_orientation", ids: []string{"A", "B", "X", "D", "C"}},
		} {
			t.Run(tc.name+"/grouped="+strconv.FormatBool(grouped), func(t *testing.T) {
				chain := []string{"A", "B", "C", "D"}
				records := make([]renderedRecord, len(tc.ids))
				for i, id := range tc.ids {
					m := &memory.KnownMemory{ID: id}
					if p := slices.Index(chain, id); p > 0 {
						m.Unlike = memory.Refs{chain[p-1]}
					}
					records[i].memory = m
				}
				got := contradictionOrder(records, nil, nil, tc.ids, make([]boundaryLabel, len(tc.ids)))
				emitted := make([]string, 0, len(got))
				for _, i := range got {
					emitted = append(emitted, tc.ids[i])
				}
				backward := slices.Clone(chain)
				slices.Reverse(backward)
				if len(emitted) != len(tc.ids) {
					t.Fatalf("invalid permutation %v", emitted)
				}
				if i := slices.Index(emitted, "X"); i != 0 && i != len(emitted)-1 {
					t.Fatalf("components remained separated: %v", emitted)
				}
				joined := slices.DeleteFunc(emitted, func(id string) bool { return id == "X" })
				if !slices.Equal(joined, chain) && !slices.Equal(joined, backward) {
					t.Fatalf("components did not join into one chain: %v", joined)
				}
			})
		}
	}
}

func TestDeliverContradiction19RetainedLane(t *testing.T) {
	db := testDB(t)
	s := chatOf(t, [][2]string{{"One", "First reply"}, {"Two", "Second reply"}, {"Three", "Third reply"},
		{"Four", "Fourth reply"}, {"Five", "Fifth reply"}, {"Six", "Sixth reply"}}, "What happened at the gate?")
	_, source, _ := a24Save(t, db, turnSource(s, 0), `{"memories":[{"id":"m1","kind":"event","body":"The gate was inspected","hide_from":["Mina"]}]}`)
	_, public, _ := a24Save(t, db, turnSource(s, 1), `{"memories":[{"id":"m1","kind":"event","body":"The market opened"}]}`)
	ids := []string{public.Memories[0].ID}
	bodies := []string{"The gate was locked", "The watch had changed", "The gate was open"}
	for i, body := range bodies {
		_, saved, _ := a24Save(t, db, turnSource(s, i+2), `{"memories":[{"id":"m1","kind":"view","aspect":"belief","owner":"Jon","body":"`+body+`","basis":{"via":"추론","ref":"`+source.Memories[0].ID+`"}}]}`)
		ids = append(ids, saved.Memories[0].ID)
	}
	req := DeliveryRequest{Input: "What happened at the gate?", Chars: 1000, Secret: 3000, Only: map[string]bool{}}
	for _, id := range ids {
		req.Only[id] = true
		if _, err := db.SetMemoryHold(s.Key, id, HoldPin); err != nil {
			t.Fatal(err)
		}
	}
	scope := memory.ScopeOf(s)
	before, err := db.Deliver(scope, req)
	if err != nil || before.RetainedBlock == "" || len(before.IDs) != len(ids) {
		t.Fatalf("before delivery %+v, err %v", before, err)
	}
	for _, id := range ids[1:] {
		if !before.SecretIDs[id] {
			t.Fatalf("view %s is missing from retained lane: %+v", id, before)
		}
	}
	_, links, notes := a24Save(t, db, turnSource(s, 5), `{"links":[{"from":"`+ids[1]+`","rel":"contradicts","to":"`+ids[3]+`"}]}`)
	if len(links.Links) != 1 {
		t.Fatalf("link missing: %v", notes)
	}
	after, err := db.Deliver(scope, req)
	if err != nil || before.PDFBlock != after.PDFBlock || !slices.Equal(before.IDs, after.IDs) ||
		!slices.Equal(before.Lines, after.Lines) || !slices.Equal(before.Whole, after.Whole) ||
		before.Chars != after.Chars || before.SecretChars != after.SecretChars || before.BlockChars != after.BlockChars {
		t.Fatalf("selection, general lane or charges changed: before %+v, after %+v, err %v", before, after, err)
	}
	checkAdjacent := func(block string) bool {
		lines := strings.Split(block, "\n")
		u := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, bodies[0]) })
		v := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, bodies[2]) })
		return u >= 0 && v >= 0 && (u == v+1 || v == u+1)
	}
	if checkAdjacent(before.RetainedBlock) || !checkAdjacent(after.RetainedBlock) {
		t.Fatalf("retained pair adjacency before %q, after %q", before.RetainedBlock, after.RetainedBlock)
	}
}
