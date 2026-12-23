package packageupdate

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type dbFixture struct {
	t                                             *testing.T
	data                                          string
	fresh, failBackup, failMigration, failRestore bool
	calls                                         []string
	oldVersion, newVersion                        string
}

func (d *dbFixture) Backup(c DBCheckpoint) (string, bool, error) {
	d.calls = append(d.calls, "backup")
	old, next := d.oldVersion, d.newVersion
	if old == "" {
		old, next = "1", "2"
	}
	if c.DataDir != filepath.Dir(d.data) || c.OldVersion != old || c.NewVersion != next || c.BackupID == "" {
		d.t.Fatalf("unbound checkpoint: %+v", c)
	}
	if d.failBackup {
		return "", false, errors.New("backup refused")
	}
	if d.fresh {
		return "fresh", false, nil
	}
	b, err := os.ReadFile(d.data)
	if err != nil {
		return "", false, err
	}
	if err := os.WriteFile(filepath.Join(c.BackupDir, "db.fixture"), b, 0o600); err != nil {
		return "", false, err
	}
	return "v19", true, nil
}

func TestR2LegacyAdoptionMigrationFailureStopsRetry(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "bin/app.exe"), "new")
	writeManifest(t, filepath.Join(root, ManifestName), "2.0.0", map[string]string{"bin/app.exe": "new"})
	data := filepath.Join(root, "data", "db")
	mustWrite(t, data, "v19")
	hooks := &dbFixture{t: t, data: data, failMigration: true, oldVersion: "1.11.0", newVersion: "2.0.0"}
	if _, err := AdoptVersionLayoutWithDB(root, filepath.Dir(data), hooks); err == nil {
		t.Fatal("migration unexpectedly succeeded")
	}
	assertFile(t, data, "v19")
	state, err := Status(root)
	if err != nil || state.Status != "rolled_back" {
		t.Fatalf("rollback status: %+v %v", state, err)
	}
	if _, err := NeedsMutation(root); !errors.Is(err, ErrAdoptionRolledBack) {
		t.Fatalf("restart not blocked: %v", err)
	}
	if _, err := AdoptVersionLayoutWithDB(root, filepath.Dir(data), hooks); !errors.Is(err, ErrAdoptionRolledBack) {
		t.Fatalf("adoption retried: %v", err)
	}
	if strings.Join(hooks.calls, ",") != "backup,migrate,restore" {
		t.Fatal(hooks.calls)
	}
	if !mustState(t, root).DB.MigrationFailed {
		t.Fatal("migration failure marker missing")
	}
	if _, err := ApplyPendingWithDB(root, "", filepath.Dir(data), hooks); !errors.Is(err, ErrAdoptionRolledBack) {
		t.Fatalf("apply did not stop without pending update: %v", err)
	}
	stagePending(t, root, "2.0.0", "2.0.1", map[string]string{"bin/app.exe": "new"})
	hooks.newVersion = "2.0.1"
	hooks.failBackup = true
	if _, err := ApplyPendingWithDB(root, "", filepath.Dir(data), hooks); !errors.Is(err, ErrAdoptionRolledBack) {
		t.Fatalf("failed repair did not preserve fail-stop: %v", err)
	}
	assertFile(t, data, "v19")
	if _, err := NeedsMutation(root); !errors.Is(err, ErrAdoptionRolledBack) {
		t.Fatalf("failed repair cleared original migration failure: %v", err)
	}
	stagePending(t, root, "2.0.0", "2.0.1", map[string]string{"bin/app.exe": "new"})
	if needed, err := NeedsMutation(root); !needed || err != nil {
		t.Fatalf("repair blocked: %t %v", needed, err)
	}
	if needed, err := needsVersionAdoption(root); needed || err != nil {
		t.Fatalf("pending repair did not take priority: %t %v", needed, err)
	}
	hooks.failMigration = false
	hooks.failBackup = false
	if res, err := ApplyPendingWithDB(root, "", filepath.Dir(data), hooks); err != nil || !res.HealthRequired {
		t.Fatalf("repair: %+v %v", res, err)
	}
	assertFile(t, data, "v20")
	if _, err := Commit(root); err != nil {
		t.Fatal(err)
	}
	if needed, err := NeedsMutation(root); needed || err != nil || mustState(t, root).DB.MigrationFailed {
		t.Fatalf("repair did not clear failure: %t %v", needed, err)
	}
}

