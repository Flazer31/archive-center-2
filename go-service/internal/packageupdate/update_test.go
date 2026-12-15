package packageupdate

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestApplyPendingNoPendingIsNoOp(t *testing.T) {
	root := t.TempDir()
	result, err := ApplyPending(root)
	if err != nil || result.Status != "no_pending" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".updates")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no-pending apply created update state: %v", err)
	}
}

func TestApplyPendingValidPackage(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new", "scripts/start.ps1": "start"}, nil)
	result, err := ApplyPending(root)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "applied_pending_health" || !result.HealthRequired {
		t.Fatalf("unexpected result: %+v", result)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "new")
	assertFile(t, filepath.Join(root, "scripts/start.ps1"), "start")
	state := mustState(t, root)
	if state.Status != "applied_pending_health" || len(state.Journal) != 4 {
		t.Fatalf("unexpected state: %+v", state)
	}
	if _, err := os.Stat(filepath.Join(root, ".updates", "pending-update.json")); err != nil {
		t.Fatalf("pending cleared before health commit: %v", err)
	}
}

func TestApplyPendingUpdatesManagedTemplatesAndPreservesDatabaseRuntimeAndSecrets(t *testing.T) {
	root := newFixture(t,
		map[string]string{
			".env.full.example":   "FULL=old",
			".env.source.example": "SOURCE=old",
			"bin/app.exe":         "old",
		},
		map[string]string{
			".env.full.example":   "FULL=new",
			".env.source.example": "SOURCE=new",
			"bin/app.exe":         "new",
		}, nil)
	mustWrite(t, filepath.Join(root, ".env.full.local"), "SECRET=keep")
	mustWrite(t, filepath.Join(root, "data/mariadb-data/sentinel.txt"), "mariadb=keep")
	mustWrite(t, filepath.Join(root, "data/vector-data/sentinel.txt"), "vectors=keep")
	const bodySettings = `{"synthetic":"preserve"}`
	mustWrite(t, filepath.Join(root, "data/preferences.json"), bodySettings)
	mustWrite(t, filepath.Join(root, "bin/runtime/mariadb/sentinel.txt"), "runtime=keep")
	mustWrite(t, filepath.Join(root, "secrets/provider.txt"), "provider=keep")

	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, ".env.full.example"), "FULL=new")
	assertFile(t, filepath.Join(root, ".env.source.example"), "SOURCE=new")
	assertFile(t, filepath.Join(root, ".env.full.local"), "SECRET=keep")
	assertFile(t, filepath.Join(root, "data/mariadb-data/sentinel.txt"), "mariadb=keep")
	assertFile(t, filepath.Join(root, "data/vector-data/sentinel.txt"), "vectors=keep")
	assertFile(t, filepath.Join(root, "data/preferences.json"), bodySettings)
	assertFile(t, filepath.Join(root, "bin/runtime/mariadb/sentinel.txt"), "runtime=keep")
	assertFile(t, filepath.Join(root, "secrets/provider.txt"), "provider=keep")

	if _, err := Rollback(root); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(root, "data/mariadb-data/sentinel.txt"), "mariadb=keep")
	assertFile(t, filepath.Join(root, "data/vector-data/sentinel.txt"), "vectors=keep")
	assertFile(t, filepath.Join(root, "data/preferences.json"), bodySettings)
	assertFile(t, filepath.Join(root, "bin/runtime/mariadb/sentinel.txt"), "runtime=keep")
	assertFile(t, filepath.Join(root, "secrets/provider.txt"), "provider=keep")
}

func TestApplyPendingRejectsProtectedDataSecretAndEnvironmentFiles(t *testing.T) {
	for _, rel := range []string{
		"data/mariadb-data/value",
		".runtime/engine-data/value",
		"bin/runtime/mariadb/value",
		"BIN/RUNTIME/value",
		"mariadb/value",
		"chromadb/value",
		"secrets/provider.txt",
		"database/archive.db",
		".env",
		".env.local",
		".env.full.local",
		".env.full.local.protected",
		".env.example.key",
		".env.other.example",
		"config/.env.full.example",
	} {
		t.Run(strings.ReplaceAll(rel, "/", "_"), func(t *testing.T) {
			root := newFixture(t,
				map[string]string{"bin/app.exe": "old"},
				map[string]string{"bin/app.exe": "new", rel: "forbidden"}, nil)
			_, err := ApplyPending(root)
			assertUpdateCode(t, err, "pending_invalid")
			assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
			if _, statErr := os.Stat(filepath.Join(root, ".updates", "update-state.json")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("state written before protected environment rejection: %v", statErr)
			}
		})
	}
}

func TestApplyPendingAcceptsUTF8BOMCandidateManifest(t *testing.T) {
	root := newFixtureWithManifestPrefixes(t,
		map[string]string{"bin/app.exe": "old"},
		map[string]string{"bin/app.exe": "new"},
		nil, []byte{0xef, 0xbb, 0xbf})
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "new")
}

func TestApplyPendingAcceptsUTF8BOMCurrentManifest(t *testing.T) {
	root := newFixtureWithManifestPrefixes(t,
		map[string]string{"bin/app.exe": "old"},
		map[string]string{"bin/app.exe": "new"},
		[]byte{0xef, 0xbb, 0xbf}, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "new")
}

func TestApplyPendingBindsCandidateAndInstalledPackageVersions(t *testing.T) {
	t.Run("candidate", func(t *testing.T) {
		root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
		pending := mustPending(t, root)
		pending.TargetVersion = "3"
		writeJSON(t, filepath.Join(root, ".updates", "pending-update.json"), pending)
		_, err := ApplyPending(root)
		assertUpdateCode(t, err, "package_manifest_invalid")
		assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
	})

	t.Run("installed", func(t *testing.T) {
		root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
		writeManifest(t, filepath.Join(root, ManifestName), "9", map[string]string{"bin/app.exe": "old"})
		_, err := ApplyPending(root)
		assertUpdateCode(t, err, "managed_target_modified")
		assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
	})
}

func TestApplyPendingRejectsCorruptedManifestPrefix(t *testing.T) {
	root := newFixtureWithManifestPrefixes(t,
		map[string]string{"bin/app.exe": "old"},
		map[string]string{"bin/app.exe": "new"},
		nil, []byte{0xef, 0xbb, 0x00})
	_, err := ApplyPending(root)
	assertUpdateCode(t, err, "package_manifest_invalid")
	assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
}

func TestApplyPendingResumesExistingPendingHealthWithoutReapplying(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
	if _, err := ApplyPending(root); err != nil {
		t.Fatal(err)
	}
	result, err := applyPending(root, "", func(_ string, _ int) error {
		t.Fatal("pending-health resume must not apply files again")
		return nil
	})
	if err != nil || result.Status != "applied_pending_health" || !result.HealthRequired {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "new")
}

