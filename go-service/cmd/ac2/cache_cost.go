package main

import (
	"regexp"
	"strings"
	"time"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// CacheCostSummary is what an answer's measured usage cost and what the cache
// saved of it (2.2). It is only shown. A money field is absent when it is not
// known: "provider_reported" is the provider's own amount, "estimated" comes
// from list prices or the user's rates, "unpriced" has tokens only.
type CacheCostSummary struct {
	CostSource       string   `json:"cost_source"`
	Model            string   `json:"model,omitempty"`
	TotalInputTokens *int     `json:"total_input_tokens,omitempty"`  // absent: how the input was counted is not known
	CachedTokens     *int     `json:"cached_input_tokens,omitempty"` // absent: no cache read count was told
	CacheWriteTokens int      `json:"cache_write_tokens"`
	OutputTokens     *int     `json:"output_tokens,omitempty"`
	HitPct           *float64 `json:"hit_pct,omitempty"` // absent: either of the two is
	ActualCostUSD    *float64 `json:"actual_cost_usd,omitempty"`
	UncachedCostUSD  *float64 `json:"uncached_cost_usd,omitempty"`
	NetSavingsUSD    *float64 `json:"net_savings_usd,omitempty"` // negative: the cache cost more
	NetSavingsPct    *float64 `json:"net_savings_pct,omitempty"`
	UpperBound       bool     `json:"upper_bound,omitempty"`     // the real cost is this or less
	OutputExcluded   bool     `json:"output_excluded,omitempty"` // the output's tokens or rate are not known
	CallsEstimated   bool     `json:"calls_estimated,omitempty"` // a sum whose calls were counted by jobs; one job can make several
}

const (
	costReported  = "provider_reported"
	costEstimated = "estimated"
	costUnpriced  = "unpriced"
)

// modelRate is a model's price: USD per 1M tokens, and what a cache read
// costs of the input price.
type modelRate struct {
	in, out, read float64
	// a request of more input tokens than this pays the over prices instead
	threshold       int
	overIn, overOut float64
}

// officialRates are the prices of Anthropic's own price page, read
// 2026-12-25 (platform.claude.com/docs/en/about-claude/pricing). A cache
// write costs 1.25 (5 minutes) or 2 (1 hour) times the input price there. A
// model that is not here is not priced: no price is guessed, so Gemini's and
// OpenAI's wait until their pages were read.
var officialRates = map[string]modelRate{
	"claude-fable-5-2":  {in: 8, out: 40, read: 0.025},
	"claude-fable-5-1":  {in: 10, out: 50, read: 0.025},
	"claude-fable-5":    {in: 10, out: 50, read: 0.1},
	"claude-opus-5-6":   {in: 4, out: 20, read: 0.05},
	"claude-opus-5-5":   {in: 4, out: 20, read: 0.05},
	"claude-opus-5":     {in: 5, out: 25, read: 0.1},
	"claude-opus-4-8":   {in: 5, out: 25, read: 0.1},
	"claude-opus-4-7":   {in: 5, out: 25, read: 0.1},
	"claude-opus-4-6":   {in: 5, out: 25, read: 0.1},
	"claude-opus-4-5":   {in: 5, out: 25, read: 0.1},
	"claude-sonnet-5-6": {in: 2, out: 10, read: 0.05},
	"claude-sonnet-5-5": {in: 2, out: 10, read: 0.05},
	"claude-sonnet-5":   {in: 2, out: 10, read: 0.1},
	"claude-sonnet-4-6": {in: 3, out: 15, read: 0.1},
	"claude-sonnet-4-5": {in: 3, out: 15, read: 0.1},
	"claude-haiku-5-5":  {in: 0.1, out: 0.5, read: 0.1, threshold: 100000, overIn: 0.5, overOut: 2.5},
	"claude-haiku-4-5":  {in: 1, out: 5, read: 0.1},
}

// modelSnapshot is the date or "latest" an official name can end with.
var modelSnapshot = regexp.MustCompile(`-(20\d{6}|20\d\d-\d\d-\d\d|latest)$`)

func officialRate(model string) (modelRate, bool) {
	rate, ok := officialRates[modelSnapshot.ReplaceAllString(strings.ToLower(strings.TrimSpace(model)), "")]
	return rate, ok
}

// Gemini 4 bills the input it did not read from the cache, above this many
// tokens of a request, at 1.25 times from this day.
const geminiWriteFree = 4096

var geminiWriteFrom = time.Date(2027, 1, 12, 0, 0, 0, 0, time.UTC)

// cacheReadShare is what a cache read costs of the input price for a model
// whose price is not in the table (the user typed one); false when it is not
// known.
func cacheReadShare(format, model string) (float64, bool) {
	model = strings.ToLower(strings.TrimSpace(model))
	has := func(prefixes ...string) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(model, p) {
				return true
			}
		}
		return false
	}
	switch {
	case has("gemini-4-"):
		return 0.05, true
	case has("gemini-3", "gemini-2.5-"):
		return 0.1, true
	case has("gpt-5", "gpt-6"):
		return 0.1, true
	case has("gpt-4o"):
		return 0.5, true
	case format == "anthropic":
		return 0.1, true
	}
	return 1, false
}

