package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func TestWave2B2PocketRisuHoistDiagnostic(t *testing.T) {
	for _, provider := range []string{"Claude", "Gemini"} {
		messages := []memory.PayloadMessage{{Role: "system", Host: "PocketRisu", Provider: provider, CachePoint: true}, {Role: "user"}, {Role: "assistant"}}
		p, check := memory.ResolveCachePlacement(messages, "end", "")
		a := injectAnswer{Delivery: store.Delivery{Block: "memory"}, Placement: p, DeliveryID: 42}
		g := a.assessCache(messages, nil, check, cacheObservation{}, false, false)
		if p.Index != len(messages) || g.Verdict != "risk" || !slices.Contains(g.Reasons, "pocketrisu_system_hoisted") || g.UsageStatus != "" {
			t.Fatalf("%s: placement=%+v diagnostic=%+v", provider, p, g)
		}
		messages[0].CacheMonitor = true
		g = a.assessCache(messages, nil, check, cacheObservation{}, false, false)
		if g.UsageStatus != "unreported" {
			t.Fatal(g)
		}
		zero := 0
		messages[0].CacheUsage = &memory.MeasuredCacheUsage{CachedInputTokens: &zero, DeliveryID: 41}
		g = a.assessCache(messages, nil, check, cacheObservation{}, false, false)
		if g.UsageStatus != "unattributed" {
			t.Fatal(g)
		}
		messages[0].CacheUsage.DeliveryID = 42
		g = a.assessCache(messages, nil, check, cacheObservation{}, false, false)
		if g.UsageStatus != "attributed" || g.MeasuredUsage == nil || *g.MeasuredUsage.CachedInputTokens != 0 {
			t.Fatal(g)
		}
		pct := 40.0
		messages[0].WireDiff = &memory.WireDiff{PrefixPct: &pct, FirstDiffRegion: "ac2_memory"}
		clean := slices.Clone(messages)
		clean[0].WireDiff = nil
		clean[0].Host, clean[0].Provider, clean[0].CacheMonitor, clean[0].CacheUsage = "", "", false, nil
		observedKey := replayRequestKey("input", nil, replayPlacement{Messages: messages}, nil, rewriteFingerprint{})
		cleanKey := replayRequestKey("input", nil, replayPlacement{Messages: clean}, nil, rewriteFingerprint{})
		if observedKey != cleanKey {
			t.Fatal("diagnostic metadata changed request replay identity")
		}
		messages[0].CachePoint = nil
		p, check = memory.ResolveCachePlacement(messages, "end", "")
		a.Placement = p
		g = a.assessCache(messages, nil, check, cacheObservation{}, false, false)
		if g.Verdict != "risk" || !slices.Contains(g.Reasons, "pocketrisu_system_hoisted") {
			t.Fatalf("implicit-prefix cache hoist was missed: %+v", g)
		}
	}
}

func cachePrint(role, text string) store.TextPrint {
	n, h := ingest.Fingerprint(text)
	return store.TextPrint{Role: role, H: h, Len: n, Text: text}
}

func TestCacheGuardHandedBackPrefixAndClock(t *testing.T) {
	h := &requestHistory{}
	start := time.Unix(500, 0)
	original := []store.TextPrint{cachePrint("system", "preset"), cachePrint("user", "original")}
	entry, cold := h.begin("chat", original, nil, start)
	if cold.prefix != nil || cold.elapsed != nil || entry.payload[0].Text != "" || entry.payload[1].Text != "" {
		t.Fatalf("cold request retained raw text or had history: %+v", cold)
	}
	held := cachePrint("system", "AC2 block")
	rw := cachePrint("user", "rewritten")
	back := []string{held.H, rewritePrint + rw.H + ":" + original[1].H}
	_, replay := h.begin("chat", []store.TextPrint{original[0], held, rw}, back, start.Add(220*time.Second))
	if replay.prefix == nil || replay.prefix.Same != len(original) || replay.total != 2 {
		t.Fatalf("handed-back block and rewrite contaminated the prefix: %+v", replay.prefix)
	}
	_, fresh := h.begin("chat", original, nil, start.Add(230*time.Second))
	if fresh.prefix.Same != 2 || *fresh.elapsed != 230 || !fresh.nearExpiry(store.CacheTTLSettings{Guard: 210, Window: 300}) {
		t.Fatalf("handed-back request changed baseline: %+v, elapsed=%v", fresh.prefix, *fresh.elapsed)
	}
}

func TestCacheGuardPersistentClock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache-clock.json")
	var h requestHistory
	if err := h.AttachClockFile(path); err != nil {
		t.Fatal(err)
	}
	start := time.Unix(500, 123)
	payload := []store.TextPrint{cachePrint("system", "private preset"), cachePrint("user", "private input")}
	h.begin("chat", payload, nil, start, "5m")
	for i := 0; i < injectionsKept; i++ {
		h.begin(fmt.Sprint(i), payload, nil, start, "5m")
		if i == 0 {
			h.begin("chat", payload, []string{"retry"}, start.Add(time.Second), "5m")
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []cacheClockEntry
	if err := json.Unmarshal(data, &rows); err != nil || len(rows) != injectionsKept {
		t.Fatalf("clock length=%d: %v", len(rows), err)
	}
	if strings.Contains(string(data), "private") || strings.Contains(string(data), `"text"`) {
		t.Fatal("raw text in cache clock")
	}
	var restarted requestHistory
	if err := restarted.AttachClockFile(path); err != nil {
		t.Fatal(err)
	}
	if restarted.chats["0"] != nil || restarted.chats["chat"] == nil {
		t.Fatal("LRU eviction was not preserved")
	}
	_, seen := restarted.begin("chat", payload, nil, start.Add(245*time.Second), "5m")
	g := (injectAnswer{}).assessCache(nil, nil, memory.CachePlacement{LastCacheIndex: -1}, seen, false, false)
	if g.ElapsedSeconds == nil || *g.ElapsedSeconds != 245 || g.PrefixMatchPct == nil || *g.PrefixMatchPct != 100 ||
		g.DiffActor != "none" || g.TTLWindow != "5m" {
		t.Fatalf("restored diagnostics: %+v", g)
	}
	_, seen = restarted.begin("chat", payload, nil, start.Add(250*time.Second), "1h")
	g = (injectAnswer{}).assessCache(nil, nil, memory.CachePlacement{LastCacheIndex: -1}, seen, false, false)
	if g.DiffActor != "ttl_window" || g.TTLWindow != "1h" {
		t.Fatalf("changed cache window: %+v", g)
	}
}

// 2.2 M-96: a start written while the system clock was ahead is no baseline.
func TestCacheGuardDropsFutureClock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache-clock.json")
	now := time.Now()
	payload := []store.TextPrint{cachePrint("user", "input")}
	entry := func(chat string, started time.Time) cacheClockEntry {
		return cacheClockEntry{Chat: chat, Started: started, TTLWindow: "5m", Payload: payload}
	}
	data, err := json.Marshal([]cacheClockEntry{entry("future", now.Add(24*time.Hour)), entry("skewed", now.Add(2*time.Second)), entry("past", now.Add(-time.Minute))})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var h requestHistory
	if err := h.AttachClockFile(path); err != nil {
		t.Fatal(err)
	}
	if h.chats["future"] != nil || h.chats["skewed"] == nil || h.chats["past"] == nil || len(h.order) != 2 {
		t.Fatalf("loaded chats: %v", h.order)
	}
	// one that is in memory all the same (the clock went back after the load)
	h.chats["future"] = &chatRequestHistory{started: now.Add(24 * time.Hour), ttlWindow: "5m", payload: payload}
	if _, first := h.begin("future", payload, nil, now, "5m"); first.elapsed != nil || first.prefix != nil || first.ttlChanged {
		t.Fatalf("a future start was compared: %+v", first)
	}
	if _, next := h.begin("future", payload, nil, now.Add(10*time.Second), "5m"); next.elapsed == nil || *next.elapsed != 10 || next.prefix == nil {
		t.Fatalf("the baseline was not replaced: %+v", next)
	}
	// an older request that finishes late keeps the newer one's baseline
	if _, late := h.begin("future", payload, nil, now.Add(-time.Minute), "5m"); late.prefix == nil || !h.chats["future"].started.Equal(now.Add(10*time.Second)) {
		t.Fatalf("an overlapping request dropped the baseline: %+v", late)
	}
}

