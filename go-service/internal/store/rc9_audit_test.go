package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestWave3RC9InheritedEffectKnowledge(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		hide  bool
		delta string
	}{
		{name: "inherited"},
		{name: "effect boundary", hide: true},
		{name: "named boundary", delta: "Raven Vale"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			m := ledgerEvent("M1", 1, "The player picked up an item.", memory.Effect{
				About: "N1", Slot: "item", Value: "key", Delta: scenario.delta, EffectUID: 1,
			})
			k := memory.Known{
				Memories: []memory.KnownMemory{m},
				Names:    []memory.KnownName{{ID: "N1", Name: "Player"}, {ID: "N2", Name: "Guard"}, {ID: "N3", Name: "Raven Vale"}},
				Awareness: []memory.KnownAwareness{
					hiddenFrom("M1", "N2", 1),
					hiddenFrom("N3", "N1", 1),
					{Target: "M1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N1", Via: "direct", Extent: "whole"}},
				},
			}
			if scenario.hide {
				k.Awareness = append(k.Awareness, hiddenFrom("M1.1", "N1", 1))
			}
			role := NewSpoilerRole(NewAwarenessEvaluator(k, nil), []string{"N1"})
			if scenario.name == "inherited" {
				view, visible, redacted := role.ProjectMemoryView(ListedMemory{ID: m.ID, Body: m.Body, Effects: m.Effects})
				if !role.Allows("M1") || !role.Allows("M1.1") || !visible || redacted || len(view.Effects) != 1 || view.Effects[0].Value != "key" {
					t.Fatalf("player's inherited effect: %+v, visible=%t redacted=%t", view.Effects, visible, redacted)
				}
			} else {
				effects, redacted := role.projectPriorEffects(m.ID, m.Effects)
				if role.Allows("M1.1") || !redacted || len(effects) != 0 {
					t.Fatalf("effect with independent protection: %+v, redacted=%t", effects, redacted)
				}
			}
		})
	}
}

func TestWave3RC9HistoricalEffectSlots(t *testing.T) {
	hidden := memory.Effect{About: "N1", Slot: "code", Value: "AX17", EffectUID: 1}
	public := memory.Effect{About: "N1", Slot: "item", Value: "key", EffectUID: 2}
	for _, scenario := range []struct {
		name    string
		current []memory.Effect
		byRef   bool
	}{
		{name: "reordered UID", current: []memory.Effect{public, hidden}},
		{name: "shortened", current: []memory.Effect{public}},
		{name: "reordered refs", current: []memory.Effect{public, hidden}, byRef: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			m := ledgerEvent("M1", 1, "The vault was opened.", scenario.current...)
			k := memory.Known{
				Memories: []memory.KnownMemory{m},
				Names:    []memory.KnownName{{ID: "N1", Name: "Player"}, {ID: "N2", Name: "Guard"}},
				Awareness: []memory.KnownAwareness{
					hiddenFrom("M1.1", "N2", 1),
					{Target: "M1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N1"}},
				},
			}
			role := NewSpoilerRole(NewAwarenessEvaluator(k, nil), []string{"N1"})
			incoming := []memory.Effect{hidden, public}
			refs := []string{"N1", "N1"}
			if scenario.byRef {
				incoming[0].EffectUID, incoming[1].EffectUID = 0, 0
				refs = []string{"M1.1", "M1.2"}
			}
			effects, keptRefs, redacted := role.projectEffects(m.ID, incoming, refs)
			if !redacted || len(effects) != 1 || effects[0].Value != public.Value || !slices.Equal(keptRefs, refs[1:]) {
				t.Fatalf("historical effects: %+v refs=%v redacted=%t", effects, keptRefs, redacted)
			}
			stale := public
			stale.Value = hidden.Value
			if effects, _, redacted := role.projectEffects(m.ID, []memory.Effect{stale}, nil); !redacted || len(effects) != 0 {
				t.Fatalf("same UID with stale content: %+v redacted=%t", effects, redacted)
			}
		})
	}
}

