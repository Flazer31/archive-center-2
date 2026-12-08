package store

import (
	"slices"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestDeliverEventTransition(t *testing.T) {
	change := memory.Effect{About: "N1", Slot: "cargo", Before: "linen (2)", Value: "linen (3), copper (7), 41"}
	mems := []memory.Memory{
		{ID: "M1", Kind: "event", Scene: "S1", Body: "we set out"},
		{ID: "M2", Kind: "view", Scene: "S1", Body: "an impression"},
		{ID: "M3", Kind: "event", Scene: "S1", Body: "we loaded the cart"},
		{ID: "M4", Kind: "fact", Scene: "S1", About: "N1", Body: "keeper"},
		{ID: "M5", Kind: "event", Scene: "S1", Body: "pinned departure"},
	}
	first, changed := mems[0].ID, mems[2].ID
	for _, tc := range []struct {
		name, input, owner, before string
		prefer                     bool
	}{
		{"added", "대상 copper", "N2", change.Before, true},
		{"named-owner", "대상 cargo", "N1", change.Before, true},
		{"other-owner", "대상 cargo", "N2", change.Before, false},
		{"existing-name", "대상 linen", "N2", change.Before, false},
		{"number-only", "대상 41", "N2", change.Before, false},
		{"no-previous-value", "대상 copper", "N2", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := change
			e.About, e.Before = tc.owner, tc.before
			mems[2].Effects = nil
			read := func() Delivery {
				req := syntheticRequest()
				req.Input, req.Query = tc.input, nil
				return bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems, holds: map[int64]string{5: HoldPin}}), syntheticScope(), req)
			}
			base := read()
			i, j := slices.Index(base.IDs, first), slices.Index(base.IDs, changed)
			if len(base.IDs) != len(mems) || i < 0 || j <= i || base.IDs[0] != mems[4].ID || base.IDs[1] != mems[3].ID {
				t.Fatalf("need a pin, an input fact and two ordinary event positions: %v", base.Trace)
			}
			want := slices.Clone(base.IDs)
			if tc.prefer {
				want[i], want[j] = want[j], want[i]
			}
			mems[2].Effects = []memory.Effect{e}
			got := read()
			if !slices.Equal(got.IDs, want) {
				t.Fatalf("event order for %q: got %v want %v", tc.input, got.IDs, want)
			}
		})
	}
}

func TestDeliverTransitionAtCurrentPlace(t *testing.T) {
	db := testDB(t)
	input := "미라가 수문을 살핀다"
	s := chatOf(t, [][2]string{{"출발", "길을 나섰다"}, {"도착", "앞을 살폈다"}}, input)
	_, old, _ := a24Save(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"미라","type":"person"},{"id":"n2","name":"나루터","type":"place"},{"id":"n3","name":"부두","type":"place"}],"memories":[
		{"id":"m1","kind":"event","body":"배를 묶었다","roles":{"actor":["n1"]}},
		{"id":"m2","kind":"event","body":"부두를 고쳤다","roles":{"actor":["n1"]},"effects":[{"about":"n3","slot":"수문","before":"나무","value":"돌"}]},
		{"id":"m3","kind":"event","body":"나루터를 고쳤다","roles":{"actor":["n1"]},"effects":[{"about":"n2","slot":"수문","before":"나무","value":"돌"}]}]}`)
	a24Save(t, db, turnSource(s, 1), `{"memories":[{"id":"m1","kind":"event","body":"닻을 내렸다","roles":{"place":["`+old.Names[1].ID+`"]}}]}`)
	got := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: input, Payload: printsOf(turnSource(s, 1)), Chars: 2000})
	want := []string{old.Memories[2].ID, old.Memories[0].ID, old.Memories[1].ID}
	if !slices.Equal(got.IDs, want) {
		t.Fatalf("only the current place's change moves: got %v want %v", got.IDs, want)
	}
}

func TestDeliverTransitionBundles(t *testing.T) {
	mems := []memory.Memory{
		{ID: "M1", Kind: "event", Scene: "S1", Body: "no completion"},
		{ID: "M2", Kind: "event", Scene: "S1", Body: "ordinary delivery"},
		{ID: "M3", Kind: "event", Scene: "S1", Body: "changed delivery", Effects: []memory.Effect{{Before: "linen", Value: "linen, copper"}}},
		{ID: "M4", Kind: "fact", Scene: "S2", About: "N2", At: "M2", Slot: "receipt", Body: "first receipt"},
		{ID: "M5", Kind: "fact", Scene: "S2", About: "N3", At: "M3", Slot: "receipt", Body: "second receipt"},
		{ID: "M6", Kind: "fact", Scene: "S1", About: "N2", At: "M1", Slot: "duty", Body: "first duty"},
		{ID: "M7", Kind: "fact", Scene: "S1", About: "N3", At: "M1", Slot: "duty", Body: "second duty"},
	}
	for _, tc := range []struct {
		name     string
		rejected *memory.Memory
	}{{"whole-bundles", nil}, {"contrast-on-event", &mems[2]}, {"contrast-on-follower", &mems[4]}} {
		t.Run(tc.name, func(t *testing.T) {
			req := syntheticRequest()
			f := &contrastFixture{memories: mems}
			if tc.rejected == nil {
				req.Query = nil
			} else {
				f.vectors = map[int64][]float32{}
				for i := range mems {
					f.vectors[int64(i+1)] = req.Query
					if &mems[i] == tc.rejected {
						f.vectors[int64(i+1)] = []float32{-1, 0}
					}
				}
			}
			db := fixtureDB(t, f)
			base := bundleDelivery(t, db, syntheticScope(), req)
			req.Input += " copper"
			got := bundleDelivery(t, db, syntheticScope(), req)
			traceIDs := func(d Delivery) []string {
				var ids []string
				for _, r := range d.Trace {
					ids = append(ids, r.ID)
				}
				return ids
			}
			want := traceIDs(base)
			first, changed := slices.Index(want, mems[1].ID), slices.Index(want, mems[2].ID)
			if len(want) != len(mems) || first <= 0 || changed <= first || changed+1 >= len(want) ||
				want[first+1] != mems[3].ID || want[changed+1] != mems[4].ID || !slices.Contains(want[:first], mems[0].ID) {
				t.Fatalf("need an earlier singleton and two comparable event/completion bundles: %v", base.Trace)
			}
			if tc.rejected == nil {
				want[first], want[changed] = want[changed], want[first]
				want[first+1], want[changed+1] = want[changed+1], want[first+1]
				if !slices.Equal(got.IDs, want) {
					t.Fatalf("move both event and completion, keep every record: got %v want %v", got.IDs, want)
				}
			} else if !slices.ContainsFunc(got.Trace, func(r TraceRow) bool { return r.ID == tc.rejected.ID && r.Result == "contrast_removed" }) ||
				!slices.Equal(got.IDs, base.IDs) {
				t.Fatalf("contrast must remove the same row from the frozen selection: %v", got.Trace)
			}
			if ids := traceIDs(got); !slices.Equal(ids, want) {
				t.Fatalf("bundle positions before the ceiling: got %v want %v", ids, want)
			}
		})
	}
}
