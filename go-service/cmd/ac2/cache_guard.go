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
}

type cacheObservation struct {
	prefix        *store.RequestPrefix
	elapsed       *float64
	total         int
	ttlWindow     string
	guardWindow   string
	ttlChanged    bool
	settingsEpoch uint64
	prevLastCache *int // the previous request's last cache point; -1 = none, nil = unknown
	prevStableEnd *int // where the previous request's trailing parts begin
}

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
	for _, saved := range entries[max(0, len(entries)-injectionsKept):] {
		if saved.Chat == "" || saved.Started.IsZero() {
			continue
		}
		if i := slices.Index(h.order, saved.Chat); i >= 0 {
			h.order = slices.Delete(h.order, i, i+1)
		}
		h.order = append(h.order, saved.Chat)
		h.chats[saved.Chat] = &chatRequestHistory{
			started: saved.Started, ttlWindow: saved.TTLWindow, lastCache: cloneInt(saved.LastCacheIndex),
			payload: cachePayload(saved.Payload, nil, nil, rewriteFingerprint{}),
		}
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
			entries = append(entries, cacheClockEntry{chat, entry.started, entry.ttlWindow, slices.Clone(entry.payload), cloneInt(entry.lastCache)})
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
	} else if m := placement.Messages[0]; m.Host != "" || m.Provider != "" || m.CacheMonitor || m.CacheUsage != nil {
		// Diagnostics are observations, not placement inputs or replay identity.
		placement.Messages = slices.Clone(placement.Messages)
		for i := range placement.Messages {
			m := &placement.Messages[i]
			m.Host, m.Provider, m.CacheMonitor, m.CacheUsage = "", "", false, nil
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

func (a injectAnswer) assessCache(messages []memory.PayloadMessage, payload []store.TextPrint, placement memory.CachePlacement, o cacheObservation, near, bypass bool) (g cacheGuard) {
	g = cacheGuard{Verdict: "unknown", Reasons: []string{}, TotalMessages: o.total, LastCacheIndex: placement.LastCacheIndex, InsertionIndex: a.Placement.Index, ElapsedSeconds: o.elapsed, TTLGuardBypass: bypass, TTLWindow: o.ttlWindow, GuardWindow: o.guardWindow}
	defer func() { g.attribute(o, placement.MergeRisk) }()
	// The monitor is opt-in. Missing provider reports are distinct from zero hits.
	if len(messages) > 0 && messages[0].CacheMonitor {
		g.UsageStatus = "unreported"
		if usage := messages[0].CacheUsage; usage != nil && usage.CachedInputTokens != nil {
			g.MeasuredUsage = usage
			g.UsageStatus = "unattributed"
			if usage.DeliveryID > 0 && usage.DeliveryID == a.DeliveryID {
				g.UsageStatus = "attributed"
			}
		}
	}
	if g.LastCacheIndex >= 0 {
		g.Verdict = "safe"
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
			if o.prevLastCache != nil && *o.prevLastCache >= 0 {
				// The previous request cached up to its last cache point: only
				// a change inside that range breaks what it cached.
				if i <= *o.prevLastCache {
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
				if o.prevLastCache == nil && i <= min(g.LastCacheIndex, stableEnd-1) {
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
	insert := a.Block != "" || (a.Transport != nil && a.Transport.Mode == "provider_manager_pdf" && a.Transport.Status == "delegated") || (a.Guide != nil && a.Guide.AfterMemory != "")
	tail := a.Guide != nil && a.Guide.BeforeReply != ""
	if insert && memory.SystemHoistRisk(messages, at) ||
		tail && memory.SystemHoistRisk(messages, len(messages)) {
		g.add("risk", "pocketrisu_system_hoisted")
	}
	if g.LastCacheIndex < 0 {
		return g
	}
	if insert {
		if placement.AnchorBeforeCache && (a.Placement.Requested == "auto" || a.Placement.Requested == "after_anchor_marker") {
			g.Reasons = append(g.Reasons, "anchor_before_cache_point")
		}
		if at <= g.LastCacheIndex {
			g.add("risk", "explicit_before_cache_point")
		}
		// A merge that auto placement already avoided is not a warning.
		if placement.MergeRisk {
			if placement.LeadingSystemMerge {
				g.add("risk", "leading_system_cache_merge")
			} else {
				g.add("risk", "prev_user_merge_risk")
			}
		}
		if placement.TerminalMerge {
			g.Reasons = append(g.Reasons, "terminal_cached_user_merge")
		}
	}
	if tail && memory.SystemMergeTouchesCache(messages, len(messages), g.LastCacheIndex) {
		g.add("risk", "tail_guide_cached_user_merge")
	}
	if a.Input != nil && rewriteTouchesCache(messages, payload, a.Input.From, g.LastCacheIndex) {
		g.add("risk", "input_rewrite_before_cache_point")
	}
	return g
}

func (g *cacheGuard) attribute(o cacheObservation, mergeRisk bool) {
	ac2 := slices.ContainsFunc(g.Reasons, func(reason string) bool {
		switch reason {
		case "explicit_before_cache_point", "leading_system_cache_merge", "tail_guide_cached_user_merge", "input_rewrite_before_cache_point", "pocketrisu_system_hoisted":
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
