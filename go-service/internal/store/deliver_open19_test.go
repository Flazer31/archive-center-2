package store

import (
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

// 1.9: an obligation, shared goal or question holds the general lane's open
// slot only while it is current (CurrentFacts reads it as open). One a later
// turn closed reaches the lane only through Select's recall and then competes
// as a fact: it neither fills the open slot, nor stands for its entity as the
// input fact, nor makes a scene of its own that revives past events.

// open19Order runs generalOrder over k with one shown turn (place 1) and the
// current facts CurrentFacts reads. sims is the input similarity read.
func open19Order(t *testing.T, k memory.Known, input string, selected map[string]bool, sims map[string]float64) ([]candidate, map[string]int, map[string]string) {
	t.Helper()
	current := map[string]bool{}
	for _, f := range memory.CurrentFacts(k) {
		current[f.ID] = true
	}
	similar := func(ids []string) (map[string]float64, []float64, int, error) {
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
	order, lanes, why, _, _, _, err := generalOrder(k, map[int64]int{1: 0, 2: 1}, make([]memory.ScopedTurn, 2), 1, 2, input,
		memory.Superseded(k), map[string]string{}, selected, current, func(*memory.KnownMemory) bool { return false }, similar)
	if err != nil {
		t.Fatal(err)
	}
	return order, lanes, why
}

func open19Mem(id, kind, body string, set func(*memory.Memory)) memory.KnownMemory {
	m := memory.KnownMemory{ID: id, Turn: 1, Job: 1, Memory: memory.Memory{ID: id, Kind: kind, Body: body}}
	if set != nil {
		set(&m.Memory)
	}
	return m
}

func open19Names() []memory.KnownName {
	return []memory.KnownName{{ID: "N1", Name: "리나", Type: "person", Turn: 1}, {ID: "N2", Name: "마크", Type: "person", Turn: 1}}
}

func obligation(status string) func(*memory.Memory) {
	return func(m *memory.Memory) { m.About, m.To, m.Mode, m.Status = "N1", memory.Who{"N2"}, "의무", status }
}

// Test 1: a closed obligation Select recalled (closed by its own status or by a
// later status effect, "changed" included) is in the fact lane; the current
// obligation alone holds the open lane and takes the round's open slot.
func TestOpen19ClosedObligationLeavesOpenLane(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string // the record's own status
		effect string // a later status effect on it
	}{
		{"fulfilled", "fulfilled", ""},
		{"cancelled", "cancelled", ""},
		{"missed", "missed", ""},
		{"effect fulfilled", "active", "fulfilled"},
		{"effect cancelled", "active", "cancelled"},
		{"effect changed", "active", "changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := memory.Known{Names: open19Names(), Memories: []memory.KnownMemory{
				open19Mem("C", "fact", "리나는 마크에게 쇠못 상자를 보내기로 했다", obligation(tc.status)),
				open19Mem("O", "fact", "리나는 보름까지 마크에게 은화를 갚기로 했다", obligation("active")),
			}}
			if tc.effect != "" {
				e := open19Mem("E", "event", "리나가 마크에게 편지를 보냈다", func(m *memory.Memory) {
					m.Roles = &memory.Roles{Actor: []string{"N1"}}
					m.Effects = []memory.Effect{{About: "C", Status: tc.effect}}
				})
				e.Turn = 2
				k.Memories = append(k.Memories, e)
			}
			// the closed record ranks first; before 1.9 it took the open slot
			sims := map[string]float64{"C": 0.9, "O": 0.2, "E": 0.1}
			// both reach the lane by Select (the input names no one)
			order, lanes, _ := open19Order(t, k, "", map[string]bool{"C": true, "O": true}, sims)
			if lanes["C"] != laneFact || lanes["O"] != laneOpen {
				t.Fatalf("lanes C=%d O=%d, want C fact (%d), O open (%d)", lanes["C"], lanes["O"], laneFact, laneOpen)
			}
			var ids []string
			for _, c := range order {
				ids = append(ids, c.id)
			}
			if !slices.Contains(ids, "C") || !slices.Contains(ids, "O") {
				t.Fatalf("recalled closed and open obligations both kept: %v", ids)
			}
			for _, c := range order {
				if lanes[c.id] == laneOpen && c.id != "O" {
					t.Fatalf("%s in the open lane: %v", c.id, ids)
				}
			}
		})
	}
}

