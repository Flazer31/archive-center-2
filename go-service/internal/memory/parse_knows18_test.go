package memory

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestParseKnows18BodyEvents(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      []Knows
		wantNotes []string
	}{
		{"RP2_Job25", `["n1","n2"]`, []Knows{{Who: "n1"}, {Who: "n2"}}, nil},
		{"RP7_Job179", `["N63","N65"]`, []Knows{{Who: "N63"}, {Who: "N65"}}, nil},
		{"mixed", `["n1",{"who":"n2","via":"추측","extent":"부분"},{"name":"n3"}]`,
			[]Knows{{Who: "n1"}, {Who: "n2", Via: "추측", Extent: "부분"}, {Who: "n3"}},
			[]string{"unknown field body_events.knows.name"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, notes := Parse(fmt.Sprintf(`{"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","knows":%s,"unaware":["n3"]}]}`, tc.raw))
			if !slices.Equal(notes, tc.wantNotes) || len(out.BodyEvents) != 1 {
				t.Fatalf("body events = %+v, notes = %v; want one event and notes %v", out.BodyEvents, notes, tc.wantNotes)
			}
			event := out.BodyEvents[0]
			if !slices.Equal(event.Knows, tc.want) || !slices.Equal(event.Unaware, Who{"n3"}) || event.Visibility != "private" {
				t.Fatalf("body event = %+v; want knows %+v, unaware n3, private", event, tc.want)
			}
		})
	}
}

func TestParseKnows18SharedAwareness(t *testing.T) {
	out, notes := Parse(`{
		"memories":[{"id":"m1","kind":"fact","body":"The appointment was confirmed.","knows":["n1"]}],
		"entities":[{"id":"n1","name":"Alex","knows":["n1"]}],
		"links":[{"id":"l1","from":"m1","rel":"recalls","to":"M1","knows":["n1"]}]
	}`)
	if len(notes) != 0 || len(out.Memories) != 1 || len(out.Entities) != 1 || len(out.Links) != 1 {
		t.Fatalf("output = %+v, notes = %v", out, notes)
	}
	want := []Knows{{Who: "n1"}}
	if !slices.Equal(out.Memories[0].Knows, want) || !slices.Equal(out.Entities[0].Knows, want) || !slices.Equal(out.Links[0].Knows, want) {
		t.Fatalf("output = %+v; want knows %+v on memory, entity and link", out, want)
	}
}

func TestParseKnows18Salvage(t *testing.T) {
	for _, bad := range []string{`17`, `[]`, `true`, `{"who":17}`, `{"who":"n2","via":17}`, `{"name":17}`, `{"name":null}`} {
		out, notes := Parse(`{"body_events":[{"kind":"pregnancy_confirmed","who":"n1","knows":["n1",` + bad + `]}]}`)
		if len(out.BodyEvents) != 1 || !slices.Equal(out.BodyEvents[0].Knows, []Knows{{Who: "n1"}}) {
			t.Fatalf("%s: body events = %+v, notes = %v", bad, out.BodyEvents, notes)
		}
		if !slices.ContainsFunc(notes, func(note string) bool {
			return strings.HasSuffix(note, "fields of the wrong shape were left out of an item: knows[1]")
		}) {
			t.Fatalf("%s: notes = %v; want knows[1] shape warning", bad, notes)
		}
	}
}

func TestParseKnows18Null(t *testing.T) {
	got := Knows{Who: "n1", Via: "추측"}
	if err := json.Unmarshal([]byte(" null "), &got); err != nil || got != (Knows{}) {
		t.Fatalf("null decoded to %+v, %v; want zero Knows", got, err)
	}
}
