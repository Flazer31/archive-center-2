package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

// The plugin gives up on /memory/inject after 100s. Growth is checked by
// counting evaluated calls; the clock only catches a hang, so it stays loose
// enough for -race and parallel runs.
const hotfix184Budget = 5 * time.Second

// hotfix184CallLimit bounds the calls one traversal evaluates: a stored
// result is evaluated once for the book and at most awarenessScratchVariants
// times in a traversal, a record or name has fewer than 32 stored results,
// and past the overflow budget a call takes a covering result: a stored one,
// or a cover whose rounds evaluate each call at most once (coverFor). Walking
// every route of a 30-level diamond would take about 2^30 calls.
func hotfix184CallLimit(k memory.Known) int {
	return awarenessOverflowBudget + (1+awarenessScratchVariants)*32*(len(k.Memories)+len(k.Names)+len(k.Awareness))
}

// hotfix184Calls runs one query and checks the calls it evaluated.
func hotfix184Calls(t *testing.T, label string, book *AwarenessBook, k memory.Known, query func()) int {
	t.Helper()
	before := book.computed
	query()
	calls := book.computed - before
	if limit := hotfix184CallLimit(k); calls > limit {
		t.Fatalf("%s evaluated %d calls, limit %d", label, calls, limit)
	}
	return calls
}

var hotfix184Placements = []AwarenessPlacement{{}, {Pinned: true}, {OmitBasis: true}, {AlongsideParent: true}}

func hotfix184Hide(target, who string, turn int) memory.KnownAwareness {
	return memory.KnownAwareness{Target: target, Turn: turn, Kind: "hide_from", Knows: memory.Knows{Who: who}}
}

func hotfix184Retired(id, field, ref string, turn int) memory.KnownAwareness {
	return memory.KnownAwareness{Target: retiredBasisPrefix + id, Kind: retiredSourceKind, Turn: turn, Knows: memory.Knows{Ref: ref, Part: field}}
}

// hotfix184Reference evaluates the graph without memo: every route is walked.
func hotfix184Reference(k memory.Known) *AwarenessBook {
	b := NewAwarenessBook(k)
	b.uncached = true
	return b
}

// hotfix184Line writes down everything the graph decides for one record.
// Rows are compared as first-seen distinct lists: repeats carry nothing.
func hotfix184Line(b *AwarenessBook, id string, placements []AwarenessPlacement) string {
	var out []string
	for _, p := range placements {
		line := b.resolveRecordAwareness(id, p)
		out = append(out, fmt.Sprintf("%+v lane=%t shown=%t beforeWas=%t\n  rows %+v\n  before %+v", p,
			line.secretLane, line.shownSecret, line.secretBeforeWas, uniqueAwareness(line.rows), uniqueAwareness(line.beforeWas)))
	}
	for _, who := range []string{"N1", "N2", "N3"} {
		got := b.PersonKnowsRecord(who, id, AwarenessPlacement{})
		out = append(out, fmt.Sprintf("%s %s secret=%t lane=%t %+v", who, got.Status, got.Secret, got.SecretLane, uniqueAwareness(got.Unresolved)))
	}
	rows, secret := b.formerlyProtection(id)
	out = append(out, fmt.Sprintf("formerly %t %+v", secret, uniqueAwareness(rows)))
	return id + ":\n" + strings.Join(out, "\n")
}

func hotfix184Sweep(b *AwarenessBook, ids []string, placements []AwarenessPlacement) map[string]string {
	got := make(map[string]string, len(ids))
	for _, id := range ids {
		got[id] = hotfix184Line(b, id, placements)
	}
	return got
}

func hotfix184Same(t *testing.T, label string, got, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d records, want %d", label, len(got), len(want))
	}
	for id, w := range want {
		if got[id] != w {
			t.Fatalf("%s: %s differs\n got: %s\nwant: %s", label, id, got[id], w)
		}
	}
}

func hotfix184Reversed[T any](xs []T) []T {
	rev := slices.Clone(xs)
	slices.Reverse(rev)
	return rev
}

func TestHotfix184WasIDsByRecord(t *testing.T) {
	m := &memory.KnownMemory{ID: "M11", Memory: memory.Memory{Kind: "event", Was: memory.Refs{"M10.1", "M10.2", "M10"},
		Effects: []memory.Effect{{Was: memory.Refs{"M9", "M10.3"}}, {Was: memory.Refs{"M9.2"}}}}}
	if got := memoryWasIDs(m); !slices.Equal(got, []string{"M10", "M9"}) {
		t.Fatalf("was ids %v", got)
	}
}

