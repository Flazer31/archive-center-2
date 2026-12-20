package memory

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestPhase6InvalidKindCannotBeInferred(t *testing.T) {
	out, _ := Parse(`{"memories":[{"id":"m1","kind":"bogus","mode":"의무","body":"Invalid promise"},{"id":"m2","kind":"","mode":"의무","body":"Valid promise"}]}`)
	if len(out.Memories) != 2 || !out.Memories[0].InvalidKind || out.Memories[0].Kind != "" || InferMemoryKind(&out.Memories[0]) || out.Memories[1].Kind != "fact" {
		t.Fatalf("kind inference: %+v", out.Memories)
	}
}

func TestNormalizeMemoryKind(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"event", "event"}, {" Fact ", "fact"}, {"\tVIEW\n", "view"},
		{"", ""}, {" ", ""}, {"unknown", ""}, {strings.Repeat("x", 17), ""},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got, ok := NormalizeMemoryKind(tc.raw)
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("NormalizeMemoryKind(%q) = %q, %v", tc.raw, got, ok)
			}
		})
	}
}

func TestNormalizeSceneChange(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{" OPEN ", "open"}, {"Continue", "continue"}, {"\tCLOSE\n", "close"},
		{"", ""}, {" ", ""}, {"unknown", ""}, {"open|continue|close", ""},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got, ok := NormalizeSceneChange(tc.raw)
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("NormalizeSceneChange(%q) = %q, %v", tc.raw, got, ok)
			}
		})
	}
}

func TestParseNormalizesKindsAcrossReturnPaths(t *testing.T) {
	const raw = `{"memories":[{"id":"m1","kind":" Fact ","body":"valid"},{"id":"m2","kind":"12345678901234567","body":"long"},{"id":"m3","kind":"unknown","body":"unknown"},{"ref":"M42","q":"mentioned"}],"scenes":[{"id":"s1","change":" OPEN "},{"ref":"S42","change":"open|continue|close"}]}`
	for _, tc := range []struct{ name, raw, salvage string }{
		{"valid", raw, ""},
		{"incomplete", strings.TrimSuffix(raw, "}"), "salvaged"},
		{"shape_error", strings.TrimSuffix(raw, "}") + `,"entities":[42]}`, "salvaged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, notes := Parse(tc.raw)
			if len(out.Memories) != 4 || len(out.Scenes) != 2 {
				t.Fatalf("items lost: %+v; notes %v", out, notes)
			}
			for i, want := range []string{"fact", "", "", ""} {
				if out.Memories[i].Kind != want {
					t.Errorf("memory %d kind = %q, want %q", i, out.Memories[i].Kind, want)
				}
			}
			if !reflect.DeepEqual(out.Memories[3], Memory{Ref: "M42", Q: "mentioned"}) {
				t.Errorf("mention changed: %+v", out.Memories[3])
			}
			if out.Scenes[0].Change != "open" || out.Scenes[1].Change != "" {
				t.Errorf("scene changes: %+v", out.Scenes)
			}
			joined := strings.Join(notes, "\n")
			for _, original := range []string{"12345678901234567", "unknown", "open|continue|close"} {
				if !strings.Contains(joined, fmt.Sprintf("%q", original)) {
					t.Errorf("missing original %q in notes: %v", original, notes)
				}
			}
			if tc.salvage != "" && !strings.Contains(joined, tc.salvage) {
				t.Fatalf("recovery path not exercised: %v", notes)
			}
		})
	}
}
