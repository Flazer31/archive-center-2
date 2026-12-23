package packageupdate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"archivecenter2/goservice/internal/osfile"
)

// DBCheckpoint binds data identity and migration recovery to the binary journal.
type DBCheckpoint struct {
	DataDir          string `json:"data_dir,omitempty"`
	Generation       string `json:"db_gen,omitempty"`
	OldVersion       string `json:"old_ver,omitempty"`
	NewVersion       string `json:"new_ver,omitempty"`
	BackupID         string `json:"backup_id,omitempty"`
	HasBackup        bool   `json:"has_backup"`
	MigrationStarted bool   `json:"migration_started"`
	MigrationFailed  bool   `json:"migration_failed,omitempty"`
	BackupDir        string `json:"-"` // absolute journal-owned directory for database backup
	TargetDir        string `json:"-"` // inactive version directory available to the migration owner
}

// DBHooks are invoked under the exclusive backend lock. Restore must be
// idempotent, including a fresh database (HasBackup=false). Backup must leave
// the database unchanged on failure and durably publish its backup on success.
type DBHooks interface {
	Backup(DBCheckpoint) (generation string, hasBackup bool, err error)
	Migrate(DBCheckpoint) error
	Restore(DBCheckpoint) error
}

// LockDatabaseOffline uses the same run.lock byte as the managed database
// owner. A database process still being supervised cannot be copied/restored.
func LockDatabaseOffline(data string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(data, "run.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	unlock, err := lockFile(f, false)
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { unlock(); f.Close() }, nil
}

func dbHookCheckpoint(root string, paths rootPaths, state State) DBCheckpoint {
	c := state.DB
	c.BackupDir = filepath.Join(paths.updates, filepath.FromSlash(state.BackupDir))
	c.TargetDir = filepath.Join(root, filepath.FromSlash(state.NewPointer))
	return c
}

func rollbackRequired(status string) bool {
	switch status {
	case "applying", "prepared", "db_backup_ready", "migrating", "db_migrated", "switching", "rolling_back", "db_restored", "pointer_restored":
		return true
	}
	return false
}

func hitFault(faults []func(string), point string) {
	if len(faults) != 0 {
		faults[0](point)
	}
}

func checkpoint(paths rootPaths, state *State, status string, faults ...func(string)) error {
	hitFault(faults, "before:"+status)
	state.Status = status
	state.UpdatedAt = now()
	if err := writeJSONAtomic(paths.state, state); err != nil {
		return err
	}
	hitFault(faults, "after:"+status)
	return nil
}

// ResolveInstallRoot accepts the root, a version directory, or an installed
// executable path. Canonicalization makes both layouts share kernel locks.
func ResolveInstallRoot(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	abs, err = canonicalPath(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		abs = filepath.Dir(abs)
	}
	if filepath.Base(filepath.Dir(abs)) == "runner" && filepath.Base(filepath.Dir(filepath.Dir(abs))) == ".updates" {
		return filepath.Dir(filepath.Dir(filepath.Dir(abs))), nil
	}
	if filepath.Base(abs) == "bin" {
		abs = filepath.Dir(abs)
	}
	if filepath.Base(filepath.Dir(abs)) == "versions" {
		parent := filepath.Dir(filepath.Dir(abs))
		for _, marker := range []string{ManifestName, "current"} {
			if info, err := os.Stat(filepath.Join(parent, marker)); err == nil && !info.IsDir() {
				abs = parent
				break
			}
		}
	}
	return abs, nil
}

func readPointer(root string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, "current"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(b))
	if !validPointer(value) {
		return "", fmt.Errorf("invalid current version pointer")
	}
	return value, nil
}

