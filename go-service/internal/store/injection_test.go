package store

import (
	"encoding/json"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestInjectedTurnProjection(t *testing.T) {
	past := memory.Source{Session: "chat:past", Turn: 15}
	own := memory.Source{Session: "chat:current", Turn: 22}
	parent := memory.Source{Session: "chat:parent", Turn: 7}
	positions := injectedPositions([]memory.ScopedTurn{
		{Source: past, Past: true},
		{Source: own},
		{Source: parent, Inherited: true},
		{Source: own, Past: true},
	})
	for _, tc := range []struct {
		source   memory.Source
		turn, id int
		past     bool
	}{
		{past, 15, 15, true},
		{own, 1, 22, false},
		{parent, 2, 7, false},
		{memory.Source{Session: "chat:unknown", Turn: 40}, 40, 40, false},
	} {
		info := positions[tc.source.Key()]
		turn, id := projectInjectedTurn(info, tc.source.Turn)
		if turn != tc.turn || id != tc.id || info.past != tc.past {
			t.Errorf("%v: got turn=%d id=%d past=%v", tc.source, turn, id, info.past)
		}
	}
	// A recorded branch copy uses the parent's memory, but detail needs
	// the child's logical turn ID, which may differ from the parent's.
	childTurn := detailFixtureTurn(99, "branch copy")
	child := lifecycle.Restore("chat:child", []*lifecycle.Turn{childTurn}, nil)
	child.BranchOf = [2]string{parent.Session, "branch point"}
	encoded, err := json.Marshal(parent)
	if err != nil {
		t.Fatal(err)
	}
	child.RecordCopies(child.BranchOf, map[int]lifecycle.Copy{
		childTurn.ID: {Own: memory.WholeSourceOf(child.Key, childTurn).Key(), Source: string(encoded)},
	})
	branch := memory.Own(child)
	positions = injectedPositions(append([]memory.ScopedTurn{{Source: parent, Past: true}}, branch...))
	for _, source := range []memory.Source{parent, branch[0].OwnSource()} {
		info := positions[source.Key()]
		if turn, id := projectInjectedTurn(info, source.Turn); turn != 1 || id != 99 || info.past {
			t.Fatalf("branch projection: turn=%d id=%d past=%v", turn, id, info.past)
		}
	}
}

func TestStandingJSON(t *testing.T) {
	for _, standing := range []bool{true, false} {
		listed := ListedMemory{ID: "M1", Kind: "fact", Mode: "의무", Standing: standing}
		for _, v := range []any{listed, InjectedMemory{ListedMemory: listed}} {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"standing":true`) != standing || strings.Contains(string(raw), `"standing"`) != standing {
				t.Errorf("%T standing=%v: %s", v, standing, raw)
			}
		}
	}
}

// The memory list and the delivered memories both tell a standing
// obligation from one that ends when it is met.
func TestStandingListedAndInjected(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:Standing", "약속")
	_, it := u2Save(t, db, s, 0, `{"memories":[{"id":"m1","kind":"fact","mode":"의무","standing":true,"status":"active","body":"매일 일지를 쓴다"},{"id":"m2","kind":"fact","mode":"의무","status":"active","body":"편지를 전한다"}]}`)
	want := map[string]bool{}
	ids := []string{}
	for _, m := range it.Memories {
		want[m.ID] = m.Body == "매일 일지를 쓴다"
		ids = append(ids, m.ID)
	}
	if len(ids) != 2 {
		t.Fatalf("saved: %+v", it.Memories)
	}
	scope := memory.Own(s)
	listed, err := db.ChatMemories(s.Key, scope)
	if err != nil || len(listed) != 2 {
		t.Fatalf("listed: %+v %v", listed, err)
	}
	for _, m := range listed {
		if m.Standing != want[m.ID] {
			t.Errorf("listed %s %q: standing=%v", m.ID, m.Body, m.Standing)
		}
	}
	injected, err := db.InjectedMemories(s.Key, ids, scope, nil)
	if err != nil || len(injected) != 2 {
		t.Fatalf("injected: %+v %v", injected, err)
	}
	for _, m := range injected {
		if m.Standing != want[m.ID] {
			t.Errorf("injected %s %q: standing=%v", m.ID, m.Body, m.Standing)
		}
	}
}