// Test 2: the input names her; a closed promise ranks above her current fact,
// yet the current fact is her input fact and the closed promise is not.
func TestOpen19InputFactIsCurrent(t *testing.T) {
	for _, status := range []string{"fulfilled", "cancelled", "missed"} {
		t.Run(status, func(t *testing.T) {
			k := memory.Known{Names: open19Names(), Memories: []memory.KnownMemory{
				open19Mem("C", "fact", "리나는 마크에게 쇠못 상자를 보내기로 했다", obligation(status)),
				open19Mem("F", "fact", "리나는 마을 대장간을 운영한다", func(m *memory.Memory) { m.About, m.Slot, m.Mode = "N1", "일", "상태" }),
			}}
			sims := map[string]float64{"C": 0.9, "F": 0.1}
			order, lanes, why := open19Order(t, k, "리나가 문을 열었다", map[string]bool{"C": true}, sims)
			if len(order) == 0 || order[0].id != "F" || why["F"] != WhyInputFact {
				t.Fatalf("current fact not the input fact: order %v, why %v", order, why)
			}
			if why["C"] == WhyInputFact || lanes["C"] != laneFact || !slices.ContainsFunc(order, func(c candidate) bool { return c.id == "C" }) {
				t.Fatalf("closed promise: why %q lane %d, order %v", why["C"], lanes["C"], order)
			}
		})
	}
	// with no current fact of hers, no input fact is picked at all
	k := memory.Known{Names: open19Names(), Memories: []memory.KnownMemory{
		open19Mem("C", "fact", "리나는 마크에게 쇠못 상자를 보내기로 했다", obligation("fulfilled")),
	}}
	_, _, why := open19Order(t, k, "리나가 문을 열었다", map[string]bool{"C": true}, map[string]float64{"C": 0.9})
	if why["C"] == WhyInputFact {
		t.Fatalf("closed promise stood for its entity: %v", why)
	}
}

// Test 4 (order): active, empty, partial, paused, resumed and self-revised
// ("changed" on the record itself) obligations stay current and open.
func TestOpen19OpenStatusesKeepOpenLane(t *testing.T) {
	for _, status := range []string{"active", "", "partial", "paused", "resumed", "changed"} {
		k := memory.Known{Names: open19Names(), Memories: []memory.KnownMemory{
			open19Mem("O", "fact", "리나는 보름까지 마크에게 은화를 갚기로 했다", obligation(status)),
		}}
		_, lanes, _ := open19Order(t, k, "", map[string]bool{"O": true}, nil)
		if lanes["O"] != laneOpen {
			t.Fatalf("status %q: lane %d, want open", status, lanes["O"])
		}
	}
	// goal and question modes alike; a resolved question leaves the lane
	for mode, closed := range map[string]string{"공동 목표": "fulfilled", "질문·위험": "resolved"} {
		k := memory.Known{Names: open19Names(), Memories: []memory.KnownMemory{
			open19Mem("O", "fact", "리나와 마크는 다리를 함께 고치려 한다", func(m *memory.Memory) { m.About, m.Mode, m.Status = "N1", mode, "active" }),
			open19Mem("C", "fact", "리나와 마크는 지붕을 함께 고치려 했다", func(m *memory.Memory) { m.About, m.Mode, m.Status = "N1", mode, closed }),
		}}
		_, lanes, _ := open19Order(t, k, "", map[string]bool{"O": true, "C": true}, nil)
		if lanes["O"] != laneOpen || lanes["C"] != laneFact {
			t.Fatalf("%s: lanes O=%d C=%d", mode, lanes["O"], lanes["C"])
		}
	}
}