func TestApplyPendingIgnoresLegacySHA256Field(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
	p := mustPending(t, root)
	writeJSON(t, filepath.Join(root, ".updates", "pending-update.json"), map[string]any{
		"contract_version": p.ContractVersion,
		"current_version":  p.CurrentVersion,
		"target_version":   p.TargetVersion,
		"asset_path":       p.AssetPath,
		"sha256":           strings.Repeat("0", 64),
		"required_files":   p.RequiredFiles,
	})
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "new")
}

func TestApplyPendingRejectsUnsafeZipEntries(t *testing.T) {
	cases := map[string]zipEntry{
		"traversal": {name: "../outside", body: "x"},
		"absolute":  {name: "/absolute", body: "x"},
		"drive":     {name: `C:\\outside`, body: "x"},
		"unc":       {name: `\\\\server\\share`, body: "x"},
		"nul":       {name: "release/bad\x00name", body: "x"},
		"symlink":   {name: "release/link", body: "target", mode: os.ModeSymlink | 0o777},
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, []zipEntry{bad})
			_, err := ApplyPending(root)
			assertUpdateCode(t, err, "archive_rejected")
			assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
		})
	}
}

func TestApplyPendingEnforcesZipLimits(t *testing.T) {
	oldLimits := archiveLimits
	t.Cleanup(func() { archiveLimits = oldLimits })
	t.Run("file_count", func(t *testing.T) {
		archiveLimits = extractionLimits{Files: 2, Bytes: 1024}
		root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, []zipEntry{{name: "release/extra", body: "x"}})
		_, err := ApplyPending(root)
		assertUpdateCode(t, err, "archive_rejected")
		assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
	})
	t.Run("expanded_size", func(t *testing.T) {
		archiveLimits = extractionLimits{Files: 20, Bytes: 8}
		root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "payload larger than limit"}, nil)
		_, err := ApplyPending(root)
		assertUpdateCode(t, err, "archive_rejected")
		assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
	})
}

func TestApplyPendingReplacesModifiedManagedTargetAndRollbackRestoresIt(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old", "scripts/start.ps1": "old-start"}, map[string]string{"bin/app.exe": "new", "scripts/start.ps1": "new-start"}, nil)
	if err := os.WriteFile(filepath.Join(root, "scripts/start.ps1"), []byte("user-modified"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "new")
	assertFile(t, filepath.Join(root, "scripts/start.ps1"), "new-start")
	if _, err := Rollback(root); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(root, "scripts/start.ps1"), "user-modified")
}

func TestApplyPendingDeletesManagedFileRemovedByNewPackage(t *testing.T) {
	root := newFixture(t,
		map[string]string{"bin/app.exe": "old", "scripts/legacy.ps1": "legacy"},
		map[string]string{"bin/app.exe": "new"}, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "new")
	if _, statErr := os.Stat(filepath.Join(root, "scripts/legacy.ps1")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("removed managed file still exists: %v", statErr)
	}
}

func TestApplyPendingAppliesAuthenticatedManagedRemovalAndRollbackRestoresIt(t *testing.T) {
	current := map[string]string{
		"bin/app.exe":               "old",
		"migrations/001_schema.sql": "old schema",
		"scripts/legacy.ps1":        "legacy",
	}
	next := map[string]string{
		"bin/app.exe":               "new",
		"migrations/001_schema.sql": "new schema",
	}
	root := newFixture(t, current, next, nil)
	if _, err := ApplyPending(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "legacy.ps1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("authenticated managed removal was not applied: %v", err)
	}
	if _, err := Rollback(root); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(root, "scripts", "legacy.ps1"), "legacy")
	assertFile(t, filepath.Join(root, "bin", "app.exe"), "old")
}

func TestApplyPendingRemovesFilesMissingFromNewManagedManifest(t *testing.T) {
	current := map[string]string{
		"bin/app.exe":               "old",
		"migrations/001_schema.sql": "old schema",
		"scripts/legacy.ps1":        "legacy",
	}
	next := map[string]string{
		"bin/app.exe":               "new",
		"migrations/001_schema.sql": "new schema",
	}
	root := newFixture(t, current, next, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "scripts", "legacy.ps1")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("removed managed file still exists: %v", statErr)
	}
	assertFile(t, filepath.Join(root, "bin", "app.exe"), "new")
}

func TestApplyFailureRollsBackEveryTouchedFile(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/a.exe": "old-a", "bin/b.exe": "old-b"}, map[string]string{"bin/a.exe": "new-a", "bin/b.exe": "new-b"}, nil)
	_, err := applyPending(root, "", func(_ string, index int) error {
		if index == 1 {
			return errors.New("injected write failure")
		}
		return nil
	})
	assertUpdateCode(t, err, "apply_failed")
	assertFile(t, filepath.Join(root, "bin/a.exe"), "old-a")
	assertFile(t, filepath.Join(root, "bin/b.exe"), "old-b")
	if state := mustState(t, root); state.Status != "rolled_back" {
		t.Fatalf("state=%+v", state)
	}
}

func TestApplyPendingOrdersNumberedPrereleases(t *testing.T) {
	for _, tc := range []struct {
		current, target string
		newer           bool
	}{
		{"1.5.0-test.9", "1.5.0-test.10", true},
		{"1.5.0-test.10", "1.5.0-test.9", false},
	} {
		t.Run(tc.current+"-to-"+tc.target, func(t *testing.T) {
			root := t.TempDir()
			const rel = "bin/app"
			mustWrite(t, filepath.Join(root, rel), "installed")
			writeManifest(t, filepath.Join(root, ManifestName), tc.current, map[string]string{rel: "installed"})
			stagePending(t, root, tc.current, tc.target, map[string]string{rel: "candidate"})
			result, err := ApplyPending(root)
			if tc.newer {
				if err != nil || !result.HealthRequired {
					t.Fatalf("numbered upgrade: %+v, %v", result, err)
				}
				assertFile(t, filepath.Join(root, rel), "candidate")
				return
			}
			if err == nil || result.HealthRequired {
				t.Fatalf("numbered downgrade: %+v, %v", result, err)
			}
			assertFile(t, filepath.Join(root, rel), "installed")
		})
	}
}

func TestReplaceFileWaitsForHeldWindowsTarget(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows sharing semantics")
	}
	root := t.TempDir()
	src, dst := filepath.Join(root, "candidate"), filepath.Join(root, "installed")
	mustWrite(t, src, "new")
	mustWrite(t, dst, "old")
	held, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	released := time.AfterFunc(350*time.Millisecond, func() { held.Close() })
	defer func() {
		if released.Stop() {
			held.Close()
		}
	}()
	if err := replaceFile(src, dst, 0o600, nil); err != nil {
		t.Fatal(err)
	}
	assertFile(t, dst, "new")
}

