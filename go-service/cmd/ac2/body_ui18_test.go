package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

// T12 (1.8 S6 ⑫): the body screen shows what is read and delivered (a pin,
// else the story, else the draw or the default) with each field's source;
// a save pins only the fields edited, a reset sets a field back, the story
// is never written into the settings, and a 1.7 edit survives the first
// 1.8 save.

// t12Chat is a one-turn chat where 리나 has the given body events (local
// id n1); it returns her id.
func t12Chat(t *testing.T, p *pipeline.Pipeline, db *store.DB, chat, events string) string {
	t.Helper()
	rows := []string{memRow(0, "user", "u1", "", "다음"), memRow(1, "char", "a1", "g1", "리나가 쉬었다")}
	if _, err := p.Process([]observe.Record{attEvent(1, "output", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	var own []memory.ScopedTurn
	p.WithSession("chat:"+chat, func(s *lifecycle.Session) { own = memory.Own(s) })
	u3Save(t, db, own[0].Source, `{"elapsed_days":0,"entities":[{"id":"n1","name":"리나","type":"person"}],"memories":[{"id":"m1","kind":"event","body":"리나가 쉬었다"}],"body_events":[`+events+`]}`)
	var s *lifecycle.Session
	p.WithSession("chat:"+chat, func(v *lifecycle.Session) { s = v })
	k, err := db.CurrentKnown(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range k.Names {
		if n.Name == "리나" {
			return n.ID
		}
	}
	t.Fatalf("fixture: no 리나 in %+v", k.Names)
	return ""
}

// t12Get is the one person GET /body shows.
func t12Get(t *testing.T, h http.HandlerFunc, chat string) bodyPerson {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/body?chat_id="+chat, nil))
	var v struct {
		DefaultSpec body.Spec    `json:"default_spec"`
		People      []bodyPerson `json:"people"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != 200 || len(v.People) != 1 {
		t.Fatalf("GET body: %d %v %s", rec.Code, err, rec.Body.String())
	}
	if v.DefaultSpec != body.DefaultSpec() {
		t.Fatalf("default_spec %+v", v.DefaultSpec)
	}
	return v.People[0]
}

// t12Delivered are the body lines the chat's next request delivers.
func t12Delivered(t *testing.T, p *pipeline.Pipeline, db *store.DB, chat string) []string {
	t.Helper()
	var s *lifecycle.Session
	p.WithSession("chat:"+chat, func(v *lifecycle.Session) { s = v })
	turn := tendencyTurnOf(s)
	if !body.TendencyTurn(turn) {
		t.Fatalf("fixture: a turn with the tendencies (%d)", turn)
	}
	lines, _, err := bodyLines(db, "chat:"+chat, memory.ScopeOf(s), turn, "")
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// t12Same fails unless the screen's lines are the ones delivered and both
// carry the word for the cramps level shown.
func t12Same(t *testing.T, got bodyPerson, delivered []string, cramps string) {
	t.Helper()
	if !slices.Equal(got.State.Lines, delivered) {
		t.Fatalf("screen lines %q, delivered %q", got.State.Lines, delivered)
	}
	if !slices.ContainsFunc(delivered, func(l string) bool { return strings.Contains(l, cramps) }) {
		t.Fatalf("delivered %q without %q (screen intensity %+v)", delivered, cramps, got.Intensity)
	}
}

func t12Post(t *testing.T, h http.HandlerFunc, req map[string]any, code int) {
	t.Helper()
	b, _ := json.Marshal(req)
	bodyCall(t, h, "POST", "/body/person", string(b), code)
}

func TestT12ScreenIsDeliveredAndSavesPinOnlyEdits(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	who := t12Chat(t, p, db, "T12", `{"kind":"period_start","who":"n1"},`+
		`{"kind":"constitution","who":"n1","trait":"cramps","level":"severe"},`+
		`{"kind":"constitution","who":"n1","trait":"fertility","level":"subfertile"},`+
		`{"kind":"constitution","who":"n1","trait":"fragility","level":"mild"}`)
	seed, err := db.BodySeed("chat:T12")
	if err != nil {
		t.Fatal(err)
	}
	drawn := body.DrawIntensity(seed, who)
	stored := func() body.Person {
		t.Helper()
		kept, err := db.BodyPerson("chat:T12", who)
		if err != nil || kept.Intensity == nil {
			t.Fatalf("stored %+v %v", kept, err)
		}
		return kept
	}

	// the story's observations are on the screen as read and delivered
	got := t12Get(t, h, "T12")
	if got.Intensity == nil || got.Intensity.Cramps != 3 || got.Traits.Fertility != "subfertile" || got.Traits.Fragility != "mild" {
		t.Fatalf("effective values: %+v %+v", got.Intensity, got.Traits)
	}
	for f, want := range map[string]string{"cramps": "story T1", "fertility": "story T1", "fragility": "story T1", "nausea": "drawn", "premenstrual": "drawn",
		"pregnancy_discomfort": "drawn", "recovery_speed": "drawn", "feeding": "default", "tracking": "default", "complications": "default", "cycle_days": "default"} {
		if got.Sources[f] != want {
			t.Fatalf("source of %s: %q, want %q (%v)", f, got.Sources[f], want, got.Sources)
		}
	}
	if got.Intensity.Nausea != drawn.Nausea || got.Intensity.Recovery != drawn.Recovery {
		t.Fatalf("unobserved fields are the draw: %+v vs %+v", got.Intensity, drawn)
	}
	t12Same(t, got, t12Delivered(t, p, db, "T12"), "cramps (strong)")
	if kept := stored(); *kept.Intensity != drawn || !kept.Traits.IsZero() {
		t.Fatalf("the story written into the settings: %+v", kept)
	}

	// an unrelated edit pins only itself; the observed fields stay the
	// story's and are not kept (the screen sends what it shows)
	t12Post(t, h, map[string]any{"chat_id": "T12", "who": who, "spec": got.Spec, "intensity": got.Intensity,
		"traits": body.Traits{Fertility: got.Traits.Fertility, Fragility: got.Traits.Fragility, Feeding: "formula"}, "changed": []string{"feeding"}}, 200)
	got = t12Get(t, h, "T12")
	if got.Sources["feeding"] != "manual" || got.Traits.Feeding != "formula" || got.Sources["cramps"] != "story T1" || got.Sources["fertility"] != "story T1" || got.Intensity.Cramps != 3 {
		t.Fatalf("after the feeding edit: %+v %+v %v", got.Intensity, got.Traits, got.Sources)
	}
	if kept := stored(); *kept.Intensity != drawn || kept.Traits.Fertility != "" || kept.Traits.Fragility != "" || !slices.Equal(kept.Traits.Pinned, []string{"feeding"}) {
		t.Fatalf("only feeding is kept and pinned: %+v %+v", kept.Intensity, kept.Traits)
	}

	// a pinned intensity holds over the story on the screen and in delivery
	in := *got.Intensity
	in.Cramps = 1
	t12Post(t, h, map[string]any{"chat_id": "T12", "who": who, "spec": got.Spec, "intensity": in, "traits": got.Traits, "changed": []string{"cramps"}}, 200)
	got = t12Get(t, h, "T12")
	if got.Intensity.Cramps != 1 || got.Sources["cramps"] != "manual" || got.Sources["feeding"] != "manual" || got.Sources["fertility"] != "story T1" {
		t.Fatalf("pinned cramps: %+v %v", got.Intensity, got.Sources)
	}
	t12Same(t, got, t12Delivered(t, p, db, "T12"), "cramps (mild)")
	if kept := stored(); kept.Intensity.Cramps != 1 || kept.Intensity.Nausea != drawn.Nausea || !slices.Contains(kept.Traits.Pinned, "cramps") || kept.Traits.Fertility != "" {
		t.Fatalf("kept after the cramps pin: %+v %+v", kept.Intensity, kept.Traits)
	}

	// reset: the story reads again; an unobserved trait is the default; a
	// cycle setting is the default spec's
	t12Post(t, h, map[string]any{"chat_id": "T12", "who": who, "spec": got.Spec, "reset": []string{"cramps"}}, 200)
	got = t12Get(t, h, "T12")
	if got.Intensity.Cramps != 3 || got.Sources["cramps"] != "story T1" {
		t.Fatalf("cramps reset: %+v %v", got.Intensity, got.Sources)
	}
	t12Same(t, got, t12Delivered(t, p, db, "T12"), "cramps (strong)")
	if kept := stored(); *kept.Intensity != drawn || slices.Contains(kept.Traits.Pinned, "cramps") {
		t.Fatalf("cramps reset kept: %+v %+v", kept.Intensity, kept.Traits)
	}
	t12Post(t, h, map[string]any{"chat_id": "T12", "who": who, "spec": got.Spec, "reset": []string{"feeding"}}, 200)
	got = t12Get(t, h, "T12")
	if got.Traits.Feeding != "" || got.Sources["feeding"] != "default" {
		t.Fatalf("feeding reset: %+v %v", got.Traits, got.Sources)
	}
	if kept := stored(); !kept.Traits.IsZero() {
		t.Fatalf("the last pin cleared: %+v", kept.Traits)
	}
	spec := got.Spec
	spec.CycleDays = 30
	t12Post(t, h, map[string]any{"chat_id": "T12", "who": who, "spec": spec, "intensity": got.Intensity, "traits": got.Traits, "changed": []string{"cycle_days"}}, 200)
	if got = t12Get(t, h, "T12"); got.Spec.CycleDays != 30 || got.Sources["cycle_days"] != "manual" || got.Sources["cramps"] != "story T1" {
		t.Fatalf("cycle days saved: %+v %v", got.Spec, got.Sources)
	}
	t12Post(t, h, map[string]any{"chat_id": "T12", "who": who, "spec": got.Spec, "reset": []string{"cycle_days"}}, 200)
	if got = t12Get(t, h, "T12"); got.Spec.CycleDays != body.DefaultSpec().CycleDays || got.Sources["cycle_days"] != "default" {
		t.Fatalf("cycle days reset: %+v %v", got.Spec, got.Sources)
	}

	// a name no field has, and an edited trait given no value, are refused
	t12Post(t, h, map[string]any{"chat_id": "T12", "who": who, "spec": got.Spec, "reset": []string{"mood"}}, 400)
	t12Post(t, h, map[string]any{"chat_id": "T12", "who": who, "spec": got.Spec, "changed": []string{"feeding"}}, 400)
}

// s6Chat is a one-turn chat with the given entities and body events; it
// returns the name ids by name.
func s6Chat(t *testing.T, p *pipeline.Pipeline, db *store.DB, chat, entities, events string) map[string]string {
	t.Helper()
	rows := []string{memRow(0, "user", "u1", "", "다음"), memRow(1, "char", "a1", "g1", "모두 모였다")}
	if _, err := p.Process([]observe.Record{attEvent(1, "output", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	var own []memory.ScopedTurn
	p.WithSession("chat:"+chat, func(s *lifecycle.Session) { own = memory.Own(s) })
	u3Save(t, db, own[0].Source, `{"elapsed_days":0,"entities":[`+entities+`],"memories":[{"id":"m1","kind":"event","body":"모두 모였다"}],"body_events":[`+events+`]}`)
	var s *lifecycle.Session
	p.WithSession("chat:"+chat, func(v *lifecycle.Session) { s = v })
	k, err := db.CurrentKnown(s)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, n := range k.Names {
		ids[n.Name] = n.ID
	}
	return ids
}

// s6People are the people GET /body shows, by id.
func s6People(t *testing.T, h http.HandlerFunc, chat string) map[string]bodyPerson {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/body?chat_id="+chat, nil))
	var v struct {
		People []bodyPerson `json:"people"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != 200 {
		t.Fatalf("GET body: %d %v %s", rec.Code, err, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"lines":[`) || strings.Contains(rec.Body.String(), `"lines":null`) {
		t.Fatalf("lines not a list: %s", rec.Body.String())
	}
	out := map[string]bodyPerson{}
	for _, x := range v.People {
		out[x.Who] = x
	}
	return out
}

// s6Delivered are the people delivery reads (BodyStates), by id.
func s6Delivered(t *testing.T, p *pipeline.Pipeline, db *store.DB, chat string) map[string]body.State {
	t.Helper()
	var scope []memory.ScopedTurn
	p.WithSession("chat:"+chat, func(s *lifecycle.Session) { scope = memory.ScopeOf(s) })
	states, err := db.BodyStates("chat:"+chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]body.State{}
	for _, st := range states {
		out[st.Who] = st
	}
	return out
}

// s6Excluded fails unless the screen shows x as a child not tracked: her
// observed facts only, no intensity drawn or kept, nothing modeled.
func s6Excluded(t *testing.T, db *store.DB, chat, name string, x bodyPerson, ok bool, facts int) {
	t.Helper()
	if !ok || !x.Excluded || x.Intensity != nil || x.State.Cycle != nil || x.State.Pregnancy != nil || x.State.Recovery || len(x.Facts) != facts || x.Sources["tracking"] == "" {
		t.Fatalf("%s on the screen: %v %+v", name, ok, x)
	}
	if facts == 0 && len(x.State.Lines) != 0 {
		t.Fatalf("%s lines: %q", name, x.State.Lines)
	}
	kept, err := db.BodyPerson("chat:"+chat, x.Who)
	if err != nil || kept.Intensity != nil || kept.Ref.Known() {
		t.Fatalf("%s: drawn or kept by the screen: %+v %v", name, kept, err)
	}
}

// S6 #1 (review B1):a woman with no fact set to tracking off stays on the
// screen, so tracking can be turned back on; delivery leaves her out.
func TestS6TrackingOffStaysOnScreen(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := s6Chat(t, p, db, "S6A", `{"id":"n1","name":"리나","type":"person"}`, `{"kind":"profile","who":"n1","sex":"female"}`)
	rina := ids["리나"]
	if rina == "" {
		t.Fatalf("fixture: %v", ids)
	}
	// saved off before any read: no intensity is drawn for her by the save
	t12Post(t, h, map[string]any{"chat_id": "S6A", "who": rina, "spec": body.DefaultSpec(), "traits": body.Traits{Tracking: "off"}, "changed": []string{"tracking"}}, 200)
	x, ok := s6People(t, h, "S6A")[rina]
	s6Excluded(t, db, "S6A", "리나 off", x, ok, 0)
	if x.Traits.Tracking != "off" || x.Sources["tracking"] != "manual" {
		t.Fatalf("tracking off on the screen: %+v %v", x.Traits, x.Sources)
	}
	if _, ok := s6Delivered(t, p, db, "S6A")[rina]; ok {
		t.Fatal("tracking off delivered")
	}
	// back on from the screen: tracked again, on the screen and in delivery
	t12Post(t, h, map[string]any{"chat_id": "S6A", "who": rina, "spec": x.Spec, "traits": body.Traits{Tracking: "on"}, "changed": []string{"tracking"}}, 200)
	if x, ok := s6People(t, h, "S6A")[rina]; !ok || x.Excluded || x.Intensity == nil {
		t.Fatalf("tracking on again: %v %+v", ok, x)
	}
	if st, ok := s6Delivered(t, p, db, "S6A")[rina]; !ok || st.Excluded {
		t.Fatalf("tracking on again, delivery: %v %+v", ok, st)
	}
}

// S6 #1 (review #1) and #3: a stage child with no fact, a newborn with no
// row of her own and a stage child with one fact are on the screen as not
// tracked (no intensity drawn), delivery reads none of the first two, a
// save of another field keeps her intensity none, and tracking on tracks
// each.
func TestS6ChildrenOnScreenAndTrackingOn(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := s6Chat(t, p, db, "S6C",
		`{"id":"n1","name":"미나","type":"person"},{"id":"n2","name":"소녀","type":"person"},{"id":"n3","name":"엄마","type":"person"},{"id":"n4","name":"다온","type":"person"}`,
		`{"kind":"profile","who":"n1","sex":"female","stage":"child"},`+
			`{"kind":"profile","who":"n2","sex":"female","stage":"child"},{"kind":"period_start","who":"n2"},`+
			`{"kind":"profile","who":"n3","sex":"female"},{"kind":"pregnancy_ended","who":"n3","outcome":"birth","child":"n4","visibility":"public"}`)
	mina, girl, mom, daon := ids["미나"], ids["소녀"], ids["엄마"], ids["다온"]
	if mina == "" || girl == "" || mom == "" || daon == "" {
		t.Fatalf("fixture: %v", ids)
	}
	screen := s6People(t, h, "S6C")
	if m, ok := screen[mom]; !ok || m.Excluded || m.Intensity == nil {
		t.Fatalf("the mother: %v %+v", ok, m)
	}
	for _, c := range []struct {
		name, who string
		facts     int
	}{{"미나", mina, 0}, {"다온", daon, 0}, {"소녀", girl, 1}} {
		x, ok := screen[c.who]
		s6Excluded(t, db, "S6C", c.name, x, ok, c.facts)
	}
	delivered := s6Delivered(t, p, db, "S6C")
	if _, ok := delivered[mina]; ok {
		t.Fatal("미나 delivered")
	}
	if _, ok := delivered[daon]; ok {
		t.Fatal("다온 delivered")
	}
	if st, ok := delivered[girl]; !ok || !st.Excluded || st.Cycle != nil || st.Tendency != nil {
		t.Fatalf("소녀 delivered: %v %+v", ok, st)
	}
	// S6 #3: a save of feeding, and an empty edit, keep a child's intensity none
	for _, who := range []string{mina, daon, girl} {
		t12Post(t, h, map[string]any{"chat_id": "S6C", "who": who, "spec": body.DefaultSpec(), "traits": body.Traits{Feeding: "formula"}, "changed": []string{"feeding"}}, 200)
		t12Post(t, h, map[string]any{"chat_id": "S6C", "who": who, "spec": body.DefaultSpec(), "changed": []string{}}, 200)
		if kept, err := db.BodyPerson("chat:S6C", who); err != nil || kept.Intensity != nil || kept.Traits.Feeding != "formula" {
			t.Fatalf("%s: an edit drew an intensity: %+v %v", who, kept, err)
		}
	}
	screen = s6People(t, h, "S6C")
	for _, c := range []struct {
		name, who string
		facts     int
	}{{"미나", mina, 0}, {"다온", daon, 0}, {"소녀", girl, 1}} {
		x, ok := screen[c.who]
		s6Excluded(t, db, "S6C", c.name+" after the save", x, ok, c.facts)
	}
	// tracking on from the screen: each is tracked
	for _, who := range []string{mina, daon, girl} {
		t12Post(t, h, map[string]any{"chat_id": "S6C", "who": who, "spec": body.DefaultSpec(), "traits": body.Traits{Tracking: "on"}, "changed": []string{"tracking"}}, 200)
	}
	screen = s6People(t, h, "S6C")
	for _, who := range []string{mina, daon, girl} {
		// tracked: modeled, her intensity drawn and kept
		if x, ok := screen[who]; !ok || x.Excluded || x.Intensity == nil {
			t.Fatalf("%s tracking on: %v %+v", who, ok, x)
		}
		if kept, err := db.BodyPerson("chat:S6C", who); err != nil || kept.Intensity == nil {
			t.Fatalf("%s tracking on: nothing kept %+v %v", who, kept, err)
		}
	}
	delivered = s6Delivered(t, p, db, "S6C")
	for _, who := range []string{mina, girl} {
		if st, ok := delivered[who]; !ok || st.Excluded {
			t.Fatalf("%s tracking on, delivery: %v %+v", who, ok, st)
		}
	}
}

// s6Raw is GET /body's raw JSON for each person, by id.
func s6Raw(t *testing.T, h http.HandlerFunc, chat string) map[string]map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/body?chat_id="+chat, nil))
	var v struct {
		People []map[string]any `json:"people"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != 200 {
		t.Fatalf("GET body: %d %v %s", rec.Code, err, rec.Body.String())
	}
	out := map[string]map[string]any{}
	for _, x := range v.People {
		out[x["who"].(string)] = x
	}
	return out
}

// s6RawExcluded fails unless x is on the wire as excluded with the key
// "intensity" present as null and the lines an empty list.
func s6RawExcluded(t *testing.T, name string, x map[string]any) {
	t.Helper()
	if x == nil || x["excluded"] != true {
		t.Fatalf("%s not excluded on the wire: %v", name, x)
	}
	if in, ok := x["intensity"]; !ok || in != nil {
		t.Fatalf("%s intensity on the wire: present %v value %v", name, ok, in)
	}
	st, _ := x["state"].(map[string]any)
	if lines, ok := st["lines"].([]any); !ok || len(lines) != 0 {
		t.Fatalf("%s lines on the wire: %#v", name, st["lines"])
	}
}

// S6 wire contract: a fresh child not tracked has "intensity":null and
// "lines":[]; a tracked woman has her intensity on the wire.
func TestS6ExcludedWireFreshChild(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := s6Chat(t, p, db, "S6W",
		`{"id":"n1","name":"미나","type":"person"},{"id":"n3","name":"엄마","type":"person"},{"id":"n4","name":"다온","type":"person"}`,
		`{"kind":"profile","who":"n1","sex":"female","stage":"child"},`+
			`{"kind":"profile","who":"n3","sex":"female"},{"kind":"pregnancy_ended","who":"n3","outcome":"birth","child":"n4","visibility":"public"}`)
	mina, mom, daon := ids["미나"], ids["엄마"], ids["다온"]
	if mina == "" || mom == "" || daon == "" {
		t.Fatalf("fixture: %v", ids)
	}
	raw := s6Raw(t, h, "S6W")
	s6RawExcluded(t, "미나", raw[mina])
	s6RawExcluded(t, "다온", raw[daon])
	if in, ok := raw[mom]["intensity"].(map[string]any); !ok || len(in) == 0 || raw[mom]["excluded"] != nil {
		t.Fatalf("the mother on the wire: %v", raw[mom])
	}
}

// S6 wire contract: a woman read (her draw kept) then set to tracking off is
// excluded on the wire with no intensity and no line, the draw stays kept,
// and tracking on shows the same draw again.
func TestS6ExcludedWireTrackingOffKeepsDraw(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := s6Chat(t, p, db, "S6O", `{"id":"n1","name":"리나","type":"person"}`, `{"kind":"profile","who":"n1","sex":"female"}`)
	rina := ids["리나"]
	if rina == "" {
		t.Fatalf("fixture: %v", ids)
	}
	first := s6People(t, h, "S6O")[rina]
	if first.Excluded || first.Intensity == nil {
		t.Fatalf("tracked first: %+v", first)
	}
	drawn, err := db.BodyPerson("chat:S6O", rina)
	if err != nil || drawn.Intensity == nil {
		t.Fatalf("fixture: the read keeps a draw: %+v %v", drawn, err)
	}
	t12Post(t, h, map[string]any{"chat_id": "S6O", "who": rina, "spec": first.Spec, "traits": body.Traits{Tracking: "off"}, "changed": []string{"tracking"}}, 200)
	// negative: the state read for the screen still carries the kept draw,
	// so the handler is what takes it off the wire
	var scope []memory.ScopedTurn
	p.WithSession("chat:S6O", func(s *lifecycle.Session) { scope = memory.ScopeOf(s) })
	states, err := db.BodyScreenStates("chat:S6O", scope)
	if err != nil || len(states) != 1 || !states[0].Excluded || states[0].Read == nil || states[0].Read.Intensity == nil {
		t.Fatalf("fixture: excluded state with the kept draw: %+v %v", states, err)
	}
	s6RawExcluded(t, "리나 off", s6Raw(t, h, "S6O")[rina])
	if kept, err := db.BodyPerson("chat:S6O", rina); err != nil || kept.Intensity == nil || *kept.Intensity != *drawn.Intensity {
		t.Fatalf("the draw kept while off: %+v %v", kept, err)
	}
	t12Post(t, h, map[string]any{"chat_id": "S6O", "who": rina, "spec": first.Spec, "traits": body.Traits{Tracking: "on"}, "changed": []string{"tracking"}}, 200)
	back := s6People(t, h, "S6O")[rina]
	if back.Excluded || back.Intensity == nil || *back.Intensity != *first.Intensity {
		t.Fatalf("tracking on again: %+v (first %+v)", back.Intensity, first.Intensity)
	}
	if x := s6Raw(t, h, "S6O")[rina]; x["excluded"] != nil {
		t.Fatalf("excluded on the wire after tracking on: %v", x)
	}
}

// S6 wire contract: while the latest reply is pending, a child not tracked
// shows no pending note; the tracked woman's screen and delivery keep it.
func TestS6ExcludedWirePendingReply(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	if _, err := p.Process([]observe.Record{memEvent(1, "load", "S6P",
		memRow(0, "user", "u1", "", "첫날"), memRow(1, "char", "a1", "g1", "리나와 미나가 왔다"),
		memRow(2, "user", "u2", "", "다음"), memRow(3, "char", "a2", "g2", "하루가 지났다"),
		memRow(4, "user", "u3", "", "그 다음"), memRow(5, "char", "a3", "g3", "또 하루가 지났다"))}); err != nil {
		t.Fatal(err)
	}
	var scope []memory.ScopedTurn
	p.WithSession("chat:S6P", func(s *lifecycle.Session) { scope = memory.ScopeOf(s) })
	if len(scope) != 3 {
		t.Fatalf("scope %d", len(scope))
	}
	u3Save(t, db, scope[0].Source, `{"elapsed_days":0,"entities":[{"id":"n1","name":"리나","type":"person"},{"id":"n2","name":"미나","type":"person"}],"memories":[{"id":"m1","kind":"event","body":"리나와 미나가 왔다"}],`+
		`"body_events":[{"kind":"period_start","who":"n1"},{"kind":"profile","who":"n2","sex":"female","stage":"child"}]}`)
	u3Save(t, db, scope[1].Source, `{"elapsed_days":1,"memories":[{"id":"m1","kind":"event","body":"하루가 지났다"}]}`)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	if _, err := db.JobFor(scope[2].Source); err != nil { // asked, not made yet
		t.Fatal(err)
	}
	var s *lifecycle.Session
	p.WithSession("chat:S6P", func(v *lifecycle.Session) { s = v })
	k, err := db.CurrentKnown(s)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, n := range k.Names {
		ids[n.Name] = n.ID
	}
	rina, mina := ids["리나"], ids["미나"]
	if rina == "" || mina == "" {
		t.Fatalf("fixture: %v", ids)
	}
	// negative: the child's screen state is pending, and its lines alone
	// would carry the note
	states, err := db.BodyScreenStates("chat:S6P", scope)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, st := range states {
		if st.Who == mina {
			found = true
			if !st.Excluded || !st.Pending || !slices.Contains(body.Lines([]body.State{st}, func(id string) string { return id }), body.PendingLine) {
				t.Fatalf("fixture: the child pending with the note: %+v", st)
			}
		}
	}
	if !found {
		t.Fatalf("fixture: 미나 not on the screen: %+v", states)
	}
	raw := s6Raw(t, h, "S6P")
	s6RawExcluded(t, "미나 pending", raw[mina])
	st, _ := raw[rina]["state"].(map[string]any)
	if lines, _ := st["lines"].([]any); len(lines) == 0 || lines[0] != body.PendingLine || raw[rina]["intensity"] == nil {
		t.Fatalf("리나 pending on the screen: %v", raw[rina])
	}
	delivered := s6Delivered(t, p, db, "S6P")
	if d, ok := delivered[rina]; !ok || !d.Pending {
		t.Fatalf("리나 delivery pending: %v %+v", ok, d)
	}
	if _, ok := delivered[mina]; ok {
		t.Fatal("미나 delivered")
	}
	if lines, _, err := bodyLines(db, "chat:S6P", scope, tendencyTurnOf(s), ""); err != nil || !slices.Contains(lines, body.PendingLine) {
		t.Fatalf("delivery lines keep the note: %q %v", lines, err)
	}
}

// S6 #2 (review #2):an edit from a screen with a stale spec changes only
// the fields it names; another screen's saved cycle setting is kept.
func TestS6StaleSpecDoesNotOverwrite(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	who := t12Chat(t, p, db, "S6S", `{"kind":"period_start","who":"n1"}`)
	stale := t12Get(t, h, "S6S") // screen B's copy (cycle 28)
	if stale.Spec.CycleDays != 28 {
		t.Fatalf("fixture: %+v", stale.Spec)
	}
	a := stale.Spec
	a.CycleDays = 35
	t12Post(t, h, map[string]any{"chat_id": "S6S", "who": who, "spec": a, "intensity": stale.Intensity, "traits": stale.Traits, "changed": []string{"cycle_days"}}, 200)
	cycle := func(step string) {
		t.Helper()
		kept, err := db.BodyPerson("chat:S6S", who)
		if err != nil || kept.Spec.CycleDays != 35 || !slices.Contains(kept.Traits.Pinned, "cycle_days") {
			t.Fatalf("%s: screen A's cycle days lost: %+v %v", step, kept, err)
		}
	}
	cycle("A")
	t12Post(t, h, map[string]any{"chat_id": "S6S", "who": who, "spec": stale.Spec, "reset": []string{"nausea"}}, 200)
	cycle("B reset nausea")
	t12Post(t, h, map[string]any{"chat_id": "S6S", "who": who, "spec": stale.Spec, "intensity": stale.Intensity, "traits": body.Traits{Feeding: "formula"}, "changed": []string{"feeding"}}, 200)
	cycle("B feeding")
	// negative: a field named takes the spec given; a legacy whole save
	// still replaces the spec
	b := stale.Spec
	b.PeriodDays = 6
	t12Post(t, h, map[string]any{"chat_id": "S6S", "who": who, "spec": b, "changed": []string{"period_days"}}, 200)
	if kept, _ := db.BodyPerson("chat:S6S", who); kept.Spec.PeriodDays != 6 || kept.Spec.CycleDays != 35 {
		t.Fatalf("period days edit: %+v", kept.Spec)
	}
	t12Post(t, h, map[string]any{"chat_id": "S6S", "who": who, "spec": stale.Spec}, 200)
	if kept, _ := db.BodyPerson("chat:S6S", who); kept.Spec != stale.Spec {
		t.Fatalf("whole save: %+v", kept.Spec)
	}
}

// review N5: a 1.7 edit (a kept value off the draw, nothing pinned) is kept
// over the story, and saving a pin on another intensity field pins it too.
func TestT12LegacyEditSurvivesFirstPin(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	who := t12Chat(t, p, db, "N5", `{"kind":"period_start","who":"n1"},{"kind":"constitution","who":"n1","trait":"cramps","level":"severe"}`)
	seed, err := db.BodySeed("chat:N5")
	if err != nil {
		t.Fatal(err)
	}
	drawn := body.DrawIntensity(seed, who)
	// a value off both the draw and the story's severe
	edit := 0
	for edit == drawn.Cramps || edit == 3 {
		edit++
	}
	legacy := drawn
	legacy.Cramps = edit
	if err := db.SetBodyPerson("chat:N5", body.Person{Who: who, Spec: body.DefaultSpec(), Intensity: &legacy}); err != nil {
		t.Fatal(err)
	}
	got := t12Get(t, h, "N5")
	if got.Intensity.Cramps != edit || got.Sources["cramps"] != "manual" {
		t.Fatalf("the 1.7 edit read: %+v %v", got.Intensity, got.Sources)
	}
	t12Same(t, got, t12Delivered(t, p, db, "N5"), []string{"no cramps", "cramps (mild)", "cramps (moderate)"}[edit])
	in := *got.Intensity
	in.Nausea = (drawn.Nausea + 1) % 4
	t12Post(t, h, map[string]any{"chat_id": "N5", "who": who, "spec": got.Spec, "intensity": in, "traits": got.Traits, "changed": []string{"nausea"}}, 200)
	got = t12Get(t, h, "N5")
	if got.Intensity.Cramps != edit || got.Sources["cramps"] != "manual" || got.Intensity.Nausea != in.Nausea || got.Sources["nausea"] != "manual" {
		t.Fatalf("the 1.7 edit lost on the first pin: %+v %v", got.Intensity, got.Sources)
	}
	kept, err := db.BodyPerson("chat:N5", who)
	if err != nil || kept.Intensity.Cramps != edit || !slices.Contains(kept.Traits.Pinned, "cramps") || !slices.Contains(kept.Traits.Pinned, "nausea") || slices.Contains(kept.Traits.Pinned, "premenstrual") {
		t.Fatalf("kept %+v %+v %v", kept.Intensity, kept.Traits, err)
	}
	// negative: without the preservation the story would read (severe)
	unpinned := kept
	unpinned.Traits.Pinned = []string{"nausea"}
	unpinned.Observed = map[string]string{"cramps": "severe"}
	if body.EffectiveIntensity(seed, who, unpinned).Cramps != 3 {
		t.Fatal("fixture: the pin is what keeps the edit")
	}
}

// Merged names: the screen's save and reset work on the settings' owner,
// keep its model start, and keep no copy under the name kept.
func TestT12MergedOwnerSaveAndReset(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := mergeChat(t, p, db, "M12", "recovery_started", "recovery_ended")
	keep, merge := ids[0], ids[1]
	spec := body.DefaultSpec()
	spec.CycleDays = 35
	if err := db.SetBodyPerson("chat:M12", body.Person{Who: merge, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MergeNames("chat:M12", keep, merge); err != nil {
		t.Fatal(err)
	}
	got := t12Get(t, h, "M12")
	before, err := db.BodyPerson("chat:M12", merge)
	if err != nil || got.Who != keep || got.Spec.CycleDays != 35 || !before.Ref.Known() || before.Intensity == nil {
		t.Fatalf("fixture: %+v / %+v %v", got, before, err)
	}
	seed, _ := db.BodySeed("chat:M12")
	if got.Sources["cycle_days"] != "manual" || got.Sources["cramps"] != "drawn" || got.Intensity.Cramps != body.DrawIntensity(seed, merge).Cramps {
		t.Fatalf("read with the owner's settings and draw: %+v %v", got.Intensity, got.Sources)
	}
	noCopy := func() {
		t.Helper()
		own, err := db.BodyPerson("chat:M12", keep)
		if err != nil || own.Intensity != nil || own.Ref.Known() || own.Spec != body.DefaultSpec() || !own.Traits.IsZero() {
			t.Fatalf("settings copied under the name kept: %+v %v", own, err)
		}
	}
	t12Post(t, h, map[string]any{"chat_id": "M12", "who": keep, "spec": got.Spec, "intensity": got.Intensity, "traits": body.Traits{Feeding: "formula"}, "changed": []string{"feeding"}}, 200)
	after, _ := db.BodyPerson("chat:M12", merge)
	if after.Ref != before.Ref || *after.Intensity != *before.Intensity || after.Spec.CycleDays != 35 || after.Traits.Feeding != "formula" || !slices.Equal(after.Traits.Pinned, []string{"feeding"}) {
		t.Fatalf("owner after the save: %+v (before %+v)", after, before)
	}
	noCopy()
	if got = t12Get(t, h, "M12"); got.Who != keep || got.Traits.Feeding != "formula" || got.Sources["feeding"] != "manual" {
		t.Fatalf("screen after the save: %+v %v", got.Traits, got.Sources)
	}
	t12Post(t, h, map[string]any{"chat_id": "M12", "who": keep, "spec": got.Spec, "reset": []string{"feeding", "cycle_days"}}, 200)
	reset, _ := db.BodyPerson("chat:M12", merge)
	if reset.Ref != before.Ref || reset.Spec.CycleDays != 28 || !reset.Traits.IsZero() {
		t.Fatalf("owner after the reset: %+v", reset)
	}
	noCopy()
	if got = t12Get(t, h, "M12"); got.Sources["feeding"] != "default" || got.Sources["cycle_days"] != "default" || got.State.CycleRef == "" {
		t.Fatalf("screen after the reset: %+v %v", got.State, got.Sources)
	}
}