// Test 4 (delivery): the open statuses keep the open lane's scene-contrast
// protection with a shown window, as active does.
func TestOpen19OpenStatusesKeepContrastProtection(t *testing.T) {
	for _, status := range []string{"partial", "paused", "resumed", "changed"} {
		t.Run(status, func(t *testing.T) {
			mems := []memory.Memory{
				{Kind: "fact", Scene: "S1", About: "N1", Mode: "의무", Status: status, Body: "return the borrowed key"},
				{Kind: "fact", Scene: "S1", About: "N1", Mode: "상태", Body: "wears a silver ring"},
				{Kind: "event", Scene: "S1", Body: "a bell rings"},
			}
			db := fixtureDB(t, &contrastFixture{memories: mems,
				vectors: map[int64][]float32{1: {-1, 0}, 2: {-1, 0}, 3: {1, 0}}})
			scope, req := shownSubjectRequest()
			got := bundleDelivery(t, db, scope, req)
			results := map[string]string{}
			for _, r := range got.Trace {
				results[r.ID] = r.Result
			}
			if got.Window != 1 || results["M1"] != "taken" || results["M2"] != "contrast_removed" || !slices.Contains(got.IDs, "M1") {
				t.Fatalf("window=%d: %v", got.Window, got.Trace)
			}
		})
	}
}

// Test 3: an explicitly recalled closed promise (a rare word of the input) is
// still delivered, through the fact lane, with the status that closed it.
func TestOpen19RecalledClosedPromiseKeepsClosingStatus(t *testing.T) {
	for _, tc := range []struct {
		name, own, effect, want string
	}{
		{"own status", "fulfilled", "", "status fulfilled"},
		{"closing effect", "active", "cancelled", "status cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mems := []memory.Memory{
				{Kind: "fact", About: "N1", Mode: "의무", Status: tc.own, Body: "대상은 은빛 나침반을 돌려주기로 약속했다"},
				{Kind: "fact", About: "N1", Mode: "상태", Body: "대상은 창가에 앉아 있다"},
			}
			if tc.effect != "" {
				mems = append(mems, memory.Memory{Kind: "event", Body: "약속이 취소되었다", Effects: []memory.Effect{{About: "M1", Status: tc.effect}}})
			}
			db := fixtureDB(t, &contrastFixture{memories: mems})
			req := syntheticRequest()
			req.Query = nil
			req.Input = "그 은빛 나침반은 어떻게 됐지?"
			got := bundleDelivery(t, db, syntheticScope(), req)
			l := lineOf(got, "M1")
			if !strings.Contains(l, tc.want) || strings.Contains(l, "status active") {
				t.Fatalf("recalled closed promise: %q (trace %v)", l, got.Trace)
			}
			for _, r := range got.Trace {
				if r.ID == "M1" && r.Why == WhyInputFact {
					t.Fatalf("closed promise delivered as the input fact: %v", got.Trace)
				}
			}
		})
	}
}

