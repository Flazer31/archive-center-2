package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

// 1.9 W1-B: a person the critic gave no body fact or profile is offered on
// the body screen (available_people) and added by a save of tracking on; the
// tracking reset or off takes her back off.

// a19Get is GET /body's people by id and the people offered to add.
func a19Get(t *testing.T, h http.HandlerFunc, chat string) (map[string]bodyPerson, []store.BodyCandidate) {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/body?chat_id="+chat, nil))
	var v struct {
		People    []bodyPerson          `json:"people"`
		Available []store.BodyCandidate `json:"available_people"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != 200 {
		t.Fatalf("GET body: %d %v %s", rec.Code, err, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"available_people":[`) {
		t.Fatalf("available_people not a list: %s", rec.Body.String())
	}
	out := map[string]bodyPerson{}
	for _, x := range v.People {
		out[x.Who] = x
	}
	return out, v.Available
}

func a19Offered(list []store.BodyCandidate) []string {
	var out []string
	for _, c := range list {
		out = append(out, c.Who)
	}
	return out
}

const a19Entities = `{"id":"n1","name":"리나","type":"person"},{"id":"n2","name":"미도리야","type":"person"},{"id":"n3","name":"바쿠고","type":"person"},` +
	`{"id":"n4","name":"학교","type":"place"},{"id":"n5","name":"검","type":"thing"},{"id":"n6","name":"반 친구들","type":"group"}`

func TestBodyAvailablePeopleAndManualAdd19(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := s6Chat(t, p, db, "A19", a19Entities, `{"kind":"profile","who":"n1","sex":"female"}`)
	rina, midori, bakugo := ids["리나"], ids["미도리야"], ids["바쿠고"]
	if rina == "" || midori == "" || bakugo == "" {
		t.Fatalf("fixture: %v", ids)
	}

	// 1) the people not on the screen are offered: persons only, not 리나
	people, avail := a19Get(t, h, "A19")
	if _, ok := people[rina]; !ok || len(people) != 1 {
		t.Fatalf("screen people: %v", people)
	}
	if got := a19Offered(avail); !slices.Equal(got, []string{midori, bakugo}) {
		t.Fatalf("available %v, want %v", avail, []string{midori, bakugo})
	}
	for _, c := range avail {
		if c.Who == midori && c.Name != "미도리야" {
			t.Fatalf("name shown %+v", c)
		}
	}

	// 2) tracking on, with spec omitted (no cycle setting changed), adds her
	t12Post(t, h, map[string]any{"chat_id": "A19", "who": midori, "traits": body.Traits{Tracking: "on"}, "changed": []string{"tracking"}}, 200)
	people, avail = a19Get(t, h, "A19")
	x, ok := people[midori]
	if !ok || x.Excluded || x.Intensity == nil || x.Traits.Tracking != "on" || x.Sources["tracking"] != "manual" || len(x.Facts) != 0 {
		t.Fatalf("added: %v %+v", ok, x)
	}
	if got := a19Offered(avail); !slices.Equal(got, []string{bakugo}) {
		t.Fatalf("available after the add %v", got)
	}
	kept, err := db.BodyPerson("chat:A19", midori)
	if err != nil || kept.Traits.Tracking != "on" || kept.Intensity == nil || kept.Spec != body.DefaultSpec() {
		t.Fatalf("kept: %+v %v", kept, err)
	}
	st, ok := s6Delivered(t, p, db, "A19")[midori]
	if !ok || st.Excluded || st.Cycle == nil {
		t.Fatalf("delivery: %v %+v", ok, st)
	}
	if lines := t12Delivered(t, p, db, "A19"); !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "미도리야") }) {
		t.Fatalf("delivered lines without her: %q", lines)
	}
	// kept across a reopen: a new pipeline and handler over the same store
	p2 := pipeline.New(db)
	h2 := bodyHandler(p2, db)
	if people, _ := a19Get(t, h2, "A19"); people[midori].Intensity == nil || *people[midori].Intensity != *kept.Intensity {
		t.Fatalf("after reopen: %+v (kept %+v)", people[midori], kept.Intensity)
	}

	// 3) the tracking reset takes her back off the screen and delivery
	t12Post(t, h, map[string]any{"chat_id": "A19", "who": midori, "reset": []string{"tracking"}}, 200)
	people, avail = a19Get(t, h, "A19")
	if _, ok := people[midori]; ok {
		t.Fatalf("still on the screen after the reset: %+v", people[midori])
	}
	if got := a19Offered(avail); !slices.Equal(got, []string{midori, bakugo}) {
		t.Fatalf("available after the reset %v", got)
	}
	if _, ok := s6Delivered(t, p, db, "A19")[midori]; ok {
		t.Fatal("delivered after the reset")
	}

	// 4) settings with tracking off, auto or empty add no one
	for _, tr := range []string{"off", "auto", ""} {
		t12Post(t, h, map[string]any{"chat_id": "A19", "who": bakugo, "spec": body.DefaultSpec(), "traits": body.Traits{Tracking: tr, Feeding: "formula"}, "changed": []string{"tracking", "feeding"}}, 200)
		people, avail = a19Get(t, h, "A19")
		if _, ok := people[bakugo]; ok || !slices.Contains(a19Offered(avail), bakugo) {
			t.Fatalf("tracking %q tracked him: %v %v", tr, people, avail)
		}
		if _, ok := s6Delivered(t, p, db, "A19")[bakugo]; ok {
			t.Fatalf("tracking %q delivered", tr)
		}
	}

	// a spec given must still be valid; a cycle setting changed needs it
	t12Post(t, h, map[string]any{"chat_id": "A19", "who": bakugo, "spec": body.Spec{CycleDays: 1}, "traits": body.Traits{Tracking: "on"}, "changed": []string{"tracking"}}, 400)
	t12Post(t, h, map[string]any{"chat_id": "A19", "who": bakugo, "changed": []string{"cycle_days"}}, 400)
}

