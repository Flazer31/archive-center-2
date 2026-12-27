package main

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func costPtr[T any](v T) *T { return &v }

// sameCount compares two counts; nil = not told, which is no 0.
func sameCount(got, want *int) bool {
	return (got == nil) == (want == nil) && (got == nil || *got == *want)
}

// wantMoney checks an amount worked out by hand; nil = none is told.
func wantMoney(t *testing.T, name string, got, want *float64) {
	t.Helper()
	if (got == nil) != (want == nil) || got != nil && math.Abs(*got-*want) > 1e-9 {
		show := func(v *float64) any {
			if v == nil {
				return nil
			}
			return *v
		}
		t.Errorf("%s = %v, want %v", name, show(got), show(want))
	}
}

func TestEstimateCacheCost(t *testing.T) {
	claude := func(write int, ttl, model string) memory.MeasuredCacheUsage {
		return memory.MeasuredCacheUsage{InputTokens: costPtr(1000), CachedInputTokens: costPtr(8000), CacheWriteTokens: &write, CacheWriteTTL: ttl,
			OutputTokens: costPtr(500), ResponseModel: model, UsageFormat: "anthropic"}
	}
	gemini := memory.MeasuredCacheUsage{InputTokens: costPtr(10000), CachedInputTokens: costPtr(2000), ResponseModel: "gemini-4-pro", UsageFormat: "gemini"}
	before, after := time.Date(2027, 1, 11, 23, 0, 0, 0, time.UTC), time.Date(2027, 1, 12, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                  string
		usage                 memory.MeasuredCacheUsage
		now                   time.Time
		in, out               float64
		source                string
		total                 int
		hit, actual, uncached *float64
		upper, noOutput       bool
	}{
		// 1000 + 8000*0.05 + 1000*1.25 = 2650 at $2, 500 at $10
		{"claude 5m", claude(1000, "5m", "claude-sonnet-5-6"), before, 0, 0, costEstimated, 10000, costPtr(80.0), costPtr(0.0103), costPtr(0.025), false, false},
		{"claude 1h", claude(1000, "1h", "claude-sonnet-5-6"), before, 0, 0, costEstimated, 10000, costPtr(80.0), costPtr(0.0118), costPtr(0.025), false, false},
		{"claude mixed", claude(1000, "mixed", "claude-sonnet-5-6"), before, 0, 0, costEstimated, 10000, costPtr(80.0), costPtr(0.0118), costPtr(0.025), true, false},
		{"a dated name", claude(1000, "5m", "claude-sonnet-5-6-20260901"), before, 0, 0, costEstimated, 10000, costPtr(80.0), costPtr(0.0103), costPtr(0.025), false, false},
		{"another service's name", claude(1000, "5m", "anthropic/claude-sonnet-5-6"), before, 0, 0, costUnpriced, 10000, costPtr(80.0), nil, nil, false, false},
		{"a look-alike", claude(1000, "5m", "my-claude-sonnet-5-6"), before, 0, 0, costUnpriced, 10000, costPtr(80.0), nil, nil, false, false},
		{"the provider's own amount", memory.MeasuredCacheUsage{InputTokens: costPtr(1000), CachedInputTokens: costPtr(800), OutputTokens: costPtr(100), ReportedCostUSD: costPtr(0.0123), UsageFormat: "openai"},
			before, 0, 0, costReported, 1000, costPtr(80.0), costPtr(0.0123), nil, false, false},
		{"the user's rates", memory.MeasuredCacheUsage{InputTokens: costPtr(1000), CachedInputTokens: costPtr(500), OutputTokens: costPtr(100), ResponseModel: "local", UsageFormat: "openai"},
			before, 1, 2, costEstimated, 1000, costPtr(50.0), costPtr(0.0012), costPtr(0.0012), true, false},
		{"gemini before the write price", gemini, before, 1, 0, costEstimated, 10000, costPtr(20.0), costPtr(0.0081), costPtr(0.01), false, true},
		// (8000 - 4096) * 0.25 = 976 more
		{"gemini from the write price", gemini, after, 1, 0, costEstimated, 10000, costPtr(20.0), costPtr(0.009076), costPtr(0.01), false, true},
		{"gemini has no listed price", gemini, before, 0, 0, costUnpriced, 10000, costPtr(20.0), nil, nil, false, false},
		{"a told 0", memory.MeasuredCacheUsage{InputTokens: costPtr(1000), CachedInputTokens: costPtr(0), UsageFormat: "openai"}, before, 0, 0, costUnpriced, 1000, costPtr(0.0), nil, nil, false, false},
		// not told which lifetime: at most 1000 + 400 + 1000*2 = 3400 at $2
		{"claude without a lifetime", claude(1000, "", "claude-sonnet-5-6"), before, 0, 0, costEstimated, 10000, costPtr(80.0), costPtr(0.0118), costPtr(0.025), true, false},
		{"a told $0", memory.MeasuredCacheUsage{InputTokens: costPtr(1000), CachedInputTokens: costPtr(800), OutputTokens: costPtr(100), ReportedCostUSD: costPtr(0.0), UsageFormat: "openai"},
			before, 0, 0, costReported, 1000, costPtr(80.0), costPtr(0.0), nil, false, false},
		// free with the user's rates set: the cache saved nothing of it
		{"a told $0 with rates", memory.MeasuredCacheUsage{InputTokens: costPtr(1000), CachedInputTokens: costPtr(800), OutputTokens: costPtr(100), ReportedCostUSD: costPtr(0.0), UsageFormat: "openai"},
			before, 1, 2, costReported, 1000, costPtr(80.0), costPtr(0.0), nil, false, false},
		{"a told amount without cache", memory.MeasuredCacheUsage{InputTokens: costPtr(1000), CachedInputTokens: costPtr(0), OutputTokens: costPtr(100), ReportedCostUSD: costPtr(0.0005), UsageFormat: "openai"},
			before, 1, 2, costReported, 1000, costPtr(0.0), costPtr(0.0005), nil, false, false},
		{"a told amount with cache", memory.MeasuredCacheUsage{InputTokens: costPtr(1000), CachedInputTokens: costPtr(800), OutputTokens: costPtr(100), ReportedCostUSD: costPtr(0.0005), UsageFormat: "openai"},
			before, 1, 2, costReported, 1000, costPtr(80.0), costPtr(0.0005), costPtr(0.0012), false, false},
		// 200 + 200*2 + 600*0.1 = 660 at $1; no saving is claimed
		{"a gateway's write", memory.MeasuredCacheUsage{InputTokens: costPtr(1000), CachedInputTokens: costPtr(600), CacheWriteTokens: costPtr(200), OutputTokens: costPtr(100), ResponseModel: "gpt-6", UsageFormat: "openai"},
			before, 1, 2, costEstimated, 1000, costPtr(60.0), costPtr(0.00086), nil, true, false},
		{"not told", memory.MeasuredCacheUsage{InputTokens: costPtr(1000), UsageFormat: "openai"}, before, 1, 0, costEstimated, 1000, nil, costPtr(0.001), costPtr(0.001), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := EstimateCacheCost(&tc.usage, "", tc.now, tc.in, tc.out)
			if c == nil || c.CostSource != tc.source || !sameCount(c.TotalInputTokens, &tc.total) || !sameCount(c.CachedTokens, tc.usage.CachedInputTokens) || c.UpperBound != tc.upper || c.OutputExcluded != tc.noOutput {
				t.Fatalf("got %+v", c)
			}
			wantMoney(t, "hit", c.HitPct, tc.hit)
			wantMoney(t, "actual", c.ActualCostUSD, tc.actual)
			wantMoney(t, "uncached", c.UncachedCostUSD, tc.uncached)
			if tc.uncached != nil {
				wantMoney(t, "saved", c.NetSavingsUSD, costPtr(*tc.uncached-*tc.actual))
			} else if c.NetSavingsUSD != nil {
				t.Errorf("saved %v with nothing to compare", *c.NetSavingsUSD)
			}
		})
	}
	if c := EstimateCacheCost(nil, "claude", before, 1, 1); c != nil {
		t.Fatalf("without a usage: %+v", c)
	}
	if c := EstimateCacheCost(&memory.MeasuredCacheUsage{CachedInputTokens: costPtr(5)}, "claude", before, 1, 1); c != nil {
		t.Fatalf("without an input count: %+v", c)
	}
}