func TestOpen19DeliveryFiltersStandingOccurrences(t *testing.T) {
	mems := []memory.Memory{
		{ID: "M1", Kind: "fact", About: "N1", Mode: "의무", Standing: true, Status: "missed", Body: "Log every inspection"},
		{Kind: "event", Body: "An inspection took place", Effects: []memory.Effect{
			{About: "M1", Status: "fulfilled"},
			{About: "M1", Slot: "money", Before: "10", Value: "5", Status: "fulfilled"},
		}},
		{Kind: "view", Owner: "N1", Body: "One inspection seemed sufficient", Basis: &memory.Basis{Via: "inference", Ref: "M2.1"}},
		{Kind: "view", Owner: "N1", Body: "The inspection seemed costly", Basis: &memory.Basis{Via: "inference", Ref: "M2.2"}},
	}
	folded, notes := memory.Fold(memory.Output{Memories: mems}, memory.Known{})
	effects := folded.Memories[1].Effects
	if len(effects) != 2 || effects[0].About != "M1" || effects[0].Status != "" || effects[1].Status != "" {
		t.Fatalf("folded effects: %+v, notes %v", effects, notes)
	}
	for _, tc := range []struct {
		name     string
		memories []memory.Memory
	}{{"raw", mems}, {"folded", folded.Memories}} {
		t.Run(tc.name, func(t *testing.T) {
			db := fixtureDB(t, &contrastFixture{memories: tc.memories})
			req := syntheticRequest()
			req.Query = nil
			req.Input += " inspection"
			got := bundleDelivery(t, db, syntheticScope(), req)
			open := slices.ContainsFunc(got.Trace, func(r TraceRow) bool {
				return r.ID == "M1" && r.Result == "taken" && r.Rank/10000 == laneOpen
			})
			if l := lineOf(got, "M1"); !open || !strings.Contains(l, "Log every inspection") || strings.Contains(l, "missed") {
				t.Fatalf("standing obligation: %q, trace %v", l, got.Trace)
			}
			if l := lineOf(got, "M2"); !strings.Contains(l, "[money 10 -> 5]") ||
				strings.Count(l, "->") != 1 || strings.Contains(l, "fulfilled") || strings.Contains(got.Block, "[:  ->]") {
				t.Errorf("event effect: %q", l)
			}
			if l := lineOf(got, "M3"); !strings.Contains(l, "One inspection seemed sufficient") || strings.Contains(l, "based on") {
				t.Errorf("occurrence basis: %q", l)
			}
			if l := lineOf(got, "M4"); !strings.Contains(l, "The inspection seemed costly") ||
				!strings.Contains(l, "based on") || !strings.Contains(l, "An inspection took place [money: 10 -> 5]") ||
				strings.Contains(l, "fulfilled") {
				t.Errorf("value basis: %q", l)
			}
		})
	}
}

// Test 5: a closed promise reached only by recall and a name makes no scene of
// its own, so a past event tied to it only by a field (the promise was recorded
// at it) ends as UP10 ends any name-only past; the same promise open keeps it.
// A stored link (fulfills) to the held promise still keeps its event.
func TestOpen19ClosedPromiseNoFieldTieScene(t *testing.T) {
	build := func(status string) memory.Known {
		k := up10Known()
		for i := range k.Memories {
			if k.Memories[i].ID == "M10" {
				k.Memories[i].Status = status
				k.Memories[i].At = "M5"
			}
		}
		k.Links = append(k.Links, memory.KnownLink{ID: "L9", From: "M4", Rel: "fulfills", To: "M10", Turn: 1})
		return k
	}
	input := "리나는 아침으로 빵과 수프를 주문했다"
	ids := func(order []candidate) []string {
		var out []string
		for _, c := range order {
			out = append(out, c.id)
		}
		return out
	}
	selected := map[string]bool{"M10": true}
	closed, lanes, _ := open19Order(t, build("fulfilled"), input, selected, nil)
	got := ids(closed)
	if !slices.Contains(got, "M10") || lanes["M10"] != laneFact {
		t.Fatalf("recalled closed promise lost or not a fact: %v lanes %v", got, lanes)
	}
	if slices.Contains(got, "M5") {
		t.Fatalf("field tie to a closed promise revived a past event: %v", got)
	}
	if !slices.Contains(got, "M4") {
		t.Fatalf("stored link to the held promise lost its event: %v", got)
	}
	for _, id := range []string{"M1", "M2", "M3", "M6"} {
		if slices.Contains(got, id) {
			t.Fatalf("unrelated past event %s delivered: %v", id, got)
		}
	}
	open, lanes, _ := open19Order(t, build("active"), input, nil, nil)
	got = ids(open)
	if lanes["M10"] != laneOpen || !slices.Contains(got, "M5") || !slices.Contains(got, "M4") {
		t.Fatalf("open promise's scene ties: %v lanes %v", got, lanes)
	}
}
