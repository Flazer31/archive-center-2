package store

import (
	"slices"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestDeliverLiteralNameAtRecordTurn(t *testing.T) {
	db := testDB(t)
	s := chatOf(t, [][2]string{{"begin", "ready"}, {"move", "later"}, {"wait", "quiet"}}, "ask")
	job, old, _ := a24Save(t, db, turnSource(s, 0), `{"entities":[
		{"id":"n1","name":"Amber","type":"person"},{"id":"n2","name":"Opal","type":"person"},
		{"id":"n3","name":"Opal","type":"thing"},{"id":"n4","name":"Ruby","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","about":"Amber","body":"tied a knot"},
		{"id":"m2","kind":"fact","about":"Opal","body":"holds a seal"},
		{"id":"m3","kind":"fact","about":"Ruby","body":"keeps a key"},
		{"id":"m4","kind":"fact","about":"Beryl","body":"wears a ring"},
		{"id":"m5","kind":"fact","about":"Ambe","body":"lights a lamp"}]}`)
	a24Save(t, db, turnSource(s, 1), `{"entities":[{"id":"n1","name":"Beryl","type":"person"},{"id":"n2","name":"Ruby","type":"thing"}]}`)
	for i, tc := range []struct {
		name, literal, input string
		preferred            bool
	}{
		{"unique", "Amber", "Amber", true}, {"ambiguous", "Opal", "Opal", false},
		{"later-homonym", "Ruby", "Ruby", true}, {"later-first-name", "Beryl", "Beryl", false},
		{"partial", "Ambe", "Amber", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := old.Memories[i]
			req := DeliveryRequest{Input: tc.input, Payload: printsOf(turnSource(s, 2)), Chars: 2000}
			got := bundleDelivery(t, db, memory.ScopeOf(s), req)
			picked := slices.ContainsFunc(got.Trace, func(r TraceRow) bool {
				return r.ID == m.ID && r.Result == "taken" && (r.Why == WhyInputFact || r.Why == WhyCalled)
			})
			if picked != tc.preferred {
				t.Errorf("input fact for %q: got %v, want %v; trace %v", tc.literal, picked, tc.preferred, got.Trace)
			}
			after, err := db.ItemsOf([]int64{job.ID})
			if err != nil || len(after.Memories) != len(old.Memories) || m.About != tc.literal || after.Memories[i].About != tc.literal {
				t.Fatalf("stored literal must survive delivery: %q, %v", m.About, err)
			}
		})
	}
}

func TestDeliverAbsentEventOrder(t *testing.T) {
	db := testDB(t)
	s := chatOf(t, [][2]string{{"begin", "ready"}, {"Jade arrives", "the gate opens"}, {"wait", "quiet at Onyx"}}, "ask")
	_, old, _ := a24Save(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Jade","type":"person"},{"id":"n2","name":"Pearl","type":"person"},{"id":"n3","name":"Onyx","type":"place"}],
		"memories":[{"id":"m1","kind":"event","roles":{"actor":["n1"],"place":["n3"]},"body":"first bell"},
		{"id":"m2","kind":"event","roles":{"target":["n2"],"place":["n3"]},"body":"second bell"},
		{"id":"m3","kind":"event","roles":{"speaker":["n2"],"actor":["n1"],"place":["n3"]},"body":"third bell"},
		{"id":"m4","kind":"event","roles":{"object":["n2"],"place":["n3"]},"body":"fourth bell"}]}`)
	payload := append(printsOf(turnSource(s, 1)), printsOf(turnSource(s, 2))...)
	base := []string{old.Memories[0].ID, old.Memories[1].ID, old.Memories[2].ID, old.Memories[3].ID}
	for _, tc := range []struct {
		name, input string
		want        []string
	}{
		{"present-in-one-turn", "Jade", base},
		{"absent-and-present", "Jade Pearl", []string{base[1], base[3], base[0], base[2]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: tc.input, Payload: payload, Chars: 2000})
			if got.Window != 2 || !slices.Equal(got.IDs, tc.want) {
				t.Fatalf("event order with %d turns shown: got %v want %v", got.Window, got.IDs, tc.want)
			}
		})
	}
	t.Run("contrast-with-both-named", func(t *testing.T) {
		hashes := map[string]string{}
		var docs []string
		for _, m := range old.Memories {
			hash := TextHash(m.Body)
			hashes[m.ID] = hash
			docs = append(docs, hash)
		}
		if err := db.SetDocHashes(hashes); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveEmbeddings("bells", docs, [][]float32{{-1, 0}, {-1, 0}, {-1, 0}, {1, 0}}); err != nil {
			t.Fatal(err)
		}
		req := DeliveryRequest{Input: "Jade Pearl bell", Model: "bells", Query: []float32{1, 0}, Payload: payload, Chars: 2000}
		got := bundleDelivery(t, db, memory.ScopeOf(s), req)
		// Same negative vector for the present actor, absent target and speaker-only reference.
		for i, id := range base {
			if slices.Contains(got.IDs, id) != (i == 1 || i == 3) {
				t.Errorf("contrast for %s: got %v", id, got.Trace)
			}
		}
	})
}

func TestDeliverAbsentContrast(t *testing.T) {
	memories := []memory.Memory{
		{Kind: "event", Scene: "S1", Roles: &memory.Roles{Object: []string{"N1"}}, Body: "a parcel"},
		{Kind: "event", Scene: "S1", Roles: &memory.Roles{Speaker: []string{"N1"}}, Body: "some words"},
		{Kind: "fact", Scene: "S1", Terms: "대상이 올 때", Body: "a condition"},
		{Kind: "view", Scene: "S1", Owner: "N1", Body: "an opinion"},
		{Kind: "fact", Scene: "S1", Body: "대상 appears in prose only"},
		{Kind: "event", Scene: "S1", Body: "the common direction"},
	}
	f := &contrastFixture{memories: memories, vectors: map[int64][]float32{1: {-1, 0}, 2: {-1, 0}, 3: {-1, 0}, 4: {-1, 0}, 5: {-1, 0}, 6: {1, 0}}}
	db := fixtureDB(t, f)
	req := syntheticRequest()
	got := bundleDelivery(t, db, syntheticScope(), req)
	for _, r := range got.Trace {
		kept := r.ID == "M1" || r.ID == "M3" || r.ID == "M4" || r.ID == "M6"
		if kept != slices.Contains(got.IDs, r.ID) || !kept && r.Result != "contrast_removed" {
			t.Errorf("%s: got %s, want delivered=%t", r.ID, r.Result, kept)
		}
	}
	if len(got.Trace) != len(memories) {
		t.Fatalf("missing contrast candidates: %v", got.Trace)
	}
}
