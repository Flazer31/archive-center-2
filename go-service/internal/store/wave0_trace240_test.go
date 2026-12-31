package store

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

func wave0Delivery(t *testing.T) (Delivery, []string) {
	t.Helper()
	f := &contrastFixture{
		memories: []memory.Memory{
			{Kind: "event", Body: "The gate opened."},
			{Kind: "event", Body: "The  gate opened."},
			{Kind: "event", Body: "A bell rang at the gate."},
			{Kind: "event", Body: "A protected record.", Awareness: memory.Awareness{HideFrom: memory.Who{"Mina"}}},
			{Kind: "event", Body: "Another protected record.", Awareness: memory.Awareness{HideFrom: memory.Who{"Mina"}}},
			{Kind: "event", Body: "The muted record."},
		},
		jobs:    []int64{1, 1, 2, 1, 2, 2},
		holds:   map[int64]string{1: HoldPin, 2: HoldPin, 4: HoldPin, 5: HoldPin, 6: HoldMute},
		vectors: map[int64][]float32{1: {1, 0}, 2: {1, 0}, 3: {1, 1}, 4: {1, 1}, 5: {1, 1}},
	}
	d := bundleDelivery(t, fixtureDB(t, f), ledgerScope(2), DeliveryRequest{
		Input: "What happened at the gate?", Chars: 6000, Secret: 6000,
		Model: "synthetic", Query: []float32{1, 0},
		Body: []string{"body fixture 한글\ncontinuation"},
	})
	return d, f.queries
}

func wave0CheckLineCoverage(t *testing.T, d Delivery) {
	t.Helper()
	i := 0
	for _, block := range []struct{ name, text string }{{"block", d.Block}, {"retained_block", d.RetainedBlock}} {
		for index, line := range strings.Split(block.text, "\n") {
			if line == "" {
				continue
			}
			if i == len(d.LineMap) {
				t.Fatalf("missing mapping for %s line %d", block.name, index)
			}
			entry := d.LineMap[i]
			if entry.Block != block.name || entry.LineIndex != index || entry.Runes != utf8.RuneCountInString(line) {
				t.Fatalf("mapping for %s line %d (%q): %+v", block.name, index, line, entry)
			}
			i++
		}
	}
	if i != len(d.LineMap) {
		t.Fatalf("unmatched mapping: %+v", d.LineMap[i:])
	}
}

func TestWave0LineMapAndConcentration(t *testing.T) {
	d, queries := wave0Delivery(t)
	wave0CheckLineCoverage(t, d)
	if len(queries) != 17 {
		t.Fatalf("Go-only DB.Deliver issued %d statements, baseline 17", len(queries))
	}
	memories := map[string][]string{}
	topRunes := map[string]int{}
	for _, entry := range d.LineMap {
		if entry.Kind != "memory" {
			continue
		}
		if len(entry.MemoryIDs) != 1 {
			t.Fatalf("plain lines must have one memory each: %+v", entry)
		}
		id := entry.MemoryIDs[0]
		secret := id == "M4" || id == "M5"
		wantTurn := 1
		if id == "M5" {
			wantTurn = 2
		}
		lane := "general"
		if secret {
			lane = "secret"
		}
		if entry.Secret != secret || entry.Lane != lane || entry.SourceTurn != wantTurn {
			t.Fatalf("line ownership: %+v", entry)
		}
		memories[entry.Block] = append(memories[entry.Block], id)
		if entry.Block == "block" && entry.SourceTurn == 1 {
			topRunes[entry.Lane] += entry.Runes
		}
	}
	if !slices.Equal(memories["block"], []string{"M5", "M1", "M2", "M4"}) ||
		!slices.Equal(memories["retained_block"], []string{"M5", "M4"}) {
		t.Fatalf("emitted line order and IDs: %v", memories)
	}
	g, s := d.LineStats.General, d.LineStats.Secret
	if g.MemoryLines != 2 || g.DistinctTurns != 1 || g.TopTurn != 1 || g.TopTurnLines != 2 ||
		g.TopTurnSharePct != 100 || g.TopTurnRunes != topRunes["general"] || g.SameSourceDuplicateRecords != 2 ||
		g.MetaLines != 4 || g.RepeatedDeliveredIDs != 0 {
		t.Fatalf("general stats: %+v", g)
	}
	if s.MemoryLines != 2 || s.DistinctTurns != 2 || s.TopTurn != 1 || s.TopTurnLines != 1 ||
		s.TopTurnSharePct != 50 || s.TopTurnRunes != topRunes["secret"] || s.RepeatedDeliveredIDs != 0 {
		t.Fatalf("secret stats: %+v", s)
	}
	want := DeliveryOutcomeBreakdown{ScopedMemories: 6, Muted: 1, EnteredCandidates: 5, DeliveredGeneral: 2, DeliveredSecret: 2, DroppedContrast: 1}
	if d.OutcomeBreakdown == nil || *d.OutcomeBreakdown != want {
		t.Fatalf("outcomes: %+v, want %+v", d.OutcomeBreakdown, want)
	}
	raw, err := json.Marshal(DeliverySummary{LineMap: d.LineMap, OutcomeBreakdown: d.OutcomeBreakdown, LineStats: d.LineStats})
	if err != nil || strings.Contains(string(raw), "protected record") || strings.Contains(string(raw), "Mina") {
		t.Fatalf("trace metadata contains text: %s (%v)", raw, err)
	}
}

