package store

import (
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

// Compare with the same ordinary candidates before adding their stored references.
func TestDeliverSameSlotSiblings(t *testing.T) {
	mems := []memory.Memory{
		{ID: "M1", Kind: "fact", Scene: "S1", About: "N1", Slot: "duty", Body: "first duty"},
		{ID: "M2", Kind: "fact", Scene: "S1", About: "N2", Body: "independent"},
		{ID: "M3", Kind: "fact", Scene: "S1", About: "N2", Slot: "home", Body: "different slot"},
		{ID: "M4", Kind: "fact", Scene: "S1", About: "N2", Slot: "duty", Body: "second duty"},
		{ID: "M5", Kind: "event", Scene: "S1", Body: "meeting"},
		{ID: "M6", Kind: "view", Scene: "S1", Slot: "duty", Body: "opinion"},
		{ID: "M7", Kind: "fact", Scene: "S1", About: "N3", Slot: "duty", Body: "third duty"},
		{ID: "M8", Kind: "fact", Scene: "S1", About: "N2", Slot: "duty", Body: "another meeting"},
		{ID: "M9", Kind: "event", Scene: "S1", Body: "another day"},
	}
	req := syntheticRequest()
	req.Query = nil
	wide := func() Delivery {
		return bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems}), syntheticScope(), req)
	}
	base := wide()
	first, independent, second, third := mems[0].ID, mems[1].ID, mems[3].ID, mems[6].ID
	if len(base.IDs) != len(mems) || base.IDs[0] != first || base.IDs[1] != independent {
		t.Fatalf("fixture needs an independent row between siblings: %v", base.Trace)
	}
	want := []string{first, second, third}
	for _, id := range base.IDs[1:] {
		if id != second && id != third {
			want = append(want, id)
		}
	}
	for _, i := range []int{0, 2, 3, 5, 6} {
		mems[i].At = mems[4].ID
	}
	mems[7].At = mems[8].ID
	got := wide()
	if !slices.Equal(got.IDs, want) {
		t.Fatalf("only the two matching siblings should move: got %v want %v", got.IDs, want)
	}
	req.Chars = got.Trace[0].Size
	if d := wide(); !slices.Equal(d.IDs, []string{first}) || !strings.Contains(d.Block, mems[0].Body) {
		t.Fatalf("first fact alone at its own size: %v", d.Trace)
	}
}

func TestDeliverEventAndViewKeepGeneralOrder(t *testing.T) {
	for _, event := range []string{"M1", "M4"} {
		t.Run(event, func(t *testing.T) {
			mems := []memory.Memory{
				{Kind: "event", Scene: "S1", Body: "first event"},
				{Kind: "view", Scene: "S1", Body: "first view"},
				{Kind: "fact", Scene: "S1", Mode: "세계 규칙", Body: "independent rule"},
				{Kind: "event", Scene: "S1", Body: "later event"},
				{Kind: "fact", Scene: "S1", Mode: "세계 규칙", Body: "meeting rule"},
			}
			req := syntheticRequest()
			req.Query = nil
			read := func() Delivery {
				return bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems}), syntheticScope(), req)
			}
			base := read()
			mems[1].At, mems[4].At = event, event
			got := read()
			if len(base.IDs) != len(mems) || !slices.Equal(got.IDs, base.IDs) {
				t.Fatalf("an event or view changed the ordinary order: %v -> %v", base.IDs, got.IDs)
			}
		})
	}
}