// ActiveVersionRoot resolves the atomically published version pointer. Legacy
// packages have no current pointer and retain their root entrypoints.
func ActiveVersionRoot(root string) (string, error) {
	root, err := ResolveInstallRoot(root)
	if err != nil {
		return "", err
	}
	value, err := readPointer(root)
	if err != nil {
		return "", err
	}
	if value == "" {
		return root, nil
	}
	active, err := canonicalPath(filepath.Join(root, filepath.FromSlash(value)))
	if err != nil {
		return "", err
	}
	if !inside(active, filepath.Join(root, "versions")) {
		return "", fmt.Errorf("current version escapes install root")
	}
	return active, nil
}

func validPointer(value string) bool {
	return filepath.IsLocal(value) && filepath.ToSlash(filepath.Dir(value)) == "versions" && filepath.Base(value) == safeSegment(filepath.Base(value))
}

func setPointer(root, value string) error {
	path := filepath.Join(root, "current")
	if value == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncDir(root)
	}
	if !validPointer(value) {
		return fmt.Errorf("invalid current version pointer")
	}
	return WriteAtomic(path, []byte(value+"\n"))
}

func stageVersion(root, rel string, files []installFile) error {
	target := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if info, err := os.Lstat(filepath.Dir(target)); err != nil || !info.IsDir() {
		return fmt.Errorf("version directory unavailable: %v", err)
	}
	dir, err := os.MkdirTemp(filepath.Dir(target), ".stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	for _, file := range files {
		if file.Remove {
			continue
		}
		if err := replaceFile(file.Src, filepath.Join(dir, filepath.FromSlash(file.Rel)), file.Mode, file.Integrity); err != nil {
			return err
		}
	}
	// The current pointer remains unchanged during staging.
	current, err := readPointer(root)
	if err != nil {
		return err
	}
	if current == rel {
		return fmt.Errorf("target version is currently active")
	}
	if info, err := os.Lstat(target); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("version target is not a directory")
		}
		// Retry a previously published, inactive version if its exact contents
		// are still the authenticated candidate. Leave other versions for explicit cleanup.
		for _, file := range files {
			if file.Remove {
				continue
			}
			candidate := filepath.Join(target, filepath.FromSlash(file.Rel))
			if file.Integrity != nil {
				if err := verifyFileIntegrity(candidate, *file.Integrity); err != nil {
					return err
				}
			} else {
				old, err := os.ReadFile(candidate)
				if err != nil {
					return err
				}
				next, err := os.ReadFile(file.Src)
				if err != nil {
					return err
				}
				if string(old) != string(next) {
					return fmt.Errorf("existing version differs from candidate")
				}
			}
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := syncTreeDirs(dir); err != nil {
		return err
	}
	if err := osfile.Rename(dir, target); err != nil {
		return err
	}
	return syncDir(filepath.Dir(target))
}

// Sync directories bottom-up so prepared journal entries refer to durable files.
func syncTreeDirs(root string) error {
	var dirs []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	}); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := syncDir(dirs[i]); err != nil {
			return err
		}
	}
	return syncDir(filepath.Dir(root))
}

// A legacy runner can commit the root-compatible v1 package without knowing
// about current. Adopt that committed layout on the next new-runner launch.
// A fresh 2.0 installation is adopted by the same path.
var ErrAdoptionRolledBack = errors.New("legacy database migration failed and was rolled back: recovery of the 1.11 installation or a newer update is required")

func adoptionRecoveryRequired(state State) bool {
	version, _ := ParseVersion(state.CurrentVersion)
	return state.Adoption && state.Status == "rolled_back" && version[0] >= 2 && state.DB.MigrationFailed
}

func validAdoptionRepair(p Pending, exists bool, state State) bool {
	return exists && validatePending(p) == nil && sameVersion(p.CurrentVersion, state.CurrentVersion) &&
		comparePackageVersions(p.TargetVersion, state.CurrentVersion) > 0
}

