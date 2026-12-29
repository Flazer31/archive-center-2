package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestHistoricalBodyScanDiscoversStoryBornPublicEvent(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	const public = "Hani started her period and told everyone in the room."
	const private = "Alone at home, Hani's pregnancy test was positive."
	scope := f.observe(t, "A", 1, "Mina gave birth to Hani.", public, private)
	first := u3Save(t, f.db, scope[0].Source, `{"elapsed_days":0,"entities":[
		{"id":"n1","name":"Mina","type":"person"},{"id":"n2","name":"Hani","type":"person"}],
		"body_events":[{"kind":"pregnancy_ended","who":"n1","outcome":"birth","child":"n2"}]}`)
	second := u3Save(t, f.db, scope[1].Source, `{"elapsed_days":6000}`)
	third := u3Save(t, f.db, scope[2].Source, `{"elapsed_days":120}`)
	hani := f.name(t, first.ID, "Hani")
	models := f.critic(t, func(w http.ResponseWriter, _ *http.Request, prompt string) {
		if !strings.HasPrefix(prompt, "Find the body events") {
			scanCriticReply(w, `{"profiles":[]}`)
			return
		}
		if !strings.Contains(prompt, "public when other people in the scene openly know") {
			t.Error("the event prompt omits the visibility rule")
		}
		scanCriticReply(w, `{"events":[`+w3Row(hani, 2, "period_start", `,"visibility":"public"`, public)+`,`+
			w3Row(hani, 3, "pregnancy_confirmed", `,"visibility":"private"`, private)+`]}`)
	})
	got := scanPOST(t, bodyScanHandler(f.pipe, f.db, models), "A", 200)
	if got["events_saved"] != float64(2) {
		t.Fatalf("historical scan: %v", got)
	}
	for _, tc := range []struct {
		job              int64
		kind, visibility string
	}{{second.ID, "period_start", "public"}, {third.ID, "pregnancy_confirmed", "private"}} {
		if n := f.count(t, `SELECT COUNT(*) FROM body_events WHERE job_id=? AND who=? AND kind=? AND JSON_UNQUOTE(JSON_EXTRACT(detail,'$.visibility'))=?`,
			tc.job, hani, tc.kind, tc.visibility); n != 1 {
			t.Fatalf("stored %d events for %+v, want one", n, tc)
		}
	}
	if tracked, ok := s6People(t, bodyHandler(f.pipe, f.db), "A")[hani]; !ok || tracked.Excluded {
		t.Fatalf("observed maturity should reach the runtime body view: %+v, found %v", tracked, ok)
	}
}
