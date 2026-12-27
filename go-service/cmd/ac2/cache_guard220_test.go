package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func guard220(a injectAnswer, messages []memory.PayloadMessage, o cacheObservation) cacheGuard {
	p, check := memory.ResolveCachePlacement(messages, "auto", "")
	a.Placement = p
	return a.assessCache(messages, nil, check, o, false, false)
}

// 2.2 C1: a cache point the provider never gets warns of no merge.
func TestCacheGuardMergeRiskByProvider(t *testing.T) {
	merges := []string{"prev_user_merge_risk", "terminal_cached_user_merge", "tail_guide_cached_user_merge"}
	for _, tc := range []struct {
		host, provider string
		points         int
		merge, multi   bool
	}{
		{"", "claude", 1, true, false},
		{"", "Anthropic", 2, true, true},
		{"", "openai", 2, false, false},
		{"PocketRisu", "openai", 1, false, false},
		{"", "gemini", 2, false, false},
		{"PocketRisu", "gemini", 1, true, false},
		{"", "", 2, true, false},
	} {
		messages := []memory.PayloadMessage{{Role: "system", Host: tc.host, Provider: tc.provider, CachePoint: tc.points > 1}, {Role: "user", CachePoint: true}}
		g := guard220(injectAnswer{Delivery: store.Delivery{Block: "memory"}, Guide: &narrGuide{BeforeReply: "tail"}}, messages, cacheObservation{})
		for _, reason := range merges {
			if slices.Contains(g.Reasons, reason) != tc.merge {
				t.Errorf("%+v: %s, got %v", tc, reason, g.Reasons)
			}
		}
		if slices.Contains(g.Reasons, "multi_cache_point_tail_only") != tc.multi || g.CachePointCount != tc.points {
			t.Errorf("%+v: %d points, %v", tc, g.CachePointCount, g.Reasons)
		}
		if !tc.merge && slices.Contains(g.Reasons, "explicit_before_cache_point") {
			t.Errorf("%+v: %v", tc, g.Reasons)
		}
	}
}

// "safe" needs a provider known to get the cache point; a measured hit is told
// apart, and a broken prefix either way.
func TestCacheGuardSafeNeedsKnownProvider(t *testing.T) {
	messages := func(name string) []memory.PayloadMessage {
		return []memory.PayloadMessage{{Role: "system", CachePoint: true, Provider: name}, {Role: "user"}, {Role: "assistant"}, {Role: "user"}}
	}
	a := injectAnswer{Delivery: store.Delivery{Block: "memory"}, DeliveryID: 5}
	for name, want := range map[string]string{"claude": "safe", "openai": "unknown", "gemini": "unknown", "": "unknown", "novelai": "unknown"} {
		if g := guard220(a, messages(name), cacheObservation{}); g.Verdict != want {
			t.Errorf("%q: %+v, want %s", name, g, want)
		}
	}
	for _, cached := range []int{0, 40} {
		m := messages("")
		m[0].CacheMonitor, m[0].CacheUsage = true, &memory.MeasuredCacheUsage{DeliveryID: 5, CachedInputTokens: &cached}
		if g := guard220(a, m, cacheObservation{}); g.Verdict != "unknown" || g.UsageStatus != "attributed" || g.MeasuredUsage == nil || *g.MeasuredUsage.CachedInputTokens != cached {
			t.Errorf("measured %d: %+v, want unknown with the measured count", cached, g)
		}
	}
	broken := cacheObservation{prefix: &store.RequestPrefix{Same: 0, Total: 4, PrevTotal: 4}, total: 4}
	for _, name := range []string{"", "openai", "gemini", "claude"} {
		if g := guard220(a, messages(name), broken); !slices.Contains(g.Reasons, divergedBefore) || g.Verdict == "safe" {
			t.Errorf("%q: broken prefix not told: %+v", name, g)
		}
	}
	if g := guard220(a, messages("openai"), broken); slices.Contains(g.Reasons, divergedCached) {
		t.Errorf("openai has no explicit cached range: %+v", g)
	}
}