// A first turn that only writes the cache costs more than no cache.
func TestCacheCostCanBeALoss(t *testing.T) {
	u := memory.MeasuredCacheUsage{InputTokens: costPtr(100), CachedInputTokens: costPtr(0), CacheWriteTokens: costPtr(1000), CacheWriteTTL: "5m", ResponseModel: "claude-sonnet-5-6", UsageFormat: "anthropic"}
	c := EstimateCacheCost(&u, "", time.Unix(0, 0), 0, 0)
	wantMoney(t, "actual", c.ActualCostUSD, costPtr(0.0027))
	wantMoney(t, "saved", c.NetSavingsUSD, costPtr(-0.0005))
	if !c.OutputExcluded || c.OutputTokens != nil {
		t.Fatalf("an output not told: %+v", c)
	}
}

// The memory maker is priced by its own model, never by a name another
// service answers to.
func TestCriticCacheView(t *testing.T) {
	use := store.CriticCacheUse{Read: 8000, Write: 1000, Prompt: 1000, Output: costPtr(int64(500)), Jobs: 2, DistinctModels: 1, SingleModel: "claude-sonnet-5-6"}
	cfg := provider.Config{Provider: "claude", Model: "claude-sonnet-5-6"}
	v := criticCacheView(cfg, use, time.Unix(0, 0))
	c := v["cost"].(*CacheCostSummary)
	if v["jobs"] != int64(2) || c.CostSource != costEstimated || !sameCount(c.TotalInputTokens, costPtr(10000)) || !c.CallsEstimated {
		t.Fatalf("%+v %+v", v, c)
	}
	// how long the past writes last is not kept, whatever is set now: at most
	// 1000 + 400 + 1000*2 = 3400 at $2, 500 at $10
	for _, mode := range []string{"", "ephemeral_5m", "ephemeral_1h"} {
		set := cfg
		set.ClaudePromptCache = mode
		c := criticCacheView(set, use, time.Unix(0, 0))["cost"].(*CacheCostSummary)
		wantMoney(t, "actual "+mode, c.ActualCostUSD, costPtr(0.0118))
		if !c.UpperBound {
			t.Fatalf("%q: a write of unknown lifetime told as exact: %+v", mode, c)
		}
	}
	unwritten := use
	unwritten.Write = 0
	if c := criticCacheView(cfg, unwritten, time.Unix(0, 0))["cost"].(*CacheCostSummary); c.UpperBound {
		t.Fatalf("nothing written: %+v", c)
	}
	// one job retried with another model: the name is only the last one's
	mixed := use
	mixed.HasMixedModel = true
	if c := criticCacheView(cfg, mixed, time.Unix(0, 0))["cost"].(*CacheCostSummary); c.CostSource != costUnpriced || c.ActualCostUSD != nil || c.NetSavingsUSD != nil || c.Model != "" || c.HitPct != nil || c.TotalInputTokens != nil || !sameCount(c.CachedTokens, costPtr(8000)) || c.CacheWriteTokens != 1000 {
		t.Fatalf("a job of two models: %+v", c)
	}
	// jobs of an earlier model, of several, or of one not named are not
	// repriced as the model set now
	for name, past := range map[string]store.CriticCacheUse{
		"another model": {DistinctModels: 1, SingleModel: "gpt-6"}, "several": {DistinctModels: 2}, "not named": {DistinctModels: 1},
	} {
		past.Read, past.Write, past.Prompt, past.Output, past.Jobs = 800, 0, 1000, use.Output, 2
		c := criticCacheView(cfg, past, time.Unix(0, 0))["cost"].(*CacheCostSummary)
		// how a model not named counts its input is not known
		total := costPtr(1000)
		if past.SingleModel == "" {
			total = nil
		}
		if c.CostSource != costUnpriced || c.ActualCostUSD != nil || c.NetSavingsUSD != nil || c.Model != past.SingleModel || !sameCount(c.CachedTokens, costPtr(800)) || !sameCount(c.TotalInputTokens, total) {
			t.Fatalf("%s: %+v", name, c)
		}
	}
	for _, other := range []provider.Config{{Provider: "claude", Model: cfg.Model, URL: "http://127.0.0.1:9"}, {Provider: "custom", Model: cfg.Model, URL: "http://127.0.0.1:9/v1"}} {
		if c := criticCacheView(other, use, time.Unix(0, 0))["cost"].(*CacheCostSummary); c.CostSource != costUnpriced || c.Model != cfg.Model {
			t.Fatalf("%s at another address: %+v", other.Provider, c)
		}
	}
}