// 2.2 M-96: a full reset takes the clock file too, so a restart does not
// bring the old chats' baselines back; the next request writes a new one.
func TestCacheGuardClearRemovesClockFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache-clock.json")
	var h requestHistory
	if err := h.clear(); err != nil {
		t.Fatalf("without a clock file: %v", err)
	}
	if err := h.AttachClockFile(path); err != nil {
		t.Fatal(err)
	}
	payload := []store.TextPrint{cachePrint("user", "input")}
	for range 2 { // the same content is written again after a reset
		h.begin("chat", payload, nil, time.Unix(500, 0), "5m")
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		if err := h.clear(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) || len(h.chats) != 0 || len(h.order) != 0 {
			t.Fatalf("after the reset: file %v, chats %d", err, len(h.chats))
		}
	}
	if err := h.clear(); err != nil {
		t.Fatalf("a missing file is no failure: %v", err)
	}
	var restarted requestHistory
	if err := restarted.AttachClockFile(path); err != nil || len(restarted.chats) != 0 {
		t.Fatalf("restart after a reset: %d chats, %v", len(restarted.chats), err)
	}
}

func TestCacheGuardTTLWindow(t *testing.T) {
	for _, tc := range []struct {
		configured int
		explicit   string
		want       string
	}{
		{0, "", ""}, {300, "", "5m"}, {3600, "", "1h"}, {600, "", "10m"}, {120, "", "2m"}, {7200, "", "120m"}, {121, "", "121s"},
		{300, "1h", "1h"}, {3600, "5m", "5m"},
	} {
		msgs := []memory.PayloadMessage{{CacheControl: map[string]any{"ttl": tc.explicit}}}
		if got := cacheTTLWindow(msgs, store.CacheTTLSettings{Window: tc.configured}); got != tc.want {
			t.Errorf("configured %d, explicit %q: got %q, want %q", tc.configured, tc.explicit, got, tc.want)
		}
	}
}

func TestCacheGuardClockUnchangedAndGuardWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clock.json")
	var h requestHistory
	if err := h.AttachClockFile(path); err != nil {
		t.Fatal(err)
	}
	start := time.Unix(500, 0)
	payload := []store.TextPrint{cachePrint("user", "first")}
	h.begin("chat", payload, nil, start, "1h")
	stamp := time.Unix(600, 0)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	_, seen := h.begin("chat", payload, []string{"retry"}, start.Add(time.Second), "1h")
	info, err := os.Stat(path)
	if err != nil || !info.ModTime().Equal(stamp) {
		t.Fatalf("unchanged clock rewritten: %v, %v", info, err)
	}
	seen.guardWindow = "2m"
	guard := (injectAnswer{}).assessCache(nil, nil, memory.CachePlacement{LastCacheIndex: -1}, seen, false, false)
	if guard.TTLWindow != "1h" || guard.GuardWindow != "2m" {
		t.Fatalf("TTL labels: %+v", guard)
	}
}

func TestCacheGuardSaveDoesNotHoldHistoryMutex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clock.json")
	var h requestHistory
	if err := h.AttachClockFile(path); err != nil {
		t.Fatal(err)
	}
	h.saveMu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.begin("chat", []store.TextPrint{cachePrint("user", "request")}, nil, time.Unix(500, 0), "5m")
	}()
	deadline := time.Now().Add(2 * time.Second)
	updated := false
	for time.Now().Before(deadline) {
		if h.mu.TryLock() {
			updated = h.chats["chat"] != nil
			h.mu.Unlock()
		}
		if updated {
			break
		}
		time.Sleep(time.Millisecond)
	}
	h.saveMu.Unlock()
	<-done
	if !updated {
		t.Fatal("history mutex remained locked while file save was blocked")
	}
}

func TestCacheGuardDiffActor(t *testing.T) {
	for _, tc := range []struct {
		want                            string
		prefix                          *store.RequestPrefix
		insert, mergeRisk, mergeAvoided bool
	}{
		{"cold", nil, false, false, false},
		{"none", &store.RequestPrefix{Same: 3, Total: 3, PrevTotal: 3}, false, false, false},
		{"host", &store.RequestPrefix{Same: 0, Total: 3, PrevTotal: 3}, false, false, false},
		{"ac2", &store.RequestPrefix{Same: 3, Total: 3, PrevTotal: 3}, true, true, false},
		{"host+ac2", &store.RequestPrefix{Same: 0, Total: 3, PrevTotal: 3}, true, true, false},
		{"none", &store.RequestPrefix{Same: 3, Total: 3, PrevTotal: 3}, true, false, true},
	} {
		ans := injectAnswer{Placement: memory.Placement{Index: 2}}
		if tc.insert {
			ans.Block = "memory"
		}
		g := ans.assessCache(nil, nil, memory.CachePlacement{LastCacheIndex: 1, MergeRisk: tc.mergeRisk, MergeAvoided: tc.mergeAvoided},
			cacheObservation{prefix: tc.prefix, total: 3}, false, false)
		if g.DiffActor != tc.want {
			t.Errorf("got %+v, want actor %q", g, tc.want)
		}
	}
}

// cacheMsg is one message of a prefix fixture: its text and its cache point.
type cacheMsg struct {
	role, text string
	cache      bool
}

// cacheTurn sends one main request through the history and the placement as
// injectHandler does, and assesses it with a memory block to insert.
func cacheTurn(h *requestHistory, at time.Time, msgs ...cacheMsg) cacheGuard {
	return cacheTurnAnchored(h, at, -1, msgs...)
}

// cacheTurnAnchored is cacheTurn with the anchor marker in message anchor
// (-1 = none).
func cacheTurnAnchored(h *requestHistory, at time.Time, anchor int, msgs ...cacheMsg) cacheGuard {
	var payload []store.TextPrint
	var place []memory.PayloadMessage
	for i, m := range msgs {
		payload = append(payload, cachePrint(m.role, m.text))
		place = append(place, memory.PayloadMessage{Role: m.role, CachePoint: m.cache, Marker: i == anchor})
	}
	place[0].Provider = "claude" // a cache point is a promise only for a known provider (2.2)
	last := memory.LastCacheIndex(place)
	_, seen := h.beginWithCache("chat", payload, nil, at, &last, "5m")
	p, check := memory.ResolveCachePlacement(place, "auto", "<anchor>")
	a := injectAnswer{Delivery: store.Delivery{Block: "memory"}, Placement: p}
	return a.assessCache(place, payload, check, seen, false, false)
}

func wantCacheGuard(t *testing.T, g cacheGuard, verdict, actor string, reasons ...string) {
	t.Helper()
	if g.Verdict != verdict || g.DiffActor != actor || !slices.Equal(g.Reasons, reasons) {
		t.Fatalf("got verdict=%s actor=%q reasons=%v (insertion %d), want %s %q %v",
			g.Verdict, g.DiffActor, g.Reasons, g.InsertionIndex, verdict, actor, reasons)
	}
}

const (
	divergedBefore = "prefix_diverged_before_injection"
	divergedCached = "prefix_diverged_in_cached_range"
)

var cacheBigSystem = strings.Repeat("rule", 10000)