func TestDeliverStoredCausesKeepGeneralOrder(t *testing.T) {
	db := testDB(t)
	input := "리나"
	s := chatOf(t, [][2]string{{"처음", "첫 답"}, {"마지막", "끝"}}, input)
	_, it, _ := a24Save(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"리나"}],"memories":[
		{"id":"m1","kind":"fact","about":"n1","body":"첫 조건"},
		{"id":"m2","kind":"fact","about":"n1","body":"독립적인 내용"},
		{"id":"m3","kind":"event","actor":"n1","body":"원인"},
		{"id":"m4","kind":"event","actor":"n1","body":"결과"}
	],"links":[{"from":"m3","rel":"causes","to":"m1"},{"from":"m1","rel":"causes","to":"m4"}]}`)
	req := DeliveryRequest{Input: input, Payload: printsOf(turnSource(s, 1)), Chars: 2000}
	got := bundleDelivery(t, db, memory.ScopeOf(s), req)
	want := []string{}
	for _, m := range it.Memories {
		want = append(want, m.ID)
	}
	if len(it.Links) != 2 || !slices.Equal(got.IDs, want) {
		t.Fatalf("cause or effect moved before the independent row: got %v want %v, links %v", got.IDs, want, it.Links)
	}
}

func TestDeliverSameSlotCompletionAlone(t *testing.T) {
	event := memory.Memory{ID: "M4", Kind: "event", Scene: "S1", Body: strings.Repeat("long meeting ", 40),
		Awareness: memory.Awareness{Knows: []memory.Knows{{Who: "N1", Part: "partial account"}}}}
	mems := []memory.Memory{
		{ID: "M1", Kind: "fact", Scene: "S1", About: "N1", Slot: "duty", At: event.ID, Body: "first duty"},
		{ID: "M2", Kind: "fact", Scene: "S1", About: "N2", Body: "independent"},
		{ID: "M3", Kind: "fact", Scene: "S1", About: "N2", Slot: "duty", At: event.ID, Body: "second duty"},
		event,
		{ID: "M5", Kind: "fact", Scene: "S2", About: "N3", Slot: "duty", At: event.ID, Body: "third duty"},
		{ID: "M6", Kind: "fact", Scene: "S2", About: "N3", Slot: "home", At: event.ID, Body: "other detail"},
	}
	db := fixtureDB(t, &contrastFixture{memories: mems})
	scope, req := shownSubjectRequest()
	req.Query = nil
	wide := bundleDelivery(t, db, scope, req)
	want := []string{mems[0].ID, mems[2].ID, mems[4].ID}
	if len(wide.IDs) != len(mems) || !slices.Equal(wide.IDs[:len(want)], want) {
		t.Fatalf("expected general siblings then same-slot completion %v: %v", want, wide.Trace)
	}
	req.Chars = 0
	for _, r := range wide.Trace {
		if slices.Contains(want, r.ID) {
			req.Chars += r.Size
		}
	}
	small := bundleDelivery(t, db, scope, req)
	completion := mems[4].ID
	if !slices.Equal(small.IDs, want) || !strings.Contains(lineOf(small, completion), event.Knows[0].Part) ||
		!strings.Contains(small.Block, event.Knows[0].Part) || strings.Contains(small.Block, event.Body) {
		t.Fatalf("standalone completion lost its place or awareness: %v\n%s", small.Trace, small.Block)
	}
	for _, id := range []string{completion, mems[5].ID} {
		idx := slices.IndexFunc(small.Trace, func(r TraceRow) bool { return r.ID == id })
		result := "taken"
		if id != completion {
			result = "parent_not_taken"
		}
		if idx < 0 || small.Trace[idx].Parent != event.ID || small.Trace[idx].Why != WhyWithEvent || small.Trace[idx].Result != result {
			t.Fatalf("completion %s: %v", id, small.Trace)
		}
	}
	// The first ordering has no contrast yet. Neither a rejected completion
	// nor one reached only by rejected siblings can keep that early position.
	for _, rejected := range [][]int64{{5}, {1, 3}} {
		req.Query = syntheticRequest().Query
		vectors := map[int64][]float32{}
		for i := range mems {
			vectors[int64(i+1)] = req.Query
		}
		for _, id := range rejected {
			vectors[id] = []float32{-1, 0}
		}
		d := bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems, vectors: vectors}), scope, req)
		if !slices.ContainsFunc(d.Trace, func(r TraceRow) bool {
			return r.ID == completion && r.Parent == event.ID && r.Result == "parent_not_taken"
		}) {
			t.Fatalf("completion must return to its omitted event when contrast rejects %v: %v", rejected, d.Trace)
		}
	}
}

func TestDeliverContrastOnSameSlotSiblings(t *testing.T) {
	event := memory.Memory{ID: "M4", Kind: "event", Scene: "S1", Body: strings.Repeat("meeting ", 30)}
	mems := []memory.Memory{
		{ID: "M1", Kind: "fact", Scene: "S1", About: "N1", Slot: "duty", At: event.ID, Body: strings.Repeat("first duty ", 8)},
		{ID: "M2", Kind: "fact", Scene: "S1", About: "N2", Body: "independent"},
		{ID: "M3", Kind: "fact", Scene: "S1", About: "N3", Slot: "duty", At: event.ID, Body: "second duty"}, event,
	}
	for _, rejected := range []int{0, 2} {
		t.Run(mems[rejected].ID, func(t *testing.T) {
			scope, req := shownSubjectRequest()
			vectors := map[int64][]float32{}
			for i := range mems {
				vectors[int64(i+1)] = req.Query
			}
			vectors[int64(rejected+1)] = []float32{-1, 0}
			db := fixtureDB(t, &contrastFixture{memories: mems, vectors: vectors})
			got := bundleDelivery(t, db, scope, req)
			var order []string
			req.Chars = 0
			for _, r := range got.Trace {
				order = append(order, r.ID)
				if r.ID == mems[0].ID || r.ID == mems[1].ID {
					req.Chars += r.Size
				}
			}
			first, independent, sibling := mems[0].ID, mems[1].ID, mems[2].ID
			if len(order) != len(mems) || order[0] != first || order[1] != independent ||
				!slices.ContainsFunc(got.Trace, func(r TraceRow) bool { return r.ID == mems[rejected].ID && r.Result == "contrast_removed" }) {
				t.Fatalf("contrast must leave the rejected fact in its ordinary position: %v", got.Trace)
			}
			tight := bundleDelivery(t, db, scope, req)
			want := []string{first, independent}
			if rejected == 0 {
				want = want[1:]
			}
			if !slices.Equal(tight.IDs, want) || !slices.ContainsFunc(tight.Trace, func(r TraceRow) bool { return r.ID == sibling && r.Result == "over_ceiling" }) {
				t.Fatalf("contrast must not refill the frozen selection: %v", tight.Trace)
			}
		})
	}
}

func bundleDelivery(t *testing.T, db *DB, scope []memory.ScopedTurn, req DeliveryRequest) Delivery {
	t.Helper()
	d, err := db.Deliver(scope, req)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDeliverCompletingFactOverBudgetKeepsEvent(t *testing.T) {
	db := testDB(t)
	input := "리나가 진홍인장을 떠올렸다"
	s := chatOf(t, [][2]string{{"처음", "첫 답"}, {"오늘", "마지막 답"}}, input)
	_, it, _ := a24Save(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"리나"},{"id":"n2","name":"세계 규칙"}],"memories":[{"id":"m1","kind":"event","body":"진홍인장이 빛났다"},{"id":"m2","kind":"fact","about":"n2","at":"m1","body":"봉인은 같은 등급의 열쇠로만 열린다"}]}`)
	event, fact := it.Memories[0].ID, it.Memories[1].ID
	req := DeliveryRequest{Input: input, Payload: printsOf(turnSource(s, 1)), Only: map[string]bool{event: true, fact: true}, Chars: 2000}
	wide, err := db.Deliver(memory.ScopeOf(s), req)
	if err != nil || !slices.Equal(wide.IDs, []string{event, fact}) {
		t.Fatalf("wide: %v, %v", wide.Trace, err)
	}
	for _, r := range wide.Trace {
		if r.ID == event {
			req.Chars = r.Size
		}
	}
	small, err := db.Deliver(memory.ScopeOf(s), req)
	if err != nil || !slices.Equal(small.IDs, []string{event}) {
		t.Fatalf("boundary: %v, %v", small.Trace, err)
	}
	for _, r := range small.Trace {
		if r.ID == fact && r.Parent == event && r.Result == "over_ceiling" {
			return
		}
	}
	t.Fatalf("missing over-budget completion: %v", small.Trace)
}
