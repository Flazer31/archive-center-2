package store

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

func TestLive16ResolverPersistentCase(t *testing.T) {
	r := resolver{ids: map[string]string{"n1": "N99", "n21": "N98", "m1": "M99", "n2": ""}, effects: map[string]int{"m1": 2}, persistent: map[string]bool{"N1": true, "N21": true, "N2": true, "M1": true, "M21": true}}
	for input, want := range map[string]string{"n1": "N99", "n21": "N98", "n2": "n2", "m1": "M99", "m1.2": "M99.2", "m1.3": "m1.3", "m21": "M21", "m21.2": "M21.2", "m404.2": "m404.2", "m1.0": "m1.0", "n2.1": "n2.1", "n404": "n404"} {
		if got := r.ref(input); got != want {
			t.Errorf("ref(%q) = %q, want %q", input, got, want)
		}
	}
	delete(r.ids, "n21")
	m := r.memory(memory.Memory{About: "n21", Effects: []memory.Effect{{About: "n21"}}, Time: "body = 2027-04-02"})
	if m.About != "N21" || m.Effects[0].About != "N21" || m.Time != "2027-04-02" {
		t.Fatal(m)
	}
}

func TestLive16EntityMatch(t *testing.T) {
	names := []memory.KnownName{{ID: "N27", Name: "서라희", Type: "person", Q: "first person"}}
	for _, tc := range []struct {
		name, kind, quote string
		want              int64
	}{
		{"서라희", "person", "", 27},
		{"서라희", "person", "first person", 27},
		// the one namesake is reused; a differing quote only disambiguates
		{"서라희", "person", "different person", 27},
		{"서라희", "place", "", 0},
		{"other", "person", "", 0},
	} {
		if got := matchingEntity(memory.Entity{Name: tc.name, Type: tc.kind, Q: tc.quote}, names, revisionClaims{}); got != tc.want {
			t.Fatalf("%+v: %d", tc, got)
		}
	}
	claims := revisionClaims{}
	claims.claim("names", 27)
	if matchingEntity(memory.Entity{Name: "서라희", Type: "person"}, names, claims) != 0 {
		t.Fatal("two declarations collapsed")
	}
	names = append(names, memory.KnownName{ID: "N33", Name: "서라희", Type: "person", Q: "second person"})
	if matchingEntity(memory.Entity{Name: "서라희", Type: "person"}, names, revisionClaims{}) != 0 {
		t.Fatal("ambiguous namesakes merged")
	}
	names = []memory.KnownName{{ID: "N27", Name: "서라희", Type: "person"}}
	if matchingEntity(memory.Entity{Name: "서라희", Type: "person", Q: "first person"}, names, revisionClaims{}) != 27 {
		t.Fatal("unquoted prior entity was not reused")
	}
}

func TestLive16LegacyDateDelivery(t *testing.T) {
	for _, date := range []string{"body = 2027-04-02", "date = 2027/04/02", "date: 2027/04/02", "date = body = 2027-04-02", "2027-04-02"} {
		got := deliveryLineOn(time.Date(2027, 4, 5, 0, 0, 0, 0, time.UTC), memory.KnownMemory{ID: "M1", Date: date, Memory: memory.Memory{Kind: "fact", About: "n21", Body: "remembered"}}, map[string]string{"N21": "강도윤"}, "", nil)
		if !strings.Contains(got, "3일 전") || !strings.Contains(got, "강도윤") || strings.Contains(got, "n21") || strings.Contains(got, "body =") {
			t.Fatal(got)
		}
	}
}

