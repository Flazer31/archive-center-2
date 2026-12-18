package main

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"
)

type cacheGuard struct {
	Verdict        string   `json:"verdict"`
	Reasons        []string `json:"reasons"`
	PrefixMatchPct *float64 `json:"prefix_match_pct"`
	FirstDiffIndex *int     `json:"first_diff_index"`
	TotalMessages  int      `json:"total_messages"`
	LastCacheIndex int      `json:"last_cache_index"`
	InsertionIndex int      `json:"insertion_index"`
	ElapsedSeconds *float64 `json:"elapsed_seconds"`
	TTLGuardBypass bool     `json:"ttl_guard_bypass"`
}

type cacheObservation struct {
	prefix  *store.RequestPrefix
	elapsed *float64
	total   int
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
			return rewritePrints(tag, p, after)
		}
		if at := strings.LastIndex(p.Text, rw.From); at >= 0 {
			text := p.Text[:at] + rw.To + p.Text[at+len(rw.From):]
			n, h := ingest.Fingerprint(text)
			pair = rewritePrints(tag, p, store.TextPrint{Role: p.Role, Len: n, H: h, Text: text})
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

func (a injectAnswer) assessCache(messages []memory.PayloadMessage, payload []store.TextPrint, placement memory.CachePlacement, o cacheObservation, near, bypass bool) cacheGuard {
	g := cacheGuard{Verdict: "unknown", Reasons: []string{}, TotalMessages: o.total, LastCacheIndex: placement.LastCacheIndex, InsertionIndex: a.Placement.Index, ElapsedSeconds: o.elapsed, TTLGuardBypass: bypass}
	if g.LastCacheIndex >= 0 {
		g.Verdict = "safe"
	}
	if o.prefix == nil {
		if o.elapsed == nil {
			g.Reasons = append(g.Reasons, "cold_first_request")
		}
	} else {
		if o.prefix.Total > 0 && o.prefix.PrevTotal > 0 {
			pct := 100 * float64(o.prefix.Same) / float64(o.prefix.Total)
			g.PrefixMatchPct = &pct
		}
		if o.prefix.Same < max(o.prefix.Total, o.prefix.PrevTotal) {
			i := o.prefix.Same
			g.FirstDiffIndex = &i
			if i < g.InsertionIndex {
				g.add("warn", "prefix_diverged_before_injection")
			}
			if i <= g.LastCacheIndex {
				g.add("risk", "prefix_diverged_in_cached_range")
			}
		}
	}
	if near {
		g.add("warn", "ttl_near_expiry")
	}
	if bypass {
		g.Reasons = append(g.Reasons, "ttl_guard_bypass")
	}
	if g.LastCacheIndex < 0 {
		return g
	}
	at := a.Placement.Index
	insert := a.Block != "" || (a.Transport != nil && a.Transport.Mode == "provider_manager_pdf" && a.Transport.Status == "delegated") || (a.Guide != nil && a.Guide.AfterMemory != "")
	tail := a.Guide != nil && a.Guide.BeforeReply != ""
	if insert {
		if placement.AnchorBeforeCache && (a.Placement.Requested == "auto" || a.Placement.Requested == "after_anchor_marker") {
			g.Reasons = append(g.Reasons, "anchor_before_cache_point")
		}
		if at <= g.LastCacheIndex {
			g.add("risk", "explicit_before_cache_point")
		}
		if placement.MergeRisk || placement.MergeAvoided {
			if placement.LeadingSystemMerge {
				g.add("warn", "leading_system_cache_merge")
			} else {
				g.add("warn", "prev_user_merge_risk")
			}
		}
		if placement.MergeRisk {
			g.Verdict = "risk"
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
