package memory

import "testing"

func TestU5Placement(t *testing.T) {
	msgs := []PayloadMessage{{Role: "system", Marker: true}, {Role: "user"}, {Role: "assistant", CachePoint: true}, {Role: "system", Marker: true}, {Role: "user"}, {Role: "assistant"}}
	for _, tc := range []struct {
		mode  string
		index int
	}{{"auto", 4}, {"", 4}, {"before_latest_user", 4}, {"after_anchor_marker", 4}, {"after_last_cache_point", 3}, {"after_first_system", 1}, {"end", 6}} {
		if got := ResolvePlacement(msgs, tc.mode, "<anchor>"); got.Index != tc.index {
			t.Errorf("%q: %+v", tc.mode, got)
		}
	}
	for _, mode := range PlacementModes {
		t.Run(mode, func(t *testing.T) {
			for _, messages := range [][]PayloadMessage{nil, {{Role: "system"}, {Role: "assistant"}}, {{Role: "user"}, {Role: "system"}, {Role: "assistant"}}} {
				got := ResolvePlacement(messages, mode, "absent")
				expected := 0
				switch mode {
				case "end":
					expected = len(messages)
				case "after_first_system":
					for i, m := range messages {
						if m.Role == "system" {
							expected = i + 1
							break
						}
					}
				case "auto":
					expected = len(messages)
					for i, m := range messages {
						if m.Role == "user" {
							expected = i
						}
					}
				default:
					found := false
					for i, m := range messages {
						if m.Role == "user" {
							expected = i
							found = true
						}
					}
					if !found {
						for i, m := range messages {
							if m.Role == "system" {
								expected = i + 1
								break
							}
						}
					}
				}
				if got.Index != expected {
					t.Fatalf("missing target: %+v messages=%+v expected %d", got, messages, expected)
				}
			}
		})
	}
}

func TestPlacementCacheBoundaryReversal(t *testing.T) {
	messages := []PayloadMessage{
		{Role: "system", Marker: true}, {Role: "user"}, {Role: "assistant", CachePoint: true}, {Role: "user"},
	}
	auto, guard := ResolveCachePlacement(messages, "auto", "anchor")
	if auto.Index != 3 || !guard.AnchorBeforeCache || guard.MergeRisk {
		t.Fatalf("auto moved before cache or lost anchor warning: %+v %+v", auto, guard)
	}
	explicit, _ := ResolveCachePlacement(messages, "after_anchor_marker", "anchor")
	if explicit.Index != 1 || explicit.Resolved != "after_anchor_marker" {
		t.Fatalf("explicit anchor moved: %+v", explicit)
	}
}

func TestPlacementTerminalCachedUserMerge(t *testing.T) {
	messages := []PayloadMessage{
		{Role: "system"}, {Role: "user", CacheControl: map[string]any{}}, {Role: "system"}, {Role: "user"},
	}
	terminal, guard := ResolveCachePlacement(messages, "auto", "")
	if terminal.Index != 3 || !guard.MergeRisk || !guard.TerminalMerge {
		t.Fatalf("terminal sequence: %+v %+v", terminal, guard)
	}
	messages = append(messages, PayloadMessage{Role: "assistant"}, PayloadMessage{Role: "user"})
	later, guard := ResolveCachePlacement(messages, "auto", "")
	if later.Index != 5 || guard.MergeRisk {
		t.Fatalf("safe latest user: %+v %+v", later, guard)
	}
	messages[2].Marker = true
	later, guard = ResolveCachePlacement(messages, "auto", "anchor")
	if later.Index != 5 || !guard.MergeAvoided {
		t.Fatalf("did not advance to earliest safe boundary: %+v %+v", later, guard)
	}
	explicit, guard := ResolveCachePlacement(messages, "after_anchor_marker", "anchor")
	if explicit.Index != 3 || !guard.MergeRisk || guard.MergeAvoided {
		t.Fatalf("explicit merge changed placement: %+v %+v", explicit, guard)
	}
}