func TestCacheGuardPrefixPctByChars(t *testing.T) {
	prev := []store.TextPrint{cachePrint("system", strings.Repeat("s", 30000)), cachePrint("assistant", strings.Repeat("h", 10000))}
	cur := slices.Clone(prev)
	for i := range 8 {
		prev = append(prev, cachePrint("user", strings.Repeat("a", 249)+fmt.Sprint(i)))
		cur = append(cur, cachePrint("user", strings.Repeat("b", 249)+fmt.Sprint(i)))
	}
	pct := func(p store.RequestPrefix) float64 {
		g := (injectAnswer{}).assessCache(nil, nil, memory.CachePlacement{LastCacheIndex: -1}, cacheObservation{prefix: &p, total: p.Total}, false, false)
		return *g.PrefixMatchPct
	}
	p := store.ComparePrefix(prev, cur)
	if p.Same != 2 || p.Total != 10 || p.SameChars != 40000 || p.Chars != 42000 {
		t.Fatalf("fixture: %+v", p)
	}
	if got := pct(p); got < 95.23 || got > 95.24 {
		t.Fatalf("weighted match = %v, want about 95.24", got)
	}
	if got := pct(store.RequestPrefix{Same: 2, Total: 10, PrevTotal: 10}); got != 20 {
		t.Fatalf("without lengths = %v, want the message count's 20", got)
	}
}

func TestCacheGuardAppendOnlyMovingCachePoint(t *testing.T) {
	var h requestHistory
	start := time.Unix(500, 0)
	sys := cacheMsg{"system", cacheBigSystem, true}
	phi, prefill := cacheMsg{"system", "post history", false}, cacheMsg{"assistant", "prefill", false}
	first := cacheTurn(&h, start, sys, cacheMsg{"user", "u1", false}, cacheMsg{"assistant", "a1", true}, cacheMsg{"user", "u2", false}, phi, prefill)
	if first.LastCacheIndex != 2 {
		t.Fatalf("fixture: %+v", first)
	}
	g := cacheTurn(&h, start.Add(time.Minute), sys, cacheMsg{"user", "u1", false}, cacheMsg{"assistant", "a1", false}, cacheMsg{"user", "u2", false},
		cacheMsg{"assistant", "a2", true}, cacheMsg{"user", "u3", false}, phi, prefill)
	if g.LastCacheIndex != 4 || g.InsertionIndex != 5 || *g.FirstDiffIndex != 4 || *g.PrefixMatchPct <= 90 {
		t.Fatalf("append-only turn: %+v, match %v", g, *g.PrefixMatchPct)
	}
	wantCacheGuard(t, g, "safe", "")
}

func TestCacheGuardChangeAfterPreviousCachePoint(t *testing.T) {
	var h requestHistory
	start := time.Unix(500, 0)
	// the cached start of each turn and its changing fourth message
	turn := func(at int, dyn string, dynCached bool, rest ...cacheMsg) cacheGuard {
		head := []cacheMsg{{"system", cacheBigSystem, true}, {"user", "u1", false}, {"assistant", "a1", true}, {"system", dyn, dynCached}, {"user", "u2", false}}
		return cacheTurn(&h, start.Add(time.Duration(at)*time.Minute), append(head, rest...)...)
	}
	more := []cacheMsg{{"assistant", "a2", false}, {"user", "u3", false}}
	turn(0, "dyn1", false)
	g := turn(1, "dyn2", false, more...)
	if g.LastCacheIndex != 2 || g.InsertionIndex != 6 || *g.FirstDiffIndex != 3 || *g.PrefixMatchPct <= 90 {
		t.Fatalf("uncached change: %+v", g)
	}
	wantCacheGuard(t, g, "safe", "")
	// the cache point moves onto the changing message: writing it breaks
	// nothing yet, the next change does
	wantCacheGuard(t, turn(2, "dyn3", true, more...), "safe", "")
	wantCacheGuard(t, turn(3, "dyn4", true, more...), "risk", "host", divergedBefore, divergedCached)
}

func TestCacheGuardBreakInsideCachedRange(t *testing.T) {
	var h requestHistory
	start := time.Unix(500, 0)
	msgs := []cacheMsg{{"system", cacheBigSystem, true}, {"user", "u1", false}, {"assistant", "a1", true}, {"user", "u2", false}}
	cacheTurn(&h, start, msgs...)
	msgs[0].text = "changed"
	g := cacheTurn(&h, start.Add(time.Minute), msgs...)
	if *g.PrefixMatchPct != 0 {
		t.Fatalf("match = %v", *g.PrefixMatchPct)
	}
	wantCacheGuard(t, g, "risk", "host", divergedBefore, divergedCached)
}

func TestCacheGuardImplicitPrefix(t *testing.T) {
	var h requestHistory
	start := time.Unix(500, 0)
	phi := cacheMsg{"system", "post history", false}
	cacheTurn(&h, start, cacheMsg{"system", cacheBigSystem, false}, cacheMsg{"user", "u1", false}, phi)
	next := []cacheMsg{{"system", cacheBigSystem, false}, {"user", "u1", false}, {"assistant", "a1", false}, {"user", "u2", false}, phi}
	// without a cache point the verdict stays unknown; the reasons tell
	g := cacheTurn(&h, start.Add(time.Minute), next...)
	if *g.FirstDiffIndex != 2 {
		t.Fatalf("fixture: %+v", g)
	}
	wantCacheGuard(t, g, "unknown", "")
	next[0].text = "changed"
	wantCacheGuard(t, cacheTurn(&h, start.Add(2*time.Minute), next...), "unknown", "host", divergedBefore)
}

func TestCacheGuardAvoidedMergeIsSafe(t *testing.T) {
	for name, tc := range map[string]struct {
		anchor int
		msgs   []cacheMsg
	}{
		// past a reply in the conversation, never past a trailing prefill
		"leading system": {-1, []cacheMsg{{"system", "preset", true}, {"user", "u1", false}, {"assistant", "prefill", false}}},
		"cached user":    {1, []cacheMsg{{"system", "preset", false}, {"user", "u1", true}, {"assistant", "a1", false}, {"user", "u2", false}}},
	} {
		t.Run(name, func(t *testing.T) {
			var place []memory.PayloadMessage
			for i, m := range tc.msgs {
				place = append(place, memory.PayloadMessage{Role: m.role, CachePoint: m.cache, Marker: i == tc.anchor})
			}
			if _, check := memory.ResolveCachePlacement(place, "auto", "<anchor>"); !check.MergeAvoided || check.MergeRisk {
				t.Fatalf("fixture does not avoid a merge: %+v", check)
			}
			var h requestHistory
			cacheTurnAnchored(&h, time.Unix(500, 0), tc.anchor, tc.msgs...)
			wantCacheGuard(t, cacheTurnAnchored(&h, time.Unix(560, 0), tc.anchor, tc.msgs...), "safe", "none")
		})
	}
}

// 2.2 M-144: an avoided merge says nothing, while a prefix that really broke
// is still told on its own; neither hides the other.
func TestCacheGuardAvoidedMergeAndDivergenceAreIndependent(t *testing.T) {
	msgs := []cacheMsg{{"system", "preset", false}, {"user", "u1", true}, {"assistant", "a1", false}, {"user", "u2", false}}
	merges := []string{"prev_user_merge_risk", "leading_system_cache_merge", "terminal_cached_user_merge"}
	noMerge := func(g cacheGuard) {
		t.Helper()
		if slices.ContainsFunc(g.Reasons, func(r string) bool { return slices.Contains(merges, r) }) {
			t.Fatalf("an avoided merge was reported: %v", g.Reasons)
		}
		if g.InsertionIndex != 3 {
			t.Fatalf("the merge was not avoided: insertion %d", g.InsertionIndex)
		}
	}
	var h requestHistory
	noMerge(cacheTurnAnchored(&h, time.Unix(500, 0), 1, msgs...))
	same := cacheTurnAnchored(&h, time.Unix(530, 0), 1, msgs...)
	noMerge(same)
	wantCacheGuard(t, same, "safe", "none")
	msgs[0].text = "changed preset"
	broken := cacheTurnAnchored(&h, time.Unix(560, 0), 1, msgs...)
	noMerge(broken)
	wantCacheGuard(t, broken, "risk", "host", divergedBefore, divergedCached)
}

