package store

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// T10 (1.8 S4): constitution and body_load observations are stored when the
// body model reads them, read on a separate path (never a fact, never
// tracking, never moving the model's start or the turn's reorder), applied
// at read time with the owner's draw and never written into the settings.

// t10Turn is turn n of a chat on a calendar day, its reply text given (a
// reroll of the turn is the same n with another text).
func t10Turn(chat string, n int, date, reply string) memory.Source {
	s := c18Turn(chat, n, date)
	s.Responses = []memory.SourceResponse{{Seq: 1, Data: reply}}
	return s
}

// t10Modeled records the person each modeled read (toggles on) was given.
func t10Modeled(t *testing.T) map[string]body.Person {
	t.Helper()
	seen := map[string]body.Person{}
	orig := assessBody
	assessBody = func(on body.Toggles, seed string, p body.Person, recs []body.Record, now body.Day) (body.State, body.Day, map[int64]body.Exposure) {
		if on.Any() {
			seen[p.Who] = p
		}
		return orig(on, seed, p, recs, now)
	}
	t.Cleanup(func() { assessBody = orig })
	return seen
}

func t10On(t *testing.T, db *DB) {
	t.Helper()
	if err := db.SetBodyTracking(body.Toggles{Cycle: true, Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
}

func t10Count(t *testing.T, db *DB, chat, kind string) int {
	t.Helper()
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM body_events WHERE session_key=? AND kind=?`, chat, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func t10Skipped(notes []string) []string {
	var out []string
	for _, n := range notes {
		if strings.HasPrefix(n, "body event skipped: constitution") || strings.HasPrefix(n, "body event skipped: body_load") {
			out = append(out, n)
		}
	}
	return out
}

// Every trait and load the model reads is kept (normalized); an unknown
// trait, level or load is noted and not stored, the job's valid events kept.
func TestT10ConstitutionSaved(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	const chat = "chat:t10-save"
	_, _, notes := a24Save(t, db, t10Turn(chat, 1, "2027/03/01", "장면"), `{"entities":[{"id":"n1","name":"가희"}],"memories":[{"id":"m1","kind":"event","body":"장면","q":"장면"}],"body_events":[`+
		`{"kind":"profile","who":"n1","sex":"female"},`+
		`{"kind":"constitution","who":"n1","trait":" Cramps ","level":"SEVERE","q":"a"},`+
		`{"kind":"constitution","who":"n1","trait":"premenstrual","level":"mild"},`+
		`{"kind":"constitution","who":"n1","trait":"nausea","level":"moderate"},`+
		`{"kind":"constitution","who":"n1","trait":"pregnancy_discomfort","level":"none"},`+
		`{"kind":"constitution","who":"n1","trait":"recovery_speed","level":"slow"},`+
		`{"kind":"constitution","who":"n1","trait":"fertility","level":"subfertile"},`+
		`{"kind":"constitution","who":"n1","trait":"fragility","level":"marked"},`+
		`{"kind":"constitution","who":"n1","trait":"headache","level":"mild"},`+
		`{"kind":"constitution","who":"n1","trait":"cramps","level":"strong"},`+
		`{"kind":"constitution","who":"n1","trait":"fertility","level":"severe"},`+
		`{"kind":"body_load","who":"n1","load":"Strain"},{"kind":"body_load","who":"n1","load":"injury"},{"kind":"body_load","who":"n1","load":"rest"},`+
		`{"kind":"body_load","who":"n1","load":"running"},`+
		`{"kind":"period_start","who":"n1"}]}`)
	if s := t10Skipped(notes); len(s) != 4 {
		t.Fatalf("skipped notes: %v (all %v)", s, notes)
	}
	if n := t10Count(t, db, chat, "constitution"); n != 7 {
		t.Fatalf("constitution rows %d, want 7", n)
	}
	if n := t10Count(t, db, chat, "body_load"); n != 3 {
		t.Fatalf("body_load rows %d, want 3", n)
	}
	if n := t10Count(t, db, chat, "period_start"); n != 1 {
		t.Fatalf("the job's other events: period_start rows %d", n)
	}
	got := map[string]string{}
	var loads []string
	rows, err := db.sql.Query(`SELECT detail FROM body_events WHERE session_key=? AND kind IN ('constitution','body_load') ORDER BY pos`, chat)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var detail string
		if err := rows.Scan(&detail); err != nil {
			t.Fatal(err)
		}
		var e memory.BodyEvent
		if err := json.Unmarshal([]byte(detail), &e); err != nil {
			t.Fatal(err)
		}
		if e.Kind == "constitution" {
			got[e.Trait] = e.Level
		} else {
			loads = append(loads, e.Load)
		}
	}
	want := map[string]string{"cramps": "severe", "premenstrual": "mild", "nausea": "moderate", "pregnancy_discomfort": "none", "recovery_speed": "slow", "fertility": "subfertile", "fragility": "marked"}
	if len(got) != len(want) {
		t.Fatalf("stored %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("stored %v, want %v", got, want)
		}
	}
	if !slices.Equal(loads, []string{"strain", "injury", "rest"}) {
		t.Fatalf("stored loads %v", loads)
	}
	// read: the observations reach the modeled read, none is a fact
	seen := t10Modeled(t)
	states := c18States(t, db, t10Turn(chat, 1, "2027/03/01", "장면"))
	if len(states) != 1 {
		t.Fatalf("states %+v", states)
	}
	for who, st := range states {
		for _, f := range st.Facts {
			if f.Kind == "constitution" || f.Kind == "body_load" {
				t.Fatalf("an observation read as a fact: %+v", f)
			}
		}
		p := seen[who]
		for k, v := range want {
			if p.Observed[k] != v {
				t.Fatalf("observed %v, want %v", p.Observed, want)
			}
		}
		if len(p.Loads) != 3 || p.Loads[0].Kind != "strain" || p.Loads[2].Kind != "rest" {
			t.Fatalf("loads %+v", p.Loads)
		}
	}
}

// B3: observations alone track no one, and never come between a child's
// name and her birth in a turn.
func TestT10SidePathIsolation(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	const chat = "chat:t10-iso"
	t1 := t10Turn(chat, 1, "2027/03/01", "장면")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"엄마"},{"id":"n2","name":"하은"},{"id":"n3","name":"민수"}],`+
		`"memories":[{"id":"m1","kind":"event","body":"아이가 태어났다","q":"장면"}],"body_events":[`+
		`{"kind":"profile","who":"n1","sex":"female"},`+
		`{"kind":"child_named","who":"n1","child":"n2"},`+
		`{"kind":"constitution","who":"n1","trait":"recovery_speed","level":"slow"},`+
		`{"kind":"body_load","who":"n1","load":"rest"},`+
		`{"kind":"pregnancy_ended","who":"n1","outcome":"birth","visibility":"public"},`+
		`{"kind":"constitution","who":"n3","trait":"fragility","level":"mild"},{"kind":"body_load","who":"n3","load":"strain"}]}`)
	_, ids := p17Names(it)
	mom, haeun, minsu := ids["엄마"], ids["하은"], ids["민수"]
	states := c18States(t, db, t1)
	if _, ok := states[minsu]; ok {
		t.Fatalf("observations alone tracked 민수: %+v", states)
	}
	if _, ok := c18Settings(t, db, chat, minsu); ok {
		t.Fatal("settings kept for 민수")
	}
	m, ok := states[mom]
	if !ok || len(m.Births) != 1 || m.Births[0].Child != haeun {
		t.Fatalf("the child's name did not reach the birth: %+v", m)
	}
	if len(m.Facts) != 2 {
		t.Fatalf("facts %+v", m.Facts)
	}
}

// S4 (review):a body load dated after the turn places no fact the user
// recorded: another person's fact dated between them does not come into the
// turn and split it, so the child's name reaches the birth with and without
// the load.
func TestT10FutureLoadKeepsTurn(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	for _, load := range []string{"", `{"kind":"body_load","who":"n1","load":"strain","when":"10 days after"},`} {
		chat := "chat:t10-future-plain"
		if load != "" {
			chat = "chat:t10-future-load"
		}
		t1 := t10Turn(chat, 1, "2027/03/10", "장면")
		_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"엄마"},{"id":"n2","name":"하은"},{"id":"n3","name":"수아"}],`+
			`"memories":[{"id":"m1","kind":"event","body":"아이가 태어났다","q":"장면"}],"body_events":[`+
			`{"kind":"profile","who":"n1","sex":"female"},{"kind":"child_named","who":"n1","child":"n2"},`+load+
			`{"kind":"pregnancy_ended","who":"n1","outcome":"birth","visibility":"public"}]}`)
		_, ids := p17Names(it)
		mom, haeun, other := ids["엄마"], ids["하은"], ids["수아"]
		if _, err := db.RecordBodyFact(chat, other, "recovery_started", "2027/03/15"); err != nil {
			t.Fatal(err)
		}
		m, ok := c18States(t, db, t1)[mom]
		if !ok || len(m.Births) != 1 || m.Births[0].Child != haeun {
			t.Fatalf("load %q: the child's name did not reach the birth: %+v", load, m)
		}
	}
}

// review C2:a girl by her profile stays excluded with observations: no
// cycle, no tendency, no settings kept.
func TestT10ChildProfileObservationsExcluded(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	const chat = "chat:t10-child"
	t1 := t10Turn(chat, 1, "2027/03/01", "장면")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"소녀"}],"memories":[{"id":"m1","kind":"event","body":"장면","q":"장면"}],"body_events":[`+
		`{"kind":"profile","who":"n1","sex":"female","stage":"child"},`+
		`{"kind":"constitution","who":"n1","trait":"cramps","level":"severe"},`+
		`{"kind":"constitution","who":"n1","trait":"fertility","level":"usual"},`+
		`{"kind":"body_load","who":"n1","load":"strain"}]}`)
	_, ids := p17Names(it)
	who := ids["소녀"]
	if st, ok := c18States(t, db, t1)[who]; ok && (!st.Excluded || st.Tendency != nil || st.Cycle != nil) {
		t.Fatalf("a child read with observations: %+v", st)
	}
	if _, ok := c18Settings(t, db, chat, who); ok {
		t.Fatal("settings kept for a child")
	}
}