// Another provider's request is no baseline, also after a restart; one whose
// provider is not told keeps it.
func TestCacheGuardProviderChangeStartsAfresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clock.json")
	var h requestHistory
	if err := h.AttachClockFile(path); err != nil {
		t.Fatal(err)
	}
	start := time.Unix(500, 0)
	payload := []store.TextPrint{cachePrint("system", "preset"), cachePrint("user", "input")}
	last := 0
	at := 0
	turn := func(h *requestHistory, name string) cacheObservation {
		at++
		_, seen := h.beginWithCache("chat", payload, nil, start.Add(time.Duration(at)*time.Second), &last, "5m", name)
		return seen
	}
	turn(&h, "claude")
	if seen := turn(&h, "claude"); seen.prefix == nil || seen.elapsed == nil {
		t.Fatalf("same provider: %+v", seen)
	}
	if seen := turn(&h, ""); seen.prefix == nil {
		t.Fatalf("a provider not told dropped the baseline: %+v", seen)
	}
	var restarted requestHistory
	if err := restarted.AttachClockFile(path); err != nil {
		t.Fatal(err)
	}
	if seen := turn(&restarted, "gemini"); seen.prefix != nil || seen.elapsed != nil || seen.prevLastCache != nil || seen.ttlChanged {
		t.Fatalf("claude's request was compared with gemini's: %+v", seen)
	}
	if seen := turn(&restarted, "gemini"); seen.prefix == nil || seen.prefix.Same != 2 {
		t.Fatalf("the new provider has no baseline: %+v", seen)
	}
}

// 2.2 B4: the estimate counts every text the answer adds, and Gemini's hint
// changes neither the verdict nor the texts.
func TestCacheGuardInjectedTokensEstimate(t *testing.T) {
	block := strings.Repeat("가", 2000) + strings.Repeat("a", 196)
	messages := func(name string) []memory.PayloadMessage {
		return []memory.PayloadMessage{{Role: "system", Provider: name}, {Role: "user"}}
	}
	const hint = "gemini_tail_deadzone_hint"
	a := injectAnswer{Delivery: store.Delivery{Block: block}}
	g := guard220(a, messages("gemini"), cacheObservation{})
	if g.InjectedTokensEst != 2049 || slices.Contains(g.Reasons, hint) {
		t.Fatalf("at the edge: %+v", g)
	}
	a.Guide = &narrGuide{AfterMemory: "나", BeforeReply: "다라"}
	g = guard220(a, messages("gemini"), cacheObservation{})
	if g.InjectedTokensEst != 2052 || !slices.Contains(g.Reasons, hint) || g.Verdict != "unknown" || a.Block != block {
		t.Fatalf("over the edge: %+v", g)
	}
	// the hint is of Gemini 4: another model told by the last answer has none
	for model, want := range map[string]bool{"": true, "gemini-4-pro": true, "gemini-2.5-pro": false, "gemini-3-flash": false} {
		m := messages("gemini")
		m[0].CacheUsage = &memory.MeasuredCacheUsage{ResponseModel: model}
		if g := guard220(a, m, cacheObservation{}); slices.Contains(g.Reasons, hint) != want {
			t.Errorf("model %q: %v", model, g.Reasons)
		}
	}
	if g = guard220(a, messages("claude"), cacheObservation{}); g.InjectedTokensEst != 2052 || slices.Contains(g.Reasons, hint) {
		t.Fatalf("claude: %+v", g)
	}
	// a PDF and the text kept beside it are the block in two parts
	a = injectAnswer{Delivery: store.Delivery{Block: "가나다라"}, Transport: &memoryTransport{Mode: "google_pdf", Status: "ready", PDFText: "가나다", RetainedText: "라"}}
	if got := a.injectedTokens(); got != 4 {
		t.Fatalf("PDF: %d, want 4", got)
	}
}