// The whole input is told only when how it was counted is known, and a read
// count that was not told is no 0.
func TestCriticCacheViewTotals(t *testing.T) {
	cfg := provider.Config{Provider: "claude", Model: "claude-sonnet-5-6"}
	use := store.CriticCacheUse{Prompt: 100, Read: 900, Jobs: 1, DistinctModels: 1, SingleModel: cfg.Model}
	view := func(cfg provider.Config, use store.CriticCacheUse) *CacheCostSummary {
		return criticCacheView(cfg, use, time.Unix(0, 0))["cost"].(*CacheCostSummary)
	}
	c := view(cfg, use)
	if !sameCount(c.TotalInputTokens, costPtr(1000)) || !sameCount(c.CachedTokens, costPtr(900)) {
		t.Fatalf("claude: %+v", c)
	}
	wantMoney(t, "claude hit", c.HitPct, costPtr(90.0))

	mixed := use
	mixed.HasMixedModel = true
	// a gateway whose input count leaves the cached tokens out
	gateway := use
	gateway.SingleModel, gateway.Write = "some-model", 50
	for name, c := range map[string]*CacheCostSummary{"mixed": view(cfg, mixed), "gateway": view(provider.Config{Provider: "custom", Model: "some-model"}, gateway)} {
		if c.TotalInputTokens != nil || c.HitPct != nil || !sameCount(c.CachedTokens, costPtr(900)) || c.CostSource != costUnpriced {
			t.Fatalf("%s: %+v", name, c)
		}
		if name == "gateway" && c.CacheWriteTokens != 50 {
			t.Fatalf("the write was cut: %+v", c)
		}
		raw, err := json.Marshal(c)
		if err != nil || strings.Contains(string(raw), "total_input_tokens") || !strings.Contains(string(raw), `"cached_input_tokens":900`) {
			t.Fatalf("%s: %s %v", name, raw, err)
		}
	}

	unpriced := func(name string, c *CacheCostSummary) {
		t.Helper()
		if c.TotalInputTokens != nil || c.HitPct != nil || c.CostSource != costUnpriced || c.ActualCostUSD != nil || c.UncachedCostUSD != nil || c.NetSavingsUSD != nil || c.NetSavingsPct != nil || c.UpperBound || c.OutputExcluded {
			t.Fatalf("%s: a price of a total not known: %+v", name, c)
		}
	}
	// a provider's own counts that do not fit each other, of a priced model too
	for _, own := range []provider.Config{{Provider: "openai", Model: "gpt-6"}, {Provider: "gemini", Model: "gemini-4-pro"}, {Provider: "openai", Model: cfg.Model}} {
		past := use
		past.SingleModel, past.Write = own.Model, 50
		c := view(own, past)
		unpriced(own.Provider+" "+own.Model, c)
		if !sameCount(c.CachedTokens, costPtr(900)) || c.CacheWriteTokens != 50 {
			t.Fatalf("%s: %+v", own.Provider, c)
		}
	}
	// Claude's input count leaves out the read that was not told
	missing := use
	missing.Read, missing.ReadMissing, missing.Write = 0, true, 900
	c = view(cfg, missing)
	unpriced("claude, read not told", c)
	if c.CachedTokens != nil || c.CacheWriteTokens != 900 {
		t.Fatalf("claude, read not told: %+v", c)
	}
	// where the input count holds it, the total stays; the cost is at most this
	missing.SingleModel, missing.Prompt, missing.Write = "gpt-6", 1000, 0
	if c = view(provider.Config{Provider: "openai", Model: "gpt-6"}, missing); c.CachedTokens != nil || c.HitPct != nil || !sameCount(c.TotalInputTokens, costPtr(1000)) {
		t.Fatalf("openai, read not told: %+v", c)
	}
	missing.SingleModel = cfg.Model
	if c = view(provider.Config{Provider: "openai", Model: cfg.Model}, missing); c.CostSource != costEstimated || !c.UpperBound || c.CachedTokens != nil {
		t.Fatalf("priced, read not told: %+v", c)
	}

	c = EstimateCacheCost(&memory.MeasuredCacheUsage{InputTokens: costPtr(1000), UsageFormat: "openai"}, "", time.Unix(0, 0), 0, 0)
	if c.CachedTokens != nil || c.HitPct != nil || !sameCount(c.TotalInputTokens, costPtr(1000)) {
		t.Fatalf("a read not told: %+v", c)
	}
}
