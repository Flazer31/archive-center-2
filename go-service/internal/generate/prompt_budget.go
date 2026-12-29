package generate

import (
	"strings"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

// PromptBudgetBreakdown measures one assembled critic request in Unicode
// runes. Prior context counts only earlier parts actually in the prompt.
type PromptBudgetBreakdown struct {
	PromptProfile             string `json:"prompt_profile"`
	StaticPrefixRunes         int    `json:"static_prefix_runes"`
	TotalLimitChars           int    `json:"total_limit_chars"`
	BaseInstructionRunes      int    `json:"base_instruction_runes"`
	UserCustomPromptRunes     int    `json:"user_custom_prompt_runes"`
	UserPromptCustomized      bool   `json:"user_prompt_customized"`
	BodyRulesRunes            int    `json:"body_rules_runes"`
	StructureRulesRunes       int    `json:"structure_rules_runes"`
	ReminderRunes             int    `json:"reminder_runes"`
	CurrentBodyRunes          int    `json:"current_body_runes"`
	PriorContextRunes         int    `json:"prior_context_runes"`
	KnownBudgetRunes          int    `json:"known_budget_runes"`
	KnownUsedRunes            int    `json:"known_used_runes"`
	KnownOverflowRunes        int    `json:"known_overflow_runes"`
	CheckPairCount            int    `json:"check_pair_count"`
	CheckPairRunes            int    `json:"check_pair_runes"`
	FormatOverheadRunes       int    `json:"format_overhead_runes"`
	OversizedSingleMemoryKept bool   `json:"oversized_single_memory_kept"`
}

func (a PromptAssembler) budgetBreakdown(prompt, shown, reminder string, budget, current, prior int, sel memory.Selection) PromptBudgetBreakdown {
	b := a.budget
	b.ReminderRunes = utf8.RuneCountInString(reminder)
	b.CurrentBodyRunes, b.PriorContextRunes = current, prior
	b.KnownBudgetRunes = budget
	if strings.TrimSpace(shown) != "" {
		b.KnownUsedRunes = utf8.RuneCountInString(shown)
	}
	b.CheckPairCount = len(sel.CheckPairs)
	b.CheckPairRunes = memory.CheckPairRunes(sel.CheckPairs)
	b.FormatOverheadRunes = utf8.RuneCountInString(prompt) - b.BaseInstructionRunes - b.UserCustomPromptRunes -
		b.BodyRulesRunes - b.StructureRulesRunes - b.ReminderRunes - current - prior - b.KnownUsedRunes
	if budget > 0 {
		b.KnownOverflowRunes = max(b.KnownUsedRunes-budget, 0)
	}
	if b.KnownOverflowRunes > 0 && len(sel.Memories) == 1 {
		alone := memory.Selection{Memories: sel.Memories, Standing: sel.Standing}
		b.OversizedSingleMemoryKept = utf8.RuneCountInString(memory.RenderKnown(alone, nil)) > budget
	}
	return b
}

func sourceBodyRunes(src memory.Source, includeReply bool) int {
	n := 0
	for _, m := range src.Members {
		n += utf8.RuneCountInString(m.Data)
	}
	if includeReply {
		for _, r := range src.Responses {
			n += utf8.RuneCountInString(r.Data)
		}
	}
	return n
}