func TestApplyRecoversInterruptedJournalBeforeRetry(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
	backupRel := "backups/interrupted/bin/app.exe"
	backupAbs := filepath.Join(root, ".updates", filepath.FromSlash(backupRel))
	mustWrite(t, backupAbs, "old")
	mustWrite(t, filepath.Join(root, "bin/app.exe"), "partially-applied")
	writeJSON(t, filepath.Join(root, ".updates", "update-state.json"), State{ContractVersion: StateContract, Status: "applying", CurrentVersion: "1", TargetVersion: "2", BackupDir: "backups/interrupted", Journal: []JournalEntry{{Path: "bin/app.exe", Existed: true, BackupPath: backupRel}}, UpdatedAt: now()})
	result, err := ApplyPending(root)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v", result)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "new")
}

func TestStatusRecoversAtomicPreviousStateFile(t *testing.T) {
	root := t.TempDir()
	statePath := filepath.Join(root, ".updates", "update-state.json")
	writeJSON(t, statePath+".previous", State{ContractVersion: StateContract, Status: "rolled_back", CurrentVersion: "1", UpdatedAt: now()})
	result, err := Status(root)
	if err != nil || result.Status != "rolled_back" || result.CurrentVersion != "1" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestApplyPendingDoesNotReapplyWhileHealthIsPending(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
	if _, err := ApplyPending(root); err != nil {
		t.Fatal(err)
	}
	// This marker is deliberately outside the managed manifest. A second call
	// must report the durable pending-health state rather than start a new journal.
	mustWrite(t, filepath.Join(root, "operator-marker.txt"), "keep")
	firstState := mustState(t, root)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	secondState := mustState(t, root)
	if firstState.BackupDir != secondState.BackupDir {
		t.Fatalf("apply restarted: before=%q after=%q", firstState.BackupDir, secondState.BackupDir)
	}
	assertFile(t, filepath.Join(root, "operator-marker.txt"), "keep")
}

func TestApplyPendingFailsClosedWhenPendingHealthVersionsMismatch(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
	if _, err := ApplyPending(root); err != nil {
		t.Fatal(err)
	}
	pending := mustPending(t, root)
	pending.TargetVersion = "unexpected-target"
	writeJSON(t, filepath.Join(root, ".updates", "pending-update.json"), pending)
	_, err := ApplyPending(root)
	assertUpdateCode(t, err, "pending_health_state_invalid")
	assertFile(t, filepath.Join(root, "bin/app.exe"), "new")
}

func TestRollbackRejectsEscapingBackupState(t *testing.T) {
	root := t.TempDir()
	updates := filepath.Join(root, ".updates")
	if err := os.MkdirAll(updates, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	mustWrite(t, outside, "do-not-touch")
	writeJSON(t, filepath.Join(updates, "update-state.json"), State{
		ContractVersion: StateContract, Status: "applying", CurrentVersion: "1", TargetVersion: "2",
		BackupDir: "../escape", Journal: []JournalEntry{{Path: "bin/app.exe", Existed: true, BackupPath: "../escape/outside"}}, UpdatedAt: now(),
	})
	_, err := Rollback(root)
	assertUpdateCode(t, err, "state_invalid")
	assertFile(t, outside, "do-not-touch")
}

func TestExplicitRollbackAndCommit(t *testing.T) {
	t.Run("rollback", func(t *testing.T) {
		root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new", "bin/new.exe": "created"}, nil)
		if _, err := ApplyPending(root); err != nil {
			t.Fatal(err)
		}
		result, err := Rollback(root)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != "rolled_back" {
			t.Fatalf("result=%+v", result)
		}
		assertFile(t, filepath.Join(root, "bin/app.exe"), "old")
		if _, err := os.Stat(filepath.Join(root, "bin/new.exe")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("new file survived rollback: %v", err)
		}
		second, err := Rollback(root)
		if err != nil || second.Status != "nothing_to_rollback" {
			t.Fatalf("second=%+v err=%v", second, err)
		}
	})
	t.Run("commit", func(t *testing.T) {
		root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
		if _, err := ApplyPending(root); err != nil {
			t.Fatal(err)
		}
		result, err := Commit(root)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != "committed" || result.CurrentVersion != "2" {
			t.Fatalf("result=%+v", result)
		}
		if _, err := os.Stat(filepath.Join(root, ".updates", "pending-update.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("pending still exists: %v", err)
		}
		status, err := Status(root)
		if err != nil || status.Status != "committed" {
			t.Fatalf("status=%+v err=%v", status, err)
		}
		second, err := Commit(root)
		if err != nil || second.Status != "committed" {
			t.Fatalf("idempotent commit=%+v err=%v", second, err)
		}
	})
}

func TestLauncherLockExcludesOtherHandlesAndReleasesOnUnlock(t *testing.T) {
	root := t.TempDir()
	unlock, err := LockLauncher(root)
	if err != nil {
		t.Fatal(err)
	}
	otherUnlock, err := LockLauncher(root)
	if otherUnlock != nil {
		otherUnlock()
	}
	unlock()
	if !errors.Is(err, errLauncherBusy) {
		t.Fatalf("second handle returned %v", err)
	}
	unlock, err = LockLauncher(root)
	if err != nil {
		t.Fatalf("lock failed after release: %v", err)
	}
	unlock()
}

func TestSurvivingBackendBlocksApplyRecoveryAndRollback(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
	updates := filepath.Join(root, ".updates")
	backup := "backups/interrupted/bin/app.exe"
	mustWrite(t, filepath.Join(updates, filepath.FromSlash(backup)), "old")
	installed := filepath.Join(root, "bin", "app.exe")
	mustWrite(t, installed, "interrupted")
	state := filepath.Join(updates, "update-state.json")
	writeJSON(t, state, State{
		ContractVersion: StateContract, Status: "applying", CurrentVersion: "1", TargetVersion: "2",
		BackupDir: "backups/interrupted", Journal: []JournalEntry{{Path: "bin/app.exe", Existed: true, BackupPath: backup}},
	})
	for _, path := range []string{state, filepath.Join(updates, "pending-update.json"), installed} {
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { assertFile(t, path, string(before)) }()
	}

	for i := 0; i < 2; i++ {
		release, err := LockBackendShared(root)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	releaseLauncher, err := LockLauncher(root)
	if err != nil {
		t.Fatalf("surviving backend prevented the launcher lock: %v", err)
	}
	defer releaseLauncher()
	for _, mutate := range []func(string) (Result, error){ApplyPending, Rollback} {
		if _, err := mutate(root); !errors.Is(err, ErrBackendBusy) {
			t.Fatalf("mutation did not report backend lock contention: %v", err)
		}
	}
}

func TestLauncherLockAllowsExistingFileWithoutOwner(t *testing.T) {
	root := t.TempDir()
	lockFile := filepath.Join(root, ".updates", "launcher.lock")
	mustWrite(t, lockFile, "previous launcher")
	unlock, err := LockLauncher(root)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if got, err := os.ReadFile(lockFile); err != nil || string(got) != "previous launcher" {
		t.Fatalf("lock file was changed or removed: %q, %v", got, err)
	}
}

func TestLauncherUpdateLockSwitchesToShared(t *testing.T) {
	root := t.TempDir()
	share, release, err := LockLauncherForUpdate(root)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if unlock, err := LockLauncherShared(root); !IsLauncherBusy(err) {
		if unlock != nil {
			unlock()
		}
		t.Fatalf("shared lock during update: %v", err)
	}
	if err := share(); err != nil {
		t.Fatal(err)
	}
	second, err := LockLauncherShared(root)
	if err != nil {
		t.Fatalf("second shared lock: %v", err)
	}
	defer second()
	if unlock, err := LockLauncher(root); !IsLauncherBusy(err) {
		if unlock != nil {
			unlock()
		}
		t.Fatalf("exclusive lock during shared ownership: %v", err)
	}
}

func TestNeedsMutationRecognizesUnfinishedBackupCleanup(t *testing.T) {
	for _, status := range []string{"committed", "rolled_back"} {
		t.Run(status, func(t *testing.T) {
			root := t.TempDir()
			updates := filepath.Join(root, ".updates")
			backup := filepath.Join(updates, "backups", "interrupted")
			mustWrite(t, filepath.Join(backup, "old-backend"), "backup")
			writeJSON(t, filepath.Join(updates, "update-state.json.previous"), State{
				ContractVersion: StateContract,
				Status:          status,
				BackupDir:       "backups/interrupted",
			})
			if needed, err := NeedsMutation(root); err != nil || !needed {
				t.Fatalf("interrupted cleanup: needed=%t, err=%v", needed, err)
			}
			if _, err := ApplyPending(root); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("backup remains after recovery: %v", err)
			}
			if needed, err := NeedsMutation(root); err != nil || needed {
				t.Fatalf("after cleanup: needed=%t, err=%v", needed, err)
			}
		})
	}
}

func TestPrepareRunnerSkipsPruningWhileBackendHoldsSharedLock(t *testing.T) {
	rel := "bin/ac2-updater"
	if runtime.GOOS == "windows" {
		rel += ".exe"
	}
	root := newFixture(t, map[string]string{rel: "installed updater"}, map[string]string{rel: "candidate updater"}, nil)
	if err := os.Chmod(filepath.Join(root, filepath.FromSlash(rel)), 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(root, ".updates", "runner", "ac2-stale", "updater")
	mustWrite(t, stale, "stale runner")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Dir(stale), old, old); err != nil {
		t.Fatal(err)
	}
	unlock, err := LockLauncherShared(root)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	first, err := PrepareRunner(root)
	if err != nil {
		t.Fatal(err)
	}
	second, err := PrepareRunner(root)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("both launches got the same runner: %s", first)
	}
	assertFile(t, first, "installed updater")
	assertFile(t, second, "installed updater")
	assertFile(t, stale, "stale runner")
}

func TestLauncherLockIsReleasedWhenOwnerIsKilled(t *testing.T) {
	const childRoot = "AC2_TEST_LAUNCHER_LOCK_ROOT"
	if root := os.Getenv(childRoot); root != "" {
		unlock, err := LockLauncher(root)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		fmt.Println("locked")
		time.Sleep(time.Minute)
		return
	}
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLauncherLockIsReleasedWhenOwnerIsKilled$")
	cmd.Env = append(os.Environ(), childRoot+"="+root)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || strings.TrimSpace(line) != "locked" {
		t.Fatalf("owner did not acquire its lock: %q, %v", line, err)
	}
	unlock, err := LockLauncher(root)
	if unlock != nil {
		unlock()
	}
	if !errors.Is(err, errLauncherBusy) {
		t.Fatalf("child did not exclude parent: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	unlock, err = LockLauncher(root)
	if err != nil {
		t.Fatalf("killed owner still blocks recovery: %v", err)
	}
	unlock()
}

func TestRunningPOSIXLauncherCopySurvivesPruning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows protects running executables itself")
	}
	root := t.TempDir()
	dir := filepath.Join(root, ".updates", "runner", "ac2-live-fixture")
	runner := filepath.Join(dir, "ac2-updater")
	mustWrite(t, runner, "runner fixture")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "package-link")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(root, runner)
	if err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][2]string{{root, runner}, {alias, runner}, {root, filepath.Join(alias, rel)}} {
		unpin, err := PinRunner(paths[0], paths[1])
		if err != nil {
			t.Fatal(err)
		}
		pruneRunners(root, "")
		_, pinnedErr := os.Stat(runner)
		unpin()
		if pinnedErr != nil {
			t.Fatalf("live runner copy was pruned for %q: %v", paths, pinnedErr)
		}
	}
	pruneRunners(root, "")
	if _, err := os.Stat(runner); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale copy was not pruned after exit: %v", err)
	}
}

