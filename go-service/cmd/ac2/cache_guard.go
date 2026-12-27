package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/osfile"
	"archivecenter2/goservice/internal/store"
)

type cacheGuard struct {
	Verdict        string                     `json:"verdict"`
	Reasons        []string                   `json:"reasons"`
	PrefixMatchPct *float64                   `json:"prefix_match_pct"`
	FirstDiffIndex *int                       `json:"first_diff_index"`
	TotalMessages  int                        `json:"total_messages"`
	LastCacheIndex int                        `json:"last_cache_index"`
	InsertionIndex int                        `json:"insertion_index"`
	ElapsedSeconds *float64                   `json:"elapsed_seconds"`
	TTLGuardBypass bool                       `json:"ttl_guard_bypass"`
	DiffActor      string                     `json:"diff_actor,omitempty"`
	TTLWindow      string                     `json:"ttl_window,omitempty"`
	GuardWindow    string                     `json:"guard_window,omitempty"`
	MeasuredUsage  *memory.MeasuredCacheUsage `json:"measured_usage,omitempty"`
	UsageStatus    string                     `json:"usage_status,omitempty"`
	// How many messages hold an explicit cache point, and a rough count of the
	// tokens this answer adds (2.2). The estimate is told, never acted on.
	CachePointCount   int `json:"cache_point_count"`
	InjectedTokensEst int `json:"injected_tokens_est"`
	// The chat's last two request bodies compared as the host sent them,
	// apart from prefix_match_pct, which reads the messages before the memory.
	WirePrefixPct   *float64 `json:"wire_prefix_pct,omitempty"`
	FirstDiffRegion string   `json:"first_diff_region,omitempty"`
	// What the measured answer cost (2.2), only with an attributed usage.
	CacheCost *CacheCostSummary `json:"cache_cost,omitempty"`
}

type cacheObservation struct {
	prefix        *store.RequestPrefix
	elapsed       *float64
	total         int
	ttlWindow     string
	guardWindow   string
	ttlChanged    bool
	settingsEpoch uint64
	prevLastCache *int  // the previous request's last cache point; -1 = none, nil = unknown
	prevStableEnd *int  // where the previous request's trailing parts begin
	lastDelivery  int64 // the chat's delivery before this request; 0 = none
	settings      store.CacheSettings
	shift         *memory.ShiftedPlacement // where memory goes once the last cache point is moved; nil = it is not
}

// cachePointShift is the opt-in's placement for a request (2.2), nil when it
// is off or has nothing to move. Only the cache points of a request known to
// go to Claude are moved.
func cachePointShift(on bool, messages []memory.PayloadMessage, mode, marker string) *memory.ShiftedPlacement {
	if !on || len(messages) == 0 || memory.NormalProvider(messages[0].Provider) != "claude" {
		return nil
	}
	return memory.ShiftTerminalCachePoint(messages, mode, marker)
}

// pluginCapabilities is what the plugin that asks can do with an answer
// (2.2). A plugin of an earlier version tells nothing and gets the answer it
// knows: what it would not follow is not claimed in the diagnostics either.
type pluginCapabilities struct {
	CachePointShift bool `json:"cache_point_shift"`
	DeliveryRole    bool `json:"delivery_role"`
	TailIndex       bool `json:"tail_index"`
}

// place puts the answer where it goes: with the cache point moved when the
// opt-in found a move and the answer adds a message at all. A TailIndex that
// is there (the plugin reads it) becomes the place of the guide sent last.
func (a *injectAnswer) place(p memory.Placement, messages []memory.PayloadMessage, check memory.CachePlacement, shift *memory.ShiftedPlacement) ([]memory.PayloadMessage, memory.CachePlacement) {
	a.Placement, a.CachePointShift = p, nil
	if shift != nil && (a.inserts() || a.tail()) {
		a.Placement, a.CachePointShift = shift.Placement, &shift.Shift
		messages, check = shift.Messages, shift.Check
	}
	if a.TailIndex != nil {
		a.TailIndex = nil
		if a.tail() {
			// before a trailing prefill, which stays the request's end; the
			// explicit "end" is the user's own choice and stays the end
			at := memory.PrefillStart(messages)
			if a.Placement.Requested == "end" {
				at = len(messages)
			}
			a.TailIndex = &at
		}
	}
	return messages, check
}

