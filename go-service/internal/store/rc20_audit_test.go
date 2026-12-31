package store

import (
	"encoding/json"
	"slices"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestRC20ZeroEffectSuffix(t *testing.T) {
	for _, ref := range []string{" m07.00 ", "M7.0", "M07.00"} {
		if got := canonicalReference(ref); got != ref {
			t.Errorf("canonicalReference(%q) = %q", ref, got)
		}
		if got := canonicalRecordID(ref); got != ref {
			t.Errorf("canonicalRecordID(%q) = %q", ref, got)
		}
	}
}

func TestRC20LinkOwnerChecksEndpointUnlike(t *testing.T) {
	known := memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "Viewer"}},
		Memories: []memory.KnownMemory{
			{ID: "M1", Memory: memory.Memory{Kind: "event", Body: "The gate was opened.", Unlike: memory.Refs{"M3"}}},
			{ID: "M2", Memory: memory.Memory{Kind: "event", Body: "The guard arrived."}},
			{ID: "M3", Memory: memory.Memory{Kind: "fact", Body: "The gate was sealed with a secret key."}},
		},
		Links: []memory.KnownLink{
			{ID: "L1", From: "M1", To: "M2"},
			{ID: "L2", From: "M2", To: "M1"},
			{ID: "L3", From: "M2", To: "N1"},
		},
		Awareness: []memory.KnownAwareness{{Target: "M3", Kind: "hide_from", Knows: memory.Knows{Who: "N1"}, Turn: 1}},
	}
	e := NewAwarenessEvaluator(known, nil)
	role := NewSpoilerRole(e, []string{"N1"})
	for _, link := range known.Links {
		if !role.Allows(link.ID) {
			t.Fatalf("test needs %s to pass the coordinate check", link.ID)
		}
		want := link.ID == "L3"
		if public := !propProtected(Prop{OwnerRef: link.ID}, e); public != want {
			t.Errorf("%s prop public = %t, want %t", link.ID, public, want)
		}
		if allowed := role.AllowsTargetMeta(link.ID); allowed != want {
			t.Errorf("%s link metadata allowed = %t, want %t", link.ID, allowed, want)
		}
	}
}

func TestRC20PropReferencesHonorRetainedBoundary(t *testing.T) {
	e := NewAwarenessEvaluator(memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "Viewer"}},
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "fact", Body: "The gate has a hidden key."}},
			{ID: "M2", Turn: 2, Memory: memory.Memory{Kind: "fact", Body: "The guard arrived."}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M1", Kind: "hide_from", Knows: memory.Knows{Who: "N1"}, Turn: 1},
			{Target: "M1", Kind: "knows", Knows: memory.Knows{Who: "N1"}, Turn: 2},
		},
	}, nil)
	p, found := e.Project("M1", nil, nil, AwarenessPlacement{})
	if !found || !p.Protection.Retained || p.Protection.Protected() {
		t.Fatalf("test needs a resolved boundary on a retained record: %+v", p)
	}
	for _, ref := range []string{"M1", "M2"} {
		for _, prop := range []Prop{{MemoryID: ref}, {OwnerRef: ref}} {
			if got, want := propProtected(prop, e), ref == "M1"; got != want {
				t.Errorf("prop %+v protected = %t, want %t", prop, got, want)
			}
		}
	}
}

