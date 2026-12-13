package store

import (
	"reflect"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// c18Turn is turn n of a chat, on a calendar day when date is given.
func c18Turn(chat string, n int, date string) memory.Source {
	s := memory.Source{Session: chat, Turn: n, Responses: []memory.SourceResponse{{Seq: 1, Data: "장면"}}}
	if date != "" {
		s.Dates = map[string]string{"clock": date}
	}
	return s
}

// c18Birth saves the RP2-P3 story: T1 엄마 (a woman) gives birth to 하은
// (a girl), the birth's when and scope as given; T2 is later. It returns the
// name ids by name and the two turns.
func c18Birth(t *testing.T, db *DB, chat, d1, d2, when, scope, extraT1 string) (map[string]string, []memory.Source) {
	t.Helper()
	if err := db.SetBodyTracking(body.Toggles{Cycle: true, Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	t1 := c18Turn(chat, 1, d1)
	birth := `{"kind":"pregnancy_ended","who":"n1","outcome":"birth","child":"n2","visibility":"public"`
	if when != "" {
		birth += `,"when":"` + when + `"`
	}
	if scope != "" {
		birth += `,"scope":"` + scope + `"`
	}
	birth += `}`
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"엄마"},{"id":"n2","name":"하은"},{"id":"n3","name":"소녀"}],`+
		`"memories":[{"id":"m1","kind":"event","body":"아이가 태어났다","q":"장면"}],`+
		`"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"profile","who":"n2","sex":"female"},`+birth+extraT1+`]}`)
	_, ids := p17Names(it)
	if ids["엄마"] == "" || ids["하은"] == "" {
		t.Fatalf("saved T1: %+v", it)
	}
	t2 := c18Turn(chat, 2, d2)
	a24Save(t, db, t2, `{"memories":[{"id":"m1","kind":"event","body":"아침","q":"장면"}]}`)
	return ids, []memory.Source{t1, t2}
}

func c18States(t *testing.T, db *DB, turns ...memory.Source) map[string]body.State {
	t.Helper()
	var scope []memory.ScopedTurn
	for _, s := range turns {
		scope = append(scope, memory.ScopedTurn{Source: s, Confirmed: true})
	}
	states, err := db.BodyStates(turns[0].Session, scope)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]body.State{}
	for _, s := range states {
		out[s.Who] = s
	}
	return out
}

func c18Settings(t *testing.T, db *DB, chat, who string) (string, bool) {
	t.Helper()
	var raw string
	err := db.sql.QueryRow(`SELECT spec FROM body_settings WHERE session_key=? AND who=?`, chat, who).Scan(&raw)
	if err != nil {
		return "", false
	}
	return raw, true
}

// T7 (RP2-P3): a newborn girl is not tracked: no state, no settings kept,
// and a model start a 1.7 read kept for her is left as kept and not read.
func TestBodyChild18NewbornExcluded(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c18-t7"
	ids, turns := c18Birth(t, db, chat, "2027/10/12", "2027/12/03", "", "", "")
	haeun, mom := ids["하은"], ids["엄마"]
	states := c18States(t, db, turns...)
	if _, ok := states[haeun]; ok || len(states) != 1 {
		t.Fatalf("하은 tracked: %+v", states)
	}
	m, ok := states[mom]
	if !ok || len(m.Births) != 1 || m.Births[0].Child != haeun {
		t.Fatalf("the mother keeps the birth: %+v", m)
	}
	if _, ok := c18Settings(t, db, chat, haeun); ok {
		t.Fatal("settings kept for 하은")
	}
	// a model start and intensity a 1.7 read kept for her: ignored, not deleted (A4)
	in := body.Intensity{Cramps: 1, PMS: 1, Nausea: 1, Discomfort: 1, Recovery: 2}
	if err := db.SetBodyPerson(chat, body.Person{Who: haeun, Spec: body.DefaultSpec(), Ref: body.DayOf("2027/11/20"), Intensity: &in}); err != nil {
		t.Fatal(err)
	}
	before, _ := c18Settings(t, db, chat, haeun)
	states = c18States(t, db, turns...)
	if _, ok := states[haeun]; ok || len(states) != 1 {
		t.Fatalf("하은 tracked with a 1.7 model start: %+v", states)
	}
	if after, ok := c18Settings(t, db, chat, haeun); !ok || after != before {
		t.Fatalf("1.7 settings changed:\n%s\n%s", before, after)
	}
}