// hotfix184Chain: M1 is secret; each later event has three effects that
// replace the three effects of the event before it.
func hotfix184Chain(n int) memory.Known {
	k := memory.Known{
		Names: hotfixPeople(),
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "plan", Body: "Alice plans to leave town."}},
		},
		Awareness: []memory.KnownAwareness{hotfix184Hide("M1", "N2", 1)},
	}
	for i := 2; i <= n; i++ {
		var effects []memory.Effect
		for j := 1; j <= 3; j++ {
			effects = append(effects, memory.Effect{About: "N1", Slot: fmt.Sprintf("plan/%d", j), Value: fmt.Sprintf("step %d", i),
				Was: memory.Refs{fmt.Sprintf("M%d.%d", i-1, j)}})
		}
		k.Memories = append(k.Memories, memory.KnownMemory{ID: fmt.Sprintf("M%d", i), Turn: i, Job: int64(i), Memory: memory.Memory{
			Kind: "event", Body: fmt.Sprintf("Alice revises the plan, step %d.", i), Effects: effects,
		}})
	}
	return k
}

func TestHotfix184MultiEffectWasChain(t *testing.T) {
	const n = 30
	k := hotfix184Chain(n)
	book := NewAwarenessBook(k)
	start := time.Now()
	got := book.PersonKnowsRecord("N2", "M30", AwarenessPlacement{})
	elapsed := time.Since(start)
	t.Logf("30-turn chain in %v, %d evaluated calls", elapsed, book.computed)
	if elapsed > hotfix184Budget {
		t.Fatalf("30-turn chain took %v", elapsed)
	}
	if book.computed > 4*n {
		t.Fatalf("visited %d calls for %d records", book.computed, n)
	}
	if got.Status != HiddenOrUnaware || !got.SecretLane || !slices.Contains(got.Unresolved, hotfix184Hide("M30", "N2", 1)) {
		t.Fatalf("turn 1 boundary did not reach M30: %+v", got)
	}
	ids := []string{"M30", "M29", "M15", "M2", "M1"}
	hotfix184Same(t, "chain", hotfix184Sweep(book, ids, hotfix184Placements), hotfix184Sweep(hotfix184Reference(k), ids, hotfix184Placements))

	// Every effect of a replaced record carries its own audience forward.
	k.Awareness = append(k.Awareness, hotfix184Hide("M15.3", "N3", 15))
	got = NewAwarenessBook(k).PersonKnowsRecord("N3", "M30", AwarenessPlacement{})
	if got.Status != HiddenOrUnaware || !slices.Contains(got.Unresolved, hotfix184Hide("M30", "N3", 15)) {
		t.Fatalf("effect boundary did not reach M30: %+v", got)
	}
}

// hotfix184Diamond: layer i holds A (fact), B (event), O (obligation) and S
// (its sibling). A replaces A-1 and is based on B-1.1 and A-1; B is about A-1,
// at B-1, and an effect of B replaces A-1; O and S are at B, S is based on A-1.
func hotfix184Diamond(depth int) memory.Known {
	id := func(layer, slot int) string { return fmt.Sprintf("M%d", 10*layer+slot) }
	k := memory.Known{
		Names: hotfixPeople(),
		Memories: []memory.KnownMemory{
			{ID: id(0, 1), Turn: 1, Job: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "plan", Body: "Alice keeps the ledger."}},
			{ID: id(0, 2), Turn: 1, Job: 1, Memory: memory.Memory{Kind: "event", Body: "Alice hides the ledger.",
				Effects: []memory.Effect{{About: "N1", Slot: "place", Value: "cellar"}}}},
		},
		Awareness: []memory.KnownAwareness{hotfix184Hide(id(0, 1), "N2", 1), hotfix184Hide(id(0, 2)+".1", "N3", 1)},
	}
	for i := 1; i <= depth; i++ {
		turn, job := i+1, int64(i+1)
		a, b := id(i-1, 1), id(i-1, 2)
		k.Memories = append(k.Memories,
			memory.KnownMemory{ID: id(i, 1), Turn: turn, Job: job, Memory: memory.Memory{
				Kind: "fact", About: "N1", Slot: "plan", Body: fmt.Sprintf("Alice moves the ledger, step %d.", i),
				Was: memory.Refs{a}, Basis: &memory.Basis{Ref: b + ".1", From: a},
			}},
			memory.KnownMemory{ID: id(i, 2), Turn: turn, Job: job, Memory: memory.Memory{
				Kind: "event", About: a, At: b, Body: fmt.Sprintf("Alice carries the ledger away, step %d.", i),
				Effects: []memory.Effect{{About: "N1", Slot: "place", Value: fmt.Sprintf("room %d", i), Was: memory.Refs{a}}},
			}},
			memory.KnownMemory{ID: id(i, 3), Turn: turn, Job: job, Memory: memory.Memory{
				Kind: "fact", Mode: "의무", About: "N1", To: memory.Who{"N3"}, At: id(i, 2),
				Body: fmt.Sprintf("Alice must return the ledger by step %d.", i),
			}},
			memory.KnownMemory{ID: id(i, 4), Turn: turn, Job: job, Memory: memory.Memory{
				Kind: "fact", About: "N1", At: id(i, 2), Body: fmt.Sprintf("Alice wrote down the ledger's place, step %d.", i),
				Basis: &memory.Basis{Ref: a},
			}},
		)
		k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: id(i, 4), Turn: turn, Kind: "knows", Knows: memory.Knows{Who: "N1"}})
	}
	return k
}