func TestLive16AcrossTurnReuseAndLowercase(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:live16")
	s.ActiveTurns()[0].Dates = map[string]string{"date": "2027/04/02"}
	detailSaveSession(t, db, s)
	_, first := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"서라희","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"first"}]}`)
	old := first.Names[0].ID
	j, second := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[1]), fmt.Sprintf(`{"entities":[{"id":"n1","name":"서라희","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":%q,"body":"second","effects":[{"about":%q,"value":"changed"}]}]}`, strings.ToLower(old), strings.ToLower(old)))
	var issued string
	if err := db.sql.QueryRow(`SELECT item_id FROM gen_items WHERE job_id=? AND arr='entities'`, j.ID).Scan(&issued); err != nil {
		t.Fatal(err)
	}
	if issued != old || second.Memories[0].About != old || second.Memories[0].Effects[0].About != old || count(t, db, "names") != 1 {
		t.Fatalf("reuse: %+v", second)
	}
	// A current declaration wins even when its lowercase ID spells an old ID.
	_, third := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[2]), fmt.Sprintf(`{"entities":[{"id":%q,"name":"other person","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":%q,"body":"third"}]}`, strings.ToLower(old), strings.ToLower(old)))
	if third.Memories[0].About == old || third.Memories[0].About != third.Names[0].ID {
		t.Fatal("temporary ID lost priority", third)
	}
	// A later declaration without any memory must not create an orphan name.
	j4, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[3]), `{"entities":[{"id":"n1","name":"서라희","type":"person"}]}`)
	if err := db.sql.QueryRow(`SELECT item_id FROM gen_items WHERE job_id=? AND arr='entities'`, j4.ID).Scan(&issued); err != nil || issued != old || count(t, db, "names") != 2 {
		t.Fatal("orphan name", issued, err)
	}
	// Simulate an old row that was already stored with a lowercase reference.
	if _, err := db.sql.Exec(`UPDATE memories SET detail=JSON_SET(detail,'$.about',?) WHERE id=?`, strings.ToLower(old), second.Memories[0].ID[1:]); err != nil {
		t.Fatal(err)
	}
	listed, err := db.ChatMemories(s.Key, memory.Own(s))
	if err != nil || len(listed) != 3 {
		t.Fatal(listed, err)
	}
	if listed[0].Date != "2027/04/02" || listed[0].When.Text != "2027/04/02" || listed[1].About != "서라희" || listed[1].PersonRef != old {
		t.Fatalf("legacy list/date: %+v", listed)
	}
}

func TestLive16PriorExactBeforeFallback(t *testing.T) {
	names := []memory.KnownName{{ID: "N27", Name: "Bob", Type: "person", Q: "A"}, {ID: "N28", Name: "Bob", Type: "person", Q: "B"}}
	claims := revisionClaims{}
	quoted := memory.Entity{Name: "Bob", Type: "person", Q: "A"}
	id := matchEntity(quoted, names, claims, true)
	claims.claim("names", id)
	if id != 27 || matchingEntity(memory.Entity{Name: "Bob", Type: "person"}, names, claims) != 28 {
		t.Fatal("exact quote was stolen")
	}
}

func TestLive16TurnThreeNewQuote(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:quotes")
	if _, err := db.sql.Exec(`ALTER TABLE names AUTO_INCREMENT=27`); err != nil {
		t.Fatal(err)
	}
	_, first := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"서라희","type":"person","q":"A"}]}`)
	if first.Names[0].ID != "N27" {
		t.Fatal(first.Names)
	}
	j, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[2]), `{"entities":[{"id":"n1","name":"서라희","type":"person","q":"B"}]}`)
	var id string
	// a new quote of the one namesake reuses it (issue #8): no duplicate row
	if err := db.sql.QueryRow(`SELECT item_id FROM gen_items WHERE job_id=? AND arr='entities'`, j.ID).Scan(&id); err != nil || id != first.Names[0].ID || count(t, db, "names") != 1 {
		t.Fatal(id, err)
	}
}

func TestLive16RemakePriorAndOwnedNames(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:remake-bob")
	_, first := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"Bob","type":"person","q":"A"}]}`)
	src := memory.SourceOf(s.Key, s.ActiveTurns()[1])
	raw := `{"entities":[{"id":"n1","name":"Bob","type":"person","q":"A"},{"id":"n2","name":"Bob","type":"person","q":"B"}]}`
	j, _ := detailSave(t, db, src, raw)
	issued := func(job int64, pos int) string {
		var id string
		if err := db.sql.QueryRow(`SELECT item_id FROM gen_items WHERE job_id=? AND arr='entities' AND pos=?`, job, pos).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	prior, owned := issued(j.ID, 0), issued(j.ID, 1)
	if prior != first.Names[0].ID || prior == owned {
		t.Fatal(prior, owned)
	}
	for i := 0; i < 2; i++ {
		if err := db.RemakeGeneration(src); err != nil {
			t.Fatal(err)
		}
		j, _ = detailSave(t, db, src, `{"entities":[{"id":"n2","name":"Bob","type":"person","q":"B"},{"id":"n1","name":"Bob","type":"person","q":"A"}]}`)
		if issued(j.ID, 0) != owned || issued(j.ID, 1) != prior {
			t.Fatal("remake swapped owners")
		}
	}
}

