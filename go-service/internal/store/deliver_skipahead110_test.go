package store

import (
	"fmt"
	"maps"
	"math"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

func setSkipAhead(t *testing.T, enabled bool) {
	t.Helper()
	previous := SkipStalledLaneHead
	t.Cleanup(func() { SkipStalledLaneHead = previous })
	SkipStalledLaneHead = enabled
}

func checkSkipAheadOrder(t *testing.T, got []candidate, want ...string) {
	t.Helper()
	if ids := recall19IDs(got); !slices.Equal(ids, want) {
		t.Fatalf("order %v, want %v", ids, want)
	}
}

func TestSkipAheadStalledHead(t *testing.T) {
	lanes := map[int][]candidate{
		laneOpen:  {{id: "weak"}, {id: "strong"}, {id: "next"}},
		laneEvent: {{id: "competing"}},
	}
	sim := map[string]float64{"weak": .41, "strong": .82, "next": .81, "competing": .80}
	t.Run("enabled", func(t *testing.T) {
		setSkipAhead(t, true)
		got := relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, nil, nil, sim, .60, 1, false)
		checkSkipAheadOrder(t, got, "strong", "competing", "next", "weak")
	})
	t.Run("baseline", func(t *testing.T) {
		setSkipAhead(t, false)
		got := relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, nil, nil, sim, .60, 1, false)
		checkSkipAheadOrder(t, got, "competing", "weak", "strong", "next")
	})
}

func TestSkipAheadLaneHeadEligibility(t *testing.T) {
	setSkipAhead(t, true)
	for _, tc := range []struct {
		name string
		head float64
		want []string
	}{
		{"competing_lane", .61, []string{"strong", "competing", "head"}},
		{"single_lane_below_average", .41, []string{"strong", "head"}},
		{"single_lane_preserves_recency", .61, []string{"head", "strong"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lanes := map[int][]candidate{laneOpen: {{id: "head"}, {id: "strong"}}}
			sim := map[string]float64{"head": tc.head, "strong": .82}
			if tc.name == "competing_lane" {
				lanes[laneEvent] = []candidate{{id: "competing"}}
				sim["competing"] = .80
			}
			got := relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, nil, nil, sim, .60, 1, false)
			checkSkipAheadOrder(t, got, tc.want...)
		})
	}
}

func TestSkipAheadCompetingLaneAndRefresh(t *testing.T) {
	setSkipAhead(t, true)
	lanes := map[int][]candidate{
		laneFact:  {{id: "fact"}},
		laneEvent: {{id: "early"}, {id: "strong"}},
		laneView:  {{id: "view"}},
	}
	sim := map[string]float64{"fact": .75, "early": .70, "strong": .82, "view": .76}
	got := relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, nil, nil, sim, .60, 1, false)
	// The hidden .82 blocks the fact. Emitting it opens the band for the view in the same round.
	checkSkipAheadOrder(t, got, "strong", "view", "fact", "early")
}

func TestSkipAheadBlockerFirst(t *testing.T) {
	setSkipAhead(t, true)
	lanes := map[int][]candidate{
		laneFact:  {{id: "f"}},
		laneEvent: {{id: "e1"}, {id: "e2"}, {id: "e3"}},
	}
	sim := map[string]float64{"f": .75, "e1": .75, "e2": .75, "e3": .82}
	got := relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, nil, nil, sim, .60, 1, false)
	// The .82 holding the fact back goes first; the fact then precedes the event's equal .75s.
	checkSkipAheadOrder(t, got, "e3", "f", "e1", "e2")
}

func TestSkipAheadRRFTiesAndFactSlots(t *testing.T) {
	setSkipAhead(t, true)
	lanes := map[int][]candidate{
		laneFact:  {{id: "weak"}, {id: "first"}, {id: "second"}, {id: "third"}},
		laneEvent: {{id: "event"}},
	}
	// Equal similarities model a tie, and the later .82 still fits the band for both .80s.
	sim := map[string]float64{"weak": .41, "first": .80, "second": .80, "third": .82, "event": .81}
	got := relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, nil, nil, sim, .60, 1, false)
	checkSkipAheadOrder(t, got, "first", "second", "event", "third", "weak")
}