// T8: a story-born child is tracked again by her own period start, a
// profile's stage adult or the screen's tracking on.
func TestBodyChild18UnblockOwnPeriod(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c18-own"
	ids, turns := c18Birth(t, db, chat, "2027/10/12", "2027/12/03", "", "", "")
	haeun := ids["하은"]
	t3 := c18Turn(chat, 3, "2040/05/01")
	a24Save(t, db, t3, `{"body_events":[{"kind":"period_start","who":"`+haeun+`"}]}`)
	st, ok := c18States(t, db, append(turns, t3)...)[haeun]
	if !ok || st.Excluded || st.Cycle == nil || st.RefKind != "observed_period_start" {
		t.Fatalf("own period start: %+v", st)
	}
	// a period start dated after now does not unblock her
	t4 := c18Turn(chat, 4, "2041/01/01")
	a24Save(t, db, t4, `{"body_events":[{"kind":"period_start","who":"`+haeun+`","when":"2042/01/01"}]}`)
	// (she has an event, a future one: a state with her facts only)
	if st, ok := c18States(t, db, append(turns, t4)...)[haeun]; !ok || !st.Excluded || st.Cycle != nil || st.Tendency != nil {
		t.Fatalf("a future period start unblocked her: %v %+v", ok, st)
	}
}

func TestBodyChild18UnblockStageAdult(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c18-adult"
	ids, turns := c18Birth(t, db, chat, "2027/10/12", "2027/12/03", "", "", "")
	haeun := ids["하은"]
	t3 := c18Turn(chat, 3, "2045/01/01")
	a24Save(t, db, t3, `{"body_events":[{"kind":"profile","who":"`+haeun+`","stage":"adult"}]}`)
	st, ok := c18States(t, db, append(turns, t3)...)[haeun]
	if !ok || st.Excluded || st.Cycle == nil {
		t.Fatalf("stage adult: %+v", st)
	}
	if _, ok := c18Settings(t, db, chat, haeun); !ok {
		t.Fatal("no settings kept once tracked")
	}
}

func TestBodyChild18UnblockTrackingOn(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c18-on"
	ids, turns := c18Birth(t, db, chat, "2027/10/12", "2027/12/03", "", "", "")
	haeun := ids["하은"]
	tr := body.Traits{Tracking: "on", Pinned: []string{"tracking"}}
	if err := db.SetBodyPerson(chat, body.Person{Who: haeun, Spec: body.DefaultSpec(), Traits: tr}); err != nil {
		t.Fatal(err)
	}
	st, ok := c18States(t, db, turns...)[haeun]
	if !ok || st.Excluded || st.Cycle == nil {
		t.Fatalf("tracking on: %+v", st)
	}
	p, err := db.BodyPerson(chat, haeun)
	if err != nil || !reflect.DeepEqual(p.Traits, tr) || p.Intensity == nil || !p.Ref.Known() {
		t.Fatalf("kept after the read: %+v %v", p, err)
	}
	// tracking off: never tracked, a grown woman too
	if err := db.SetBodyPerson(chat, body.Person{Who: ids["엄마"], Spec: body.DefaultSpec(), Traits: body.Traits{Tracking: "off"}}); err != nil {
		t.Fatal(err)
	}
	m, ok := c18States(t, db, turns...)[ids["엄마"]]
	if !ok || !m.Excluded || m.Tendency != nil || m.Cycle != nil || len(m.Births) != 1 {
		t.Fatalf("tracking off keeps her facts only: %+v", m)
	}
}

