package store

import (
	"errors"
	"fmt"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// 1.10 per-person awareness edit on the memory screen.

type aeFixture struct {
	db    *DB
	chat  string
	s     *lifecycle.Session
	turns []*lifecycle.Turn
}

func aeStart(t *testing.T, chat string, n int) aeFixture {
	t.Helper()
	db := testDB(t)
	var turns []*lifecycle.Turn
	for i := 1; i <= n; i++ {
		turns = append(turns, detailFixtureTurn(i, fmt.Sprintf("turn %d", i)))
	}
	s := lifecycle.Restore(chat, turns, nil)
	detailSaveSession(t, db, s)
	return aeFixture{db, chat, s, turns}
}

func (f aeFixture) view(t *testing.T, id string) AwarenessEdit {
	t.Helper()
	v, err := f.db.MemoryAwarenessEdit(f.chat, id, memory.WithPast(f.s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (f aeFixture) edit(id string, ops ...AwarenessOp) error {
	_, err := f.db.EditMemoryAwareness(f.chat, id, nil, nil, nil, ops, memory.WithPast(f.s))
	return err
}

func aeHas(v AwarenessEdit, target, kind, who string) (DirectAwareness, bool) {
	for _, x := range v.Direct {
		if x.Target == target && x.Kind == kind && x.PersonID == who {
			return x, true
		}
	}
	return DirectAwareness{}, false
}

func aeNames(it Items) map[string]string {
	out := map[string]string{}
	for _, n := range it.Names {
		out[n.Name] = n.ID
	}
	return out
}

// Direct rows change by exact (target, kind, person); an effect's row and the
// memory's own row are kept apart; each op is a memory_revisions row.
func TestAwarenessEditDirectExactRows(t *testing.T) {
	f := aeStart(t, "chat:AE1", 1)
	_, it := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[0]), `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],
	 "memories":[{"id":"m1","kind":"event","body":"Ada hid the letter","q":"letter","hide_from":["n2"],
	 "effects":[{"about":"n1","slot":"mood","value":"tense"}]}]}`)
	ids, id := aeNames(it), it.Memories[0].ID
	ada, ben := ids["Ada"], ids["Ben"]
	v := f.view(t, id)
	if !v.Editable {
		t.Fatalf("own memory not editable: %+v", v)
	}
	if x, ok := aeHas(v, id, "hide_from", ben); !ok || !x.Editable || x.Manual {
		t.Fatalf("generated hide_from Ben: %+v", v.Direct)
	}
	// an effect's row: on M.1 only
	if err := f.edit(id, AwarenessOp{Op: "add", Target: id + ".1", Kind: "unaware", PersonID: ada}); err != nil {
		t.Fatal(err)
	}
	v = f.view(t, id)
	if x, ok := aeHas(v, id+".1", "unaware", ada); !ok || !x.Manual {
		t.Fatalf("manual effect row missing or mislabelled: %+v", v.Direct)
	}
	if _, ok := aeHas(v, id, "unaware", ada); ok {
		t.Fatalf("effect row flattened onto the memory: %+v", v.Direct)
	}
	// knows Ben replaces Ben's hide_from on the same target only
	if err := f.edit(id, AwarenessOp{Op: "add", Kind: "knows", PersonID: ben}); err != nil {
		t.Fatal(err)
	}
	v = f.view(t, id)
	if x, ok := aeHas(v, id, "knows", ben); !ok || !x.Manual {
		t.Fatalf("manual knows Ben: %+v", v.Direct)
	}
	if _, ok := aeHas(v, id, "hide_from", ben); ok {
		t.Fatalf("opposite row kept: %+v", v.Direct)
	}
	if _, ok := aeHas(v, id+".1", "unaware", ada); !ok {
		t.Fatalf("other target's row touched: %+v", v.Direct)
	}
	if err := f.edit(id, AwarenessOp{Op: "remove", Kind: "knows", PersonID: ben}); err != nil {
		t.Fatal(err)
	}
	if _, ok := aeHas(f.view(t, id), id, "knows", ben); ok {
		t.Fatal("removed row stays")
	}
	for _, bad := range []AwarenessOp{
		{Op: "remove", Kind: "knows", PersonID: ben},                 // no such row
		{Op: "add", Kind: "knows", PersonID: "N999999"},              // nobody in scope
		{Op: "add", Kind: "mention", PersonID: ada},                  // no awareness kind
		{Op: "add", Target: id + ".9", Kind: "knows", PersonID: ada}, // no such effect
		{Op: "move", Kind: "knows", PersonID: ada},
	} {
		if err := f.edit(id, bad); !errors.Is(err, ErrBadAwarenessOp) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	var n int
	if err := f.db.sql.QueryRow(`SELECT COUNT(*) FROM memory_revisions WHERE operation LIKE 'awareness_%'`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("revisions %d %v", n, err)
	}
	// the stored detail follows the memory's own rows
	var m memory.Memory
	d, err := f.db.MemoryDetail(f.chat, 1, id, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	m = d.Memory
	if len(m.HideFrom) != 0 || len(m.Knows) != 0 {
		t.Fatalf("detail awareness: %+v", m.Awareness)
	}
}

// A boundary carried from another record is listed with its origin and
// cannot be removed here. The listing agrees with delivery: a replaced
// record's boundary is resolved by the replacing record's own knows (as
// protectWas resolves it), while an at boundary is resolved only by
// knowledge of its origin, so a local knows never clears it.
func TestAwarenessEditInheritedReadOnly(t *testing.T) {
	f := aeStart(t, "chat:AE2", 3)
	_, it := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[0]), `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],
	 "memories":[{"id":"m1","kind":"event","body":"Ada hid the letter","q":"letter","hide_from":["n2"]}]}`)
	ids, a := aeNames(it), it.Memories[0].ID
	ben := ids["Ben"]
	origin := func(v AwarenessEdit) string {
		for _, x := range v.Inherited {
			if x.PersonID == ben && x.Kind == "hide_from" {
				return x.OriginID
			}
		}
		return ""
	}
	delivered := func(id string) bool {
		k, err := f.db.CurrentKnown(f.s)
		if err != nil {
			t.Fatal(err)
		}
		return NewAwarenessBook(k).PersonKnowsRecord(ben, id, AwarenessPlacement{}).Status == HiddenOrUnaware
	}
	readOnly := func(label, id string) {
		t.Helper()
		v := f.view(t, id)
		if origin(v) != a {
			t.Fatalf("%s: inherited from %s: %+v", label, a, v.Inherited)
		}
		if _, ok := aeHas(v, id, "hide_from", ben); ok {
			t.Fatalf("%s: inherited shown as direct: %+v", label, v.Direct)
		}
		var inh *InheritedAwarenessError
		if err := f.edit(id, AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: ben}); !errors.As(err, &inh) || inh.OriginID != a || !errors.Is(err, ErrInheritedAwareness) {
			t.Fatalf("%s: inherited removal: %v", label, err)
		}
		if !delivered(id) {
			t.Fatalf("%s: delivery does not hide %s from Ben", label, id)
		}
		if err := f.edit(id, AwarenessOp{Op: "add", Kind: "knows", PersonID: ben}); err != nil {
			t.Fatal(err)
		}
	}

	// (a) was: the replacing record's own knows resolves it in delivery,
	// so the listing drops it too.
	_, it2 := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[1]), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":"Ada burned what she hid","q":"burned","was":[%q]}]}`, a))
	w := it2.Memories[0].ID
	readOnly("was", w)
	if origin(f.view(t, w)) != "" || delivered(w) {
		t.Fatalf("was: listing and delivery disagree after knows Ben: listed %q, delivery hidden %v", origin(f.view(t, w)), delivered(w))
	}

	// (b) at: only knowledge of the origin resolves it, in both.
	_, it3 := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[2]), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","body":"The letter lay in the drawer","q":"drawer","at":%q}]}`, a))
	at := it3.Memories[0].ID
	readOnly("at", at)
	if origin(f.view(t, at)) != a {
		t.Fatalf("at: local knows cleared the ancestor boundary: %+v", f.view(t, at).Inherited)
	}
	if !delivered(at) {
		t.Fatal("at: local knows cleared the ancestor boundary in delivery")
	}
	// the origin record's own row is unchanged
	if _, ok := aeHas(f.view(t, a), a, "hide_from", ben); !ok {
		t.Fatal("origin row changed")
	}
}