func TestSkipAheadProtectedHead(t *testing.T) {
	setSkipAhead(t, true)
	protected := []candidate{{id: "protected1"}, {id: "protected2"}, {id: "protected3"}, {id: "ordinary"}}
	sim := map[string]float64{"protected2": .12, "protected3": .11, "ordinary": .82, "event": .84}
	t.Run("why_here", func(t *testing.T) {
		lanes := map[int][]candidate{laneFact: protected, laneEvent: {{id: "event"}}}
		why := map[string]string{"protected1": WhyHere, "protected2": WhyHere, "protected3": WhyHere}
		got := relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, why, nil, sim, .60, 1, true)
		checkSkipAheadOrder(t, got, "protected1", "protected2", "event", "ordinary", "protected3")
	})
	t.Run("current_open", func(t *testing.T) {
		lanes := map[int][]candidate{laneOpen: protected, laneEvent: {{id: "event"}}}
		current := map[string]bool{"protected1": true, "protected2": true, "protected3": true}
		got := relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, nil, current, sim, .60, 1, true)
		checkSkipAheadOrder(t, got, "protected1", "event", "protected2", "ordinary", "protected3")
		got = relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, nil, current, sim, .60, 1, false)
		checkSkipAheadOrder(t, got, "ordinary", "event", "protected1", "protected2", "protected3")
	})
}

func TestSkipAheadSimilarityPopulation(t *testing.T) {
	setSkipAhead(t, true)
	lanes := map[int][]candidate{
		laneFact:  {{id: "missing"}, {id: "measured"}},
		laneEvent: {{id: "event"}},
	}
	for _, tc := range []struct {
		name               string
		avg, measured, evt float64
		baseCount          int
	}{
		{"no_baseline", .60, .10, .09, 0},
		{"equal_to_average", .60, .60, .61, 1},
		{"all_negative", -.30, -.20, -.30, 1},
		{"zero_is_measured", 0, 0, .01, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sim := map[string]float64{"measured": tc.measured, "event": tc.evt}
			got := relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, nil, nil, sim, tc.avg, tc.baseCount, false)
			checkSkipAheadOrder(t, got, "measured", "event", "missing")
		})
	}
}

func TestSkipAheadPermutation(t *testing.T) {
	setSkipAhead(t, true)
	picks := []candidate{{id: "pick", pos: 2}}
	first := map[int][]candidate{
		laneFact: {{id: "absent_fact", pos: 3}},
		laneView: {{id: "absent_view", pos: 4}},
	}
	lanes := map[int][]candidate{
		laneFact:  {{id: "fact1", pos: 5}, {id: "fact2", pos: 6}, {id: "fact3", pos: 7}},
		laneOpen:  {{id: "open1", pos: 8}, {id: "open2", pos: 9}},
		laneEvent: {{id: "event1", pos: 10}, {id: "event2", pos: 11}},
		laneView:  {{id: "view", pos: 12}},
		laneRule:  {{id: "rule", pos: 13}},
	}
	sim := map[string]float64{"fact2": .82, "fact3": .81, "open1": .2, "open2": .4, "event2": .83, "view": .8, "rule": .6}
	current := map[string]bool{"open1": true}
	got := relevanceLaneOrder(slices.Clone(picks), first, lanes, map[string]bool{"pick": true}, nil, current, sim, .60, 1, true)
	checkSkipAheadOrder(t, got[:min(3, len(got))], "pick", "absent_fact", "absent_view")
	want := map[candidate]int{picks[0]: 1}
	for _, group := range []map[int][]candidate{first, lanes} {
		for _, cs := range group {
			for _, c := range cs {
				want[c]++
			}
		}
	}
	counts := map[candidate]int{}
	for _, c := range got {
		counts[c]++
	}
	if !maps.Equal(counts, want) {
		t.Fatalf("got %v, want each candidate exactly once: %v", recall19IDs(got), want)
	}
}

func TestSkipAheadNoSimilarity(t *testing.T) {
	known := memory.Known{Memories: []memory.KnownMemory{
		open19Mem("event", "event", "An event", nil),
		open19Mem("fact1", "fact", "The first fact", nil),
		open19Mem("fact2", "fact", "The second fact", nil),
		open19Mem("fact3", "fact", "The third fact", nil),
	}}
	selected := map[string]bool{"event": true, "fact1": true, "fact2": true, "fact3": true}
	for _, enabled := range []bool{false, true} {
		name := "baseline"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			setSkipAhead(t, enabled)
			got, _, _, sim, _, _, err := generalOrder(known, map[int64]int{1: 0}, nil, 1, 1, "",
				nil, nil, selected, selected, func(*memory.KnownMemory) bool { return false },
				func([]string) (map[string]float64, []float64, int, error) { return nil, nil, 0, nil })
			if err != nil || len(sim) != 0 {
				t.Fatalf("similarities %v, error %v", sim, err)
			}
			checkSkipAheadOrder(t, got, "fact1", "fact2", "event", "fact3")
		})
	}
}