func TestWave2PropsRC9ReferenceOnlySource(t *testing.T) {
	for _, reference := range []string{"mention", "awareness"} {
		t.Run(reference, func(t *testing.T) {
			db := testDB(t)
			wave2SetPropsEnabled(t, db, true)
			first, second := detailFixtureTurn(1, "The code was found."), detailFixtureTurn(2, "The code is AX17.")
			s := lifecycle.Restore("chat:rc9-reference-source", []*lifecycle.Turn{first, second}, nil)
			detailSaveSession(t, db, s)
			_, original := detailSave(t, db, memory.SourceOf(s.Key, first), `{"entities":[
				{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"}],
				"memories":[{"id":"m1","kind":"event","body":"The vault code is AX17.","hide_from":["n1"]}]}`)
			mem, viewer, guard := original.Memories[0].ID, original.Names[0].ID, original.Names[1].ID
			raw := fmt.Sprintf(`{"memories":[{"ref":%q,"q":"The code is AX17."}]}`, mem)
			mentions, awareness := 1, 0
			if reference == "awareness" {
				raw = fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"via":"guess","extent":"part"}]}]}`, mem, guard)
				mentions, awareness = 0, 1
			}
			job, _ := detailSave(t, db, memory.SourceOf(s.Key, second), raw)
			for _, table := range []string{"memories", "names", "name_relations"} {
				wave2Count(t, db, "SELECT COUNT(*) FROM "+table+" WHERE job_id=?", 0, job.ID)
			}
			wave2Count(t, db, "SELECT COUNT(*) FROM mentions WHERE job_id=? AND target=?", mentions, job.ID, mem)
			wave2Count(t, db, "SELECT COUNT(*) FROM awareness WHERE job_id=? AND target=?", awareness, job.ID, mem)
			prop := wave2MakeProp(t, db, wave2PropDraft(s, second, job, "assistant", "rune"), "Vault code AX17", "", "", false)
			for _, role := range []*SpoilerRole{nil, rc9Player(t, db, s.Key, viewer)} {
				rows, err := db.PropTurnRows(t.Context(), s.Key, second.ID, role != nil, role)
				if err != nil || len(rows) != 0 {
					t.Fatalf("reference-only job exposed turn rows: %+v (%v)", rows, err)
				}
				rc9HiddenArchive(t, db, s.Key, prop.ID, role)
			}
		})
	}
}

func TestWave2PropsRC9RemadeSource(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	first, second := detailFixtureTurn(1, "Viewer arrived."), detailFixtureTurn(2, "The vault was checked.")
	s := lifecycle.Restore("chat:rc9-remade-source", []*lifecycle.Turn{first, second}, nil)
	detailSaveSession(t, db, s)
	_, people := detailSave(t, db, memory.SourceOf(s.Key, first), `{"entities":[{"id":"n1","name":"Viewer","type":"person"}]}`)
	src := memory.SourceOf(s.Key, second)
	job, _ := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"event","body":"A routine check."}]}`)
	prop := wave2MakeProp(t, db, wave2PropDraft(s, second, job, "assistant", "rune"), "Vault code AX17", "", "", false)
	if _, err := db.OpenProp(t.Context(), s.Key, prop.ID, false); err != nil {
		t.Fatalf("public archive before remake: %v", err)
	}
	viewer := people.Names[0].ID
	live, _ := p1Remake(t, db, src, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":"The vault code is AX17.","hide_from":[%q]}]}`, viewer))
	if prop.Locator.JobID != job.ID || prop.Locator.JobID == live.ID {
		t.Fatalf("expected a stored job distinct from the remake: %+v, live %d", prop.Locator, live.ID)
	}
	for _, role := range []*SpoilerRole{nil, rc9Player(t, db, s.Key, viewer)} {
		rc9HiddenArchive(t, db, s.Key, prop.ID, role)
	}
}

func rc9Player(t *testing.T, db *DB, chat, ref string) *SpoilerRole {
	t.Helper()
	snapshot, err := db.ReadAwareness(t.Context(), chat)
	if err != nil {
		t.Fatal(err)
	}
	return NewSpoilerRole(snapshot.Evaluator, []string{ref})
}

func rc9HiddenArchive(t *testing.T, db *DB, chat string, id int64, role *SpoilerRole) {
	t.Helper()
	if _, list, err := db.ListProps(t.Context(), chat, role != nil, role); err != nil || len(list) != 0 {
		t.Fatalf("protected source listed archive: %+v (%v)", list, err)
	}
	if opened, err := db.OpenProp(t.Context(), chat, id, role != nil, role); !errors.Is(err, ErrPropSecret) {
		t.Fatalf("protected source opened archive: %+v (%v)", opened, err)
	}
}