// 2.2 C3: as user messages the memory is not moved; a cached user message
// beside it is told, without a risk verdict.
func TestCacheGuardUserRoleDelivery(t *testing.T) {
	const adjacent = "non_hoist_adjacent_user_cache_risk"
	a := injectAnswer{Delivery: store.Delivery{Block: "memory"}, Placement: memory.Placement{Index: 2}}
	assess := func(role string, messages ...memory.PayloadMessage) cacheGuard {
		messages[0].Host, messages[0].Provider = "PocketRisu", "claude"
		a.DeliveryRole = role
		return a.assessCache(messages, nil, memory.CachePlacement{LastCacheIndex: memory.LastCacheIndex(messages)}, cacheObservation{}, false, false)
	}
	system, user, reply, cached := memory.PayloadMessage{Role: "system"}, memory.PayloadMessage{Role: "user"}, memory.PayloadMessage{Role: "assistant"}, memory.PayloadMessage{Role: "user", CachePoint: true}
	if g := assess("", system, user, user); !slices.Contains(g.Reasons, "pocketrisu_system_hoisted") {
		t.Fatalf("as system: %+v", g)
	}
	if g := assess("user", system, user, user); slices.Contains(g.Reasons, "pocketrisu_system_hoisted") || slices.Contains(g.Reasons, adjacent) || g.Verdict == "risk" {
		t.Fatalf("as user: %+v", g)
	}
	if g := assess("user", system, cached, reply); !slices.Contains(g.Reasons, adjacent) || g.Verdict != "warn" {
		t.Fatalf("a cached user before: %+v", g)
	}
	if g := assess("user", cached, reply, cached); !slices.Contains(g.Reasons, adjacent) {
		t.Fatalf("a cached user after: %+v", g)
	}
	if g := assess("user", cached, reply, user); slices.Contains(g.Reasons, adjacent) {
		t.Fatalf("a cached user farther away: %+v", g)
	}
}

// The choice is off until saved, survives other saves, goes with the answer
// and its replay, and a change of it is not answered from the kept answer.
func TestUserRoleSettingReachesTheAnswer(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "ROLE")
	inject := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st)
	able := map[string]bool{"delivery_role": true}
	ask := func(back []string) (injectAnswer, string) {
		t.Helper()
		pct := 62.5
		raw, err := json.Marshal(map[string]any{"plugin_capabilities": able, "chat_id": "ROLE", "input": "리나의 약속과 생각", "payload": []store.TextPrint{cachePrint("user", "리나의 약속과 생각")}, "handed_back": back,
			"placement_messages": []memory.PayloadMessage{{Role: "user", Provider: "claude", WireDiff: &memory.WireDiff{PrefixPct: &pct, FirstDiffRegion: "ac2_memory", TotalBytes: 10, PrevBytes: 9}}}})
		if err != nil {
			t.Fatal(err)
		}
		r := callMem(t, inject, "POST", "/memory/inject", string(raw))
		var a injectAnswer
		if r.Code != 200 || json.Unmarshal([]byte(r.Raw), &a) != nil || a.Block == "" {
			t.Fatalf("inject: %d %s", r.Code, r.Raw)
		}
		return a, r.Raw
	}
	settings := func(method, body string, want bool) {
		t.Helper()
		if r := callMem(t, settingsHandler(h.db), method, "/settings/memory", body); r.Code != 200 || r.V["non_hoist_user_delivery"] != want {
			t.Fatalf("%s %s: %d %s", method, body, r.Code, r.Raw)
		}
	}
	settings("GET", "", false)
	system, raw := ask(nil)
	if system.DeliveryRole != "" || strings.Contains(raw, "delivery_role") {
		t.Fatalf("the default changed the answer: %s", raw)
	}
	if g := system.CacheGuard; g.WirePrefixPct == nil || *g.WirePrefixPct != 62.5 || g.FirstDiffRegion != "ac2_memory" {
		t.Fatalf("wire comparison: %+v", g)
	}
	if v := h.st.requests.cacheView("ROLE", system.DeliveryID); v["guard"].(*cacheGuard).FirstDiffRegion != "ac2_memory" {
		t.Fatalf("the views do not have it: %+v", v)
	}
	settings("POST", `{"non_hoist_user_delivery":true}`, true)
	settings("POST", `{"memory_chars":2900}`, true)
	settings("POST", `{"memory_chars":3000}`, true)
	user, _ := ask(system.prints()[0])
	if user.DeliveryRole != "user" || user.DeliveryID == system.DeliveryID {
		t.Fatalf("the choice did not reach the answer: role %q", user.DeliveryRole)
	}
	if again, _ := ask(user.prints()[0]); again.DeliveryRole != "user" || again.DeliveryID != user.DeliveryID {
		t.Fatalf("replay: role %q delivery %d, want %d", again.DeliveryRole, again.DeliveryID, user.DeliveryID)
	}
	// a 2.1 plugin on the same backend puts everything in as system
	able = nil
	if older, raw := ask(nil); older.DeliveryRole != "" || strings.Contains(raw, "delivery_role") {
		t.Fatalf("an older plugin was told a role it does not follow: %s", raw)
	}
	settings("POST", `{"non_hoist_user_delivery":false}`, false)
}