func TestLive16UnrelatedLowercaseName(t *testing.T) {
	db := testDB(t)
	a := fix16Session(t, db, "chat:private")
	_, first := detailSave(t, db, memory.SourceOf(a.Key, a.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"private name","type":"person"}]}`)
	ref := strings.ToLower(first.Names[0].ID)
	b := fix16Session(t, db, "chat:unrelated")
	_, _ = detailSave(t, db, memory.SourceOf(b.Key, b.ActiveTurns()[0]), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":%q,"body":"unresolved"}]}`, ref))
	names, _, err := db.namesAndTypes([]string{ref, first.Names[0].ID})
	if err != nil || names[ref] != "" {
		t.Fatal(names, err)
	}
	listed, err := db.ChatMemories(b.Key, memory.Own(b))
	if err != nil || len(listed) != 1 || listed[0].About != ref || listed[0].PersonRef != ref {
		t.Fatal(listed, err)
	}
}

func TestLive16UnquotedCannotStealExact(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:exact-first")
	_, old := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"Bob","type":"person","q":"A"},{"id":"n2","name":"Bob","type":"person","q":"B"}]}`)
	j, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[1]), `{"entities":[{"id":"n1","name":"Bob","type":"person"},{"id":"n2","name":"Bob","type":"person","q":"A"}]}`)
	var first, second string
	if err := db.sql.QueryRow(`SELECT item_id FROM gen_items WHERE job_id=? AND arr='entities' AND pos=0`, j.ID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err := db.sql.QueryRow(`SELECT item_id FROM gen_items WHERE job_id=? AND arr='entities' AND pos=1`, j.ID).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if first != old.Names[1].ID || second != old.Names[0].ID || count(t, db, "names") != 2 {
		t.Fatal(first, second, old.Names)
	}
}

func TestLive16RemakeUnquotedPriorAndOwned(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:unquoted-remake")
	_, old := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"Bob","type":"person","q":"T1 evidence"}]}`)
	src := memory.SourceOf(s.Key, s.ActiveTurns()[1])
	raw := `{"entities":[{"id":"n1","name":"Bob","type":"person"},{"id":"n2","name":"Bob","type":"person"}]}`
	j, _ := detailSave(t, db, src, raw)
	var owned string
	if err := db.sql.QueryRow(`SELECT item_id FROM gen_items WHERE job_id=? AND arr='entities' AND pos=1`, j.ID).Scan(&owned); err != nil {
		t.Fatal(err)
	}
	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	j, _ = detailSave(t, db, src, raw)
	var first, second string
	if err := db.sql.QueryRow(`SELECT item_id FROM gen_items WHERE job_id=? AND arr='entities' AND pos=0`, j.ID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err := db.sql.QueryRow(`SELECT item_id FROM gen_items WHERE job_id=? AND arr='entities' AND pos=1`, j.ID).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if first != old.Names[0].ID || second != owned || first == second {
		t.Fatal(first, second, owned)
	}
}
