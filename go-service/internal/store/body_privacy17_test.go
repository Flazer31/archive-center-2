package store

import (
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// p17Turn is turn n of a chat on a calendar day.
func p17Turn(chat string, n int, date string) memory.Source {
	return memory.Source{Session: chat, Turn: n, Dates: map[string]string{"clock": date}, Responses: []memory.SourceResponse{{Seq: 1, Data: "장면"}}}
}

// p17Lines reads the chat's body lines over the given turns, names as stored.
func p17Lines(t *testing.T, db *DB, names map[string]string, turns ...memory.Source) ([]body.State, string) {
	t.Helper()
	var scope []memory.ScopedTurn
	for _, s := range turns {
		scope = append(scope, memory.ScopedTurn{Source: s, Confirmed: true})
	}
	states, err := db.BodyStates(turns[0].Session, scope)
	if err != nil {
		t.Fatal(err)
	}
	name := func(id string) string {
		if n, ok := names[id]; ok {
			return n
		}
		return id
	}
	// the pregnancy's line (other body lines may follow it)
	for _, l := range body.Lines(states, name) {
		if strings.Contains(l, ": pregnancy confirmed ") {
			return states, l
		}
	}
	t.Fatalf("no pregnancy line: %v", body.Lines(states, name))
	return nil, ""
}

func p17Names(it Items) (map[string]string, map[string]string) {
	byID, byName := map[string]string{}, map[string]string{}
	for _, n := range it.Names {
		byID[n.ID], byName[n.Name] = n.Name, n.ID
	}
	return byID, byName
}

// RP2-P1/P2 end to end: the critic writes who knows of the pregnancy on a
// memory of it (not the body event); the body line names him as kept from
// it, and a later turn's knows on that memory moves him to those who know.
func TestBodyPregnancyAwarenessFromMemory(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:p17-memory"
	t1 := p17Turn(chat, 1, "2026/03/01")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"소연"},{"id":"n2","name":"민호"}],`+
		`"memories":[{"id":"m1","kind":"fact","about":"n1","body":"소연의 회임","knows":[{"who":"n1"}],"hide_from":["n2"],"q":"장면"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","q":"장면"}]}`)
	names, ids := p17Names(it)
	if len(it.Memories) != 1 || ids["소연"] == "" || ids["민호"] == "" {
		t.Fatalf("saved T1: %+v", it)
	}
	states, before := p17Lines(t, db, names, t1)
	if !strings.HasSuffix(before, " | knows: 소연 | unaware, hide from: 민호") {
		t.Fatalf("before telling him:\n%s", before)
	}
	if len(states) != 1 || states[0].Pregnancy == nil || len(states[0].Pregnancy.Unaware) != 0 {
		t.Fatalf("the father's secret is another matter: %+v", states)
	}

	// T4: she tells him; the critic refers to the T1 memory with his knows
	t4 := p17Turn(chat, 4, "2026/03/10")
	if _, _, notes := a24Save(t, db, t4, `{"memories":[{"ref":"`+it.Memories[0].ID+`","knows":[{"who":"`+ids["민호"]+`"}],"q":"장면"}]}`); len(notes) > 0 {
		t.Logf("T4 notes: %v", notes)
	}
	_, after := p17Lines(t, db, names, t1, t4)
	if !strings.Contains(after, " | knows: 소연, 민호") || strings.Contains(after, "hide from") {
		t.Fatalf("after telling him:\n%s", after)
	}
	// read without T4 (a reroll took it away), he is kept from it again
	if _, again := p17Lines(t, db, names, t1); again != before {
		t.Fatalf("without T4:\n%s\nwant:\n%s", again, before)
	}
}

// The awareness the critic writes on the body event itself is kept with
// persistent ids and read on the line.
func TestBodyPregnancyAwarenessOnEvent(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:p17-event"
	t1 := p17Turn(chat, 1, "2026/03/01")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"소연"},{"id":"n2","name":"민호"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","knows":[{"who":"n1"}],"unaware":["n2"],"hide_from":"n2","q":"장면"}]}`)
	names, ids := p17Names(it)
	var detail string
	if err := db.sql.QueryRow(`SELECT detail FROM body_events WHERE session_key=? AND kind='pregnancy_confirmed'`, chat).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, `"who":"`+ids["소연"]+`"`) || !strings.Contains(detail, `"hide_from":["`+ids["민호"]+`"]`) || strings.Contains(detail, `"n2"`) {
		t.Fatalf("stored ids: %s", detail)
	}
	if _, l := p17Lines(t, db, names, t1); !strings.HasSuffix(l, " | knows: 소연 | unaware, hide from: 민호") {
		t.Fatalf("event awareness:\n%s", l)
	}
	t4 := p17Turn(chat, 4, "2026/03/10")
	a24Save(t, db, t4, `{"body_events":[{"kind":"pregnancy_confirmed","who":"`+ids["소연"]+`","knows":[{"who":"`+ids["민호"]+`"}],"q":"장면"}]}`)
	if _, l := p17Lines(t, db, names, t1, t4); !strings.Contains(l, " | knows: 소연, 민호") || strings.Contains(l, "hide from") {
		t.Fatalf("told on a later event:\n%s", l)
	}
}