func legacyAdoptionJournal(state State, paths rootPaths) []JournalEntry {
	if state.NewPointer != "" || (state.Status != "committed" && state.Status != "committed_cleanup_pending") {
		return nil
	}
	var old packageManifest
	for _, entry := range state.Journal {
		if !entry.Existed {
			continue
		}
		path := filepath.Join(paths.updates, filepath.FromSlash(entry.BackupPath))
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if entry.Path == ManifestName {
			old, err = readPackageManifest(path)
			if err != nil {
				return nil
			}
		}
	}
	version, _ := ParseVersion(old.PackageVersion)
	if version[0] != 1 {
		return nil
	}
	entries := map[string]JournalEntry{}
	for _, entry := range state.Journal {
		entries[entry.Path] = entry
	}
	for _, file := range old.Files {
		rel := canonicalRelativePath(file.Path)
		if err := validateManagedPath(rel); err != nil {
			return nil
		}
		path := filepath.Join(filepath.Dir(paths.updates), filepath.FromSlash(rel))
		if entry, ok := entries[rel]; ok {
			if !entry.Existed {
				return nil
			}
			path = filepath.Join(paths.updates, filepath.FromSlash(entry.BackupPath))
		}
		if verifyFileIntegrity(path, file) != nil {
			return nil
		}
	}
	return state.Journal
}

func needsVersionAdoption(root string) (bool, error) {
	_, paths, err := resolveRoot(root)
	if err != nil {
		return false, err
	}
	state, exists, err := readState(paths.state)
	if err != nil {
		return false, err
	}
	if exists && adoptionRecoveryRequired(state) {
		pending, pendingExists, err := readPending(paths.pending)
		if err == nil && validAdoptionRepair(pending, pendingExists, state) {
			// The pending-update transaction owns recovery of this package.
			return false, nil
		}
		return false, ErrAdoptionRolledBack
	}
	pointer, err := readPointer(root)
	if err != nil || pointer != "" {
		return false, err
	}
	manifest, err := readPackageManifest(filepath.Join(root, ManifestName))
	if err != nil {
		return false, nil
	}
	version, _ := ParseVersion(manifest.PackageVersion)
	return version[0] >= 2, nil
}

// AdoptVersionLayout publishes current after the old v1 journal is committed.
// The caller holds launcher.lock exclusively. No DB hook runs during adoption.
func AdoptVersionLayout(root string) error {
	_, err := AdoptVersionLayoutWithDB(root, "", nil)
	return err
}

