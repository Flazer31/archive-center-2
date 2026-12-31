package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestRC16ChangeLedgerStoredEffectUIDs(t *testing.T) {
	db := testDB(t)
	const delta = "-10 to Raven"
	body := strings.Repeat("The lengthy negotiations continued. ", 40)
	s := lifecycle.Restore("chat:rc16-ledger", []*lifecycle.Turn{detailFixtureTurn(1, "Negotiations ended.")}, nil)
	detailSaveSession(t, db, s)
	_, items := detailSave(t, db, turnSource(s, 0), fmt.Sprintf(`{"entities":[
		{"id":"n1","name":"Mina","type":"person"},
		{"id":"n2","name":"Raven","type":"person","hide_from":["Visitor"]}],
		"memories":[{"id":"m1","kind":"event","body":%q,"effects":[
			{"about":"n1","slot":"balance","before":"100","value":"90","delta":%q,"how":"paid","status":"settled"},
			{"about":"n1","slot":"fees","value":"5","delta":"+2","how":"charged","status":"settled"}]}]}`, body, delta))
	effects := items.Memories[0].Effects
	if len(effects) != 2 {
		t.Fatalf("stored effects: %+v", effects)
	}
	for i, e := range effects {
		if e.EffectUID != i+1 || e.How == "" || e.Status == "" {
			t.Fatalf("stored effect %d needs a UID, how, and status: %+v", i, e)
		}
	}
	// Explicitly exercise the default delivery path without a spoiler role.
	got := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "Mina asks about the balance and fees", Chars: 400, Secret: 400})
	if !slices.ContainsFunc(got.Trace, func(row TraceRow) bool {
		return row.ID == items.Memories[0].ID && row.Result == "over_ceiling"
	}) {
		t.Fatalf("fixture needs the ledger to summarize an over-budget event: %+v", got.Trace)
	}
	if len(got.SecretLedger) != 1 || !strings.Contains(got.SecretLedger[0], delta) ||
		!strings.Contains(got.SecretLedger[0], "100") || !strings.Contains(got.RetainedBlock, got.SecretLedger[0]) {
		t.Errorf("retained ledger lost the stored balance history: %q, block %q", got.SecretLedger, got.RetainedBlock)
	}
	if len(got.Ledger) != 1 || !strings.Contains(got.Ledger[0], "fees: 5 (+2)") || strings.Contains(got.PDFBlock, "Raven") {
		t.Errorf("unexpected public ledger %q or PDF %q", got.Ledger, got.PDFBlock)
	}
}

func TestRC16TargetMetaCycle(t *testing.T) {
	view := func(id string, unlike ...string) memory.KnownMemory {
		return memory.KnownMemory{ID: id, Turn: 1, Memory: memory.Memory{
			Kind: "view", Owner: "N1", Aspect: "belief", Body: "View " + id, Unlike: memory.Refs(unlike),
		}}
	}
	k := memory.Known{
		Names:    []memory.KnownName{{ID: "N1", Name: "Viewer"}},
		Memories: []memory.KnownMemory{view("M1", "M2"), view("M2", "M1"), view("M3")},
	}
	role := NewSpoilerRole(NewAwarenessEvaluator(k, nil), []string{"N1"})
	for _, id := range []string{"M1", "M2"} {
		if !role.AllowsAwarenessTarget(id) || role.AllowsTargetMeta(id) {
			t.Fatalf("cycle must reject target metadata for %s", id)
		}
		if _, cached := role.targetMeta[id]; cached {
			t.Errorf("cycle-truncated result cached for %s", id)
		}
	}
	if len(role.checkingMeta) != 0 {
		t.Fatalf("cycle left active target checks: %v", role.checkingMeta)
	}
	if !role.AllowsTargetMeta("M03") || !role.targetMeta["M3"] {
		t.Fatalf("acyclic target should be allowed and cached canonically: %v", role.targetMeta)
	}
}

func TestRC16DetailOmitsRedactedEffectWasNodes(t *testing.T) {
	db := testDB(t)
	s := lifecycle.Restore("chat:rc16-effect-was", []*lifecycle.Turn{
		detailFixtureTurn(1, "The witness departs."),
		detailFixtureTurn(2, "The original entry was filed."),
		detailFixtureTurn(3, "The entry was revised."),
	}, nil)
	detailSaveSession(t, db, s)
	_, first := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Off-turn Witness","type":"person"}]}`)
	_, prior := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"The original entry was filed.","effects":[
			{"about":"n1+%s","slot":"code","value":"Hidden code"},{"slot":"status","value":"filed"}]}]}`, first.Names[0].ID))
	hidden, visible := prior.Memories[0].ID+".1", prior.Memories[0].ID+".2"
	_, current := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":"The entry was revised.","effects":[
		{"slot":"status","value":"reviewed","was":[%q]},
		{"slot":"code","value":"changed","was":[%q,%q]}]}]}`, visible, hidden, visible))
	id := current.Memories[0].ID
	raw := detailGet(t, db, s.Key, 3, id)
	if !slices.ContainsFunc(raw.Related, func(n DetailRelated) bool {
		return n.Field == "effects.2.was.1" && n.ID == visible
	}) {
		t.Fatalf("fixture lacks the related node at the original index: %+v", raw.Related)
	}
	if _, err := db.sql.Exec(`UPDATE logical_turns SET off=TRUE WHERE session_key=? AND turn_id=1`, s.Key); err != nil {
		t.Fatal(err)
	}
	role := rc9Player(t, db, s.Key, prior.Names[0].ID)
	got, masked, err := db.ReadSpoilerMemoryDetail(s.Key, 3, id, "", 30, role)
	if err != nil || masked || len(got.Memory.Effects) != 2 {
		t.Fatalf("visible effects missing: %+v, masked=%t, err=%v", got.Memory.Effects, masked, err)
	}
	if !slices.Equal(got.Memory.Effects[0].Was, []string{visible}) || len(got.Memory.Effects[1].Was) != 0 {
		t.Errorf("unexpected projected history: %+v", got.Memory.Effects)
	}
	var wasFields []string
	for _, node := range got.Related {
		if strings.HasPrefix(node.Field, "effects.") && strings.Contains(node.Field, ".was.") {
			wasFields = append(wasFields, node.Field+"="+node.ID)
		}
	}
	if !slices.Equal(wasFields, []string{"effects.1.was.0=" + visible}) {
		t.Errorf("related history must match the surviving fields: %v", wasFields)
	}
}