// B3: the model's own start is the same with and without observations (an
// observation dated before every fact does not move its anchor).
func TestT10ModelRefUnmoved(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	const chat = "chat:t10-ref"
	t1 := t10Turn(chat, 1, "2027/03/10", "장면")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"가희"}],"memories":[{"id":"m1","kind":"event","body":"장면","q":"장면"}],`+
		`"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"recovery_started","who":"n1"},{"kind":"recovery_ended","who":"n1"}]}`)
	_, ids := p17Names(it)
	who := ids["가희"]
	t2 := t10Turn(chat, 2, "2027/03/20", "아침")
	a24Save(t, db, t2, `{"memories":[{"id":"m1","kind":"event","body":"아침","q":"아침"}]}`)
	t3 := t10Turn(chat, 3, "2027/03/25", "저녁")
	a24Save(t, db, t3, `{"memories":[{"id":"m1","kind":"event","body":"저녁","q":"저녁"}],"body_events":[`+
		`{"kind":"constitution","who":"`+who+`","trait":"recovery_speed","level":"fast","when":"20 days before"},`+
		`{"kind":"body_load","who":"`+who+`","load":"strain","when":"20 days before"}]}`)
	read := func(turns ...memory.Source) body.State {
		if _, err := db.sql.Exec(`DELETE FROM body_settings WHERE session_key=? AND who<>''`, chat); err != nil {
			t.Fatal(err)
		}
		st, ok := c18States(t, db, turns...)[who]
		if !ok || st.Cycle == nil || st.RefKind != "model_initialization" {
			t.Fatalf("state %+v", st)
		}
		return st
	}
	plain := read(t1, t2)
	t4 := t10Turn(chat, 3, "2027/03/25", "저녁 다시") // turn 3 without observations
	a24Save(t, db, t4, `{"memories":[{"id":"m1","kind":"event","body":"저녁","q":"저녁"}]}`)
	without := read(t1, t2, t4)
	with := read(t1, t2, t3)
	if with.CycleRef != without.CycleRef || with.RefKind != without.RefKind || plain.CycleRef != with.CycleRef {
		t.Fatalf("model start moved: plain %v, without %v %s, with %v %s", plain.CycleRef, without.CycleRef, without.RefKind, with.CycleRef, with.RefKind)
	}
}