func TestCommitRemovesConsumedArchiveAndPrunesStaleRunners(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
	asset := filepath.Join(root, filepath.FromSlash(mustPending(t, root).AssetPath))
	runner := filepath.Join(root, ".updates", "runner", "ac2-owned", "ac2-updater")
	stale := filepath.Join(root, ".updates", "runner", "ac2-stale", "ac2-updater")
	recent := filepath.Join(root, ".updates", "runner", "ac2-recent", "ac2-updater")
	for _, name := range []string{runner, stale, recent} {
		mustWrite(t, name, "runner")
	}
	old := time.Now().Add(-time.Hour)
	for _, name := range []string{runner, stale} {
		dir := filepath.Dir(name)
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(dir); err != nil || time.Since(info.ModTime()) < 30*time.Minute {
			t.Fatalf("could not age %s: %v", dir, err)
		}
	}
	if _, err := ApplyPendingFromRunner(root, runner); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(root); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{asset, filepath.Dir(stale)} {
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was not removed: %v", name, err)
		}
	}
	assertFile(t, runner, "runner")
	assertFile(t, recent, "runner")
}

func TestCommittedStateDoesNotDiscardNextPendingUpdate(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "one"}, map[string]string{"bin/app.exe": "two"}, nil)
	if _, err := ApplyPending(root); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(root); err != nil {
		t.Fatal(err)
	}
	stagePending(t, root, "2", "3", map[string]string{"bin/app.exe": "three"})
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" || result.TargetVersion != "3" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "three")
}

func TestApplyPendingFinishesCommittedSameTargetCrashCleanupWithoutReapply(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "one"}, map[string]string{"bin/app.exe": "two"}, nil)
	if _, err := ApplyPending(root); err != nil {
		t.Fatal(err)
	}
	state := mustState(t, root)
	state.Status = "committed"
	state.CurrentVersion = state.TargetVersion
	writeJSON(t, filepath.Join(root, ".updates", "update-state.json"), state)
	assertFile(t, filepath.Join(root, "bin/app.exe"), "two")

	result, err := applyPending(root, "", func(_ string, _ int) error {
		t.Fatal("committed same-target cleanup must not reapply files")
		return nil
	})
	if err != nil || result.Status != "no_pending" || result.CurrentVersion != "2" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".updates", "pending-update.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("same-target pending marker survived cleanup: %v", err)
	}
	cleaned := mustState(t, root)
	if cleaned.BackupDir != "" || len(cleaned.Journal) != 0 {
		t.Fatalf("committed cleanup retained recovery data: %+v", cleaned)
	}
}