// 2.2 B1: avoiding a merge never puts memory after a trailing prefill, and a
// merge that stays is reported.
func TestPlacementKeepsPrefillLast(t *testing.T) {
	cached := PayloadMessage{Role: "user", CachePoint: true}
	assistant, user := PayloadMessage{Role: "assistant"}, PayloadMessage{Role: "user"}
	anchored := cached
	anchored.Marker = true
	for _, tc := range []struct {
		name                    string
		messages                []PayloadMessage
		index                   int
		avoided, risk, terminal bool
	}{
		{"cached user, prefill", []PayloadMessage{cached, assistant}, 1, false, true, true},
		{"system after the user, prefill", []PayloadMessage{cached, {Role: "system"}, assistant}, 1, false, true, true},
		{"split prefill", []PayloadMessage{cached, assistant, {Role: "system"}, assistant}, 1, false, true, true},
		{"cached system, user, prefill", []PayloadMessage{{Role: "system", CachePoint: true}, user, assistant}, 2, true, false, false},
		{"reply, latest user", []PayloadMessage{anchored, assistant, user}, 2, true, false, false},
		{"reply, latest user, prefill", []PayloadMessage{anchored, assistant, user, assistant}, 2, true, false, false},
		// already after the reply: there is no merge to avoid
		{"reply, latest user, no anchor", []PayloadMessage{cached, assistant, user}, 2, false, false, false},
		// a cache point or the anchor on the prefill itself
		{"cached prefill", []PayloadMessage{user, {Role: "assistant", CachePoint: true}}, 1, false, false, false},
		{"anchored prefill", []PayloadMessage{user, {Role: "assistant", Marker: true}, assistant}, 1, false, false, false},
		{"anchored prefill, cached system", []PayloadMessage{{Role: "system", CachePoint: true}, user, {Role: "assistant", Marker: true}, assistant}, 2, false, false, false},
	} {
		p, check := ResolveCachePlacement(tc.messages, "auto", "<anchor>")
		if p.Index != tc.index || check.MergeAvoided != tc.avoided || check.MergeRisk != tc.risk || check.TerminalMerge != tc.terminal {
			t.Errorf("%s: %+v %+v", tc.name, p, check)
		}
	}
	// an explicit place is the user's own
	for mode, want := range map[string]int{"end": 3, "after_anchor_marker": 2, "after_last_cache_point": 2} {
		if p := ResolvePlacement([]PayloadMessage{user, {Role: "assistant", Marker: true, CachePoint: true}, assistant}, mode, "<anchor>"); p.Index != want {
			t.Errorf("%s: %+v, want %d", mode, p, want)
		}
	}
	for _, tc := range []struct {
		messages []PayloadMessage
		want     bool
	}{
		{nil, false}, {[]PayloadMessage{user}, false}, {[]PayloadMessage{assistant}, false},
		{[]PayloadMessage{user, assistant, user}, false}, {[]PayloadMessage{user, assistant}, true},
		{[]PayloadMessage{user, {Role: "system"}, {Role: "Assistant"}}, true},
	} {
		if got := HasPrefill(tc.messages); got != tc.want {
			t.Errorf("HasPrefill(%+v) = %v", tc.messages, got)
		}
	}
}

func TestPlacementLeadingCachedSystemMerge(t *testing.T) {
	messages := []PayloadMessage{{Role: "system", CachePoint: true}, {Role: "user"}}
	p, check := ResolveCachePlacement(messages, "auto", "")
	if p.Index != 2 || !check.LeadingSystemMerge || !check.MergeAvoided || check.MergeRisk {
		t.Fatalf("leading Claude system was not preserved at earliest safe boundary: %+v %+v", p, check)
	}
	p, check = ResolveCachePlacement(messages[:1], "auto", "")
	if p.Index != 1 || !check.MergeRisk || !check.LeadingSystemMerge || check.TerminalMerge {
		t.Fatalf("system-only cache was reported as a terminal user: %+v %+v", p, check)
	}
}

func TestU5CacheObservations(t *testing.T) {
	for _, m := range []PayloadMessage{{CachePoint: true}, {CacheControl: map[string]any{"type": "ephemeral"}}, {IsCache: true}} {
		messages := []PayloadMessage{{Role: "system"}, m, {Role: "assistant"}}
		if got := ResolvePlacement(messages, "after_last_cache_point", ""); got.Index != 2 || got.Resolved != "after_last_cache_point" {
			t.Fatal("lost observed cache point")
		}
	}
	for _, m := range []PayloadMessage{{}, {CachePoint: false}, {IsCache: float64(0)}, {CacheControl: ""}} {
		messages := []PayloadMessage{{Role: "system"}, m, {Role: "assistant"}}
		if got := ResolvePlacement(messages, "after_last_cache_point", ""); got.Index != 1 || got.Resolved != "after_first_system" {
			t.Fatal("invented cache point")
		}
	}
}
