package lifecycle

import "testing"

// 1.10 ConfirmLast: the final active turn is confirmed on request only when
// it is the turn read, not confirmed, not off and has a reply with text; no
// input is made up.
func TestConfirmLastOnlyARepliedTrailingTurn(t *testing.T) {
	s := NewSession("chat:L")
	s.Apply(Snapshot{SessionKey: "chat:L", Source: SourceBeforeRequest, TargetIndex: -1, Rows: []Row{
		{Index: 0, ChatID: "u1", Role: "user", Data: "입력"},
	}})
	turns := s.ActiveTurns()
	if len(turns) != 1 {
		t.Fatalf("fixture: %d turns", len(turns))
	}
	id := turns[0].ID
	s.TakeEvents()
	if s.ConfirmLast(id, "confirm_trailing") || turns[0].Confirmed {
		t.Fatal("an input without a reply was confirmed")
	}
	s.Apply(Snapshot{SessionKey: "chat:L", Source: SourceOutputEvent, TargetIndex: 1, Rows: []Row{
		{Index: 0, ChatID: "u1", Role: "user", Data: "입력"},
		{Index: 1, ChatID: "a1", Role: "char", GenerationID: "g1", Data: "답"},
	}})
	if turns = s.ActiveTurns(); len(turns) != 1 || turns[0].Confirmed {
		t.Fatalf("fixture: the reply alone does not confirm: %+v", turns)
	}
	s.TakeEvents()
	if s.ConfirmLast(id+1, "confirm_trailing") {
		t.Fatal("another turn id was confirmed")
	}
	if !s.ConfirmLast(id, "confirm_trailing") || !turns[0].Confirmed {
		t.Fatal("the replied trailing turn was not confirmed")
	}
	ev := s.TakeEvents()
	if len(ev) != 1 || ev[0].Kind != "turn_confirmed" || ev[0].TurnID != id || ev[0].Detail != "confirm_trailing" {
		t.Fatalf("events: %+v", ev)
	}
	if len(s.ActiveTurns()) != 1 {
		t.Fatal("an input was made up")
	}
	if s.ConfirmLast(id, "confirm_trailing") {
		t.Fatal("confirmed twice")
	}
}