// 2.2 B1: a merge only a trailing prefill could avoid stays reported; the
// memory never goes after the prefill.
func TestCacheGuardPrefillMergeStaysReported(t *testing.T) {
	msgs := []cacheMsg{{"system", "preset", false}, {"user", "u1", true}, {"assistant", "prefill", false}}
	var h requestHistory
	cacheTurn(&h, time.Unix(500, 0), msgs...)
	g := cacheTurn(&h, time.Unix(560, 0), msgs...)
	if g.InsertionIndex != 2 {
		t.Fatalf("insertion %d, want 2 (before the prefill)", g.InsertionIndex)
	}
	wantCacheGuard(t, g, "risk", "ac2", "prev_user_merge_risk", "terminal_cached_user_merge")
}

// 2.2 B1: guide.before_reply goes to the request's end, so after a prefill;
// that is told without changing the verdict, and its merges stay judged.
func TestCacheGuardTailGuideAfterPrefill(t *testing.T) {
	const reason = "tail_guide_after_prefill"
	prefilled := []memory.PayloadMessage{{Role: "system", CachePoint: true, Provider: "claude"}, {Role: "user"}, {Role: "assistant"}}
	assess := func(messages []memory.PayloadMessage, guide *narrGuide) cacheGuard {
		p, check := memory.ResolveCachePlacement(messages, "auto", "")
		return injectAnswer{Placement: p, Guide: guide}.assessCache(messages, nil, check, cacheObservation{}, false, false)
	}
	tail := &narrGuide{BeforeReply: "guide"}
	if g := assess(prefilled, tail); !slices.Contains(g.Reasons, reason) || g.Verdict != "safe" {
		t.Fatalf("prefill: %+v", g)
	}
	if g := assess(prefilled, nil); slices.Contains(g.Reasons, reason) {
		t.Fatalf("without a guide: %+v", g)
	}
	cachedUser := []memory.PayloadMessage{{Role: "system"}, {Role: "user", CachePoint: true}}
	if g := assess(cachedUser, tail); slices.Contains(g.Reasons, reason) || !slices.Contains(g.Reasons, "tail_guide_cached_user_merge") {
		t.Fatalf("without a prefill: %+v", g)
	}
	implicit := []memory.PayloadMessage{{Role: "system"}, {Role: "user"}, {Role: "assistant"}}
	if g := assess(implicit, tail); !slices.Contains(g.Reasons, reason) || g.Verdict != "unknown" {
		t.Fatalf("without a cache point: %+v", g)
	}
}

func TestCacheGuardClockKeepsLastCacheIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache-clock.json")
	start := time.Unix(500, 0)
	sys, u1 := cacheMsg{"system", cacheBigSystem, true}, cacheMsg{"user", "u1", false}
	grown := []cacheMsg{sys, u1, {"assistant", "a1", true}, {"user", "u2", false}}
	restart := func() *requestHistory {
		t.Helper()
		var h requestHistory
		if err := h.AttachClockFile(path); err != nil {
			t.Fatal(err)
		}
		return &h
	}
	for _, want := range []int{-1, 0} {
		first := sys
		first.cache = want == 0
		cacheTurn(restart(), start, first, u1)
		got := restart().chats["chat"].lastCache
		if got == nil || *got != want {
			t.Fatalf("restored last cache = %v, want %d", got, want)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// a clock of an earlier version has no such field
	var rows []map[string]any
	if err := json.Unmarshal(data, &rows); err != nil || len(rows) != 1 {
		t.Fatalf("clock rows %d: %v", len(rows), err)
	}
	if _, ok := rows[0]["last_cache_index"]; !ok {
		t.Fatal("the clock has no last_cache_index")
	}
	delete(rows[0], "last_cache_index")
	if data, err = json.Marshal(rows); err != nil {
		t.Fatal(err)
	}
	old := func() *requestHistory {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		h := restart()
		if h.chats["chat"].lastCache != nil {
			t.Fatal("an older clock must leave the cache point unknown")
		}
		return h
	}
	wantCacheGuard(t, cacheTurn(old(), start.Add(time.Minute), grown...), "safe", "")
	changed := slices.Clone(grown)
	changed[0].text = "changed"
	wantCacheGuard(t, cacheTurn(old(), start.Add(time.Minute), changed...), "risk", "host", divergedBefore, divergedCached)
}

func TestCacheGuardHandedBackPartialRewrite(t *testing.T) {
	msgs := []memory.PayloadMessage{{Role: "user"}}
	original := cachePrint("user", "scene prefix: old input")
	rewritten := cachePrint("user", "scene prefix: new input")
	remembered := rememberRewrite(&inputRewrite{From: "old input", To: "new input"}, msgs, []store.TextPrint{original})
	newPrelude := cachePrint("system", "new prelude")
	got := cachePayload([]store.TextPrint{newPrelude, rewritten}, []string{remembered.tag}, nil, remembered)
	if len(got) != 2 || got[1].H != original.H || got[1].Text != "" {
		t.Fatalf("partial rewrite restoration retained text or misread its shifted index: %+v", got)
	}
}

func TestCacheGuardReplayRequestKey(t *testing.T) {
	payload := []store.TextPrint{
		cachePrint("assistant", "Wrapped reply from the previous turn"),
		cachePrint("user", "scene prefix: old input"),
	}
	placement := replayPlacement{Mode: "auto", Anchor: "anchor", Transport: "text", Messages: []memory.PayloadMessage{
		{Role: "assistant", CacheControl: map[string]any{"type": "ephemeral", "ttl": "5m"}},
		{Role: "user"},
	}}
	rewrite := rememberRewrite(&inputRewrite{From: "old input", To: "new input"}, placement.Messages, payload)
	want := replayRequestKey("old input", payload, placement, nil, rewriteFingerprint{})
	rewritten := []store.TextPrint{payload[0], cachePrint("user", "scene prefix: new input")}
	if got := replayRequestKey("old input", rewritten, placement, []string{rewrite.tag}, rewrite); got != want {
		t.Fatal("verified wrapped rewrite changed the request key")
	}
	if got := replayRequestKey("old input", rewritten, placement, []string{"rw:unverified"}, rewrite); got == want {
		t.Fatal("unverified rewrite restored the original request key")
	}
	for _, tc := range []struct {
		name   string
		change func([]store.TextPrint, *replayPlacement)
	}{
		{"reordered rows", func(p []store.TextPrint, _ *replayPlacement) { p[0], p[1] = p[1], p[0] }},
		{"text availability", func(p []store.TextPrint, _ *replayPlacement) { p[0].Text = "" }},
		{"text despite identical fingerprint", func(p []store.TextPrint, _ *replayPlacement) { p[0].Text = "different history" }},
		{"role", func(p []store.TextPrint, _ *replayPlacement) { p[0].Role = "system" }},
		{"anchor marker", func(_ []store.TextPrint, p *replayPlacement) { p.Messages[0].Marker = true }},
		{"cache marker", func(_ []store.TextPrint, p *replayPlacement) { p.Messages[1].IsCache = true }},
		{"cache control", func(_ []store.TextPrint, p *replayPlacement) { p.Messages[0].CacheControl = nil }},
		{"placement role", func(_ []store.TextPrint, p *replayPlacement) { p.Messages[1].Role = "assistant" }},
		{"placement setting", func(_ []store.TextPrint, p *replayPlacement) { p.Mode = "end" }},
		{"TTL settings", func(_ []store.TextPrint, p *replayPlacement) { p.TTL.Guard = 210 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, place := slices.Clone(payload), placement
			place.Messages = slices.Clone(placement.Messages)
			tc.change(p, &place)
			if got := replayRequestKey("old input", p, place, nil, rewriteFingerprint{}); got == want {
				t.Fatal("changed request shared the key")
			}
		})
	}
	normalized := slices.Clone(payload)
	normalized[0].Text = "  Wrapped\nreply from the previous turn "
	if got := replayRequestKey("old input", normalized, placement, nil, rewriteFingerprint{}); got != want {
		t.Fatal("equivalent window text changed the key")
	}
	ttl := store.CacheTTLSettings{Guard: 210, Window: 300}
	placement.TTL = ttl
	keyAt := func(elapsed float64) string {
		seen := cacheObservation{elapsed: &elapsed}
		if seen.nearExpiry(ttl) != (elapsed == 250) {
			t.Fatal("fixture did not change TTL bypass")
		}
		return replayRequestKey("old input", payload, placement, nil, rewriteFingerprint{})
	}
	if keyAt(250) != keyAt(1) {
		t.Fatal("a TTL bypass changed the replay key")
	}
	placement.Messages[0].CacheControl = make(chan int)
	if got := replayRequestKey("old input", payload, placement, nil, rewriteFingerprint{}); got != "" {
		t.Fatal("unencodable placement must disable replay")
	}
}

func TestCacheGuardPlacementRewriteAndReplay(t *testing.T) {
	messages := []memory.PayloadMessage{{Role: "system", Marker: true}, {Role: "user", CachePoint: true}, {Role: "system"}, {Role: "user"}}
	payload := []store.TextPrint{cachePrint("system", "preset"), cachePrint("user", "original"), cachePrint("system", "preset suffix"), cachePrint("user", "trailing")}
	p, check := memory.ResolveCachePlacement(messages, "auto", "anchor")
	d := injectAnswer{Placement: p, Input: &inputRewrite{From: "original", To: "rewritten"}, Guide: &narrGuide{BeforeReply: "tail"},
		Transport: &memoryTransport{Mode: "provider_manager_pdf", Status: "delegated", PDFText: "pdf", RetainedText: "retained"}}
	prefix := &store.RequestPrefix{Same: 1, Total: 4, PrevTotal: 4}
	o := cacheObservation{prefix: prefix, total: 4}
	g := d.assessCache(messages, payload, check, o, false, false)
	if g.Verdict != "risk" || g.PrefixMatchPct == nil || *g.PrefixMatchPct != 25 || *g.FirstDiffIndex != 1 {
		t.Fatalf("guard response: %+v", g)
	}
	for _, reason := range []string{"anchor_before_cache_point", "prev_user_merge_risk", "terminal_cached_user_merge", "tail_guide_cached_user_merge", "input_rewrite_before_cache_point", "prefix_diverged_before_injection"} {
		if !slices.Contains(g.Reasons, reason) {
			t.Errorf("missing %s, got %v", reason, g.Reasons)
		}
	}
	d.CacheGuard = g
	body, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	messages = append(messages, memory.PayloadMessage{Role: "assistant"}, memory.PayloadMessage{Role: "user"})
	p, check = memory.ResolveCachePlacement(messages, "auto", "anchor")
	prefix.Same, prefix.Total, prefix.PrevTotal = 4, 6, 4
	o.total = 6
	var got injectAnswer
	replay := sentAnswer{body: body, rewriteRisk: true}
	if err := json.Unmarshal(replay.again(p, "anchor", messages, check, o, true), &got); err != nil {
		t.Fatal(err)
	}
	if got.Input != nil || got.CacheGuard.Verdict != "risk" || got.CacheGuard.TTLGuardBypass || got.CacheGuard.InsertionIndex != 5 || *got.CacheGuard.FirstDiffIndex != 4 ||
		slices.Contains(got.CacheGuard.Reasons, "terminal_cached_user_merge") || !slices.Contains(got.CacheGuard.Reasons, "ttl_near_expiry") ||
		!slices.Contains(got.CacheGuard.Reasons, "input_rewrite_before_cache_point") {
		t.Fatalf("replay used stale diagnostics: %+v", got.CacheGuard)
	}
}

func TestCacheGuardTTLDelivery(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "TTL")
	fake := newNarrFake(t)
	narrSet(t, h, fake, store.GuideStrong, store.InputClarify, store.DefaultGuideChars)
	if err := h.db.SetPreprocessSettings(h.st.mods.box, store.PreprocessSettings{Mode: store.PreprocessAI, AIOwn: true,
		AI: provider.Config{Provider: "custom", Model: "fixture", URL: fake.srv.URL}}); err != nil {
		t.Fatal(err)
	}

	settings := callMem(t, settingsHandler(h.db), "POST", "/settings/memory", `{"cache_ttl_guard_seconds":210}`)
	if settings.Code != 200 || settings.V["cache_ttl_window_seconds"] != float64(300) {
		t.Fatalf("TTL settings: %d %s", settings.Code, settings.Raw)
	}
	var calls atomic.Int32
	unblock := make(chan struct{})
	embedding := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-r.Context().Done():
		case <-unblock:
		}
	}))
	defer embedding.Close()
	defer close(unblock)
	embed, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "openai", URL: embedding.URL, Model: "text-embedding-3-small", Key: "local only"})
	if err != nil {
		t.Fatal(err)
	}
	h.st.requests.begin("TTL", nil, nil, time.Now().Add(-220*time.Second))
	inject := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return embed }, h.st)
	got := callMem(t, inject, "POST", "/memory/inject", `{"chat_id":"TTL","input":"fixture","payload":[{"role":"user","h":"fixture","len":7}],"placement_messages":[{"role":"user","cachePoint":true}]}`)
	if got.Code != 200 {
		t.Fatalf("delivery: %d %s", got.Code, got.Raw)
	}
	cache := got.V["cache_guard"].(map[string]any)
	if cache["ttl_guard_bypass"] != true || calls.Load() != 1 || got.V["embed_ms"].(float64) > 1250 || got.V["warning"] != "query_vector_ttl_skipped" ||
		len(fake.take()) != 0 || got.V["guide"] != nil || got.V["input_rewrite"] != nil ||
		!strings.HasPrefix(got.V["block"].(string), store.BlockTitle) {
		t.Fatalf("did not take Go-only TTL path: %s embed calls=%d", got.Raw, calls.Load())
	}
	h.st.mu.Lock()
	defer h.st.mu.Unlock()
	if h.st.query.Failing || slices.ContainsFunc(h.st.events, func(e event) bool { return e.Kind == "query_failed" }) {
		t.Fatalf("TTL skip recorded as a query failure: %+v, events=%+v", h.st.query, h.st.events)
	}
}

func TestCacheGuardReplaysRewriteRiskAfterPrefill(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "RewriteRisk")
	fake := newNarrFake(t)
	fake.input = `{"input":"리나에게 약속을 묻는다"}`
	narrSet(t, h, fake, store.GuideOff, store.InputClarify, store.DefaultGuideChars)
	inject := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st)
	const input = "리나의 약속과 생각"
	ask := func(payload []store.TextPrint, placement []memory.PayloadMessage, back []string) injectAnswer {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"chat_id": "RewriteRisk", "input": input, "payload": payload,
			"placement_messages": placement, "handed_back": back})
		if err != nil {
			t.Fatal(err)
		}
		r := callMem(t, inject, "POST", "/memory/inject", string(raw))
		var a injectAnswer
		if r.Code != 200 || json.Unmarshal([]byte(r.Raw), &a) != nil {
			t.Fatalf("inject: %d %s", r.Code, r.Raw)
		}
		return a
	}
	messages := []memory.PayloadMessage{{Role: "user", CachePoint: true}}
	first := ask([]store.TextPrint{cachePrint("user", input)}, messages, nil)
	if first.Input == nil || !slices.Contains(first.CacheGuard.Reasons, "input_rewrite_before_cache_point") || len(fake.take()) != 1 {
		t.Fatalf("fixture did not rewrite cached user: %+v", first)
	}
	unchanged := ask([]store.TextPrint{cachePrint("user", first.Input.To)}, messages, first.prints()[0])
	if unchanged.DeliveryID != first.DeliveryID || unchanged.Window != first.Window || unchanged.Block != first.Block ||
		unchanged.Input != nil || !slices.Contains(unchanged.CacheGuard.Reasons, "input_rewrite_before_cache_point") || len(fake.take()) != 0 {
		t.Fatalf("verified rewrite did not replay: %+v", unchanged)
	}
	replay := ask([]store.TextPrint{cachePrint("user", first.Input.To), cachePrint("assistant", "prefill")},
		append(messages, memory.PayloadMessage{Role: "assistant"}), first.prints()[0])
	if replay.DeliveryID == first.DeliveryID || replay.Window != first.Window || replay.Input != nil || replay.Block != first.Block || !slices.Contains(replay.CacheGuard.Reasons, "input_rewrite_before_cache_point") ||
		!slices.Contains(replay.CacheGuard.Reasons, "terminal_cached_user_merge") || replay.Placement.Index != 1 || len(fake.take()) != 0 {
		t.Fatalf("prefill did not recompute placement or retain the existing rewrite risk: %+v", replay)
	}
}