// A remake of the turn keeps the edited rows: a removed person is not
// written back by the new output (a generated knows and allow_to the user
// took away stay away though the new output names that person again), an
// added one stays.
func TestAwarenessEditSurvivesRemake(t *testing.T) {
	f := aeStart(t, "chat:AE3", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	raw := `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"},{"id":"n3","name":"Cy"},{"id":"n4","name":"Dee"}],
	 "memories":[{"id":"m1","kind":"event","body":"Ada hid the letter from Ben; Cy saw it","q":"letter","hide_from":["n2"],
	 "knows":[{"who":"n3"}],"allow_to":["n3"]}]}`
	_, it := detailSave(t, f.db, src, raw)
	ids, id := aeNames(it), it.Memories[0].ID
	ada, ben, cy := ids["Ada"], ids["Ben"], ids["Cy"]
	v := f.view(t, id)
	for _, kind := range []string{"knows", "allow_to"} {
		if x, ok := aeHas(v, id, kind, cy); !ok || x.Manual {
			t.Fatalf("generated %s Cy: %+v", kind, v.Direct)
		}
	}
	if err := f.edit(id,
		AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: ben},
		AwarenessOp{Op: "add", Kind: "knows", PersonID: ada},
		AwarenessOp{Op: "remove", Kind: "knows", PersonID: cy},
		AwarenessOp{Op: "remove", Kind: "allow_to", PersonID: cy}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	next, err := f.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	refreshed := `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"},{"id":"n3","name":"Cy"},{"id":"n4","name":"Dee"}],
	 "memories":[{"id":"m1","kind":"event","body":"Ada hid the letter from Ben; Cy saw it","q":"letter","hide_from":["n2"],
	 "knows":[{"who":"n3"},{"who":"n4"}],"allow_to":["n3"]}]}`
	if _, err := f.db.SaveGeneration(next, Generation{Output: parse(t, refreshed)}); err != nil {
		t.Fatal(err)
	}
	v = f.view(t, id)
	if _, ok := aeHas(v, id, "hide_from", ben); ok {
		t.Fatalf("removed person resurrected: %+v", v.Direct)
	}
	if x, ok := aeHas(v, id, "knows", ada); !ok || !x.Editable || !x.Manual {
		t.Fatalf("user-added grant lost or mislabelled: %+v", v.Direct)
	}
	if x, ok := aeHas(v, id, "knows", ids["Dee"]); !ok || x.Manual {
		t.Fatalf("new generated grant lost or mislabelled: %+v", v.Direct)
	}
	for _, kind := range []string{"knows", "allow_to"} {
		if _, ok := aeHas(v, id, kind, cy); ok {
			t.Fatalf("retracted %s Cy resurrected by the remake: %+v", kind, v.Direct)
		}
	}
}

// generated hide_from(Ada), knows(Ben), allow_to(Ben); the user
// removes only hide_from(Ada); a remake still says hide_from(Ada) and
// retracts Ben's grants. Ada stays removed and Ben's grants stay gone: an
// awareness edit does not carry the record's unrelated generated rows over
// the remake. With the body edited too, the body is kept as well.
// Top-level tests (no t.Run) keep "/" out of t.Name(), which testDB uses as
// the database name.
func TestAwarenessEditRemakeDropsRetractedUnrelatedGrants(t *testing.T) {
	checkAwarenessEditRemakeDropsRetracted(t, false)
}

func TestAwarenessEditRemakeBodyDropsRetracted(t *testing.T) {
	checkAwarenessEditRemakeDropsRetracted(t, true)
}

func checkAwarenessEditRemakeDropsRetracted(t *testing.T, withBody bool) {
	f := aeStart(t, "chat:AE5", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	_, it := detailSave(t, f.db, src, `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],
	 "memories":[{"id":"m1","kind":"event","body":"Ada hid the letter","q":"letter","hide_from":["n1"],
	 "knows":[{"who":"n2"}],"allow_to":["n2"]}]}`)
	ids, id := aeNames(it), it.Memories[0].ID
	ada, ben := ids["Ada"], ids["Ben"]
	var body *string
	edited := "Ada hid the letter under the floor"
	if withBody {
		body = &edited
	}
	if _, err := f.db.EditMemoryAwareness(f.chat, id, body, nil, nil, []AwarenessOp{{Op: "remove", Kind: "hide_from", PersonID: ada}}, memory.WithPast(f.s)); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	next, err := f.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SaveGeneration(next, Generation{Output: parse(t, `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],
	 "memories":[{"id":"m1","kind":"event","body":"Ada hid the letter","q":"letter","hide_from":["n1"]}]}`)}); err != nil {
		t.Fatal(err)
	}
	v := f.view(t, id)
	if _, ok := aeHas(v, id, "hide_from", ada); ok {
		t.Fatalf("manually removed hide_from Ada written back: %+v", v.Direct)
	}
	for _, kind := range []string{"knows", "allow_to"} {
		if _, ok := aeHas(v, id, kind, ben); ok {
			t.Fatalf("retracted generated %s Ben resurrected: %+v", kind, v.Direct)
		}
	}
	// delivery reads the same rows
	k, err := f.db.CurrentKnown(f.s)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range k.Awareness {
		if a.Target == id && ((a.Kind == "hide_from" && a.Who == ada) || ((a.Kind == "knows" || a.Kind == "allow_to") && a.Who == ben)) {
			t.Fatalf("delivery reads %s %s on %s", a.Kind, a.Who, id)
		}
	}
	d, err := f.db.MemoryDetail(f.chat, 1, id, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Memory.HideFrom) != 0 || len(d.Memory.Knows) != 0 || len(d.Memory.AllowTo) != 0 {
		t.Fatalf("detail awareness: %+v", d.Memory.Awareness)
	}
	if withBody && d.Memory.Body != edited {
		t.Fatalf("edited body not kept: %q", d.Memory.Body)
	}
	if !withBody && d.Memory.Body != "Ada hid the letter" {
		t.Fatalf("body: %q", d.Memory.Body)
	}
	// the persisted op survives a second remake too
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	again, err := f.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SaveGeneration(again, Generation{Output: parse(t, `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],
	 "memories":[{"id":"m1","kind":"event","body":"Ada hid the letter","q":"letter","hide_from":["n1"],"knows":[{"who":"n2"}]}]}`)}); err != nil {
		t.Fatal(err)
	}
	v = f.view(t, id)
	if _, ok := aeHas(v, id, "hide_from", ada); ok {
		t.Fatalf("second remake wrote hide_from Ada back: %+v", v.Direct)
	}
	if x, ok := aeHas(v, id, "knows", ben); !ok || x.Manual {
		t.Fatalf("a grant the second remake gives again is generated: %+v", v.Direct)
	}
}

// two facts of one job hold the same boundary (hide_from Ben);
// only M2 protects the object M3 names. M3's inherited boundary names M2,
// the boundary that matched, not M1 (the first fact holding equal rows).
func TestAwarenessEditInheritedExactObjectOrigin(t *testing.T) {
	f := aeStart(t, "chat:AE6", 1)
	_, it := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[0]), `{"entities":[{"id":"n1","name":"Ben"},
	 {"id":"n2","name":"Silver Lockbox","type":"object"},{"id":"n3","name":"Brass Key Tag","type":"object"}],
	 "memories":[
	  {"id":"m1","kind":"fact","about":"n3","slot":"contents","body":"The tag carries a code.","hide_from":["n1"]},
	  {"id":"m2","kind":"fact","about":"n2","slot":"contents","body":"The lockbox holds a receipt.","hide_from":["n1"]},
	  {"id":"m3","kind":"fact","body":"The Silver Lockbox reached the station."}]}`)
	ben := aeNames(it)["Ben"]
	m1, m2, m3 := it.Memories[0].ID, it.Memories[1].ID, it.Memories[2].ID
	k, err := f.db.CurrentKnown(f.s)
	if err != nil {
		t.Fatal(err)
	}
	book := NewAwarenessBook(k)
	if book.PersonKnowsRecord(ben, m3, AwarenessPlacement{}).Status != HiddenOrUnaware {
		t.Fatal("delivery does not hide M3 from Ben")
	}
	provenance := book.RecordProvenance(m3)
	if len(provenance) == 0 {
		t.Fatal("no provenance for M3")
	}
	for _, p := range provenance {
		if p.Target != m2 {
			t.Fatalf("provenance origin %s (M1 %s, M2 %s): %+v", p.Target, m1, m2, provenance)
		}
	}
	v := f.view(t, m3)
	found := false
	for _, x := range v.Inherited {
		if x.PersonID == ben && x.Kind == "hide_from" {
			found = true
			if x.OriginID != m2 {
				t.Fatalf("inherited origin %s, want %s (not %s): %+v", x.OriginID, m2, m1, v.Inherited)
			}
		}
	}
	if !found {
		t.Fatalf("inherited boundary missing: %+v", v.Inherited)
	}
}

