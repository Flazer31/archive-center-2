package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestRC19CanonicalReference(t *testing.T) {
	for ref, want := range map[string]string{
		" m07.01 ": "M7.1", " M07.01 ": "M7.1", "m07.01": "M7.1",
		" n04 ": "N4", " r02 ": "R2", " l05 ": "L5", " s01 ": "S1",
		" Dr. Kim ": " Dr. Kim ", "Raven Vale": "Raven Vale", " m7.x ": " m7.x ",
		"M0": "M0", "m0": "m0", " m00.01 ": " m00.01 ",
		" m9223372036854775808 ":   " m9223372036854775808 ",
		" m7.9223372036854775808 ": " m7.9223372036854775808 ",
	} {
		if got := canonicalReference(ref); got != want {
			t.Errorf("canonicalReference(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestRC19WhitespaceEffectSubjectStripsPriorValues(t *testing.T) {
	for _, literal := range []string{"731", "PRIVATE43"} {
		t.Run(literal, func(t *testing.T) {
			db := testDB(t)
			const body, priorRef, subject = "The code was updated.", "M7.1", " m07.01 "
			s := lifecycle.Restore("chat:rc19-prior", []*lifecycle.Turn{
				detailFixtureTurn(1, "The witness departs."), detailFixtureTurn(2, "The original code was filed."),
				detailFixtureTurn(3, body), detailFixtureTurn(4, "The original entry was sealed."),
			}, nil)
			detailSaveSession(t, db, s)
			wave2SQL(t, db, `ALTER TABLE memories AUTO_INCREMENT=7`)
			_, witness := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n2","name":"Off-turn Witness","type":"person"}]}`)
			_, prior := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
				"memories":[{"id":"m1","kind":"event","body":"The original code was filed.","effects":[
				{"about":"n1+%s","slot":"code","value":%q}]}]}`, witness.Names[0].ID, literal))
			if got := prior.Memories[0].EffectRef(0); got != priorRef {
				t.Fatalf("prior effect is %s, want %s", got, priorRef)
			}
			_, current := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":%q,"effects":[
				{"about":%q,"slot":"code","before":%q,"delta":%q,"value":"PUBLIC44"},{"slot":"status","value":"reviewed"}]}]}`,
				body, priorRef, literal, "from "+literal))
			id := current.Memories[0].ID
			wave2SQL(t, db, `UPDATE memories SET detail=JSON_SET(detail,'$.effects[0].about',?) WHERE id=?`, subject, strings.TrimPrefix(id, "M"))
			wave2SQL(t, db, `UPDATE logical_turns SET off=TRUE WHERE session_key=? AND turn_id=1`, s.Key)

			role := rc9Player(t, db, s.Key, prior.Names[0].ID)
			m := role.evaluator.book.byID[id]
			if !role.Allows(priorRef) || role.AllowsTargetMeta(priorRef) ||
				m.Effects[0].About != subject || m.Effects[0].Before != literal || len(m.Was)+len(m.Effects[0].Was) != 0 {
				t.Fatalf("fixture needs a concealed predecessor and an exact legacy subject without a was edge: %+v", m)
			}
			if role.evaluator.beforeAllowed(m, m.Effects[0], RecordProtection{}, role) {
				t.Error("spoiler role allowed the concealed prior value")
			}
			detail, masked, err := db.ReadSpoilerMemoryDetail(s.Key, 3, id, "", 20, role)
			if err != nil || masked || len(detail.Memory.Effects) != 1 || detail.Memory.Effects[0].Value != "reviewed" {
				t.Errorf("spoiler detail should keep only the independent effect: %+v, masked=%t, err=%v", detail.Memory.Effects, masked, err)
			}
			detailSave(t, db, turnSource(s, 3), fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":["Guard"]}]}`, priorRef))
			d := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: body, Chars: 4000, Only: map[string]bool{id: true}})
			if !slices.Contains(d.IDs, id) || !strings.Contains(d.PDFBlock, "PUBLIC44") || strings.Contains(d.PDFBlock, literal) {
				t.Errorf("public delivery should retain the new value and strip the prior value: %q", d.PDFBlock)
			}
		})
	}
}

func TestRC19UnmatchedCopiedPropsDoNotOverlap(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	s, turn := wave2PropFixture(t, db, "chat:rc19-copy", 7)
	job, _ := detailSave(t, db, turnSource(s, 0), `{"memories":[{"id":"m1","kind":"fact","body":"A routine check."}]}`)
	loc := wave2PropDraft(s, turn, job, "assistant", "rune")
	wave2MakeProp(t, db, loc, "Private archive", "", "", true)
	wave2MakeProp(t, db, loc, "Public archive", "", "", false)

	const dest = "chat:rc19-copy-unmatched"
	if result, err := db.ChatOperation("copy", s.Key, dest, false); err != nil || result.UnmatchedTurns != 1 {
		t.Fatalf("unmatched copy: %+v (%v)", result, err)
	}
	_, all, err := db.ListProps(t.Context(), dest, true)
	if err != nil || len(all) != 2 || all[0].Secret == all[1].Secret {
		t.Fatalf("expected one secret and one public archive: %+v (%v)", all, err)
	}
	for _, prop := range all {
		if loc := prop.Locator; loc.TurnID != 0 || loc.RowKey != "" || loc.RowRole != "assistant" {
			t.Fatalf("expected unmatched assistant archive: %+v", loc)
		}
	}
	_, visible, err := db.ListProps(t.Context(), dest, false)
	if err != nil || len(visible) != 1 || visible[0].Title != "Public archive" || visible[0].Secret {
		t.Errorf("expected the independent public archive: %+v (%v)", visible, err)
	}
}
