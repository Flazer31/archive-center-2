package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestRC14SubjectlessEarlierValues(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct{ priorSubject, value, slot string }{
		{"n1", "731", "code"}, {"n1+n2", "731", "code"},
		{"n1", "PRIVATE43", "code"}, {"n1+n2", "PRIVATE43", "code"},
		{"n1+n2", "PRIVATE43", "position"},
	} {
		t.Run(tc.priorSubject+"/"+tc.value+"/"+tc.slot, func(t *testing.T) {
			first, second := detailFixtureTurn(1, "An old code."), detailFixtureTurn(2, "A new code.")
			s := lifecycle.Restore("chat:rc14-"+tc.priorSubject+"-"+tc.value+"-"+tc.slot, []*lifecycle.Turn{first, second}, nil)
			detailSaveSession(t, db, s)
			_, prior := detailSave(t, db, turnSource(s, 0), fmt.Sprintf(`{"entities":[
				{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Scout","type":"person"}],"memories":[
				{"id":"m1","kind":"event","body":"The old code was filed.","hide_from":["n1"],
				"effects":[{"about":%q,"slot":"code","value":%q}]}]}`, tc.priorSubject, tc.value))
			const body, value = "The code was updated.", "CURRENT_CODE"
			_, current := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[
				{"id":"m1","kind":"event","body":%q,"effects":[
				{"slot":%q,"before":%q,"delta":%q,"value":%q}]}]}`, body, tc.slot, tc.value, "from "+tc.value, value))
			m := current.Memories[0]
			if len(m.Effects) != 1 || m.Effects[0].About != "" || m.Effects[0].Before != tc.value ||
				m.Effects[0].Delta != "from "+tc.value || len(m.Effects[0].Was) != 0 || len(m.Was) != 0 {
				t.Fatalf("fixture requires subjectless history with no was edge: %+v", m)
			}
			if _, err := db.SetMemoryHold(s.Key, m.ID, HoldPin); err != nil {
				t.Fatal(err)
			}
			d, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: body, Chars: 3000})
			if err != nil {
				t.Fatal(err)
			}
			for _, rendered := range []string{d.PDFBlock, d.WholeLine(slices.Index(d.IDs, m.ID))} {
				if !strings.Contains(rendered, value) || strings.Contains(rendered, tc.value) {
					t.Errorf("public delivery exposed old history or dropped the current value: %q", rendered)
				}
			}
			role := rc9Player(t, db, s.Key, prior.Names[0].ID)
			if role.Allows(prior.Memories[0].ID) || !role.AllowsAwarenessTarget(m.ID+".1") {
				t.Fatal("fixture needs a hidden predecessor and a visible current effect")
			}
			effects, redacted := role.projectPriorEffects(m.ID, m.Effects)
			if !redacted || len(effects) != 1 || effects[0].Value != value || effects[0].Before != "" || effects[0].Delta != "" {
				t.Errorf("role view exposed old history or dropped the current effect: %+v", effects)
			}
		})
	}
}

func TestRC14PublicUnlikeProseProtectsPropAndJob(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	first, second, third := detailFixtureTurn(1, "The vault was inspected."), detailFixtureTurn(2, "An interpretation."), detailFixtureTurn(3, "A routine entry.")
	s := lifecycle.Restore("chat:rc14-unlike-prose", []*lifecycle.Turn{first, second, third}, nil)
	detailSaveSession(t, db, s)
	_, prior := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Viewer","type":"person"},
		{"id":"n2","name":"Raven Vale","type":"person","hide_from":["n1"]}]}`)
	job, items := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":%q,"aspect":"belief","body":"An interpretation.","unlike":["Raven Vale's account"]}]}`, prior.Names[0].ID))
	m := items.Memories[0]
	if !slices.Equal(m.Unlike, []string{"Raven Vale's account"}) {
		t.Fatalf("fixture requires stored Unlike prose: %+v", m)
	}
	rc10HiddenTurnAndArchive(t, db, s, second, job, nil)
	publicJob, _ := detailSave(t, db, turnSource(s, 2), `{"memories":[{"id":"m1","kind":"fact","body":"A routine entry."}]}`)
	locator := wave2PropDraft(s, third, publicJob, "assistant", "rune")
	public := wave2MakeProp(t, db, locator, "Routine", "", "", false)
	linked := wave2MakeProp(t, db, locator, "Interpretation", m.ID, "", false)
	if _, err := db.OpenProp(t.Context(), s.Key, linked.ID, false); !errors.Is(err, ErrPropSecret) {
		t.Errorf("public-only archive opened a prop linked to the concealed view: %v", err)
	}
	if _, err := db.OpenProp(t.Context(), s.Key, public.ID, false); err != nil {
		t.Errorf("public-only archive rejected the public prop: %v", err)
	}
}

func TestRC14UnlikeHiddenEffectProtectsRoleProp(t *testing.T) {
	known := memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "Viewer", Type: "person"}},
		Memories: []memory.KnownMemory{{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Body: "The ledger changed.", Effects: []memory.Effect{
			{About: "N1+N2", Slot: "code", Value: "updated"}, {About: "N1", Slot: "status", Value: "filed"},
		}}}},
	}
	eval := NewAwarenessEvaluator(known, nil)
	role := NewSpoilerRole(eval, []string{"N1"})
	if !role.Allows("M1.1") || role.AllowsAwarenessTarget("M1.1") || !role.AllowsAwarenessTarget("M1.2") {
		t.Fatal("fixture needs a hidden effect with a readable coordinate")
	}
	if !propUnlikeProtected(memory.Refs{"M1.1"}, role, eval) || propUnlikeProtected(memory.Refs{"M1.2"}, role, eval) {
		t.Error("role prop protection must distinguish the hidden effect from the public effect")
	}
}