func TestWave0GroupedLineProvenance(t *testing.T) {
	date := "2028-03-08"
	label := boundaryLabel{boundaryKey: boundaryKey{targets: "M3", header: "hide from: Someone"}, suffix: " | hide from: Someone", compact: "hide from: Someone"}
	known := []memory.KnownMemory{
		{ID: "M1", Turn: 1}, {ID: "M2", Turn: 2},
		{ID: "M3", Turn: 3}, {ID: "M4", Turn: 3, Memory: memory.Memory{Basis: &memory.Basis{Ref: "M3"}}},
		{ID: "M5", Turn: 3},
	}
	lines := []string{
		deliveryDatePrefix(1, date) + "first\ncontinuation",
		deliveryDatePrefix(2, date) + "second",
		"- (T3) protected" + label.suffix,
		"- (T3) protected" + label.suffix,
		"- (T3) protected" + label.suffix,
	}
	rendered := make([]renderedRecord, len(known))
	byID := map[string]*memory.KnownMemory{}
	for i := range known {
		rendered[i].memory = &known[i]
		byID[known[i].ID] = &known[i]
	}
	rendered[3].basis = "based on B1"
	labels := []boundaryLabel{{}, {}, label, label, label}
	dated := []datedLine{{date, 1}, {date, 2}, {}, {}, {}}
	order := []int{1, 2, 4, 3, 0}
	secret := []int{2, 4, 3}
	sent := dateGroupedLines(lines, labels, order, dated)
	retained := dateGroupedLines(lines, labels, secret, dated)
	d := Delivery{Lines: lines, Block: deliveryBlock(sent), RetainedBlock: deliveryBlock(retained), SecretIDs: map[string]bool{"M3": true, "M4": true, "M5": true}}
	d.observeDeliveryLines("", nil, sent, retained, labels, order, secret, dated, nil, rendered, byID)
	d.observeDeliveryOutcomes(DeliveryOutcomeBreakdown{}, [2]int{})
	wave0CheckLineCoverage(t, d)
	got := d.LineMap[:9]
	want := [][]string{nil, {"M1", "M2"}, {"M1"}, {"M1"}, {"M2"}, {"M3", "M5", "M4"}, {"M3"}, {"M5"}, {"M4", "M3"}}
	for i := range want {
		if !slices.Equal(got[i].MemoryIDs, want[i]) {
			t.Fatalf("line %d: got %+v, want IDs %v\n%s", i, got[i], want[i], d.Block)
		}
	}
	if d.LineStats.General.RepeatedDeliveredIDs != 1 || d.LineStats.Secret.RepeatedDeliveredIDs != 1 ||
		d.LineStats.General.DistinctTurns != 2 || d.LineStats.Secret.DistinctTurns != 1 ||
		d.LineStats.Secret.TopTurnSharePct != 100 {
		t.Fatalf("multiline and basis stats: general %+v, secret %+v", d.LineStats.General, d.LineStats.Secret)
	}
}