// Merged names: observations under an alias and the name kept are one
// person's in story order; the intensity is read against the draw of the
// owner of the settings, and nothing observed is written into them.
func TestT10MergedOwnerNoWriteBack(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	const chat = "chat:t10-merge"
	t1 := t10Turn(chat, 1, "2027/03/01", "장면")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"가희"},{"id":"n2","name":"희","same_as":"n1","how":"alias"}],`+
		`"memories":[{"id":"m1","kind":"event","body":"장면","q":"장면"}]}`)
	_, ids := p17Names(it)
	who, alias := ids["가희"], ids["희"]
	if who == "" || alias == "" {
		t.Fatalf("names %v", ids)
	}
	// settings kept under the alias only: the alias owns them
	if err := db.SetBodyPerson(chat, body.Person{Who: alias, Spec: body.DefaultSpec()}); err != nil {
		t.Fatal(err)
	}
	t2 := t10Turn(chat, 2, "2027/03/01", "장면2")
	a24Save(t, db, t2, `{"body_events":[{"kind":"profile","who":"`+who+`","sex":"female"},{"kind":"period_start","who":"`+who+`"},`+
		`{"kind":"constitution","who":"`+alias+`","trait":"cramps","level":"none"},`+
		`{"kind":"constitution","who":"`+alias+`","trait":"premenstrual","level":"none"},`+
		`{"kind":"constitution","who":"`+alias+`","trait":"nausea","level":"mild"},`+
		`{"kind":"constitution","who":"`+alias+`","trait":"pregnancy_discomfort","level":"moderate"},`+
		`{"kind":"constitution","who":"`+alias+`","trait":"recovery_speed","level":"fast"}]}`)
	t3 := t10Turn(chat, 3, "2027/03/01", "장면3")
	a24Save(t, db, t3, `{"body_events":[{"kind":"constitution","who":"`+who+`","trait":"cramps","level":"severe"}]}`)
	seen := t10Modeled(t)
	st, ok := c18States(t, db, t1, t2, t3)[who]
	if !ok || st.Owner != alias {
		t.Fatalf("state %+v (owner %q, want %q)", st, st.Owner, alias)
	}
	p := seen[who]
	if p.Observed["cramps"] != "severe" {
		t.Fatalf("the later observation does not hold: %v", p.Observed)
	}
	want := body.Intensity{Cramps: 3, PMS: 0, Nausea: 1, Discomfort: 2, Recovery: 1}
	if p.Intensity == nil || *p.Intensity != want {
		t.Fatalf("read intensity %+v, want %+v (the owner's draw)", p.Intensity, want)
	}
	if st.Tendency == nil || len(st.Tendency.Words) == 0 || st.Tendency.Words[0] != "cramps (strong)" {
		t.Fatalf("tendency %+v", st.Tendency)
	}
	seed, err := db.bodySeed(chat)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := db.BodyPerson(chat, alias)
	if err != nil || kept.Intensity == nil || *kept.Intensity != body.DrawIntensity(seed, alias) || kept.Observed != nil || kept.Loads != nil {
		t.Fatalf("settings kept %+v %v, want the owner's draw %+v", kept, err, body.DrawIntensity(seed, alias))
	}
	if _, ok := c18Settings(t, db, chat, who); ok {
		t.Fatal("settings written under the name kept")
	}
}

// N6: an observed infertility is read again: an exposure is drawn once a
// later observation, or a reroll of the turn without it, undoes it.
func TestT10ObservedInfertility(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	for k, undo := range []string{"later usual", "reroll"} {
		chat := "chat:t10-inf-" + strings.ReplaceAll(undo, " ", "-")
		her, partner := []string{"가희", "나래"}[k], []string{"민수", "도윤"}[k]
		t1 := t10Turn(chat, 1, "2027/03/01", "장면")
		_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"`+her+`"},{"id":"n2","name":"`+partner+`"}],"memories":[{"id":"m1","kind":"event","body":"장면","q":"장면"}],`+
			`"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"period_start","who":"n1"}]}`)
		_, ids := p17Names(it)
		who, him := ids[her], ids[partner]
		t2 := t10Turn(chat, 2, "2027/03/05", "체질")
		a24Save(t, db, t2, `{"body_events":[{"kind":"constitution","who":"`+who+`","trait":"fertility","level":"infertile"}]}`)
		t3 := t10Turn(chat, 3, "2027/03/12", "밤")
		a24Save(t, db, t3, `{"body_events":[{"kind":"conception_exposure","who":"`+who+`","partners":["`+him+`"],"exposure":{"classification":"potentially_conceiving","partner_compatibility":"compatible","contraception":"none"}}]}`)
		reason := func() (string, string) {
			var status, why string
			if err := db.sql.QueryRow(`SELECT JSON_VALUE(result,'$.status'), COALESCE(JSON_VALUE(result,'$.reason'), '') FROM body_events WHERE session_key=? AND kind='conception_exposure'`, chat).Scan(&status, &why); err != nil {
				t.Fatal(err)
			}
			return status, why
		}
		c18States(t, db, t1, t2, t3)
		if status, why := reason(); status != "not_applicable" || why != body.InfertileReason {
			t.Fatalf("%s: infertile: %s %s", undo, status, why)
		}
		var scope []memory.Source
		if undo == "reroll" {
			t2b := t10Turn(chat, 2, "2027/03/05", "체질 다시")
			a24Save(t, db, t2b, `{"memories":[{"id":"m1","kind":"event","body":"다시","q":"다시"}]}`)
			scope = []memory.Source{t1, t2b, t3}
		} else {
			t4 := t10Turn(chat, 4, "2027/03/13", "다음 날")
			a24Save(t, db, t4, `{"body_events":[{"kind":"constitution","who":"`+who+`","trait":"fertility","level":"usual"}]}`)
			scope = []memory.Source{t1, t2, t3, t4}
		}
		c18States(t, db, scope...)
		if status, why := reason(); status != "evaluated" || why == body.InfertileReason {
			t.Fatalf("%s: not drawn once undone: %s %s", undo, status, why)
		}
	}
}