// tailAt is where the guide sent last goes: the request's end for a plugin
// that reads no TailIndex.
func (a injectAnswer) tailAt(messages []memory.PayloadMessage) int {
	if a.TailIndex != nil {
		return min(*a.TailIndex, len(messages))
	}
	return len(messages)
}

// inserts tells whether the answer adds a message at its placement, tail
// whether it adds one last.
func (a injectAnswer) inserts() bool {
	return a.Block != "" || (a.Transport != nil && a.Transport.Mode == "provider_manager_pdf" && a.Transport.Status == "delegated") || (a.Guide != nil && a.Guide.AfterMemory != "")
}

func (a injectAnswer) tail() bool { return a.Guide != nil && a.Guide.BeforeReply != "" }

func cloneInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// stablePrefixEnd is the end of the part a next turn normally keeps in
// place. Post-history parts and a prefill after the last user message move
// back when the chat grows, so a change there is not a broken prefix.
func stablePrefixEnd(payload []store.TextPrint) int {
	for i := len(payload) - 1; i >= 0; i-- {
		if strings.EqualFold(payload[i].Role, "user") {
			return i + 1
		}
	}
	return len(payload)
}

// The last explicit provider TTL takes precedence over the configured window.
func cacheTTLWindow(messages []memory.PayloadMessage, ttl store.CacheTTLSettings) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if control, ok := messages[i].CacheControl.(map[string]any); ok {
			if label, ok := control["ttl"].(string); ok {
				if duration, err := time.ParseDuration(label); err == nil && duration >= time.Second {
					return ttlWindowLabel(int(duration / time.Second))
				}
			}
		}
	}
	return ttlWindowLabel(ttl.Window)
}