func hotfix184Layers(layers ...int) []string {
	var ids []string
	for _, layer := range layers {
		for slot := 1; slot <= 4; slot++ {
			if layer > 0 || slot <= 2 {
				ids = append(ids, fmt.Sprintf("M%d", 10*layer+slot))
			}
		}
	}
	return ids
}

func TestHotfix184MixedDiamond(t *testing.T) {
	// A shallow diamond is small enough to walk every route: the memoized
	// graph gives exactly what the full walk gives.
	small := hotfix184Diamond(2)
	ids := hotfix184Layers(2, 1, 0)
	want := hotfix184Sweep(hotfix184Reference(small), ids, hotfix184Placements)
	hotfix184Same(t, "depth 2", hotfix184Sweep(NewAwarenessBook(small), ids, hotfix184Placements), want)
	hotfix184Same(t, "depth 2 reversed", hotfix184Sweep(NewAwarenessBook(small), hotfix184Reversed(ids), hotfix184Placements), want)

	k := hotfix184Diamond(30)
	book := NewAwarenessBook(k)
	start := time.Now()
	var got RecordAwareness
	calls := hotfix184Calls(t, "30-level diamond", book, k, func() { got = book.PersonKnowsRecord("N2", "M301", AwarenessPlacement{}) })
	elapsed := time.Since(start)
	t.Logf("30-level diamond in %v, %d evaluated calls", elapsed, calls)
	if elapsed > hotfix184Budget {
		t.Fatalf("30-level diamond took %v", elapsed)
	}
	if got.Status != HiddenOrUnaware || !got.SecretLane || !slices.Contains(got.Unresolved, hotfix184Hide("M301", "N2", 1)) {
		t.Fatalf("turn 1 boundary did not reach the top: %+v", got)
	}
	ids = hotfix184Layers(30, 29, 15, 1, 0)
	cold := hotfix184Sweep(book, ids, hotfix184Placements[:1])
	hotfix184Same(t, "warm", hotfix184Sweep(book, ids, hotfix184Placements[:1]), cold)
	hotfix184Same(t, "reversed", hotfix184Sweep(NewAwarenessBook(k), hotfix184Reversed(ids), hotfix184Placements[:1]), cold)
	start = time.Now()
	hotfix184Same(t, "bottom first", hotfix184Sweep(NewAwarenessBook(k), slices.Concat(hotfix184Layers(0, 1), ids), hotfix184Placements[:1]), cold)
	t.Logf("sweep of %d records in %v", len(ids)+6, time.Since(start))
}

// hotfix184Cycle: A (M1) replaces B1 and is based on B2; B1 is based on C;
// B2 is at C and replaces it; C is based on and at A.
func hotfix184Cycle() memory.Known {
	return memory.Known{
		Names: hotfixPeople(),
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 5, Job: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "plan", Body: "Alice settles the plan.",
				Was: memory.Refs{"M21"}, Basis: &memory.Basis{Ref: "M22"}}},
			{ID: "M21", Turn: 4, Job: 2, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "plan", Body: "Alice drafts the plan.",
				Basis: &memory.Basis{Ref: "M3"}}},
			{ID: "M22", Turn: 4, Job: 3, Memory: memory.Memory{Kind: "event", At: "M3", Body: "Alice burns the draft.",
				Effects: []memory.Effect{{About: "N1", Slot: "plan", Value: "burned", Was: memory.Refs{"M3"}}}}},
			{ID: "M3", Turn: 3, Job: 4, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "rumor", At: "M1", Body: "Alice heard of the plan.",
				Basis: &memory.Basis{Ref: "M1"}}},
		},
		Awareness: []memory.KnownAwareness{hotfix184Hide("M3", "N2", 3), hotfix184Hide("M1", "N3", 5)},
	}
}

