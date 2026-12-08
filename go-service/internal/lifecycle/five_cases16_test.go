package lifecycle

import "testing"

func TestFiveLifecycleCases16(t *testing.T) {
	for _, name := range []string{"resend", "same-row reroll", "delete and same-row edit regen", "same-text new row", "new turn"} {
		t.Run(name, func(t *testing.T) {
			s := NewSession("chat-1")
			first := []Row{u("u1", "again"), c("a1", "g1", "one")}
			s.Apply(snap(SourceOutputEvent, first...))
			id, seq := s.ActiveTurns()[0].ID, s.ActiveTurns()[0].Responses[0].Revisions[0].Seq
			switch name {
			case "resend":
				s.Apply(snap(SourceOutputEvent, first...))
			case "same-row reroll":
				s.Apply(snap(SourceOutputEvent, u("u1", "again"), c("a1", "g2", "two")))
			case "delete and same-row edit regen":
				s.Apply(snap(SourceBeforeRequest, u("u1", "again")))
				s.Apply(snap(SourceOutputEvent, u("u1", "edited"), c("a1", "g2", "two")))
			case "same-text new row":
				s.Apply(snap(SourceOutputEvent, append(first, u("u2", "again"), c("a2", "g2", "two"))...))
			case "new turn":
				s.Apply(snap(SourceOutputEvent, append(first, u("u2", "next"), c("a2", "g2", "two"))...))
			}
			turns := s.ActiveTurns()
			want := 1
			if name == "same-text new row" || name == "new turn" {
				want = 2
			}
			if len(turns) != want || turns[0].ID != id {
				t.Fatalf("logical identity changed: %+v", turns)
			}
			rev := turns[0].Responses[0].Revisions[0]
			if name == "resend" && rev.Seq != seq {
				t.Fatal("resent observation added revision")
			}
			if (name == "same-row reroll" || name == "delete and same-row edit regen") && (rev.Seq <= seq || rev.GenerationID != "g2" || rev.Data != "two") {
				t.Fatalf("new revision missing: %+v", rev)
			}
		})
	}
}