// EstimateCacheCost prices one answer's usage. provider names the request
// family where the usage tells no format of its own. userInRate and
// userOutRate are the user's USD per 1M tokens (0 = look the model up).
func EstimateCacheCost(usage *memory.MeasuredCacheUsage, provider string, nowUTC time.Time, userInRate, userOutRate float64) *CacheCostSummary {
	return estimateCalls(usage, provider, nowUTC, userInRate, userOutRate, 1)
}

// estimateCalls is EstimateCacheCost for the sum of several calls' usage: a
// price that depends on a request's size goes by their mean.
func estimateCalls(usage *memory.MeasuredCacheUsage, provider string, nowUTC time.Time, userInRate, userOutRate float64, calls int) *CacheCostSummary {
	if usage == nil || usage.InputTokens == nil {
		return nil
	}
	calls = max(1, calls)
	format := usage.UsageFormat
	if format == "" {
		format = map[string]string{"claude": "anthropic", "gemini": "gemini"}[memory.NormalProvider(provider)]
	}
	count := func(n *int) int {
		if n == nil {
			return 0
		}
		return max(0, *n)
	}
	input, cached, write := count(usage.InputTokens), count(usage.CachedInputTokens), count(usage.CacheWriteTokens)
	total, plain := input, max(0, input-cached)
	if format == "anthropic" {
		total, plain = input+cached+write, input
	} else {
		write = min(write, plain)
		plain -= write
	}
	c := &CacheCostSummary{CostSource: costUnpriced, Model: usage.ResponseModel, TotalInputTokens: &total, CacheWriteTokens: write, OutputTokens: usage.OutputTokens}
	if usage.CachedInputTokens != nil {
		c.CachedTokens = &cached
		if total > 0 {
			pct := 100 * float64(cached) / float64(total)
			c.HitPct = &pct
		}
	}

	rate, listed := officialRate(usage.ResponseModel)
	if listed && rate.threshold > 0 && total/calls > rate.threshold {
		rate.in, rate.out = rate.overIn, rate.overOut
	}
	read, readKnown := rate.read, listed
	if !listed {
		read, readKnown = cacheReadShare(format, usage.ResponseModel)
	}
	if userInRate > 0 {
		rate.in = userInRate
	}
	if userOutRate > 0 {
		rate.out = userOutRate
	}

	var actual, uncached float64
	priced, upper := rate.in > 0, false
	outputPriced := usage.OutputTokens != nil && rate.out > 0
	if priced {
		units := float64(plain) + float64(cached)*read
		// a read that is not told may have made it cheaper
		upper = usage.CachedInputTokens == nil || cached > 0 && !readKnown
		switch {
		case format == "anthropic":
			share := 1.25
			if usage.CacheWriteTTL == "1h" {
				share = 2
			}
			if write > 0 && usage.CacheWriteTTL != "5m" && usage.CacheWriteTTL != "1h" {
				share, upper = 2, true // not told which: at most the 1 hour price
			}
			units += float64(write) * share
		default:
			if write > 0 {
				// a gateway's write price is not told by the usage: counted at
				// the highest one known, twice the input price
				upper = true
				units += float64(write)
			}
			units += float64(write)
			if strings.HasPrefix(strings.ToLower(usage.ResponseModel), "gemini-4-") && !nowUTC.Before(geminiWriteFrom) {
				units += 0.25 * float64(max(0, plain+write-geminiWriteFree*calls))
			}
		}
		output := 0.0
		if outputPriced {
			output = float64(count(usage.OutputTokens)) * rate.out
		}
		actual = (units*rate.in + output) / 1e6
		uncached = (float64(total)*rate.in + output) / 1e6
	}
	// what a write outside Anthropic's own format really cost is not known, so
	// neither is what the cache saved
	writeKnown := format == "anthropic" || write == 0
	if usage.ReportedCostUSD != nil && *usage.ReportedCostUSD >= 0 { // a told $0 is $0
		reported := *usage.ReportedCostUSD
		c.CostSource, c.ActualCostUSD = costReported, &reported
		// without the output's price the two amounts are not of the same thing;
		// a free call, or one the cache had no part in, saved nothing by it
		if priced && outputPriced && writeKnown && reported > 0 && (cached > 0 || write > 0) {
			c.compare(uncached)
		}
		return c
	}
	if !priced {
		return c
	}
	c.CostSource, c.ActualCostUSD, c.UpperBound, c.OutputExcluded = costEstimated, &actual, upper, !outputPriced
	if writeKnown {
		c.compare(uncached)
	}
	return c
}