func TestHotfix184CyclicDiamond(t *testing.T) {
	k := hotfix184Cycle()
	ids := []string{"M1", "M21", "M22", "M3"}
	want := hotfix184Sweep(hotfix184Reference(k), ids, hotfix184Placements)
	start := time.Now()
	hotfix184Same(t, "cycle", hotfix184Sweep(NewAwarenessBook(k), ids, hotfix184Placements), want)
	if elapsed := time.Since(start); elapsed > hotfix184Budget {
		t.Fatalf("cycle took %v", elapsed)
	}
	for _, id := range ids {
		book := NewAwarenessBook(k)
		hotfix184Calls(t, "cycle "+id, book, k, func() { book.PersonKnowsRecord("N2", id, AwarenessPlacement{}) })
	}
	hotfix184Same(t, "cycle reversed", hotfix184Sweep(NewAwarenessBook(k), hotfix184Reversed(ids), hotfix184Placements), want)

	// C inside A's walk cannot return to A; looked up on its own it does.
	// The first result must not be reused for the second.
	book, ref := NewAwarenessBook(k), hotfix184Reference(k)
	_ = book.PersonKnowsRecord("N2", "M1", AwarenessPlacement{})
	rows, secret := book.basisSource("M3", 10, awarenessPath{})
	wantRows, wantSecret := ref.basisSource("M3", 10, awarenessPath{})
	if secret != wantSecret || !slices.Equal(uniqueAwareness(rows), uniqueAwareness(wantRows)) {
		t.Fatalf("C after A: secret=%t rows=%+v, want secret=%t rows=%+v", secret, rows, wantSecret, wantRows)
	}
	if !slices.Contains(rows, hotfix184Hide("M1", "N3", 5)) {
		t.Fatalf("C looked up alone lost A's boundary: %+v", rows)
	}
	hotfix184Same(t, "C after A", hotfix184Sweep(book, []string{"M3"}, hotfix184Placements), map[string]string{"M3": want["M3"]})
}

// Results are keyed by everything they read: the replacing record, the effect
// an at reference names, and a retired record's turn cutoff.
func TestHotfix184KeyDistinctions(t *testing.T) {
	replaced := memory.Known{
		Names: append(hotfixPeople(), memory.KnownName{ID: "N4", Name: "Brass Key", Type: "object"}),
		Memories: []memory.KnownMemory{
			{ID: "M1", Job: 7, Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N4", Body: "A hidden compartment holds the map."}},
			{ID: "M2", Job: 7, Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: memory.StateSlot, Body: "Alice waits at the docks."}},
			{ID: "M3", Job: 8, Turn: 2, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: memory.StateSlot, Body: "Alice still carries the Brass Key.", Was: memory.Refs{"M2"}}},
			{ID: "M4", Job: 8, Turn: 2, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: memory.StateSlot, Body: "Alice carries nothing.", Was: memory.Refs{"M2"}}},
		},
		Awareness: []memory.KnownAwareness{hotfix184Hide("M1", "N2", 1)},
	}
	links := memory.Known{
		Names: hotfixPeople(),
		Memories: []memory.KnownMemory{
			{ID: "M10", Job: 10, Turn: 3, Memory: memory.Memory{Kind: "event", Body: "The vault opens.",
				Effects: []memory.Effect{{About: "N1", Slot: "key", Value: "copper"}, {About: "N1", Slot: "code", Value: "1234"}}}},
			{ID: "M11", Job: 11, Turn: 20, Memory: memory.Memory{Kind: "view", Owner: "N1", About: "N1", Body: "Alice remembers the key.", Basis: &memory.Basis{Ref: "M90"}}},
			{ID: "M12", Job: 12, Turn: 20, Memory: memory.Memory{Kind: "view", Owner: "N1", About: "N1", Body: "Alice remembers the code.", Basis: &memory.Basis{Ref: "M91"}}},
			{ID: "M20", Job: 20, Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "debt", Body: "Alice owes the guild."}},
			{ID: "M13", Job: 13, Turn: 4, Memory: memory.Memory{Kind: "view", Owner: "N3", About: "N1", Body: "Carol doubts Alice.", Basis: &memory.Basis{Ref: "M92"}}},
			{ID: "M14", Job: 14, Turn: 10, Memory: memory.Memory{Kind: "view", Owner: "N3", About: "N1", Body: "Carol trusts Alice.", Basis: &memory.Basis{Ref: "M92"}}},
			{ID: "M15", Job: 15, Turn: 4, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "debt", Body: "Alice repaid part.", Was: memory.Refs{"M92"}}},
			{ID: "M16", Job: 16, Turn: 10, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "debt", Body: "Alice repaid it all.", Was: memory.Refs{"M92"}}},
		},
		Awareness: []memory.KnownAwareness{
			hotfix184Hide("M10.1", "N2", 3), hotfix184Hide("M10.2", "N3", 3), hotfix184Hide("M20", "N2", 1),
			// M90..M92 are retired: at M10.1, at M10.2, and based on M20, from turn 5.
			hotfix184Retired("M90", "at", "M10.1", 5), hotfix184Retired("M91", "at", "M10.2", 5), hotfix184Retired("M92", "ref", "M20", 5),
		},
	}
	type expect struct {
		who, id string
		hidden  bool
	}
	for _, tc := range []struct {
		name string
		k    memory.Known
		want []expect
	}{
		{"replacing record", replaced, []expect{{"N2", "M3", true}, {"N2", "M4", false}}},
		{"effect at", links, []expect{{"N2", "M11", true}, {"N3", "M11", false}, {"N3", "M12", true}, {"N2", "M12", false}}},
		{"retired cutoff", links, []expect{{"N2", "M13", false}, {"N2", "M14", true}, {"N2", "M15", false}, {"N2", "M16", true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, order := range [][]expect{tc.want, slices.Concat(hotfix184Reversed(tc.want), tc.want)} {
				book := NewAwarenessBook(tc.k)
				for _, e := range order {
					got := book.PersonKnowsRecord(e.who, e.id, AwarenessPlacement{})
					if (got.Status == HiddenOrUnaware) != e.hidden {
						t.Fatalf("%s for %s: hidden=%t, got %+v", e.id, e.who, e.hidden, got)
					}
				}
			}
			var ids []string
			for _, e := range tc.want {
				if !slices.Contains(ids, e.id) {
					ids = append(ids, e.id)
				}
			}
			want := hotfix184Sweep(hotfix184Reference(tc.k), ids, hotfix184Placements)
			hotfix184Same(t, tc.name, hotfix184Sweep(NewAwarenessBook(tc.k), ids, hotfix184Placements), want)
			hotfix184Same(t, tc.name+" reversed", hotfix184Sweep(NewAwarenessBook(tc.k), hotfix184Reversed(ids), hotfix184Placements), want)
		})
	}
}