// AdoptVersionLayoutWithDB uses the normal update journal when a committed
// root-compatible 2.0 package first opens its database under the new runner.
// The old runner has already committed its root files; this transaction owns
// the new pointer and database backup through the first real health check.
func AdoptVersionLayoutWithDB(root, data string, db DBHooks) (Result, error) {
	root, paths, err := resolveRoot(root)
	if err != nil {
		return Result{}, err
	}
	needed, err := needsVersionAdoption(root)
	if err != nil || !needed {
		return Result{}, err
	}
	unlock, err := LockBackendExclusive(root)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	state, exists, err := readState(paths.state)
	if err != nil {
		return Result{}, err
	}
	if exists && (rollbackRequired(state.Status) || state.Status == "applied_pending_health") {
		return Result{}, fmt.Errorf("legacy handoff has not committed")
	}
	manifest, err := readPackageManifest(filepath.Join(root, ManifestName))
	if err != nil {
		return Result{}, err
	}
	managed, _, err := verifyCurrentPackage(root)
	if err != nil {
		return Result{}, err
	}
	files := make([]installFile, 0, len(managed)+1)
	for _, entry := range managed {
		src := filepath.Join(root, filepath.FromSlash(entry.Path))
		info, err := os.Stat(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Result{}, err
		}
		files = append(files, installFile{Rel: entry.Path, Src: src, Mode: info.Mode().Perm()})
	}
	files = append(files, installFile{Rel: ManifestName, Src: filepath.Join(root, ManifestName), Mode: 0o644})
	pointer := filepath.ToSlash(filepath.Join("versions", safeSegment(manifest.PackageVersion)))
	if err := stageVersion(root, pointer, files); err != nil {
		return Result{}, err
	}
	if db == nil {
		return Result{}, setPointer(root, pointer)
	}
	// A legacy commit normally removes its backup. If its journal survived,
	// retain the verified old program entries through adoption's rollback.
	legacyJournal := legacyAdoptionJournal(state, paths)
	state = State{
		ContractVersion: StateContract, Adoption: true, NewPointer: pointer,
		Journal:        legacyJournal,
		CurrentVersion: manifest.PackageVersion, TargetVersion: manifest.PackageVersion,
		BackupDir: filepath.ToSlash(filepath.Join("backups", safeSegment(manifest.PackageVersion)+"-adopt-"+time.Now().UTC().Format("20060102T150405.000000000Z"))),
	}
	state.DB = DBCheckpoint{DataDir: data, OldVersion: "1.11.0", NewVersion: manifest.PackageVersion, BackupID: filepath.Base(state.BackupDir)}
	backup := filepath.Join(paths.updates, filepath.FromSlash(state.BackupDir))
	if err := os.MkdirAll(backup, 0700); err != nil {
		return Result{}, err
	}
	if err := checkpoint(paths, &state, "prepared"); err != nil {
		return Result{}, err
	}
	fail := func(cause error) (Result, error) {
		result, restored := rollbackWithDB(root, paths, state, true, db)
		if restored == nil {
			version, _ := ParseVersion(result.CurrentVersion)
			if version[0] >= 2 && state.DB.MigrationFailed {
				return Result{}, errors.Join(cause, ErrAdoptionRolledBack)
			}
			return Result{}, fmt.Errorf("legacy adoption failed; previous program and database restored: %w", cause)
		}
		return Result{}, errors.Join(cause, restored)
	}
	state.DB.Generation, state.DB.HasBackup, err = db.Backup(dbHookCheckpoint(root, paths, state))
	if err != nil {
		return fail(err)
	}
	if err := syncTreeDirs(backup); err != nil {
		return fail(err)
	}
	if err := checkpoint(paths, &state, "db_backup_ready"); err != nil {
		return fail(err)
	}
	state.DB.MigrationStarted = true
	if err := checkpoint(paths, &state, "migrating"); err != nil {
		return fail(err)
	}
	if err := db.Migrate(dbHookCheckpoint(root, paths, state)); err != nil {
		state.DB.MigrationFailed = state.DB.HasBackup && state.DB.MigrationStarted
		return fail(err)
	}
	if err := checkpoint(paths, &state, "db_migrated"); err != nil {
		return fail(err)
	}
	if err := checkpoint(paths, &state, "switching"); err != nil {
		return fail(err)
	}
	if err := setPointer(root, pointer); err != nil {
		return fail(err)
	}
	if err := checkpoint(paths, &state, "applied_pending_health"); err != nil {
		return fail(err)
	}
	return Result{ContractVersion: ResultContract, Action: "apply-pending", Status: state.Status, CurrentVersion: state.CurrentVersion, TargetVersion: state.TargetVersion, HealthRequired: true, DataDir: data}, nil
}

// LegacyHandoffPending tells the Wave 1 migration owner that the v1 runner
// still owns the compatibility-only health commit. No incompatible DB
// operation can be scheduled by that owner until this state is resolved.
func LegacyHandoffPending(root string) (bool, error) {
	_, paths, err := resolveRoot(root)
	if err != nil {
		return false, err
	}
	state, exists, err := readState(paths.state)
	if err != nil || !exists {
		return false, err
	}
	current, _ := ParseVersion(state.CurrentVersion)
	target, _ := ParseVersion(state.TargetVersion)
	return (state.Status == "applying" || state.Status == "applied_pending_health") && state.NewPointer == "" && current[0] < 2 && target[0] >= 2, nil
}
