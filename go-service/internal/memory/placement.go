package memory

import "strings"

// PayloadMessage is a transient Host observation used only to place memory:
// a message's role, its cache flags and whether it holds the anchor marker.
// The prompt text itself is never sent (it stays fingerprints only).
type PayloadMessage struct {
	Role         string `json:"role"`
	Marker       bool   `json:"marker"` // holds the anchor marker the plugin was told
	CachePoint   any    `json:"cachePoint,omitempty"`
	CacheControl any    `json:"cache_control,omitempty"`
	IsCache      any    `json:"isCache,omitempty"`
	// Optional observations on the first message. Older hosts omit them.
	Host         string              `json:"host,omitempty"`
	Provider     string              `json:"provider,omitempty"`
	CacheMonitor bool                `json:"cache_monitor,omitempty"`
	CacheUsage   *MeasuredCacheUsage `json:"cache_usage,omitempty"`
}

// MeasuredCacheUsage preserves explicit zero and absent provider usage separately.
type MeasuredCacheUsage struct {
	DeliveryID        int64 `json:"delivery_id,omitempty"`
	CachedInputTokens *int  `json:"cached_input_tokens,omitempty"`
	InputTokens       *int  `json:"input_tokens,omitempty"`
}

// SystemHoistRisk identifies a system insertion moved to the beginning by
// PocketRisu's Claude or Gemini request conversion. This is diagnostic only.
func SystemHoistRisk(messages []PayloadMessage, index int) bool {
	if index <= 0 || len(messages) == 0 {
		return false
	}
	m := messages[0]
	if !strings.EqualFold(m.Host, "PocketRisu") {
		return false
	}
	switch strings.ToLower(m.Provider) {
	case "claude", "anthropic", "gemini", "google":
		for _, before := range messages[:min(index, len(messages))] {
			if strings.EqualFold(before.Role, "user") || strings.EqualFold(before.Role, "assistant") {
				return true
			}
		}
	}
	return false
}

type Placement struct {
	Index     int    `json:"index"`
	Requested string `json:"requested"`
	Resolved  string `json:"resolved"`
}

var PlacementModes = []string{"auto", "before_latest_user", "after_anchor_marker", "after_last_cache_point", "after_first_system", "end"}

func PlacementMode(mode string) string {
	for _, m := range PlacementModes {
		if mode == m {
			return m
		}
	}
	return "auto"
}

// ResolvePlacement follows AC1's whole-message anchor/cache placement and
// explicit-mode fallback order. Auto without an anchor retains AC2's previous
// latest-user (or end when no user) placement.
func ResolvePlacement(messages []PayloadMessage, mode, marker string) Placement {
	p, _ := ResolveCachePlacement(messages, mode, marker)
	return p
}

type CachePlacement struct {
	LastCacheIndex     int
	AnchorBeforeCache  bool
	MergeAvoided       bool
	MergeRisk          bool
	TerminalMerge      bool
	LeadingSystemMerge bool
}

// LastCacheIndex is the last message holding an explicit cache point, or -1.
func LastCacheIndex(messages []PayloadMessage) int {
	last := -1
	for i, m := range messages {
		if cacheFlag(m.CachePoint) || cacheFlag(m.CacheControl) || cacheFlag(m.IsCache) {
			last = i
		}
	}
	return last
}

// ResolveCachePlacement estimates placement against provider transformations
// that coalesce mid-conversation system messages with users.
func ResolveCachePlacement(messages []PayloadMessage, mode, marker string) (Placement, CachePlacement) {
	lastCache := LastCacheIndex(messages)
	p, anchor := resolvePlacement(messages, mode, marker, lastCache+1)
	check := CachePlacement{LastCacheIndex: lastCache, AnchorBeforeCache: anchor >= 0 && anchor <= lastCache}
	if lastCache < 0 {
		return p, check
	}
	if p.Requested == "auto" && p.Index <= lastCache {
		p.Index, p.Resolved = lastCache+1, "after_last_cache_point"
	}
	state := cachePredecessor(messages[:p.Index], lastCache)
	if !state.risk() {
		return p, check
	}
	check.MergeRisk = true
	check.LeadingSystemMerge = !state.geminiUser && !state.claudeUser
	if p.Requested == "auto" {
		for i := p.Index; i < len(messages); i++ {
			state.add(messages[i], i, lastCache)
			if !state.risk() {
				p.Index, p.Resolved = i+1, "after_last_cache_point"
				check.MergeRisk, check.MergeAvoided = false, true
				return p, check
			}
		}
		check.TerminalMerge = !check.LeadingSystemMerge
	}
	return p, check
}

// SystemMergeTouchesCache estimates a subsequent system insertion, such as
// a guide appended at the end independently of the memory placement.
func SystemMergeTouchesCache(messages []PayloadMessage, index, lastCache int) bool {
	return cachePredecessor(messages[:index], lastCache).risk()
}

type transformedPredecessor struct {
	geminiUser, claudeUser             bool
	claudeStarted, claudeLeadingSystem bool
}

func cachePredecessor(messages []PayloadMessage, lastCache int) transformedPredecessor {
	var state transformedPredecessor
	for i, m := range messages {
		state.add(m, i, lastCache)
	}
	return state
}

func (p transformedPredecessor) risk() bool {
	return p.geminiUser || p.claudeUser || !p.claudeStarted && p.claudeLeadingSystem
}

func (p *transformedPredecessor) add(m PayloadMessage, i, lastCache int) {
	protected := i <= lastCache
	role := strings.ToLower(m.Role)
	// Gemini extracts the first system instruction and then joins each
	// consecutive run of user and system parts.
	if role == "assistant" {
		p.geminiUser = false
	} else if i != 0 || role != "system" {
		p.geminiUser = p.geminiUser || protected
	}
	// Claude accumulates leading systems separately and ignores function
	// messages. Later systems join its transformed user run.
	switch role {
	case "assistant":
		p.claudeStarted, p.claudeUser = true, false
	case "user":
		p.claudeStarted, p.claudeUser = true, p.claudeUser || protected
	case "system":
		if p.claudeStarted {
			p.claudeUser = p.claudeUser || protected
		} else {
			p.claudeLeadingSystem = p.claudeLeadingSystem || protected
		}
	}
}

func resolvePlacement(messages []PayloadMessage, mode, marker string, cache int) (Placement, int) {
	mode = PlacementMode(mode)
	latest, first, anchor := -1, -1, -1
	marker = strings.TrimSpace(marker)
	for i, m := range messages {
		switch strings.ToLower(m.Role) {
		case "user":
			latest = i
		case "system":
			if first < 0 {
				first = i
			}
		}
		if marker != "" && m.Marker {
			anchor = i + 1
		}
	}
	result := func(index int, resolved string) (Placement, int) { return Placement{index, mode, resolved}, anchor }
	switch mode {
	case "end":
		return result(len(messages), mode)
	case "after_first_system":
		return result(first+1, mode)
	case "after_anchor_marker":
		if anchor >= 0 {
			return result(anchor, mode)
		}
	case "after_last_cache_point":
		if cache > 0 {
			return result(cache, mode)
		}
	case "auto":
		if anchor >= 0 {
			return result(anchor, "after_anchor_marker")
		}
	}
	if latest >= 0 {
		return result(latest, "before_latest_user")
	}
	if mode == "auto" {
		return result(len(messages), "end")
	}
	return result(first+1, "after_first_system")
}

// AC1 tests these optional Host fields for truthiness. Missing fields remain
// unobserved; no cache boundary is invented from prompt prose or structure.
func cacheFlag(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	default:
		return true
	}
}
