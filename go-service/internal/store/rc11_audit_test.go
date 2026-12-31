package store

import (
	"fmt"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestRC11LinkQuoteProtectsPropSource(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	first, second := detailFixtureTurn(1, "A vault was found."), detailFixtureTurn(2, "The door opened.")
	s := lifecycle.Restore("chat:rc11-quote", []*lifecycle.Turn{first, second}, nil)
	detailSaveSession(t, db, s)
	_, initial := detailSave(t, db, memory.SourceOf(s.Key, first), `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Raven Vale","type":"person","hide_from":["n1"]}],
		"memories":[{"id":"m1","kind":"event","body":"The door unlocked."},{"id":"m2","kind":"event","body":"The door opened."}]}`)
	job, items := detailSave(t, db, memory.SourceOf(s.Key, second), fmt.Sprintf(`{"links":[
		{"id":"l1","from":%q,"to":%q,"rel":"causes","q":"Raven Vale opened it."}]}`, initial.Memories[0].ID, initial.Memories[1].ID))
	role := rc9Player(t, db, s.Key, initial.Names[0].ID)
	if len(items.Links) != 1 || !role.Allows(items.Links[0].ID) || role.AllowsText("Raven Vale opened it.") {
		t.Fatalf("fixture needs a public link coordinate with a protected quote: %+v", items.Links)
	}
	rc10HiddenTurnAndArchive(t, db, s, second, job, nil, role)
}

func TestRC11LinkEndpointProtectsPropPrior(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse=%t", reverse), func(t *testing.T) {
			db := testDB(t)
			wave2SetPropsEnabled(t, db, true)
			first, second, third := detailFixtureTurn(1, "The vault was sealed."),
				detailFixtureTurn(2, "The code changed."), detailFixtureTurn(3, "A later link was recorded.")
			s := lifecycle.Restore("chat:rc11-endpoint", []*lifecycle.Turn{first, second, third}, nil)
			detailSaveSession(t, db, s)
			_, initial := detailSave(t, db, memory.SourceOf(s.Key, first), `{"entities":[
				{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"}],
				"memories":[{"id":"m1","kind":"event","body":"The old code was set.","hide_from":["n1"],
				"effects":[{"about":"n2","slot":"code","value":"AX17"}]},
				{"id":"m2","kind":"event","body":"The vault was inspected."}]}`)
			viewer, guard := initial.Names[0].ID, initial.Names[1].ID
			_, changed := detailSave(t, db, memory.SourceOf(s.Key, second), fmt.Sprintf(`{"memories":[
				{"id":"m1","kind":"event","body":"The code changed.","knows":[{"who":%q}],
				"effects":[{"about":%q,"slot":"code","before":"AX17","value":"PUBLIC43"}]}]}`, viewer, guard))
			id := changed.Memories[0].ID
			from, to := id, initial.Memories[1].ID
			if reverse {
				from, to = to, from
			}
			job, items := detailSave(t, db, memory.SourceOf(s.Key, third), fmt.Sprintf(`{"links":[
				{"id":"l1","from":%q,"to":%q,"rel":"causes"}]}`, from, to))
			role := rc9Player(t, db, s.Key, viewer)
			if len(items.Links) != 1 || !role.Allows(items.Links[0].ID) ||
				!role.Allows(id) || !role.Allows(id+".1") || !role.RedactsPriorValues(id) {
				t.Fatalf("fixture needs a readable link and endpoint with a protected prior: %+v", items.Links)
			}
			rc10HiddenTurnAndArchive(t, db, s, third, job, nil, role)
		})
	}
}

