package store

import (
	"database/sql"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func TestWave0RC7CandidateWindowOutcomes(t *testing.T) {
	traces := []DeliveryTrace{
		{Summary: DeliverySummary{IDs: []string{"M1", "M2"}}, Trace: []TraceRow{
			{ID: "M1", Result: "taken"},
			{ID: "M2", Result: "confirmed_duplicate"},
		}},
		{Summary: DeliverySummary{IDs: []string{"M1"}}, Trace: []TraceRow{
			{ID: "M1", Result: "taken"},
			{ID: "M2", Result: "confirmed_duplicate"},
			{ID: "M3", Result: "empty_record"},
		}},
	}
	want := map[string]*DeliveryCandidateStats{
		"M1": {SeenCount: 2, SelectedCount: 2, LastResult: "taken", Reasons: map[string]int{"taken": 2}},
		"M2": {SeenCount: 2, SelectedCount: 2, LastResult: "confirmed_duplicate", Reasons: map[string]int{"confirmed_duplicate": 2}},
		"M3": {SeenCount: 1, LastResult: "empty_record", Reasons: map[string]int{"empty_record": 1}, NeverSelectedInWindow: true},
	}
	got := SpoilerTraceCandidateWindow([]DeliveryTrace{traces[1], traces[0]})
	if !reflect.DeepEqual(got.Candidates, want) {
		t.Fatalf("role candidate window: %+v", got)
	}
	t.Run("MariaDB", func(t *testing.T) {
		db := testDB(t)
		const chat = "chat:rc7-candidate-window"
		for _, trace := range traces {
			if _, err := db.SaveDeliveryTrace(chat, time.Now(), trace.Summary, "", trace.Trace); err != nil {
				t.Fatal(err)
			}
		}
		got, err := db.DeliveryTraceCandidateWindow(chat)
		if err != nil || !reflect.DeepEqual(got.Candidates, want) {
			t.Fatalf("stored candidate window: %+v (%v)", got, err)
		}
	})
}

func TestDeliveryTraceChangesMariaDB(t *testing.T) {
	db := testDB(t)
	const chat = "chat:changes"
	large := strings.Repeat("private contents ", 10000)
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	save := func(turnID, display int, source string, ids []string, trace ...TraceRow) int64 {
		t.Helper()
		at = at.Add(time.Second)
		sum := DeliverySummary{Locator: &DeliveryLocator{TurnID: turnID, Turn: display, SourceKey: source}, IDs: ids,
			Input: large, Memories: []InjectedMemory{{ListedMemory: ListedMemory{Body: large}}}}
		id, err := db.SaveDeliveryTrace(chat, at, sum, large, trace)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := save(10, 1, "one", []string{"R", "A", "B", "C", "F"})
	early := save(20, 2, "before-reroll", []string{"A", "B", "C"})
	middle := save(20, 2, "after-reroll", []string{"R", "D", "F"},
		TraceRow{ID: "A", Result: "over_ceiling", Parent: large}, TraceRow{ID: "B", Result: "contrast_removed"})
	stillOut := save(30, 3, "three", []string{"R", "D", "F"})
	returned := save(40, 4, "four", []string{"R", "A", "B", "C", "F", "F"})

	cfg, err := mysql.ParseDSN(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.InterpolateParams = true
	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	meter := &traceReadMeter{}
	projected := &DB{sql: sql.OpenDB(traceMeterConnector{conn, meter})}
	defer projected.Close()
	got, err := projected.DeliveryTraceChanges(chat, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.ScopeNote != "최근 50회 · Go 선정 기준" || got.SelectionBasis != "go_only" ||
		got.WindowLimit != 50 || got.RawDeliveries != 5 || got.CollapsedTurns != 4 || len(got.Turns) != 4 {
		t.Fatalf("window: %+v", got)
	}
	turn := got.Turns[1]
	if turn.Attempts != 2 || turn.DeliveryID != middle || !reflect.DeepEqual(turn.DeliveryIDs, []int64{early, middle}) ||
		turn.Locator.SourceKey != "after-reroll" || !turn.At.Equal(at.Add(-2*time.Second)) {
		t.Fatalf("representative: %+v", turn)
	}
	drops := []DeliveryDrop{{"A", "over_ceiling"}, {"B", "contrast_removed"}, {"C", "not_candidate"}}
	wantSteps := []DeliveryChangeStep{
		{first, middle, []string{"D"}, drops, []string{"R", "F"}},
		{middle, stillOut, []string{}, []DeliveryDrop{}, []string{"R", "D", "F"}},
		{stillOut, returned, []string{"A", "B", "C"}, []DeliveryDrop{{"D", "not_candidate"}}, []string{"R", "F"}},
	}
	wantFlickers := []DeliveryFlicker{
		{"A", first, middle, returned, "over_ceiling"},
		{"B", first, middle, returned, "contrast_removed"},
		{"C", first, middle, returned, "not_candidate"},
	}
	wantRepeats := []DeliveryRepeat{{"F", 4}, {"R", 4}, {"A", 2}, {"B", 2}, {"C", 2}, {"D", 2}}
	if !reflect.DeepEqual(got.Steps, wantSteps) || !reflect.DeepEqual(got.Flickers, wantFlickers) || !reflect.DeepEqual(got.Repeats, wantRepeats) {
		t.Fatalf("changes: %+v", got)
	}
	if len(meter.queries) != 1 || regexp.MustCompile(`(?i)\bblock\b`).MatchString(meter.queries[0]) || meter.rows != 6 || meter.bytes > 1024 {
		t.Fatalf("expected only projected fields from MariaDB: %+v", meter)
	}
	t.Logf("MariaDB projected rows=%d driver_text_bytes=%d", meter.rows, meter.bytes)

	unknownFirst := save(0, 0, "unknown-first", []string{"A"})
	unknownSecond := save(0, 0, "unknown-second", []string{"B"})
	unknowns, err := db.DeliveryTraceChanges(chat, 2)
	if err != nil || unknowns.CollapsedTurns != 2 {
		t.Fatalf("unknown turn window: %+v, %v", unknowns, err)
	}
	for i, id := range []int64{unknownFirst, unknownSecond} {
		turn := unknowns.Turns[i]
		if turn.DeliveryID != id || turn.Attempts != 1 || turn.Locator == nil || turn.Locator.TurnID != 0 {
			t.Errorf("unknown turn %d: %+v", i, turn)
		}
	}
}

func TestDeliveryTraceChangesWindow(t *testing.T) {
	db := testDB(t)
	const chat = "chat:legacy"
	for i := 0; i < 51; i++ {
		if _, err := db.SaveDeliveryTrace(chat, time.Now(), DeliverySummary{IDs: []string{fmt.Sprint(i)}}, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.sql.Exec(`UPDATE delivery_traces SET summary=JSON_REMOVE(summary,'$.locator') WHERE session_key=?`, chat); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ limit, want, first int }{{0, 50, 1}, {99, 50, 1}, {2, 2, 49}, {-1, 1, 50}} {
		got, err := db.DeliveryTraceChanges(chat, tc.limit)
		if err != nil || got.ScopeNote != fmt.Sprintf("최근 %d회 · Go 선정 기준", tc.want) ||
			got.WindowLimit != tc.want || got.RawDeliveries != tc.want || got.CollapsedTurns != tc.want ||
			got.Turns[0].IDs[0] != fmt.Sprint(tc.first) || got.Turns[0].Locator != nil || got.Turns[0].Attempts != 1 {
			t.Fatalf("limit %d: %+v, %v", tc.limit, got, err)
		}
	}
}

// P2-7 (6.3 ultra audit): the stored IDs are those a preprocessing
// mode chose when it ran and changed Go's selection; the window says so.
func TestCompareDeliveryChangesSelectionBasis(t *testing.T) {
	ns := func(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
	ni := func(n int64) sql.NullInt64 { return sql.NullInt64{Int64: n, Valid: true} }
	for _, c := range []struct {
		ran            string
		removed, added int64
		want           bool
	}{
		{"", 0, 0, false},             // no preprocess record: Go alone
		{"go", 0, 0, false},           // a fallback keeps the basic delivery
		{"go", 2, 0, false},           // ran go is never a replacement
		{PreprocessJev, 0, 0, false},  // ran, chose Go's IDs unchanged
		{PreprocessJev, 1, 0, true},   // left one out
		{PreprocessJev, 0, 2, true},   // added two
		{PreprocessAI, 3, 0, true},    // AI left three out
		{PreprocessAIJev, 1, 1, true}, // both
	} {
		if got := preprocessedSelection(ns(c.ran), ni(c.removed), ni(c.added)); got != c.want {
			t.Errorf("ran %q removed %d added %d: %v", c.ran, c.removed, c.added, got)
		}
	}
	if preprocessedSelection(ns(PreprocessJev), sql.NullInt64{}, sql.NullInt64{}) {
		t.Error("no counts stored read as a replacement")
	}

	rows := func(bases ...string) []deliveryChangeRow {
		var out []deliveryChangeRow
		for i, b := range bases {
			out = append(out, deliveryChangeRow{DeliveryChangeTurn: DeliveryChangeTurn{
				DeliveryID: int64(i + 1), Locator: &DeliveryLocator{TurnID: i + 1}, IDs: []string{"A"}, SelectionBasis: b,
			}})
		}
		return out
	}
	for _, c := range []struct {
		name, basis, note string
		in                []deliveryChangeRow
		turns             []string
	}{
		{"go only", "go_only", "최근 50회 · Go 선정 기준", rows("", "go_only"), []string{"go_only", "go_only"}},
		{"preprocessed", "preprocessed", "최근 50회 · 전처리 선정 기준", rows("preprocessed", "preprocessed"), []string{"preprocessed", "preprocessed"}},
		{"mixed", "mixed", "최근 50회 · Go/전처리 혼합 선정 기준", rows("go_only", "preprocessed", ""), []string{"go_only", "preprocessed", "go_only"}},
		{"empty", "go_only", "최근 50회 · Go 선정 기준", nil, nil},
	} {
		got := compareDeliveryChanges(c.in, 50)
		var turns []string
		for _, turn := range got.Turns {
			turns = append(turns, turn.SelectionBasis)
		}
		if got.SelectionBasis != c.basis || got.ScopeNote != c.note || !reflect.DeepEqual(turns, c.turns) {
			t.Errorf("%s: %q %q %v", c.name, got.SelectionBasis, got.ScopeNote, turns)
		}
	}
	// a retried turn is read by its last attempt: Go-only then preprocessed
	// for the same turn compares one preprocessed turn
	retried := rows("go_only", "preprocessed")
	retried[1].Locator.TurnID = 1
	if got := compareDeliveryChanges(retried, 50); got.SelectionBasis != "preprocessed" || got.CollapsedTurns != 1 {
		t.Errorf("retried: %+v", got)
	}
}

// The stored preprocess record is read with the light projection only.
func TestDeliveryTraceChangesSelectionBasisMariaDB(t *testing.T) {
	db := testDB(t)
	save := func(chat string, turn int, prep *PreprocessRecord) {
		t.Helper()
		sum := DeliverySummary{Locator: &DeliveryLocator{TurnID: turn}, IDs: []string{"A"}, Preprocess: prep}
		if _, err := db.SaveDeliveryTrace(chat, time.Now(), sum, "", []TraceRow{{ID: "A", Result: "taken"}}); err != nil {
			t.Fatal(err)
		}
	}
	jev := &PreprocessRecord{Mode: PreprocessJev, Ran: PreprocessJev, Removed: 1, Added: 2}
	// Go only: no record, a fallback, and a mode that kept Go's selection
	save("chat:go", 1, nil)
	save("chat:go", 2, &PreprocessRecord{Mode: PreprocessJev, Ran: "go", Fallback: "decision_failed"})
	save("chat:go", 3, &PreprocessRecord{Mode: PreprocessJev, Ran: PreprocessJev})
	save("chat:jev", 1, jev)
	save("chat:jev", 2, &PreprocessRecord{Mode: PreprocessAI, Ran: PreprocessAI, Removed: 1})
	save("chat:mixed", 1, nil)
	save("chat:mixed", 2, jev)
	for chat, want := range map[string]struct {
		basis, note string
		turns       []string
	}{
		"chat:go":    {"go_only", "최근 50회 · Go 선정 기준", []string{"go_only", "go_only", "go_only"}},
		"chat:jev":   {"preprocessed", "최근 50회 · 전처리 선정 기준", []string{"preprocessed", "preprocessed"}},
		"chat:mixed": {"mixed", "최근 50회 · Go/전처리 혼합 선정 기준", []string{"go_only", "preprocessed"}},
	} {
		got, err := db.DeliveryTraceChanges(chat, 0)
		if err != nil {
			t.Fatal(err)
		}
		var turns []string
		for _, turn := range got.Turns {
			turns = append(turns, turn.SelectionBasis)
		}
		if got.SelectionBasis != want.basis || got.ScopeNote != want.note || !reflect.DeepEqual(turns, want.turns) {
			t.Errorf("%s: %q %q %v", chat, got.SelectionBasis, got.ScopeNote, turns)
		}
	}
}

func TestDeliveryTraceChangesOnlyConsecutiveKnownTurnsCollapse(t *testing.T) {
	rows := []deliveryChangeRow{}
	for i, turn := range []int{0, 0, -1, -1, 5, 5, 6, 5} {
		rows = append(rows, deliveryChangeRow{DeliveryChangeTurn: DeliveryChangeTurn{
			DeliveryID: int64(i + 1), Locator: &DeliveryLocator{TurnID: turn},
		}})
	}
	got := compareDeliveryChanges(rows, len(rows))
	var attempts [][]int64
	for _, turn := range got.Turns {
		attempts = append(attempts, turn.DeliveryIDs)
	}
	want := [][]int64{{1}, {2}, {3}, {4}, {5, 6}, {7}, {8}}
	if !reflect.DeepEqual(attempts, want) {
		t.Fatalf("attempt groups %v, want %v", attempts, want)
	}
}
