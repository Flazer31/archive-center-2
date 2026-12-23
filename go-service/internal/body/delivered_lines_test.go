package body

import (
	"reflect"
	"testing"
)

func TestDeliveredLinesWithBudget(t *testing.T) {
	names := []string{"Jane [story fact, public]: pregnancy confirmed Day 8", "note: Alpha", "tendency Beta"}
	var states []State
	var want []DeliveredLine
	var wantTendencies []DeliveredLine
	for _, name := range names {
		states = append(states, State{Who: name, Recovery: true, Pending: true, Tendency: &Tendency{Phase: "recovery", Words: []string{"tired"}}})
		payload := "[story fact, private]: recovering"
		want = append(want, DeliveredLine{Kind: "body_fact", Person: name, Line: "- body " + name + " " + payload, Payload: payload})
		payload = "[felt by her]: recovery — tired"
		wantTendencies = append(wantTendencies, DeliveredLine{Kind: "body_tendency", Person: name, Line: "- body tendency " + name + " " + payload, Payload: payload})
	}
	want = append([]DeliveredLine{{Kind: "body_note", Line: PendingLine}}, want...)
	name := func(id string) string { return id }
	for _, tc := range []struct {
		header string
		want   []DeliveredLine
		render func([]State, func(string) string, int) ([]string, []DeliveredLine)
		plain  func([]State, func(string) string, int) []string
	}{
		{Header, want, DeliveredLinesWithBudget, LinesWithBudget},
		{TendencyHeader, wantTendencies, DeliveredTendencyLinesWithBudget, TendencyLinesWithBudget},
	} {
		lines, delivered := tc.render(states, name, 3000)
		if !reflect.DeepEqual(delivered, tc.want) {
			t.Fatalf("structured projection: got %+v, want %+v", delivered, tc.want)
		}
		for _, budget := range []int{0, len([]rune(tc.header)) + 1, 500, 3000} {
			lines, delivered = tc.render(states, name, budget)
			if !reflect.DeepEqual(lines, tc.plain(states, name, budget)) {
				t.Fatalf("budget %d: text path differs", budget)
			}
			if len(lines) > 0 && lines[0] == TendencyHeader {
				lines = lines[1:]
			}
			if len(lines) != len(delivered) {
				t.Fatalf("budget %d: line/projection length differs", budget)
			}
			for i, item := range delivered {
				if lines[i] != item.Line {
					t.Fatalf("budget %d: wrong order: %+v", budget, item)
				}
			}
		}
	}
}
