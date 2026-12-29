package generate

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"
)

func measuredPromptRunes(b PromptBudgetBreakdown) int {
	return b.BaseInstructionRunes + b.UserCustomPromptRunes + b.BodyRulesRunes +
		b.StructureRulesRunes + b.ReminderRunes + b.CurrentBodyRunes + b.PriorContextRunes +
		b.KnownUsedRunes + b.FormatOverheadRunes
}

func TestCriticPromptBudgetCustomAndUnlimited(t *testing.T) {
	const custom = "사용자 지시 🚲"
	src := memory.Source{Session: "chat:budget", Turn: 1,
		Members:   []memory.SourceMember{{Key: "u", Data: "열쇠"}},
		Responses: []memory.SourceResponse{{Key: "a", Data: "The key is here.", Seq: 1}}}
	st := &bodyPromptStore{langStore: langStore{t: t, critic: custom}, on: body.Toggles{Cycle: true}}
	p := &langModel{}
	rep, err := turn(context.Background(), st, p, "fake", nil, 0, src, nil, nil, 0)
	if err != nil || len(rep.PromptBudgets) != 1 || len(p.prompts) != 1 {
		t.Fatalf("prompt budgets %v, calls %d, err %v", rep.PromptBudgets, len(p.prompts), err)
	}
	b := rep.PromptBudgets[0]
	want := custom + "\n" + memory.BodyRules
	structure := 0
	if Structure {
		want += "\n" + memory.CustomPromptStructureRules
		structure = utf8.RuneCountInString(memory.CustomPromptStructureRules)
	}
	exact := memory.PromptWithReminder(src, "", want, memory.TurnText(src), memory.BodyReminder)
	if p.prompts[0] != exact || measuredPromptRunes(b) != utf8.RuneCountInString(exact) ||
		b.TotalLimitChars != 0 || b.BaseInstructionRunes != 0 || !b.UserPromptCustomized ||
		b.UserCustomPromptRunes != utf8.RuneCountInString(custom) || b.KnownBudgetRunes != 0 ||
		b.KnownUsedRunes != 0 || b.PriorContextRunes != 0 || b.OversizedSingleMemoryKept ||
		b.CurrentBodyRunes != 2+len("The key is here.") || b.BodyRulesRunes != utf8.RuneCountInString(memory.BodyRules) ||
		b.StructureRulesRunes != structure || b.ReminderRunes != utf8.RuneCountInString(memory.BodyReminder) {
		t.Fatalf("custom prompt budget %+v", b)
	}
}

func TestCriticPromptBudgetOversizedKnownAndMultipart(t *testing.T) {
	st := &langStore{known: memory.Known{
		Names:     []memory.KnownName{{ID: "N1", Name: "Lena"}, {ID: "N2", Name: "Tess"}},
		Memories:  []memory.KnownMemory{{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: strings.Repeat("한", store.DefaultKnownChars)}}},
		Awareness: []memory.KnownAwareness{{Target: "M1", Kind: "hide_from", Knows: memory.Knows{Who: "N2"}}},
	}}
	p, rep := langTurn(t, st, "Lena waits.", langEnReply, store.DefaultKnownChars)
	if len(rep.PromptBudgets) != 1 {
		t.Fatalf("budgets: %+v", rep.PromptBudgets)
	}
	b := rep.PromptBudgets[0]
	if b.TotalLimitChars != 50000 || b.UserPromptCustomized ||
		b.BaseInstructionRunes != utf8.RuneCountInString(memory.Instructions) ||
		!b.OversizedSingleMemoryKept || b.KnownUsedRunes <= b.KnownBudgetRunes ||
		measuredPromptRunes(b) != utf8.RuneCountInString(p.prompts[0]) {
		t.Fatalf("oversized known budget: %+v", b)
	}
	p, rep = langTurn(t, &langStore{}, "Lena waits.", strings.Repeat("Lena listens to the wind. ", 3000), 0)
	if len(p.prompts) < 2 || len(rep.PromptBudgets) != len(p.prompts) {
		t.Fatalf("part counts: %d budgets, %d prompts", len(rep.PromptBudgets), len(p.prompts))
	}
	for i, b := range rep.PromptBudgets {
		if (b.PriorContextRunes > 0) != (i > 0) || measuredPromptRunes(b) != utf8.RuneCountInString(p.prompts[i]) {
			t.Fatalf("part %d: %+v", i+1, b)
		}
	}
}