// A2: a profile's stage child keeps her facts only, her own period start
// observed too: no cycle, no tendency, no conception drawn or kept.
func TestBodyChild18StageChildSafety(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c18-stage"
	ids, turns := c18Birth(t, db, chat, "2027/10/12", "2027/12/03", "", "",
		`,{"kind":"profile","who":"n3","sex":"female","stage":"child"},{"kind":"period_start","who":"n3","when":"2027/10/01"},`+
			`{"kind":"conception_exposure","who":"n3","exposure":{"classification":"potentially_conceiving","partner_compatibility":"compatible","contraception":"none"}}`)
	girl := ids["소녀"]
	// the people modeled (read with the toggles on): a child never is, so
	// her exposure never reaches the conception model even in memory
	modeled := map[string]int{}
	orig := assessBody
	assessBody = func(on body.Toggles, seed string, p body.Person, recs []body.Record, now body.Day) (body.State, body.Day, map[int64]body.Exposure) {
		if on.Any() {
			modeled[p.Who]++
		}
		return orig(on, seed, p, recs, now)
	}
	t.Cleanup(func() { assessBody = orig })
	st, ok := c18States(t, db, turns...)[girl]
	if !ok || !st.Excluded || st.Tendency != nil || st.Cycle != nil || st.Pregnancy != nil || len(st.Facts) != 2 {
		t.Fatalf("stage child: %+v", st)
	}
	if modeled[girl] != 0 || modeled[ids["엄마"]] == 0 {
		t.Fatalf("modeled reads: %v (child %s)", modeled, girl)
	}
	if _, ok := c18Settings(t, db, chat, girl); ok {
		t.Fatal("settings kept for a child")
	}
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM body_events WHERE session_key=? AND kind='conception_exposure' AND result IS NOT NULL`, chat).Scan(&n); err != nil || n != 0 {
		t.Fatalf("conception drawn for a child: %d %v", n, err)
	}
	// the screen's tracking on unblocks her (a wrong stage is fixed there)
	if err := db.SetBodyPerson(chat, body.Person{Who: girl, Spec: body.DefaultSpec(), Traits: body.Traits{Tracking: "on"}}); err != nil {
		t.Fatal(err)
	}
	// the unprotected exposure on cycle day 12 may now conceive; a pregnancy
	// replaces her cycle, so either one shows she is tracked
	if st := c18States(t, db, turns...)[girl]; st.Excluded || (st.Cycle == nil && st.Pregnancy == nil) || st.Tendency == nil {
		t.Fatalf("tracking on over stage child: %+v", st)
	}
	if modeled[girl] == 0 {
		t.Fatal("tracked: not modeled")
	}
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM body_events WHERE session_key=? AND kind='conception_exposure' AND result IS NOT NULL`, chat).Scan(&n); err != nil || n == 0 {
		t.Fatalf("no conception drawn once tracked: %d %v", n, err)
	}
}

// A birth dated after now, or a flashback's, makes no child; a birth with
// no date does (D2).
func TestBodyChild18FutureBirth(t *testing.T) {
	db := testDB(t)
	ids, turns := c18Birth(t, db, "chat:c18-future", "2027/10/12", "2027/12/03", "2028/03/01", "", "")
	if st, ok := c18States(t, db, turns...)[ids["하은"]]; !ok || st.Excluded {
		t.Fatalf("future birth excluded her: %+v", st)
	}
}

func TestBodyChild18FlashbackBirth(t *testing.T) {
	db := testDB(t)
	ids, turns := c18Birth(t, db, "chat:c18-flash", "2027/10/12", "2027/12/03", "", "flashback", "")
	if st, ok := c18States(t, db, turns...)[ids["하은"]]; !ok || st.Excluded {
		t.Fatalf("flashback birth excluded her: %+v", st)
	}
}

func TestBodyChild18UndatedBirth(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c18-undated"
	ids, turns := c18Birth(t, db, chat, "", "", "", "", "")
	states := c18States(t, db, turns...)
	if _, ok := states[ids["하은"]]; ok {
		t.Fatalf("undated birth: 하은 tracked: %+v", states)
	}
	if m, ok := states[ids["엄마"]]; !ok || len(m.Births) != 1 {
		t.Fatalf("mother: %+v", states)
	}
	if _, ok := c18Settings(t, db, chat, ids["하은"]); ok {
		t.Fatal("settings kept for 하은")
	}
}