// hotfix184Ladder: D0..Dn and T; D(k-1) is based on L(k) (ref) and R(k) (from),
// both based on D(k); Dn is based on T. Every L(k) is at T and carries its own
// boundary, so T's below and child edges lead back into the ladder.
func hotfix184Ladder(n int) memory.Known {
	k := memory.Known{Names: hotfixPeople()}
	d := func(i int) string { return fmt.Sprintf("M%d", 1000+i) }
	l := func(i int) string { return fmt.Sprintf("M%d", 2000+i) }
	r := func(i int) string { return fmt.Sprintf("M%d", 3000+i) }
	const term = "M9"
	k.Memories = append(k.Memories, memory.KnownMemory{ID: term, Turn: 1, Job: 1, Memory: memory.Memory{Kind: "event", Body: "The ledger burns."}})
	k.Awareness = append(k.Awareness, hotfix184Hide(term, "N3", 1))
	for i := 0; i <= n; i++ {
		m := memory.KnownMemory{ID: d(i), Turn: 2 + i, Job: int64(2 + i), Memory: memory.Memory{Kind: "fact", About: "N1", Slot: fmt.Sprintf("d%d", i),
			Body: fmt.Sprintf("Alice copies the ledger, copy %d.", i)}}
		if i < n {
			m.Basis = &memory.Basis{Ref: l(i + 1), From: r(i + 1)}
		} else {
			m.Basis = &memory.Basis{Ref: term}
		}
		k.Memories = append(k.Memories, m)
		if i == 0 {
			continue
		}
		k.Memories = append(k.Memories,
			memory.KnownMemory{ID: l(i), Turn: 2 + i, Job: int64(100 + i), Memory: memory.Memory{Kind: "fact", About: "N1", Slot: fmt.Sprintf("l%d", i), At: term,
				Body: fmt.Sprintf("Alice reads copy %d.", i), Basis: &memory.Basis{Ref: d(i)}}},
			memory.KnownMemory{ID: r(i), Turn: 2 + i, Job: int64(200 + i), Memory: memory.Memory{Kind: "fact", About: "N1", Slot: fmt.Sprintf("r%d", i),
				Body: fmt.Sprintf("Alice files copy %d.", i), Basis: &memory.Basis{Ref: d(i)}}},
		)
		k.Awareness = append(k.Awareness, hotfix184Hide(l(i), "N2", 2+i))
	}
	return k
}

func TestHotfix184CyclicLadder(t *testing.T) {
	// A shallow ladder is small enough to walk every route.
	small := hotfix184Ladder(4)
	var ids []string
	for _, m := range small.Memories {
		ids = append(ids, m.ID)
	}
	want := hotfix184Sweep(hotfix184Reference(small), ids, hotfix184Placements)
	hotfix184Same(t, "depth 4", hotfix184Sweep(NewAwarenessBook(small), ids, hotfix184Placements), want)
	hotfix184Same(t, "depth 4 reversed", hotfix184Sweep(NewAwarenessBook(small), hotfix184Reversed(ids), hotfix184Placements), want)
	hotfix184Same(t, "depth 4 terminal", hotfix184Sweep(NewAwarenessBook(small), []string{"M9"}, hotfix184Placements), map[string]string{"M9": want["M9"]})

	// 2^30 routes reach T, each holding a different set of L records.
	const n = 30
	hotfix184LadderRun(t, "ladder", hotfix184Ladder(n), n, []string{"M1000", "M9", "M2001"})
}

