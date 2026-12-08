package store

import (
	"slices"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestGeneralAbsentFirstInEveryLane(t *testing.T) {
	for _, tc := range []struct {
		name, kind, mode string
		lane             int
	}{
		{"fact", "fact", "상태", laneFact},
		{"view", "view", "", laneView},
		{"obligation", "fact", "의무", laneOpen},
		{"goal", "fact", "공동 목표", laneOpen},
		{"risk", "fact", "질문·위험", laneOpen},
		{"event", "event", "", laneEvent},
		{"rule", "fact", "세계 규칙", laneRule},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := memory.Known{Names: []memory.KnownName{
				{ID: "N1", Name: "Jade", Type: "person", Turn: 1},
				{ID: "N2", Name: "Pearl", Type: "person", Turn: 1},
			}}
			// Input-fact picks precede the lane rounds. Give each person a
			// separate first fact so the tested pair reaches the lane ordering.
			for i, who := range []string{"N1", "N2", "N1", "N2"} {
				id := []string{"pick-present", "pick-absent", "present", "absent"}[i]
				m := memory.Memory{Kind: "fact", About: who, Slot: id, Mode: "상태", Body: id}
				if i >= 2 {
					m.Kind, m.Mode = tc.kind, tc.mode
					if tc.kind == "event" {
						m.About = ""
						m.Roles = &memory.Roles{Actor: []string{who}}
					} else if tc.kind == "view" {
						m.Owner = who
					}
				}
				k.Memories = append(k.Memories, memory.KnownMemory{ID: id, Turn: 1, Job: 1, Memory: m})
			}
			scope := make([]memory.ScopedTurn, 2)
			scope[1].Source.Members = []memory.SourceMember{{Data: "Jade waits"}}
			all := map[string]bool{"pick-present": true, "pick-absent": true, "present": true, "absent": true}
			similar := func([]string) (map[string]float64, []float64, int, error) {
				return map[string]float64{"pick-present": 1, "pick-absent": 1, "present": 0.9, "absent": 0.8}, nil, 0, nil
			}
			for _, cut := range []int{1, 2} {
				order, lanes, _, _, _, anchors, err := generalOrder(k, map[int64]int{1: 0}, scope, cut, 2,
					"Jade Pearl", nil, nil, all, all, func(*memory.KnownMemory) bool { return false }, similar)
				if err != nil {
					t.Fatal(err)
				}
				var pair []string
				for _, c := range order {
					if c.id == "present" || c.id == "absent" {
						if lanes[c.id] != tc.lane {
							t.Fatalf("%s lane %d, want %d", c.id, lanes[c.id], tc.lane)
						}
						pair = append(pair, c.id)
					}
				}
				want := []string{"present", "absent"}
				if cut < 2 {
					want = []string{"absent", "present"}
				}
				if !anchors.refersToAbsent(&k.Memories[3]) || !slices.Equal(pair, want) {
					t.Fatalf("cut=%d: lane pair %v, want %v (absent anchors %v)", cut, pair, want, anchors.absent)
				}
			}
		})
	}
}

func TestDeliverOpenLaneSurvivesSceneContrastWithWindow(t *testing.T) {
	t.Run("closed obligation", func(t *testing.T) {
		for _, vector := range [][]float32{{-1, 0}, {0, 1}} {
			mems := []memory.Memory{
				{Kind: "fact", Scene: "S1", About: "N1", Mode: "의무", Status: "fulfilled", Body: "return the borrowed key"},
				{Kind: "event", Scene: "S1", Body: "a bell rings"},
			}
			db := fixtureDB(t, &contrastFixture{memories: mems,
				vectors: map[int64][]float32{1: vector, 2: {1, 0}}})
			scope, req := shownSubjectRequest()
			baseline := req
			baseline.Query = nil
			wide := bundleDelivery(t, db, scope, baseline)
			if !slices.Contains(wide.IDs, "M1") {
				t.Fatalf("fixture must admit the closed obligation: %v", wide.Trace)
			}
			got := bundleDelivery(t, db, scope, req)
			if got.Window != 1 || slices.Contains(got.IDs, "M1") ||
				!slices.ContainsFunc(got.Trace, func(r TraceRow) bool {
					return r.ID == "M1" && r.Result == "contrast_removed"
				}) {
				t.Fatalf("vector=%v, window=%d: %v", vector, got.Window, got.Trace)
			}
		}
	})
	for _, mode := range []string{"의무", "공동 목표", "질문·위험"} {
		t.Run(mode, func(t *testing.T) {
			for _, shown := range []bool{false, true} {
				mems := []memory.Memory{
					{Kind: "fact", Scene: "S1", About: "N1", Mode: mode, Status: "active", Body: "return the borrowed key"},
					{Kind: "fact", Scene: "S1", About: "N1", Mode: "상태", Body: "wears a silver ring"},
					{Kind: "event", Scene: "S1", Body: "a bell rings"},
				}
				db := fixtureDB(t, &contrastFixture{memories: mems,
					vectors: map[int64][]float32{1: {-1, 0}, 2: {-1, 0}, 3: {1, 0}}})
				scope, req := syntheticScope(), syntheticRequest()
				// With no shown turn, naming the subject would invoke the
				// existing absent-entity exemption and mask the window check.
				req.Input = ""
				if shown {
					scope, req = shownSubjectRequest()
				}
				baseline := req
				baseline.Query = nil
				wide := bundleDelivery(t, db, scope, baseline)
				if len(wide.IDs) != 3 {
					t.Fatalf("fixture must admit all records: %v", wide.Trace)
				}
				got := bundleDelivery(t, db, scope, req)
				wantWindow := 0
				wantOpen := "contrast_removed"
				if shown {
					wantWindow, wantOpen = 1, "taken"
				}
				results := map[string]string{}
				for _, r := range got.Trace {
					results[r.ID] = r.Result
				}
				if got.Window != wantWindow || results["M1"] != wantOpen ||
					results["M2"] != "contrast_removed" || results["M3"] != "taken" ||
					slices.Contains(got.IDs, "M1") != shown {
					t.Fatalf("shown=%t, window=%d: %v", shown, got.Window, got.Trace)
				}
			}
		})
	}
}