func TestSkipAheadReferenceEquivalence(t *testing.T) {
	const cases = 128
	lanes := []int{laneFact, laneOpen, laneEvent, laneView, laneRule, 7}
	for i := range cases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(i)))
			order := []candidate{{id: "prefix", pos: -1}}
			first := map[int][]candidate{}
			byLane := map[int][]candidate{}
			taken := map[string]bool{"prefix": true}
			why := map[string]string{}
			current := map[string]bool{}
			sim := map[string]float64{}
			avg := []float64{-.25, 0, .025, .50}[i%4]
			baseCount := i % 3
			active := i%2 == 0
			scores := []float64{-.8, -.12, 0, math.Copysign(0, -1), .025, .025, .20,
				math.Nextafter(.025, 0), math.Nextafter(.025, 1), .50, .50, .80, .95}
			if i%8 == 1 {
				scores = append(scores, math.Inf(-1), math.Inf(1))
			}
			for _, l := range lanes {
				count := rng.Intn(45)
				if i%16 == 0 && l != 7 {
					count = 500
				}
				for pos := range count {
					c := candidate{id: fmt.Sprintf("%d/%d", l, pos), pos: rng.Intn(1000)}
					switch rng.Intn(12) {
					case 0:
						first[l] = append(first[l], c)
					case 1:
						taken[c.id] = true
					case 2:
						why[c.id] = WhyHere
					case 3:
						current[c.id] = true
					case 4:
						// A shared ID must be removed from every lane when picked.
						c.id = fmt.Sprintf("shared/%d", pos%7)
					}
					if rng.Intn(5) != 0 {
						sim[c.id] = scores[rng.Intn(len(scores))]
					}
					byLane[l] = append(byLane[l], c)
				}
			}
			for _, enabled := range []bool{false, true} {
				setSkipAhead(t, enabled)
				gotTaken, wantTaken := maps.Clone(taken), maps.Clone(taken)
				want := referenceSkipAheadLaneOrder(slices.Clone(order), first, byLane, wantTaken, why, current, sim, avg, baseCount, active)
				got := relevanceLaneOrder(slices.Clone(order), first, byLane, gotTaken, why, current, sim, avg, baseCount, active)
				if len(got) != len(want) {
					t.Fatalf("skipAhead=%t: got %d candidates, want %d", enabled, len(got), len(want))
				}
				for pos := range want {
					if got[pos] != want[pos] {
						t.Fatalf("skipAhead=%t: position %d got %+v, want %+v", enabled, pos, got[pos], want[pos])
					}
				}
				if !maps.Equal(gotTaken, wantTaken) {
					t.Fatalf("skipAhead=%t: taken IDs differ", enabled)
				}
			}
		})
	}
}

func TestSkipAheadReferenceNaN(t *testing.T) {
	setSkipAhead(t, true)
	lanes := map[int][]candidate{
		laneFact:  {{id: "fact"}, {id: "fact2"}},
		laneEvent: {{id: "nan"}, {id: "event"}},
	}
	sim := map[string]float64{"fact": .85, "fact2": .6, "nan": math.NaN(), "event": .9}
	// Each slot has just one competing lane, making the legacy NaN order deterministic.
	want := referenceSkipAheadLaneOrder(nil, nil, lanes, map[string]bool{}, nil, nil, sim, 0, 0, false)
	got := relevanceLaneOrder(nil, nil, lanes, map[string]bool{}, nil, nil, sim, 0, 0, false)
	if !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", recall19IDs(got), recall19IDs(want))
	}
}

func TestSkipAheadLargePoolTiming(t *testing.T) {
	setSkipAhead(t, true)
	for _, tc := range []struct {
		name  string
		lanes []int
	}{
		{"production_round", []int{laneFact, laneOpen, laneEvent, laneView, laneRule}},
		{"six_lanes", []int{laneFact, laneOpen, laneEvent, laneView, laneRule, 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.lanes) == 6 {
				previous := generalRound
				generalRound = append(slices.Clone(generalRound), tc.lanes[5])
				t.Cleanup(func() { generalRound = previous })
			}
			const count = 5000
			lanes := make(map[int][]candidate, len(tc.lanes))
			sim := make(map[string]float64, count)
			for i := range count {
				id := strconv.Itoa(i)
				l := tc.lanes[i%len(tc.lanes)]
				lanes[l] = append(lanes[l], candidate{id: id, pos: i})
				switch {
				case i < count/2:
					sim[id] = .50 // passes baseline and repeatedly falls outside the competing band
				case l == laneFact:
					sim[id] = .90 // blocks the other lanes until emitted
				default:
					sim[id] = .80
				}
			}
			startReference := time.Now()
			want := referenceSkipAheadLaneOrder(nil, nil, lanes, map[string]bool{}, nil, nil, sim, .50, 1, false)
			referenceElapsed := time.Since(startReference)
			const batchSize = 16 // amortize timer resolution over multiple calls
			var elapsed [7]time.Duration
			for i := range elapsed {
				var taken [batchSize]map[string]bool
				var outputs [batchSize][]candidate
				for j := range taken {
					taken[j] = make(map[string]bool, count)
				}
				start := time.Now()
				for j := range outputs {
					outputs[j] = relevanceLaneOrder(nil, nil, lanes, taken[j], nil, nil, sim, .50, 1, false)
				}
				elapsed[i] = time.Since(start) / batchSize
				for _, got := range outputs {
					if len(got) != count || !slices.Equal(got, want) {
						t.Fatal("large pool order differs from the reference")
					}
				}
			}
			slices.Sort(elapsed[:])
			median := elapsed[len(elapsed)/2]
			t.Logf("%d candidates over %d lanes: reference %v, per-call batch median %v, min %v, max %v",
				count, len(tc.lanes), referenceElapsed, median, elapsed[0], elapsed[len(elapsed)-1])
			// The order check above always runs. The wall-clock limit depends on
			// the machine and its load, so it fails only where it is asked for
			// (AC2_PERF_GATE=1 on a quiet machine); otherwise it is reported.
			if median >= 20*time.Millisecond {
				if os.Getenv("AC2_PERF_GATE") == "1" {
					t.Fatalf("median %v exceeds the 20 ms limit", median)
				}
				t.Logf("median %v exceeds the 20 ms limit (not enforced without AC2_PERF_GATE=1)", median)
			}
		})
	}
}