func TestR3BackupCleanupRejectsBackupRoot(t *testing.T) {
	root := t.TempDir()
	_, paths, err := resolveRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	protected := filepath.Join(paths.updates, "backups", "unrelated", "file")
	mustWrite(t, protected, "keep")
	state := State{Journal: []JournalEntry{{Path: "bin/app.exe", Existed: true, BackupPath: "backups/bin/app.exe"}}}
	if err := clearBackupJournal(paths, &state, "cleanup_failed"); err == nil {
		t.Fatal("cleanup accepted the entire backups root")
	}
	assertFile(t, protected, "keep")
}

func TestR3AdoptionRetriesAfterHealthRollback(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("fresh=%t", fresh), func(t *testing.T) {
			root := t.TempDir()
			mustWrite(t, filepath.Join(root, "bin/app.exe"), "new")
			writeManifest(t, filepath.Join(root, ManifestName), "2.0.0", map[string]string{"bin/app.exe": "new"})
			hooks := newDBFixture(t, fresh)
			hooks.oldVersion, hooks.newVersion = "1.11.0", "2.0.0"
			adopt := func() {
				t.Helper()
				if res, err := AdoptVersionLayoutWithDB(root, filepath.Dir(hooks.data), hooks); err != nil || !res.HealthRequired {
					t.Fatalf("adoption: %+v %v", res, err)
				}
			}
			adopt()
			if _, err := RollbackWithDB(root, hooks); err != nil {
				t.Fatal(err)
			}
			if fresh {
				if _, err := os.Stat(hooks.data); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("fresh DB survived: %v", err)
				}
			} else {
				assertFile(t, hooks.data, "v19")
			}
			if needed, err := NeedsMutation(root); !needed || err != nil || mustState(t, root).DB.MigrationFailed {
				t.Fatalf("retry blocked: %t %v", needed, err)
			}
			if res, err := ApplyPendingWithDB(root, "", filepath.Dir(hooks.data), hooks); err != nil || res.HealthRequired {
				t.Fatalf("restart pending: %+v %v", res, err)
			}
			adopt()
			assertFile(t, hooks.data, "v20")
			if _, err := Commit(root); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestR2LegacyAdoptionRestoresSurvivingProgramBackup(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(fmt.Sprintf("commit=%t", commit), func(t *testing.T) {
			root := t.TempDir()
			mustWrite(t, filepath.Join(root, "bin/app.exe"), "new")
			writeManifest(t, filepath.Join(root, ManifestName), "2.0.0", map[string]string{"bin/app.exe": "new"})
			legacyBackup := filepath.Join(root, ".updates", "backups", "legacy")
			mustWrite(t, filepath.Join(legacyBackup, "bin/app.exe"), "old")
			writeManifest(t, filepath.Join(legacyBackup, ManifestName), "1.11.0", map[string]string{"bin/app.exe": "old"})
			_, paths, err := resolveRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			state := State{ContractVersion: StateContract, Status: "committed", CurrentVersion: "2.0.0",
				TargetVersion: "2.0.0", BackupDir: "backups/legacy",
				Journal: []JournalEntry{
					{Path: "bin/app.exe", Existed: true, BackupPath: "backups/legacy/bin/app.exe"},
					{Path: ManifestName, Existed: true, BackupPath: "backups/legacy/" + ManifestName},
				}}
			if err := writeJSONAtomic(paths.state, state); err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(root, "data", "db")
			mustWrite(t, data, "v19")
			hooks := &dbFixture{t: t, data: data, failMigration: !commit, oldVersion: "1.11.0", newVersion: "2.0.0"}
			if _, err := ApplyPendingWithDB(root, "", filepath.Dir(data), hooks); err != nil {
				t.Fatal(err)
			}
			_, err = AdoptVersionLayoutWithDB(root, filepath.Dir(data), hooks)
			if commit {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := Commit(root); err != nil {
					t.Fatal(err)
				}
				assertFile(t, data, "v20")
			} else {
				if err == nil {
					t.Fatal("migration unexpectedly succeeded")
				}
				assertFile(t, data, "v19")
				assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
				result, err := Status(root)
				if err != nil || result.Status != "rolled_back" || result.CurrentVersion != "1.11.0" {
					t.Fatalf("%+v %v", result, err)
				}
				if needed, err := NeedsMutation(root); needed || err != nil {
					t.Fatalf("restored program still needs adoption: %t %v", needed, err)
				}
			}
			if entries, err := os.ReadDir(filepath.Join(root, ".updates", "backups")); err != nil || len(entries) != 0 {
				t.Fatalf("orphaned backups: %v %v", entries, err)
			}
		})
	}
}