func TestBodyAvailablePeopleExcludeAndRestore19(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	const chat = "Exclude19"
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, http.StatusOK)
	ids := s6Chat(t, p, db, chat, a19Entities, `{"kind":"profile","who":"n1","sex":"female"}`)
	manual, automatic := ids["미도리야"], ids["리나"]
	if manual == "" || automatic == "" {
		t.Fatalf("fixture: %v", ids)
	}
	exclude := func(who string, spec body.Spec) {
		t.Helper()
		t12Post(t, h, map[string]any{"chat_id": chat, "who": who, "spec": spec,
			"traits": map[string]string{"tracking": "off"}, "changed": []string{"tracking"}}, http.StatusOK)
	}

	a19On(t, h, chat, manual, http.StatusOK)
	a19Tracked(t, h, p, db, chat, manual, true, "manual add")
	people, _ := a19Get(t, h, chat)
	exclude(manual, people[manual].Spec)
	a19Tracked(t, h, p, db, chat, manual, false, "manual exclude")
	if _, available := a19Get(t, h, chat); !slices.Contains(a19Offered(available), manual) {
		t.Fatalf("excluded manual person not offered: %+v", available)
	}
	a19On(t, h, chat, manual, http.StatusOK)
	a19Tracked(t, h, p, db, chat, manual, true, "manual re-add")

	a19Tracked(t, h, p, db, chat, automatic, true, "auto before exclude")
	exclude(automatic, people[automatic].Spec)
	people, _ = a19Get(t, h, chat)
	if x, ok := people[automatic]; !ok || !x.Excluded || x.Traits.Tracking != "off" || len(x.State.Lines) != 0 {
		t.Fatalf("excluded auto card: found %v, %+v", ok, x)
	}
	if _, ok := s6Delivered(t, p, db, chat)[automatic]; ok {
		t.Fatal("excluded auto person delivered")
	}
	t12Post(t, h, map[string]any{"chat_id": chat, "who": automatic, "spec": people[automatic].Spec, "reset": []string{"tracking"}}, http.StatusOK)
	a19Tracked(t, h, p, db, chat, automatic, true, "auto reset")
	if people, _ := a19Get(t, h, chat); people[automatic].Sources["tracking"] == "manual" {
		t.Fatalf("reset left tracking pinned: %+v", people[automatic])
	}
}

