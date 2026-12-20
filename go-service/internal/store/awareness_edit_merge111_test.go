package store

import (
	"testing"

	"archivecenter2/goservice/internal/memory"
)

// A manual row added for a person, whose name is then merged into another
// and the turn remade, is replayed on the merged person (manualAwarenessOps);
// the memory screen keeps its 직접 추가 badge. Generated rows stay unbadged.
func TestAwarenessEditManualBadgeAfterMergeAndRemake(t *testing.T) {
	f := aeStart(t, "chat:AE111", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	raw := `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"},{"id":"n3","name":"Cy"},{"id":"n4","name":"Dee"}],
	 "memories":[{"id":"m1","kind":"event","body":"Ada hid the letter from Ben","q":"letter","hide_from":["n2"]}]}`
	_, it := detailSave(t, f.db, src, raw)
	ids, id := aeNames(it), it.Memories[0].ID
	ada, ben, cy, dee := ids["Ada"], ids["Ben"], ids["Cy"], ids["Dee"]
	if err := f.edit(id,
		AwarenessOp{Op: "add", Kind: "knows", PersonID: ada},
		AwarenessOp{Op: "add", Kind: "knows", PersonID: cy}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.MergeNames(f.s.Key, dee, ada); err != nil {
		t.Fatal(err)
	}
	manualKnows := func(v AwarenessEdit, who ...string) (DirectAwareness, bool) {
		for _, w := range who {
			if x, ok := aeHas(v, id, "knows", w); ok {
				return x, true
			}
		}
		return DirectAwareness{}, false
	}
	// before the remake: the row may still name Ada; either way it is manual
	if x, ok := manualKnows(f.view(t, id), ada, dee); !ok || !x.Manual {
		t.Fatalf("manual knows after merge: %+v", f.view(t, id).Direct)
	}
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	next, err := f.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SaveGeneration(next, Generation{Output: parse(t, raw)}); err != nil {
		t.Fatal(err)
	}
	v := f.view(t, id)
	x, ok := aeHas(v, id, "knows", dee)
	if !ok || !x.Manual || !x.Editable {
		t.Fatalf("manual knows replayed on the merged person lost its badge: %+v", v.Direct)
	}
	// an unmerged manual row keeps its badge, a generated row has none
	if x, ok := aeHas(v, id, "knows", cy); !ok || !x.Manual {
		t.Fatalf("unmerged manual row: %+v", v.Direct)
	}
	if x, ok := aeHas(v, id, "hide_from", ben); !ok || x.Manual {
		t.Fatalf("generated row: %+v", v.Direct)
	}
}
