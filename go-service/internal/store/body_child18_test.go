package store

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestFrontCutReenabledReplyReload(t *testing.T) {
	db := testDB(t)
	s := lifecycle.NewSession("chat:cut-off")
	user := lifecycle.Row{ChatID: "u", Role: "user", Data: "question", Disabled: "true"}
	reply := lifecycle.Row{Index: 1, ChatID: "a", Role: "char", Data: "answer", Disabled: "true"}
	apply := func(rows ...lifecycle.Row) {
		t.Helper()
		s.Apply(lifecycle.Snapshot{SessionKey: s.Key, Source: lifecycle.SourceLoad, Rows: rows, TargetIndex: -1})
		if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
			t.Fatal(err)
		}
		loaded, ok, err := db.LoadSession(s.Key)
		if err != nil || !ok {
			t.Fatalf("reload: found=%v err=%v", ok, err)
		}
		s = loaded
	}
	apply(user, reply)
	if !s.ActiveTurns()[0].Off {
		t.Fatal("both disabled rows should reload as off")
	}
	reply.Index = 0
	apply(reply)
	reply.Disabled = ""
	apply(reply)
	turn := s.ActiveTurns()[0]
	if turn.Off || turn.Responses[0].Off || !turn.Members[0].Off {
		t.Fatalf("restored turn marks did not survive reload: %+v", turn)
	}
}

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

// 1.10 (RP v3 S4-P10): a person read as a born child by name and time though
// the critic kept her apart from the birth's child. The rule alone.
func TestNewbornNamesakesRule(t *testing.T) {
	// mother M: pregnancy confirmed on turn 30, birth of C on turn 43
	evs := []bodyTurnEvent{
		{who: "M", kind: "conception_exposure", turn: 5}, // an earlier pregnancy's
		{who: "M", kind: "pregnancy_ended", outcome: "birth", child: "OLD", turn: 20},
		{who: "M", kind: "pregnancy_confirmed", turn: 30},
		{who: "M", kind: "pregnancy_ended", outcome: "birth", child: "C", turn: 43},
		{who: "M", kind: "child_named", child: "C", turn: 43},
	}
	spans := bodyBirthSpans(evs)
	if len(spans) != 2 || spans[1] != (bodyBirthSpan{child: "C", mother: "M", birthTurn: 43, pregnancyTurn: 30}) {
		t.Fatalf("spans %+v", spans)
	}
	base := func() bodyNamesakeFacts {
		return bodyNamesakeFacts{
			names:     map[string]string{"C": "백하늬", "OLD": "백두리", "X": "하늬", "M": "소율"},
			firstTurn: map[string]int{"X": 36},
			stage:     map[string]string{}, repro: map[string]bool{}, trackingOn: map[string]bool{},
		}
	}
	for _, tc := range []struct {
		name string
		edit func(f *bodyNamesakeFacts)
		want bool
	}{
		{"named during the pregnancy (S4-P10)", func(*bodyNamesakeFacts) {}, true},
		{"named on the pregnancy's turn", func(f *bodyNamesakeFacts) { f.firstTurn["X"] = 30 }, true},
		{"named after the birth", func(f *bodyNamesakeFacts) { f.firstTurn["X"] = 50 }, true},
		{"unrelated adult before the pregnancy", func(f *bodyNamesakeFacts) { f.firstTurn["X"] = 29 }, false},
		{"stage adult", func(f *bodyNamesakeFacts) { f.stage["X"] = "adult" }, false},
		{"stage child", func(f *bodyNamesakeFacts) { f.stage["X"] = "child" }, true},
		{"1-rune name", func(f *bodyNamesakeFacts) { f.names["X"] = "늬" }, false},
		{"3-rune prefix", func(f *bodyNamesakeFacts) { f.names["C"] = "남궁백하늬" }, false},
		{"2-rune prefix", func(f *bodyNamesakeFacts) { f.names["C"] = "남궁하늬" }, true},
		{"same name, no prefix", func(f *bodyNamesakeFacts) { f.names["X"] = "백하늬" }, false},
		{"other name", func(f *bodyNamesakeFacts) { f.names["X"] = "하은" }, false},
		{"unknown chronology", func(f *bodyNamesakeFacts) { delete(f.firstTurn, "X") }, false},
		{"own period start", func(f *bodyNamesakeFacts) { f.repro["X"] = true }, false},
		{"tracking on", func(f *bodyNamesakeFacts) { f.trackingOn["X"] = true }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := base()
			tc.edit(&f)
			got := newbornNamesakes(spans, []string{"X", "C", "M"}, f)
			if got["X"] != tc.want || got["C"] || got["M"] {
				t.Fatalf("namesakes %v, want X=%v", got, tc.want)
			}
		})
	}
	// no pregnancy recorded: the birth's turn is the earliest
	noPregnancy := bodyBirthSpans([]bodyTurnEvent{{who: "M", kind: "pregnancy_ended", outcome: "birth", child: "C", turn: 43}})
	f := base()
	if newbornNamesakes(noPregnancy, []string{"X"}, f)["X"] {
		t.Fatal("named before a birth with no pregnancy recorded")
	}
	f.firstTurn["X"] = 43
	if !newbornNamesakes(noPregnancy, []string{"X"}, f)["X"] {
		t.Fatal("named at the birth")
	}
	// a later child_named reads the mother's latest birth on or before it
	later := bodyBirthSpans([]bodyTurnEvent{
		{who: "M", kind: "pregnancy_confirmed", turn: 30},
		{who: "M", kind: "pregnancy_ended", outcome: "birth", turn: 43},
		{who: "M", kind: "child_named", child: "C", turn: 47},
	})
	if len(later) != 1 || later[0] != (bodyBirthSpan{child: "C", mother: "M", birthTurn: 43, pregnancyTurn: 30}) {
		t.Fatalf("later child_named spans %+v", later)
	}
	// a birth recorded here (no turn) gives no span
	if s := bodyBirthSpans([]bodyTurnEvent{{who: "M", kind: "pregnancy_ended", outcome: "birth", child: "C"}}); len(s) != 0 {
		t.Fatalf("turnless birth spans %+v", s)
	}
}