// 2.2 opt-in: only for a request known to go to Claude, and only when it is
// on.
func TestCachePointShiftOnlyWhenAsked(t *testing.T) {
	messages := func(name string) []memory.PayloadMessage {
		return []memory.PayloadMessage{{Role: "system", Provider: name}, {Role: "user"}, {Role: "assistant"}, {Role: "user", CachePoint: true}}
	}
	for name, want := range map[string]bool{"claude": true, "": false, "novelai": false, "openai": false, "gemini": false} {
		if got := cachePointShift(true, messages(name), "auto", ""); (got != nil) != want {
			t.Errorf("%q: %+v", name, got)
		}
		if got := cachePointShift(false, messages(name), "auto", ""); got != nil {
			t.Errorf("%q while off: %+v", name, got)
		}
	}
	// nothing is moved for an answer that adds no message
	shift := cachePointShift(true, messages("claude"), "auto", "")
	a := injectAnswer{}
	p, check := memory.ResolveCachePlacement(messages("claude"), "auto", "")
	if a.place(p, messages("claude"), check, shift); a.CachePointShift != nil || a.Placement != p {
		t.Fatalf("an empty answer moved the cache point: %+v", a.CachePointShift)
	}
}

// The choice is off until saved; with it the answer and its replay carry the
// move, the memory goes where it joins nothing, and the note is no warning.
func TestCachePointShiftReachesTheAnswer(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "SHIFT")
	inject := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st)
	const input = "리나의 약속과 생각"
	able := map[string]bool{"cache_point_shift": true}
	ask := func(back []string) (injectAnswer, string) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"plugin_capabilities": able, "chat_id": "SHIFT", "input": input, "handed_back": back,
			"payload":            []store.TextPrint{cachePrint("system", "preset"), cachePrint("user", "옛 글"), cachePrint("assistant", "답"), cachePrint("user", input)},
			"placement_messages": []memory.PayloadMessage{{Role: "system", Provider: "claude"}, {Role: "user"}, {Role: "assistant"}, {Role: "user", CachePoint: true}}})
		if err != nil {
			t.Fatal(err)
		}
		r := callMem(t, inject, "POST", "/memory/inject", string(raw))
		var a injectAnswer
		if r.Code != 200 || json.Unmarshal([]byte(r.Raw), &a) != nil || a.Block == "" {
			t.Fatalf("inject: %d %s", r.Code, r.Raw)
		}
		return a, r.Raw
	}
	off, raw := ask(nil)
	if strings.Contains(raw, "cache_point_shift") || off.Placement.Index != 4 || !slices.Contains(off.CacheGuard.Reasons, "terminal_cached_user_merge") {
		t.Fatalf("the default: %s", raw)
	}
	r := callMem(t, settingsHandler(h.db), "POST", "/settings/memory", `{"shift_terminal_cache_point":true,"cache_input_rate_per_1m":1.5,"cache_output_rate_per_1m":-3}`)
	if r.Code != 200 || r.V["shift_terminal_cache_point"] != true || r.V["cache_input_rate_per_1m"] != 1.5 || r.V["cache_output_rate_per_1m"] != float64(0) {
		t.Fatalf("save: %d %s", r.Code, r.Raw)
	}
	if r = callMem(t, settingsHandler(h.db), "POST", "/settings/memory", `{"memory_chars":3000}`); r.V["shift_terminal_cache_point"] != true || r.V["cache_input_rate_per_1m"] != 1.5 {
		t.Fatalf("another save lost the choices: %s", r.Raw)
	}
	check := func(name string, a injectAnswer) {
		t.Helper()
		if a.CachePointShift == nil || *a.CachePointShift != (memory.CachePointShift{From: 3, To: 2}) || a.Placement.Index != 3 {
			t.Fatalf("%s: shift %+v, placement %+v", name, a.CachePointShift, a.Placement)
		}
		if g := a.CacheGuard; !slices.Contains(g.Reasons, "terminal_cache_point_shifted") || slices.Contains(g.Reasons, "terminal_cached_user_merge") || g.CachePointCount != 1 || g.LastCacheIndex != 2 {
			t.Fatalf("%s: %+v", name, g)
		}
	}
	on, _ := ask(off.prints()[0])
	check("answer", on)
	if on.DeliveryID == off.DeliveryID {
		t.Fatal("the answer kept from before the choice was used again")
	}
	again, _ := ask(on.prints()[0])
	check("replay", again)
	if again.DeliveryID != on.DeliveryID {
		t.Fatalf("delivery %d, want the kept %d", again.DeliveryID, on.DeliveryID)
	}
	// a 2.1 plugin would not move the cache point: it gets the plain place
	// and the merge that really happens
	able = nil
	older, raw := ask(nil)
	if strings.Contains(raw, "cache_point_shift") || older.Placement.Index != 4 || !slices.Contains(older.CacheGuard.Reasons, "terminal_cached_user_merge") || slices.Contains(older.CacheGuard.Reasons, "terminal_cache_point_shifted") {
		t.Fatalf("an older plugin: %s", raw)
	}
}