func TestRC11MatchedCopySealsSourceProtection(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	source, originalTurn := wave2PropFixture(t, db, "chat:rc11-copy-source", 7)
	dest, matchedTurn := wave2PropFixture(t, db, "chat:rc11-copy-dest", 8)
	job, _ := detailSave(t, db, memory.SourceOf(source.Key, originalTurn), `{"memories":[
		{"id":"m1","kind":"fact","body":"The vault code is AX17.","hide_from":["Guard"]}]}`)
	public, _ := detailSave(t, db, memory.SourceOf(dest.Key, matchedTurn), `{"memories":[
		{"id":"m1","kind":"fact","body":"An unrelated public record."}]}`)
	prop := wave2MakeProp(t, db, wave2PropDraft(source, originalTurn, job, "assistant", "rune"), "Vault code", "", "", false)
	if prop.Secret {
		t.Fatal("fixture needs protection derived from the source job")
	}
	rc9HiddenArchive(t, db, source.Key, prop.ID, nil)
	if result, err := db.ChatOperation("copy", source.Key, dest.Key, false); err != nil || result.UnmatchedTurns != 0 || result.CopiedTurns != 0 {
		t.Fatalf("expected a matched turn with its own job: %+v (%v)", result, err)
	}
	_, list, err := db.ListProps(t.Context(), dest.Key, true)
	if err != nil || len(list) != 1 || !list[0].Secret || list[0].Locator.TurnID != matchedTurn.ID {
		t.Fatalf("matched archive must carry source protection: %+v (%v)", list, err)
	}
	if live, err := db.JobFor(memory.SourceOf(dest.Key, matchedTurn)); err != nil || live.ID != public.ID {
		t.Fatalf("destination must keep its public job: %+v (%v)", live, err)
	}
	id := list[0].ID
	rc9HiddenArchive(t, db, dest.Key, id, nil)
	// A repeat copy must also seal a matching archive written before this fix.
	wave2SQL(t, db, `UPDATE prop_archives SET secret=0 WHERE id=?`, id)
	if _, err := db.ChatOperation("copy", source.Key, dest.Key, false); err != nil {
		t.Fatal(err)
	}
	_, list, err = db.ListProps(t.Context(), dest.Key, true)
	if err != nil || len(list) != 1 || list[0].ID != id || !list[0].Secret {
		t.Fatalf("repeat copy must seal the existing archive in place: %+v (%v)", list, err)
	}
	rc9HiddenArchive(t, db, dest.Key, id, nil)
}

func TestRC11OffTurnOwnedMemoryProtectsArchive(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	first, second := detailFixtureTurn(1, "A witness arrived."), detailFixtureTurn(2, "A record was filed.")
	s := lifecycle.Restore("chat:rc11-off-turn", []*lifecycle.Turn{first, second}, nil)
	detailSaveSession(t, db, s)
	_, names := detailSave(t, db, memory.SourceOf(s.Key, first), `{"entities":[{"id":"n1","name":"Viewer","type":"person"}]}`)
	job, record := detailSave(t, db, memory.SourceOf(s.Key, second), `{"memories":[
		{"id":"m1","kind":"fact","body":"An ordinary public record."}]}`)
	prop := wave2MakeProp(t, db, wave2PropDraft(s, second, job, "assistant", "rune"), "Filed record", "", "", false)
	if prop.Secret || prop.MemoryID != "" || prop.Locator.JobID != job.ID {
		t.Fatalf("fixture needs an unlinked archive with an owned job: %+v", prop)
	}
	if _, list, err := db.ListProps(t.Context(), s.Key, false); err != nil || len(list) != 1 {
		t.Fatalf("archive must be public while its turn is enabled: %+v (%v)", list, err)
	}
	second.Off = true
	detailSaveSession(t, db, s)
	role := rc9Player(t, db, s.Key, names.Names[0].ID)
	if _, ok := role.evaluator.Project(record.Memories[0].ID, nil, nil, AwarenessPlacement{}); ok {
		t.Fatal("fixture memory must be outside the active scope")
	}
	rc9HiddenArchive(t, db, s.Key, prop.ID, nil)
	rc9HiddenArchive(t, db, s.Key, prop.ID, role)
}