func TestRC20AwarenessAndInheritedCoordinates(t *testing.T) {
	db := testDB(t)
	s := lifecycle.Restore("chat:rc20-awareness", []*lifecycle.Turn{
		detailFixtureTurn(1, "A key was found."),
		detailFixtureTurn(2, "The key was catalogued."),
		detailFixtureTurn(3, "The key was relocated."),
		detailFixtureTurn(4, "The key was identified."),
	}, nil)
	detailSaveSession(t, db, s)
	wave2SQL(t, db, `ALTER TABLE memories AUTO_INCREMENT=7`)
	job, source := detailSave(t, db, turnSource(s, 0), `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Keeper","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"A key was found.",
		"effects":[{"about":"n2","slot":"key","value":"Amber key"}]}]}`)
	if source.Memories[0].EffectRef(0) != "M7.1" || source.Names[0].ID != "N1" {
		t.Fatal("unexpected fixture coordinates")
	}

	const legacy = " m07.01 "
	wave2SQL(t, db, `INSERT INTO awareness(session_key,job_id,target,kind,who,part,q)
		VALUES(?,?,?,'hide_from','N1','','')`, s.Key, job.ID, legacy)
	scope := memory.ScopeOf(s)
	if _, err := db.SetMemoryHold(s.Key, "M7", HoldPin); err != nil {
		t.Fatal(err)
	}
	assertDelivery := func(t *testing.T, ref, input string) {
		t.Helper()
		for _, budget := range []int{0, 4000} {
			d := bundleDelivery(t, db, scope, DeliveryRequest{
				Input: input, Chars: 4000, Secret: budget, Only: map[string]bool{ref: true},
			})
			if shown := slices.Contains(d.IDs, ref); shown != (budget > 0) || shown && !d.SecretIDs[ref] {
				t.Errorf("%s budget %d: IDs=%v secret=%v", ref, budget, d.IDs, d.SecretIDs)
			}
		}
	}
	t.Run("direct", func(t *testing.T) {
		assertDelivery(t, "M7", "Where is the amber key?")
	})
	if _, err := db.SetMemoryHold(s.Key, "M7", ""); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		edge, body, update string
	}{
		{"at", "The key was catalogued.", `JSON_SET(detail,'$.at',?)`},
		{"was", "The key was relocated.", `JSON_SET(detail,'$.was',JSON_ARRAY(?))`},
		{"basis", "The key was identified.", `JSON_SET(detail,'$.basis',JSON_OBJECT('ref',?))`},
	} {
		t.Run(tc.edge, func(t *testing.T) {
			wire, err := json.Marshal(memory.Memory{ID: "m1", Kind: "fact", About: "N2", Body: tc.body})
			if err != nil {
				t.Fatal(err)
			}
			_, items := detailSave(t, db, turnSource(s, i+1), `{"memories":[`+string(wire)+`]}`)
			id := items.Memories[0].ID
			wave2SQL(t, db, `UPDATE memories SET detail=`+tc.update+` WHERE id=?`, legacy, id[1:])
			role := rc9Player(t, db, s.Key, "N1")
			for _, ref := range []string{"M7.1", id} {
				projected, found := role.evaluator.Project(ref, []string{"N1"}, nil, AwarenessPlacement{})
				if !found || projected.People["N1"] != "concealed" || !projected.Protection.Protected() || role.Allows(ref) {
					t.Errorf("%s missed its concealment: %+v, found=%t", ref, projected, found)
				}
			}
			assertDelivery(t, id, tc.body)
		})
	}
}

func TestRC20CrossPersonWas(t *testing.T) {
	for _, tc := range []struct {
		canonical, legacy string
		effect            bool
	}{
		{"M7", "m7", false},
		{"M7.1", " m07.01 ", true},
	} {
		for _, ref := range []string{tc.canonical, tc.legacy} {
			t.Run(ref, func(t *testing.T) {
				k := phase3bWasKnown("N2")
				k.Memories[0].ID = "M7"
				k.Memories[1].Was = memory.Refs{ref}
				k.Awareness[0].Target = tc.canonical
				if tc.effect {
					k.Memories[0].Kind = "event"
					k.Memories[0].Effects = []memory.Effect{{About: "N1", Slot: "job", Value: "guild"}}
				}
				e := NewAwarenessEvaluator(k, nil)
				if !e.book.otherWas["M2"]["M7"] || !e.book.invalidDirectWas["M2"][tc.canonical] || !e.book.invalidDirectWas["M2"][ref] {
					t.Errorf("%q was not rejected: inherited=%v direct=%v", ref, e.book.otherWas, e.book.invalidDirectWas)
				}
				p, _ := e.Project("M2", nil, nil, AwarenessPlacement{})
				if p.protected() {
					t.Errorf("%q inherited the other person's awareness: %+v", ref, p)
				}
				k.Awareness = nil
				// A valid parallel effect keeps the base out of otherWas.
				// The invalid direct edge must still reject the earlier value.
				k.Memories[1].Effects = []memory.Effect{{About: "N1", Slot: "job", Was: memory.Refs{tc.canonical}}}
				e = NewAwarenessEvaluator(k, nil)
				if e.book.otherWas["M2"]["M7"] || e.canQuoteWas(&k.Memories[1], k.Memories[1].Was, RecordProtection{}) {
					t.Error("the parallel valid effect authorized an invalid direct quote")
				}
			})
		}
	}
}

