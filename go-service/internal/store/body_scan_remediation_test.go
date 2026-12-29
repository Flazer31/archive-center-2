package store

import (
	"context"
	"encoding/json"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestSaveBodyScanStoryBornMaturityAndVisibility(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	s := u2Session(t, db, "chat:SCANMATURITY", "하나", "둘", "셋", "넷")
	_, items := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"미나","type":"person","q":"하나"},{"id":"n2","name":"다온","type":"person","q":"하나"}],
		"body_events":[{"kind":"pregnancy_ended","who":"n1","outcome":"birth","child":"n2"}]}`)
	early, _ := u2Save(t, db, s, 1, `{}`)
	mature, _ := u2Save(t, db, s, 2, `{}`)
	later, _ := u2Save(t, db, s, 3, `{}`)
	who := items.Names[1].ID
	makeEvent := func(job int64, kind, visibility string) ScannedBodyEvent {
		return ScannedBodyEvent{JobID: job, Who: who, Canonical: who, Kind: kind, Visibility: visibility}
	}
	beforeMaturity := makeEvent(early.ID, "pregnancy_ended", "private")
	beforeMaturity.Outcome = "loss"
	observed := makeEvent(mature.ID, "period_start", "public")
	unspecified := makeEvent(later.ID, "pregnancy_confirmed", "")
	saved, err := db.SaveBodyScan(context.Background(), s.Key, memory.ScopeOf(s), BodyScanFound{
		Events: []ScannedBodyEvent{unspecified, observed, beforeMaturity},
	})
	if err != nil || saved.EventsSaved != 2 {
		t.Fatalf("saved %+v, err %v", saved, err)
	}
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM body_events WHERE job_id=?`, early.ID).Scan(&saved.EventsSaved); err != nil || saved.EventsSaved != 0 {
		t.Fatalf("event before established maturity: count %d, err %v", saved.EventsSaved, err)
	}
	for _, tc := range []struct {
		event ScannedBodyEvent
		want  string
	}{{observed, "public"}, {unspecified, "private"}} {
		var raw string
		var got memory.BodyEvent
		if err := db.sql.QueryRow(`SELECT detail FROM body_events WHERE job_id=? AND who=?`, tc.event.JobID, who).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(raw), &got); err != nil || got.Kind != tc.event.Kind || got.Visibility != tc.want {
			t.Fatalf("stored %v, err %v, want %s with %s visibility", got, err, tc.event.Kind, tc.want)
		}
	}
}
