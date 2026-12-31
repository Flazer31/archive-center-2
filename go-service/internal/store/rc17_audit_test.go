package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestRC17EffectSubjectAndPriorCoordinate(t *testing.T) {
	for _, literal := range []string{"PRIVATE43", "731"} {
		t.Run(literal, func(t *testing.T) {
			db := testDB(t)
			const body = "The code was updated."
			s := lifecycle.Restore("chat:rc17-effect-subject", []*lifecycle.Turn{
				detailFixtureTurn(1, "The witness departs."),
				detailFixtureTurn(2, "The original code was filed."),
				detailFixtureTurn(3, body),
				detailFixtureTurn(4, "The original entry was sealed."),
			}, nil)
			detailSaveSession(t, db, s)
			_, witness := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n2","name":"Off-turn Witness","type":"person"}]}`)
			_, prior := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
				"memories":[{"id":"m1","kind":"event","body":"The original code was filed.","effects":[
				{"about":"n1+%s","slot":"code","value":%q}]}]}`, witness.Names[0].ID, literal))
			priorRef := prior.Memories[0].ID + ".1"
			_, current := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":%q,"effects":[
				{"about":%q,"slot":"code","before":%q,"value":"PUBLIC44"},
				{"slot":"status","value":"reviewed"}]}]}`, body, priorRef, literal))
			id := current.Memories[0].ID
			if _, err := db.sql.Exec(`UPDATE logical_turns SET off=TRUE WHERE session_key=? AND turn_id=1`, s.Key); err != nil {
				t.Fatal(err)
			}
			role := rc9Player(t, db, s.Key, prior.Names[0].ID)
			if !role.Allows(priorRef) || role.AllowsTargetMeta(priorRef) {
				t.Fatal("fixture needs a readable coordinate with a concealed composite subject")
			}
			m := role.evaluator.book.byID[id]
			effect := m.Effects[0]
			if effect.About != priorRef || effect.Before != literal || len(effect.Was)+len(m.Was) != 0 {
				t.Fatalf("fixture needs exact stored history with no was edge: %+v", effect)
			}
			if !role.hiddenSubject(effect.About) {
				t.Error("effect subject exposed the concealed coordinate")
			}
			if role.evaluator.beforeAllowed(m, effect, RecordProtection{}, role) {
				t.Error("role evaluation allowed the concealed prior value")
			}
			detail, masked, err := db.ReadSpoilerMemoryDetail(s.Key, 3, id, "", 20, role)
			if err != nil || masked || len(detail.Memory.Effects) != 1 || detail.Memory.Effects[0].Value != "reviewed" {
				t.Errorf("role detail should retain only the independent effect: %+v, masked=%t, err=%v", detail.Memory.Effects, masked, err)
			}

			// Add a retained boundary for the public delivery path, which has no viewer role.
			detailSave(t, db, turnSource(s, 3), fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":["Guard"]}]}`, priorRef))
			d := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: body, Chars: 4000, Only: map[string]bool{id: true}})
			if !slices.Contains(d.IDs, id) || !strings.Contains(d.PDFBlock, "PUBLIC44") || strings.Contains(d.PDFBlock, literal) {
				t.Errorf("public delivery should retain the new value and strip the prior value: %q", d.PDFBlock)
			}
		})
	}
}
