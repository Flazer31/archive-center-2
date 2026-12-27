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
	Empty        bool   `json:"empty,omitempty"` // no text of its own: the host may drop it (2.2)
	// Optional observations on the first message. Older hosts omit them.
	Host         string              `json:"host,omitempty"`
	Provider     string              `json:"provider,omitempty"`
	CacheMonitor bool                `json:"cache_monitor,omitempty"`
	CacheUsage   *MeasuredCacheUsage `json:"cache_usage,omitempty"`
	WireDiff     *WireDiff           `json:"wire_diff,omitempty"`
}

// WireDiff compares the bodies of the chat's last two main requests as they
// left the host, before AC2 adds a PDF (2.2). It holds sizes and the name of
// a region only, never text.
type WireDiff struct {
	PrefixPct       *float64 `json:"prefix_pct,omitempty"` // the start both share, of the later body
	FirstDiffRegion string   `json:"first_diff_region"`    // "" = no difference
	TotalBytes      int      `json:"total_bytes"`
	PrevBytes       int      `json:"prev_bytes"`
	Provider        string   `json:"provider,omitempty"`
}

// NormalProvider is the request family a host's provider name belongs to:
// "claude", "gemini", "openai", or "" when it is not known.
func NormalProvider(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "claude", "anthropic":
		return "claude"
	case "gemini", "google", "vertex":
		return "gemini"
	case "openai", "openai-compat", "openai_compat":
		return "openai"
	}
	return ""
}

func (m PayloadMessage) cached() bool {
	return cacheFlag(m.CachePoint) || cacheFlag(m.CacheControl) || cacheFlag(m.IsCache)
}

// CachePointCount is how many messages hold an explicit cache point.
func CachePointCount(messages []PayloadMessage) int {
	n := 0
	for _, m := range messages {
		if m.cached() {
			n++
		}
	}
	return n
}

// AdjacentCachedUser tells whether a user message right before or right after
// an insertion at index holds a cache point: a user message inserted there
// can be joined to it.
func AdjacentCachedUser(messages []PayloadMessage, index int) bool {
	for _, i := range []int{index - 1, index} {
		if i >= 0 && i < len(messages) && strings.EqualFold(messages[i].Role, "user") && messages[i].cached() {
			return true
		}
	}
	return false
}

// MeasuredCacheUsage preserves explicit zero and absent provider usage
// separately. InputTokens is as the provider counts it: Anthropic's
// ("anthropic" format) leaves out the tokens read from and written to the
// cache, the others' is the whole prompt.
type MeasuredCacheUsage struct {
	DeliveryID        int64    `json:"delivery_id,omitempty"`
	CachedInputTokens *int     `json:"cached_input_tokens,omitempty"`
	InputTokens       *int     `json:"input_tokens,omitempty"`
	CacheWriteTokens  *int     `json:"cache_write_tokens,omitempty"`
	CacheWriteTTL     string   `json:"cache_write_ttl,omitempty"` // "5m", "1h" or "mixed"
	OutputTokens      *int     `json:"output_tokens,omitempty"`
	ReportedCostUSD   *float64 `json:"reported_cost_usd,omitempty"`
	ResponseModel     string   `json:"response_model,omitempty"`
	UsageFormat       string   `json:"usage_format,omitempty"` // "anthropic", "gemini" or "openai"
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
		if m.cached() {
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
	prefill, auto := PrefillStart(messages), p.Requested == "auto"
	if auto && lastCache >= 0 && p.Index <= lastCache {
		p.Index, p.Resolved = lastCache+1, "after_last_cache_point"
	}
	// Auto never goes into or past a trailing prefill, neither for an anchor
	// nor for a cache point inside it.
	if auto && p.Index > prefill {
		p.Index, p.Resolved = prefill, "before_prefill"
	}
	// lastCache at or after the index: the cache point is the prefill's own,
	// told as a placement before it, not as a merge.
	if lastCache < 0 || auto && p.Index <= lastCache {
		return p, check
	}
	state := cachePredecessor(messages[:p.Index], lastCache)
	if !state.risk() {
		return p, check
	}
	check.MergeRisk = true
	check.LeadingSystemMerge = !state.geminiUser && !state.claudeUser
	if auto {
		// The memory never goes past a trailing prefill, even when only that
		// would avoid the merge: the reported risk stays instead.
		for i := p.Index; i < prefill; i++ {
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

// CachePointShift is one cache point moved from a message to an earlier one.
type CachePointShift struct {
	From int `json:"from"`
	To   int `json:"to"`
}

// ShiftedPlacement is a request's placement once its last cache point was
// moved: Messages are copies, the ones given stay as they are.
type ShiftedPlacement struct {
	Shift     CachePointShift
	Messages  []PayloadMessage
	Placement Placement
	Check     CachePlacement
}

// ShiftTerminalCachePoint (2.2 opt-in) answers a terminal merge: the last
// cache point stands on the user message the memory would be joined to, so it
// goes to the nearest reply before it that has text and no cache flag. The
// number of cache points stays the same. nil when there is no such merge, no
// such reply, the user message has no text, the flag is an explicit
// cache_control, or the move would not clear the merge.
func ShiftTerminalCachePoint(messages []PayloadMessage, mode, marker string) *ShiftedPlacement {
	_, check := ResolveCachePlacement(messages, mode, marker)
	from := check.LastCacheIndex
	if !check.TerminalMerge || from < 0 {
		return nil
	}
	last := messages[from]
	if !strings.EqualFold(last.Role, "user") || last.Empty || !cacheFlag(last.CachePoint) || cacheFlag(last.CacheControl) || cacheFlag(last.IsCache) {
		return nil
	}
	to := from - 1
	for ; to >= 0; to-- {
		if m := messages[to]; strings.EqualFold(m.Role, "assistant") && !m.Empty && !m.cached() {
			break
		}
	}
	if to < 0 {
		return nil
	}
	s := &ShiftedPlacement{Shift: CachePointShift{From: from, To: to}, Messages: append([]PayloadMessage(nil), messages...)}
	s.Messages[from].CachePoint = nil
	s.Messages[to].CachePoint = true
	s.Placement, s.Check = ResolveCachePlacement(s.Messages, mode, marker)
	if s.Check.MergeRisk || s.Placement.Index <= s.Check.LastCacheIndex {
		return nil
	}
	s.Check.MergeAvoided = true
	return s
}

// PrefillStart is the first assistant message after the last user message (a
// reply prefill, which has to stay the request's end), or len(messages)
// when there is none. Without any user message nothing counts as a prefill.
func PrefillStart(messages []PayloadMessage) int {
	start, user := len(messages), false
	for i := len(messages) - 1; i >= 0; i-- {
		switch strings.ToLower(messages[i].Role) {
		case "assistant":
			start = i
		case "user":
			user = true
		}
		if user {
			break
		}
	}
	if !user {
		return len(messages)
	}
	return start
}

// HasPrefill tells whether the request ends its last user turn with a prefill.
func HasPrefill(messages []PayloadMessage) bool {
	return PrefillStart(messages) < len(messages)
}

// SystemMergeTouchesCache estimates a subsequent system insertion at index,
// such as a guide put last independently of the memory placement.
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