// hotfix184LadderRun queries a deep ladder on two fresh books: each query
// stays within the call limit and the clock, keeps every L and T boundary,
// and evaluates the same number of calls on both books.
func hotfix184LadderRun(t *testing.T, label string, k memory.Known, n int, queries []string) {
	t.Helper()
	run := func() []int {
		book := NewAwarenessBook(k)
		var counts []int
		for _, id := range queries {
			start := time.Now()
			var got RecordAwareness
			calls := hotfix184Calls(t, label+" "+id, book, k, func() { got = book.PersonKnowsRecord("N2", id, AwarenessPlacement{}) })
			elapsed := time.Since(start)
			t.Logf("%d-level %s from %s in %v, %d evaluated calls", n, label, id, elapsed, calls)
			if elapsed > hotfix184Budget {
				t.Fatalf("%d-level %s from %s took %v", n, label, id, elapsed)
			}
			if got.Status != HiddenOrUnaware || !got.SecretLane {
				t.Fatalf("%s from %s: %+v", label, id, got)
			}
			for i := 1; i <= n; i++ {
				if a := hotfix184Hide(fmt.Sprintf("M%d", 2000+i), "N2", 2+i); !slices.Contains(got.Unresolved, a) {
					t.Fatalf("%s from %s lost %+v", label, id, a)
				}
			}
			if a := hotfix184Hide("M9", "N3", 1); !slices.Contains(got.Unresolved, a) {
				t.Fatalf("%s from %s lost %+v", label, id, a)
			}
			counts = append(counts, calls)
		}
		hotfix184NoCoveredOnBook(t, label, book)
		return counts
	}
	if first, second := run(), run(); !slices.Equal(first, second) {
		t.Fatalf("%s: evaluated calls differ between books: %v, %v", label, first, second)
	}
}

// hotfix184NoCoveredOnBook checks that no covering result reached the book.
func hotfix184NoCoveredOnBook(t *testing.T, label string, book *AwarenessBook) {
	t.Helper()
	for key, m := range book.memo {
		if m.covered {
			t.Fatalf("%s: covered result stored on the book for %+v", label, key)
		}
	}
}

// hotfix184DoubleAtLadder is hotfix184Ladder with every R(k) at T as well:
// T's child edges then lead into both sides of every rung.
func hotfix184DoubleAtLadder(n int) memory.Known {
	k := hotfix184Ladder(n)
	for i := range k.Memories {
		if id := k.Memories[i].ID; len(id) == 5 && strings.HasPrefix(id, "M3") {
			k.Memories[i].At = "M9"
		}
	}
	return k
}

func TestHotfix184DoubleAtCyclicLadder(t *testing.T) {
	small := hotfix184DoubleAtLadder(4)
	var ids []string
	for _, m := range small.Memories {
		ids = append(ids, m.ID)
	}
	want := hotfix184Sweep(hotfix184Reference(small), ids, hotfix184Placements)
	hotfix184Same(t, "depth 4", hotfix184Sweep(NewAwarenessBook(small), ids, hotfix184Placements), want)
	hotfix184Same(t, "depth 4 reversed", hotfix184Sweep(NewAwarenessBook(small), hotfix184Reversed(ids), hotfix184Placements), want)
	hotfix184Same(t, "depth 4 terminal", hotfix184Sweep(NewAwarenessBook(small), []string{"M9"}, hotfix184Placements), map[string]string{"M9": want["M9"]})

	const n = 30
	hotfix184LadderRun(t, "double-at ladder", hotfix184DoubleAtLadder(n), n, []string{"M1000", "M9", "M2001", "M3001"})
}

// hotfix184Clique: n facts, each based on all the others (from) and hidden
// from Bob or Carol. With obligation set, each is also an obligation at one
// event that all its peers hold, known to Alice, so each obligation reaches
// every peer as a sibling as well.
func hotfix184Clique(n int, obligation bool) memory.Known {
	k := memory.Known{Names: hotfixPeople()}
	id := func(i int) string { return fmt.Sprintf("M%d", i) }
	if obligation {
		k.Memories = append(k.Memories, memory.KnownMemory{ID: "M100", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "event", Body: "The guild meets."}})
	}
	for i := 1; i <= n; i++ {
		var from []string
		for j := 1; j <= n; j++ {
			if j != i {
				from = append(from, id(j))
			}
		}
		m := memory.KnownMemory{ID: id(i), Turn: 1 + i, Job: int64(1 + i), Memory: memory.Memory{Kind: "fact", About: "N1", Slot: fmt.Sprintf("c%d", i),
			Body: fmt.Sprintf("Alice keeps secret %d.", i), Basis: &memory.Basis{From: strings.Join(from, ", ")}}}
		if obligation {
			m.Mode, m.To, m.At = "의무", memory.Who{"N3"}, "M100"
			k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: id(i), Turn: 1 + i, Kind: "knows", Knows: memory.Knows{Who: "N1"}})
		}
		k.Memories = append(k.Memories, m)
		who := "N2"
		if i%2 == 0 && !obligation {
			who = "N3"
		}
		k.Awareness = append(k.Awareness, hotfix184Hide(id(i), who, 1+i))
	}
	return k
}