// c110Story saves RP v3 S4-P10's shape: T1 소율 (a woman); T2 her pregnancy
// confirmed; T3 백하늬 born to her (a child profile, the birth, her name);
// T4 later. A woman named who (her profile extra fields given) is created on
// turn at (1-4); childT is the turn of child_named (3, or later: the birth
// then names no child). It returns the ids by name and the turns.
func c110Story(t *testing.T, db *DB, chat, who string, at int, extra string, childT int) (map[string]string, []memory.Source) {
	t.Helper()
	if err := db.SetBodyTracking(body.Toggles{Cycle: true, Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	dates := []string{"2027/01/10", "2027/03/01", "2027/10/12", "2027/12/03"}
	ids := map[string]string{}
	var turns []memory.Source
	for n := 1; n <= 4; n++ {
		src := c18Turn(chat, n, dates[n-1])
		var ents, evs []string
		if n == at {
			ents = append(ents, `{"id":"h","name":"`+who+`","type":"person"}`)
			evs = append(evs, `{"kind":"profile","who":"h","sex":"female"`+extra+`}`)
		}
		switch n {
		case 1:
			ents = append(ents, `{"id":"m","name":"소율","type":"person"}`)
			evs = append(evs, `{"kind":"profile","who":"m","sex":"female"}`)
		case 2:
			evs = append(evs, `{"kind":"pregnancy_confirmed","who":"`+ids["소율"]+`"}`)
		case 3:
			ents = append(ents, `{"id":"c","name":"백하늬","type":"person"}`)
			evs = append(evs, `{"kind":"profile","who":"c","sex":"female","stage":"child"}`)
			if childT == 3 {
				evs = append(evs, `{"kind":"pregnancy_ended","who":"`+ids["소율"]+`","outcome":"birth","child":"c","visibility":"public"}`,
					`{"kind":"child_named","who":"`+ids["소율"]+`","child":"c"}`)
			} else {
				evs = append(evs, `{"kind":"pregnancy_ended","who":"`+ids["소율"]+`","outcome":"birth","visibility":"public"}`)
			}
		}
		if n == childT && n != 3 {
			evs = append(evs, `{"kind":"child_named","who":"`+ids["소율"]+`","child":"`+ids["백하늬"]+`"}`)
		}
		raw := `{"entities":[` + strings.Join(ents, ",") + `],"memories":[{"id":"m1","kind":"event","body":"장면","q":"장면"}],"body_events":[` + strings.Join(evs, ",") + `]}`
		_, it, _ := a24Save(t, db, src, raw)
		_, got := p17Names(it)
		for name, id := range got {
			ids[name] = id
		}
		turns = append(turns, src)
	}
	if ids["소율"] == "" || ids["백하늬"] == "" || ids[who] == "" {
		t.Fatalf("saved names %v", ids)
	}
	return ids, turns
}

func c110Screen(t *testing.T, db *DB, turns ...memory.Source) map[string]body.State {
	t.Helper()
	var scope []memory.ScopedTurn
	for _, s := range turns {
		scope = append(scope, memory.ScopedTurn{Source: s, Confirmed: true})
	}
	states, err := db.BodyScreenStates(turns[0].Session, scope)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]body.State{}
	for _, s := range states {
		out[s.Who] = s
	}
	return out
}

func TestBodyBirthSpansAssignEachUnnamedBirthOnce(t *testing.T) {
	got := bodyBirthSpans([]bodyTurnEvent{
		{who: "M", kind: "pregnancy_ended", outcome: "birth", turn: 4},
		{who: "M", kind: "conception_exposure", turn: 5},
		{who: "M", kind: "conception_exposure", turn: 6},
		{who: "M", kind: "pregnancy_ended", outcome: "birth", turn: 8},
		{who: "M", kind: "child_named", child: "C2", turn: 9},
		{who: "M", kind: "child_named", child: "C2", turn: 10},
		{who: "M", kind: "child_named", child: "C1", turn: 11},
		{who: "M", kind: "child_named", child: "Orphan", turn: 12},
		{who: "M", kind: "pregnancy_ended", outcome: "birth", turn: 13},
	})
	want := []bodyBirthSpan{
		{mother: "M", child: "C1", birthTurn: 4},
		{mother: "M", child: "C2", birthTurn: 8, pregnancyTurn: 6},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("birth spans = %+v, want %+v", got, want)
	}
}

func TestBodyNewbornNamesakeNeedsReachedBirth(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Cycle: true}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, birth string }{
		{"orphan", ""},
		{"unreached", `,{"kind":"pregnancy_ended","who":"m","outcome":"birth","child":"c","when":"2027/12/01"}`},
		{"early exposure", `,{"kind":"pregnancy_ended","who":"m","outcome":"birth","child":"c"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := "chat:needs-birth-" + strings.ReplaceAll(tc.name, " ", "-")
			first := c18Turn(chat, 1, "2027/01/01")
			_, items, _ := a24Save(t, db, first, `{"entities":[{"id":"m","name":"소율"},{"id":"h","name":"하늬"}],
				"body_events":[{"kind":"profile","who":"h","sex":"female"},{"kind":"conception_exposure","who":"m"}]}`)
			_, ids := p17Names(items)
			confirm := ""
			if tc.name == "early exposure" {
				confirm = `,{"kind":"pregnancy_confirmed","who":"m"}`
			}
			last := c18Turn(chat, 2, "2027/04/01")
			events := `{"kind":"child_named","who":"m","child":"c"}` + confirm + tc.birth
			events = strings.ReplaceAll(events, `"who":"m"`, `"who":"`+ids["소율"]+`"`)
			a24Save(t, db, last, `{"entities":[{"id":"c","name":"백하늬"}],"body_events":[`+events+`]}`)
			if _, ok := c18States(t, db, first, last)[ids["하늬"]]; !ok {
				t.Fatal("unrelated 하늬 was excluded")
			}
		})
	}
}

// The exact S4-P10 repro: 하늬, named during her mother's pregnancy under an
// id of her own, is the newborn 백하늬: never given a cycle (delivery leaves
// her out, the screen lists her excluded); the mother keeps the birth.
func TestBodyNewbornNamesakeExcluded(t *testing.T) {
	db := testDB(t)
	for i, tc := range []struct {
		name   string
		at     int
		childT int
	}{{"S4-P10 named during the pregnancy", 2, 3}, {"named after the birth", 4, 3}, {"later child_named", 2, 4}} {
		t.Run(tc.name, func(t *testing.T) {
			chat := "chat:nb-ex-" + strconv.Itoa(i)
			ids, turns := c110Story(t, db, chat, "하늬", tc.at, "", tc.childT)
			haneul, baby, mom := ids["하늬"], ids["백하늬"], ids["소율"]
			states := c18States(t, db, turns...)
			if st, ok := states[haneul]; ok {
				t.Fatalf("하늬 delivered with a body: %+v", st)
			}
			if _, ok := states[baby]; ok {
				t.Fatal("백하늬 delivered")
			}
			if m, ok := states[mom]; !ok || len(m.Births) != 1 || m.Births[0].Child != baby {
				t.Fatalf("the mother keeps the birth: %+v", m)
			}
			if st, ok := c110Screen(t, db, turns...)[haneul]; !ok || !st.Excluded || st.Cycle != nil || st.Tendency != nil {
				t.Fatalf("screen 하늬: %v %+v", ok, st)
			}
			if _, ok := c18Settings(t, db, chat, haneul); ok {
				t.Fatal("settings kept for 하늬")
			}
		})
	}
}

// Not the newborn: a woman of the story before the pregnancy, an adult's
// profile, a 1-rune name, or tracking turned on (a 3-rune prefix and an
// unknown first turn: TestNewbornNamesakesRule).
func TestBodyNewbornNamesakeKept(t *testing.T) {
	db := testDB(t)
	for i, tc := range []struct {
		name, who, extra string
		at               int
		on               bool
	}{
		{"unrelated adult before the pregnancy", "하늬", "", 1, false},
		{"stage adult", "하늬", `,"stage":"adult"`, 2, false},
		{"1-rune suffix", "늬", "", 2, false},
		{"tracking on", "하늬", "", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := "chat:nb-kept-" + strconv.Itoa(i)
			ids, turns := c110Story(t, db, chat, tc.who, tc.at, tc.extra, 3)
			who := ids[tc.who]
			if tc.on {
				if err := db.SetBodyPerson(chat, body.Person{Who: who, Spec: body.DefaultSpec(), Traits: body.Traits{Tracking: "on"}}); err != nil {
					t.Fatal(err)
				}
			}
			st, ok := c18States(t, db, turns...)[who]
			if !ok || st.Excluded || (st.Cycle == nil && st.Pregnancy == nil) {
				t.Fatalf("%s not tracked: %v %+v", tc.who, ok, st)
			}
		})
	}
}
