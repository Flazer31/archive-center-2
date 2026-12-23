package body

import (
	"fmt"
	"slices"
	"testing"
	"unicode/utf8"
)

func TestConfigurableBodyBudgets(t *testing.T) {
	var states []State
	for i := range 100 {
		states = append(states, State{
			Who:      fmt.Sprintf("사람 %03d", i),
			Recovery: true,
			Tendency: &Tendency{Phase: "recovery", Words: []string{"tired", "mild discomfort"}},
		})
	}
	name := func(id string) string { return id }
	for _, tc := range []struct {
		name           string
		header         string
		includesHeader bool
		defaultLines   func([]State, func(string) string) []string
		withBudget     func([]State, func(string) string, int) []string
	}{
		{"body", Header, false, Lines, LinesWithBudget},
		{"tendency", TendencyHeader, true, TendencyLines, TendencyLinesWithBudget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cost := func(lines []string) int {
				if len(lines) == 0 {
					return 0
				}
				n := 0
				if !tc.includesHeader {
					n = utf8.RuneCountInString(tc.header) + 1
				}
				for _, line := range lines {
					n += utf8.RuneCountInString(line) + 1
				}
				return n
			}
			one := tc.defaultLines(states[:1], name)
			for _, budget := range []int{-1, 0, utf8.RuneCountInString(tc.header) - 1, cost(one) - 1} {
				if got := tc.withBudget(states, name, budget); got != nil {
					t.Fatalf("budget %d: expected nil, got %v", budget, got)
				}
			}
			if got := tc.withBudget(states, name, cost(one)); !slices.Equal(got, one) {
				t.Fatalf("exact fit: %v, want %v", got, one)
			}
			if got := tc.withBudget(nil, name, 6000); got != nil {
				t.Fatalf("empty states: %v", got)
			}
			tight := tc.withBudget(states, name, 500)
			standard := tc.withBudget(states, name, 3000)
			wide := tc.withBudget(states, name, 6000)
			if !slices.Equal(standard, tc.defaultLines(states, name)) {
				t.Fatal("default budget changed")
			}
			if len(tight) == 0 || len(tight) >= len(standard) || len(standard) >= len(wide) {
				t.Fatalf("line counts: tight=%d default=%d wide=%d", len(tight), len(standard), len(wide))
			}
			for budget, lines := range map[int][]string{500: tight, 3000: standard, 6000: wide} {
				if n := cost(lines); n > budget {
					t.Fatalf("budget %d: emitted %d runes", budget, n)
				}
			}
		})
	}
}