func TestHotfix184DenseMutualClique(t *testing.T) {
	for _, tc := range []struct {
		n          int
		obligation bool
	}{{15, false}, {12, true}} {
		label := fmt.Sprintf("%d-clique obligation=%t", tc.n, tc.obligation)
		k := hotfix184Clique(tc.n, tc.obligation)
		run := func() []int {
			book := NewAwarenessBook(k)
			var counts []int
			for _, root := range []string{"M1", "M2", fmt.Sprintf("M%d", tc.n)} {
				start := time.Now()
				var got RecordAwareness
				calls := hotfix184Calls(t, label+" "+root, book, k, func() { got = book.PersonKnowsRecord("N2", root, AwarenessPlacement{}) })
				elapsed := time.Since(start)
				t.Logf("%s from %s in %v, %d evaluated calls", label, root, elapsed, calls)
				if elapsed > hotfix184Budget {
					t.Fatalf("%s from %s took %v", label, root, elapsed)
				}
				var own []memory.KnownAwareness
				for _, a := range k.Awareness {
					if a.Target == root && isAwarenessBoundary(a) {
						own = append(own, a)
					}
				}
				var back []memory.KnownAwareness
				for _, a := range got.Unresolved {
					if a.Target == root {
						back = append(back, a)
					}
				}
				if !slices.Equal(uniqueAwareness(back), own) {
					t.Fatalf("%s from %s: own boundary %+v came back as %+v", label, root, own, back)
				}
				for _, a := range k.Awareness {
					if isAwarenessBoundary(a) && !slices.Contains(got.Unresolved, a) {
						t.Fatalf("%s from %s lost %+v", label, root, a)
					}
				}
				counts = append(counts, calls)
			}
			hotfix184NoCoveredOnBook(t, label, book)
			return counts
		}
		if first, second := run(), run(); !slices.Equal(first, second) {
			t.Fatalf("%s: evaluated calls differ between books: %v, %v", label, first, second)
		}
	}
}

// hotfix184MixedClique: five facts, each replacing the next (a cycle), based
// on all the others, obligations at a hidden event. Alice knows each; Bob
// later learns M3 in full. M60 is outside the cycle and based on the event.
func hotfix184MixedClique() memory.Known {
	k := hotfix184Clique(5, true)
	for i := range k.Memories {
		m := &k.Memories[i]
		if m.Kind == "fact" {
			n := int(m.Job) - 1
			m.Was = memory.Refs{fmt.Sprintf("M%d", n%5+1)}
			m.Slot = memory.StateSlot
		}
	}
	k.Memories = append(k.Memories, memory.KnownMemory{ID: "M60", Turn: 9, Job: 9, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "late",
		Body: "Alice reports the meeting.", Basis: &memory.Basis{Ref: "M100"}}})
	k.Awareness = append(k.Awareness, hotfix184Hide("M100", "N3", 1),
		memory.KnownAwareness{Target: "M3", Turn: 8, Kind: "knows", Knows: memory.Knows{Who: "N2"}})
	return k
}

// hotfix184Unresolved lists the boundaries rows leave unresolved.
func hotfix184Unresolved(b *AwarenessBook, rows []memory.KnownAwareness) []memory.KnownAwareness {
	return b.appendUnresolved(nil, rows)
}

func hotfix184Covers(t *testing.T, label string, got, want []memory.KnownAwareness) {
	t.Helper()
	for _, a := range want {
		if !slices.Contains(got, a) {
			t.Fatalf("%s: covering result dropped %+v\n got: %+v\nwant: %+v", label, a, got, want)
		}
	}
}

