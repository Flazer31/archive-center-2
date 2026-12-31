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

func TestRC13ShortConcealedPrior(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct {
		name, prior, current, slot, before, delta string
		masked                                    bool
	}{
		{"composite to member", "n1+n2", "n1", "code", "731", "from 731", true},
		{"member to composite", "n1", "n1+n2", "code", "731", "from 731", true},
		{"overlapping composites", "n1+n2", "n2+n3", "code", "", "from 731", true},
		{"subjectless prior", "", "n1", "code", "731", "from 731", true},
		{"different slot", "n1+n2", "n1", "position", "731", "from 731", false},
		{"different members", "n1+n2", "n3", "code", "731", "from 731", false},
		{"unrelated number", "n1+n2", "n1", "code", "1731", "from 1731", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := detailFixtureTurn(1, "An old code."), detailFixtureTurn(2, "A new code.")
			s := lifecycle.Restore("chat:rc13-"+strings.ReplaceAll(tc.name, " ", "-"), []*lifecycle.Turn{first, second}, nil)
			detailSaveSession(t, db, s)
			_, prior := detailSave(t, db, turnSource(s, 0), fmt.Sprintf(`{"entities":[
				{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Scout","type":"person"},
				{"id":"n3","name":"Guard","type":"person"}],"memories":[
				{"id":"m1","kind":"event","body":"The old code was filed.","hide_from":["n1"],
				"effects":[{"about":%q,"slot":"code","value":"731"}]}]}`, tc.prior))
			about := memory.MapAbout(tc.current, func(ref string) string {
				for i, local := range []string{"n1", "n2", "n3"} {
					if local == ref {
						return prior.Names[i].ID
					}
				}
				return ref
			})
			const body, value = "The code was updated.", "CURRENT_CODE"
			_, current := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[
				{"id":"m1","kind":"event","body":%q,"effects":[
				{"about":%q,"slot":%q,"before":%q,"delta":%q,"value":%q}]}]}`,
				body, about, tc.slot, tc.before, tc.delta, value))
			m := current.Memories[0]
			if len(m.Effects) != 1 || m.Effects[0].Before != tc.before || m.Effects[0].Delta != tc.delta || len(m.Effects[0].Was) != 0 {
				t.Fatalf("fixture needs the supplied history without a was edge: %+v", m.Effects)
			}
			if _, err := db.SetMemoryHold(s.Key, m.ID, HoldPin); err != nil {
				t.Fatal(err)
			}
			d, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: body, Chars: 3000})
			if err != nil {
				t.Fatal(err)
			}
			for _, rendered := range []string{d.PDFBlock, d.WholeLine(slices.Index(d.IDs, m.ID))} {
				if !strings.Contains(rendered, value) || tc.before != "" && strings.Contains(rendered, tc.before) == tc.masked ||
					strings.Contains(rendered, tc.delta) == tc.masked {
					t.Errorf("public delivery, want masked=%t: %q", tc.masked, rendered)
				}
			}
			role := rc9Player(t, db, s.Key, prior.Names[0].ID)
			if role.Allows(prior.Memories[0].ID) || !role.AllowsAwarenessTarget(m.ID+".1") {
				t.Fatal("fixture needs a hidden predecessor and visible current effect")
			}
			projected, redacted := role.projectPriorEffects(m.ID, m.Effects)
			wantBefore, wantDelta := tc.before, tc.delta
			if tc.masked {
				wantBefore, wantDelta = "", ""
			}
			if redacted != tc.masked || len(projected) != 1 || projected[0].Value != value ||
				projected[0].Before != wantBefore || projected[0].Delta != wantDelta {
				t.Errorf("role delivery, want masked=%t: %+v", tc.masked, projected)
			}
		})
	}
}

func TestRC13UnlikeProtectsPropSource(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	first, second, third := detailFixtureTurn(1, "The vault was inspected."),
		detailFixtureTurn(2, "One interpretation."), detailFixtureTurn(3, "Another interpretation.")
	s := lifecycle.Restore("chat:rc13-unlike-prop", []*lifecycle.Turn{first, second, third}, nil)
	detailSaveSession(t, db, s)
	_, prior := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Viewer","type":"person"}],"memories":[
		{"id":"m1","kind":"fact","body":"The concealed result.","hide_from":["n1"]},
		{"id":"m2","kind":"fact","body":"The public result."}]}`)
	viewer := prior.Names[0].ID
	var hiddenView string
	for i, turn := range []*lifecycle.Turn{second, third} {
		job, items := detailSave(t, db, turnSource(s, i+1), fmt.Sprintf(`{"memories":[
			{"id":"m1","kind":"view","owner":%q,"aspect":"belief","body":"An interpretation.","unlike":[%q]}]}`,
			viewer, prior.Memories[i].ID))
		role := rc9Player(t, db, s.Key, viewer)
		if m := items.Memories[0]; !role.Allows(m.ID) || !slices.Equal(m.Unlike, []string{prior.Memories[i].ID}) {
			t.Fatalf("fixture needs a readable coordinate with a stored unlike reference: %+v", m)
		}
		if i == 0 {
			hiddenView = items.Memories[0].ID
			rc10HiddenTurnAndArchive(t, db, s, turn, job, nil, role)
			continue
		}
		locator := wave2PropDraft(s, turn, job, "assistant", "rune")
		prop := wave2MakeProp(t, db, locator, "Public interpretation", items.Memories[0].ID, "", false)
		linked := wave2MakeProp(t, db, locator, "Cross-turn interpretation", hiddenView, "", false)
		for _, r := range []*SpoilerRole{nil, role} {
			if opened, err := db.OpenProp(t.Context(), s.Key, linked.ID, r != nil, r); !errors.Is(err, ErrPropSecret) {
				t.Errorf("the cross-turn link must protect the archive: %+v (%v)", opened, err)
			}
			_, list, err := db.ListProps(t.Context(), s.Key, r != nil, r)
			if err != nil || len(list) != 1 || list[0].ID != prop.ID {
				t.Errorf("the archive referencing the public memory must survive: %+v (%v)", list, err)
			}
		}
	}
}

