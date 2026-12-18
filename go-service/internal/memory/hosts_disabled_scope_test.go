package memory

import (
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
)

// Turned-off turns keep their place for matching a branch's copies and
// are dropped from the read scope only after.

func offPair(prefix, body string) []lifecycle.Row {
	return []lifecycle.Row{{ChatID: prefix + "u", Role: "user", Data: "input " + body}, {ChatID: prefix + "a", Role: "char", Data: "reply " + body}}
}

func offApply(s *lifecycle.Session, src lifecycle.Source, rows ...lifecycle.Row) {
	for i := range rows {
		rows[i].Index = i
	}
	s.Apply(lifecycle.Snapshot{SessionKey: s.Key, Source: src, TargetIndex: -1, Rows: rows})
}

func scopeWith(t *testing.T, c *lifecycle.Session, parents ...*lifecycle.Session) []ScopedTurn {
	t.Helper()
	// the pipeline records a branch's copies at the observation
	if c.BranchOf[0] != "" && c.CopiesOf != c.BranchOf {
		_, err := RecordCopies(c, loaderOf(append(parents, c)...))
		if err != nil {
			t.Fatal(err)
		}
	}
	return ScopeOf(c)
}

func marker(parent, point string) lifecycle.Row {
	return lifecycle.Row{ChatID: "mk", Role: "char", IsComment: true, Disabled: "true", Data: "{{specialcomment::branchedfrom::" + parent + "::name::" + point + "::}}"}
}

// The branch turns its first copy off (new ids): the other copies still
// read the parent's memory.
func TestOffCopyKeepsTheOtherCopiesInherited(t *testing.T) {
	p := lifecycle.NewSession("chat:P")
	offApply(p, lifecycle.SourceLoad, append(append(offPair("p1", "one"), offPair("p2", "two")...), offPair("p3", "three")...)...)
	c := lifecycle.NewSession("chat:C")
	rows := append(append(offPair("c1", "one"), offPair("c2", "two")...), offPair("c3", "three")...)
	// 1.10: the turn is off only with its reply disabled too
	rows[0].Disabled, rows[1].Disabled = "true", "true"
	offApply(c, lifecycle.SourceLoad, append(rows, marker("P", "p3a"))...)
	got := scopeWith(t, c, p)
	if len(got) != 2 || !got[0].Inherited || !got[1].Inherited || got[0].Source.Turn != p.Turns[1].ID || got[1].Source.Turn != p.Turns[2].ID {
		t.Fatalf("scope %+v", got)
	}

	// only the copy's user row disabled (its reply enabled): the copy stays
	// in the scope as the branch's own reply-only turn, never the parent's
	// whole memory; the other copies still read the parent's
	c = lifecycle.NewSession("chat:C")
	rows = append(append(offPair("c1", "one"), offPair("c2", "two")...), offPair("c3", "three")...)
	rows[0].Disabled = "true"
	offApply(c, lifecycle.SourceLoad, append(rows, marker("P", "p3a"))...)
	got = scopeWith(t, c, p)
	if len(got) != 3 || got[0].Inherited || len(got[0].Source.Members) != 0 || len(got[0].Source.Responses) != 1 || !got[0].Source.Readable() ||
		!got[1].Inherited || !got[2].Inherited || got[1].Source.Turn != p.Turns[1].ID || got[2].Source.Turn != p.Turns[2].ID {
		t.Fatalf("reply-only copy scope %+v", got)
	}
}

// The parent and the branch turn the branch point's turn off: the turns
// before it are still the branch's past.
func TestOffBranchPointKeepsTheEarlierPast(t *testing.T) {
	p := lifecycle.NewSession("chat:P")
	pr := append(offPair("p1", "one"), offPair("p2", "two")...)
	// 1.10: the turn is off only with its reply disabled too
	pr[2].Disabled, pr[3].Disabled = "true", "true"
	offApply(p, lifecycle.SourceLoad, pr...)
	c := lifecycle.NewSession("chat:C")
	cr := append(offPair("p1", "one"), offPair("p2", "two")...)
	cr[2].Disabled, cr[3].Disabled = "true", "true"
	offApply(c, lifecycle.SourceLoad, append(cr, marker("P", "p2a"))...)
	got := scopeWith(t, c, p)
	if len(got) != 1 || !got[0].Inherited || got[0].Source.Turn != p.Turns[0].ID {
		t.Fatalf("scope %+v", got)
	}
}

// 1.10: the parent and the branch disable only the branch point turn's user
// row (its reply enabled): the turn stays on as the branch's own reply-only
// turn (a whole copy with a user row off is not reused), and the turns
// before it are still the branch's past.
func TestOffUserRowAtBranchPointStaysOwnReplyOnly(t *testing.T) {
	p := lifecycle.NewSession("chat:P")
	pr := append(offPair("p1", "one"), offPair("p2", "two")...)
	pr[2].Disabled = "true"
	offApply(p, lifecycle.SourceLoad, pr...)
	c := lifecycle.NewSession("chat:C")
	cr := append(offPair("p1", "one"), offPair("p2", "two")...)
	cr[2].Disabled = "true"
	offApply(c, lifecycle.SourceLoad, append(cr, marker("P", "p2a"))...)
	got := scopeWith(t, c, p)
	if len(got) != 2 || !got[0].Inherited || got[0].Source.Turn != p.Turns[0].ID ||
		got[1].Inherited || got[1].Off || len(got[1].Source.Members) != 0 || len(got[1].Source.Responses) != 1 || got[1].Source.Responses[0].Data != "reply two" {
		t.Fatalf("scope %+v", got)
	}
}