func TestR2ResolveInstallRootVersionsParent(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "versions", "AC2")
	binary := filepath.Join(root, "bin", "app.exe")
	mustWrite(t, binary, "app")
	got, err := ResolveInstallRoot(binary)
	if err != nil || got != root {
		t.Fatalf("root=%q want %q: %v", got, root, err)
	}
	mustWrite(t, filepath.Join(parent, ManifestName), "{}")
	got, err = ResolveInstallRoot(binary)
	if err != nil || got != parent {
		t.Fatalf("root=%q want %q: %v", got, parent, err)
	}
}
func (d *dbFixture) Migrate(c DBCheckpoint) error {
	d.calls = append(d.calls, "migrate")
	if c.HasBackup == d.fresh || c.Generation == "" || !c.MigrationStarted {
		d.t.Fatalf("migration without durable backup identity: %+v", c)
	}
	if body, err := os.ReadFile(filepath.Join(c.TargetDir, "bin/app.exe")); err != nil || string(body) != "new" {
		d.t.Fatalf("migration candidate missing: %q %v", body, err)
	}
	if err := os.WriteFile(d.data, []byte("partial DDL"), 0o600); err != nil {
		return err
	}
	if d.failMigration {
		return errors.New("DDL interrupted")
	}
	return os.WriteFile(d.data, []byte("v20"), 0o600)
}
func (d *dbFixture) Restore(c DBCheckpoint) error {
	d.calls = append(d.calls, "restore")
	if c.HasBackup == d.fresh || !c.MigrationStarted {
		d.t.Fatalf("restore checkpoint: %+v", c)
	}
	if c.HasBackup {
		b, err := os.ReadFile(filepath.Join(c.BackupDir, "db.fixture"))
		if err != nil {
			return err
		}
		if err := os.WriteFile(d.data, b, 0o600); err != nil {
			return err
		}
	} else if err := os.Remove(d.data); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if d.failRestore {
		return errors.New("restore interrupted")
	}
	return nil
}

func newDBFixture(t *testing.T, fresh bool) *dbFixture {
	dir := t.TempDir()
	d := &dbFixture{t: t, data: filepath.Join(dir, "db"), fresh: fresh}
	if !fresh {
		mustWrite(t, d.data, "v19")
	}
	return d
}

