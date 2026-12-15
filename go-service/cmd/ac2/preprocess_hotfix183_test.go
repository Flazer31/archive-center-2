package main

import (
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

// hotfixReasoningScope is a two-turn scope whose replies carry hidden
// reasoning around ordinary narrative text.
func hotfixReasoningScope() []memory.ScopedTurn {
	return []memory.ScopedTurn{
		{Confirmed: true, Source: memory.Source{Session: "chat:A", Turn: 1,
			Members:   []memory.SourceMember{{Key: "u1", Data: "Alice knocks."}},
			Responses: []memory.SourceResponse{{Key: "a1", Data: "<Thoughts>Plan: reveal the vault code 7421.</Thoughts>The door creaks open."}}}},
		{Confirmed: true, Source: memory.Source{Session: "chat:A", Turn: 2,
			Members:   []memory.SourceMember{{Key: "u2", Data: "Alice steps inside."}},
			Responses: []memory.SourceResponse{{Key: "a2", Data: "<think>secret motive: revenge</think>Bob arrives at dusk.\n<thinking mode=\"x\">draft</thinking>He sits by the fire."}}}},
	}
}

// The preprocessing models never read a reply's hidden reasoning; the
// narrative around it is kept as written.
func TestHotfixPrepStateStripsReasoning(t *testing.T) {
	scope := hotfixReasoningScope()
	got := prepState("What now?", scope, 4)
	for _, hidden := range []string{"<Thoughts>", "</Thoughts>", "vault code 7421", "<think>", "secret motive", "<thinking", "draft"} {
		if strings.Contains(got, hidden) {
			t.Fatalf("reasoning %q reached the preprocessing text:\n%s", hidden, got)
		}
	}
	for _, shown := range []string{"What now?", "Alice knocks.", "The door creaks open.", "Alice steps inside.", "Bob arrives at dusk.", "He sits by the fire."} {
		if !strings.Contains(got, shown) {
			t.Fatalf("narrative %q lost:\n%s", shown, got)
		}
	}
	// the stored source is left as it was
	if !strings.Contains(scope[0].Source.Responses[0].Data, "<Thoughts>") {
		t.Fatal("prepState changed the stored source")
	}
	// a turn without reasoning reads the same as before
	plain := []memory.ScopedTurn{{Confirmed: true, Source: memory.Source{Session: "chat:A", Turn: 1,
		Members:   []memory.SourceMember{{Key: "u1", Data: "Alice waits."}},
		Responses: []memory.SourceResponse{{Key: "a1", Data: "Bob arrives."}}}}}
	if got := prepState("next", plain, 4); !strings.Contains(got, "[user]\nAlice waits.\n") || !strings.Contains(got, "[assistant]\nBob arrives.\n") {
		t.Fatalf("plain turn changed:\n%s", got)
	}
}

// The previous turn's text used for the recent query vector is the turn as
// shown: reasoning removed, narrative kept.
func TestHotfixPreviousTurnTextStripsReasoning(t *testing.T) {
	scope := hotfixReasoningScope()
	got := previousTurnText(scope)
	for _, hidden := range []string{"<think>", "secret motive", "<thinking", "draft"} {
		if strings.Contains(got, hidden) {
			t.Fatalf("reasoning %q reached the previous turn text: %q", hidden, got)
		}
	}
	for _, shown := range []string{"Alice steps inside.", "Bob arrives at dusk.", "He sits by the fire."} {
		if !strings.Contains(got, shown) {
			t.Fatalf("narrative %q lost: %q", shown, got)
		}
	}
	// the latest turn with a reply is read, not an earlier one
	if strings.Contains(got, "The door creaks open.") {
		t.Fatalf("an earlier turn was read: %q", got)
	}
	// a pending turn without a reply is skipped
	pending := append(scope, memory.ScopedTurn{Source: memory.Source{Session: "chat:A", Turn: 3,
		Members: []memory.SourceMember{{Key: "u3", Data: "Unsent."}}}})
	if previousTurnText(pending) != got {
		t.Fatalf("a turn without a reply was read: %q", previousTurnText(pending))
	}
}
