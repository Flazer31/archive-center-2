package store

import (
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestRC12MatchedCopySealsExplicitSecret(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	source, sourceTurn := wave2PropFixture(t, db, "chat:rc12-source", 7)
	dest, destTurn := wave2PropFixture(t, db, "chat:rc12-dest", 8)
	sourceJob, _ := detailSave(t, db, memory.SourceOf(source.Key, sourceTurn), `{"memories":[
		{"id":"m1","kind":"fact","body":"A public source record."}]}`)
	destJob, _ := detailSave(t, db, memory.SourceOf(dest.Key, destTurn), `{"memories":[
		{"id":"m1","kind":"fact","body":"An unrelated public record."}]}`)
	prop := wave2MakeProp(t, db, wave2PropDraft(source, sourceTurn, sourceJob, "assistant", "rune"), "Ledger", "", "", false)
	copyChat := func() PropListItem {
		t.Helper()
		if result, err := db.ChatOperation("copy", source.Key, dest.Key, false); err != nil || result.UnmatchedTurns != 0 || result.CopiedTurns != 0 {
			t.Fatalf("expected matched dialogue: %+v (%v)", result, err)
		}
		if job, err := db.JobFor(memory.SourceOf(dest.Key, destTurn)); err != nil || job.ID != destJob.ID {
			t.Fatalf("expected the destination's own public job: %+v (%v)", job, err)
		}
		_, list, err := db.ListProps(t.Context(), dest.Key, true)
		if err != nil || len(list) != 1 || list[0].Locator.TurnID != destTurn.ID {
			t.Fatalf("expected one matched archive: %+v (%v)", list, err)
		}
		return list[0]
	}
	initial := copyChat()
	if initial.Secret {
		t.Fatalf("initial copy must be public: %+v", initial)
	}
	secret := true
	if updated, err := db.UpdateProp(t.Context(), source.Key, prop.ID, PropPatch{Secret: &secret}); err != nil || !updated.Secret {
		t.Fatalf("mark source archive secret: %+v (%v)", updated, err)
	}
	if repeated := copyChat(); repeated.ID != initial.ID || !repeated.Secret {
		t.Fatalf("repeat copy must seal the existing archive: %+v", repeated)
	}
	rc9HiddenArchive(t, db, dest.Key, initial.ID, nil)
}