// The guide sent last goes before a trailing prefill for a plugin that reads
// its place; an older one puts it after, and the explicit end stays the end.
func TestTailGuideGoesBeforePrefill(t *testing.T) {
	const after, before = "tail_guide_after_prefill", "explicit_before_cache_point"
	system, user, prefill := memory.PayloadMessage{Role: "system", Provider: "claude"}, memory.PayloadMessage{Role: "user"}, memory.PayloadMessage{Role: "assistant"}
	cachedPrefill := memory.PayloadMessage{Role: "assistant", CachePoint: true}
	for _, tc := range []struct {
		name     string
		mode     string
		reads    bool
		messages []memory.PayloadMessage
		tail     *int
		reasons  []string
		not      []string
	}{
		{"prefill", "auto", true, []memory.PayloadMessage{system, user, prefill}, costPtr(2), nil, []string{after}},
		{"no prefill", "auto", true, []memory.PayloadMessage{system, user}, costPtr(2), nil, []string{after}},
		{"an older plugin", "auto", false, []memory.PayloadMessage{system, user, prefill}, nil, []string{after}, nil},
		{"explicit end", "end", true, []memory.PayloadMessage{system, user, prefill}, costPtr(3), []string{after}, nil},
		{"a cached prefill", "auto", true, []memory.PayloadMessage{system, user, cachedPrefill}, costPtr(2), []string{before}, []string{after}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, check := memory.ResolveCachePlacement(tc.messages, tc.mode, "")
			a := injectAnswer{Guide: &narrGuide{BeforeReply: "guide"}}
			if tc.reads {
				a.TailIndex = new(int)
			}
			placed, check := a.place(p, tc.messages, check, nil)
			if (a.TailIndex == nil) != (tc.tail == nil) || a.TailIndex != nil && *a.TailIndex != *tc.tail {
				t.Fatalf("tail index %v", a.TailIndex)
			}
			g := a.assessCache(placed, nil, check, cacheObservation{}, false, false)
			for _, reason := range tc.reasons {
				if !slices.Contains(g.Reasons, reason) {
					t.Errorf("missing %s: %v", reason, g.Reasons)
				}
			}
			for _, reason := range tc.not {
				if slices.Contains(g.Reasons, reason) {
					t.Errorf("unexpected %s: %v", reason, g.Reasons)
				}
			}
			// a replay tells the same place
			body, err := json.Marshal(a)
			if err != nil {
				t.Fatal(err)
			}
			var again injectAnswer
			if err := json.Unmarshal((sentAnswer{body: body}).again(p, "", tc.messages, check, cacheObservation{}, false), &again); err != nil {
				t.Fatal(err)
			}
			if (again.TailIndex == nil) != (tc.tail == nil) || again.TailIndex != nil && *again.TailIndex != *tc.tail {
				t.Fatalf("replayed tail index %v", again.TailIndex)
			}
		})
	}
	// without a guide sent last no place is told
	a := injectAnswer{Delivery: store.Delivery{Block: "memory"}, TailIndex: new(int)}
	if a.place(memory.Placement{Index: 1}, []memory.PayloadMessage{system, user}, memory.CachePlacement{LastCacheIndex: -1}, nil); a.TailIndex != nil {
		t.Fatalf("tail index %d without a guide", *a.TailIndex)
	}
}