func TestApplyPendingBindsPreservedRunnerIdentityToState(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "one"}, map[string]string{"bin/app.exe": "two"}, nil)
	runner := filepath.Join(root, ".updates", "runner", "ac2-updater-fixture.exe")
	mustWrite(t, runner, "runner-v1")
	result, err := ApplyPendingFromRunner(root, runner)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	state := mustState(t, root)
	if state.RunnerPath != ".updates/runner/ac2-updater-fixture.exe" {
		t.Fatalf("runner identity not bound to state: %+v", state)
	}

	outside := filepath.Join(t.TempDir(), "outside-runner.exe")
	mustWrite(t, outside, "outside")
	otherRoot := newFixture(t, map[string]string{"bin/app.exe": "one"}, map[string]string{"bin/app.exe": "two"}, nil)
	_, err = ApplyPendingFromRunner(otherRoot, outside)
	assertUpdateCode(t, err, "runner_identity_invalid")
	assertFile(t, filepath.Join(otherRoot, "bin/app.exe"), "one")
}

func TestApplyPendingBindsRunnerThroughSymlinkedInstallRoot(t *testing.T) {
	for _, absolute := range []bool{false, true} {
		name := "relative asset path"
		if absolute {
			name = "absolute asset path"
		}
		t.Run(name, func(t *testing.T) {
			testApplyPendingBindsRunnerThroughSymlinkedInstallRoot(t, absolute)
		})
	}
}

func testApplyPendingBindsRunnerThroughSymlinkedInstallRoot(t *testing.T, absoluteAssetPath bool) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
	if absoluteAssetPath {
		pending := mustPending(t, root)
		pending.AssetPath = filepath.Join(root, filepath.FromSlash(pending.AssetPath))
		writeJSON(t, filepath.Join(root, ".updates", "pending-update.json"), pending)
	}
	rel := ".updates/runner/ac2-fixture/ac2-updater"
	runner := filepath.Join(root, filepath.FromSlash(rel))
	mustWrite(t, runner, "preserved runner")
	alias := filepath.Join(t.TempDir(), "package")
	if runtime.GOOS == "windows" {
		// Exercise NTFS junction resolution even when symlinks are available.
		cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			"New-Item -ItemType Junction -Path $env:AC2_TEST_ROOT_ALIAS -Target $env:AC2_TEST_REAL_ROOT -ErrorAction Stop")
		cmd.Env = append(os.Environ(), "AC2_TEST_ROOT_ALIAS="+alias, "AC2_TEST_REAL_ROOT="+root)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create install-root junction: %v\n%s", err, output)
		}
	} else if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveRunnerIdentity(root, filepath.Join(alias, filepath.FromSlash(rel))); err != nil || got != rel {
		t.Fatalf("runner through root symlink = %q, %v", got, err)
	}
	if result, err := ApplyPendingFromRunner(alias, runner); err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if state := mustState(t, root); state.RunnerPath != rel {
		t.Fatalf("runner path = %q, want %q", state.RunnerPath, rel)
	}
}

func TestApplyPendingAllowsDatabaseMigrationChanges(t *testing.T) {
	current := map[string]string{"bin/app.exe": "one", "bin/tool.exe": "schema-tool", "migrations/001_schema.sql": "old schema"}
	next := map[string]string{"bin/app.exe": "two", "bin/tool.exe": "schema-tool", "migrations/001_schema.sql": "new schema"}
	root := newFixture(t, current, next, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "two")
	assertFile(t, filepath.Join(root, "migrations/001_schema.sql"), "new schema")
}

func TestDatabaseMigrationToolUpgradeDoesNotRequireMigrationContract(t *testing.T) {
	schemaTool := platformManagedToolPath()
	current := map[string]string{"bin/ac2": "one", schemaTool: "schema-tool"}
	next := map[string]string{"bin/ac2": "two", schemaTool: "changed-schema-tool"}
	root := newFixture(t, current, next, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "bin/ac2"), "two")
}

func TestApplyPendingAllowsOnlyManifestBoundMigrationPlan(t *testing.T) {
	current := map[string]string{
		"bin/app.exe": "one", "bin/tool.exe": "schema-tool",
		"migrations/001_schema.sql":   "old schema",
		"migrations/005_existing.sql": "ALTER TABLE records ADD COLUMN IF NOT EXISTS old_value INT;",
	}
	next := map[string]string{
		"bin/app.exe": "two", "bin/tool.exe": "new-schema-tool",
		"migrations/001_schema.sql":    "new schema",
		"migrations/005_existing.sql":  "ALTER TABLE records ADD COLUMN IF NOT EXISTS old_value INT;",
		"migrations/006_admission.sql": "CREATE TABLE admission (id BIGINT PRIMARY KEY, parent_id BIGINT, CONSTRAINT fk_parent FOREIGN KEY (parent_id) REFERENCES admission(id)); ALTER TABLE admission MODIFY COLUMN parent_id BIGINT NULL;",
	}
	root := newFixture(t, current, next, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "migrations/006_admission.sql"), next["migrations/006_admission.sql"])
}

func TestApplyPendingAllowsChangedHistoricalMigration(t *testing.T) {
	current := map[string]string{
		"bin/app.exe":                 "one",
		"migrations/005_existing.sql": "ALTER TABLE records ADD COLUMN IF NOT EXISTS old_value INT;",
	}
	next := map[string]string{
		"bin/app.exe":                 "two",
		"migrations/005_existing.sql": "ALTER TABLE records ADD COLUMN IF NOT EXISTS changed_value INT;",
	}
	root := newFixture(t, current, next, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "migrations/005_existing.sql"), next["migrations/005_existing.sql"])
}

func TestApplyPendingAllowsNewMigrationWithoutFingerprintContract(t *testing.T) {
	current := map[string]string{
		"bin/app.exe":                 "one",
		"migrations/001_schema.sql":   "old schema",
		"migrations/005_existing.sql": "ALTER TABLE records ADD COLUMN IF NOT EXISTS old_value INT;",
	}
	next := map[string]string{
		"bin/app.exe":                 "two",
		"migrations/001_schema.sql":   "new schema",
		"migrations/005_existing.sql": "ALTER TABLE records ADD COLUMN IF NOT EXISTS old_value INT;",
		"migrations/006_bad.sql":      "DROP TABLE records;",
	}
	root := newFixture(t, current, next, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "migrations/006_bad.sql"), next["migrations/006_bad.sql"])
}