func TestRC14ListedAwarenessVisibleMultiplicity(t *testing.T) {
	const body = "The ledger changed."
	for _, visible := range []string{"M1", "M1.2"} {
		t.Run(visible, func(t *testing.T) {
			known := memory.Known{
				Names: []memory.KnownName{{ID: "N1", Name: "Alice", Type: "person"}},
				Memories: []memory.KnownMemory{{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Body: body, Effects: []memory.Effect{
					{About: "N1+N2", Slot: "code", Value: "updated"}, {About: "N1", Slot: "status", Value: "filed"},
				}}}},
				Awareness: []memory.KnownAwareness{
					{Target: "M1.1", Kind: "knows", Turn: 2, Knows: memory.Knows{Who: "N1"}},
					{Target: visible, Kind: "knows", Turn: 2, Knows: memory.Knows{Who: "N1"}},
				},
			}
			role := NewSpoilerRole(NewAwarenessEvaluator(known, nil), []string{"N1"})
			if !role.Allows("M1.1") || role.AllowsAwarenessTarget("M1.1") || !role.AllowsAwarenessTarget(visible) {
				t.Fatal("fixture needs one visible and one hidden awareness target")
			}
			listed := ListedMemory{ID: "M1", Body: body, Aware: []ListedAwareness{
				{Kind: "knows", Who: "Alice", Target: "M1.1"}, {Kind: "knows", Who: "Alice", Target: visible},
			}}
			raw, err := json.Marshal(listed)
			if err != nil {
				t.Fatal(err)
			}
			var decoded ListedMemory
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatal(err)
			}
			if len(decoded.Aware) != 2 || decoded.Aware[0].Target != "" || decoded.Aware[1].Target != "" {
				t.Fatalf("fixture needs both JSON rows to lose their target: %+v", decoded.Aware)
			}
			view, ok, _ := role.ProjectMemoryView(decoded)
			if want := (ListedAwareness{Kind: "knows", Who: "Alice"}); !ok || !slices.Equal(view.Aware, []ListedAwareness{want}) {
				t.Errorf("JSON projection must retain one visible occurrence: %+v", view.Aware)
			}
			decoded.Aware[1].Target = visible
			view, ok, _ = role.ProjectMemoryView(decoded)
			if !ok || !slices.Equal(view.Aware, decoded.Aware[1:]) {
				t.Errorf("the targeted row must reserve the occurrence in a mixed projection: %+v", view.Aware)
			}
		})
	}
}