// A cache point on the prefill itself is never "safe": the memory goes before
// it, inside what it caches.
func TestCacheGuardCachedPrefillIsTold(t *testing.T) {
	messages := []memory.PayloadMessage{{Role: "user", Provider: "claude"}, {Role: "assistant", CachePoint: true}}
	g := guard220(injectAnswer{Delivery: store.Delivery{Block: "memory"}}, messages, cacheObservation{})
	if g.InsertionIndex != 1 || g.Verdict != "risk" || !slices.Contains(g.Reasons, "explicit_before_cache_point") {
		t.Fatalf("%+v", g)
	}
}

// 2.2: an input improved before a cache point is a warning only where the
// provider gets the cache point; the cost is told only with a usage.
func TestCacheGuardRewriteAndCostByProvider(t *testing.T) {
	payload := []store.TextPrint{cachePrint("system", "preset"), cachePrint("user", "before")}
	assess := func(name string, usage *memory.MeasuredCacheUsage) cacheGuard {
		messages := []memory.PayloadMessage{{Role: "system", Provider: name, CacheMonitor: usage != nil, CacheUsage: usage}, {Role: "user", CachePoint: true}}
		p, check := memory.ResolveCachePlacement(messages, "auto", "")
		a := injectAnswer{DeliveryID: 7, Placement: p, Input: &inputRewrite{From: "before", To: "after"}}
		return a.assessCache(messages, payload, check, cacheObservation{settings: store.CacheSettings{CacheInputRatePer1M: 1}}, false, false)
	}
	for name, want := range map[string]bool{"claude": true, "": true, "openai": false, "gemini": false} {
		if g := assess(name, nil); slices.Contains(g.Reasons, "input_rewrite_before_cache_point") != want || g.CacheCost != nil {
			t.Errorf("%q: %+v", name, g)
		}
	}
	tokens, cached := 1000, 0
	g := assess("openai", &memory.MeasuredCacheUsage{DeliveryID: 7, InputTokens: &tokens, CachedInputTokens: &cached})
	if g.CacheCost == nil || g.CacheCost.CostSource != costEstimated || *g.CacheCost.ActualCostUSD != 0.001 {
		t.Fatalf("cost with the user's rate: %+v", g.CacheCost)
	}
	// a usage of another answer, or of no known one, is not this chat's cost
	for _, id := range []int64{0, 6} {
		if g := assess("openai", &memory.MeasuredCacheUsage{DeliveryID: id, InputTokens: &tokens, CachedInputTokens: &cached}); g.UsageStatus != "unattributed" || g.CacheCost != nil {
			t.Fatalf("delivery %d: %s %+v", id, g.UsageStatus, g.CacheCost)
		}
	}
}

// Jobs of several models, or of one not named, are told as such.
func TestCriticCacheUseTellsTheModels(t *testing.T) {
	h := hudFixture(t, "", 0)
	raw := dbSQL(t, h.db)
	for i, row := range []struct{ session, model string }{{"chat:one", "m1"}, {"chat:one", " m1 "}, {"chat:two", "m1"}, {"chat:two", "m2"}, {"chat:part", "m1"}, {"chat:part", ""}, {"chat:none", ""}} {
		if _, err := raw.Exec(`INSERT INTO gen_jobs (session_key, turn_id, source_key, source, state, attempts, model, cache_read_tokens, prompt_tokens, created_at) VALUES (?, ?, 'use', '{}', 'done', 1, ?, 1, 2, NOW())`,
			row.session, 900+i, row.model); err != nil {
			t.Fatal(err)
		}
	}
	for session, want := range map[string]store.CriticCacheUse{"chat:one": {DistinctModels: 1, SingleModel: "m1"}, "chat:two": {DistinctModels: 2}, "chat:part": {DistinctModels: 2}, "chat:none": {DistinctModels: 1}, "chat:empty": {}} {
		got, err := h.db.CriticCacheUse(session)
		if err != nil || got.DistinctModels != want.DistinctModels || got.SingleModel != want.SingleModel {
			t.Fatalf("%s: %+v %v, want %+v", session, got, err, want)
		}
	}
}