func TestCacheGuardRevisionInvalidatesReplay(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "Revision")
	var scope []memory.ScopedTurn
	if err := h.pipe.WithSession("chat:Revision", func(s *lifecycle.Session) { scope = memory.ScopeOf(s) }); err != nil {
		t.Fatal(err)
	}
	// A branch or attached reader has the source chat in its scope.
	scope[0].Inherited = true
	before, err := h.db.ScopeRevisionMark(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	handler := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st)
	first := callMem(t, handler, "POST", "/memory/inject", `{"chat_id":"Revision","input":"fixture"}`)
	if first.Code != 200 {
		t.Fatalf("first: %d %s", first.Code, first.Raw)
	}
	print := titlePrint(first.V["block"].(string), store.BlockTitle)
	oldID := first.V["delivery_id"]
	again := func() memAnswer {
		req, _ := json.Marshal(map[string]any{"chat_id": "Revision", "input": "fixture", "handed_back": []string{print}})
		return callMem(t, handler, "POST", "/memory/inject", string(req))
	}
	if got := again(); got.V["delivery_id"] != oldID {
		t.Fatalf("same request did not replay: %d %s", got.Code, got.Raw)
	}
	id := first.V["ids"].([]any)[0].(string)
	body := "Updated dependency fixture"
	if err := h.db.EditMemory("chat:Revision", id, &body, nil); err != nil {
		t.Fatal(err)
	}
	after, err := h.db.ScopeRevisionMark(context.Background(), scope)
	if err != nil || before == after {
		t.Fatalf("dependent watermark did not change: %s %s %v", before, after, err)
	}
	sql := dbSQL(t, h.db)
	res, err := sql.Exec("DELETE FROM awareness WHERE session_key=? AND kind=? LIMIT 1", "chat:Revision", "hide_from")
	if err != nil {
		t.Fatal(err)
	}
	removed, err := res.RowsAffected()
	if err != nil || removed != 1 {
		t.Fatalf("removed %d awareness rows: %v", removed, err)
	}
	awarenessMark, err := h.db.ScopeRevisionMark(context.Background(), scope)
	if err != nil || awarenessMark == after {
		t.Fatalf("awareness removal did not change watermark: %v", err)
	}
	if got := again(); got.Code != 200 || got.V["delivery_id"] == oldID {
		t.Fatalf("stale replay after edit: %d %s", got.Code, got.Raw)
	}
}

func TestW2C1RewriteSpanAndPolicyChange(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "RewritePolicy")
	fake := newNarrFake(t)
	fake.input = `{"input":"ask PUBLIC_M1"}`
	narrSet(t, h, fake, store.GuideOff, store.InputClarify, store.DefaultGuideChars)
	inject := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st)
	// The current input is sent explicitly by the host. The leading identical
	// phrase is outside the replacement span.
	base := []store.TextPrint{cachePrint("user", "ask / ask")}
	base[0].Text = "ask / ask"
	request := func(payload, restored []store.TextPrint, back []string) injectAnswer {
		raw, _ := json.Marshal(map[string]any{"chat_id": "RewritePolicy", "current_input": "ask", "payload": payload, "restored_payload": restored, "handed_back": back, "placement_messages": []memory.PayloadMessage{{Role: "user"}}})
		ans := callMem(t, inject, "POST", "/memory/inject", string(raw))
		var a injectAnswer
		if ans.Code != 200 || json.Unmarshal([]byte(ans.Raw), &a) != nil {
			t.Fatalf("inject %d", ans.Code)
		}
		return a
	}
	first := request(base, nil, nil)
	if first.Input == nil || first.Input.Span == nil || first.Input.Span.StartUTF16 != 6 || first.Input.Span.EndUTF16 != 9 {
		t.Fatalf("span %+v", first.Input)
	}
	fake.take()
	held := []store.TextPrint{cachePrint("user", "ask / ask PUBLIC_M1")}
	held[0].Text = "ask / ask PUBLIC_M1"
	tags := first.prints()[0]
	// The narrative setting changes the policy revision. A disabled rewrite
	// must tell the host to restore the owned span even without a new rewrite.
	narrSet(t, h, fake, store.GuideOff, store.InputOff, store.DefaultGuideChars)
	second := request(held, base, tags)
	if second.DeliveryID == first.DeliveryID || second.Input != nil || !slices.Contains(second.RestoreInputRewrites, first.Input.Span.Tag) {
		t.Fatalf("changed policy did not restore old rewrite: %+v", second)
	}
}

func TestW2C1LatestDeliverySurvivesLateCompletion(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "Epoch")
	reached, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	var calls atomic.Int32
	handler := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder {
		if calls.Add(1) == 1 {
			close(reached)
			<-release
		}
		return nil
	}, h.st)
	ask := func(input string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"chat_id": "Epoch", "current_input": input})
		r := httptest.NewRequest(http.MethodPost, "/memory/inject", strings.NewReader(string(body)))
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- ask("A") }()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("older request did not reach query")
	}
	b := ask("B")
	if b.Code != 200 {
		t.Fatalf("newer code %d", b.Code)
	}
	var newer injectAnswer
	if err := json.Unmarshal(b.Body.Bytes(), &newer); err != nil || newer.DeliveryID == 0 {
		t.Fatalf("newer trace %v", err)
	}
	close(release)
	select {
	case a := <-done:
		if a.Code != 200 {
			t.Fatalf("older code %d", a.Code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("older request did not complete")
	}
	h.st.mu.Lock()
	last := h.st.last["Epoch"]
	h.st.mu.Unlock()
	if last == nil || last.DeliveryID != newer.DeliveryID {
		t.Fatalf("HUD overwritten: %+v", last)
	}
	var input string
	if err := dbSQL(t, h.db).QueryRow("SELECT JSON_UNQUOTE(JSON_EXTRACT(summary,'$.input')) FROM delivery_traces WHERE session_key=? ORDER BY id DESC LIMIT 1", "chat:Epoch").Scan(&input); err != nil || input != "B" {
		t.Fatalf("latest trace input %q, err %v", input, err)
	}
}

func TestDeliveryTracePublicationAcrossChatsAndReset(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "PublishA")
	narrSeed(t, h, "PublishB")
	aWriting, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	releaseA := func() { unblock.Do(func() { close(release) }) }
	var requests sync.WaitGroup
	defer func() {
		releaseA()
		requests.Wait()
	}()
	handler := injectHandlerWithTrace(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st,
		func(session string, at time.Time, sum store.DeliverySummary, block string, trace []store.TraceRow) (int64, error) {
			if session == "chat:PublishA" && sum.Input == "first A" {
				close(aWriting)
				<-release
			}
			return h.db.SaveDeliveryTrace(session, at, sum, block, trace)
		})
	start := func(chat, input string) <-chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		raw, _ := json.Marshal(map[string]string{"chat_id": chat, "current_input": input})
		requests.Add(1)
		go func() {
			defer requests.Done()
			w := httptest.NewRecorder()
			handler(w, httptest.NewRequest(http.MethodPost, "/memory/inject", bytes.NewReader(raw)))
			done <- w
		}()
		return done
	}
	readID := func(done <-chan *httptest.ResponseRecorder) int64 {
		t.Helper()
		select {
		case w := <-done:
			var answer injectAnswer
			if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != 200 || answer.DeliveryID == 0 {
				t.Fatalf("delivery code %d, ID %d: %v\n%s", w.Code, answer.DeliveryID, err, w.Body)
			}
			return answer.DeliveryID
		case <-time.After(5 * time.Second):
			t.Fatal("delivery did not complete")
			return 0
		}
	}
	first := start("PublishA", "first A")
	select {
	case <-aWriting:
	case <-time.After(5 * time.Second):
		t.Fatal("first A did not reach the trace writer")
	}
	readID(start("PublishB", "B"))

	history := &h.st.requests
	if err := history.clear(); err != nil {
		t.Fatal(err)
	}
	second := start("PublishA", "second A")
	waitForDeliveryPublisherRefs(t, history, "PublishA", 2)
	releaseA()
	firstID, secondID := readID(first), readID(second)
	if secondID <= firstID {
		t.Fatalf("same-chat delivery IDs out of order: %d, %d", firstID, secondID)
	}
	h.st.mu.Lock()
	last := h.st.last["PublishA"]
	h.st.mu.Unlock()
	if last == nil || last.DeliveryID != secondID {
		t.Fatalf("latest injection = %+v, want trace %d", last, secondID)
	}
}