// A traversal that covers at once keeps every boundary the full walk finds.
func TestHotfix184CoverFailClosedOracle(t *testing.T) {
	for _, tc := range []struct {
		name string
		k    memory.Known
		root string
	}{
		{"double-at ladder", hotfix184DoubleAtLadder(4), "M1000"},
		{"mixed clique", hotfix184MixedClique(), "M1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := hotfix184Reference(tc.k)
			book := NewAwarenessBook(tc.k)
			book.limits = &awarenessLimits{variants: 1, overflow: 0}

			// The cover does run.
			book.mu.Lock()
			e := book.newEval(awarenessPath{tc.root: true})
			e.basisProtection(book.byID[tc.root], false)
			e.contextInheritance(book.byID[tc.root], e.obligationProtection(book.byID[tc.root]), true)
			covers := len(e.cover)
			book.mu.Unlock()
			if covers == 0 {
				t.Fatalf("no cover evaluated from %s", tc.root)
			}

			var ids []string
			for _, m := range tc.k.Memories {
				ids = append(ids, m.ID)
			}
			for _, order := range [][]string{ids, hotfix184Reversed(ids)} {
				for _, id := range order {
					for _, p := range hotfix184Placements {
						label := fmt.Sprintf("%s %+v", id, p)
						want, got := ref.resolveRecordAwareness(id, p), book.resolveRecordAwareness(id, p)
						hotfix184Covers(t, label+" rows", hotfix184Unresolved(book, got.rows), hotfix184Unresolved(ref, want.rows))
						hotfix184Covers(t, label+" beforeWas", hotfix184Unresolved(book, got.beforeWas), hotfix184Unresolved(ref, want.beforeWas))
						if (want.secretLane && !got.secretLane) || (want.shownSecret && !got.shownSecret) || (want.secretBeforeWas && !got.secretBeforeWas) {
							t.Fatalf("%s: lane %+v, want at least %+v", label, got, want)
						}
					}
					for _, who := range []string{"N1", "N2", "N3"} {
						want, got := ref.PersonKnowsRecord(who, id, AwarenessPlacement{}), book.PersonKnowsRecord(who, id, AwarenessPlacement{})
						hotfix184Covers(t, id+" "+who, got.Unresolved, want.Unresolved)
						if (want.SecretLane && !got.SecretLane) || (want.Secret && !got.Secret) || (want.Status == HiddenOrUnaware && got.Status != HiddenOrUnaware) {
							t.Fatalf("%s for %s: %+v, want at least %+v", id, who, got, want)
						}
					}
					wantRows, wantSecret := ref.formerlyProtection(id)
					gotRows, gotSecret := book.formerlyProtection(id)
					hotfix184Covers(t, id+" formerly", hotfix184Unresolved(book, gotRows), hotfix184Unresolved(ref, wantRows))
					if wantSecret && !gotSecret {
						t.Fatalf("%s formerly lost its secret flag", id)
					}
				}
			}
			hotfix184NoCoveredOnBook(t, tc.name, book)

			// The book kept nothing from a cover: with the usual limits it
			// answers as a fresh book and as the full walk do.
			book.limits = nil
			fresh := hotfix184Sweep(NewAwarenessBook(tc.k), ids, hotfix184Placements)
			hotfix184Same(t, tc.name+" after cover", hotfix184Sweep(book, ids, hotfix184Placements), fresh)
			hotfix184Same(t, tc.name+" fresh", fresh, hotfix184Sweep(ref, ids, hotfix184Placements))
		})
	}
}

// hotfix184LiveChain: each of n state facts replaces the one before; the
// first is hidden from Bob.
func hotfix184LiveChain(n int) memory.Known {
	k := memory.Known{Names: hotfixPeople(), Awareness: []memory.KnownAwareness{hotfix184Hide("M1", "N2", 1)}}
	for i := 1; i <= n; i++ {
		m := memory.KnownMemory{ID: fmt.Sprintf("M%d", i), Turn: i, Job: int64(i), Memory: memory.Memory{
			Kind: "fact", About: "N1", Slot: memory.StateSlot, Body: fmt.Sprintf("Alice waits at stop %d.", i),
		}}
		if i > 1 {
			m.Was = memory.Refs{fmt.Sprintf("M%d", i-1)}
		}
		k.Memories = append(k.Memories, m)
	}
	return k
}

// A replaced record's walk does not depend on the record replacing it, so
// resolving every record of a chain keeps one walk per record.
func TestHotfix184LiveWasChain(t *testing.T) {
	const n = 300
	k := hotfix184LiveChain(n)
	book := NewAwarenessBook(k)
	start := time.Now()
	for i := n; i >= 1; i-- {
		id := fmt.Sprintf("M%d", i)
		got := book.PersonKnowsRecord("N2", id, AwarenessPlacement{})
		if got.Status != HiddenOrUnaware || !slices.Contains(got.Unresolved, hotfix184Hide(id, "N2", 1)) {
			t.Fatalf("turn 1 boundary did not reach %s: %+v", id, got)
		}
	}
	elapsed := time.Since(start)
	walks := 0
	for key := range book.memo {
		if key.kind == memoWas {
			walks++
		}
	}
	t.Logf("%d-turn sweep in %v, %d evaluated calls, %d stored results, %d walks", n, elapsed, book.computed, len(book.memo), walks)
	if elapsed > hotfix184Budget {
		t.Fatalf("%d-turn sweep took %v", n, elapsed)
	}
	// Besides the walks, each turn keeps one cutoff of the name the facts are
	// about. Keying walks by the replacing record would keep about n²/2.
	if walks >= n || len(book.memo) > 4*n || book.computed > 4*n {
		t.Fatalf("%d records kept %d walks and %d results after %d calls", n, walks, len(book.memo), book.computed)
	}
	ids := []string{"M300", "M150", "M2", "M1"}
	hotfix184Same(t, "live chain", hotfix184Sweep(NewAwarenessBook(k), ids, hotfix184Placements), hotfix184Sweep(hotfix184Reference(k), ids, hotfix184Placements))
}
