package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/packageupdate"
	"archivecenter2/goservice/internal/store"
)

func TestManagedDBV2PlusBackupMigrateRestore(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	bin := filepath.Join(target, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	name := "ac2"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	// A subprocess verifies the real migration arguments and simulates a
	// change to the data directory before the updater rolls back.
	source := filepath.Join(root, "fixture.go")
	if err := os.WriteFile(source, []byte(`package main
import ("os"; "path/filepath"; "slices")
func main() {
	args := os.Args[1:]
	if len(args) != 6 || !slices.Equal(args, []string{"-managed", "-migration-only", "-data", args[3], "-port", "12345"}) {
		os.Exit(2)
	}
	if err := os.WriteFile(filepath.Join(args[3], "mariadb", "ac2", "gen_jobs.ibd"), []byte("migrated"), 0600); err != nil {
		panic(err)
	}
}
`), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, name), source).CombinedOutput(); err != nil {
		t.Fatalf("build migration fixture: %v\n%s", err, out)
	}
	for _, next := range []string{"2.3.0", "3.0.0", "2.2.0-rc1"} {
		t.Run(next, func(t *testing.T) {
			root := t.TempDir()
			data, backup := filepath.Join(root, "data"), filepath.Join(root, "backup")
			schema := filepath.Join(data, "mariadb", "ac2")
			for _, dir := range []string{schema, backup} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range []string{"ac2_schema_meta.ibd", "gen_job_payloads.ibd", "delivery_trace_details.ibd", "gen_jobs.ibd"} {
				if err := os.WriteFile(filepath.Join(schema, file), []byte(file), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.WriteManagedV20Ready(data); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(data, store.ManagedV20ReadyFile)
			ready, err := os.ReadFile(marker)
			if err != nil || !store.IsManagedV20ReadyOffline(data) {
				t.Fatalf("fixture readiness: %v", err)
			}
			h := managedDBHooks{root: root, args: []string{"-port", "12345"}, timeout: 10 * time.Second}
			c := packageupdate.DBCheckpoint{DataDir: data, BackupDir: backup, TargetDir: target, OldVersion: "2.2.0", NewVersion: next}
			unlock, err := packageupdate.LockDatabaseOffline(data)
			if err != nil {
				t.Fatal(err)
			}
			_, backed, err := h.Backup(c)
			unlock()
			if err == nil || backed {
				t.Fatalf("backup with held database lock: %t, %v", backed, err)
			}
			digest, backed, err := h.Backup(c)
			if err != nil || !backed || digest == "" {
				t.Fatalf("backup: %q %t %v", digest, backed, err)
			}
			c.Generation, c.HasBackup = digest, backed
			if err := h.Migrate(c); err != nil {
				t.Fatal(err)
			}
			job := filepath.Join(schema, "gen_jobs.ibd")
			checkJob := func(want string) {
				t.Helper()
				if got, err := os.ReadFile(job); err != nil || string(got) != want {
					t.Fatalf("database contents = %q, want %q: %v", got, want, err)
				}
			}
			checkJob("migrated")
			c.Generation = "wrong digest"
			if err := h.Restore(c); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
				t.Fatalf("restore accepted the wrong digest: %v", err)
			}
			checkJob("migrated")
			c.Generation = digest
			for i := 0; i < 2; i++ {
				if err := h.Restore(c); err != nil {
					t.Fatal(err)
				}
				checkJob("gen_jobs.ibd")
				if got, err := os.ReadFile(marker); err != nil || string(got) != string(ready) || !store.IsManagedV20ReadyOffline(data) {
					t.Fatalf("restore changed readiness: %v", err)
				}
			}
		})
	}
}

func TestManagedDBV2PlusNoBackup(t *testing.T) {
	for _, tc := range []struct {
		name, old, next, want string
		args                  []string
	}{
		{name: "same", old: "2.2.0", next: "2.2.0", want: "unchanged"},
		{name: "equivalent tag", old: "v2.2.0-rc1", next: "2.2.0-rc.1", want: "unchanged"},
		{name: "external", old: "2.2.0", next: "2.3.0", want: "external", args: []string{"-mariadb-dsn=external"}},
		{name: "fresh", old: "2.2.0", next: "2.3.0", want: "fresh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			h := managedDBHooks{root: root, args: tc.args}
			c := packageupdate.DBCheckpoint{DataDir: filepath.Join(root, "data"), BackupDir: filepath.Join(root, "backup"), OldVersion: tc.old, NewVersion: tc.next}
			generation, backed, err := h.Backup(c)
			if err != nil || backed || generation != tc.want {
				t.Fatalf("backup: %q %t %v", generation, backed, err)
			}
			c.Generation = generation
			if err := h.Migrate(c); err != nil {
				t.Fatal(err)
			}
			if err := h.Restore(c); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(c.BackupDir); !os.IsNotExist(err) {
				t.Fatalf("unexpected backup directory: %v", err)
			}
		})
	}
}

