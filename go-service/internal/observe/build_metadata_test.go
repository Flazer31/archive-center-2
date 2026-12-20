package observe

import (
	"encoding/json"
	"runtime/debug"
	"testing"
)

func TestBuildMetadataPrecedence(t *testing.T) {
	vcs := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.modified", Value: "true"}, {Key: "vcs.revision", Value: "from-vcs"}}}
	for _, tc := range []struct {
		name, commit, dirty string
		info                *debug.BuildInfo
		wantCommit          string
		wantDirty           bool
	}{
		{"dirty override", "  linked\t", "true", vcs, "linked", true},
		{"numeric override", "linked", "1", nil, "linked", true},
		{"clean override", "linked", "false", vcs, "linked", false},
		{"invalid dirty override", "linked", "yes", vcs, "linked", false},
		{"vcs fallback", " ", "false", vcs, "from-vcs", true},
		{"clean vcs fallback", "", "true", &debug.BuildInfo{Settings: vcs.Settings[1:]}, "from-vcs", false},
		{"no build info", "", "1", nil, "unknown", false},
		{"missing revision", "", "", &debug.BuildInfo{Settings: vcs.Settings[:1]}, "unknown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			commit, dirty := resolveBuildMetadata(tc.commit, tc.dirty, tc.info)
			if commit != tc.wantCommit || dirty != tc.wantDirty {
				t.Fatalf("metadata = %q, %t; want %q, %t", commit, dirty, tc.wantCommit, tc.wantDirty)
			}
		})
	}
}

func TestBuildMetadataRoutes(t *testing.T) {
	t.Cleanup(func(commit, dirty string) func() {
		return func() { BuildCommit, BuildDirty = commit, dirty }
	}(BuildCommit, BuildDirty))
	BuildCommit, BuildDirty = "  8ebb0c4  ", "1"
	if commit, dirty := BuildMetadata(); commit != "8ebb0c4" || !dirty {
		t.Fatalf("build metadata = %q, %t", commit, dirty)
	}
	s := NewServer(&memSink{})
	for _, route := range []string{"/version", "/diagnostics/report"} {
		rec := do(t, s.Handler(), "GET", route, "")
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
			t.Fatalf("%s: %d %s", route, rec.Code, rec.Body)
		}
		if out["build_commit"] != "8ebb0c4" || out["build_dirty"] != true || out["version"] != "1.11.0" || out["machine_version"] != "1.11.0" {
			t.Fatalf("%s: %v", route, out)
		}
	}
}