func TestBodyExcludeAndRestoreObservedFact19(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	const chat = "Observed19"
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, http.StatusOK)
	ids := s6Chat(t, p, db, chat, a19Entities, `{"kind":"profile","who":"n1","sex":"female"},`+
		`{"kind":"pregnancy_confirmed","who":"n1","when":"day 100"}`)
	who := ids["리나"]
	assertModeled := func(step string) {
		t.Helper()
		people, _ := a19Get(t, h, chat)
		x, shown := people[who]
		st, delivered := s6Delivered(t, p, db, chat)[who]
		if !shown || x.Excluded || len(x.State.Lines) == 0 || !delivered || st.Excluded ||
			st.Pregnancy == nil || !st.Pregnancy.Observed || st.Tendency == nil {
			t.Fatalf("%s: screen %v %+v, delivery %v %+v", step, shown, x, delivered, st)
		}
	}
	assertModeled("before exclusion")

	t12Post(t, h, map[string]any{"chat_id": chat, "who": who,
		"traits": body.Traits{Tracking: "off"}, "changed": []string{"tracking"}}, http.StatusOK)
	people, _ := a19Get(t, h, chat)
	x, shown := people[who]
	if !shown || !x.Excluded || x.Traits.Tracking != "off" || len(x.State.Lines) != 0 ||
		len(x.Facts) != 1 || x.Facts[0].Kind != "pregnancy_confirmed" {
		t.Fatalf("excluded screen: %v %+v", shown, x)
	}
	st, delivered := s6Delivered(t, p, db, chat)[who]
	if !delivered || !st.Excluded || st.Cycle != nil || st.Tendency != nil ||
		st.Pregnancy == nil || !st.Pregnancy.Observed ||
		len(st.Facts) != 1 || st.Facts[0].Kind != "pregnancy_confirmed" || st.Facts[0].ID != x.Facts[0].ID {
		t.Fatalf("excluded delivery: %v %+v", delivered, st)
	}
	lines := t12Delivered(t, p, db, chat)
	observedLine := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, "pregnancy confirmed") })
	if observedLine < 0 {
		t.Fatalf("excluded delivery missing observed pregnancy: %q", lines)
	}
	if st.Pregnancy.BirthDay.Known() && !strings.Contains(lines[observedLine], "modeled term") {
		t.Fatalf("excluded delivery missing modeled term on observed pregnancy line: %q", lines[observedLine])
	}
	for _, line := range lines {
		if strings.Contains(line, "cycle day") || strings.Contains(line, "body tendency") {
			t.Fatalf("excluded delivery contains cycle or tendency: %q", line)
		}
	}

	t12Post(t, h, map[string]any{"chat_id": chat, "who": who, "reset": []string{"tracking"}}, http.StatusOK)
	assertModeled("after reset")
	lines = t12Delivered(t, p, db, chat)
	if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, "- body tendency "+x.Name+" ") }) {
		t.Fatalf("after reset: delivery missing restored tendency: %q", lines)
	}
}

// merged names are offered once, as the name kept
func TestBodyAvailablePeopleMerged19(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := s6Chat(t, p, db, "A19M", `{"id":"n1","name":"데쿠","type":"person"},{"id":"n2","name":"미도리야","type":"person"},{"id":"n3","name":"교실","type":"place"}`, ``)
	deku, midori := ids["데쿠"], ids["미도리야"]
	if deku == "" || midori == "" {
		t.Fatalf("fixture: %v", ids)
	}
	if _, err := db.MergeNames("chat:A19M", midori, deku); err != nil {
		t.Fatal(err)
	}
	people, avail := a19Get(t, h, "A19M")
	if len(people) != 0 || len(avail) != 1 || avail[0].Who != midori || avail[0].Name != "미도리야" {
		t.Fatalf("merged offered: %v %+v", people, avail)
	}
	// added under the merged-away name: read as the name kept
	t12Post(t, h, map[string]any{"chat_id": "A19M", "who": deku, "spec": body.DefaultSpec(), "traits": body.Traits{Tracking: "on"}, "changed": []string{"tracking"}}, 200)
	people, avail = a19Get(t, h, "A19M")
	if _, ok := people[midori]; !ok || len(people) != 1 || len(avail) != 0 {
		t.Fatalf("merged add: %v %+v", people, avail)
	}
}

// 1.9 W1-Fix-B regressions (review B-04/B-05/B-06/N-04/N-05, N1/N3).

// a19Tracked fails unless who is on the screen tracked (not excluded) and
// delivered, or neither when want is false.
func a19Tracked(t *testing.T, h http.HandlerFunc, p *pipeline.Pipeline, db *store.DB, chat, who string, want bool, step string) {
	t.Helper()
	people, _ := a19Get(t, h, chat)
	x, onScreen := people[who]
	st, delivered := s6Delivered(t, p, db, chat)[who]
	if want && (!onScreen || x.Excluded || x.Intensity == nil || !delivered || st.Excluded) {
		t.Fatalf("%s: %s not tracked: screen %v %+v delivery %v %+v", step, who, onScreen, x, delivered, st)
	}
	if !want && (onScreen || delivered) {
		t.Fatalf("%s: %s still tracked: screen %v %+v delivery %v", step, who, onScreen, x, delivered)
	}
}