func TestManagedDBV2PlusLinkedDatadir(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	relocated := filepath.Join(data, "relocated")
	if err := os.MkdirAll(relocated, 0700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		link := exec.Command("cmd.exe", "/d", "/c", "mklink /j mariadb relocated")
		link.Dir = data
		if out, err := link.CombinedOutput(); err != nil {
			t.Fatalf("create datadir junction: %v\n%s", err, out)
		}
	} else if err := os.Symlink(relocated, filepath.Join(data, "mariadb")); err != nil {
		t.Fatal(err)
	}

	h := managedDBHooks{root: root}
	c := packageupdate.DBCheckpoint{DataDir: data, BackupDir: filepath.Join(root, "backup"), OldVersion: "2.2.0", NewVersion: "2.3.0"}
	generation, backed, err := h.Backup(c)
	if generation != "symlink" || backed || err != nil {
		t.Fatalf("linked backup: %q %t %v", generation, backed, err)
	}
	c.Generation = generation
	if err := h.Migrate(c); err != nil {
		t.Fatal(err)
	}
	if err := h.Restore(c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.BackupDir); !os.IsNotExist(err) {
		t.Fatalf("unexpected backup directory: %v", err)
	}
	if err := os.Mkdir(c.BackupDir, 0700); err != nil {
		t.Fatal(err)
	}
	c.OldVersion = "1.11.0"
	if _, backed, err := h.Backup(c); backed || err == nil {
		t.Fatalf("linked backup across v20: %t %v", backed, err)
	}
}

func TestManagedDBV2PlusFreshRestoreRemovesReadiness(t *testing.T) {
	for _, name := range []string{"owned datadir", "interrupted trash cleanup"} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			h := managedDBHooks{root: data}
			c := packageupdate.DBCheckpoint{DataDir: data, OldVersion: "2.2.0", NewVersion: "2.3.0", Generation: "fresh", BackupID: "update-transaction"}
			target := filepath.Join(data, "mariadb")
			trash := target + ".v20-fresh-remove-" + c.BackupID
			if err := os.MkdirAll(filepath.Join(target, "ac2"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := store.WriteManagedFreshOwner(target, c.BackupID); err != nil {
				t.Fatal(err)
			}
			if err := store.WriteManagedV20Ready(data); err != nil {
				t.Fatal(err)
			}
			if name == "interrupted trash cleanup" {
				if err := os.Rename(target, trash); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 2; i++ {
				if err := h.Restore(c); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{target, trash, filepath.Join(data, store.ManagedV20ReadyFile)} {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatalf("restore %d left %s: %v", i, path, err)
					}
				}
			}
		})
	}
}