// An observed intensity shows in the tendency over the draw, never kept; a
// pinned setting holds over it (D4).
func TestT10ObservedIntensity(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	const chat = "chat:t10-int"
	t1 := t10Turn(chat, 1, "2027/03/01", "장면")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"가희"}],"memories":[{"id":"m1","kind":"event","body":"장면","q":"장면"}],`+
		`"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"period_start","who":"n1"}]}`)
	_, ids := p17Names(it)
	who := ids["가희"]
	obs := func(level, reply string) memory.Source {
		s := t10Turn(chat, 2, "2027/03/01", reply)
		a24Save(t, db, s, `{"body_events":[{"kind":"constitution","who":"`+who+`","trait":"cramps","level":"`+level+`"}]}`)
		return s
	}
	first := func(turns ...memory.Source) string {
		st := c18States(t, db, turns...)[who]
		if st.Tendency == nil || len(st.Tendency.Words) == 0 {
			t.Fatalf("no tendency: %+v", st)
		}
		return st.Tendency.Words[0]
	}
	none, severe := obs("none", "덜 아프다"), obs("severe", "몹시 아프다")
	if w := first(t1, none); w != "no cramps" {
		t.Fatalf("cramps none: %q", w)
	}
	kept, _ := db.BodyPerson(chat, who)
	if w := first(t1, severe); w != "cramps (strong)" {
		t.Fatalf("cramps severe: %q", w)
	}
	seed, _ := db.bodySeed(chat)
	after, _ := db.BodyPerson(chat, who)
	if kept.Intensity == nil || after.Intensity == nil || *after.Intensity != *kept.Intensity || *after.Intensity != body.DrawIntensity(seed, who) {
		t.Fatalf("settings changed by an observation: %+v -> %+v", kept.Intensity, after.Intensity)
	}
	// pinned on the screen: the setting holds over the story
	pin := body.Intensity{Cramps: 1, PMS: 2, Nausea: 2, Discomfort: 2, Recovery: 2}
	if err := db.SetBodyPerson(chat, body.Person{Who: who, Spec: body.DefaultSpec(), Intensity: &pin, Traits: body.Traits{Pinned: []string{"cramps"}}}); err != nil {
		t.Fatal(err)
	}
	if w := first(t1, severe); w != "cramps (mild)" {
		t.Fatalf("pinned cramps: %q", w)
	}
}

