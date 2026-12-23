package store

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestV20ManagedReadyOffline(t *testing.T) {
	id := strings.Repeat("a", 64)
	marker := `{"schema_version":20,"db_id":"` + id + `"}`
	for _, tc := range []struct {
		name, marker, missing, directory string
		effects, ready                   bool
	}{
		{name: "complete", marker: marker, ready: true},
		{name: "missing marker"},
		{name: "legacy marker", marker: `{"schema_version":20}`},
		{name: "invalid id", marker: `{"schema_version":20,"db_id":"` + strings.Repeat("g", 64) + `"}`},
		{name: "short id", marker: `{"schema_version":20,"db_id":"abcd"}`},
		{name: "invalid marker", marker: `{"schema_version":20`},
		{name: "trailing JSON", marker: `{"schema_version":20}{}`},
		{name: "wrong version", marker: `{"schema_version":19}`},
		{name: "wrong type", marker: `{"schema_version":"20"}`},
		{name: "missing metadata", marker: marker, missing: "ac2_schema_meta.ibd"},
		{name: "missing payload", marker: marker, missing: "gen_job_payloads.ibd"},
		{name: "missing details", marker: marker, missing: "delivery_trace_details.ibd"},
		{name: "nonregular table", marker: marker, directory: "gen_job_payloads.ibd"},
		{name: "legacy effects", marker: marker, effects: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := t.TempDir()
			dir := filepath.Join(data, "mariadb", "ac2")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(data, "mariadb", ManagedV20DBIDFile), []byte(id), 0600); err != nil {
				t.Fatal(err)
			}
			names := []string{"ac2_schema_meta.ibd", "gen_job_payloads.ibd", "delivery_trace_details.ibd"}
			if tc.effects {
				names = append(names, "effects.ibd")
			}
			for _, name := range names {
				path := filepath.Join(dir, name)
				switch name {
				case tc.missing:
					continue
				case tc.directory:
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				default:
					if err := os.WriteFile(path, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.marker != "" {
				if err := os.WriteFile(filepath.Join(data, ManagedV20ReadyFile), []byte(tc.marker), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if got := IsManagedV20ReadyOffline(data); got != tc.ready {
				t.Fatalf("ready=%t, want %t", got, tc.ready)
			}
		})
	}
}

func TestV20WriteManagedReady(t *testing.T) {
	data := t.TempDir()
	marker := filepath.Join(data, ManagedV20ReadyFile)
	if err := WriteManagedV20Ready(data); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("marker without managed database: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(data, "mariadb", "ac2"), 0700); err != nil {
		t.Fatal(err)
	}
	var dbID string
	for i := 0; i < 2; i++ {
		if err := WriteManagedV20Ready(data); err != nil {
			t.Fatal(err)
		}
		written, valid := readManagedV20Marker(data)
		raw, err := os.ReadFile(filepath.Join(data, "mariadb", ManagedV20DBIDFile))
		if !valid || err != nil || string(raw) != written.DBID {
			t.Fatalf("marker: %+v, identity: %q, error: %v", written, raw, err)
		}
		if i == 0 {
			dbID = written.DBID
		} else if written.DBID != dbID {
			t.Fatal("idempotent write changed database identity")
		}
	}
}

func createReadyDatabase(t *testing.T, data string) {
	t.Helper()
	dir := filepath.Join(data, "mariadb", "ac2")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ac2_schema_meta.ibd", "gen_job_payloads.ibd", "delivery_trace_details.ibd"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteManagedV20Ready(data); err != nil {
		t.Fatal(err)
	}
	if !IsManagedV20ReadyOffline(data) {
		t.Fatal("expected ready database fixture")
	}
}

func TestV20ManagedReadyRejectsLinkedDirectories(t *testing.T) {
	for _, rel := range []string{"mariadb", filepath.Join("mariadb", "ac2")} {
		t.Run(rel, func(t *testing.T) {
			data := t.TempDir()
			createReadyDatabase(t, data)
			link, target := filepath.Join(data, rel), filepath.Join(data, "real-directory")
			if err := os.Rename(link, target); err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS == "windows" {
				if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
					t.Fatalf("create junction: %v: %s", err, out)
				}
			} else if err := os.Symlink(target, link); err != nil {
				if errors.Is(err, os.ErrPermission) {
					t.Skipf("symlink creation denied: %v", err)
				}
				t.Fatal(err)
			}
			if IsManagedV20ReadyOffline(data) {
				t.Fatal("linked directory accepted")
			}
			if err := WriteManagedV20Ready(data); err == nil {
				t.Fatal("write accepted linked directory")
			}
		})
	}
}

func TestV20ManagedReadyRejectsReplacementDatabase(t *testing.T) {
	for _, missingID := range []bool{true, false} {
		name := "mismatched identity"
		if missingID {
			name = "missing identity"
		}
		t.Run(name, func(t *testing.T) {
			data, replacement := t.TempDir(), t.TempDir()
			createReadyDatabase(t, data)
			createReadyDatabase(t, replacement)
			dbDir := filepath.Join(data, "mariadb")
			if err := os.Rename(dbDir, filepath.Join(data, "original")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(replacement, "mariadb"), dbDir); err != nil {
				t.Fatal(err)
			}
			if missingID {
				if err := os.Remove(filepath.Join(dbDir, ManagedV20DBIDFile)); err != nil {
					t.Fatal(err)
				}
			}
			if IsManagedV20ReadyOffline(data) {
				t.Fatal("stale readiness accepted replacement database")
			}
			if err := WriteManagedV20Ready(data); err != nil {
				t.Fatal(err)
			}
			if !IsManagedV20ReadyOffline(data) {
				t.Fatal("replacement database did not receive valid identity")
			}
		})
	}
}