// the same direct row a later turn writes again (a later
// disclosure) is listed as its own read-only entry with its turn, not folded
// into the memory's own row; the memory's own row is still removable.
func TestAwarenessEditDirectRowsKeepJobs(t *testing.T) {
	f := aeStart(t, "chat:AE7", 2)
	_, it := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[0]), `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Cy"}],
	 "memories":[{"id":"m1","kind":"event","body":"Ada hid the letter","q":"letter","knows":[{"who":"n2"}]}]}`)
	ids, id := aeNames(it), it.Memories[0].ID
	cy := ids["Cy"]
	detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[1]), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q}]}]}`, id, cy))
	v := f.view(t, id)
	var turns []int
	for _, x := range v.Direct {
		if x.Target == id && x.Kind == "knows" && x.PersonID == cy {
			if x.Editable != (x.OriginTurn == 1) {
				t.Fatalf("entry of turn %d editable %v: %+v", x.OriginTurn, x.Editable, v.Direct)
			}
			turns = append(turns, x.OriginTurn)
		}
	}
	if len(turns) != 2 || turns[0] == turns[1] {
		t.Fatalf("later disclosure folded into the own row: turns %v %+v", turns, v.Direct)
	}
	if err := f.edit(id, AwarenessOp{Op: "remove", Kind: "knows", PersonID: cy}); err != nil {
		t.Fatalf("own row not removable: %v", err)
	}
	v = f.view(t, id)
	for _, x := range v.Direct {
		if x.Target == id && x.Kind == "knows" && x.PersonID == cy && x.OriginTurn != 2 {
			t.Fatalf("own row stays: %+v", v.Direct)
		}
	}
	if err := f.edit(id, AwarenessOp{Op: "remove", Kind: "knows", PersonID: cy}); !errors.Is(err, ErrBadAwarenessOp) {
		t.Fatalf("a later turn's row removed: %v", err)
	}
}

// A copy carries the edited rows to the destination's memory under the
// destination's own person ids: the removed person stays left out, the
// added one stays and is still the user's.
func TestAwarenessEditSurvivesCopy(t *testing.T) {
	f := aeStart(t, "chat:AE4", 1)
	_, it := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[0]), `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],
	 "memories":[{"id":"m1","kind":"event","body":"Ada hid the letter","q":"letter","hide_from":["n2"]}]}`)
	ids, id := aeNames(it), it.Memories[0].ID
	ada, ben := ids["Ada"], ids["Ben"]
	if err := f.edit(id,
		AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: ben},
		AwarenessOp{Op: "add", Kind: "knows", PersonID: ada}); err != nil {
		t.Fatal(err)
	}
	// the destination has the same turn and no memory
	dt := detailFixtureTurn(1, "turn 1")
	d := lifecycle.Restore("chat:AE4D", []*lifecycle.Turn{dt}, nil)
	detailSaveSession(t, f.db, d)
	res, err := f.db.ChatOperation("copy", f.chat, d.Key, false)
	if err != nil || res.CopiedTurns != 1 || res.CopiedMemories != 1 {
		t.Fatalf("copy %+v %v", res, err)
	}
	jobs, err := f.db.CurrentJobs([]memory.Source{memory.SourceOf(d.Key, dt)})
	if err != nil || len(jobs) != 1 {
		t.Fatalf("destination jobs %v %v", jobs, err)
	}
	dit, err := f.db.ItemsOf(jobs)
	if err != nil || len(dit.Memories) != 1 {
		t.Fatalf("destination items %+v %v", dit, err)
	}
	dids, did := aeNames(dit), dit.Memories[0].ID
	dAda, dBen := dids["Ada"], dids["Ben"]
	if dAda == "" || dBen == "" || dAda == ada || dBen == ben || did == id {
		t.Fatalf("ids not remapped: memory %s->%s Ada %s->%s Ben %s->%s", id, did, ada, dAda, ben, dBen)
	}
	v, err := f.db.MemoryAwarenessEdit(d.Key, did, memory.WithPast(d))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := aeHas(v, did, "hide_from", dBen); ok {
		t.Fatalf("removed person back after the copy: %+v", v.Direct)
	}
	if x, ok := aeHas(v, did, "knows", dAda); !ok || !x.Manual {
		t.Fatalf("added person lost by the copy: %+v", v.Direct)
	}
	for _, x := range v.Direct {
		if x.PersonID == ada || x.PersonID == ben {
			t.Fatalf("source person id in the destination: %+v", v.Direct)
		}
	}
}