// a19On is a save of tracking on alone (spec omitted, as no cycle setting
// is changed).
func a19On(t *testing.T, h http.HandlerFunc, chat, who string, code int) {
	t.Helper()
	t12Post(t, h, map[string]any{"chat_id": chat, "who": who, "spec": body.DefaultSpec(), "traits": body.Traits{Tracking: "on"}, "changed": []string{"tracking"}}, code)
}

// B-04 / N1:a person added by hand is tracked only while the read
// scope holds her: a past detached, a turn set off or rerolled away takes
// her off the screen and delivery, her settings stay kept, and the scope
// holding her again restores her as kept.
func TestBodyManualTrackingFollowsScope19(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	att := attachHandler(p, db, nil)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	past := s6Chat(t, p, db, "S19P", `{"id":"n1","name":"유이","type":"person"}`, ``)
	yui := past["유이"]
	ids := s6Chat(t, p, db, "S19X", `{"id":"n1","name":"리나","type":"person"}`, `{"kind":"profile","who":"n1","sex":"female"}`)
	rina := ids["리나"]
	if yui == "" || rina == "" {
		t.Fatalf("fixture: %v %v", past, ids)
	}
	// another chat's person, not attached: refused
	a19On(t, h, "S19X", yui, 400)
	attCall(t, att, "POST", "/chats/attach", `{"chat_id":"S19X","chats":["S19P"]}`, 200)
	if _, avail := a19Get(t, h, "S19X"); !slices.Contains(a19Offered(avail), yui) {
		t.Fatalf("the attached past's person not offered: %v", avail)
	}
	a19On(t, h, "S19X", yui, 200)
	a19Tracked(t, h, p, db, "S19X", yui, true, "attached")
	first, err := db.BodyPerson("chat:S19X", yui)
	if err != nil || first.Intensity == nil || first.Traits.Tracking != "on" {
		t.Fatalf("kept: %+v %v", first, err)
	}

	// detached: off the screen and delivery, the settings kept
	attCall(t, att, "POST", "/chats/attach", `{"chat_id":"S19X","detach":true}`, 200)
	a19Tracked(t, h, p, db, "S19X", yui, false, "detached")
	a19Tracked(t, h, p, db, "S19X", rina, true, "detached, 리나")
	if _, avail := a19Get(t, h, "S19X"); slices.Contains(a19Offered(avail), yui) {
		t.Fatalf("a detached past's person offered: %v", avail)
	}
	if kept, err := db.BodyPerson("chat:S19X", yui); err != nil || kept.Traits.Tracking != "on" || kept.Intensity == nil || *kept.Intensity != *first.Intensity {
		t.Fatalf("settings not kept while detached: %+v %v", kept, err)
	}
	// and no new tracking on for her while detached
	a19On(t, h, "S19X", yui, 400)

	// attached again: restored as kept
	attCall(t, att, "POST", "/chats/attach", `{"chat_id":"S19X","chats":["S19P"]}`, 200)
	a19Tracked(t, h, p, db, "S19X", yui, true, "attached again")
	if people, _ := a19Get(t, h, "S19X"); *people[yui].Intensity != *first.Intensity {
		t.Fatalf("restored with another draw: %+v vs %+v", people[yui].Intensity, first.Intensity)
	}

	// a turn set off takes her away; on again restores her
	ids = s6Chat(t, p, db, "S19O", `{"id":"n1","name":"하루","type":"person"}`, ``)
	haru := ids["하루"]
	t12Post(t, h, map[string]any{"chat_id": "S19O", "who": haru, "traits": body.Traits{Tracking: "on"}, "changed": []string{"tracking"}}, 200)
	a19Tracked(t, h, p, db, "S19O", haru, true, "own turn")
	setOff := func(off bool) {
		p.WithSession("chat:S19O", func(s *lifecycle.Session) { s.Turns[0].Off = off })
	}
	setOff(true)
	a19Tracked(t, h, p, db, "S19O", haru, false, "turn off")
	setOff(false)
	a19Tracked(t, h, p, db, "S19O", haru, true, "turn on again")

	// rerolled away: the reply that named her is replaced
	rows := []string{memRow(0, "user", "u1", "", "다음"), memRow(1, "char", "a2", "g2", "아무도 없었다")}
	if _, err := p.Process([]observe.Record{attEvent(2, "output", "S19O", rows...)}); err != nil {
		t.Fatal(err)
	}
	a19Tracked(t, h, p, db, "S19O", haru, false, "rerolled")
	if kept, err := db.BodyPerson("chat:S19O", haru); err != nil || kept.Traits.Tracking != "on" {
		t.Fatalf("settings not kept after the reroll: %+v %v", kept, err)
	}
}