func TestDBMigrationCheckpointRecovery(t *testing.T) {
	for _, mode := range []string{"backup_failure", "partial_DDL", "restore_reinterrupted", "fresh_no_backup", "successful_health_rollback"} {
		t.Run(mode, func(t *testing.T) {
			root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
			d := newDBFixture(t, mode == "fresh_no_backup")
			d.failBackup = mode == "backup_failure"
			d.failMigration = mode == "partial_DDL" || mode == "restore_reinterrupted" || mode == "fresh_no_backup"
			d.failRestore = mode == "restore_reinterrupted"
			res, err := ApplyPendingWithDB(root, "", filepath.Dir(d.data), d)
			if mode == "successful_health_rollback" {
				if err != nil || !res.HealthRequired {
					t.Fatalf("apply=%+v %v", res, err)
				}
				assertFile(t, d.data, "v20")
				if _, err := RollbackWithDB(root, d); err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("failed transaction succeeded")
			}
			if mode == "restore_reinterrupted" {
				if got := mustState(t, root).Status; got != "rolling_back" {
					t.Fatalf("restore status=%s", got)
				}
				if _, err := Commit(root); err == nil {
					t.Fatal("rollback could commit")
				}
				if _, err := ApplyPending(root); err == nil {
					t.Fatal("missing DB recovery hook accepted")
				}
				d.failRestore = false
				res, err = ApplyPendingWithDB(root, "", filepath.Dir(d.data), d)
				if err != nil || res.Status != "rolled_back" {
					t.Fatalf("resume=%+v %v", res, err)
				}
				if got := strings.Join(d.calls, ","); got != "backup,migrate,restore,restore" {
					t.Fatalf("rollback replayed migration: %s", got)
				}
			}
			if mode == "backup_failure" && strings.Join(d.calls, ",") != "backup" {
				t.Fatalf("backup failure calls=%v", d.calls)
			}
			assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
			if d.fresh {
				if _, err := os.Stat(d.data); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("fresh DB survived rollback: %v", err)
				}
			} else {
				assertFile(t, d.data, "v19")
			}
			if got := mustState(t, root).Status; got != "rolled_back" {
				t.Fatalf("status=%s", got)
			}
		})
	}
}

func interruptAt(t *testing.T, point string, run func(func(string))) {
	t.Helper()
	marker := errors.New("synthetic process interruption")
	defer func() {
		if got := recover(); got != marker {
			t.Fatalf("checkpoint %s not reached: %v", point, got)
		}
	}()
	run(func(observed string) {
		if observed == point {
			panic(marker)
		}
	})
}

func TestApplyCheckpointInterruptions(t *testing.T) {
	points := []string{"prepared", "version_stage", "db_backup_ready", "migrating", "db_migrated", "switching", "replace:bin/app.exe", "replace:bin/new.exe", "replace:bin/removed.exe", "replace:" + PackageReleaseStatusName, "replace:" + ManifestName, "pointer", "applied_pending_health"}
	for _, point := range points {
		for _, side := range []string{"before:", "after:"} {
			t.Run(side+point, func(t *testing.T) {
				root := newFixture(t, map[string]string{"bin/app.exe": "old", "bin/removed.exe": "keep on rollback"}, map[string]string{"bin/app.exe": "new", "bin/new.exe": "new file"}, nil)
				d := newDBFixture(t, false)
				interruptAt(t, side+point, func(fault func(string)) { _, _ = applyTransaction(root, "", filepath.Dir(d.data), d, nil, fault) })
				res, err := ApplyPendingWithDB(root, "", filepath.Dir(d.data), d)
				if err != nil {
					t.Fatal(err)
				}
				if side+point == "before:prepared" || side+point == "after:applied_pending_health" {
					if !res.HealthRequired {
						t.Fatalf("health recovery=%+v", res)
					}
					if _, err := RollbackWithDB(root, d); err != nil {
						t.Fatal(err)
					}
				} else if res.Status != "rolled_back" {
					t.Fatalf("interrupted apply resumed as %+v", res)
				}
				assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
				assertFile(t, filepath.Join(root, "bin/removed.exe"), "keep on rollback")
				if _, err := os.Stat(filepath.Join(root, "bin/new.exe")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("new file survived: %v", err)
				}
				assertFile(t, d.data, "v19")
				if active, err := ActiveVersionRoot(root); err != nil || active != root {
					t.Fatalf("pointer=%s %v", active, err)
				}
			})
		}
	}
}