func TestManagedDBV20PhysicalBackupRestore(t *testing.T) {
	root := t.TempDir()
	data, backup := filepath.Join(root, "data"), filepath.Join(root, "backup")
	dbDir := filepath.Join(data, "mariadb")
	for _, dir := range []string{filepath.Join(dbDir, "ac2"), backup} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f := filepath.Join(dbDir, "fixture.ibd")
	if err := os.WriteFile(f, []byte("legacy canonical data"), 0600); err != nil {
		t.Fatal(err)
	}
	h := managedDBHooks{root: root}
	c := packageupdate.DBCheckpoint{DataDir: data, BackupDir: backup, OldVersion: "1.11.0", NewVersion: "2.0.0"}
	digest, backed, err := h.Backup(c)
	if err != nil || !backed || digest == "" {
		t.Fatalf("backup: %q %t %v", digest, backed, err)
	}
	c.Generation, c.HasBackup, c.MigrationStarted = digest, backed, true
	for i := 0; i < 2; i++ {
		if err := store.WriteManagedV20Ready(data); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("partial migration"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := h.Restore(c); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(f)
		if err != nil || string(b) != "legacy canonical data" {
			t.Fatalf("restore %d: %q %v", i, b, err)
		}
		if _, err := os.Stat(filepath.Join(data, store.ManagedV20ReadyFile)); !os.IsNotExist(err) {
			t.Fatalf("restore left marker: %v", err)
		}
	}
}

func TestManagedDBV20FreshNoBackupRestore(t *testing.T) {
	const backupID = "update-transaction"
	for _, tc := range []struct {
		name, owner string
		remove      bool
		noBackupID  bool
	}{
		{name: "matching owner", owner: backupID, remove: true},
		{name: "missing owner"},
		{name: "different owner", owner: "other-transaction"},
		{name: "missing backup ID", owner: backupID, noBackupID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			data, backup := filepath.Join(root, "data"), filepath.Join(root, "backup")
			h := managedDBHooks{root: root}
			c := packageupdate.DBCheckpoint{DataDir: data, BackupDir: backup, OldVersion: "1.11.0", NewVersion: "2.0.0", BackupID: backupID}
			digest, backed, err := h.Backup(c)
			if err != nil || backed || digest != "fresh" {
				t.Fatalf("fresh: %q %t %v", digest, backed, err)
			}
			c.Generation, c.MigrationStarted = digest, true
			if tc.noBackupID {
				c.BackupID = ""
			}
			dbDir := filepath.Join(data, "mariadb")
			if err := os.MkdirAll(filepath.Join(dbDir, "ac2"), 0700); err != nil {
				t.Fatal(err)
			}
			fixture := filepath.Join(dbDir, "fixture.ibd")
			if err := os.WriteFile(fixture, []byte("database contents"), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.owner != "" {
				if err := store.WriteManagedFreshOwner(dbDir, tc.owner); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.WriteManagedV20Ready(data); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(data, store.ManagedV20ReadyFile)
			raw, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err := h.Restore(c); err != nil {
					t.Fatal(err)
				}
				if tc.remove {
					if _, err := os.Stat(dbDir); !os.IsNotExist(err) {
						t.Fatalf("fresh restore: %v", err)
					}
					if _, err := os.Stat(marker); !os.IsNotExist(err) {
						t.Fatalf("fresh restore left marker: %v", err)
					}
				} else {
					if got, err := os.ReadFile(fixture); err != nil || string(got) != "database contents" {
						t.Fatalf("unowned database changed: %q %v", got, err)
					}
					if got, err := os.ReadFile(marker); err != nil || string(got) != string(raw) {
						t.Fatalf("unowned readiness changed: %q %v", got, err)
					}
				}
			}
		})
	}
}

func TestManagedDBV20FreshRestoreAbsentTargetPreservesMarker(t *testing.T) {
	data := t.TempDir()
	marker := filepath.Join(data, store.ManagedV20ReadyFile)
	const contents = "unverified readiness"
	if err := os.WriteFile(marker, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	h := managedDBHooks{root: data}
	c := packageupdate.DBCheckpoint{DataDir: data, OldVersion: "1.11.0", NewVersion: "2.0.0", Generation: "fresh", BackupID: "update-transaction"}
	for _, backupID := range []string{c.BackupID, ""} {
		c.BackupID = backupID
		if err := h.Restore(c); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(marker); err != nil || string(got) != contents {
			t.Fatalf("unverified readiness changed: %q %v", got, err)
		}
	}
}

func TestManagedDBV20FreshRestoreInterrupted(t *testing.T) {
	for _, interruptedDeletion := range []bool{false, true} {
		name := "rename blocked"
		if interruptedDeletion {
			name = "trash deletion blocked after owner removed"
		}
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			h := managedDBHooks{root: data}
			c := packageupdate.DBCheckpoint{DataDir: data, OldVersion: "1.11.0", NewVersion: "2.0.0", Generation: "fresh", BackupID: "update-transaction"}
			target := filepath.Join(data, "mariadb")
			trash := target + ".v20-fresh-remove-" + c.BackupID
			marker := filepath.Join(data, store.ManagedV20ReadyFile)
			dir := target
			if interruptedDeletion {
				dir = trash
			}
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if !interruptedDeletion {
				if err := store.WriteManagedFreshOwner(dir, c.BackupID); err != nil {
					t.Fatal(err)
				}
			}
			fixture := filepath.Join(dir, "fixture.ibd")
			if err := os.WriteFile(fixture, []byte("database contents"), 0600); err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS == "windows" || interruptedDeletion {
				if err := os.WriteFile(marker, []byte("readiness"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			unlock, err := packageupdate.LockDatabaseOffline(data)
			if err != nil {
				t.Fatal(err)
			}
			unlock()

			var release func() error
			if runtime.GOOS == "windows" {
				file, err := os.Open(fixture)
				if err != nil {
					t.Fatal(err)
				}
				release = file.Close
				t.Cleanup(func() { _ = release() })
			} else {
				// With no readiness marker, a read-only parent blocks rename itself.
				blockedDir := data
				if interruptedDeletion {
					blockedDir = trash
				}
				if err := os.Chmod(blockedDir, 0500); err != nil {
					t.Fatal(err)
				}
				release = func() error { return os.Chmod(blockedDir, 0700) }
				t.Cleanup(func() { _ = release() })
				probe := filepath.Join(blockedDir, "permission-probe")
				if err := os.WriteFile(probe, nil, 0600); err == nil {
					t.Skip("directory permissions do not prevent writes for this user")
				} else if !os.IsPermission(err) {
					t.Fatal(err)
				}
			}
			err = h.Restore(c)
			if err == nil {
				t.Fatal("restore succeeded despite blocked filesystem operation")
			}
			if !interruptedDeletion {
				var renameErr *os.LinkError
				if !errors.As(err, &renameErr) || renameErr.Op != "rename" {
					t.Fatalf("expected rename failure, got %v", err)
				}
				if owned, err := store.HasManagedFreshOwner(target, c.BackupID); err != nil || !owned {
					t.Fatalf("fresh ownership after failed rename: %t %v", owned, err)
				}
			} else if _, err := os.Lstat(target); !os.IsNotExist(err) {
				t.Fatalf("interrupted deletion restored active path: %v", err)
			}
			if got, err := os.ReadFile(fixture); err != nil || string(got) != "database contents" {
				t.Fatalf("blocked fixture changed: %q %v", got, err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" && !interruptedDeletion {
				if err := os.WriteFile(marker, []byte("readiness"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 2; i++ {
				if err := h.Restore(c); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{target, trash, marker} {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatalf("restore %d left %s: %v", i, path, err)
					}
				}
			}
		})
	}
}

func TestManagedDBV20FreshRestoreUnreadableOwner(t *testing.T) {
	data := t.TempDir()
	h := managedDBHooks{root: data}
	c := packageupdate.DBCheckpoint{DataDir: data, OldVersion: "1.11.0", NewVersion: "2.0.0", Generation: "fresh", BackupID: "update-transaction"}
	target := filepath.Join(data, "mariadb")
	trash := target + ".v20-fresh-remove-" + c.BackupID
	marker := filepath.Join(data, store.ManagedV20ReadyFile)
	if err := os.MkdirAll(filepath.Join(target, "ac2"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteManagedFreshOwner(target, c.BackupID); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteManagedV20Ready(data); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(target, "fixture.ibd")
	if err := os.WriteFile(fixture, []byte("database contents"), 0600); err != nil {
		t.Fatal(err)
	}
	ownerPath := filepath.Join(target, store.ManagedFreshOwnerFile)
	release := blockOwnerRead(t, ownerPath)
	if err := h.Restore(c); err == nil {
		t.Fatal("restore succeeded despite unreadable owner")
	}
	if got, err := os.ReadFile(fixture); err != nil || string(got) != "database contents" {
		t.Fatalf("database changed: %q %v", got, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("readiness marker changed", err)
	}
	if _, err := os.Lstat(trash); !os.IsNotExist(err) {
		t.Fatalf("restore created trash: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := h.Restore(c); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{target, trash, marker} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("retry left %s: %v", path, err)
		}
	}
}

func TestManagedDBV20FreshTrashResumePreservesActiveReadiness(t *testing.T) {
	data := t.TempDir()
	h := managedDBHooks{root: data}
	c := packageupdate.DBCheckpoint{DataDir: data, OldVersion: "1.11.0", NewVersion: "2.0.0", Generation: "fresh", BackupID: "update-transaction"}
	target := filepath.Join(data, "mariadb")
	trash := target + ".v20-fresh-remove-" + c.BackupID
	marker := filepath.Join(data, store.ManagedV20ReadyFile)
	schema := filepath.Join(target, "ac2")
	for _, dir := range []string{schema, trash} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.WriteManagedFreshOwner(trash, c.BackupID); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteManagedFreshOwner(target, "other-transaction"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ac2_schema_meta.ibd", "gen_job_payloads.ibd", "delivery_trace_details.ibd"} {
		if err := os.WriteFile(filepath.Join(schema, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.WriteManagedV20Ready(data); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := h.Restore(c); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(trash); !os.IsNotExist(err) {
			t.Fatalf("restore left trash: %v", err)
		}
		if owned, err := store.HasManagedFreshOwner(target, "other-transaction"); err != nil || !owned {
			t.Fatalf("active database ownership: %t %v", owned, err)
		}
		if got, err := os.ReadFile(marker); err != nil || string(got) != string(raw) {
			t.Fatalf("active readiness changed: %q %v", got, err)
		}
		if !store.IsManagedV20ReadyOffline(data) {
			t.Fatal("active database readiness lost")
		}
	}
}

func TestManagedDBV20FreshBackupRequiresOfflineLock(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	unlock, err := packageupdate.LockDatabaseOffline(data)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	h := managedDBHooks{root: root}
	c := packageupdate.DBCheckpoint{DataDir: data, OldVersion: "1.11.0", NewVersion: "2.0.0"}
	if generation, backed, err := h.Backup(c); err == nil || backed || generation != "" {
		t.Fatalf("fresh backup accepted a held run.lock: %q %t %v", generation, backed, err)
	}
}

func TestAlreadyV20ManagedDBHooks(t *testing.T) {
	for _, tc := range []struct {
		name, omit                               string
		effects, marker, ready, locked, mismatch bool
	}{
		{name: "ready", marker: true, ready: true},
		{name: "ready with run lock held", marker: true, ready: true, locked: true},
		{name: "missing marker"},
		{name: "mismatched database identity", marker: true, mismatch: true},
		{name: "legacy effects", marker: true, effects: true},
		{name: "legacy metadata missing", marker: true, omit: "ac2_schema_meta.ibd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			data, backup := filepath.Join(root, "data"), filepath.Join(root, "backup")
			dir := filepath.Join(data, "mariadb", "ac2")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			files := []string{"ac2_schema_meta.ibd", "gen_job_payloads.ibd", "delivery_trace_details.ibd", "gen_jobs.ibd"}
			if tc.effects {
				files = append(files, "effects.ibd")
			}
			for _, name := range files {
				if name == tc.omit {
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.marker {
				if err := store.WriteManagedV20Ready(data); err != nil {
					t.Fatal(err)
				}
			}
			if tc.mismatch {
				if err := os.WriteFile(filepath.Join(data, "mariadb", store.ManagedV20DBIDFile), []byte(strings.Repeat("0", 64)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.locked {
				unlock, err := packageupdate.LockDatabaseOffline(data)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
			}
			if !tc.ready {
				if err := os.Mkdir(backup, 0700); err != nil {
					t.Fatal(err)
				}
			}
			h := managedDBHooks{root: root}
			c := packageupdate.DBCheckpoint{DataDir: data, BackupDir: backup, OldVersion: "1.11.0", NewVersion: "2.0.0"}
			generation, backed, err := h.Backup(c)
			if tc.locked {
				if err == nil || generation != "" || backed {
					t.Fatalf("expected lock failure: %q %t %v", generation, backed, err)
				}
				if _, err := os.Stat(backup); !os.IsNotExist(err) {
					t.Fatalf("backup directory created: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !tc.ready {
				if generation == "already_v20" || !backed {
					t.Fatalf("expected physical backup: %q %t", generation, backed)
				}
				if _, err := os.Stat(filepath.Join(backup, "mariadb-v20")); err != nil {
					t.Fatal(err)
				}
				return
			}
			if generation != "already_v20" || backed {
				t.Fatalf("expected no backup: %q %t", generation, backed)
			}
			if _, err := os.Stat(backup); !os.IsNotExist(err) {
				t.Fatalf("backup directory created: %v", err)
			}
			c.Generation, c.HasBackup = generation, backed
			// No target binary exists, so invoking migration would fail.
			if err := h.Migrate(c); err != nil {
				t.Fatal(err)
			}
			for _, generation := range []string{"already_v20", "unchanged"} {
				c.Generation = generation
				if err := h.Restore(c); err != nil {
					t.Fatal(err)
				}
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) != len(files) {
					t.Fatalf("restore changed database directory: %v %v", entries, err)
				}
				for _, name := range files {
					b, err := os.ReadFile(filepath.Join(dir, name))
					if err != nil || string(b) != name {
						t.Fatalf("restore changed %s: %q %v", name, b, err)
					}
				}
				if !store.IsManagedV20ReadyOffline(data) {
					t.Fatal("restore removed readiness")
				}
			}
		})
	}
}
