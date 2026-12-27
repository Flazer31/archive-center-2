package main

import (
	"math"
	"testing"

	"archivecenter2/goservice/internal/provider"
)

// The capability comes beside the existing keys, with the custom address
// completed and its query values masked.
func TestWave3AModelCapabilities(t *testing.T) {
	out := v2ModelCapabilities("openai", "gpt-5", "low", "https://x/v1?key=q-secret")
	for _, key := range []string{"reasoning_choices", "reasoning_value", "preset_targets", "tier_support", "claude_cache_supported"} {
		if _, ok := out[key]; !ok {
			t.Errorf("%s is gone", key)
		}
	}
	c, ok := out["provider_capability"].(provider.Capability)
	if !ok || c.Transport != "chat" || c.Endpoint != "https://x/v1/chat/completions?key=***" || len(c.Tiers) != 3 {
		t.Errorf("capability %+v", out["provider_capability"])
	}
}

// The embedding and decision roles are described by the API they call.
func TestWave3ARoleCapabilities(t *testing.T) {
	for role, want := range map[string]struct {
		model    v2RoleModel
		endpoint string
	}{
		"critic":    {v2RoleModel{Provider: "gemini", Model: "g", URL: "https://x/v1beta"}, "https://x/v1beta/models/g:generateContent"},
		"embedding": {v2RoleModel{Provider: "gemini", Model: "g", URL: "https://x/v1beta"}, "https://x/v1beta/models/g:embedContent"},
		"decision":  {v2RoleModel{Provider: "gemini", Model: "g", URL: "https://x/v1beta"}, "https://x/v1beta/decisions"},
	} {
		c, _ := v2RoleCapabilities(role, want.model)["provider_capability"].(provider.Capability)
		if c.Endpoint != want.endpoint {
			t.Errorf("%s: %q, want %q", role, c.Endpoint, want.endpoint)
		}
	}
}

// 2.2 B3: only the critic names a reusable prompt prefix, so only its role
// offers the Claude cache choice.
func TestClaudeCacheIsTheCriticsOnly(t *testing.T) {
	m := v2RoleModel{Provider: "claude", Model: "claude-sonnet-4-6"}
	for _, role := range []string{"critic", "preprocess", "narrative", "embedding", "decision"} {
		if got := v2RoleCapabilities(role, m)["claude_cache_supported"]; got != (role == "critic") {
			t.Errorf("%s: claude_cache_supported = %v", role, got)
		}
	}
}

// A number that is no probability is never cached, so it is asked again.
func TestWave3ADecisionCacheKeepsOnlyProbabilities(t *testing.T) {
	var cache decisionCache
	scene, question := decisionHash("scene"), decisionHash("question")
	for _, bad := range []float64{1.2, -0.1, math.NaN(), math.Inf(1)} {
		cache.remember(scene, question, bad)
		if p, ok := cache.lookup(scene, question); ok || cache.count != 0 {
			t.Fatalf("%v was kept as %v", bad, p)
		}
	}
	for i, good := range []float64{0, 1, 0.5} {
		id := decisionHash("good", string(rune('a'+i)))
		cache.remember(scene, id, good)
		if p, ok := cache.lookup(scene, id); !ok || p != good {
			t.Fatalf("%v: %v %v", good, p, ok)
		}
	}
}