func (c *CacheCostSummary) compare(uncached float64) {
	saved := uncached - *c.ActualCostUSD
	c.UncachedCostUSD, c.NetSavingsUSD = &uncached, &saved
	if uncached > 0 {
		pct := 100 * saved / uncached
		c.NetSavingsPct = &pct
	}
}

// criticCacheView is the memory maker's own cache in one chat, priced by the
// model set now. The user's rates are the main model's, so they do not count
// here, and neither does a name another service's model may share. Jobs of
// more than one model (one job's retries included), of one not known, or of
// another than the one set now have no price: only their tokens are told.
func criticCacheView(cfg provider.Config, use store.CriticCacheUse, now time.Time) map[string]any {
	if use.HasMixedModel {
		use.SingleModel = "" // the name kept is only the last one's
	}
	usage := &memory.MeasuredCacheUsage{UsageFormat: "openai"}
	set := func(n int64) *int { v := int(n); return &v }
	usage.InputTokens, usage.CacheWriteTokens = set(use.Prompt), set(use.Write)
	if !use.ReadMissing {
		usage.CachedInputTokens = set(use.Read)
	}
	if use.Output != nil {
		usage.OutputTokens = set(*use.Output)
	}
	model := strings.ToLower(strings.TrimSpace(cfg.Model))
	oneModel := use.DistinctModels == 1 && use.SingleModel != "" && strings.EqualFold(use.SingleModel, model)
	switch {
	case !oneModel:
		// not the settings' own calls: the name alone tells how they count
		if strings.HasPrefix(strings.ToLower(use.SingleModel), "claude-") {
			usage.UsageFormat = "anthropic"
		}
	case cfg.Provider == "claude":
		// the jobs do not keep how long their writes last, and the setting may
		// have changed since: CacheWriteTTL stays unknown, the highest price
		usage.UsageFormat = "anthropic"
	case strings.HasPrefix(cfg.Provider, "opencode") && strings.HasPrefix(model, "claude-"):
		usage.UsageFormat = "anthropic"
	case cfg.Provider == "gemini" || cfg.Provider == "vertex":
		usage.UsageFormat = "gemini"
	}
	if info, ok := provider.Find(cfg.Provider); ok && oneModel && chatOrigin(cfg.Provider, cfg.URL) == endpointOrigin(info.DefaultURL, "") {
		switch cfg.Provider {
		case "claude", "gemini", "vertex", "openai":
			usage.ResponseModel = cfg.Model
		}
	}
	cost := estimateCalls(usage, "", now.UTC(), 0, 0, int(use.Jobs))
	cost.Model, cost.CallsEstimated = cfg.Model, true
	if !oneModel {
		cost.Model = use.SingleModel // "" = more than one, or not known
	}
	anthropic := usage.UsageFormat == "anthropic"
	if !oneModel && use.SingleModel == "" || !anthropic && use.Read > use.Prompt || anthropic && use.ReadMissing {
		// their input counts may leave the cached tokens out or not, or leave
		// them out where a job did not tell them: there is no whole, so no price
		// of one either, and the write told is not cut to fit one
		cost.HitPct, cost.TotalInputTokens = nil, nil
		cost.CacheWriteTokens = int(use.Write)
		cost.CostSource = costUnpriced
		cost.ActualCostUSD, cost.UncachedCostUSD, cost.NetSavingsUSD, cost.NetSavingsPct = nil, nil, nil, nil
		cost.UpperBound, cost.OutputExcluded = false, false
	}
	// a job of several calls makes their mean size look larger than it was
	if rate, ok := officialRate(usage.ResponseModel); ok && rate.threshold > 0 && cost.TotalInputTokens != nil && int64(*cost.TotalInputTokens)/max(1, use.Jobs) > int64(rate.threshold) {
		cost.UpperBound = true
	}
	return map[string]any{"provider": cfg.Provider, "model": cfg.Model, "jobs": use.Jobs, "output_tokens": use.Output, "cost": cost}
}