func TestWave0LedgerProvenance(t *testing.T) {
	for _, secret := range []bool{false, true} {
		t.Run(fmt.Sprintf("secret=%t", secret), func(t *testing.T) {
			mems := []memory.Memory{
				{Kind: "event", Scene: "S1", Body: "계약서를 썼다", Effects: []memory.Effect{{About: "N1", Slot: "고료", Value: "420만 원"}}},
				{Kind: "event", Scene: "S1", Body: strings.Repeat("긴 협상이 이어졌다. ", 40), Effects: []memory.Effect{
					{About: "N1", Slot: "고료", Value: "380만 원", Delta: "-40만 원", Was: memory.Refs{"M1.1"}},
				}},
			}
			if secret {
				mems[0].HideFrom, mems[1].HideFrom = memory.Who{"N1"}, memory.Who{"N1"}
			}
			req := syntheticRequest()
			req.Query, req.Chars, req.Secret = nil, 400, 400
			req.Input += " 고료"
			db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2}})
			d := bundleDelivery(t, db, ledgerScope(2), req)
			wave0CheckLineCoverage(t, d)
			var blocks []string
			for _, entry := range d.LineMap {
				if entry.Kind != "ledger" {
					continue
				}
				blocks = append(blocks, entry.Block)
				if entry.Secret != secret || entry.SourceTurn != 0 || !slices.Equal(entry.MemoryIDs, []string{"M2", "M1"}) {
					t.Fatalf("ledger provenance: %+v", entry)
				}
			}
			want := []string{"block"}
			if secret {
				want = append(want, "retained_block")
			}
			if !slices.Equal(blocks, want) || d.OutcomeBreakdown.DroppedCeiling != 1 {
				t.Fatalf("ledger blocks %v, want %v, outcomes %+v", blocks, want, d.OutcomeBreakdown)
			}
		})
	}
}

func TestWave0SceneGap(t *testing.T) {
	p := indexedScope{jobs: []int64{1}, turn: map[int64]int{1: 1}}
	pub := memory.KnownMemory{ID: "M1", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "event", Scene: "S1", Q: "market"}}
	priv := memory.KnownMemory{ID: "M2", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "event", Scene: "S2", Q: "cellar"}}
	k := memory.Known{Memories: []memory.KnownMemory{pub, priv}, Awareness: []memory.KnownAwareness{hiddenFrom(priv.ID, "Visitor", 1)}}
	market := indexedSceneMark{id: 1, job: 1, ref: "S1", change: "open", quote: "market"}
	cellar := indexedSceneMark{id: 2, job: 1, ref: "S2", change: "open", quote: "cellar"}
	mismatch := cellar
	mismatch.quote = market.quote // same job and turn, but the quote belongs to S1
	for _, tc := range []struct {
		name, reason                      string
		marks                             []indexedSceneMark
		refs                              []sceneMemoryRef
		known                             memory.Known
		segments, secret, quotes, missing int
	}{
		{"missing mark", "no_scene_marks", nil, []sceneMemoryRef{{1, 1, "S1"}}, k, 0, 0, 0, 0},
		{"missing scene id", "missing_memory_scene_id", []indexedSceneMark{market}, []sceneMemoryRef{{1, 1, "S01"}}, memory.Known{}, 0, 0, 0, 1},
		{"mismatched quote", "quote_mismatch", []indexedSceneMark{market, mismatch}, []sceneMemoryRef{{1, 1, "S1"}, {2, 1, "S2"}}, k, 1, 0, 1, 0},
		{"separate scenes on one turn", "some_secret_only", []indexedSceneMark{market, cellar}, []sceneMemoryRef{{1, 1, "S1"}, {2, 1, "S2"}}, k, 2, 1, 0, 0},
		{"secret only", "secret_only", []indexedSceneMark{cellar}, []sceneMemoryRef{{2, 1, "S2"}}, memory.Known{Memories: []memory.KnownMemory{priv}, Awareness: k.Awareness}, 1, 1, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := sceneGap(p, map[int64][]indexedSceneMark{1: tc.marks}, tc.refs, tc.known)
			if got.UnobservedReason != tc.reason || got.MarksCount != len(tc.marks) ||
				got.SegmentsCount != tc.segments || got.QuoteMismatchCount != tc.quotes ||
				got.SecretOnlyScenes != tc.secret || got.MemoriesMissingScene != tc.missing {
				t.Fatalf("scene diagnosis: %+v", got)
			}
			if tc.quotes > 0 && !slices.Equal(got.UnmarkedSceneMemoryIDs, []string{priv.ID}) {
				t.Fatalf("same-turn quote attributed to the wrong scene: %+v", got)
			}
		})
	}
}