func TestApplyPendingDoesNotBlockOnMigrationFingerprintMetadata(t *testing.T) {
	current := map[string]string{
		"bin/app.exe":               "one",
		"migrations/001_schema.sql": "old schema",
	}
	next := map[string]string{
		"bin/app.exe":                  "two",
		"migrations/001_schema.sql":    "new schema",
		"migrations/006_admission.sql": "CREATE TABLE admission (id BIGINT PRIMARY KEY);",
	}
	next["migrations/006_admission.sql"] = "CREATE TABLE silently_changed (id BIGINT PRIMARY KEY);"
	root := newFixture(t, current, next, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "migrations/006_admission.sql"), next["migrations/006_admission.sql"])
}

func TestApplyPendingV2UsesCompleteManifestWithoutHistoricalSourceInventory(t *testing.T) {
	schemaTool := platformManagedToolPath()
	current := map[string]string{
		"bin/app.exe":               "old",
		"migrations/001_schema.sql": "old schema",
		"scripts/legacy.ps1":        "remove me",
	}
	current[schemaTool] = "old-schema-tool"
	next := map[string]string{
		"bin/app.exe":                    "new",
		"migrations/001_schema.sql":      "old schema",
		"migrations/002_expand_only.sql": "ALTER TABLE records ADD COLUMN IF NOT EXISTS added_value INT;",
	}
	next[schemaTool] = "new-schema-tool"
	root := newFixture(t, current, next, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "legacy.ps1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("complete-manifest removal was not applied: %v", err)
	}
	assertFile(t, filepath.Join(root, filepath.FromSlash(schemaTool)), "new-schema-tool")
}

func TestApplyPendingDoesNotBlockOnMigrationPolicyMetadata(t *testing.T) {
	schemaTool := platformManagedToolPath()
	current := map[string]string{
		"migrations/001_schema.sql": "old schema",
	}
	current[schemaTool] = "old-schema-tool"
	next := map[string]string{
		"migrations/001_schema.sql": "new schema",
	}
	next[schemaTool] = "new-schema-tool"
	next["PACKAGE_MIGRATION_UPDATE.json"] = `{"database_policy":"unspecified","future_field":"ignored"}`
	root := newFixture(t, current, next, nil)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestDirectUpdatePreflightAndApplyWithCumulativeManagedFiles(t *testing.T) {
	schemaTool := platformManagedToolPath()
	current := map[string]string{
		"bin/app.exe":               "old-app",
		"migrations/001_schema.sql": "CREATE TABLE existing_table (id BIGINT PRIMARY KEY);",
		"Legacy/Removed.TXT":        "remove-me",
		schemaTool:                  "old-schema-tool",
	}
	next := map[string]string{
		"bin/app.exe":                    "new-app",
		"migrations/001_schema.sql":      "CREATE TABLE existing_table (id BIGINT PRIMARY KEY, title TEXT);",
		"migrations/002_expand_only.sql": "ALTER TABLE existing_table ADD COLUMN IF NOT EXISTS title TEXT;",
		schemaTool:                       "new-schema-tool",
	}
	addReleaseStatus(t, next, "0.5.0")

	root := t.TempDir()
	for rel, body := range current {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(rel)), body)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "0.4.0", current)
	asset := filepath.Join(t.TempDir(), "ac2-candidate.zip")
	writePackageZipWithManifestPrefix(t, asset, "0.5.0", next, nil, nil)
	required := make([]string, 0, len(next))
	for rel := range next {
		required = append(required, rel)
	}
	sort.Strings(required)
	candidate := Candidate{CurrentVersion: "0.4.0", TargetVersion: "0.5.0", AssetPath: asset, RequiredFiles: required}
	if err := PreflightCandidate(root, candidate); err != nil {
		t.Fatalf("direct preflight failed: %v", err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "old-app")
	if _, err := os.Stat(filepath.Join(root, ".updates")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preflight mutated package update state: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(root, ".updates"), 0o700); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(root, ".updates", "ac2-candidate.zip")
	data, err := os.ReadFile(asset)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, data, 0o600); err != nil {
		t.Fatal(err)
	}
	writeJSON(t, filepath.Join(root, ".updates", "pending-update.json"), Pending{
		ContractVersion: PendingContract,
		CurrentVersion:  "0.4.0",
		TargetVersion:   "0.5.0",
		AssetPath:       filepath.ToSlash(filepath.Join(".updates", "ac2-candidate.zip")),
		RequiredFiles:   required,
	})
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("direct apply result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "bin/app.exe"), "new-app")
	if _, err := os.Stat(filepath.Join(root, "Legacy", "Removed.TXT")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed managed file remains after direct update: %v", err)
	}
}

func TestDirectUpdateApplyPreservesRuntimeData(t *testing.T) {
	schemaTool := platformManagedToolPath()
	current := map[string]string{
		"archive-center-2.js":       "plugin-old",
		"bin/ac2.exe":               "backend-old",
		"migrations/001_schema.sql": "CREATE TABLE existing_table (id BIGINT PRIMARY KEY);",
		schemaTool:                  "tool-old",
	}
	next := map[string]string{
		"archive-center-2.js":       "plugin-new",
		"bin/ac2.exe":               "backend-new",
		"migrations/001_schema.sql": "CREATE TABLE existing_table (id BIGINT PRIMARY KEY, title TEXT);",
		schemaTool:                  "tool-new",
	}
	addReleaseStatus(t, next, "0.4.1")

	root := t.TempDir()
	for rel, body := range current {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(rel)), body)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "0.4.0", current)
	mustWrite(t, filepath.Join(root, ".runtime", "mariadb-data", "sentinel.txt"), "database-kept")
	mustWrite(t, filepath.Join(root, ".runtime", "vectors", "sentinel.txt"), "vectors-kept")
	if err := os.MkdirAll(filepath.Join(root, ".updates"), 0o700); err != nil {
		t.Fatal(err)
	}
	stagePending(t, root, "0.4.0", "0.4.1", next)

	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("managed update result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "archive-center-2.js"), "plugin-new")
	assertFile(t, filepath.Join(root, "bin", "ac2.exe"), "backend-new")
	assertFile(t, filepath.Join(root, ".runtime", "mariadb-data", "sentinel.txt"), "database-kept")
	assertFile(t, filepath.Join(root, ".runtime", "vectors", "sentinel.txt"), "vectors-kept")
}

func TestCandidateContractsAllowAdditiveFieldsWithoutWeakeningRequiredChecks(t *testing.T) {
	schemaTool := platformManagedToolPath()
	current := map[string]string{
		"migrations/001_schema.sql": "CREATE TABLE existing_table (id BIGINT PRIMARY KEY);",
		schemaTool:                  "tool-old",
	}
	next := map[string]string{
		"migrations/001_schema.sql": current["migrations/001_schema.sql"],
		schemaTool:                  "tool-new",
	}
	addReleaseStatus(t, next, "0.4.1")
	for _, name := range []string{PackageReleaseStatusName} {
		var value map[string]any
		if err := json.Unmarshal([]byte(next[name]), &value); err != nil {
			t.Fatal(err)
		}
		value["future_additive_metadata"] = "accepted"
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		next[name] = string(data)
	}

	root := t.TempDir()
	for rel, body := range current {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(rel)), body)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "0.4.0", current)
	if err := os.MkdirAll(filepath.Join(root, ".updates"), 0o700); err != nil {
		t.Fatal(err)
	}
	stagePending(t, root, "0.4.0", "0.4.1", next)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("additive candidate fields blocked update: result=%+v err=%v", result, err)
	}
}

