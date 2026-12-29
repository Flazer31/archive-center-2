package store

import (
	"context"
	"fmt"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// 2.1 wave 3, lane B: how a scan's profiles and historical body events are
// saved.

// An event the records already hold is not stored again, and a second
// pregnancy, another child or another day is a new one.
func TestWave3BodyScanEventKnown(t *testing.T) {
	calendar := func(n int) body.Day { return body.Day{Axis: "calendar", N: n} }
	rec := func(job int64, slot int, kind, outcome, child string) bodyScanRecord {
		return bodyScanRecord{job: job, slot: slot, who: "N1", kind: kind, outcome: outcome, child: child, day: calendar(slot)}
	}
	confirmed, birth, loss := rec(1, 2, "pregnancy_confirmed", "", ""), rec(2, 4, "pregnancy_ended", "birth", ""), rec(2, 4, "pregnancy_ended", "loss", "")
	named := rec(3, 6, "child_named", "", "N5")
	other := func(r bodyScanRecord) bodyScanRecord { r.who = "N2"; return r }
	for _, tc := range []struct {
		name    string
		records []bodyScanRecord
		event   bodyScanRecord
		known   bool
	}{
		{"a first period", nil, rec(1, 2, "period_start", "", ""), false},
		{"the period of one turn", []bodyScanRecord{rec(1, 2, "period_start", "", "")}, rec(1, 2, "period_start", "", ""), true},
		{"another woman's period", []bodyScanRecord{other(rec(1, 2, "period_start", "", ""))}, rec(1, 2, "period_start", "", ""), false},
		{"a period of another day", []bodyScanRecord{rec(1, 2, "period_start", "", "")}, rec(2, 4, "period_start", "", ""), false},
		{"a pregnancy told of again", []bodyScanRecord{confirmed}, rec(2, 4, "pregnancy_confirmed", "", ""), true},
		{"a pregnancy after a birth", []bodyScanRecord{confirmed, birth}, rec(3, 6, "pregnancy_confirmed", "", ""), false},
		{"a birth after a recorded loss", []bodyScanRecord{confirmed, loss}, rec(3, 6, "pregnancy_ended", "birth", ""), true},
		{"the end of a second pregnancy", []bodyScanRecord{confirmed, loss, rec(3, 6, "pregnancy_confirmed", "", "")}, rec(4, 8, "pregnancy_ended", "birth", ""), false},
		{"a twin", []bodyScanRecord{confirmed, rec(2, 4, "pregnancy_ended", "birth", "N5")}, rec(2, 4, "pregnancy_ended", "birth", "N6"), false},
		{"a child named later", []bodyScanRecord{confirmed, birth}, named, false},
		{"a naming told again", []bodyScanRecord{confirmed, birth, named}, named, true},
		{"a second name for one birth", []bodyScanRecord{confirmed, birth, named}, rec(4, 8, "child_named", "", "N6"), true},
		{"a naming with no birth", []bodyScanRecord{confirmed}, named, true},
		{"a naming after a loss", []bodyScanRecord{confirmed, loss}, named, true},
	} {
		if got := bodyScanEventKnown(tc.records, tc.event); got != tc.known {
			t.Errorf("%s: known %v, want %v", tc.name, got, tc.known)
		}
	}
}

func TestWave3SaveBodyScanStaleAndIdempotent(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	s := u2Session(t, db, "chat:W3STALE", "하나", "둘")
	one, items := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"미나","type":"person","q":"하나"}]}`)
	two, _ := u2Save(t, db, s, 1, `{"memories":[{"id":"m1","kind":"fact","body":"둘째","q":"둘 답"}]}`)
	mina := items.Names[0].ID
	save := func(found BodyScanFound) BodyScanSaved {
		t.Helper()
		saved, err := db.SaveBodyScan(context.Background(), s.Key, memory.ScopeOf(s), found)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	found := BodyScanFound{Seen: []int64{one.ID},
		Profiles: []ScannedBodyProfile{{JobID: one.ID, Who: mina, Canonical: mina, Name: "미나", Sex: "female", Quote: "하나"}},
		Events:   []ScannedBodyEvent{{JobID: one.ID, Who: mina, Canonical: mina, Kind: "period_start", Quote: "하나"}}}
	// the second turn was made after the scan read the story
	if saved := save(found); !saved.Stale || saved.ProfilesSaved+saved.EventsSaved != 0 || count(t, db, "body_events") != 0 {
		t.Fatalf("a turn the scan has not seen: %+v", saved)
	}
	found.Seen = []int64{one.ID, two.ID}
	epoch := db.KnownEpoch()
	if saved := save(found); saved.Stale || saved.ProfilesSaved != 1 || saved.EventsSaved != 1 || count(t, db, "body_events") != 2 {
		t.Fatalf("saved %+v", saved)
	}
	if db.KnownEpoch() == epoch {
		t.Fatal("the memories read before are kept over the save")
	}
	if saved := save(found); saved.ProfilesSaved+saved.EventsSaved != 0 || count(t, db, "body_events") != 2 {
		t.Fatalf("saved again: %+v", saved)
	}
	// a job of another chat, and one the scope has not, store nothing
	found.Events = []ScannedBodyEvent{{JobID: two.ID + 1000, Who: mina, Canonical: mina, Kind: "period_start", Quote: "하나"}}
	if saved := save(found); saved.EventsSaved != 0 || count(t, db, "body_events") != 2 {
		t.Fatalf("a job not of the story: %+v", saved)
	}
}

// An event read under a merged name is the kept person's; the user's own
// records and choices stand.
func TestWave3SaveBodyScanMergeAndManual(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	s := u2Session(t, db, "chat:W3MERGE", "하나", "둘", "셋")
	one, first := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"미나","type":"person","q":"하나"},{"id":"n2","name":"소녀","type":"person","q":"하나"}],
		"body_events":[{"kind":"profile","who":"n2","sex":"female","stage":"child"}]}`)
	two, second := u2Save(t, db, s, 1, `{"entities":[{"id":"n1","name":"라라","type":"person","q":"둘"}]}`)
	mina, girl, lara := first.Names[0].ID, first.Names[1].ID, second.Names[0].ID
	if _, err := db.MergeNames(s.Key, mina, lara); err != nil {
		t.Fatal(err)
	}
	save := func(step string, want int, e ScannedBodyEvent) {
		t.Helper()
		e.Kind, e.Quote = "period_start", "하나"
		saved, err := db.SaveBodyScan(context.Background(), s.Key, memory.ScopeOf(s), BodyScanFound{Events: []ScannedBodyEvent{e}})
		if err != nil || saved.EventsSaved != want {
			t.Fatalf("%s: %+v %v, want %d", step, saved, err, want)
		}
	}
	save("read as someone else", 0, ScannedBodyEvent{JobID: two.ID, Who: lara, Canonical: lara, When: "2026/01/02"})
	save("under the merged name", 1, ScannedBodyEvent{JobID: two.ID, Who: lara, Canonical: mina, When: "2026/01/02"})
	save("the same under her own", 0, ScannedBodyEvent{JobID: two.ID, Who: mina, Canonical: mina, When: "2026/01/02"})

	id, err := db.RecordBodyFact(s.Key, mina, "period_start", "2026/03/01")
	if err != nil {
		t.Fatal(err)
	}
	save("the user's own record", 0, ScannedBodyEvent{JobID: one.ID, Who: mina, Canonical: mina, When: "2026/03/01"})
	save("another day", 1, ScannedBodyEvent{JobID: one.ID, Who: mina, Canonical: mina, When: "2026/02/01"})
	var kept int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM body_events WHERE id=? AND job_id=0 AND day_text='2026/03/01'`, id).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("the user's record changed: %d %v", kept, err)
	}

	tracking := func(who, value string) {
		t.Helper()
		if err := db.SetBodyPerson(s.Key, body.Person{Who: who, Spec: body.DefaultSpec(), Traits: body.Traits{Tracking: value}}); err != nil {
			t.Fatal(err)
		}
	}
	save("a child", 0, ScannedBodyEvent{JobID: one.ID, Who: girl, Canonical: girl, When: "2026/02/01"})
	tracking(girl, "on")
	save("a child the user tracks", 1, ScannedBodyEvent{JobID: one.ID, Who: girl, Canonical: girl, When: "2026/02/01"})
	tracking(mina, "off")
	save("tracking off", 0, ScannedBodyEvent{JobID: one.ID, Who: mina, Canonical: mina, When: "2025/12/01"})
}

func TestBodyScanExplicitOnOverridesProfileExclusions(t *testing.T) {
	rules := bodyScanEligibility{
		profiles: map[string]bodyProfile{"child": {stage: "child"}, "man": {sex: "male"}},
		tracking: map[string]string{},
	}
	for _, who := range []string{"child", "man"} {
		for _, track := range []string{"", "auto", "off", "on"} {
			rules.tracking[who] = track
			if rules.eventBlocked(who) != (track != "on") {
				t.Errorf("%s with tracking %q: blocked=%t", who, track, rules.eventBlocked(who))
			}
		}
	}
}

// A plan has everyone of the story for the events, also who needs no profile,
// including someone whose birth is known but whose current stage is unset.
func TestWave3BodyScanPlanCast(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	s := u2Session(t, db, "chat:W3CAST", "하나", "둘")
	one, items := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"미나","type":"person","q":"하나"},{"id":"n2","name":"다온","type":"person","q":"하나"},{"id":"n3","name":"철수","type":"person","q":"하나"}],
		"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"pregnancy_ended","who":"n1","outcome":"birth","child":"n2"},{"kind":"profile","who":"n3","sex":"male"}]}`)
	plan, err := db.BodyScanPlan(context.Background(), s.Key, memory.ScopeOf(s))
	if err != nil {
		t.Fatal(err)
	}
	cast := map[string]string{}
	for _, m := range plan.Cast {
		cast[m.Who] = fmt.Sprintf("%s %v %d", m.Sex, m.Blocked, len(m.Appearances[one.ID]))
	}
	mina, daon, man := items.Names[0].ID, items.Names[1].ID, items.Names[2].ID
	if len(plan.People) != 0 || len(cast) != 3 || cast[mina] != "female false 1" || cast[daon] != " false 1" || cast[man] != "male true 1" {
		t.Fatalf("people %+v, cast %v", plan.People, cast)
	}
	if len(plan.Births) != 1 || plan.Births[0] != (BodyScanBirth{Who: mina, Child: daon}) || len(plan.Jobs) != 1 || plan.Jobs[0] != one.ID {
		t.Fatalf("births %+v, jobs %v", plan.Births, plan.Jobs)
	}
}