// A flashback's, a plan's or a hypothesis's observation, and a body load
// dated after now, are not read.
func TestT10ScopeAndFuture(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	const chat = "chat:t10-scope"
	t1 := t10Turn(chat, 1, "2027/03/01", "장면")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"가희"}],"memories":[{"id":"m1","kind":"event","body":"장면","q":"장면"}],"body_events":[`+
		`{"kind":"profile","who":"n1","sex":"female"},{"kind":"period_start","who":"n1"},`+
		`{"kind":"constitution","who":"n1","trait":"cramps","level":"severe","scope":"flashback"},`+
		`{"kind":"constitution","who":"n1","trait":"nausea","level":"mild","scope":"planned"},`+
		`{"kind":"constitution","who":"n1","trait":"fertility","level":"infertile","scope":"hypothetical"},`+
		`{"kind":"body_load","who":"n1","load":"injury","scope":"flashback"},`+
		`{"kind":"body_load","who":"n1","load":"strain","when":"3 days after"},`+
		`{"kind":"body_load","who":"n1","load":"rest"}]}`)
	_, ids := p17Names(it)
	who := ids["가희"]
	seen := t10Modeled(t)
	st, ok := c18States(t, db, t1)[who]
	if !ok {
		t.Fatal("not tracked")
	}
	p := seen[who]
	if len(p.Observed) != 0 {
		t.Fatalf("observed %v", p.Observed)
	}
	if len(p.Loads) != 1 || p.Loads[0].Kind != "rest" || p.Loads[0].Day != st.Now {
		t.Fatalf("loads %+v (now %v)", p.Loads, st.Now)
	}
}

// knownProfiles shows a recorded stage, so the critic does not repeat it.
func TestT10KnownProfileStage(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	const chat = "chat:t10-known"
	j, it, _ := a24Save(t, db, t10Turn(chat, 1, "2027/03/01", "장면"), `{"entities":[{"id":"n1","name":"소녀"},{"id":"n2","name":"엘프"}],"memories":[{"id":"m1","kind":"event","body":"장면","q":"장면"}],`+
		`"body_events":[{"kind":"profile","who":"n1","sex":"female","stage":"child"},{"kind":"profile","who":"n2","sex":"female","species":"elf","stage":"kid"}]}`)
	_, ids := p17Names(it)
	k, err := db.knownProfiles(memory.Known{Names: []memory.KnownName{{ID: ids["소녀"]}, {ID: ids["엘프"]}}}, []int64{j.ID})
	if err != nil {
		t.Fatal(err)
	}
	if k.Names[0].Body != "female, child" || k.Names[1].Body != "female, elf, child" {
		t.Fatalf("known bodies %q %q", k.Names[0].Body, k.Names[1].Body)
	}
}