func TestManagedFileRemovalsPreserveManifestPathCase(t *testing.T) {
	current := map[string]manifestFile{
		"archive-center-2.js": {Path: "archive-center-2.js"},
		"legacy/removed.txt":  {Path: "Legacy/Removed.TXT"},
	}
	next := map[string]manifestFile{
		"archive-center-2.js": {Path: "archive-center-2.js"},
	}
	removed := managedFileRemovals(current, next)
	if len(removed) != 1 || removed[0] != "Legacy/Removed.TXT" {
		t.Fatalf("removed paths = %v", removed)
	}
}

func TestDirectUpdateAllowsCandidateMigrationChangesAndRemovals(t *testing.T) {
	schemaTool := platformManagedToolPath()
	current := map[string]string{
		"migrations/001_schema.sql":   "CREATE TABLE existing_table (id BIGINT PRIMARY KEY);",
		"migrations/002_obsolete.sql": "ALTER TABLE existing_table ADD COLUMN IF NOT EXISTS obsolete_value INT;",
		"migrations/003_later.sql":    "CREATE TABLE IF NOT EXISTS later_table (id BIGINT PRIMARY KEY);",
		schemaTool:                    "old-schema-tool",
	}
	next := map[string]string{
		"migrations/001_schema.sql": "CREATE TABLE existing_table (id BIGINT PRIMARY KEY, title TEXT);",
		"migrations/003_later.sql":  "CREATE TABLE IF NOT EXISTS later_table (id BIGINT PRIMARY KEY, label TEXT);",
		"migrations/010_added.sql":  "ALTER TABLE later_table ADD COLUMN IF NOT EXISTS added_value INT;",
		schemaTool:                  "new-schema-tool",
	}
	addReleaseStatus(t, next, "0.5.0")
	root := t.TempDir()
	for rel, body := range current {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(rel)), body)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "0.4.0", current)
	stagePending(t, root, "0.4.0", "0.5.0", next)
	result, err := ApplyPending(root)
	if err != nil || result.Status != "applied_pending_health" {
		t.Fatalf("direct apply result=%+v err=%v", result, err)
	}
	assertFile(t, filepath.Join(root, "migrations", "001_schema.sql"), next["migrations/001_schema.sql"])
	assertFile(t, filepath.Join(root, "migrations", "003_later.sql"), next["migrations/003_later.sql"])
	assertFile(t, filepath.Join(root, "migrations", "010_added.sql"), next["migrations/010_added.sql"])
	if _, statErr := os.Stat(filepath.Join(root, "migrations", "002_obsolete.sql")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("removed migration remains after direct update: %v", statErr)
	}
}

func TestDirectUpdatePreflightRejectsUnverifiedReleasePackage(t *testing.T) {
	schemaTool := platformManagedToolPath()
	current := map[string]string{
		"migrations/001_schema.sql": "CREATE TABLE existing_table (id BIGINT PRIMARY KEY);",
		schemaTool:                  "old-schema-tool",
	}
	next := map[string]string{
		"migrations/001_schema.sql": current["migrations/001_schema.sql"],
		schemaTool:                  "new-schema-tool",
	}
	addReleaseStatus(t, next, "0.5.0")
	next[PackageReleaseStatusName] = fmt.Sprintf(`{"contract_version":%q,"target_version":"0.5.0","release_ready":false,"automatic_update_apply":true}`, PackageReleaseStatusContract)
	root := t.TempDir()
	for rel, body := range current {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(rel)), body)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "0.4.0", current)
	asset := filepath.Join(t.TempDir(), "candidate.zip")
	writePackageZipWithManifestPrefix(t, asset, "0.5.0", next, nil, nil)
	err := PreflightCandidate(root, Candidate{
		CurrentVersion: "0.4.0",
		TargetVersion:  "0.5.0",
		AssetPath:      asset,
		RequiredFiles:  []string{PackageReleaseStatusName, schemaTool},
	})
	assertUpdateCode(t, err, "package_release_unverified")
}

func TestDirectUpdatePreflightIgnoresLegacyMigrationFingerprintMetadata(t *testing.T) {
	schemaTool := platformManagedToolPath()
	current := map[string]string{
		"migrations/001_schema.sql": "CREATE TABLE existing_table (id BIGINT PRIMARY KEY);",
		schemaTool:                  "old-schema-tool",
	}
	root := t.TempDir()
	for rel, body := range current {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(rel)), body)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "0.4.0", current)
	next := map[string]string{
		"migrations/001_schema.sql":     current["migrations/001_schema.sql"],
		schemaTool:                      "new-schema-tool",
		"PACKAGE_MIGRATION_UPDATE.json": `{"contract_version":"obsolete","minimum_source_version":"4.0.0","direct_update_supported":false}`,
	}
	addReleaseStatus(t, next, "0.5.0")
	asset := filepath.Join(t.TempDir(), "candidate.zip")
	writePackageZipWithManifestPrefix(t, asset, "0.5.0", next, nil, nil)
	if err := PreflightCandidate(root, Candidate{CurrentVersion: "0.4.0", TargetVersion: "0.5.0", AssetPath: asset, RequiredFiles: []string{schemaTool}}); err != nil {
		t.Fatalf("preflight blocked ignored migration metadata: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".updates")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("preflight mutated update state: %v", statErr)
	}
}

func TestDirectUpdatePreflightHasNoProductVersionBaseline(t *testing.T) {
	schemaTool := platformManagedToolPath()
	current := map[string]string{schemaTool: "old-schema-tool"}
	next := map[string]string{schemaTool: "new-schema-tool"}
	addReleaseStatus(t, next, "0.5.0")
	root := t.TempDir()
	for rel, body := range current {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(rel)), body)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "0.1.0", current)
	asset := filepath.Join(t.TempDir(), "candidate.zip")
	writePackageZipWithManifestPrefix(t, asset, "0.5.0", next, nil, nil)
	err := PreflightCandidate(root, Candidate{CurrentVersion: "0.1.0", TargetVersion: "0.5.0", AssetPath: asset, RequiredFiles: []string{schemaTool}})
	if err != nil {
		t.Fatalf("preflight applied a product version baseline: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".updates")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("preflight mutated update state: %v", statErr)
	}
}

func platformManagedToolPath() string {
	if runtime.GOOS == "windows" {
		return "bin/tool.exe"
	}
	return "bin/tool"
}

