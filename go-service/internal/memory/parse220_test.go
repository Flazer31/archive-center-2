package memory

import (
	"reflect"
	"strings"
	"testing"
)

// 2.2: the counts tell what a small model's broken answer lost; every item
// that reads is kept, exactly as Parse keeps it.
func TestParseDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      ParseDiagnostics
	}{
		{"whole", `{"memories":[{"id":"m1","kind":"fact","body":"a"},{"ref":"M4","q":"b"}],"scenes":[{"id":"s1","change":"open"}]}`,
			ParseDiagnostics{ItemsKept: 3}},
		{"cut off", `{"memories":[{"id":"m1","kind":"fact","body":"a"},{"id":"m2","mode":"의무","body":"b"},{"id":"m3","kind":"ev`,
			ParseDiagnostics{TruncatedRecovered: 2, MissingKindRecovered: 1, DroppedBadShape: 1, ItemsKept: 2}},
		{"not an item, no body", `{"entities":[42],"memories":[{"id":"m1","kind":"fact","body":"a"},{"q":"b"}]}`,
			ParseDiagnostics{DroppedNoBody: 1, DroppedBadShape: 1, ItemsKept: 1}},
		{"after thinking", "<think>a plan</think>\n" + `{"memories":[{"id":"m1","slot":"위치","body":"a"}]}`,
			ParseDiagnostics{MissingKindRecovered: 1, ItemsKept: 1}},
		{"nothing", "only words", ParseDiagnostics{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := FinalOutput(tc.raw)
			out, notes, got := ParseWithDiagnostics(text)
			if got != tc.want {
				t.Fatalf("got %+v, want %+v (notes %v)", got, tc.want, notes)
			}
			plain, plainNotes := Parse(text)
			if !reflect.DeepEqual(out, plain) || !reflect.DeepEqual(notes, plainNotes) {
				t.Fatal("the counts changed what is read")
			}
			if got.Any() != (tc.want != ParseDiagnostics{ItemsKept: tc.want.ItemsKept}) {
				t.Fatalf("Any() = %v for %+v", got.Any(), got)
			}
		})
	}
}

// The log line is counts only.
func TestParseDiagnosticsLineHasNoText(t *testing.T) {
	_, _, d := ParseWithDiagnostics(`{"entities":["PRIVATE-WORDS"],"memories":[{"id":"m1","kind":"fact","body":"PRIVATE-WORDS"}]}`)
	if !d.Any() || strings.Contains(d.String(), "PRIVATE") || !strings.Contains(d.String(), "kept=1") {
		t.Fatalf("line %q", d.String())
	}
}