// A3: the traits are kept with the settings; a save without traits, model
// start or intensity keeps each of them, a save with traits replaces them.
func TestBodyChild18TraitsRoundTrip(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c18-traits"
	spec := body.DefaultSpec()
	in := body.Intensity{Cramps: 3, PMS: 1, Nausea: 2, Discomfort: 0, Recovery: 3}
	ref := body.DayOf("2027/01/05")
	tr := body.Traits{Fertility: "subfertile", Fragility: "mild", Complications: "on", Feeding: "formula", Tracking: "on", Pinned: []string{"fertility", "cramps"}}
	if !tr.Valid() || (body.Traits{Fertility: "barren"}).Valid() || (body.Traits{Pinned: []string{"nope"}}).Valid() {
		t.Fatal("Valid")
	}
	if err := db.SetBodyPerson(chat, body.Person{Who: "N9", Spec: spec, Ref: ref, Intensity: &in, Traits: tr}); err != nil {
		t.Fatal(err)
	}
	spec2 := spec
	spec2.CycleDays = 30
	if err := db.SetBodyPerson(chat, body.Person{Who: "N9", Spec: spec2}); err != nil {
		t.Fatal(err)
	}
	p, err := db.BodyPerson(chat, "N9")
	if err != nil || p.Spec != spec2 || p.Ref != ref || p.Intensity == nil || *p.Intensity != in || !reflect.DeepEqual(p.Traits, tr) {
		t.Fatalf("partial save: %+v %v", p, err)
	}
	tr2 := body.Traits{Tracking: "auto"}
	if err := db.SetBodyPerson(chat, body.Person{Who: "N9", Spec: spec2, Traits: tr2}); err != nil {
		t.Fatal(err)
	}
	p, _ = db.BodyPerson(chat, "N9")
	if !reflect.DeepEqual(p.Traits, tr2) || p.Ref != ref || *p.Intensity != in {
		t.Fatalf("traits replaced: %+v", p)
	}
	// the last pin alone (no value): a save with the pins omitted keeps it,
	// one with an empty pin list clears it
	pin := body.Traits{Pinned: []string{"fertility"}}
	if err := db.SetBodyPerson(chat, body.Person{Who: "N9", Spec: spec2, Traits: pin}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetBodyPerson(chat, body.Person{Who: "N9", Spec: spec2}); err != nil {
		t.Fatal(err)
	}
	if p, _ = db.BodyPerson(chat, "N9"); !reflect.DeepEqual(p.Traits, pin) {
		t.Fatalf("pin omitted: %+v", p.Traits)
	}
	if err := db.SetBodyPerson(chat, body.Person{Who: "N9", Spec: spec2, Traits: body.Traits{Pinned: []string{}}}); err != nil {
		t.Fatal(err)
	}
	if p, _ = db.BodyPerson(chat, "N9"); !p.Traits.IsZero() || p.Ref != ref || *p.Intensity != in {
		t.Fatalf("last pin not cleared: %+v", p)
	}
	if raw, _ := c18Settings(t, db, chat, "N9"); strings.Contains(raw, "traits") {
		t.Fatalf("cleared traits written: %s", raw)
	}
	// a row kept before 1.8 has no traits and reads as none
	if _, err := db.sql.Exec(`INSERT INTO body_settings (session_key, who, spec) VALUES (?,?,?)`, chat, "N8", `{"spec":{"cycle_days":28},"ref":{"Axis":"","N":0}}`); err != nil {
		t.Fatal(err)
	}
	if p, err := db.BodyPerson(chat, "N8"); err != nil || !p.Traits.IsZero() {
		t.Fatalf("1.7 row: %+v %v", p, err)
	}
	// no traits: none written (a 1.7 row's shape is kept)
	if err := db.SetBodyPerson(chat, body.Person{Who: "N7", Spec: spec}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := c18Settings(t, db, chat, "N7"); strings.Contains(raw, "traits") {
		t.Fatalf("empty traits written: %s", raw)
	}
}