func TestDeliveryTracePanicReleasesPublisher(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "Panic")
	handler := injectHandlerWithTrace(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st,
		func(session string, at time.Time, sum store.DeliverySummary, block string, trace []store.TraceRow) (int64, error) {
			if sum.Input == "panic" {
				panic("trace writer panic")
			}
			return h.db.SaveDeliveryTrace(session, at, sum, block, trace)
		})
	recovered := func() (value any) {
		defer func() { value = recover() }()
		handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/memory/inject",
			strings.NewReader(`{"chat_id":"Panic","current_input":"panic"}`)))
		return
	}()
	if recovered != "trace writer panic" {
		t.Fatalf("recovered %v, want trace writer panic", recovered)
	}
	history := &h.st.requests
	if !history.publishGate.TryLock() {
		t.Fatal("trace panic leaked the reset gate")
	}
	history.publishGate.Unlock()

	w := awaitPublicationRequest(t, startPublicationRequest(handler, "/memory/inject", `{"chat_id":"Panic","current_input":"retry"}`))
	if answer := publicationAnswer(t, w); answer.DeliveryID == 0 {
		t.Fatal("retry did not save a trace after the panic")
	}
	waitForDeliveryPublisherRefs(t, history, "Panic", 0)
}

func TestDeliveryTracePublicationWaitsForFullReset(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "Reset")
	writing, release := make(chan struct{}), make(chan struct{})
	releaseTrace := sync.OnceFunc(func() { close(release) })
	defer releaseTrace()
	handler := injectHandlerWithTrace(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st,
		func(session string, at time.Time, sum store.DeliverySummary, block string, trace []store.TraceRow) (int64, error) {
			close(writing)
			<-release
			return h.db.SaveDeliveryTrace(session, at, sum, block, trace)
		})
	delivery := startPublicationRequest(handler, "/memory/inject", `{"chat_id":"Reset","current_input":"before reset"}`)
	select {
	case <-writing:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery did not reach the trace writer")
	}

	m := &maintenance{db: h.db, mods: h.st.mods, worker: h.worker, pipe: h.pipe, server: srv, status: h.st}
	reset := startPublicationRequest(m.reset, "/maintenance/reset", `{"phrase":"전체 DB 초기화"}`)
	history := &h.st.requests
	// A new reader is excluded once reset is waiting for the active writer.
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	deadline := time.After(5 * time.Second)
	for history.publishGate.TryRLock() {
		history.publishGate.RUnlock()
		select {
		case w := <-reset:
			t.Fatalf("reset finished before the trace write: %d %s", w.Code, w.Body)
		case <-tick.C:
		case <-deadline:
			t.Fatal("reset did not wait on the publication gate")
		}
	}
	releaseTrace()
	if answer := publicationAnswer(t, awaitPublicationRequest(t, delivery)); answer.DeliveryID == 0 {
		t.Fatal("delivery did not save its trace before reset")
	}
	if w := awaitPublicationRequest(t, reset); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	var rows int
	if err := dbSQL(t, h.db).QueryRow("SELECT COUNT(*) FROM delivery_traces").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("traces after reset: %d, %v", rows, err)
	}
	history.mu.Lock()
	retained := len(history.chats)
	history.mu.Unlock()
	h.st.mu.Lock()
	last := h.st.last["Reset"]
	h.st.mu.Unlock()
	h.mu.Lock()
	hudChats := len(h.chats)
	h.mu.Unlock()
	if retained != 0 || last != nil || hudChats != 0 {
		t.Fatalf("reset retained history, status or HUD: %d, %+v, %d", retained, last, hudChats)
	}
}

func TestRequestHistoryDetachesStaleResetEpoch(t *testing.T) {
	var history requestHistory
	epoch := history.currentResetEpoch()
	now := time.Now()
	history.begin("before", nil, nil, now)
	if err := history.withResetLock(history.clear); err != nil {
		t.Fatal(err)
	}
	entry, seen := history.beginWithCacheEpoch(epoch, "stale", []store.TextPrint{cachePrint("user", "input")}, nil, now, nil, "5m")
	if !entry.latestStarted.Equal(now) || seen != (cacheObservation{}) || len(history.chats) != 0 || len(history.order) != 0 {
		t.Fatalf("stale begin: entry=%+v observation=%+v history=%v order=%v", entry, seen, history.chats, history.order)
	}
}

type publicationBodyReader func([]byte) (int, error)

func (read publicationBodyReader) Read(p []byte) (int, error) { return read(p) }

func TestDeliveryTraceRejectsRequestStartedBeforeFullReset(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "Reset")
	m := &maintenance{db: h.db, mods: h.st.mods, worker: h.worker, pipe: h.pipe, server: srv, status: h.st}
	var writes int
	handler := injectHandlerWithTrace(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st,
		func(string, time.Time, store.DeliverySummary, string, []store.TraceRow) (int64, error) {
			writes++
			return 42, nil
		})
	const body = `{"chat_id":"Reset","current_input":"request input"}`
	input := strings.NewReader(body)
	reset := sync.OnceFunc(func() {
		w := httptest.NewRecorder()
		m.reset(w, httptest.NewRequest(http.MethodPost, "/maintenance/reset", strings.NewReader(`{"phrase":"전체 DB 초기화"}`)))
		if w.Code != http.StatusOK {
			t.Fatalf("reset: %d %s", w.Code, w.Body)
		}
	})
	// Reset on the first body read, after handler entry and before history begin.
	req := httptest.NewRequest(http.MethodPost, "/memory/inject", publicationBodyReader(func(p []byte) (int, error) {
		reset()
		return input.Read(p)
	}))
	w := httptest.NewRecorder()
	handler(w, req)
	answer := publicationAnswer(t, w)
	history := &h.st.requests
	if answer.DeliveryID != 0 || writes != 0 || len(history.chats) != 0 || len(history.order) != 0 || h.st.last["Reset"] != nil {
		t.Fatalf("stale request: delivery=%d writes=%d chats=%d order=%v status=%+v", answer.DeliveryID, writes, len(history.chats), history.order, h.st.last["Reset"])
	}

	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/memory/inject", strings.NewReader(body)))
	if answer := publicationAnswer(t, w); answer.DeliveryID != 42 || writes != 1 {
		t.Fatalf("fresh request: delivery=%d writes=%d", answer.DeliveryID, writes)
	}
}