func TestWave0SceneGapSampleIDs(t *testing.T) {
	const missing, unmarked = 45, 40
	var refs []sceneMemoryRef
	for id := int64(missing + unmarked); id > 0; id-- {
		var scene string
		if id > missing {
			scene = "S1"
		}
		refs = append(refs, sceneMemoryRef{id: id, job: 1, scene: scene})
	}
	var wantMissing, wantUnmarked []string
	for id := 1; id <= 32; id++ {
		wantMissing = append(wantMissing, fmt.Sprintf("M%d", id))
		wantUnmarked = append(wantUnmarked, fmt.Sprintf("M%d", missing+id))
	}
	got := sceneGap(indexedScope{}, nil, refs, memory.Known{})
	if got.MemoriesMissingScene != missing || !slices.Equal(got.MissingSceneIDMemories, wantMissing) ||
		got.UnmarkedSceneMemories != unmarked || !slices.Equal(got.UnmarkedSceneMemoryIDs, wantUnmarked) {
		t.Fatalf("scene gap counts and sorted samples: %+v", got)
	}
}

func TestWave0SceneGapReadOnlyMariaDB(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:wave0-scenes", "first", "second")
	u2Save(t, db, s, 0, ltmSceneFixture)
	if _, err := db.sql.Exec("DELETE FROM ltm_projection_meta WHERE session_key=?", s.Key); err != nil {
		t.Fatal(err)
	}
	got, err := db.DiagnoseSceneGap(t.Context(), s.Key)
	if err != nil || got.MarksCount != 3 || got.SegmentsCount != 3 || got.SecretOnlyScenes != 1 || got.QuoteMismatchCount != 0 {
		t.Fatalf("canonical diagnosis with invalidated projection: %+v (%v)", got, err)
	}
	var count int
	if err := db.sql.QueryRow("SELECT COUNT(*) FROM ltm_projection_meta WHERE session_key=?", s.Key).Scan(&count); err != nil || count != 0 {
		t.Fatalf("diagnosis rebuilt the durable projection: %d (%v)", count, err)
	}
}

func TestWave0DeliveryBaseline(t *testing.T) {
	d, queries := wave0Delivery(t)
	wire, err := json.Marshal(struct {
		Block, PDFBlock, RetainedBlock string
		IDs                            []string
		Trace                          []TraceRow
		Queries                        []string
	}{d.Block, d.PDFBlock, d.RetainedBlock, d.IDs, d.Trace, queries})
	if err != nil {
		t.Fatal(err)
	}
	// Captured from a41a6fd, including the SQL statement sequence.
	const baseline = "1d0434e52b84593185025cb8a00ec338190de48cb57923c675faa8021781cdb2"
	if got := fmt.Sprintf("%x", sha256.Sum256(wire)); got != baseline {
		t.Fatalf("baseline: %s\n%s", got, wire)
	}
	if d.Preprocess != nil {
		t.Fatal("Go-only delivery carried a preprocessing record")
	}
}