// Parent enabled / child user row disabled, and the reverse: the child's
// own marks decide. A child with its user row off never reuses the whole
// copy (its own reply-only turn); a child with the row on reads its input,
// as the recorded whole copy (the parent's off mark is the parent's own).
func TestMemberOffParentChildEitherWay(t *testing.T) {
	for _, tc := range []struct {
		name                string
		parentOff, childOff bool
		wantInherited       bool
	}{
		{"parent on child off", false, true, false},
		{"parent off child on", true, false, true},
		{"both on", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := lifecycle.NewSession("chat:P")
			pr := append(offPair("p1", "one"), offPair("p2", "two")...)
			if tc.parentOff {
				pr[0].Disabled = "true"
			}
			offApply(p, lifecycle.SourceLoad, pr...)
			c := lifecycle.NewSession("chat:C")
			cr := append(offPair("p1", "one"), offPair("p2", "two")...)
			if tc.childOff {
				cr[0].Disabled = "true"
			}
			offApply(c, lifecycle.SourceLoad, append(cr, marker("P", "p2a"))...)
			got := scopeWith(t, c, p)
			if len(got) != 2 || got[0].Off || got[0].Inherited != tc.wantInherited {
				t.Fatalf("scope %+v", got)
			}
			wantMembers := 1
			if tc.childOff {
				wantMembers = 0
			}
			if len(got[0].Source.Members) != wantMembers {
				t.Fatalf("own source members %d, want %d: %+v", len(got[0].Source.Members), wantMembers, got[0].Source)
			}
			// the later turn is copied unchanged either way
			if !got[1].Inherited {
				t.Fatalf("later copy must stay inherited: %+v", got[1])
			}
		})
	}
}

// A reply without chatId seen unreadable and disabled stands for the known
// reply: that reply is off, and the turn has nothing left to read.
func TestUnreadableKeylessDisabledReplyIsOff(t *testing.T) {
	s := lifecycle.NewSession("chat:A")
	offApply(s, lifecycle.SourceOutputEvent, lifecycle.Row{ChatID: "u", Role: "user", Data: "input"}, lifecycle.Row{Role: "char", Data: "original"})
	offApply(s, lifecycle.SourceLoad, lifecycle.Row{ChatID: "u", Role: "user", Data: "input"}, lifecycle.Row{Role: "char", Unreadable: true, Disabled: "true"})
	tr := s.ActiveTurns()[0]
	got := scopeWith(t, s)
	if tr.Off || !tr.Responses[0].Off || len(got) != 1 || len(got[0].Source.Responses) != 0 || got[0].Source.Readable() {
		t.Fatalf("turn off %v reply off %v scope %+v", tr.Off, tr.Responses[0].Off, got)
	}
}

// A disabled user row with its reply disabled too (a one-turn OOC) takes the
// whole turn out; a disabled reply alone takes only that reply out, and the
// turn's other replies are read. Since 1.10 a disabled user row with an
// enabled reply takes only the user row out: the reply is read alone.
func TestDisabledUserRowOrReplyOnly(t *testing.T) {
	s := lifecycle.NewSession("chat:A")
	offApply(s, lifecycle.SourceLoad,
		lifecycle.Row{ChatID: "u1", Role: "user", Data: "그룹 질문"}, lifecycle.Row{ChatID: "a1", Role: "char", Data: "첫 캐릭터 답"}, lifecycle.Row{ChatID: "b1", Role: "char", Data: "끈 답", Disabled: "true"},
		lifecycle.Row{ChatID: "u2", Role: "user", Data: "(OOC)", Disabled: "true"}, lifecycle.Row{ChatID: "a2", Role: "char", Data: "OOC 답", Disabled: "true"})
	got := scopeWith(t, s)
	if len(got) != 1 || len(got[0].Source.Responses) != 1 || got[0].Source.Responses[0].Data != "첫 캐릭터 답" {
		t.Fatalf("scope %+v", got)
	}
	// the OOC reply enabled, its user row still disabled: a reply-only turn
	offApply(s, lifecycle.SourceLoad,
		lifecycle.Row{ChatID: "u1", Role: "user", Data: "그룹 질문"}, lifecycle.Row{ChatID: "a1", Role: "char", Data: "첫 캐릭터 답"}, lifecycle.Row{ChatID: "b1", Role: "char", Data: "끈 답", Disabled: "true"},
		lifecycle.Row{ChatID: "u2", Role: "user", Data: "(OOC)", Disabled: "true"}, lifecycle.Row{ChatID: "a2", Role: "char", Data: "OOC 답"})
	got = scopeWith(t, s)
	if len(got) != 2 || len(got[1].Source.Members) != 0 || len(got[1].Source.Responses) != 1 || got[1].Source.Responses[0].Data != "OOC 답" || !got[1].Source.Readable() {
		t.Fatalf("reply-only scope %+v", got)
	}
	// turning the reply on again reads it again
	offApply(s, lifecycle.SourceLoad,
		lifecycle.Row{ChatID: "u1", Role: "user", Data: "그룹 질문"}, lifecycle.Row{ChatID: "a1", Role: "char", Data: "첫 캐릭터 답"}, lifecycle.Row{ChatID: "b1", Role: "char", Data: "끈 답"},
		lifecycle.Row{ChatID: "u2", Role: "user", Data: "(OOC)", Disabled: "true"}, lifecycle.Row{ChatID: "a2", Role: "char", Data: "OOC 답", Disabled: "true"})
	if got := scopeWith(t, s); len(got) != 1 || len(got[0].Source.Responses) != 2 {
		t.Fatalf("on again %+v", got)
	}
}
