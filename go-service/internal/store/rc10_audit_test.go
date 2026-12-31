package store

import (
	"fmt"
	"slices"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestRC10F1MentionProtectsConcealedEffectAndPrior(t *testing.T) {
	for _, scenario := range []string{"concealed effect", "concealed prior"} {
		t.Run(scenario, func(t *testing.T) {
			db := testDB(t)
			wave2SetPropsEnabled(t, db, true)
			first, second, third := detailFixtureTurn(1, "The vault was sealed."),
				detailFixtureTurn(2, "The ledger changed."), detailFixtureTurn(3, "The code is AX17.")
			s := lifecycle.Restore("chat:rc10-mention", []*lifecycle.Turn{first, second, third}, nil)
			detailSaveSession(t, db, s)
			_, original := detailSave(t, db, memory.SourceOf(s.Key, first), `{"entities":[
				{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"}],
				"memories":[{"id":"m1","kind":"event","body":"The old code was set.","hide_from":["n1"],
				"effects":[{"about":"n2","slot":"code","value":"AX17"}]}]}`)
			viewer, guard := original.Names[0].ID, original.Names[1].ID
			before := ""
			if scenario == "concealed prior" {
				before = `"before":"AX17",`
			}
			_, changed := detailSave(t, db, memory.SourceOf(s.Key, second), fmt.Sprintf(`{"memories":[
				{"id":"m1","kind":"event","body":"The code changed.","knows":[{"who":%q}],
				"effects":[{"about":%q,"slot":"code",%s"value":"PUBLIC43"}]}]}`, viewer, guard, before))
			id := changed.Memories[0].ID
			raw := fmt.Sprintf(`{"memories":[{"ref":%q,"q":"The code is AX17."}]}`, id)
			if scenario == "concealed effect" {
				raw = fmt.Sprintf(`{"memories":[{"ref":%q,"q":"The code is AX17."},{"ref":%q,"hide_from":[%q]}]}`,
					id, id+".1", guard)
			}
			job, _ := detailSave(t, db, memory.SourceOf(s.Key, third), raw)
			if scenario == "concealed effect" {
				// Put the effect boundary on the defining job so the quoting job
				// only references the readable parent.
				wave2SQL(t, db, `UPDATE awareness SET job_id=? WHERE job_id=? AND target=?`, changed.Memories[0].Job, job.ID, id+".1")
				db.invalidateKnown()
			}
			wave2Count(t, db, `SELECT COUNT(*) FROM mentions WHERE job_id=? AND target=?`, 1, job.ID, id)
			wave2Count(t, db, `SELECT COUNT(*) FROM awareness WHERE job_id=?`, 0, job.ID)
			viewerRole := rc9Player(t, db, s.Key, viewer)
			if !viewerRole.Allows(id) || !viewerRole.RedactsPriorValues(id) {
				t.Fatal("fixture must expose the parent and redact its effect or prior")
			}
			if scenario == "concealed prior" && !viewerRole.Allows(id+".1") {
				t.Fatal("fixture must expose the current effect with its prior masked")
			}
			rc10HiddenTurnAndArchive(t, db, s, third, job, viewerRole)
		})
	}
}

func TestRC10F2LinkOnlyPropSource(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	first, second := detailFixtureTurn(1, "The vault was sealed."), detailFixtureTurn(2, "The code is AX17.")
	s := lifecycle.Restore("chat:rc10-link", []*lifecycle.Turn{first, second}, nil)
	detailSaveSession(t, db, s)
	_, initial := detailSave(t, db, memory.SourceOf(s.Key, first), `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"}],"memories":[
		{"id":"m1","kind":"fact","body":"Concealed compartment.","hide_from":["n1"]},
		{"id":"m2","kind":"fact","body":"Public compartment."}]}`)
	secret, public, viewer := initial.Memories[0].ID, initial.Memories[1].ID, initial.Names[0].ID
	job, items := detailSave(t, db, memory.SourceOf(s.Key, second), fmt.Sprintf(`{"links":[
		{"id":"l1","from":%q,"to":%q,"rel":"causes"}]}`, public, secret))
	if len(items.Links) != 1 || len(items.Memories) != 0 {
		t.Fatalf("expected a link-only job: %+v", items)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM awareness WHERE job_id=?`, 0, job.ID)
	role := rc9Player(t, db, s.Key, viewer)
	p, found := role.evaluator.Project(items.Links[0].ID, nil, nil, AwarenessPlacement{})
	if !found || !p.protected() || role.Allows(items.Links[0].ID) {
		t.Fatalf("link did not inherit its endpoint protection: %+v (found %t)", p, found)
	}
	rc10HiddenTurnAndArchive(t, db, s, second, job, nil, role)
}

func TestRC10F3MissingTargetTextAndNewBoundary(t *testing.T) {
	for _, scenario := range []string{"off-turn coordinate", "protected free text", "new boundary"} {
		t.Run(scenario, func(t *testing.T) {
			db := testDB(t)
			wave2SetPropsEnabled(t, db, true)
			first, second := detailFixtureTurn(1, "A record was made."), detailFixtureTurn(2, "The code is AX17.")
			s := lifecycle.Restore("chat:rc10-prop-target", []*lifecycle.Turn{first, second}, nil)
			detailSaveSession(t, db, s)
			_, initial := detailSave(t, db, memory.SourceOf(s.Key, first), `{"entities":[
				{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Raven Vale","type":"person","hide_from":["n1"]}],
				"memories":[{"id":"m1","kind":"fact","body":"Public coordinate."}]}`)
			job, _ := detailSave(t, db, memory.SourceOf(s.Key, second), `{}`)
			switch scenario {
			case "off-turn coordinate":
				wave2SQL(t, db, `INSERT INTO mentions(session_key,job_id,target,q) VALUES (?,?,?,'')`, s.Key, job.ID, initial.Memories[0].ID)
				first.Off = true
				detailSaveSession(t, db, s)
			case "protected free text":
				wave2SQL(t, db, `INSERT INTO mentions(session_key,job_id,target,q) VALUES (?,?,?,'')`, s.Key, job.ID, "Raven Vale signed the code")
			case "new boundary":
				wave2SQL(t, db, `INSERT INTO awareness(session_key,job_id,target,kind,who,part,q) VALUES (?,?,'Unlinked subject','allow_to',?,'','')`, s.Key, job.ID, initial.Names[0].ID)
			}
			rc10HiddenTurnAndArchive(t, db, s, second, job, nil)
		})
	}
}

func rc10HiddenTurnAndArchive(t *testing.T, db *DB, s *lifecycle.Session, turn *lifecycle.Turn, job Job, roles ...*SpoilerRole) {
	t.Helper()
	prop := wave2MakeProp(t, db, wave2PropDraft(s, turn, job, "assistant", "rune"), "Vault code AX17", "", "", false)
	if prop.Secret {
		t.Fatal("fixture must be protected by its source job")
	}
	for _, role := range roles {
		rows, err := db.PropTurnRows(t.Context(), s.Key, turn.ID, role != nil, role)
		if err != nil || len(rows) != 0 {
			t.Fatalf("protected source exposed turn rows: %+v (%v)", rows, err)
		}
		rc9HiddenArchive(t, db, s.Key, prop.ID, role)
	}
}

func TestRC10F4UnmatchedCopySealsSourceProtection(t *testing.T) {
	for _, remake := range []bool{false, true} {
		t.Run(fmt.Sprintf("remake=%t", remake), func(t *testing.T) {
			db := testDB(t)
			wave2SetPropsEnabled(t, db, true)
			s, turn := wave2PropFixture(t, db, "chat:rc10-unmatched", 7)
			src := memory.SourceOf(s.Key, turn)
			const public = `{"memories":[{"id":"m1","kind":"fact","body":"A routine check."}]}`
			const hidden = `{"memories":[{"id":"m1","kind":"fact","body":"The vault code is AX17.","hide_from":["Guard"]}]}`
			raw := hidden
			if remake {
				raw = public
			}
			job, _ := detailSave(t, db, src, raw)
			prop := wave2MakeProp(t, db, wave2PropDraft(s, turn, job, "assistant", "rune"), "Vault code AX17", "", "", false)
			if remake {
				p1Remake(t, db, src, hidden)
			}
			rc9HiddenArchive(t, db, s.Key, prop.ID, nil)
			const dest = "chat:rc10-unmatched-copy"
			if result, err := db.ChatOperation("copy", s.Key, dest, false); err != nil || result.UnmatchedTurns != 1 {
				t.Fatalf("unmatched copy: %+v (%v)", result, err)
			}
			_, list, err := db.ListProps(t.Context(), dest, true)
			if err != nil || len(list) != 1 || !list[0].Secret || list[0].Locator.JobID != 0 || list[0].Locator.TurnID != 0 {
				t.Fatalf("unmatched archive must retain its protection: %+v (%v)", list, err)
			}
			rc9HiddenArchive(t, db, dest, list[0].ID, nil)
		})
	}
}

func TestRC10F7ZeroJobCopyRestoresPropOwnerJournal(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	source, turn := wave2PropFixture(t, db, "chat:rc10-owner", 7)
	dest, _ := wave2PropFixture(t, db, "chat:rc10-owner-copy", 8)
	job, initial := detailSave(t, db, memory.SourceOf(source.Key, turn), `{"entities":[
		{"id":"n1","name":"Original","type":"person"},{"id":"n2","name":"Merged","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","body":"Public archive."}]}`)
	prop := wave2MakeProp(t, db, wave2PropDraft(source, turn, job, "assistant", "rune"), "Original owner", "", initial.Names[0].ID, false)
	if _, err := db.MergeNames(source.Key, initial.Names[1].ID, initial.Names[0].ID); err != nil {
		t.Fatal(err)
	}
	copyArchive := func(turns int) Prop {
		t.Helper()
		if result, err := db.ChatOperation("copy", source.Key, dest.Key, false); err != nil || result.CopiedTurns != turns {
			t.Fatalf("copy wanted %d jobs: %+v (%v)", turns, result, err)
		}
		_, list, err := db.ListProps(t.Context(), dest.Key, true)
		if err != nil || len(list) != 1 {
			t.Fatalf("copy wanted one archive: %+v (%v)", list, err)
		}
		return list[0].Prop
	}
	first := copyArchive(1)
	merges, err := db.NameMerges(dest.Key)
	if err != nil || len(merges) != 1 || first.OwnerRef != merges[0].Keep {
		t.Fatalf("destination merge: %+v, archive %+v (%v)", merges, first, err)
	}
	if err := db.DeleteProp(t.Context(), dest.Key, first.ID); err != nil {
		t.Fatal(err)
	}
	restored := copyArchive(0)
	if restored.ID == first.ID || restored.OwnerRef != merges[0].Keep {
		t.Fatalf("expected a new copy of the merged archive: %+v", restored)
	}
	if repeat := copyArchive(0); repeat.ID != restored.ID {
		t.Fatalf("repeat copy duplicated the archive: %+v", repeat)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM name_ref_changes WHERE row_table='prop_archives' AND row_id=? AND merge_id=? AND job_id=?`,
		1, restored.ID, merges[0].ID, restored.Locator.JobID)
	if _, err := db.UnmergeNames(dest.Key, merges[0].ID); err != nil {
		t.Fatal(err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE id=? AND owner_ref=?`, 1, restored.ID, merges[0].Merge)
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE id=? AND owner_ref=?`, 1, prop.ID, initial.Names[1].ID)
}

func TestRC10P2BEffectKnowledgeBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, parentBoundary, effectBoundary, body, delta string
		knows, allowed                                    bool
	}{
		{name: "ancestor", parentBoundary: "M0", knows: true, allowed: true},
		{name: "parent", parentBoundary: "M1", knows: true, allowed: true},
		{name: "effect hides from player", effectBoundary: "N1", knows: true},
		{name: "protected effect name", delta: "Raven Vale", knows: true},
		{name: "protected parent name", body: "Raven Vale was at the vault."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ancestor := ledgerEvent("M0", 1, "A visitor arrived.")
			body := tc.body
			if body == "" {
				body = "The player found a key."
			}
			m := ledgerEvent("M1", 2, body, memory.Effect{About: "N1", Slot: "item", Value: "key", Delta: tc.delta, EffectUID: 1})
			if tc.parentBoundary == "M0" {
				m.At = ancestor.ID
			}
			k := memory.Known{
				Memories:  []memory.KnownMemory{ancestor, m},
				Names:     []memory.KnownName{{ID: "N1", Name: "Player"}, {ID: "N2", Name: "Guard"}, {ID: "N3", Name: "Raven Vale"}},
				Awareness: []memory.KnownAwareness{hiddenFrom("N3", "N1", 1)},
			}
			if tc.parentBoundary != "" {
				k.Awareness = append(k.Awareness, hiddenFrom(tc.parentBoundary, "N2", 1))
			}
			if tc.effectBoundary != "" {
				k.Awareness = append(k.Awareness, hiddenFrom("M1.1", tc.effectBoundary, 2))
			}
			if tc.knows {
				k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: "M1", Kind: "knows", Turn: 2, Knows: memory.Knows{Who: "N1", Via: "direct", Extent: "whole"}})
			}
			eval := NewAwarenessEvaluator(k, nil)
			role := NewSpoilerRole(eval, []string{"N1"})
			p, found := eval.Project("M1.1", nil, nil, AwarenessPlacement{})
			if !found || !p.protected() {
				t.Fatalf("fixture needs a protected effect: %+v", p)
			}
			if tc.parentBoundary != "" && !slices.ContainsFunc(p.Protection.Unresolved, func(a memory.KnownAwareness) bool {
				return a.Target == tc.parentBoundary
			}) {
				t.Fatalf("effect did not inherit boundary %s: %+v", tc.parentBoundary, p.Protection.Unresolved)
			}
			if role.Allows("M1.1") != tc.allowed {
				t.Fatalf("effect access: wanted %t, projection %+v", tc.allowed, p)
			}
		})
	}
}
