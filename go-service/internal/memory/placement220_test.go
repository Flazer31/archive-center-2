package memory

import (
	"reflect"
	"testing"
)

// 2.2 opt-in: a cache point on the last user message goes to the reply before
// it, one for one, so the memory joins nothing that is cached.
func TestShiftTerminalCachePoint(t *testing.T) {
	sys, user, reply := PayloadMessage{Role: "system"}, PayloadMessage{Role: "user"}, PayloadMessage{Role: "assistant"}
	cached, empty := PayloadMessage{Role: "user", CachePoint: true}, PayloadMessage{Role: "assistant", Empty: true}
	control := PayloadMessage{Role: "user", CachePoint: true, CacheControl: map[string]any{"type": "ephemeral"}}
	for _, tc := range []struct {
		name     string
		messages []PayloadMessage
		want     *CachePointShift
	}{
		{"terminal user", []PayloadMessage{sys, user, reply, cached}, &CachePointShift{3, 2}},
		{"prefill after it", []PayloadMessage{sys, user, reply, cached, reply}, &CachePointShift{3, 2}},
		{"past an empty reply", []PayloadMessage{sys, user, reply, user, empty, cached}, &CachePointShift{5, 2}},
		{"only an empty reply", []PayloadMessage{sys, user, empty, cached}, nil},
		{"no reply", []PayloadMessage{sys, cached}, nil},
		// Empty is how the plugin tells "" and whitespace alike
		{"an empty source", []PayloadMessage{sys, user, reply, {Role: "user", CachePoint: true, Empty: true}}, nil},
		{"an empty source before a prefill", []PayloadMessage{sys, user, reply, {Role: "user", CachePoint: true, Empty: true}, reply}, nil},
		{"explicit cache_control", []PayloadMessage{sys, user, reply, control}, nil},
		{"already on the reply", []PayloadMessage{sys, user, {Role: "assistant", CachePoint: true}, user}, nil},
		{"no cache point", []PayloadMessage{sys, user, reply, user}, nil},
		{"no messages", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := append([]PayloadMessage(nil), tc.messages...)
			s := ShiftTerminalCachePoint(tc.messages, "auto", "")
			if !reflect.DeepEqual(before, append([]PayloadMessage(nil), tc.messages...)) {
				t.Fatal("the messages given were changed")
			}
			if tc.want == nil {
				if s != nil {
					t.Fatalf("shifted: %+v", s)
				}
				return
			}
			if s == nil || s.Shift != *tc.want {
				t.Fatalf("shift %+v, want %+v", s, *tc.want)
			}
			if _, check := ResolveCachePlacement(tc.messages, "auto", ""); !check.TerminalMerge {
				t.Fatalf("the fixture has no merge: %+v", check)
			}
			if s.Check.MergeRisk || s.Check.TerminalMerge || s.Placement.Index != tc.want.From {
				t.Fatalf("placement %+v, check %+v", s.Placement, s.Check)
			}
			if got, want := CachePointCount(s.Messages), CachePointCount(tc.messages); got != want {
				t.Fatalf("%d cache points, want %d", got, want)
			}
		})
	}
}