func TestRC13PropEffectCoordinate(t *testing.T) {
	for _, tc := range []struct {
		name, subject      string
		unlike             memory.Refs
		protected, allowed bool
	}{
		{name: "public effect", subject: "N1", allowed: true},
		{name: "protected parent unlike", subject: "N1", unlike: memory.Refs{"M2"}, protected: true},
		{name: "hidden effect subject", subject: "N1+N2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			known := memory.Known{
				Names: []memory.KnownName{{ID: "N1", Name: "Viewer", Type: "person"}},
				Memories: []memory.KnownMemory{
					{ID: "M1", Turn: 2, Memory: memory.Memory{Kind: "event", Body: "The ledger changed.",
						Unlike: tc.unlike, Effects: []memory.Effect{{About: tc.subject, Slot: "code", Value: "updated"}}}},
					{ID: "M2", Turn: 1, Memory: memory.Memory{Kind: "fact", Body: "A concealed result."}},
				},
				Awareness: []memory.KnownAwareness{{Target: "M2", Kind: "hide_from", Turn: 1, Knows: memory.Knows{Who: "N1"}}},
			}
			e := NewAwarenessEvaluator(known, nil)
			r := NewSpoilerRole(e, []string{"N1"})
			p := Prop{Title: "Ledger entry", MemoryID: "M1.1"}
			if !r.Allows(p.MemoryID) {
				t.Fatal("fixture needs the effect coordinate to be readable before the prop checks")
			}
			if got := propProtected(p, e); got != tc.protected {
				t.Errorf("propProtected = %t, want %t", got, tc.protected)
			}
			if got := r.allowsProp(p); got != tc.allowed {
				t.Errorf("allowsProp = %t, want %t", got, tc.allowed)
			}
		})
	}
}

func TestRC13ProjectedMemoryAwarenessAfterJSON(t *testing.T) {
	const body = "The ledger changed."
	known := memory.Known{
		Names: []memory.KnownName{
			{ID: "N1", Name: "Viewer", Type: "person"},
			{ID: "N3", Name: "Bob", Type: "person"},
			{ID: "N4", Name: "Alice", Type: "person"},
			{ID: "N5", Name: "Carol", Type: "person"},
		},
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 2, Memory: memory.Memory{Kind: "event", Body: body, Effects: []memory.Effect{
				{About: "N1+N2", Slot: "code", Value: "updated"}, // N2 is off-turn.
				{About: "N1", Slot: "status", Value: "filed"},
			}}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M1.1", Kind: "knows", Turn: 3, Knows: memory.Knows{Who: "N3"}},
			{Target: "M1", Kind: "knows", Turn: 3, Knows: memory.Knows{Who: "N4"}},
			{Target: "M1.2", Kind: "knows", Turn: 3, Knows: memory.Knows{Who: "N5"}},
		},
	}
	r := NewSpoilerRole(NewAwarenessEvaluator(known, nil), []string{"N1"})
	if !r.Allows("M1.1") || r.AllowsAwarenessTarget("M1.1") || !r.AllowsAwarenessTarget("M1.2") || !r.Allows("N3") {
		t.Fatal("fixture needs a visible learner and an effect hidden only by its subject")
	}
	m := ListedMemory{ID: "M1", Body: body, Aware: []ListedAwareness{
		{Kind: "knows", Who: "Bob", Target: "M1.1"},
		{Kind: "knows", Who: "Alice", Target: "M1"},
		{Kind: "knows", Who: "N5", Target: "M1.2"},
		{Kind: "unaware", Who: "Alice"},
	}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var decoded ListedMemory
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Aware) != 4 || decoded.Aware[0].Target != "" {
		t.Fatalf("fixture must lose effect targets in JSON: %+v", decoded.Aware)
	}
	view, visible, _ := r.ProjectMemoryView(decoded)
	want := []ListedAwareness{{Kind: "knows", Who: "Alice"}, {Kind: "knows", Who: "N5"}}
	if !visible || !slices.Equal(view.Aware, want) {
		t.Errorf("projected awareness = %+v (visible=%t), want %+v", view.Aware, visible, want)
	}
}