func TestRC20PropWriteAndBranchMaterialization(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	parent, pturn := wave2PropFixture(t, db, "chat:rc20-parent", 7)
	child, cturn := wave2PropFixture(t, db, "chat:rc20-child", 40)
	src := memory.SourceOf(parent.Key, pturn)
	wave2SQL(t, db, `ALTER TABLE memories AUTO_INCREMENT=7`)
	job, items := detailSave(t, db, src, `{"entities":[{"id":"n1","name":"Keeper","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"A key was catalogued.",
		"effects":[{"about":"n1","slot":"key","value":"Amber key"}]}]}`)
	if items.Memories[0].EffectRef(0) != "M7.1" {
		t.Fatal("unexpected source coordinate")
	}
	child.BranchOf = [2]string{parent.Key, pturn.Responses[0].Key}
	wire, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	child.RecordCopies(child.BranchOf, map[int]lifecycle.Copy{cturn.ID: {Own: memory.WholeSourceOf(child.Key, cturn).Key(), Source: string(wire)}})
	detailSaveSession(t, db, child)
	draft := wave2PropDraft(parent, pturn, job, "assistant", "rune")
	draft.ChatID, draft.TurnID, draft.RowKey, draft.Inherited = child.Key, cturn.ID, cturn.Responses[0].Key, true
	const legacy = " m07.01 "
	prop := wave2MakeProp(t, db, draft, "Child label", legacy, " n01 ", false)
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE id=? AND memory_id='M7.1' AND owner_ref='N1'`, 1, prop.ID)
	wave2SQL(t, db, `UPDATE prop_archives SET memory_id=?,owner_ref='' WHERE id=?`, legacy, prop.ID)
	owner := " n01 "
	if _, err := db.UpdateProp(t.Context(), child.Key, prop.ID, PropPatch{OwnerRef: &owner}); err != nil {
		t.Fatal(err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE id=? AND memory_id='M7.1' AND owner_ref='N1'`, 1, prop.ID)

	wave2SQL(t, db, `UPDATE prop_archives SET memory_id=? WHERE id=?`, legacy, prop.ID)
	wave2SQL(t, db, `ALTER TABLE memories AUTO_INCREMENT=23`)
	if _, err := db.ChatOperation("delete", parent.Key, "", false); err != nil {
		t.Fatal(err)
	}
	got, err := db.OpenProp(t.Context(), child.Key, prop.ID, true)
	if err != nil || got.Status != SourceAvailable || got.Prop.Locator.Inherited || got.Prop.MemoryID != "M23.1" {
		t.Fatalf("materialized archive: %+v (%v)", got, err)
	}
	if got := mapStoredReference(&resolver{ids: map[string]string{"M7": "M23"}}, legacy); got != "M23.1" {
		t.Errorf("base-only reference map returned %q", got)
	}
}

func TestRC20LegacyPropNameMergePreviewAndReplay(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	owner, ownerTurn := wave2PropFixture(t, db, "chat:rc20-merge", 7)
	other, otherTurn := wave2PropFixture(t, db, "chat:rc20-merge-other", 40)
	wave2SQL(t, db, `ALTER TABLE names AUTO_INCREMENT=2`)
	detailSave(t, db, memory.SourceOf(owner.Key, ownerTurn), `{"entities":[
		{"id":"n1","name":"Keeper","type":"person"},{"id":"n2","name":"Clerk","type":"person"},{"id":"n3","name":"Alias","type":"person"}]}`)
	job, _ := detailSave(t, db, memory.SourceOf(other.Key, otherTurn), `{"memories":[{"id":"m1","kind":"fact","body":"A routine check."}]}`)
	prop := wave2MakeProp(t, db, wave2PropDraft(other, otherTurn, job, "assistant", "rune"), "Public archive", "", "", false)
	const legacy = " n04 "
	wave2SQL(t, db, `UPDATE prop_archives SET owner_ref=? WHERE id=?`, legacy, prop.ID)
	wave2Count(t, db, `SELECT COUNT(*) FROM name_ref_changes WHERE row_table='prop_archives' AND row_id=?`, 0, prop.ID)
	preview, err := db.PreviewMergeNames(owner.Key, "N2", "N4")
	if n := preview.Counts["other_sessions"].Count; err != nil || n == nil || *n != 1 {
		t.Fatalf("preview missed the session holding the legacy prop: %+v (%v)", preview, err)
	}
	if _, err := db.MergeNames(owner.Key, "N2", "N4"); err != nil {
		t.Fatal(err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE id=? AND owner_ref='N2'`, 1, prop.ID)
	wave2Count(t, db, `SELECT COUNT(*) FROM name_ref_changes WHERE row_table='prop_archives' AND row_id=? AND origin_ref=? AND after_ref='N2'`, 1, prop.ID, legacy)
	var op int64
	if err := db.sql.QueryRow(`SELECT id FROM name_merges WHERE session_key=? AND undone_at IS NULL`, owner.Key).Scan(&op); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UnmergeNames(owner.Key, op); err != nil {
		t.Fatal(err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE id=? AND BINARY owner_ref=BINARY ?`, 1, prop.ID, legacy)
}
