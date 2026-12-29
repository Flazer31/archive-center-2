package main

import (
	"time"

	"archivecenter2/goservice/internal/store"
)

// BudgetSummary describes configured ceilings and the last recorded usage.
// Preprocessed memory uses the general and secret lanes, so its output
// ceiling is displayed but only counted under those lanes in the total.
type BudgetSummary struct {
	Features                      []FeatureBudgetEntry `json:"features"`
	TotalConfiguredInjectionChars int                  `json:"total_configured_injection_chars"`
	UsageChat                     string               `json:"usage_chat,omitempty"`
	UsageAt                       *time.Time           `json:"usage_at,omitempty"`
}

type FeatureBudgetEntry struct {
	Feature           string         `json:"feature"`
	ConfiguredChars   int            `json:"configured_chars"`
	ComponentCeilings map[string]int `json:"component_ceilings,omitempty"`
	Active            bool           `json:"active"`
	Priority          int            `json:"priority"`
	LastUsedChars     *int           `json:"last_used_chars"`
	SharedCeiling     bool           `json:"shared_ceiling,omitempty"`
}

func featureBudgetSummary(general, secret, body, tendency int, bodyOn bool, guide store.NarrativeSettings, prepMode string, last *injection) BudgetSummary {
	out := BudgetSummary{Features: []FeatureBudgetEntry{
		{Feature: "general_memory", ConfiguredChars: general, Active: general > 0, Priority: 1},
		{Feature: "secret_memory", ConfiguredChars: secret, Active: secret > 0, Priority: 2},
		{Feature: "body_tracking", ConfiguredChars: body + tendency, ComponentCeilings: map[string]int{"body": body, "tendency": tendency}, Active: bodyOn && body+tendency > 0, Priority: 3},
		{Feature: "narrative_guide", ConfiguredChars: guide.Chars, Active: guide.Level != store.GuideOff && guide.Chars > 0, Priority: 4},
		{Feature: "preprocess_output", ConfiguredChars: general + secret, Active: prepMode != store.PreprocessOff, Priority: 5, SharedCeiling: true},
	}}
	for _, feature := range out.Features {
		if feature.Active && !feature.SharedCeiling {
			out.TotalConfiguredInjectionChars += feature.ConfiguredChars
		}
	}
	if last != nil {
		out.UsageChat = last.Chat
		if !last.At.IsZero() {
			out.UsageAt = &last.At
		}
		out.Features[0].LastUsedChars = &last.Chars
		out.Features[1].LastUsedChars = &last.SecretChars
		out.Features[2].LastUsedChars = &last.BodyChars
		if last.Narrative != nil {
			out.Features[3].LastUsedChars = &last.Narrative.Chars
		}
		if last.Preprocess != nil {
			switch last.Preprocess.Ran {
			case store.PreprocessAI, store.PreprocessJev, store.PreprocessAIJev:
				// Candidate reading is recorded on Preprocess. Usage here is
				// the final general and secret memory sent by delivery.
				used := last.Chars + last.SecretChars
				out.Features[4].LastUsedChars = &used
			}
		}
	}
	return out
}

func (st *status) featureBudgetSummary(general, secret, bodyChars, tendency int, guide store.NarrativeSettings, last *injection) (BudgetSummary, error) {
	tracking, err := st.db.BodyTracking()
	if err != nil {
		return BudgetSummary{}, err
	}
	prep, err := st.db.PreprocessSettings(st.mods.box)
	if err != nil {
		return BudgetSummary{}, err
	}
	return featureBudgetSummary(general, secret, bodyChars, tendency, tracking.Any(), guide, prep.Mode, last), nil
}

func (st *status) lastBudgetDelivery(chat string) *injection {
	st.mu.Lock()
	defer st.mu.Unlock()
	if chat != "" {
		return st.last[chat]
	}
	var latest *injection
	for _, in := range st.last {
		if latest == nil || in.At.After(latest.At) || in.At.Equal(latest.At) && in.Chat < latest.Chat {
			latest = in
		}
	}
	return latest
}
