package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

func TestBodyKnows18(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, knows, boundary, label string
		conflicting                  []memory.Knows
	}{
		{"RP2_Job25", `["n1","n2"]`, "unaware", "unaware", nil},
		{"RP7_Job179", `["n1","n2"]`, "unaware", "unaware", nil},
		{"same_turn_unaware", `["n1","n2","n3"]`, "unaware", "unaware", []memory.Knows{{Who: "n3"}}},
		{"same_turn_hide_from", `["n1","n2","n3"]`, "hide_from", "hide from", []memory.Knows{{Who: "n3"}}},
		{"same_turn_guess", `["n1","n2",{"who":"n3","via":"추측","extent":"부분"}]`, "unaware", "unaware",
			[]memory.Knows{{Who: "n3", Via: "추측", Extent: "부분"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const entities = `"entities":[{"id":"n1","name":"n1","type":"person"},{"id":"n2","name":"n2","type":"person"},{"id":"n3","name":"n3","type":"person"}]`
			const secret = "After the pregnancy confirmation, n1 recalls her conversation with n3."
			const public = "The market opens at dawn."
			checkDisclosure := tc.name == "same_turn_unaware" || tc.name == "same_turn_hide_from"
			pairs := [][2]string{{"Introductions", "Three people arrive."}, {"The appointment", secret}, {"The next day", public}}
			initialTurn := 1
			if checkDisclosure {
				pairs = [][2]string{{"The appointment", secret}, {"The next day", "n1 tells n3 about the pregnancy."}}
				initialTurn = 0
			}
			s := chatOf(t, pairs, "What happened?")
			s.Key = "chat:body-knows18-" + tc.name
			src := turnSource(s, initialTurn)
			entityField, who, knows, hidden := entities+",", "n1", tc.knows, "n3"
			var names, ids map[string]string
			if tc.name == "RP7_Job179" {
				_, prior, notes := a24Save(t, db, turnSource(s, 0), "{"+entities+"}")
				if len(notes) != 0 || len(prior.Names) != 3 {
					t.Fatalf("prior names = %+v, notes = %v", prior.Names, notes)
				}
				names, ids = p17Names(prior)
				entityField, who, hidden = "", ids["n1"], ids["n3"]
				knows = fmt.Sprintf(`[%q,%q]`, ids["n1"], ids["n2"])
			}
			raw := fmt.Sprintf(`{%s
				"memories":[{"id":"m1","kind":"view","owner":%q,"about":%q,"aspect":"memory","body":%q},{"id":"m2","kind":"fact","body":%q}],
				"body_events":[{"kind":"pregnancy_confirmed","who":%q,"visibility":"private","knows":%s,%q:[%q]}]
			}`, entityField, who, hidden, secret, public, who, knows, tc.boundary, hidden)
			if _, notes := memory.Parse(raw); len(notes) != 0 {
				t.Fatalf("parse notes = %v", notes)
			}
			job, items, notes := a24Save(t, db, src, raw)
			if len(notes) != 0 || len(items.Memories) != 2 {
				t.Fatalf("saved memories = %+v, notes = %v", items.Memories, notes)
			}
			if names == nil {
				names, ids = p17Names(items)
			}
			if tc.name == "RP2_Job25" && (ids["n1"] != "N1" || ids["n2"] != "N2" || ids["n3"] != "N3") {
				t.Fatalf("RP2 persistent IDs = %v; want N1, N2, N3", ids)
			}
			var detail string
			if err := db.sql.QueryRow(`SELECT detail FROM body_events WHERE job_id=? AND kind='pregnancy_confirmed'`, job.ID).Scan(&detail); err != nil {
				t.Fatal(err)
			}
			var stored memory.Awareness
			if err := json.Unmarshal([]byte(detail), &stored); err != nil {
				t.Fatal(err)
			}
			wantKnows := []memory.Knows{{Who: ids["n1"]}, {Who: ids["n2"]}}
			for _, k := range tc.conflicting {
				k.Who = ids[k.Who]
				wantKnows = append(wantKnows, k)
			}
			boundary := stored.Unaware
			if tc.boundary == "hide_from" {
				boundary = stored.HideFrom
			}
			if !slices.Equal(stored.Knows, wantKnows) || !slices.Equal(boundary, memory.Who{ids["n3"]}) {
				t.Fatalf("stored detail = %s; want knows %+v and %s %s", detail, wantKnows, tc.boundary, ids["n3"])
			}

			states, line := p17Lines(t, db, names, src)
			if len(states) != 1 || states[0].Pregnancy == nil ||
				!slices.Equal(states[0].Pregnancy.KnownBy, []string{ids["n1"], ids["n2"]}) ||
				!slices.Equal(states[0].Pregnancy.HiddenFrom, []string{ids["n3"]}) {
				t.Fatalf("pregnancy awareness = %+v; line = %s", states, line)
			}
			if !strings.Contains(line, "[story fact, private]") ||
				!strings.HasSuffix(line, " | knows: n1, n2 | unaware, hide from: n3") {
				t.Fatalf("unexpected pregnancy line: %s", line)
			}

			scope := memory.ScopeOf(s)
			known, _, err := db.knownScope(scope, true)
			if err != nil {
				t.Fatal(err)
			}
			record, control := items.Memories[0], items.Memories[1]
			book := NewAwarenessBook(known)
			got := book.PersonKnowsRecord(ids["n3"], record.ID, AwarenessPlacement{})
			if got.Status != HiddenOrUnaware || !got.SecretLane || len(got.Unresolved) == 0 {
				t.Errorf("n3's awareness of %s = %+v", record.ID, got)
			}
			for _, budget := range []int{0, 4000} {
				d, err := db.Deliver(scope, DeliveryRequest{Input: secret + "\n" + public, Chars: 4000, Secret: budget})
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(d.PDFBlock, control.Body) || d.SecretIDs[control.ID] {
					t.Fatalf("budget %d: public control missing from public lane: %+v", budget, d)
				}
				if strings.Contains(d.PDFBlock, record.Body) {
					t.Errorf("budget %d: pregnancy leaked to public lane:\n%s", budget, d.PDFBlock)
				}
				if budget == 0 {
					if slices.Contains(d.IDs, record.ID) || d.SecretIDs[record.ID] ||
						strings.Contains(d.Block, record.Body) || strings.Contains(d.RetainedBlock, record.Body) {
						t.Errorf("pregnancy escaped zero secret budget:\n%s", d.Block)
					}
				} else if !slices.Contains(d.IDs, record.ID) || !d.SecretIDs[record.ID] ||
					!strings.Contains(d.RetainedBlock, record.Body) ||
					!strings.Contains(lineOf(d, record.ID), tc.label+": n3") {
					t.Errorf("pregnancy missing from protected delivery:\n%s", d.Block)
				}
			}

			if !checkDisclosure {
				return
			}
			next := turnSource(s, 1)
			if next.Turn != 2 {
				t.Fatalf("disclosure turn = %d; want 2", next.Turn)
			}
			_, _, notes = a24Save(t, db, next, `{`+entities+`,"body_events":[{"kind":"pregnancy_confirmed","who":"n1","knows":["n3"]}]}`)
			if len(notes) != 0 {
				t.Fatalf("disclosure notes = %v", notes)
			}
			states, line = p17Lines(t, db, names, src, next)
			if len(states) != 1 || states[0].Pregnancy == nil || len(states[0].Pregnancy.HiddenFrom) != 0 ||
				!slices.Contains(states[0].Pregnancy.KnownBy, ids["n3"]) || !strings.HasSuffix(line, " | knows: n1, n2, n3") {
				t.Fatalf("pregnancy awareness after disclosure = %+v; line = %s", states, line)
			}
			known, _, err = db.knownScope(scope, true)
			if err != nil {
				t.Fatal(err)
			}
			got = NewAwarenessBook(known).PersonKnowsRecord(ids["n3"], record.ID, AwarenessPlacement{})
			if got.Status != PublicDefault || got.SecretLane || len(got.Unresolved) != 0 {
				t.Errorf("n3's awareness after disclosure of %s = %+v", record.ID, got)
			}
			d, err := db.Deliver(scope, DeliveryRequest{Input: secret + "\n" + public, Chars: 4000, Secret: 0})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(d.IDs, record.ID) || d.SecretIDs[record.ID] || !strings.Contains(d.PDFBlock, record.Body) {
				t.Errorf("pregnancy missing from public delivery after disclosure: %+v", d)
			}
		})
	}
}
