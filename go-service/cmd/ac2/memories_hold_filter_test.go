package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

func TestMemoriesHoldFilter(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	var rows []string
	for i := range 3 {
		rows = append(rows, memRow(2*i, "user", fmt.Sprintf("u%d", i), "", "A turn begins"),
			memRow(2*i+1, "char", fmt.Sprintf("a%d", i), fmt.Sprintf("g%d", i), "A turn ends"))
	}
	if _, err := pipe.Process([]observe.Record{memEvent(1, "load", "A", rows...)}); err != nil {
		t.Fatal(err)
	}
	for turn := range 3 {
		var mems []string
		kinds := [...]string{"event", "fact", "event", "view"}
		for i := range 50 {
			kind, body := kinds[i%len(kinds)], fmt.Sprintf("Turn %d memory %d", turn+1, i)
			if i%10 == 0 || i == 43 || i == 45 {
				body += " lighthouse"
			}
			mems = append(mems, fmt.Sprintf(`{"id":"m%d","kind":%q,"body":%q}`, i+1, kind, body))
		}
		ids := injectionSave(t, db, fix1Source(t, db, "chat:A", turn), `{"memories":[`+strings.Join(mems, ",")+`]}`)
		for i := range 44 {
			hold := store.HoldPin
			if i >= 38 {
				hold = store.HoldMute
			}
			if changed, err := db.SetMemoryHold("chat:A", ids[fmt.Sprintf("memories/%d", i)], hold); err != nil || !changed {
				t.Fatalf("setting hold on turn %d memory %d: changed %v, %v", turn, i, changed, err)
			}
		}
	}
	h := memoriesHandler(pipe, db, nil, nil)
	var firstPins map[string]bool
	for _, tc := range []struct {
		name, query, hold      string
		total, page, pin, mute int
		events, facts, views   int
	}{
		{"pins page one", "&hold=pin&view=v2", "pin", 114, 100, 114, 18, 75, 39, 36},
		{"pins page two", "&hold=pin&offset=100&limit=20&view=v2", "pin", 114, 14, 114, 18, 75, 39, 36},
		{"muted", "&hold=mute", "mute", 18, 18, 114, 18, 75, 39, 36},
		{"search", "&hold=pin&q=lighthouse", "pin", 12, 12, 12, 6, 15, 3, 3},
		{"search within turn and kind", "&hold=%20pin%20&q=lighthouse&turn=2&kind=event&limit=3&offset=1&view=v2", "pin", 4, 3, 4, 2, 5, 1, 1},
		{"any hold", "&hold=any", "any", 132, 100, 114, 18, 75, 39, 36},
		{"unfiltered", "&hold=", "", 150, 100, 114, 18, 75, 39, 36},
		{"unknown value stays unfiltered", "&hold=other", "", 150, 100, 114, 18, 75, 39, 36},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := callMem(t, h, http.MethodGet, "/v2/memories/list?chat_id=A"+tc.query, "")
			page := listed(t, a)
			counts, _ := a.V["holds"].(map[string]any)
			if a.V["total"] != float64(tc.total) || len(page) != tc.page || len(counts) != 2 || counts["pin"] != float64(tc.pin) || counts["mute"] != float64(tc.mute) {
				t.Fatalf("total %v, page size %d, counts %v", a.V["total"], len(page), counts)
			}
			kinds, _ := a.V["kinds"].(map[string]any)
			wantKinds := map[string]any{"event": float64(tc.events), "fact": float64(tc.facts), "view": float64(tc.views), "person": float64(tc.facts + tc.views)}
			for kind, want := range wantKinds {
				if kinds[kind] != want {
					t.Errorf("kinds[%q] = %v, want %v", kind, kinds[kind], want)
				}
			}
			if tc.name == "pins page one" {
				firstPins = map[string]bool{}
			}
			for _, m := range page {
				hold, _ := m["hold"].(string)
				if tc.hold == "any" && hold != "pin" && hold != "mute" || tc.hold != "" && tc.hold != "any" && hold != tc.hold {
					t.Fatalf("unexpected hold %q in %v", hold, m)
				}
				if strings.Contains(tc.query, "q=lighthouse") && !strings.Contains(m["body"].(string), "lighthouse") {
					t.Fatalf("search returned %v", m)
				}
				if strings.Contains(tc.query, "turn=2") && (m["kind"] != "event" || m["turn"] != float64(2)) {
					t.Fatalf("turn or kind filter returned %v", m)
				}
				if tc.name == "pins page one" || tc.name == "pins page two" {
					id := m["id"].(string)
					if firstPins[id] {
						t.Fatalf("duplicate pinned memory %s", id)
					}
					firstPins[id] = true
				}
			}
			if strings.Contains(tc.query, "view=v2") {
				groups, _ := a.V["group_by_id"].(map[string]any)
				if len(groups) != len(page) {
					t.Fatalf("v2 groups cover %d of %d rows", len(groups), len(page))
				}
			}
		})
	}
}