// B-05: tracking on for an id that is no person of the chat's scope (no
// name, a place, a thing, a group, another chat's person) is refused and
// keeps nothing; a merged-away name of a person in scope is accepted.
func TestBodyManualTrackingRefusesOthers19(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := s6Chat(t, p, db, "B05", a19Entities, `{"kind":"profile","who":"n1","sex":"female"}`)
	other := s6Chat(t, p, db, "B05O", `{"id":"n1","name":"타인","type":"person"}`, ``)
	if ids["학교"] == "" || ids["검"] == "" || ids["반 친구들"] == "" || other["타인"] == "" {
		t.Fatalf("fixture: %v %v", ids, other)
	}
	for _, who := range []string{"N999999", ids["학교"], ids["검"], ids["반 친구들"], other["타인"]} {
		a19On(t, h, "B05", who, 400)
		// a whole save too
		t12Post(t, h, map[string]any{"chat_id": "B05", "who": who, "spec": body.DefaultSpec(), "traits": body.Traits{Tracking: "on"}}, 400)
		if kept, err := db.BodyPerson("chat:B05", who); err != nil || kept.Traits.Tracking == "on" {
			t.Fatalf("%s kept: %+v %v", who, kept, err)
		}
		a19Tracked(t, h, p, db, "B05", who, false, "refused "+who)
	}
	// a merged-away name of a person in scope reads as the name kept
	midori, bakugo := ids["미도리야"], ids["바쿠고"]
	if _, err := db.MergeNames("chat:B05", midori, bakugo); err != nil {
		t.Fatal(err)
	}
	t12Post(t, h, map[string]any{"chat_id": "B05", "who": bakugo, "traits": body.Traits{Tracking: "on"}, "changed": []string{"tracking"}}, 200)
	a19Tracked(t, h, p, db, "B05", midori, true, "merged-away name")
	if kept, _ := db.BodyPerson("chat:B05", midori); kept.Traits.Tracking != "on" {
		t.Fatalf("not kept under the name kept: %+v", kept)
	}
}

func TestBodyManualTrackingRefusesManualRecordBypass19(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	const chat = "Manual19"
	ids := s6Chat(t, p, db, chat, a19Entities, ``)
	other := s6Chat(t, p, db, "Manual19Other", `{"id":"n1","name":"타인","type":"person"}`, ``)
	if ids["학교"] == "" || other["타인"] == "" {
		t.Fatalf("fixture: %v %v", ids, other)
	}
	for _, who := range []string{"N999999", ids["학교"]} {
		if _, err := db.RecordBodyFact("chat:"+chat, who, "period_start", "Day 1"); err != nil {
			t.Fatalf("record %s: %v", who, err)
		}
		a19On(t, h, chat, who, http.StatusBadRequest)
		if kept, err := db.BodyPerson("chat:"+chat, who); err != nil || kept.Traits.Tracking == "on" {
			t.Fatalf("%s kept: %+v %v", who, kept, err)
		}
	}
	// a person of another chat cannot be given a record here at all
	foreign := other["타인"]
	if _, err := db.RecordBodyFact("chat:"+chat, foreign, "period_start", "Day 1"); !errors.Is(err, store.ErrBodyFact) {
		t.Fatalf("record foreign %s: err=%v, want ErrBodyFact", foreign, err)
	}
	a19On(t, h, chat, foreign, http.StatusBadRequest)
	if kept, err := db.BodyPerson("chat:"+chat, foreign); err != nil || kept.Traits.Tracking == "on" {
		t.Fatalf("%s kept: %+v %v", foreign, kept, err)
	}
}