// referenceSkipAheadLaneOrder is the unoptimized e2dadc1 implementation.
func referenceSkipAheadLaneOrder(order []candidate, first, byLane map[int][]candidate, taken map[string]bool,
	why map[string]string, current map[string]bool, sim map[string]float64, avg float64, baseCount int, active bool) []candidate {
	const relevanceBand = 0.025
	start := len(order)
	order = appendGeneralRounds(order, first)
	for _, c := range order[start:] {
		taken[c.id] = true
	}
	sceneProtected := func(c candidate, l int) bool {
		return (l == laneOpen && current[c.id]) || why[c.id] == WhyHere
	}
	meetsBaseline := func(s float64) bool { return baseCount == 0 || s >= avg }
	skipAhead := SkipStalledLaneHead
	next := map[int]int{}
	waiting := func(l int) []candidate {
		cs := byLane[l][next[l]:]
		if !skipAhead && len(cs) > 0 {
			return cs[:1]
		}
		return cs
	}
	protectedCount := map[int]int{}
	for more := true; more; {
		more = false
		for _, l := range generalRound {
			// Recompute the strongest waiting similarity for every slot.
			var bestSim float64
			hasBest := false
			for lane, cs := range byLane {
				// Keep the cursor on the earliest untaken record for protection and the tail.
				i := next[lane]
				for i < len(cs) && taken[cs[i].id] {
					i++
				}
				next[lane] = i
				if skipAhead && lane == l {
					continue
				}
				for _, c := range waiting(lane) {
					s, measured := sim[c.id]
					if skipAhead && (taken[c.id] || !measured || !meetsBaseline(s)) {
						continue
					}
					if !hasBest || s > bestSim {
						bestSim, hasBest = s, true
					}
				}
			}
			cs := waiting(l)
			if len(cs) == 0 {
				continue
			}
			head := cs[0]
			if active && sceneProtected(head, l) && protectedCount[l] < 2 {
				order = append(order, head)
				taken[head.id] = true
				protectedCount[l]++
				more = true
				continue
			}
			pick, pickSim, found := candidate{}, 0.0, false
			for _, c := range cs {
				s, measured := sim[c.id]
				if taken[c.id] || (skipAhead && !measured) {
					continue
				}
				if meetsBaseline(s) && (!hasBest || bestSim-s <= relevanceBand) {
					pick, pickSim, found = c, s, true
					break
				}
			}
			if found && skipAhead && hasBest && pickSim-bestSim <= relevanceBand {
				// A stronger record of this lane that is holding another lane
				// back goes first, so the held lane is not overtaken by this
				// lane's records of its own strength.
				blocker, blockerSim, blocks := candidate{}, 0.0, false
				for _, c := range cs {
					s, measured := sim[c.id]
					if taken[c.id] || !measured || !meetsBaseline(s) {
						continue
					}
					if s-bestSim > relevanceBand && s-pickSim > relevanceBand && (!blocks || s > blockerSim) {
						blocker, blockerSim, blocks = c, s, true
					}
				}
				if blocks {
					pick = blocker
				}
			}
			if found {
				order = append(order, pick)
				taken[pick.id] = true
				more = true
			}
		}
	}
	tail := map[int][]candidate{}
	for l, cs := range byLane {
		for _, c := range cs[next[l]:] {
			if !taken[c.id] {
				tail[l] = append(tail[l], c)
			}
		}
	}
	return appendGeneralRounds(order, tail)
}
