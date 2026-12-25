package lifecycle

import (
	"fmt"
	"testing"
)

func memberKeys(t *Turn) string {
	var out []string
	for _, m := range t.Members {
		out = append(out, m.Key+":"+string(m.State))
	}
	return fmt.Sprint(out)
}

func responseKeys(t *Turn) string {
	var out []string
	for _, r := range t.Responses {
		out = append(out, r.Key+":"+string(r.State))
	}
	return fmt.Sprint(out)
}

// M-100: [A,C] seen as [A,B,C] is kept in that order, with the ids as they were.
func TestM100InsertedMemberTakesItsPlace(t *testing.T) {
	s := NewSession("chat-1")
	s.Apply(snap(SourceOutputEvent, u("A", "a"), u("C", "c"), c("r", "g", "reply")))
	id := s.ActiveTurns()[0].ID
	s.TakeEvents()
	s.Apply(snap(SourceBeforeRequest, u("A", "a"), u("B", "b"), u("C", "c"), c("r", "g", "reply")))
	tr := mustTurns(t, s, 1)[0]
	if tr.ID != id || memberKeys(tr) != "[c:A:active c:B:active c:C:active]" {
		t.Fatalf("turn %d members %s", tr.ID, memberKeys(tr))
	}
	kinds := map[string]int{}
	for _, e := range s.TakeEvents() {
		kinds[e.Kind]++
	}
	if kinds["member_added"] != 1 || kinds["rows_reordered"] != 1 {
		t.Fatalf("events %v", kinds)
	}
	// the same view again changes nothing
	s.Apply(snap(SourceBeforeRequest, u("A", "a"), u("B", "b"), u("C", "c"), c("r", "g", "reply")))
	if ev := s.TakeEvents(); len(ev) != 0 {
		t.Fatalf("the same snapshot made events: %+v", ev)
	}
}

func TestM100InsertedResponseTakesItsPlace(t *testing.T) {
	s := NewSession("chat-1")
	s.Apply(snap(SourceOutputEvent, u("A", "a"), c("r1", "g1", "one"), c("r3", "g3", "three")))
	s.Apply(snap(SourceLoad, u("A", "a"), c("r1", "g1", "one"), c("r2", "g2", "two"), c("r3", "g3", "three")))
	if got := fmt.Sprint(activeTexts(mustTurns(t, s, 1)[0])); got != "[one two three]" {
		t.Fatalf("replies in order %s", got)
	}
}

// A row that is gone or was cut away keeps its slot; only the rows shown
// trade places.
func TestM100RowsNotShownKeepTheirSlots(t *testing.T) {
	s := NewSession("chat-1")
	s.Apply(snap(SourceOutputEvent, u("P", "p"), c("p", "g0", "before"), u("A", "a"), u("X", "x"), u("C", "c"), c("r", "g", "reply")))
	s.Apply(snap(SourceBeforeRequest, u("P", "p"), c("p", "g0", "before"), u("A", "a"), u("B", "b"), u("C", "c"), c("r", "g", "reply")))
	if got := memberKeys(mustTurns(t, s, 2)[1]); got != "[c:A:active c:X:deleted c:B:active c:C:active]" {
		t.Fatalf("members %s", got)
	}

	// partial cut: the front of the chat ends inside the turn
	cut := NewSession("chat-1")
	cut.Apply(snap(SourceOutputEvent, u("A", "a"), u("C", "c"), c("r", "g", "reply")))
	cut.Apply(snap(SourceLoad, u("C", "c"), c("r", "g", "reply")))
	cut.Apply(snap(SourceLoad, u("B", "b"), u("C", "c"), c("r", "g", "reply")))
	tr := mustTurns(t, cut, 1)[0]
	if got := memberKeys(tr); got != "[c:A:active c:B:active c:C:active]" || !tr.Members[0].Cut || tr.Members[1].Cut {
		t.Fatalf("members after a cut %s, A cut %v", got, tr.Members[0].Cut)
	}
}

// A replaced reply keeps its slot before the newer one.
func TestM100RerollKeepsTheMarkerFirst(t *testing.T) {
	s := NewSession("chat-1")
	s.Apply(snap(SourceOutputEvent, u("A", "a"), c("r1", "g1", "one")))
	s.Apply(snap(SourceBeforeRequest, u("A", "a")))
	s.Apply(snap(SourceOutputEvent, u("A", "a"), c("r2", "g2", "two")))
	if got := responseKeys(mustTurns(t, s, 1)[0]); got != "[c:r1:replaced c:r2:active]" {
		t.Fatalf("replies %s", got)
	}
}

// The lookups follow a key upgrade, a deletion, a return and a restart.
func TestM100LookupsStayConsistent(t *testing.T) {
	s := NewSession("chat-1")
	check := func(what string, s *Session) {
		t.Helper()
		for _, tr := range s.Turns {
			if s.Turn(tr.ID) != tr {
				t.Fatalf("%s: turn %d not found by id", what, tr.ID)
			}
			for _, m := range tr.Members {
				if s.member[m.Key] != m || s.memberTurn[m.Key] != tr {
					t.Fatalf("%s: member %s lost", what, m.Key)
				}
			}
			for _, r := range tr.Responses {
				if s.respRow[r.Key] != r || s.respTurn[r.Key] != tr {
					t.Fatalf("%s: reply %s lost", what, r.Key)
				}
			}
		}
		if n := len(s.member) + len(s.respRow); n != len(s.memberTurn)+len(s.respTurn) {
			t.Fatalf("%s: indexes disagree", what)
		}
		if s.Turn(12345) != nil {
			t.Fatalf("%s: an unknown id was found", what)
		}
	}
	s.Apply(snap(SourceLoad, c("g", "", "greeting"), u("", "one"), c("", "", "r1")))
	check("without ids", s)
	s.Apply(snap(SourceBeforeRequest, c("g", "", "greeting"), u("u1", "one"), c("a1", "", "r1"), u("u2", "two")))
	if len(s.TakeRenames()) != 2 || s.memberTurn["c:u1"] == nil || s.respTurn["c:a1"] == nil {
		t.Fatalf("keys not upgraded: %v", s.memberTurn)
	}
	check("after the key upgrade", s)
	s.Apply(snap(SourceLoad, c("g", "", "greeting"), u("u1", "one")))
	check("after a deletion", s)
	s.Apply(snap(SourceLoad, c("g", "", "greeting"), u("u1", "one"), c("a1", "", "r1"), u("u2", "two")))
	check("after the return", s)
	check("after a restart", Restore(s.Key, s.Turns, s.Progress))
}