// A read count that a job did not tell is told as missing, never as 0.
func TestRuntimeTellsCriticReadMissing(t *testing.T) {
	h := hudFixture(t, "http://127.0.0.1:9", 0)
	raw := dbSQL(t, h.db)
	for i, row := range []struct {
		session string
		read    any
	}{{"chat:untold", nil}, {"chat:part", nil}, {"chat:part", 40}, {"chat:told", 0}} {
		if _, err := raw.Exec(`INSERT INTO gen_jobs (session_key, turn_id, source_key, source, state, attempts, model, cache_read_tokens, cache_write_tokens, prompt_tokens, created_at) VALUES (?, ?, 'use', '{}', 'done', 1, 'claude-sonnet-5-6', ?, 900, 100, NOW())`,
			row.session, 900+i, row.read); err != nil {
			t.Fatal(err)
		}
	}
	routes := observe.NewServer(nil)
	routes.Routes = map[string]http.HandlerFunc{}
	registerV2(routes, map[string]http.HandlerFunc{}, h, h.st, &maintenance{})
	for chat, want := range map[string]struct {
		read    int64
		missing bool
	}{"untold": {0, true}, "part": {40, true}, "told": {0, false}, "none": {0, false}} {
		use, err := h.db.CriticCacheUse("chat:" + chat)
		if err != nil || use.Read != want.read || use.ReadMissing != want.missing {
			t.Fatalf("%s: %+v %v", chat, use, err)
		}
		a := callMem(t, routes.Routes["/v2/runtime"], "GET", "/v2/runtime?chat_id="+chat, "")
		if a.Code != 200 || a.V["critic_cache_read_tokens"] != float64(want.read) || (a.V["critic_cache_read_missing"] == true) != want.missing {
			t.Fatalf("%s: %d %s", chat, a.Code, a.Raw)
		}
		if chat == "none" {
			continue
		}
		cost := a.V["critic_cache"].(map[string]any)["cost"].(map[string]any)
		for _, key := range []string{"cached_input_tokens", "hit_pct", "total_input_tokens"} {
			if _, told := cost[key]; told == want.missing {
				t.Fatalf("%s: %s in %v", chat, key, cost)
			}
		}
	}
}

// 2.2 C4: the chat's own memory calls, only those that reported a cache count.
func TestRuntimeTellsCriticCacheUse(t *testing.T) {
	h := hudFixture(t, "", 0)
	raw := dbSQL(t, h.db)
	for i, row := range []struct {
		session             string
		read, write, prompt any
	}{{"chat:A", 40, 7, 100}, {"chat:A", 2, nil, 50}, {"chat:A", nil, nil, 999}, {"chat:B", 5, 5, 5}} {
		if _, err := raw.Exec(`INSERT INTO gen_jobs (session_key, turn_id, source_key, source, state, attempts, cache_read_tokens, cache_write_tokens, prompt_tokens, created_at) VALUES (?, ?, 'use', '{}', 'done', 1, ?, ?, ?, NOW())`,
			row.session, 900+i, row.read, row.write, row.prompt); err != nil {
			t.Fatal(err)
		}
	}
	routes := observe.NewServer(nil)
	routes.Routes = map[string]http.HandlerFunc{}
	registerV2(routes, map[string]http.HandlerFunc{}, h, h.st, &maintenance{})
	for chat, want := range map[string][3]float64{"A": {42, 7, 150}, "none": {}} {
		a := callMem(t, routes.Routes["/v2/runtime"], "GET", "/v2/runtime?chat_id="+chat, "")
		if a.Code != 200 || a.V["critic_cache_read_tokens"] != want[0] || a.V["critic_cache_write_tokens"] != want[1] || a.V["critic_prompt_tokens"] != want[2] {
			t.Fatalf("%s: %d %v %v %v, want %v", chat, a.Code, a.V["critic_cache_read_tokens"], a.V["critic_cache_write_tokens"], a.V["critic_prompt_tokens"], want)
		}
	}
}