func TestWave2PropsRC9ReboundOwnerMerge(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	source, turn := wave2PropFixture(t, db, "chat:rc9-merge-source", 7)
	const dest = "chat:rc9-merge-dest"
	job, items := detailSave(t, db, memory.SourceOf(source.Key, turn), wave2PropOutput)
	owner, keep := items.Names[0].ID, items.Names[1].ID
	draft := wave2PropDraft(source, turn, job, "assistant", "rune")
	wave2MakeProp(t, db, draft, "Owner's archive", "", owner, false)
	if _, err := db.MergeNames(source.Key, keep, owner); err != nil {
		t.Fatal(err)
	}
	if result, err := db.ChatOperation("copy", source.Key, dest, false); err != nil || result.UnmatchedTurns != 1 {
		t.Fatalf("unmatched copy: %+v (%v)", result, err)
	}
	_, list, err := db.ListProps(t.Context(), dest, true)
	if err != nil || len(list) != 1 || list[0].Locator.TurnID != 0 {
		t.Fatalf("unbound archive: %+v (%v)", list, err)
	}
	id := list[0].ID
	_, target := wave2PropFixture(t, db, dest, 22)
	if result, err := db.ChatOperation("copy", source.Key, dest, false); err != nil || result.CopiedTurns != 1 {
		t.Fatalf("rebound copy: %+v (%v)", result, err)
	}
	_, list, err = db.ListProps(t.Context(), dest, true)
	if err != nil || len(list) != 1 || list[0].ID != id || list[0].Locator.TurnID != target.ID {
		t.Fatalf("rebound archive: %+v (%v)", list, err)
	}
	var mergeID int64
	var destKeep, destOwner string
	if err := db.sql.QueryRow(`SELECT id,keep_ref,merge_ref FROM name_merges WHERE session_key=? AND undone_at IS NULL`,
		dest).Scan(&mergeID, &destKeep, &destOwner); err != nil || list[0].OwnerRef != destKeep {
		t.Fatalf("rebound owner=%s, copied merge %s → %s (%v)", list[0].OwnerRef, destOwner, destKeep, err)
	}
	if _, err := db.UnmergeNames(dest, mergeID); err != nil {
		t.Fatal(err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE session_key=? AND id=? AND owner_ref=?`, 1, dest, id, destOwner)
}

func TestWave3RC9RepeatCopyKeepsInheritedPlayer(t *testing.T) {
	db := testDB(t)
	parent, pt := wave2PropFixture(t, db, "chat:rc9-parent", 7)
	parentSource := memory.SourceOf(parent.Key, pt)
	_, inherited := detailSave(t, db, parentSource, wave2PropOutput)
	src, st := wave2PropFixture(t, db, "chat:rc9-sibling-source", 22)
	dest, dt := wave2PropFixture(t, db, "chat:rc9-sibling-dest", 33)
	wire, err := json.Marshal(parentSource)
	if err != nil {
		t.Fatal(err)
	}
	extra := detailFixtureTurn(23, "A character only on this branch.")
	src = lifecycle.Restore(src.Key, []*lifecycle.Turn{st, extra}, nil)
	for _, child := range []struct {
		session *lifecycle.Session
		turn    *lifecycle.Turn
	}{{src, st}, {dest, dt}} {
		child.session.BranchOf = [2]string{parent.Key, pt.Responses[0].Key}
		child.session.RecordCopies(child.session.BranchOf, map[int]lifecycle.Copy{child.turn.ID: {
			Own: memory.WholeSourceOf(child.session.Key, child.turn).Key(), Source: string(wire),
		}})
		detailSaveSession(t, db, child.session)
	}
	_, foreign := detailSave(t, db, memory.SourceOf(src.Key, extra), `{"entities":[{"id":"n3","name":"Foreign","type":"person"}]}`)
	if result, err := db.ChatOperation("copy", src.Key, dest.Key, false); err != nil || result.CopiedTurns != 0 || result.ExistingTurns != 1 {
		t.Fatalf("first zero-job copy: %+v (%v)", result, err)
	}
	player := inherited.Names[0].ID
	if err := db.SetSpoilerPlayerRefs(t.Context(), src.Key, []string{player, foreign.Names[0].ID}); err != nil {
		t.Fatal(err)
	}
	if result, err := db.ChatOperation("copy", src.Key, dest.Key, false); err != nil || result.CopiedTurns != 0 || result.ExistingTurns != 1 {
		t.Fatalf("repeat zero-job copy: %+v (%v)", result, err)
	}
	if refs, err := db.SpoilerPlayerRefs(t.Context(), dest.Key); err != nil || !slices.Equal(refs, []string{player}) {
		t.Fatalf("destination player refs %v (%v), want inherited %s", refs, err, player)
	}
}

func TestWave3RC9DisplayNameLooksLikeReference(t *testing.T) {
	whoKey := awarenessWhoKey(map[string]string{"N2": "N7", "N3": "Viewer"}, nil)
	for input, want := range map[string]string{"N7": "N2", "N2": "N2", "n2": "N2", "N1": "N1", "n1": "N1"} {
		if got := whoKey(input); got != want {
			t.Errorf("awarenessWhoKey(%q) = %q, want %q", input, got, want)
		}
	}
}