// Two women confirmed pregnant in one turn: each pregnancy takes only the
// awareness on memories about her (by about or by name), not the other's.
func TestBodyPregnancyAwarenessTwoWomenOneTurn(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:p17-two"
	t1 := p17Turn(chat, 1, "2026/03/01")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"소연"},{"id":"n2","name":"민호"},{"id":"n3","name":"지은"},{"id":"n4","name":"태호"}],`+
		`"memories":[{"id":"m1","kind":"fact","about":"n1","body":"소연의 회임","hide_from":["n2"],"q":"장면"},`+
		`{"id":"m2","kind":"fact","body":"태호는 지은의 임신을 모른다","hide_from":["n4"],"q":"장면"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","q":"장면"},`+
		`{"kind":"pregnancy_confirmed","who":"n3","visibility":"private","q":"장면"}]}`)
	_, ids := p17Names(it)
	if len(it.Memories) != 2 || ids["소연"] == "" || ids["지은"] == "" {
		t.Fatalf("saved T1: %+v", it)
	}
	var scope []memory.ScopedTurn
	scope = append(scope, memory.ScopedTurn{Source: t1, Confirmed: true})
	states, err := db.BodyStates(chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	hidden := map[string][]string{}
	for _, s := range states {
		if s.Pregnancy != nil {
			hidden[s.Who] = s.Pregnancy.HiddenFrom
		}
	}
	if len(hidden) != 2 {
		t.Fatalf("states %+v", states)
	}
	if h := hidden[ids["소연"]]; len(h) != 1 || h[0] != ids["민호"] {
		t.Fatalf("소연 hidden from %v", h)
	}
	if h := hidden[ids["지은"]]; len(h) != 1 || h[0] != ids["태호"] {
		t.Fatalf("지은 hidden from %v", h)
	}
}

// A pregnancy with no awareness about it is written as before: a secret on
// a memory that is not about the pregnancy does not reach its line.
func TestBodyPregnancyWithoutAwarenessUnchanged(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:p17-none"
	t1 := p17Turn(chat, 1, "2026/03/01")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"소연"},{"id":"n2","name":"민호"}],`+
		`"memories":[{"id":"m1","kind":"fact","about":"n1","body":"소연은 편지를 숨겼다","hide_from":["n2"],"q":"장면"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","paternity":{"status":"confirmed","candidates":["n2"],"unaware":["n1"]},"q":"장면"}]}`)
	names, _ := p17Names(it)
	states, l := p17Lines(t, db, names, t1)
	if len(states) != 1 || states[0].Pregnancy == nil {
		t.Fatalf("states %+v", states)
	}
	if p := states[0].Pregnancy; len(p.KnownBy)+len(p.HiddenFrom) != 0 {
		t.Fatalf("pregnancy %+v", p)
	}
	for _, f := range states[0].Facts {
		if len(f.Aware) != 0 {
			t.Fatalf("fact %+v", f)
		}
	}
	want := "- body 소연 [story fact, private]: pregnancy confirmed " + states[0].Pregnancy.Since.Text() + "; modeled term ends " + states[0].Pregnancy.BirthDay.Text() +
		" (modeled, not known to anyone); parent established: 민호 (secret: 소연 do not know who the father is)"
	if l != want {
		t.Fatalf("lines:\n%s\nwant:\n%s", l, want)
	}
}
