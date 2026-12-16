package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/store"
)

func TestDiagnostics19CandidateWindow(t *testing.T) {
	db := modelsDB(t)
	s := &status{db: db}
	now := time.Now().UTC()
	save := func(chat string, sum store.DeliverySummary, rows ...store.TraceRow) {
		t.Helper()
		if _, err := db.SaveDeliveryTrace(chat, now, sum, "", rows); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 51; i++ {
		rows := []store.TraceRow{{ID: "never", Result: "over_ceiling"}, {ID: "later", Result: "parent_not_taken"}}
		if i == 50 {
			rows = append(rows, store.TraceRow{ID: "go_only", Result: "taken"})
		}
		if i == 0 {
			rows = append(rows, store.TraceRow{ID: "evicted", Result: "taken"})
		}
		save("chat:A", store.DeliverySummary{}, rows...)
	}
	save("chat:A", store.DeliverySummary{IDs: []string{"later", "later"}, Preprocess: &store.PreprocessRecord{Ran: "test", Removed: 1, Added: 1}},
		store.TraceRow{ID: "never", Result: "contrast_removed"}, store.TraceRow{ID: "later", Result: "not_chosen"},
		store.TraceRow{ID: "removed", Result: "taken"}, store.TraceRow{ID: "legacy"})
	save("chat:B", store.DeliverySummary{IDs: []string{"never"}}, store.TraceRow{ID: "other", Result: "taken"})
	response := callMem(t, s.traceHandler(), "GET", "/injection/trace?chat_id=A&summary=never_selected&limit=1", "")
	var body struct {
		Window store.DeliveryCandidateWindow `json:"window_candidates"`
	}
	if err := json.Unmarshal([]byte(response.Raw), &body); err != nil || response.Code != http.StatusOK {
		t.Fatalf("response %d %s, err %v", response.Code, response.Raw, err)
	}
	w := body.Window
	if w.WindowLimit != 50 || w.Deliveries != 50 || len(w.Candidates) != 5 {
		t.Fatalf("window %+v", w)
	}
	for _, tc := range []struct {
		id, last       string
		seen, selected int
		reasons        map[string]int
	}{
		{"never", "contrast_removed", 50, 0, map[string]int{"over_ceiling": 49, "contrast_removed": 1}},
		{"later", "taken", 50, 1, map[string]int{"parent_not_taken": 49, "taken": 1}},
		{"removed", "not_chosen", 1, 0, map[string]int{"not_chosen": 1}},
		{"go_only", "not_chosen", 1, 0, map[string]int{"not_chosen": 1}},
		{"legacy", "unknown", 1, 0, map[string]int{}},
	} {
		got := w.Candidates[tc.id]
		if got == nil || got.SeenCount != tc.seen || got.SelectedCount != tc.selected || got.LastResult != tc.last ||
			got.NeverSelectedInWindow != (tc.selected == 0) || !maps.Equal(got.Reasons, tc.reasons) {
			t.Errorf("%s = %+v", tc.id, got)
		}
	}
	ordinary := callMem(t, s.traceHandler(), "GET", "/injection/trace?chat_id=A&view=index", "")
	if ordinary.Code != http.StatusOK || strings.Contains(ordinary.Raw, "window_candidates") {
		t.Fatalf("default response %d %s", ordinary.Code, ordinary.Raw)
	}
}

func TestDiagnostics19BlockChars(t *testing.T) {
	db := modelsDB(t)
	s := &status{db: db}
	const block = "[記憶]\n📅 오늘\n"
	runes := utf8.RuneCountInString(block)
	for _, tc := range []struct {
		chat    string
		block   string
		summary store.DeliverySummary
		want    int
	}{
		{chat: "legacy", block: block, want: runes},
		{chat: "new", block: block, summary: store.DeliverySummary{BlockChars: &runes, BodyChars: 4}, want: runes},
		{chat: "empty", summary: store.DeliverySummary{BlockChars: new(int)}},
	} {
		id, err := db.SaveDeliveryTrace("chat:"+tc.chat, time.Now(), tc.summary, tc.block, nil)
		if err != nil {
			t.Fatal(err)
		}
		trace := c21Get(t, s, tc.chat, id, 0, 1)
		if chars := trace.Summary.BlockChars; chars == nil || *chars != tc.want || trace.Summary.BodyChars != tc.summary.BodyChars {
			t.Fatalf("%s trace summary %+v", tc.chat, trace.Summary)
		}
		in := callMem(t, s.injectionHandler(), "GET", "/injection?chat_id="+tc.chat, "")
		if in.Code != http.StatusOK || !strings.Contains(in.Raw, `"block_chars":`+strconv.Itoa(tc.want)) ||
			tc.summary.BodyChars != 0 && !strings.Contains(in.Raw, `"body_chars":`+strconv.Itoa(tc.summary.BodyChars)) {
			t.Fatalf("%s injection %d %s", tc.chat, in.Code, in.Raw)
		}
	}
}
