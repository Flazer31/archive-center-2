package main

import (
	"testing"

	"archivecenter2/goservice/internal/store"
)

func TestFeatureBudgetSummaryUsesConfiguredLanes(t *testing.T) {
	guide := store.NarrativeSettings{Level: store.GuideMid, Chars: 60}
	last := budgetDelivery([]byte(`{"none":false,"chars":22,"secret_chars":6,"body_chars":4,"narrative":{"chars":18},"preprocess":{"ran":"jev"}}`))
	out := featureBudgetSummary(500, 200, 75, 25, true, guide, store.PreprocessJev, last)
	if out.TotalConfiguredInjectionChars != 860 || len(out.Features) != 5 {
		t.Fatalf("summary %+v", out)
	}
	for i, want := range []int{22, 6, 4, 18, 28} {
		f := out.Features[i]
		if !f.Active || f.Priority != i+1 || f.LastUsedChars == nil || *f.LastUsedChars != want {
			t.Errorf("feature %d: %+v, want usage %d", i, f, want)
		}
	}
	if f := out.Features[4]; !f.SharedCeiling || f.ConfiguredChars != 700 {
		t.Fatalf("preprocess output ceiling: %+v", f)
	}
	off := featureBudgetSummary(500, 0, 75, 25, false, store.NarrativeSettings{Chars: 60}, store.PreprocessOff, budgetDelivery([]byte(`{"none":true}`)))
	if off.TotalConfiguredInjectionChars != 500 || off.Features[2].Active || off.Features[3].Active || off.Features[0].LastUsedChars != nil {
		t.Fatalf("off summary %+v", off)
	}
}

func TestFeatureBudgetSummaryPreprocessFallbackUsage(t *testing.T) {
	for _, tc := range []struct {
		ran, fallback string
		wantUsage     bool
	}{
		{store.PreprocessAI, "decision_failed", true},
		{store.PreprocessJev, "ai_failed", true},
		{"go", "fresh_delivery_failed", false},
		{"go", "", false},
		{"", "", false},
	} {
		t.Run(tc.ran+"/"+tc.fallback, func(t *testing.T) {
			last := &injection{Chars: 22, SecretChars: 6, Preprocess: &store.PreprocessRecord{Ran: tc.ran, Fallback: tc.fallback}}
			got := featureBudgetSummary(500, 200, 0, 0, false, store.NarrativeSettings{}, store.PreprocessAIJev, last).Features[4].LastUsedChars
			if (got != nil) != tc.wantUsage || got != nil && *got != 28 {
				t.Fatalf("preprocess usage = %v", got)
			}
		})
	}
}