func TestRollbackCheckpointInterruptions(t *testing.T) {
	points := []string{"rolling_back", "db_restore", "db_restored", "restore:bin/app.exe", "restore:bin/new.exe", "restore:bin/removed.exe", "restore:" + PackageReleaseStatusName, "restore:" + ManifestName, "pointer_restore", "pointer_restored", "rolled_back"}
	for _, point := range points {
		for _, side := range []string{"before:", "after:"} {
			t.Run(side+point, func(t *testing.T) {
				root := newFixture(t, map[string]string{"bin/app.exe": "old", "bin/removed.exe": "keep on rollback"}, map[string]string{"bin/app.exe": "new", "bin/new.exe": "new file"}, nil)
				d := newDBFixture(t, false)
				if _, err := ApplyPendingWithDB(root, "", filepath.Dir(d.data), d); err != nil {
					t.Fatal(err)
				}
				_, paths, err := resolveRoot(root)
				if err != nil {
					t.Fatal(err)
				}
				interruptAt(t, side+point, func(fault func(string)) { _, _ = rollbackWithDB(root, paths, mustState(t, root), true, d, fault) })
				if side+point != "before:rolling_back" {
					if _, err := Commit(root); err == nil {
						t.Fatal("interrupted rollback committed")
					}
					if _, err := ApplyPendingWithDB(root, "", filepath.Dir(d.data), d); err != nil {
						t.Fatal(err)
					}
				} else if _, err := RollbackWithDB(root, d); err != nil {
					t.Fatal(err)
				}
				assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
				assertFile(t, filepath.Join(root, "bin/removed.exe"), "keep on rollback")
				if _, err := os.Stat(filepath.Join(root, "bin/new.exe")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("new file survived: %v", err)
				}
				assertFile(t, d.data, "v19")
				if active, err := ActiveVersionRoot(root); err != nil || active != root {
					t.Fatalf("pointer=%s %v", active, err)
				}
				if got := strings.Count(strings.Join(d.calls, ","), "migrate"); got != 1 {
					t.Fatalf("migration repeated %v", d.calls)
				}
			})
		}
	}
}

func TestCommitCheckpointInterruptions(t *testing.T) {
	for _, point := range []string{"before:committed_cleanup_pending", "after:committed_cleanup_pending", "before:committed", "after:committed"} {
		t.Run(point, func(t *testing.T) {
			root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
			if _, err := ApplyPending(root); err != nil {
				t.Fatal(err)
			}
			interruptAt(t, point, func(fault func(string)) { _, _ = commit(root, fault) })
			if _, err := Commit(root); err != nil {
				t.Fatal(err)
			}
			assertFile(t, filepath.Join(root, "bin/app.exe"), "new")
			if got := mustState(t, root); got.Status != "committed" || got.CurrentVersion != "2" || hasBackupJournal(got) {
				t.Fatalf("state=%+v", got)
			}
		})
	}
}

