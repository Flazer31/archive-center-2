package lifecycle

import "testing"

func TestFrontCutReenabledReplyRestoresTurn(t *testing.T) {
	s := NewSession("chat-1")
	user, reply := u("u1", "question"), c("a1", "g1", "answer")
	user.Disabled, reply.Disabled = "true", "true"
	next := u("u2", "next question")
	s.Apply(snap(SourceOutputEvent, user, reply, next))
	turn := mustTurns(t, s, 2)[0]
	if !turn.Off {
		t.Fatal("both disabled rows should turn the turn off")
	}
	s.Apply(snap(SourceLoad, reply, next))
	if got := mustTurns(t, s, 2)[0]; got.ID != turn.ID || !got.Off {
		t.Fatalf("front cut should retain the off turn: %+v", got)
	}
	s.TakeEvents()
	reply.Disabled = ""
	s.Apply(snap(SourceLoad, reply, next))
	got := mustTurns(t, s, 2)[0]
	if got.ID != turn.ID || got.Off || got.Responses[0].Off || !got.Members[0].Off {
		t.Fatalf("reenabled reply should restore the turn: %+v", got)
	}
	ev := s.TakeEvents()
	if countEvents(ev, "turn_off") != 1 || countEvents(ev, "reply_off") != 1 {
		t.Fatalf("events on reply enable: %+v", ev)
	}
	reply.Disabled = "true"
	s.Apply(snap(SourceLoad, reply, next))
	if got := mustTurns(t, s, 2)[0]; got.ID != turn.ID || !got.Off || !got.Members[0].Off {
		t.Fatalf("disabling the surviving reply should restore the off turn: %+v", got)
	}
}

func countEvents(evs []Event, kind string) int {
	n := 0
	for _, e := range evs {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// 1.10: a user row disabled in the host is off by itself (Member.Off). The
// turn is off only while no active reply is on: a reply arriving enabled
// brings the turn on, disabling the reply takes it out again, enabling the
// reply brings it back. Events are emitted on changes only.
func TestDisabledUserRowFollowsEnabledReply(t *testing.T) {
	dis := func(r Row) Row { r.Disabled = "true"; return r }
	s := NewSession("chat-1")
	s.Apply(snap(SourceBeforeRequest, dis(u("u1", "(OOC) 질문"))))
	tr := mustTurns(t, s, 1)[0]
	if !tr.Off || !tr.Members[0].Off {
		t.Fatalf("disabled user row without a reply: turn must be off: %+v", tr)
	}
	s.TakeEvents()

	s.Apply(snap(SourceOutputEvent, dis(u("u1", "(OOC) 질문")), c("a1", "g1", "답")))
	tr = mustTurns(t, s, 1)[0]
	if tr.Off || !tr.Members[0].Off || tr.Responses[0].Off {
		t.Fatalf("enabled reply arrived: turn on, user row off: %+v", tr)
	}
	ev := s.TakeEvents()
	if countEvents(ev, "turn_off") != 1 || countEvents(ev, "member_off") != 0 || countEvents(ev, "reply_off") != 0 {
		t.Fatalf("events on reply arrival: %+v", ev)
	}

	s.Apply(snap(SourceLoad, dis(u("u1", "(OOC) 질문")), dis(c("a1", "g1", "답"))))
	tr = mustTurns(t, s, 1)[0]
	if !tr.Off || !tr.Responses[0].Off {
		t.Fatalf("reply disabled too: turn off: %+v", tr)
	}
	ev = s.TakeEvents()
	if countEvents(ev, "turn_off") != 1 || countEvents(ev, "reply_off") != 1 || countEvents(ev, "member_off") != 0 {
		t.Fatalf("events on reply disable: %+v", ev)
	}

	// the same snapshot again changes nothing
	s.Apply(snap(SourceLoad, dis(u("u1", "(OOC) 질문")), dis(c("a1", "g1", "답"))))
	if ev = s.TakeEvents(); countEvents(ev, "turn_off")+countEvents(ev, "reply_off")+countEvents(ev, "member_off") != 0 {
		t.Fatalf("no change must emit nothing: %+v", ev)
	}

	s.Apply(snap(SourceLoad, dis(u("u1", "(OOC) 질문")), c("a1", "g1", "답")))
	tr = mustTurns(t, s, 1)[0]
	if tr.Off || tr.Responses[0].Off || !tr.Members[0].Off {
		t.Fatalf("reply enabled again: turn on: %+v", tr)
	}
	s.TakeEvents()

	s.Apply(snap(SourceLoad, u("u1", "(OOC) 질문"), c("a1", "g1", "답")))
	tr = mustTurns(t, s, 1)[0]
	if tr.Off || tr.Members[0].Off {
		t.Fatalf("user row enabled again: %+v", tr)
	}
	if ev = s.TakeEvents(); countEvents(ev, "member_off") != 1 || countEvents(ev, "turn_off") != 0 {
		t.Fatalf("events on user row enable: %+v", ev)
	}
}

// A row the snapshot does not show by key keeps its mark; allBefore marks
// nothing off.
func TestMemberOffUnseenAndAllBefore(t *testing.T) {
	dis := func(r Row) Row { r.Disabled = "true"; return r }
	s := NewSession("chat-1")
	s.Apply(snap(SourceLoad, dis(u("u1", "one")), c("a1", "g1", "r1"), u("u2", "two"), c("a2", "g2", "r2")))
	got := mustTurns(t, s, 2)
	if got[0].Off || !got[0].Members[0].Off || got[1].Members[0].Off {
		t.Fatalf("marks: %+v %+v", got[0], got[1])
	}
	ab := u("u2", "two")
	ab.Disabled = "allBefore"
	s.Apply(snap(SourceLoad, dis(u("u1", "one")), c("a1", "g1", "r1"), ab, c("a2", "g2", "r2")))
	got = mustTurns(t, s, 2)
	if got[1].Members[0].Off || got[1].Off {
		t.Fatalf("allBefore must not turn the row off: %+v", got[1])
	}
}