func ttlWindowLabel(seconds int) string {
	switch {
	case seconds <= 0:
		return ""
	case seconds == 300:
		return "5m"
	case seconds == 3600:
		return "1h"
	case seconds%60 == 0:
		return fmt.Sprintf("%dm", seconds/60)
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}

// Only the clock and stripped fingerprints survive a restart. The list is in
// LRU order, so restoring it also restores the eviction order.
type cacheClockEntry struct {
	Chat      string            `json:"chat_id"`
	Started   time.Time         `json:"started"`
	TTLWindow string            `json:"ttl_window"`
	Payload   []store.TextPrint `json:"payload"`
	// Absent in clocks of earlier versions; -1 = no explicit cache point.
	LastCacheIndex *int `json:"last_cache_index,omitempty"`
	// Absent when the host did not tell it.
	Provider string `json:"provider,omitempty"`
}

func (h *requestHistory) AttachClockFile(path string) error {
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clockFile = path
	h.lastSaved = nil
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var entries []cacheClockEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	h.lastSaved = data
	h.chats = make(map[string]*chatRequestHistory)
	h.order = nil
	latest := time.Now().Add(clockSkew)
	for _, saved := range entries[max(0, len(entries)-injectionsKept):] {
		if saved.Chat == "" || saved.Started.IsZero() || saved.Started.After(latest) {
			continue
		}
		if i := slices.Index(h.order, saved.Chat); i >= 0 {
			h.order = slices.Delete(h.order, i, i+1)
		}
		h.order = append(h.order, saved.Chat)
		h.chats[saved.Chat] = &chatRequestHistory{
			started: saved.Started, ttlWindow: saved.TTLWindow, lastCache: cloneInt(saved.LastCacheIndex),
			payload: cachePayload(saved.Payload, nil, nil, rewriteFingerprint{}), provider: saved.Provider,
		}
	}
	return nil
}

// clockSkew is how far ahead of now a kept start may be. A later one was
// written while the system clock was wrong: it would read as "0 s ago" and
// stop the baseline from being replaced until that time comes (2.2 M-96).
const clockSkew = 5 * time.Second

// clear forgets every chat and its clock file (a full data reset). A request
// still under way finishes against its old entry, outside the new history.
func (h *requestHistory) clear() error {
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.chats, h.order, h.lastSaved = nil, nil, nil
	if h.clockFile == "" {
		return nil
	}
	if err := os.Remove(h.clockFile); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// saveClock serializes file replacement, taking a fresh snapshot after
// acquiring saveMu so concurrent saves cannot write an older clock last.
func (h *requestHistory) saveClock() error {
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	h.mu.Lock()
	path := h.clockFile
	entries := make([]cacheClockEntry, 0, len(h.order))
	for _, chat := range h.order {
		entry := h.chats[chat]
		if !entry.started.IsZero() {
			entries = append(entries, cacheClockEntry{chat, entry.started, entry.ttlWindow, slices.Clone(entry.payload), cloneInt(entry.lastCache), entry.provider})
		}
	}
	h.mu.Unlock()
	var data bytes.Buffer
	if err := json.NewEncoder(&data).Encode(entries); err != nil {
		return err
	}
	if bytes.Equal(data.Bytes(), h.lastSaved) {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".cache-clock-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data.Bytes())
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := osfile.Rename(f.Name(), path); err != nil {
		return err
	}
	h.lastSaved = data.Bytes()
	return nil
}

func (o cacheObservation) nearExpiry(ttl store.CacheTTLSettings) bool {
	return o.elapsed != nil && ttl.Guard > 0 && *o.elapsed >= float64(ttl.Guard) && *o.elapsed < float64(ttl.Window)
}

type rewriteFingerprint struct {
	tag                       string
	before, after             store.TextPrint
	windowBefore, windowAfter windowPrint
	inputBefore, inputAfter   [32]byte
}

func (r rewriteFingerprint) heldIndex(payload []store.TextPrint, handedBack []string) int {
	if r.tag == "" || !slices.Contains(handedBack, r.tag) {
		return -1
	}
	match := func(p store.TextPrint) bool { return windowFingerprint(p) == r.windowAfter }
	i := slices.IndexFunc(payload, match)
	if i < 0 || slices.ContainsFunc(payload[i+1:], match) {
		return -1
	}
	return i
}

type windowPrint struct {
	Role string
	Len  int
	Hash string
	// The window can match substrings only when the host supplied text.
	HasText  bool
	TextHash [32]byte
}

func windowFingerprint(p store.TextPrint) windowPrint {
	return windowPrint{p.Role, p.Len, p.H, p.Text != "", sha256.Sum256([]byte(strings.Join(strings.Fields(p.Text), " ")))}
}

type replayPlacement struct {
	Mode, Anchor, Transport string
	Role                    string // the messages' role; "" = system
	Shift                   bool   // the last cache point may be moved
	Tail                    bool   // the plugin reads the last guide's place
	Messages                []memory.PayloadMessage
	TTL                     store.CacheTTLSettings
}

func replayRequestKey(input string, payload []store.TextPrint, placement replayPlacement, handedBack []string, rw rewriteFingerprint) string {
	rows := make([]windowPrint, 0, len(payload))
	for _, p := range payload {
		if strings.EqualFold(p.Role, "system") && p.H != "" && slices.Contains(handedBack, p.H) {
			continue
		}
		rows = append(rows, windowFingerprint(p))
	}
	inputHash := sha256.Sum256([]byte(input))
	if rw.tag != "" && slices.Contains(handedBack, rw.tag) {
		if i := slices.Index(rows, rw.windowAfter); i >= 0 && !slices.Contains(rows[i+1:], rw.windowAfter) {
			rows[i] = rw.windowBefore
			if inputHash == rw.inputAfter {
				inputHash = rw.inputBefore
			}
		}
	}
	if len(placement.Messages) == 0 {
		placement.Messages = nil
	} else if m := placement.Messages[0]; m.Host != "" || m.Provider != "" || m.CacheMonitor || m.CacheUsage != nil || m.WireDiff != nil {
		// Diagnostics are observations, not placement inputs or replay identity.
		placement.Messages = slices.Clone(placement.Messages)
		for i := range placement.Messages {
			m := &placement.Messages[i]
			m.Host, m.Provider, m.CacheMonitor, m.CacheUsage, m.WireDiff = "", "", false, nil, nil
		}
	}
	// Placement messages come from JSON. Encoding sorts cache flag object keys.
	b, err := json.Marshal(struct {
		Input     [32]byte
		Window    []windowPrint
		Placement replayPlacement
	}{inputHash, rows, placement})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return string(sum[:])
}

type rewriteSpan struct {
	MessageIndex int             `json:"message_index"`
	StartUTF16   int             `json:"start_utf16"`
	EndUTF16     int             `json:"end_utf16"`
	Before       store.TextPrint `json:"before"`
	After        store.TextPrint `json:"after"`
	Tag          string          `json:"tag"`
}

// rememberRewrite keeps only the fingerprints needed to recover the original
// prefix from a handed-back input, including a rewrite within a larger row.
func rememberRewrite(rw *inputRewrite, messages []memory.PayloadMessage, payload []store.TextPrint) rewriteFingerprint {
	if rw == nil || len(messages) != len(payload) || rw.From == "" || rw.From == rw.To {
		return rewriteFingerprint{}
	}
	length, hash := ingest.Fingerprint(rw.From)
	toLen, toHash := ingest.Fingerprint(rw.To)
	tag := rewritePrint + toHash + ":" + hash
	start, last := rewriteUserRange(messages)
	var pair rewriteFingerprint
	for i := start; i <= last; i++ {
		if messages[i].Role != "user" {
			continue
		}
		p := payload[i]
		if p.Len == length && p.H == hash {
			after := store.TextPrint{Role: p.Role, Len: toLen, H: toHash}
			if p.Text != "" {
				if p.Text != rw.From {
					continue
				}
				after.Text = rw.To
			}
			pair := rewritePrints(tag, p, after)
			rw.Span = &rewriteSpan{i, 0, length, pair.before, pair.after, tag}
			return pair
		}
		if at := strings.LastIndex(p.Text, rw.From); at >= 0 {
			text := p.Text[:at] + rw.To + p.Text[at+len(rw.From):]
			n, h := ingest.Fingerprint(text)
			pair = rewritePrints(tag, p, store.TextPrint{Role: p.Role, Len: n, H: h, Text: text})
			start, _ := ingest.Fingerprint(p.Text[:at])
			rw.Span = &rewriteSpan{i, start, start + length, pair.before, pair.after, tag}
		}
	}
	return pair
}

func rewritePrints(tag string, before, after store.TextPrint) rewriteFingerprint {
	p := rewriteFingerprint{
		tag: tag, windowBefore: windowFingerprint(before), windowAfter: windowFingerprint(after),
		inputBefore: sha256.Sum256([]byte(before.Text)), inputAfter: sha256.Sum256([]byte(after.Text)),
	}
	before.Text, after.Text = "", ""
	p.before, p.after = before, after
	return p
}

// The plugin normally strips AC2 system parts before sending. Fingerprints
// of any acknowledged matching blocks still present are ignored too.
func cachePayload(payload []store.TextPrint, handedBack []string, prior []store.TextPrint, rwPair rewriteFingerprint) []store.TextPrint {
	out := make([]store.TextPrint, 0, len(payload))
	for _, m := range payload {
		if strings.EqualFold(m.Role, "system") && m.H != "" && slices.Contains(handedBack, m.H) {
			continue
		}
		out = append(out, store.TextPrint{Role: m.Role, Len: m.Len, H: m.H})
	}
	if rwPair.tag != "" && slices.Contains(handedBack, rwPair.tag) {
		if i := slices.Index(out, rwPair.after); i >= 0 && !slices.Contains(out[i+1:], rwPair.after) {
			out[i] = rwPair.before
		}
	}
	for _, h := range handedBack {
		rw, ok := strings.CutPrefix(h, rewritePrint)
		if !ok {
			continue
		}
		to, from, ok := strings.Cut(rw, ":")
		if !ok || to == "" || from == "" {
			continue
		}
		for i := range out {
			if i < len(prior) && out[i].Role == "user" && out[i].H == to && prior[i].Role == "user" && prior[i].H == from {
				out[i] = prior[i]
			}
		}
	}
	return out
}

// cachePointsReach tells whether the host's explicit cache points get as far
// as the provider. RisuAI strips them from OpenAI requests and its own Gemini
// conversion ignores them; PocketRisu's does not. A provider not known may.
func cachePointsReach(provider, host string) bool {
	switch provider {
	case "openai":
		return false
	case "gemini":
		return strings.EqualFold(host, "PocketRisu")
	}
	return true
}

// messagePointsReach is cachePointsReach for what a request's first message
// tells of its provider and host.
func messagePointsReach(messages []memory.PayloadMessage) bool {
	return len(messages) == 0 || cachePointsReach(memory.NormalProvider(messages[0].Provider), messages[0].Host)
}

// geminiTailDeadzone is the length of a request's end, in tokens, that Gemini
// 4 is said to leave out of its cached prefix.
const geminiTailDeadzone = 2049

// geminiDeadzoneModel is false only when the chat's last answer told another
// model than a Gemini 4 one.
func geminiDeadzoneModel(usage *memory.MeasuredCacheUsage) bool {
	if usage == nil {
		return true
	}
	model := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(usage.ResponseModel)), "models/")
	return model == "" || strings.HasPrefix(model, "gemini-4-")
}

// injectedTokens roughly counts the tokens of the texts this answer adds: one
// for each character outside ASCII, a quarter for each ASCII one.
func (a injectAnswer) injectedTokens() int {
	texts := []string{a.Block}
	if t := a.Transport; t != nil && t.PDFText != "" {
		texts = []string{t.PDFText, t.RetainedText} // the block, in two parts
	}
	if a.Guide != nil {
		texts = append(texts, a.Guide.AfterMemory, a.Guide.BeforeReply)
	}
	ascii, other := 0, 0
	for _, text := range texts {
		for _, r := range text {
			if r < 0x80 {
				ascii++
			} else {
				other++
			}
		}
	}
	return other + ascii/4
}

func (a injectAnswer) assessCache(messages []memory.PayloadMessage, payload []store.TextPrint, placement memory.CachePlacement, o cacheObservation, near, bypass bool) (g cacheGuard) {
	g = cacheGuard{Verdict: "unknown", Reasons: []string{}, TotalMessages: o.total, LastCacheIndex: placement.LastCacheIndex, InsertionIndex: a.Placement.Index, ElapsedSeconds: o.elapsed, TTLGuardBypass: bypass, TTLWindow: o.ttlWindow, GuardWindow: o.guardWindow}
	defer func() { g.attribute(o, placement.MergeRisk) }()
	// The monitor is opt-in. Missing provider reports are distinct from zero hits.
	if len(messages) > 0 && messages[0].CacheMonitor {
		g.UsageStatus = "unreported"
		if usage := messages[0].CacheUsage; usage != nil && usage.CachedInputTokens != nil {
			g.MeasuredUsage = usage
			g.UsageStatus = "unattributed"
			// A request can only bring the usage of an answer already made:
			// this chat's previous delivery, or this one when it is replayed.
			if usage.DeliveryID > 0 && (usage.DeliveryID == a.DeliveryID || usage.DeliveryID == o.lastDelivery) {
				g.UsageStatus = "attributed"
				// only this chat's own answer has a cost to tell
				g.CacheCost = EstimateCacheCost(usage, messages[0].Provider, time.Now().UTC(), o.settings.CacheInputRatePer1M, o.settings.CacheOutputRatePer1M)
			}
		}
	}
	provider, host := "", ""
	if len(messages) > 0 {
		provider, host = memory.NormalProvider(messages[0].Provider), messages[0].Host
		if w := messages[0].WireDiff; w != nil && w.PrefixPct != nil {
			g.WirePrefixPct, g.FirstDiffRegion = w.PrefixPct, w.FirstDiffRegion
		}
	}
	g.CachePointCount = memory.CachePointCount(messages)
	g.InjectedTokensEst = a.injectedTokens()
	if a.CachePointShift != nil {
		g.Reasons = append(g.Reasons, "terminal_cache_point_shifted") // a note, no warning
	}
	points := cachePointsReach(provider, host)
	// A cache point is a promise only where the provider is known to get it. A
	// measured hit is of the answer before and is told apart (MeasuredUsage).
	if g.LastCacheIndex >= 0 && points && provider != "" {
		g.Verdict = "safe"
	}
	prevLastCache, lastCache := o.prevLastCache, g.LastCacheIndex
	if !points {
		// what neither request's cache points could have cached
		none := -1
		prevLastCache, lastCache = &none, none
	}
	if o.prefix == nil {
		if o.elapsed == nil {
			g.Reasons = append(g.Reasons, "cold_first_request")
		}
	} else {
		if o.prefix.Total > 0 && o.prefix.PrevTotal > 0 {
			// A provider caches by length, so a long static head outweighs
			// many short messages. Count messages only without lengths.
			pct := 100 * float64(o.prefix.Same) / float64(o.prefix.Total)
			if o.prefix.Chars > 0 {
				pct = 100 * float64(o.prefix.SameChars) / float64(o.prefix.Chars)
			}
			g.PrefixMatchPct = &pct
		}
		if o.prefix.Same < max(o.prefix.Total, o.prefix.PrevTotal) {
			i := o.prefix.Same
			g.FirstDiffIndex = &i
			stableEnd := o.prefix.PrevTotal
			if o.prevStableEnd != nil {
				stableEnd = *o.prevStableEnd
			}
			if prevLastCache != nil && *prevLastCache >= 0 {
				// The previous request cached up to its last cache point: only
				// a change inside that range breaks what it cached.
				if i <= *prevLastCache {
					if i < g.InsertionIndex {
						g.add("warn", "prefix_diverged_before_injection")
					}
					g.add("risk", "prefix_diverged_in_cached_range")
				}
			} else {
				// No earlier cache point, or a clock saved without one. Growth
				// after the previous request's stable part is a normal turn.
				if i < min(g.InsertionIndex, stableEnd) {
					g.add("warn", "prefix_diverged_before_injection")
				}
				if prevLastCache == nil && i <= min(lastCache, stableEnd-1) {
					g.add("risk", "prefix_diverged_in_cached_range")
				}
			}
		}
	}
	if near {
		g.add("warn", "ttl_near_expiry")
	}
	if bypass {
		g.Reasons = append(g.Reasons, "ttl_guard_bypass")
	}
	at := a.Placement.Index
	insert, tail, tailAt := a.inserts(), a.tail(), a.tailAt(messages)
	asUser := a.DeliveryRole == "user"
	if asUser {
		// User messages stay where they are put, but a neighbouring user
		// message with a cache point can be joined to them.
		if points && (insert && memory.AdjacentCachedUser(messages, at) || tail && memory.AdjacentCachedUser(messages, tailAt)) {
			g.add("warn", "non_hoist_adjacent_user_cache_risk")
		}
	} else if insert && memory.SystemHoistRisk(messages, at) ||
		tail && memory.SystemHoistRisk(messages, tailAt) {
		g.add("risk", "pocketrisu_system_hoisted")
	}
	if provider == "gemini" && g.InjectedTokensEst > geminiTailDeadzone && geminiDeadzoneModel(messages[0].CacheUsage) {
		// For the user's own budget choice; nothing is trimmed for it.
		g.Reasons = append(g.Reasons, "gemini_tail_deadzone_hint")
	}
	if tail && tailAt > memory.PrefillStart(messages) {
		// The guide goes after the prefill (an earlier plugin, or the explicit
		// end). Diagnostic only: it does not change the verdict.
		g.Reasons = append(g.Reasons, "tail_guide_after_prefill")
	}
	if g.LastCacheIndex < 0 {
		return g
	}
	if insert && points {
		if placement.AnchorBeforeCache && (a.Placement.Requested == "auto" || a.Placement.Requested == "after_anchor_marker") {
			g.Reasons = append(g.Reasons, "anchor_before_cache_point")
		}
		if at <= g.LastCacheIndex {
			g.add("risk", "explicit_before_cache_point")
		}
		// A merge that auto placement already avoided is not a warning.
		if placement.MergeRisk {
			if !placement.LeadingSystemMerge {
				g.add("risk", "prev_user_merge_risk")
			} else if !asUser { // a user message does not join the leading system
				g.add("risk", "leading_system_cache_merge")
			}
		}
		if placement.TerminalMerge {
			g.Reasons = append(g.Reasons, "terminal_cached_user_merge")
			if provider == "claude" && g.CachePointCount >= 2 {
				// the earlier cache points still hit
				g.Reasons = append(g.Reasons, "multi_cache_point_tail_only")
			}
		}
	}
	if tail && points {
		if tailAt <= g.LastCacheIndex { // the prefill itself has the cache point
			if !slices.Contains(g.Reasons, "explicit_before_cache_point") {
				g.add("risk", "explicit_before_cache_point")
			}
		} else if memory.SystemMergeTouchesCache(messages, tailAt, g.LastCacheIndex) {
			g.add("risk", "tail_guide_cached_user_merge")
		}
	}
	if a.Input != nil && points && rewriteTouchesCache(messages, payload, a.Input.From, g.LastCacheIndex) {
		g.add("risk", "input_rewrite_before_cache_point")
	}
	return g
}

func (g *cacheGuard) attribute(o cacheObservation, mergeRisk bool) {
	ac2 := slices.ContainsFunc(g.Reasons, func(reason string) bool {
		switch reason {
		case "explicit_before_cache_point", "leading_system_cache_merge", "tail_guide_cached_user_merge", "input_rewrite_before_cache_point", "pocketrisu_system_hoisted", "non_hoist_adjacent_user_cache_risk":
			return true
		case "prev_user_merge_risk":
			return mergeRisk
		}
		return false
	})
	// Normal growth also has a first difference; only a broken prefix is the host's.
	host := slices.Contains(g.Reasons, "prefix_diverged_before_injection") || slices.Contains(g.Reasons, "prefix_diverged_in_cached_range")
	switch {
	case slices.Contains(g.Reasons, "cold_first_request"):
		g.DiffActor = "cold"
	case o.ttlChanged:
		g.DiffActor = "ttl_window"
	case host && ac2:
		g.DiffActor = "host+ac2"
	case host:
		g.DiffActor = "host"
	case ac2:
		g.DiffActor = "ac2"
	case g.FirstDiffIndex == nil:
		g.DiffActor = "none"
	default:
		g.DiffActor = ""
	}
}

func (g *cacheGuard) add(verdict, reason string) {
	g.Reasons = append(g.Reasons, reason)
	if verdict == "risk" || g.Verdict != "risk" && g.Verdict != "unknown" {
		g.Verdict = verdict
	}
}

// The plugin looks for an exact user message first and then the latest
// message containing the input in the current turn. Without captured text,
// any eligible cached user that could contain it is a placement risk.
func rewriteTouchesCache(messages []memory.PayloadMessage, payload []store.TextPrint, from string, lastCache int) bool {
	if from == "" {
		return false
	}
	start, lastUser := rewriteUserRange(messages)
	length, hash := ingest.Fingerprint(from)
	possible := false
	latest := -1
	for i := start; i <= lastUser; i++ {
		if messages[i].Role != "user" {
			continue
		}
		if len(payload) != len(messages) {
			possible = possible || i <= lastCache
			continue
		}
		p := payload[i]
		if p.H == hash && p.Len == length || p.Text == from {
			return i <= lastCache
		}
		if strings.Contains(p.Text, from) {
			latest = i
		}
		if p.Text == "" && p.Len >= length && i <= lastCache {
			possible = true
		}
	}
	return possible || latest >= 0 && latest <= lastCache
}

func rewriteUserRange(messages []memory.PayloadMessage) (start, last int) {
	last = -1
	for i, m := range messages {
		if m.Role == "user" {
			last = i
		}
	}
	for start = max(0, last); start > 0 && messages[start-1].Role != "assistant"; start-- {
	}
	return start, last
}