func TestMissingArchiveTransitionsToPreApplyFailed(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
	if err := os.Remove(filepath.Join(root, ".updates", "staged-2.zip")); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyPending(root); err == nil {
		t.Fatal("missing archive applied")
	}
	if state := mustState(t, root); state.Status != "pre_apply_failed" {
		t.Fatalf("state=%+v", state)
	}
	if needed, err := NeedsMutation(root); err != nil || needed {
		t.Fatalf("still needs mutation: %v %v", needed, err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
}

func TestVersionPointerAndSharedRootAcrossUpdates(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "one"}, map[string]string{"bin/app.exe": "two"}, nil)
	if _, err := ApplyPending(root); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(root); err != nil {
		t.Fatal(err)
	}
	active, err := ActiveVersionRoot(root)
	if err != nil || active != filepath.Join(root, "versions", "2") {
		t.Fatalf("pointer %s %v", active, err)
	}
	assertFile(t, filepath.Join(active, "bin/app.exe"), "two")
	unlock, err := LockBackendShared(filepath.Join(active, "bin/app.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if release, err := LockBackendExclusive(root); !errors.Is(err, ErrBackendBusy) {
		if release != nil {
			release()
		}
		t.Fatalf("version lock split: %v", err)
	}
	unlock()
	stagePending(t, root, "2", "3", map[string]string{"bin/app.exe": "three"})
	if _, err := ApplyPending(active); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(root); err != nil {
		t.Fatal(err)
	}
	if got, err := ActiveVersionRoot(root); err != nil || got != active {
		t.Fatalf("rollback pointer %s %v", got, err)
	}
	assertFile(t, filepath.Join(active, "bin/app.exe"), "two")
}

func TestLegacy111RunnerHandoff(t *testing.T) {
	legacy := os.Getenv("AC2_LEGACY_RUNNER")
	if legacy == "" {
		t.Skip("set AC2_LEGACY_RUNNER to the 1.11.0 updater binary")
	}
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "bin/app.exe"), "legacy")
	writeManifest(t, filepath.Join(root, ManifestName), "1.11.0", map[string]string{"bin/app.exe": "legacy"})
	data := filepath.Join(root, "data", "db")
	mustWrite(t, data, "v19")
	oldRunner := filepath.Join(root, ".updates", "runner", "legacy", filepath.Base(legacy))
	binary, err := os.ReadFile(legacy)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, oldRunner, string(binary))
	if err := os.Chmod(oldRunner, 0o755); err != nil {
		t.Fatal(err)
	}
	call := func(action string) {
		t.Helper()
		cmd := exec.Command(oldRunner, action, "--root", root)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("legacy %s: %v %s", action, err, b)
		}
	}
	stagePending(t, root, "1.11.0", "2.0.0", map[string]string{"bin/app.exe": "bridge"})
	call("apply-pending")
	if pending, err := LegacyHandoffPending(root); err != nil || !pending {
		t.Fatalf("legacy handoff status %t %v", pending, err)
	}
	assertFile(t, data, "v19")
	if err := AdoptVersionLayout(root); err == nil {
		t.Fatal("adopted uncommitted legacy handoff")
	}
	call("rollback")
	assertFile(t, filepath.Join(root, "bin/app.exe"), "legacy")
	stagePending(t, root, "1.11.0", "2.0.0", map[string]string{"bin/app.exe": "bridge"})
	call("apply-pending")
	call("commit")
	if pending, err := LegacyHandoffPending(root); err != nil || pending {
		t.Fatalf("committed handoff status %t %v", pending, err)
	}
	if err := AdoptVersionLayout(root); err != nil {
		t.Fatal(err)
	}
	if got, err := ActiveVersionRoot(root); err != nil || got != filepath.Join(root, "versions", "2.0.0") {
		t.Fatalf("pointer=%s %v", got, err)
	}
	assertFile(t, data, "v19")
	stagePending(t, root, "2.0.0", "2.1.0", map[string]string{"bin/app.exe": "next"})
	if _, err := ApplyPending(root); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(root); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "next")
	assertFile(t, data, "v19")
}

func TestUnifiedVersionSpellings(t *testing.T) {
	for _, pair := range [][2]string{{"v1.11.1rc1", "1.11.1-rc.1"}, {"V2.0.0-test.2", "2.0.0-test2"}, {"1.11.1", "v1.11.1"}} {
		if !SameVersion(pair[0], pair[1]) {
			t.Fatalf("different versions %s", fmt.Sprint(pair))
		}
	}
	if CompareVersions("1.11.1rc1", "1.11.0") <= 0 || CompareVersions("1.11.1rc1", "1.11.1") >= 0 || CompareVersions("2.0.0-test.10", "2.0.0-test.2") <= 0 {
		t.Fatal("incorrect prerelease order")
	}
}