func TestManagedInstallModePreservesPOSIXExecutables(t *testing.T) {
	for _, rel := range []string{"bin/ac2", "bin/ac2-updater", "bin/start.sh", "start.command"} {
		if got := managedInstallMode(rel, 0o644, "linux"); got != 0o755 {
			t.Fatalf("managedInstallMode(%q) = %#o, want 0755", rel, got)
		}
	}
	if got := managedInstallMode("prompts/critic_system.txt", 0, "linux"); got != 0o644 {
		t.Fatalf("regular POSIX mode = %#o, want 0644", got)
	}
	if got := managedInstallMode("bin/ac2.exe", 0o640, "windows"); got != 0o640 {
		t.Fatalf("Windows mode = %#o, want archived 0640", got)
	}
}

func TestValidateInstalledApplyHelperAllowsChangedUpdaterFile(t *testing.T) {
	rel := "bin/ac2-updater"
	if runtime.GOOS == "windows" {
		rel += ".exe"
	}
	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(rel))
	mustWrite(t, path, "verified updater")
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest(t, filepath.Join(root, ManifestName), "1", map[string]string{rel: "verified updater"})
	if err := ValidateInstalledApplyHelper(root); err != nil {
		t.Fatalf("valid apply helper rejected: %v", err)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "", map[string]string{rel: "verified updater"})
	if err := ValidateInstalledApplyHelper(root); err == nil || !strings.Contains(err.Error(), "no package_version") {
		t.Fatalf("missing package_version error = %v", err)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "1", map[string]string{rel: "verified updater"})
	if err := os.WriteFile(path, []byte("tampered updater"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ValidateInstalledApplyHelper(root); err != nil {
		t.Fatalf("changed apply helper rejected: %v", err)
	}
}

func TestValidateInstalledApplyHelperRequiresPOSIXExecutableBit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not use POSIX executable mode bits")
	}
	root := t.TempDir()
	rel := "bin/ac2-updater"
	path := filepath.Join(root, filepath.FromSlash(rel))
	mustWrite(t, path, "updater")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "1", map[string]string{rel: "updater"})
	if err := ValidateInstalledApplyHelper(root); err == nil || !strings.Contains(err.Error(), "not executable") {
		t.Fatalf("non-executable helper error = %v", err)
	}
}

func addReleaseStatus(t *testing.T, next map[string]string, targetVersion string) {
	t.Helper()
	next[PackageReleaseStatusName] = fmt.Sprintf(`{"contract_version":%q,"target_version":%q,"release_ready":true,"automatic_update_apply":true}`, PackageReleaseStatusContract, targetVersion)
}

type zipEntry struct {
	name, body string
	mode       os.FileMode
}

func newFixture(t *testing.T, current, next map[string]string, extras []zipEntry) string {
	return newFixtureWithManifestPrefixes(t, current, next, nil, nil, extras...)
}

func newFixtureWithManifestPrefixes(t *testing.T, current, next map[string]string, currentPrefix, candidatePrefix []byte, extras ...zipEntry) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range current {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(rel)), body)
	}
	writeManifest(t, filepath.Join(root, ManifestName), "1", current)
	if len(currentPrefix) > 0 {
		prependFile(t, filepath.Join(root, ManifestName), currentPrefix)
	}
	updates := filepath.Join(root, ".updates")
	if err := os.MkdirAll(updates, 0o700); err != nil {
		t.Fatal(err)
	}
	stagePendingWithManifestPrefix(t, root, "1", "2", next, candidatePrefix, extras)
	return root
}

func stagePending(t *testing.T, root, currentVersion, targetVersion string, files map[string]string) {
	t.Helper()
	stagePendingWithExtras(t, root, currentVersion, targetVersion, files, nil)
}

func stagePendingWithExtras(t *testing.T, root, currentVersion, targetVersion string, files map[string]string, extras []zipEntry) {
	stagePendingWithManifestPrefix(t, root, currentVersion, targetVersion, files, nil, extras)
}

func stagePendingWithManifestPrefix(t *testing.T, root, currentVersion, targetVersion string, files map[string]string, manifestPrefix []byte, extras []zipEntry) {
	t.Helper()
	updates := filepath.Join(root, ".updates")
	assetName := "staged-" + targetVersion + ".zip"
	asset := filepath.Join(updates, assetName)
	if _, exists := files[PackageReleaseStatusName]; !exists {
		addReleaseStatus(t, files, targetVersion)
	}
	writePackageZipWithManifestPrefix(t, asset, targetVersion, files, manifestPrefix, extras)
	required := make([]string, 0, len(files))
	for rel := range files {
		required = append(required, filepath.ToSlash(rel))
	}
	sort.Strings(required)
	writeJSON(t, filepath.Join(updates, "pending-update.json"), Pending{ContractVersion: PendingContract, CurrentVersion: currentVersion, TargetVersion: targetVersion, AssetPath: filepath.ToSlash(filepath.Join(".updates", assetName)), RequiredFiles: required})
}

func writePackageZip(t *testing.T, path string, files map[string]string, extras []zipEntry) {
	writePackageZipWithManifestPrefix(t, path, "2", files, nil, extras)
}

func writePackageZipWithManifestPrefix(t *testing.T, path, packageVersion string, files map[string]string, manifestPrefix []byte, extras []zipEntry) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	manifest := manifestFor(packageVersion, files)
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	entries := []zipEntry{{name: "release/" + ManifestName, body: string(append(append([]byte{}, manifestPrefix...), data...))}}
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		entries = append(entries, zipEntry{name: "release/" + filepath.ToSlash(k), body: files[k]})
	}
	entries = append(entries, extras...)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			h.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeManifest(t *testing.T, path, packageVersion string, files map[string]string) {
	t.Helper()
	writeJSON(t, path, manifestFor(packageVersion, files))
}
func prependFile(t *testing.T, path string, prefix []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(append([]byte{}, prefix...), data...), 0o600); err != nil {
		t.Fatal(err)
	}
}
func manifestFor(packageVersion string, files map[string]string) packageManifest {
	m := packageManifest{SchemaVersion: "ac2.package-file-manifest.v1", PackageVersion: packageVersion}
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		body := []byte(files[k])
		m.Files = append(m.Files, manifestFile{Path: filepath.ToSlash(k), SHA256: fmt.Sprintf("%x", sha256.Sum256(body)), SizeBytes: int64(len(body))})
	}
	return m
}
func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}
func assertFile(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != want {
		t.Fatalf("%s=%q want %q", path, b, want)
	}
}
func assertUpdateCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("wanted %s error", want)
	}
	var updateErr *UpdateError
	if !errors.As(err, &updateErr) || updateErr.Code != want {
		t.Fatalf("err=%v want code %s", err, want)
	}
}
func mustPending(t *testing.T, root string) Pending {
	t.Helper()
	var p Pending
	b, err := os.ReadFile(filepath.Join(root, ".updates", "pending-update.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	return p
}
func mustState(t *testing.T, root string) State {
	t.Helper()
	var s State
	b, err := os.ReadFile(filepath.Join(root, ".updates", "update-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}