func TestDeliveryTraceFinalizesStatusAfterHistoryEviction(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "A")
	history := &h.st.requests
	const traceID = 42
	var beforeKeep int64
	handler := injectHandlerWithTrace(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st,
		func(_ string, at time.Time, sum store.DeliverySummary, _ string, _ []store.TraceRow) (int64, error) {
			beforeKeep = sum.TotalMS
			for i := 0; i < injectionsKept; i++ {
				history.begin(strconv.Itoa(i), nil, nil, at)
			}
			if history.chats["A"] != nil || len(history.chats) != injectionsKept {
				t.Fatal("A was not evicted while saving its trace")
			}
			time.Sleep(2 * time.Millisecond) // Make the trace write visible in the final timing.
			return traceID, nil
		})
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/memory/inject", strings.NewReader(`{"chat_id":"A","current_input":"A input"}`)))
	answer := publicationAnswer(t, w)
	final := h.st.last["A"]
	if answer.DeliveryID != traceID || answer.TotalMS <= beforeKeep || final == nil || final.DeliveryID != traceID ||
		final.TotalMS != answer.TotalMS || !slices.Equal(final.Stages, answer.Stages) {
		t.Fatalf("A after eviction: status=%+v, want trace %d and %d ms (before save: %d ms)", final, traceID, answer.TotalMS, beforeKeep)
	}
}

func TestDeliveryTraceFinalizesStatusAfterNewerReplay(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "Replay")
	writing, release := make(chan struct{}), make(chan struct{})
	releaseTrace := sync.OnceFunc(func() { close(release) })
	defer releaseTrace()
	handler := injectHandlerWithTrace(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st,
		func(session string, at time.Time, sum store.DeliverySummary, block string, trace []store.TraceRow) (int64, error) {
			if sum.Input == "pending" {
				close(writing)
				<-release
			}
			return h.db.SaveDeliveryTrace(session, at, sum, block, trace)
		})
	const seedInput = "리나의 약속과 생각"
	replayBody := func(handedBack []string) string {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"chat_id":     "Replay",
			"input":       seedInput,
			"payload":     []store.TextPrint{cachePrint("user", seedInput)},
			"handed_back": handedBack,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	seed := publicationAnswer(t, awaitPublicationRequest(t, startPublicationRequest(handler, "/memory/inject", replayBody(nil))))
	fingerprints := seed.prints()[0]
	if seed.DeliveryID == 0 || len(fingerprints) == 0 {
		t.Fatal("seed delivery must have a trace and replay fingerprints")
	}
	a := startPublicationRequest(handler, "/memory/inject", `{"chat_id":"Replay","input":"pending","current_input":"pending"}`)
	select {
	case <-writing:
	case <-time.After(5 * time.Second):
		t.Fatal("A did not reach the trace writer")
	}
	h.st.mu.Lock()
	initial := h.st.last["Replay"]
	h.st.mu.Unlock()
	if initial == nil || initial.DeliveryID != 0 {
		t.Fatalf("A did not publish its initial status: %+v", initial)
	}
	history := &h.st.requests
	history.mu.Lock()
	aStarted := history.chats["Replay"].latestStarted
	history.mu.Unlock()

	b := startPublicationRequest(handler, "/memory/inject", replayBody(fingerprints))
	if replay := publicationAnswer(t, awaitPublicationRequest(t, b)); replay.DeliveryID != seed.DeliveryID {
		t.Fatalf("B returned trace %d, want replay of %d", replay.DeliveryID, seed.DeliveryID)
	}
	history.mu.Lock()
	bStarted := history.chats["Replay"].latestStarted
	history.mu.Unlock()
	h.st.mu.Lock()
	unchanged := h.st.last["Replay"] == initial
	h.st.mu.Unlock()
	if !bStarted.After(aStarted) || !unchanged {
		t.Fatal("B replay must advance request history and leave A's status in place")
	}
	releaseTrace()
	answer := publicationAnswer(t, awaitPublicationRequest(t, a))
	h.st.mu.Lock()
	final := h.st.last["Replay"]
	h.st.mu.Unlock()
	if answer.DeliveryID <= seed.DeliveryID || final == nil || final.DeliveryID != answer.DeliveryID ||
		final.TotalMS != answer.TotalMS || !slices.Equal(final.Stages, answer.Stages) {
		t.Fatalf("A did not finalize status after B replayed: %+v, want trace %d and %d ms", final, answer.DeliveryID, answer.TotalMS)
	}
	h.mu.Lock()
	var shown *injection
	if chat := h.chats["chat:Replay"]; chat != nil {
		for _, turn := range chat.turns {
			if turn.injection != nil && turn.injection.At.Equal(initial.At) {
				shown = turn.injection
				break
			}
		}
	}
	h.mu.Unlock()
	if shown == nil || shown.TotalMS != answer.TotalMS || !slices.Equal(shown.Stages, answer.Stages) {
		t.Fatalf("HUD did not receive A's final timing: %+v", shown)
	}
}

func startPublicationRequest(handler http.HandlerFunc, path, body string) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		done <- w
	}()
	return done
}

func awaitPublicationRequest(t *testing.T, done <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case w := <-done:
		return w
	case <-time.After(5 * time.Second):
		t.Fatal("request did not complete")
		return nil
	}
}

func publicationAnswer(t *testing.T, w *httptest.ResponseRecorder) injectAnswer {
	t.Helper()
	var answer injectAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &answer); w.Code != http.StatusOK || err != nil {
		t.Fatalf("delivery: %d %s: %v", w.Code, w.Body, err)
	}
	return answer
}

func waitForDeliveryPublisherRefs(t *testing.T, h *requestHistory, chat string, want int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		h.mu.Lock()
		p := h.publishers[chat]
		refs := 0
		if p != nil {
			refs = p.refs
		}
		h.mu.Unlock()
		if refs == want {
			return
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("%s publisher refs = %d, want %d", chat, refs, want)
		}
	}
}

func TestDeliveryPublisherSurvivesHistoryEviction(t *testing.T) {
	h := &requestHistory{}
	now := time.Now()
	h.begin("A", nil, nil, now)
	releaseFirst := h.lockPublisher("A")
	var unblock sync.Once
	releaseA := func() { unblock.Do(releaseFirst) }
	defer releaseA()
	for i := 0; i < injectionsKept; i++ {
		h.begin(strconv.Itoa(i), nil, nil, now)
	}
	h.mu.Lock()
	_, retained := h.chats["A"]
	h.mu.Unlock()
	if retained {
		t.Fatal("history fixture did not evict A")
	}
	h.begin("A", nil, nil, now.Add(time.Second))
	done := make(chan struct{})
	go func() {
		release := h.lockPublisher("A")
		release()
		close(done)
	}()
	waitForDeliveryPublisherRefs(t, h, "A", 2)
	releaseB := h.lockPublisher("B")
	releaseB()
	releaseA()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("second A did not acquire the publisher")
	}
	waitForDeliveryPublisherRefs(t, h, "A", 0)
}

func TestW2C1SettingsMutationEpoch(t *testing.T) {
	h := &requestHistory{}
	handler := h.settingsMutation(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	_, before := h.begin("chat", nil, nil, time.Now())
	handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/settings/models", nil))
	_, read := h.begin("chat", nil, nil, time.Now())
	if read.settingsEpoch != before.settingsEpoch {
		t.Fatal("read invalidated settings")
	}
	handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/settings/models", strings.NewReader(`{"key":"opaque-fixture"}`)))
	_, changed := h.begin("chat", nil, nil, time.Now())
	if changed.settingsEpoch <= read.settingsEpoch {
		t.Fatal("opaque setting change did not invalidate replay")
	}
}