// B-06: a spec given is a whole valid one even when the edit reads none of
// it; omitted, it is refused only when the save reads it.
func TestBodyPersonSpecGivenOrOmitted19(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := s6Chat(t, p, db, "B06", a19Entities, `{"kind":"profile","who":"n1","sex":"female"}`)
	midori := ids["미도리야"]
	post := func(spec string, code int, rest string) {
		t.Helper()
		req := `{"chat_id":"B06","who":"` + midori + `"`
		if spec != "" {
			req += `,"spec":` + spec
		}
		bodyCall(t, h, "POST", "/body/person", req+rest+`}`, code)
	}
	on := `,"traits":{"tracking":"on"},"changed":["tracking"]`
	for _, spec := range []string{`{}`, `null`, ` null `, `{"cycle_days":0}`, `{"cycle_days":1}`, `[]`, `"x"`} {
		post(spec, 400, on)
	}
	if kept, _ := db.BodyPerson("chat:B06", midori); kept.Traits.Tracking == "on" {
		t.Fatalf("a refused spec kept the tracking: %+v", kept)
	}
	post("", 400, `,"changed":["cycle_days"]`)   // the cycle setting changed needs it
	post("", 400, `,"traits":{"tracking":"on"}`) // a whole save needs it
	post("", 400, ``)
	post("", 200, on)
	spec := body.DefaultSpec()
	spec.CycleDays = 31
	b, _ := json.Marshal(spec)
	post(string(b), 200, `,"changed":["cycle_days"]`)
	if kept, _ := db.BodyPerson("chat:B06", midori); kept.Traits.Tracking != "on" || kept.Spec.CycleDays != 31 {
		t.Fatalf("kept: %+v", kept)
	}
}

// N-04: both names of a merge keep settings rows; a save under the
// merged-away name is kept under the name kept, the one GET and delivery
// read.
func TestBodyMergedOwnerBothRows19(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := s6Chat(t, p, db, "N04", `{"id":"n1","name":"아카","type":"person"},{"id":"n2","name":"비타","type":"person"}`, ``)
	a, b := ids["아카"], ids["비타"]
	if a == "" || b == "" {
		t.Fatalf("fixture: %v", ids)
	}
	if err := db.SetBodyPerson("chat:N04", body.Person{Who: a, Spec: body.DefaultSpec(), Traits: body.Traits{Tracking: "off"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetBodyPerson("chat:N04", body.Person{Who: b, Spec: body.DefaultSpec(), Traits: body.Traits{Feeding: "formula"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MergeNames("chat:N04", a, b); err != nil {
		t.Fatal(err)
	}
	a19On(t, h, "N04", b, 200)
	if kept, err := db.BodyPerson("chat:N04", a); err != nil || kept.Traits.Tracking != "on" {
		t.Fatalf("the name kept not updated: %+v %v", kept, err)
	}
	if kept, err := db.BodyPerson("chat:N04", b); err != nil || kept.Traits.Tracking == "on" || kept.Traits.Feeding != "formula" {
		t.Fatalf("the merged-away row written: %+v %v", kept, err)
	}
	a19Tracked(t, h, p, db, "N04", a, true, "merged save")
	if people, _ := a19Get(t, h, "N04"); people[a].Traits.Tracking != "on" || people[a].Sources["tracking"] != "manual" {
		t.Fatalf("screen: %+v", people[a])
	}
}

// N3 / N-05:a person whose latest profile states a child is not
// offered to add by hand; a girl child is on the screen excluded, never
// offered; a man, a person with no profile and a child stated grown up are
// offered.
func TestBodyAvailableExcludesChildren19(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := s6Chat(t, p, db, "N05",
		`{"id":"n1","name":"아이","type":"person"},{"id":"n2","name":"소년","type":"person"},{"id":"n3","name":"소녀","type":"person"},`+
			`{"id":"n4","name":"하루","type":"person"},{"id":"n5","name":"켄","type":"person"},{"id":"n6","name":"자란 아이","type":"person"}`,
		`{"kind":"profile","who":"n1","stage":"child"},{"kind":"profile","who":"n2","sex":"male","stage":"child"},{"kind":"profile","who":"n3","sex":"female","stage":"child"},`+
			`{"kind":"profile","who":"n5","sex":"male"},{"kind":"profile","who":"n6","stage":"child"},{"kind":"profile","who":"n6","stage":"adult"}`)
	kid, boy, girl, haru, ken, grown := ids["아이"], ids["소년"], ids["소녀"], ids["하루"], ids["켄"], ids["자란 아이"]
	if kid == "" || boy == "" || girl == "" || haru == "" || ken == "" || grown == "" {
		t.Fatalf("fixture: %v", ids)
	}
	people, avail := a19Get(t, h, "N05")
	if got := a19Offered(avail); !slices.Equal(got, []string{haru, ken, grown}) {
		t.Fatalf("available %v, want %v (아이 %s 소년 %s)", got, []string{haru, ken, grown}, kid, boy)
	}
	if x, ok := people[girl]; !ok || !x.Excluded {
		t.Fatalf("the girl child on the screen: %v %+v", ok, x)
	}
}
