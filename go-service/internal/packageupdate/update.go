package packageupdate

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"archivecenter2/goservice/internal/osfile"
)

const (
	PendingContract              = "ac2.pending-update.v1"
	StateContract                = "ac2.update-state.v1"
	ResultContract               = "ac2.updater-result.v1"
	ManifestName                 = "PACKAGE_FILE_MANIFEST.json"
	ManifestContract             = "ac2.package-file-manifest.v1"
	PackageReleaseStatusName     = "PACKAGE_RELEASE_STATUS.json"
	PackageReleaseStatusContract = "ac2.package-release-status.v1"
)

type extractionLimits struct {
	Files int
	Bytes int64
}

var archiveLimits = extractionLimits{Files: 20000, Bytes: 4 * 1024 * 1024 * 1024}

type Pending struct {
	ContractVersion string   `json:"contract_version"`
	CurrentVersion  string   `json:"current_version"`
	TargetVersion   string   `json:"target_version"`
	AssetPath       string   `json:"asset_path"`
	RequiredFiles   []string `json:"required_files,omitempty"`
	Approved        bool     `json:"approved,omitempty"`
}

type JournalEntry struct {
	Path       string       `json:"path"`
	Existed    bool         `json:"existed"`
	BackupPath string       `json:"backup_path,omitempty"`
	Mode       *fs.FileMode `json:"mode,omitempty"`
}

type State struct {
	ContractVersion string         `json:"contract_version"`
	Status          string         `json:"status"`
	CurrentVersion  string         `json:"current_version,omitempty"`
	TargetVersion   string         `json:"target_version,omitempty"`
	RunnerPath      string         `json:"runner_path,omitempty"`
	BackupDir       string         `json:"backup_dir,omitempty"`
	Journal         []JournalEntry `json:"journal,omitempty"`
	UpdatedAt       string         `json:"updated_at"`
	DB              DBCheckpoint   `json:"db,omitempty"`
	OldPointer      string         `json:"old_pointer,omitempty"`
	NewPointer      string         `json:"new_pointer,omitempty"`
	Adoption        bool           `json:"adoption,omitempty"`
}

type Result struct {
	ContractVersion string       `json:"contract_version"`
	Action          string       `json:"action"`
	Status          string       `json:"status"`
	CurrentVersion  string       `json:"current_version,omitempty"`
	TargetVersion   string       `json:"target_version,omitempty"`
	HealthRequired  bool         `json:"health_required"`
	DataDir         string       `json:"data_dir,omitempty"`
	Message         string       `json:"message,omitempty"`
	DB              DBCheckpoint `json:"-"`
}

type UpdateError struct {
	Code string
	Err  error
}

func (e *UpdateError) Error() string { return e.Code + ": " + e.Err.Error() }
func (e *UpdateError) Unwrap() error { return e.Err }

type packageManifest struct {
	SchemaVersion  string         `json:"schema_version"`
	PackageVersion string         `json:"package_version"`
	Files          []manifestFile `json:"files"`
}

type manifestFile struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

type packageReleaseManifest struct {
	ContractVersion      string `json:"contract_version"`
	TargetVersion        string `json:"target_version"`
	ReleaseReady         bool   `json:"release_ready"`
	AutomaticUpdateApply *bool  `json:"automatic_update_apply,omitempty"`
}

type installFile struct {
	Rel       string
	Src       string
	Mode      fs.FileMode
	Remove    bool
	Integrity *manifestFile
}

type applyHook func(relativePath string, index int) error

type Candidate struct {
	CurrentVersion string
	TargetVersion  string
	AssetPath      string
	RequiredFiles  []string
}

type candidateValidation struct {
	Files          []installFile
	RemovedManaged []string
}

func ApplyPending(root string) (Result, error) { return applyPending(root, "", nil) }

// PreflightCandidate runs the same archive, manifest, installed-package and
// release validation used by ApplyPending without writing update
// state or changing managed package files. The archive may live outside
// .updates because /update/check downloads it into an isolated temporary file.
func PreflightCandidate(root string, candidate Candidate) error {
	root, _, err := resolveRoot(root)
	if err != nil {
		return updateErr("invalid_root", err)
	}
	if strings.TrimSpace(candidate.CurrentVersion) == "" || strings.TrimSpace(candidate.TargetVersion) == "" {
		return updateErr("candidate_invalid", fmt.Errorf("current_version and target_version are required"))
	}
	asset, err := filepath.Abs(strings.TrimSpace(candidate.AssetPath))
	if err != nil {
		return updateErr("asset_path_invalid", err)
	}
	info, err := os.Lstat(asset)
	if err != nil || !info.Mode().IsRegular() {
		if err == nil {
			err = fmt.Errorf("asset is not a regular file")
		}
		return updateErr("asset_path_invalid", err)
	}
	tempRoot, err := os.MkdirTemp("", "ac2-update-preflight-")
	if err != nil {
		return updateErr("preflight_temp_failed", err)
	}
	defer os.RemoveAll(tempRoot)
	extracted, err := extractVerifiedArchive(asset, tempRoot)
	if err != nil {
		return updateErr("archive_rejected", err)
	}
	packageRoot, err := findPackageRoot(extracted)
	if err != nil {
		return updateErr("package_root_invalid", err)
	}
	_, err = validateExtractedCandidate(root, packageRoot, candidate.CurrentVersion, candidate.TargetVersion, candidate.RequiredFiles)
	return err
}

// ValidateInstalledApplyHelper verifies that the updater binary exists at the
// managed package path. Updates are allowed to replace locally changed files.
func ValidateInstalledApplyHelper(root string) error {
	root, _, err := resolveRoot(root)
	if err != nil {
		return err
	}
	manifest, err := readPackageManifest(filepath.Join(root, ManifestName))
	if err != nil {
		return fmt.Errorf("current package manifest: %w", err)
	}
	if strings.TrimSpace(manifest.PackageVersion) == "" {
		return fmt.Errorf("current package manifest has no package_version")
	}
	rel := "bin/ac2-updater"
	if runtime.GOOS == "windows" {
		rel += ".exe"
	}
	var entry *manifestFile
	for i := range manifest.Files {
		candidate := canonicalRelativePath(manifest.Files[i].Path)
		if err := validateManagedPath(candidate); err != nil {
			return fmt.Errorf("manifest path %q: %w", manifest.Files[i].Path, err)
		}
		if strings.EqualFold(candidate, rel) {
			if entry != nil {
				return fmt.Errorf("duplicate apply helper manifest entry %q", rel)
			}
			entry = &manifest.Files[i]
		}
	}
	if entry == nil {
		return fmt.Errorf("apply helper %q is not manifest-managed", rel)
	}
	if err := validateInstallTarget(root, rel); err != nil {
		return fmt.Errorf("apply helper target is unsafe: %w", err)
	}
	path := filepath.Join(root, filepath.FromSlash(rel))
	if !inside(path, root) {
		return fmt.Errorf("apply helper escaped package root")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("stat apply helper: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("apply helper is not a regular file")
	}
	if runtime.GOOS != "windows" {
		if info.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("apply helper is not executable")
		}
	}
	return nil
}

// ApplyPendingFromRunner binds the executable that owns recovery to the
// durable update state. Launchers must invoke a preserved copy under
// .updates/runner so a restart never guesses which updater can read a journal.
func ApplyPendingFromRunner(root, runnerPath string) (Result, error) {
	return applyPending(root, runnerPath, nil)
}

var errLauncherBusy = errors.New("다른 업데이트 준비 또는 복구 작업이 진행 중입니다. 잠시 뒤 다시 시도해 주세요.")

// ErrBackendBusy reports that another process owns an incompatible backend lock.
var ErrBackendBusy = errors.New("실행 중인 Archive Center 2가 있어 지금은 업데이트를 적용할 수 없습니다. 실행 중인 창에서 업데이트를 마치거나 종료한 뒤 다시 시도해 주세요.")

// IsLauncherBusy reports contention from an immediate launcher lock attempt.
func IsLauncherBusy(err error) bool { return errors.Is(err, errLauncherBusy) }

// LockLauncher serializes update mutations for an installation. Keep the
// lock file in place so every launcher locks the same file across restarts.
func LockLauncher(root string) (func(), error) {
	_, unlock, err := LockLauncherForUpdate(root)
	return unlock, err
}

// LockLauncherShared holds the supervisor's side of the installation lock.
func LockLauncherShared(root string) (func(), error) {
	return lockInstallationFile(root, "launcher.lock", true)
}

// LockUpdateApproval serializes pending publication across backend processes.
// Backends hold shared launcher/backend locks while serving update requests.
func LockUpdateApproval(root string) (func(), error) {
	return lockInstallationFile(root, "approval.lock", false)
}

// LockBackendShared pins the installed binaries for the backend's lifetime.
func LockBackendShared(root string) (func(), error) {
	return lockInstallationFile(root, "backend.lock", true)
}

// LockBackendExclusive permits file replacement only after all backends exit.
func LockBackendExclusive(root string) (func(), error) {
	unlock, err := lockInstallationFile(root, "backend.lock", false)
	if IsLauncherBusy(err) {
		return nil, ErrBackendBusy
	}
	return unlock, err
}

func lockInstallationFile(root, name string, shared bool) (func(), error) {
	f, err := openInstallationLock(root, name)
	if err != nil {
		return nil, err
	}
	unlock, err := lockFile(f, shared)
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		unlock()
		f.Close()
	}, nil
}

// LockLauncherForUpdate acquires exclusive ownership. The returned share
// function switches to shared ownership without admitting another updater.
// The caller must release the lock even if the switch fails.
func LockLauncherForUpdate(root string) (share func() error, release func(), err error) {
	f, err := openInstallationLock(root, "launcher.lock")
	if err != nil {
		return nil, nil, err
	}
	endHandoff, err := lockLauncherHandoff(f)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	unlock, err := lockFile(f, false)
	if err != nil {
		endHandoff()
		f.Close()
		return nil, nil, err
	}
	share = func() error {
		unlock()
		unlock, err = lockFile(f, true)
		if err == nil {
			endHandoff()
			endHandoff = nil
		}
		return err
	}
	release = func() {
		if unlock != nil {
			unlock()
		}
		if endHandoff != nil {
			endHandoff()
		}
		f.Close()
	}
	return share, release, nil
}

func openInstallationLock(root, name string) (*os.File, error) {
	_, paths, err := resolveRoot(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(paths.updates, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(paths.updates, name), os.O_CREATE|os.O_RDWR, 0o600)
}

// NeedsMutation checks for staged work or a journal that still needs recovery
// or cleanup. It does not change the package and can run under a shared lock.
func NeedsMutation(root string) (bool, error) {
	_, paths, err := resolveRoot(root)
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(paths.pending); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return false, err
		}
		state, exists, stateErr := readState(paths.state)
		if stateErr == nil && exists && adoptionRecoveryRequired(state) {
			pending, pendingExists, pendingErr := readPending(paths.pending)
			if pendingErr != nil || !validAdoptionRepair(pending, pendingExists, state) {
				return false, ErrAdoptionRolledBack
			}
		}
		return true, nil
	}
	state, exists, err := readState(paths.state)
	if err != nil {
		return false, err
	}
	if exists && (rollbackRequired(state.Status) || state.Status == "applied_pending_health" || state.Status == "committed_cleanup_pending" || hasBackupJournal(state)) {
		return true, nil
	}
	return needsVersionAdoption(filepath.Dir(paths.updates))
}

func hasBackupJournal(state State) bool { return state.BackupDir != "" || len(state.Journal) != 0 }

// PrepareRunner preserves the updater outside the managed file set. A recovery
// transaction keeps the same executable that originally wrote its journal.
func PrepareRunner(root string) (string, error) {
	root, paths, err := resolveRoot(root)
	if err != nil {
		return "", err
	}
	share, unlock, err := LockLauncherForUpdate(root)
	if IsLauncherBusy(err) {
		unlock, err = LockLauncherShared(root)
	}
	if err != nil {
		return "", err
	}
	defer unlock()
	state, exists, err := readState(paths.state)
	if err != nil {
		return "", err
	}
	if share != nil {
		pruneRunners(root, state.RunnerPath)
		if err := share(); err != nil {
			return "", err
		}
	}
	if exists && (rollbackRequired(state.Status) || state.Status == "applied_pending_health") && state.RunnerPath != "" {
		runner := filepath.Join(root, filepath.FromSlash(state.RunnerPath))
		if _, err := resolveRunnerIdentity(root, runner); err != nil {
			return "", err
		}
		return runner, nil
	}
	if err := ValidateInstalledApplyHelper(root); err != nil {
		return "", err
	}
	name := "ac2-updater"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	source := filepath.Join(root, "bin", name)
	info, err := os.Stat(source)
	if err != nil {
		return "", err
	}
	runnerRoot := filepath.Join(paths.updates, "runner")
	if err := os.MkdirAll(runnerRoot, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(runnerRoot, "ac2-")
	if err != nil {
		return "", err
	}
	runner := filepath.Join(dir, name)
	if err := copyFile(source, runner, info.Mode().Perm()); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return runner, nil
}

// PinRunner keeps a live supervisor's executable available for its next
// update even when a second launcher prunes old runner copies.
func PinRunner(root, executable string) (func(), error) {
	root = evalSymlinksOrAbs(root)
	dir := filepath.Dir(evalSymlinksOrAbs(executable))
	if !inside(dir, filepath.Join(root, ".updates", "runner")) {
		return func() {}, nil
	}
	return pinRunnerDirectory(dir)
}

func evalSymlinksOrAbs(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := canonicalPath(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// Preserve recent copies, the journal owner and running executables.
func pruneRunners(root, runnerPath string) {
	dir := filepath.Join(".updates", "runner")
	current, err := os.Executable()
	if err != nil {
		return
	}
	packageRoot, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer packageRoot.Close()
	runners, err := packageRoot.Open(dir)
	if err != nil {
		return
	}
	entries, err := runners.ReadDir(-1)
	runners.Close()
	if err != nil {
		return
	}
	referenced := filepath.Dir(filepath.Join(root, filepath.FromSlash(runnerPath)))
	running := filepath.Dir(current)
	runningInfo, _ := os.Stat(running)
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "ac2-") {
			continue
		}
		relative := filepath.Join(dir, entry.Name())
		path := filepath.Join(root, relative)
		if sameDirectory(path, referenced) || sameDirectory(path, running) {
			continue
		}
		info, err := packageRoot.Lstat(relative)
		if err != nil || !info.IsDir() || (runningInfo != nil && os.SameFile(info, runningInfo)) {
			continue
		}
		if time.Since(info.ModTime()) > 5*time.Minute {
			unpin, err := pinRunnerDirectory(path)
			if err != nil {
				continue
			}
			_ = packageRoot.RemoveAll(relative)
			unpin()
		}
	}
}

func sameDirectory(path, other string) bool {
	rel, err := filepath.Rel(other, path)
	return err == nil && rel == "."
}

// WritePackageManifest records only the build's explicitly selected program
// files. The same managed-path rules used by apply exclude data and runtimes.
func WritePackageManifest(root, packageVersion string, relativePaths []string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	m := packageManifest{SchemaVersion: ManifestContract, PackageVersion: packageVersion}
	for _, path := range relativePaths {
		rel := canonicalRelativePath(path)
		if err := validateManagedPath(rel); err != nil {
			return fmt.Errorf("%q: %w", rel, err)
		}
		file := filepath.Join(root, filepath.FromSlash(rel))
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		hash := sha256.New()
		size, copyErr := io.Copy(hash, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		m.Files = append(m.Files, manifestFile{Path: rel, SHA256: fmt.Sprintf("%x", hash.Sum(nil)), SizeBytes: size})
	}
	if _, err := verifyNewPackage(root, m, nil); err != nil {
		return err
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	return writeJSONAtomic(filepath.Join(root, ManifestName), m)
}

func applyPending(root, runnerPath string, hook applyHook) (Result, error) {
	return applyTransaction(root, runnerPath, "", nil, hook)
}

// ApplyPendingWithDB runs the updater with Wave 1 database lifecycle hooks.
func ApplyPendingWithDB(root, runnerPath, dataDir string, db DBHooks) (Result, error) {
	return applyTransaction(root, runnerPath, dataDir, db, nil)
}

func applyTransaction(root, runnerPath, dataDir string, db DBHooks, hook applyHook, faults ...func(string)) (result Result, resultErr error) {
	root, paths, err := resolveRoot(root)
	if err != nil {
		return Result{}, updateErr("invalid_root", err)
	}
	noPending := Result{ContractVersion: ResultContract, Action: "apply-pending", Status: "no_pending", Message: "no pending update"}
	if _, err := os.Lstat(paths.updates); errors.Is(err, os.ErrNotExist) {
		return noPending, nil
	}
	unlock, err := LockBackendExclusive(root)
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	state, stateExists, err := readState(paths.state)
	if err != nil {
		return Result{}, updateErr("state_invalid", err)
	}
	if stateExists && rollbackRequired(state.Status) && state.Status != "applying" {
		return rollbackWithDB(root, paths, state, true, db, faults...)
	}
	if stateExists && state.Status == "applying" {
		if _, err := rollback(root, paths, state, false); err != nil {
			return Result{}, updateErr("interrupted_recovery_failed", err)
		}
	}
	if stateExists && state.Status == "rolled_back" && hasBackupJournal(state) {
		if err := clearBackupJournal(paths, &state, "rollback_cleanup_failed"); err != nil {
			return Result{}, updateErr("interrupted_recovery_failed", err)
		}
	}
	if stateExists && state.Status == "applied_pending_health" {
		if state.DB.MigrationStarted && db == nil {
			return Result{}, fmt.Errorf("database recovery requires migration hooks")
		}
		if state.Adoption && sameVersion(state.CurrentVersion, state.TargetVersion) {
			return Result{ContractVersion: ResultContract, Action: "apply-pending", Status: state.Status, CurrentVersion: state.CurrentVersion, TargetVersion: state.TargetVersion, HealthRequired: true, DataDir: state.DB.DataDir}, nil
		}
		pending, exists, err := readPending(paths.pending)
		if err != nil || !exists {
			if err == nil {
				err = fmt.Errorf("pending manifest is missing")
			}
			return Result{}, updateErr("pending_health_state_invalid", err)
		}
		if err := validatePending(pending); err != nil ||
			!sameVersion(pending.CurrentVersion, state.CurrentVersion) ||
			!sameVersion(pending.TargetVersion, state.TargetVersion) {
			if err == nil {
				err = fmt.Errorf("pending manifest versions do not match pending-health state")
			}
			return Result{}, updateErr("pending_health_state_invalid", err)
		}
		return Result{ContractVersion: ResultContract, Action: "apply-pending", Status: "applied_pending_health", CurrentVersion: state.CurrentVersion, TargetVersion: state.TargetVersion, HealthRequired: true, DataDir: state.DB.DataDir, Message: "update already applied; health commit required"}, nil
	}
	pending, exists, err := readPending(paths.pending)
	if err != nil {
		return Result{}, updateErr("pending_invalid", err)
	}
	recoverAdoption := stateExists && adoptionRecoveryRequired(state)
	if recoverAdoption {
		if !validAdoptionRepair(pending, exists, state) {
			return Result{}, ErrAdoptionRolledBack
		}
		defer func() {
			if resultErr != nil {
				// A failed repair must never launch the original package
				// against the restored legacy database.
				resultErr = errors.Join(resultErr, ErrAdoptionRolledBack)
			}
		}()
	}
	if stateExists && (state.Status == "committed" || state.Status == "committed_cleanup_pending") {
		// Preserve a surviving pre-2.0 file journal until adoption owns
		// the database migration and the first real health decision.
		if len(legacyAdoptionJournal(state, paths)) > 0 && (!exists || sameVersion(pending.TargetVersion, state.TargetVersion)) {
			needed, err := needsVersionAdoption(root)
			if err != nil {
				return Result{}, err
			}
			if needed {
				return noPending, nil
			}
		}
		if exists {
			if err := validatePending(pending); err != nil {
				return Result{}, updateErr("pending_invalid", err)
			}
			if sameVersion(pending.TargetVersion, state.TargetVersion) {
				if _, err := Commit(root); err != nil {
					return Result{}, err
				}
				return Result{ContractVersion: ResultContract, Action: "apply-pending", Status: "no_pending", CurrentVersion: state.CurrentVersion, TargetVersion: state.TargetVersion, Message: "committed update cleanup complete"}, nil
			}
			if !sameVersion(pending.CurrentVersion, state.CurrentVersion) {
				return Result{}, updateErr("pending_invalid", fmt.Errorf("pending current version does not match committed state"))
			}
			if hasBackupJournal(state) || state.Status == "committed_cleanup_pending" {
				if _, err := Commit(root); err != nil {
					return Result{}, err
				}
			}
		} else {
			if _, err := Commit(root); err != nil {
				return Result{}, err
			}
			return Result{ContractVersion: ResultContract, Action: "apply-pending", Status: "no_pending", CurrentVersion: state.CurrentVersion, TargetVersion: state.TargetVersion, Message: "committed update cleanup complete"}, nil
		}
	}
	if !exists {
		return noPending, nil
	}
	if err := validatePending(pending); err != nil {
		return Result{}, updateErr("pending_invalid", err)
	}
	boundRunnerPath, err := resolveRunnerIdentity(root, runnerPath)
	if err != nil {
		return Result{}, updateErr("runner_identity_invalid", err)
	}
	asset, err := resolveAsset(root, paths.updates, pending.AssetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !recoverAdoption {
			return preApplyFailed(paths, pending, "asset_path_invalid", err)
		}
		return Result{}, updateErr("asset_path_invalid", err)
	}
	extracted, err := extractVerifiedArchive(asset, paths.extracted)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !recoverAdoption {
			return preApplyFailed(paths, pending, "archive_rejected", err)
		}
		return Result{}, updateErr("archive_rejected", err)
	}
	defer os.RemoveAll(extracted)
	packageRoot, err := findPackageRoot(extracted)
	if err != nil {
		return Result{}, updateErr("package_root_invalid", err)
	}
	validation, err := validateExtractedCandidate(
		root,
		packageRoot,
		pending.CurrentVersion,
		pending.TargetVersion,
		pending.RequiredFiles,
	)
	if err != nil {
		return Result{}, err
	}
	files := validation.Files
	removedManaged := validation.RemovedManaged
	files = append(files, installFile{Rel: ManifestName, Src: filepath.Join(packageRoot, ManifestName), Mode: 0o644})
	for _, rel := range removedManaged {
		if err := validateInstallTarget(root, rel); err != nil {
			return Result{}, updateErr("managed_target_unsafe", fmt.Errorf("%s: %w", rel, err))
		}
		files = append(files, installFile{Rel: rel, Remove: true})
	}

	oldPointer, err := readPointer(root)
	if err != nil {
		return Result{}, err
	}
	legacyDB := state.DB
	if recoverAdoption && db == nil {
		return Result{}, fmt.Errorf("database recovery requires migration hooks")
	}
	state = State{
		ContractVersion: StateContract,
		Adoption:        recoverAdoption,
		Status:          "prepared",
		OldPointer:      oldPointer,
		NewPointer:      filepath.ToSlash(filepath.Join("versions", safeSegment(pending.TargetVersion))),
		CurrentVersion:  pending.CurrentVersion,
		TargetVersion:   pending.TargetVersion,
		RunnerPath:      boundRunnerPath,
		BackupDir:       filepath.ToSlash(filepath.Join("backups", safeSegment(pending.TargetVersion)+"-"+time.Now().UTC().Format("20060102T150405.000000000Z"))),
		UpdatedAt:       now(),
	}
	if dataDir != "" {
		dataDir, err = filepath.Abs(dataDir)
		if err != nil {
			return Result{}, err
		}
		if resolved, resolveErr := canonicalPath(dataDir); resolveErr == nil {
			dataDir = resolved
		}
	}
	state.DB = DBCheckpoint{DataDir: dataDir, OldVersion: pending.CurrentVersion, NewVersion: pending.TargetVersion, BackupID: filepath.Base(state.BackupDir)}
	if recoverAdoption {
		// The installed manifest is already 2.x, but the restored database
		// still needs the legacy migration. Carry the previous failure until
		// a replacement package passes its health check.
		state.DB.OldVersion = legacyDB.OldVersion
		state.DB.MigrationFailed = legacyDB.MigrationFailed
	}
	backupAbs := filepath.Join(paths.updates, filepath.FromSlash(state.BackupDir))
	if err := os.MkdirAll(backupAbs, 0o700); err != nil {
		return Result{}, updateErr("backup_failed", err)
	}
	for _, file := range files {
		target := filepath.Join(root, filepath.FromSlash(file.Rel))
		entry := JournalEntry{Path: file.Rel}
		info, statErr := os.Lstat(target)
		if statErr == nil {
			if !info.Mode().IsRegular() {
				os.RemoveAll(backupAbs)
				return Result{}, updateErr("target_not_regular", fmt.Errorf("%s", file.Rel))
			}
			entry.Existed = true
			mode := info.Mode().Perm()
			entry.Mode = &mode
			entry.BackupPath = filepath.ToSlash(filepath.Join(state.BackupDir, file.Rel))
			if err := copyFile(target, filepath.Join(paths.updates, filepath.FromSlash(entry.BackupPath)), info.Mode().Perm()); err != nil {
				os.RemoveAll(backupAbs)
				return Result{}, updateErr("backup_failed", fmt.Errorf("%s: %w", file.Rel, err))
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			os.RemoveAll(backupAbs)
			return Result{}, updateErr("backup_failed", statErr)
		}
		state.Journal = append(state.Journal, entry)
	}
	if err := syncTreeDirs(backupAbs); err != nil {
		return Result{}, updateErr("backup_failed", err)
	}
	if err := checkpoint(paths, &state, "prepared", faults...); err != nil {
		return Result{}, updateErr("journal_write_failed", err)
	}

	fail := func(cause error) (Result, error) {
		_, restoreErr := rollbackWithDB(root, paths, state, true, db, faults...)
		return Result{}, updateErr("apply_failed", errors.Join(cause, restoreErr))
	}
	hitFault(faults, "before:version_stage")
	if err := stageVersion(root, state.NewPointer, files); err != nil {
		return fail(err)
	}
	hitFault(faults, "after:version_stage")
	if db != nil {
		generation, backup, err := db.Backup(dbHookCheckpoint(root, paths, state))
		if err != nil {
			return fail(err)
		}
		state.DB.Generation, state.DB.HasBackup = generation, backup
		if err := syncTreeDirs(backupAbs); err != nil {
			return fail(err)
		}
	}
	if err := checkpoint(paths, &state, "db_backup_ready", faults...); err != nil {
		return fail(err)
	}
	if db != nil {
		state.DB.MigrationStarted = true
	}
	if err := checkpoint(paths, &state, "migrating", faults...); err != nil {
		return fail(err)
	}
	if db != nil {
		if err := db.Migrate(dbHookCheckpoint(root, paths, state)); err != nil {
			state.DB.MigrationFailed = state.DB.HasBackup && state.DB.MigrationStarted
			return fail(err)
		}
	}
	if err := checkpoint(paths, &state, "db_migrated", faults...); err != nil {
		return fail(err)
	}
	if err := checkpoint(paths, &state, "switching", faults...); err != nil {
		return fail(err)
	}

	for i, file := range files {
		if hook != nil {
			if err := hook(file.Rel, i); err != nil {
				_, rollbackErr := rollbackWithDB(root, paths, state, true, db, faults...)
				if rollbackErr != nil {
					return Result{}, updateErr("apply_and_rollback_failed", fmt.Errorf("apply: %v; rollback: %w", err, rollbackErr))
				}
				return Result{}, updateErr("apply_failed", err)
			}
		}
		hitFault(faults, "before:replace:"+file.Rel)
		var applyErr error
		target := filepath.Join(root, filepath.FromSlash(file.Rel))
		if file.Remove {
			applyErr = removeManagedFile(target)
		} else {
			applyErr = replaceFile(file.Src, target, file.Mode, file.Integrity)
		}
		if applyErr != nil {
			_, rollbackErr := rollbackWithDB(root, paths, state, true, db, faults...)
			if rollbackErr != nil {
				return Result{}, updateErr("apply_and_rollback_failed", fmt.Errorf("apply: %v; rollback: %w", applyErr, rollbackErr))
			}
			return Result{}, updateErr("apply_failed", fmt.Errorf("%s: %w", file.Rel, applyErr))
		}
		hitFault(faults, "after:replace:"+file.Rel)
	}
	hitFault(faults, "before:pointer")
	if err := setPointer(root, state.NewPointer); err != nil {
		return fail(err)
	}
	hitFault(faults, "after:pointer")
	if err := checkpoint(paths, &state, "applied_pending_health", faults...); err != nil {
		_, rollbackErr := rollbackWithDB(root, paths, state, true, db, faults...)
		if rollbackErr != nil {
			return Result{}, updateErr("apply_and_rollback_failed", fmt.Errorf("state: %v; rollback: %w", err, rollbackErr))
		}
		return Result{}, updateErr("state_write_failed", err)
	}
	return Result{ContractVersion: ResultContract, Action: "apply-pending", Status: state.Status, CurrentVersion: pending.CurrentVersion, TargetVersion: pending.TargetVersion, HealthRequired: true, DataDir: state.DB.DataDir, Message: "update applied; health commit required"}, nil
}

func preApplyFailed(paths rootPaths, pending Pending, code string, cause error) (Result, error) {
	state := State{ContractVersion: StateContract, Status: "pre_apply_failed", CurrentVersion: pending.CurrentVersion, TargetVersion: pending.TargetVersion, UpdatedAt: now()}
	if err := writeJSONAtomic(paths.state, state); err != nil {
		return Result{}, updateErr(code, errors.Join(cause, err))
	}
	if err := removeManagedFile(paths.pending); err != nil {
		return Result{}, updateErr(code, errors.Join(cause, err))
	}
	var prior *UpdateError
	if errors.As(cause, &prior) {
		return Result{}, cause
	}
	return Result{}, updateErr(code, cause)
}

func Commit(root string) (Result, error) { return commit(root) }

func commit(root string, faults ...func(string)) (Result, error) {
	root, paths, err := resolveRoot(root)
	if err != nil {
		return Result{}, updateErr("invalid_root", err)
	}
	state, exists, err := readState(paths.state)
	if err != nil {
		return Result{}, updateErr("state_invalid", err)
	}
	if !exists || (state.Status != "applied_pending_health" && state.Status != "committed" && state.Status != "committed_cleanup_pending") {
		return Result{}, updateErr("commit_not_ready", fmt.Errorf("state is not applied_pending_health"))
	}
	if state.Status == "applied_pending_health" {
		state.CurrentVersion = state.TargetVersion
		state.DB.MigrationFailed = false
		// Commit durability must precede cleanup. If the process stops after this
		// write, a repeated commit only finishes cleanup and never reapplies.
		if err := checkpoint(paths, &state, "committed_cleanup_pending", faults...); err != nil {
			return Result{}, updateErr("state_write_failed", err)
		}
	}
	pending, pendingExists, pendingErr := readPending(paths.pending)
	if pendingErr != nil {
		return Result{}, updateErr("commit_cleanup_failed", pendingErr)
	}
	if pendingExists && strings.EqualFold(strings.TrimSpace(pending.TargetVersion), strings.TrimSpace(state.TargetVersion)) {
		if err := removeConsumedZIP(root, paths.updates, pending.AssetPath); err != nil {
			return Result{}, updateErr("commit_cleanup_failed", err)
		}
		if err := os.Remove(paths.pending); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Result{}, updateErr("commit_cleanup_failed", err)
		}
		if err := syncDir(paths.updates); err != nil {
			return Result{}, updateErr("commit_cleanup_failed", err)
		}
	}
	if err := clearBackupJournal(paths, &state, "commit_cleanup_failed"); err != nil {
		return Result{}, err
	}
	if err := checkpoint(paths, &state, "committed", faults...); err != nil {
		return Result{}, err
	}
	pruneRunners(root, state.RunnerPath)
	return Result{ContractVersion: ResultContract, Action: "commit", Status: "committed", CurrentVersion: state.CurrentVersion, TargetVersion: state.TargetVersion, Message: "update committed"}, nil
}

func clearBackupJournal(paths rootPaths, state *State, cleanupErrorCode string) error {
	backupRoot := filepath.Join(paths.updates, "backups")
	dirs := map[string]bool{}
	if state.BackupDir != "" {
		dirs[filepath.Join(paths.updates, filepath.FromSlash(state.BackupDir))] = true
	}
	for _, entry := range state.Journal {
		if !entry.Existed {
			continue
		}
		backup := filepath.Join(paths.updates, filepath.FromSlash(entry.BackupPath))
		dir := backup
		for range strings.Split(filepath.ToSlash(entry.Path), "/") {
			dir = filepath.Dir(dir)
		}
		if filepath.Join(dir, filepath.FromSlash(entry.Path)) != backup {
			return updateErr(cleanupErrorCode, fmt.Errorf("invalid journal backup path"))
		}
		dirs[dir] = true
	}
	for dir := range dirs {
		rel, err := filepath.Rel(backupRoot, dir)
		if err != nil || rel == "." || !inside(dir, backupRoot) {
			return updateErr(cleanupErrorCode, fmt.Errorf("backup directory escapes backups"))
		}
	}
	if len(dirs) > 0 {
		info, err := os.Lstat(backupRoot)
		if err == nil {
			if !info.IsDir() {
				return updateErr(cleanupErrorCode, fmt.Errorf("backup root is not a directory"))
			}
			root, err := os.OpenRoot(backupRoot)
			if err != nil {
				return updateErr(cleanupErrorCode, err)
			}
			defer root.Close()
			for dir := range dirs {
				rel, _ := filepath.Rel(backupRoot, dir)
				if err := root.RemoveAll(rel); err != nil {
					return updateErr(cleanupErrorCode, err)
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return updateErr(cleanupErrorCode, err)
		}
	}
	state.BackupDir = ""
	state.Journal = nil
	state.UpdatedAt = now()
	if err := writeJSONAtomic(paths.state, state); err != nil {
		return updateErr("state_write_failed", err)
	}
	return nil
}

func removeConsumedZIP(root, updates, asset string) error {
	if !strings.EqualFold(filepath.Ext(asset), ".zip") {
		return nil
	}
	if !filepath.IsAbs(asset) {
		asset = filepath.Join(root, filepath.FromSlash(asset))
	}
	if !inside(asset, updates) {
		return nil
	}
	rel, err := filepath.Rel(root, asset)
	if err != nil {
		return err
	}
	packageRoot, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer packageRoot.Close()
	info, err := packageRoot.Lstat(rel)
	if err == nil && info.Mode().IsRegular() {
		err = packageRoot.Remove(rel)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func Rollback(root string) (Result, error) { return RollbackWithDB(root, nil) }

func RollbackWithDB(root string, db DBHooks) (Result, error) {
	root, paths, err := resolveRoot(root)
	if err != nil {
		return Result{}, updateErr("invalid_root", err)
	}
	nothing := Result{ContractVersion: ResultContract, Action: "rollback", Status: "nothing_to_rollback", Message: "no active update journal"}
	if _, err := os.Lstat(paths.updates); errors.Is(err, os.ErrNotExist) {
		return nothing, nil
	}
	unlock, err := LockBackendExclusive(root)
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	state, exists, err := readState(paths.state)
	if err != nil {
		return Result{}, updateErr("state_invalid", err)
	}
	if !exists || (!rollbackRequired(state.Status) && state.Status != "applied_pending_health") {
		return nothing, nil
	}
	return rollbackWithDB(root, paths, state, true, db)
}

func Status(root string) (Result, error) {
	_, paths, err := resolveRoot(root)
	if err != nil {
		return Result{}, updateErr("invalid_root", err)
	}
	state, exists, err := readState(paths.state)
	if err != nil {
		return Result{}, updateErr("state_invalid", err)
	}
	if !exists {
		return Result{ContractVersion: ResultContract, Action: "status", Status: "no_state", Message: "no update state"}, nil
	}
	if state.Status == "committed" {
		pending, pendingExists, _ := readPending(paths.pending)
		if hasBackupJournal(state) || (pendingExists && sameVersion(pending.TargetVersion, state.TargetVersion)) {
			state.Status = "committed_cleanup_pending"
		}
	}
	result := Result{ContractVersion: ResultContract, Action: "status", Status: state.Status, CurrentVersion: state.CurrentVersion, TargetVersion: state.TargetVersion, HealthRequired: state.Status == "applied_pending_health", DataDir: state.DB.DataDir}
	result.DB = state.DB
	if adoptionRecoveryRequired(state) {
		result.Message = ErrAdoptionRolledBack.Error()
	}
	return result, nil
}

type rootPaths struct{ updates, pending, state, extracted string }

func resolveRoot(root string) (string, rootPaths, error) {
	if strings.TrimSpace(root) == "" {
		return "", rootPaths{}, fmt.Errorf("root is required")
	}
	abs, err := ResolveInstallRoot(root)
	if err != nil {
		return "", rootPaths{}, err
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", rootPaths{}, fmt.Errorf("package root is not a directory")
	}
	u := filepath.Join(abs, ".updates")
	return abs, rootPaths{updates: u, pending: filepath.Join(u, "pending-update.json"), state: filepath.Join(u, "update-state.json"), extracted: filepath.Join(u, "extracted")}, nil
}

func resolveRunnerIdentity(root, runnerPath string) (string, error) {
	if strings.TrimSpace(runnerPath) == "" {
		// Direct library callers may omit a runner. The production CLI always
		// supplies one; this exception keeps transaction tests and embedders
		// independent from process executable layout.
		return "", nil
	}
	root = evalSymlinksOrAbs(root)
	abs := evalSymlinksOrAbs(runnerPath)
	runnerRoot := filepath.Join(root, ".updates", "runner")
	if !inside(abs, runnerRoot) {
		return "", fmt.Errorf("runner must be preserved under .updates/runner")
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("runner is not a regular file")
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

func readPending(path string) (Pending, bool, error) {
	var p Pending
	ok, err := readJSON(path, &p)
	return p, ok, err
}

func readState(path string) (State, bool, error) {
	var s State
	ok, err := readJSON(path, &s)
	if !ok || err != nil {
		var previous State
		previousOK, previousErr := readJSON(path+".previous", &previous)
		if previousOK && previousErr == nil {
			s, ok, err = previous, true, nil
		}
	}
	if err == nil && ok && s.ContractVersion != StateContract {
		return s, ok, fmt.Errorf("unsupported state contract %q", s.ContractVersion)
	}
	if err == nil && ok {
		if err := validateState(s, filepath.Dir(path)); err != nil {
			return s, ok, err
		}
	}
	return s, ok, err
}

func validateState(s State, updatesRoot string) error {
	allowed := map[string]bool{"applying": true, "applied_pending_health": true, "committed": true, "rolled_back": true}
	if (s.OldPointer != "" && !validPointer(s.OldPointer)) || (s.NewPointer != "" && !validPointer(s.NewPointer)) {
		return fmt.Errorf("invalid journal version pointer")
	}
	if !allowed[s.Status] && !rollbackRequired(s.Status) && s.Status != "pre_apply_failed" && s.Status != "committed_cleanup_pending" {
		return fmt.Errorf("unsupported state status %q", s.Status)
	}
	if s.RunnerPath != "" {
		clean := filepath.Clean(filepath.FromSlash(s.RunnerPath))
		runnerRoot := filepath.Join(updatesRoot, "runner")
		if filepath.IsAbs(clean) || !inside(filepath.Join(filepath.Dir(updatesRoot), clean), runnerRoot) {
			return fmt.Errorf("runner_path escapes .updates/runner")
		}
	}
	if s.BackupDir != "" {
		clean := filepath.Clean(filepath.FromSlash(s.BackupDir))
		backupRoot := filepath.Join(updatesRoot, "backups")
		if filepath.IsAbs(clean) || !inside(filepath.Join(updatesRoot, clean), backupRoot) {
			return fmt.Errorf("backup_dir escapes backups")
		}
	}
	seen := map[string]bool{}
	for _, e := range s.Journal {
		if err := validateManagedPath(e.Path); err != nil {
			return fmt.Errorf("journal path: %w", err)
		}
		key := strings.ToLower(filepath.ToSlash(e.Path))
		if seen[key] {
			return fmt.Errorf("duplicate journal path %q", e.Path)
		}
		seen[key] = true
		if e.Existed {
			if e.BackupPath == "" || !inside(filepath.Join(updatesRoot, filepath.FromSlash(e.BackupPath)), filepath.Join(updatesRoot, "backups")) {
				return fmt.Errorf("journal backup path escapes backups")
			}
		} else if e.BackupPath != "" {
			return fmt.Errorf("new journal entry has backup path")
		}
	}
	return nil
}

func readJSON(path string, dst any) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 4*1024*1024))
	if err := dec.Decode(dst); err != nil {
		return true, err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return true, fmt.Errorf("trailing JSON data")
	}
	return true, nil
}

func validatePending(p Pending) error {
	if p.ContractVersion != PendingContract {
		return fmt.Errorf("unsupported contract %q", p.ContractVersion)
	}
	if strings.TrimSpace(p.CurrentVersion) == "" || strings.TrimSpace(p.TargetVersion) == "" {
		return fmt.Errorf("current_version and target_version are required")
	}
	if strings.TrimSpace(p.AssetPath) == "" {
		return fmt.Errorf("asset_path is required")
	}
	for _, rel := range p.RequiredFiles {
		if err := validateManagedPath(rel); err != nil {
			return fmt.Errorf("required file %q: %w", rel, err)
		}
	}
	return nil
}

func resolveAsset(root, updatesDir, value string) (string, error) {
	p := filepath.FromSlash(value)
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	asset := evalSymlinksOrAbs(abs)
	updatesDir = evalSymlinksOrAbs(updatesDir)
	if !inside(asset, updatesDir) {
		return "", fmt.Errorf("asset must be under .updates")
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("asset is not a regular file")
	}
	return asset, nil
}

func extractVerifiedArchive(asset, extractedRoot string) (string, error) {
	if err := os.MkdirAll(extractedRoot, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(extractedRoot, "apply-")
	if err != nil {
		return "", err
	}
	if err := ExtractSafeZIP(asset, dir, false); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// ExtractSafeZIP extracts into an existing caller-owned staging directory.
// stripTop omits the leading release directory (MariaDB layout).
// On error the caller discards its staging directory.
func ExtractSafeZIP(asset, dest string, stripTop bool) error {
	zr, err := zip.OpenReader(asset)
	if err != nil {
		return err
	}
	defer zr.Close()
	if len(zr.File) > archiveLimits.Files {
		return fmt.Errorf("zip contains too many entries")
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	seen := map[string]bool{}
	var total int64
	for _, zf := range zr.File {
		rel, err := validateZipName(zf.Name)
		if err != nil {
			return err
		}
		if !zf.FileInfo().IsDir() && !zf.Mode().IsRegular() {
			return fmt.Errorf("non-regular zip entry %q", rel)
		}
		if zf.UncompressedSize64 > uint64(archiveLimits.Bytes) || total > archiveLimits.Bytes-int64(zf.UncompressedSize64) {
			return fmt.Errorf("zip extracted size exceeds limit")
		}
		if stripTop {
			_, rel, _ = strings.Cut(rel, "/")
			if rel == "" {
				continue
			}
		}
		key := strings.ToLower(rel)
		if seen[key] {
			return fmt.Errorf("duplicate zip path %q", rel)
		}
		seen[key] = true
		if zf.FileInfo().IsDir() {
			if err := root.MkdirAll(rel, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			return err
		}
		r, err := zf.Open()
		if err != nil {
			return err
		}
		out, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, zf.Mode().Perm())
		if err != nil {
			r.Close()
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(r, int64(zf.UncompressedSize64)))
		var extra [1]byte
		extraN, extraErr := io.ReadFull(r, extra[:])
		closeErr := errors.Join(out.Close(), r.Close())
		if copyErr != nil || closeErr != nil || extraN != 0 || extraErr != io.EOF || n != int64(zf.UncompressedSize64) || n > archiveLimits.Bytes-total {
			return fmt.Errorf("extract %q failed or size changed: %v", rel, errors.Join(copyErr, closeErr))
		}
		total += n
	}
	return nil
}

func validateZipName(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("invalid empty or NUL zip path")
	}
	name = strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, "//") || hasDrivePrefix(name) || filepath.VolumeName(name) != "" {
		return "", fmt.Errorf("absolute zip path %q", name)
	}
	parts := strings.Split(name, "/")
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return "", fmt.Errorf("traversal zip path %q", name)
		}
		clean = append(clean, part)
	}
	if len(clean) == 0 {
		return "", fmt.Errorf("invalid zip path %q", name)
	}
	return strings.Join(clean, "/"), nil
}

func findPackageRoot(extracted string) (string, error) {
	var roots []string
	err := filepath.WalkDir(extracted, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && d.Name() == ManifestName {
			roots = append(roots, filepath.Dir(path))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(roots) != 1 {
		return "", fmt.Errorf("expected exactly one package manifest, found %d", len(roots))
	}
	return roots[0], nil
}

func readPackageManifest(path string) (packageManifest, error) {
	var m packageManifest
	f, err := os.Open(path)
	if err != nil {
		return m, err
	}
	defer f.Close()
	reader := bufio.NewReader(io.LimitReader(f, 16*1024*1024))
	prefix, _ := reader.Peek(3)
	if bytes.Equal(prefix, []byte{0xef, 0xbb, 0xbf}) {
		if _, err := reader.Discard(3); err != nil {
			return m, err
		}
	}
	if err := json.NewDecoder(reader).Decode(&m); err != nil {
		return m, err
	}
	if m.SchemaVersion != ManifestContract {
		return m, fmt.Errorf("unsupported schema %q", m.SchemaVersion)
	}
	if len(m.Files) == 0 {
		return m, fmt.Errorf("manifest has no managed files")
	}
	return m, nil
}

func verifyNewPackage(root string, m packageManifest, required []string) ([]installFile, error) {
	seen := map[string]bool{}
	files := make([]installFile, 0, len(m.Files))
	for _, mf := range m.Files {
		rel := canonicalRelativePath(mf.Path)
		if err := validateManagedPath(rel); err != nil {
			return nil, fmt.Errorf("%q: %w", rel, err)
		}
		key := strings.ToLower(rel)
		if seen[key] {
			return nil, fmt.Errorf("duplicate manifest path %q", rel)
		}
		seen[key] = true
		path := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not regular", rel)
		}
		if err := verifyFileIntegrity(path, mf); err != nil {
			return nil, err
		}
		files = append(files, installFile{Rel: rel, Src: path, Mode: managedInstallMode(rel, info.Mode().Perm(), runtime.GOOS), Integrity: &mf})
	}
	for _, req := range required {
		if !seen[strings.ToLower(canonicalRelativePath(req))] {
			return nil, fmt.Errorf("required file %q is not manifest-managed", req)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
	return files, nil
}

func verifyFileIntegrity(path string, expected manifestFile) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%s: %w", expected.Path, err)
	}
	defer f.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, f)
	if err != nil {
		return fmt.Errorf("%s: %w", expected.Path, err)
	}
	if size != expected.SizeBytes {
		return fmt.Errorf("%s size_bytes mismatch: got %d, want %d", expected.Path, size, expected.SizeBytes)
	}
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	if !strings.EqualFold(digest, expected.SHA256) {
		return fmt.Errorf("%s sha256 mismatch: got %s, want %s", expected.Path, digest, expected.SHA256)
	}
	return nil
}

func verifyCurrentPackage(root string) (map[string]manifestFile, string, error) {
	m, err := readPackageManifest(filepath.Join(root, ManifestName))
	if err != nil {
		return nil, "", fmt.Errorf("current package manifest: %w", err)
	}
	seen := make(map[string]manifestFile, len(m.Files))
	for _, mf := range m.Files {
		rel := canonicalRelativePath(mf.Path)
		if err := validateManagedPath(rel); err != nil {
			return nil, "", err
		}
		key := strings.ToLower(rel)
		if _, exists := seen[key]; exists {
			return nil, "", fmt.Errorf("duplicate current manifest path %q", rel)
		}
		mf.Path = rel
		seen[key] = mf
		if err := validateInstallTarget(root, rel); err != nil {
			return nil, "", fmt.Errorf("%s: %w", rel, err)
		}
		path := filepath.Join(root, filepath.FromSlash(rel))
		info, statErr := os.Lstat(path)
		if statErr == nil && !info.Mode().IsRegular() {
			return nil, "", fmt.Errorf("%s is not a regular file", rel)
		}
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return nil, "", fmt.Errorf("%s: %w", rel, statErr)
		}
	}
	return seen, m.PackageVersion, nil
}

func validateInstallTarget(root, rel string) error {
	parts := strings.Split(canonicalRelativePath(rel), "/")
	current := root
	for _, part := range parts[:len(parts)-1] {
		current = filepath.Join(current, filepath.FromSlash(part))
		info, statErr := os.Lstat(current)
		if errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		if statErr != nil {
			return statErr
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("target ancestor is not a regular directory")
		}
	}
	return nil
}

func validateExtractedCandidate(
	root string,
	packageRoot string,
	currentVersion string,
	targetVersion string,
	requiredFiles []string,
) (candidateValidation, error) {
	newManifest, err := readPackageManifest(filepath.Join(packageRoot, ManifestName))
	if err != nil {
		return candidateValidation{}, updateErr("package_manifest_invalid", err)
	}
	if !sameVersion(newManifest.PackageVersion, targetVersion) {
		return candidateValidation{}, updateErr("package_manifest_invalid", fmt.Errorf("candidate package_version %q does not match target %q", newManifest.PackageVersion, targetVersion))
	}
	files, err := verifyNewPackage(packageRoot, newManifest, requiredFiles)
	if err != nil {
		return candidateValidation{}, updateErr("package_verification_failed", err)
	}
	currentManaged, currentPackageVersion, err := verifyCurrentPackage(root)
	if err != nil {
		return candidateValidation{}, updateErr("managed_target_modified", err)
	}
	if !sameVersion(currentPackageVersion, currentVersion) {
		return candidateValidation{}, updateErr("managed_target_modified", fmt.Errorf("installed package_version %q does not match current %q", currentPackageVersion, currentVersion))
	}
	if comparePackageVersions(targetVersion, currentVersion) <= 0 {
		return candidateValidation{}, updateErr("target_version_not_newer", fmt.Errorf("target version %q is not newer than current %q", targetVersion, currentVersion))
	}
	newManaged := make(map[string]manifestFile, len(newManifest.Files))
	for _, file := range newManifest.Files {
		rel := canonicalRelativePath(file.Path)
		file.Path = rel
		newManaged[strings.ToLower(rel)] = file
	}
	if err := validatePackageReleaseReadiness(packageRoot, targetVersion, newManaged); err != nil {
		return candidateValidation{}, updateErr("package_release_unverified", err)
	}
	removedManaged := managedFileRemovals(currentManaged, newManaged)
	for _, file := range files {
		if err := validateInstallTarget(root, file.Rel); err != nil {
			return candidateValidation{}, updateErr("managed_target_unsafe", fmt.Errorf("%s: %w", file.Rel, err))
		}
	}
	return candidateValidation{Files: files, RemovedManaged: removedManaged}, nil
}

func managedFileRemovals(current, next map[string]manifestFile) []string {
	removed := make([]string, 0)
	for key, file := range current {
		if _, present := next[key]; !present {
			removed = append(removed, canonicalRelativePath(file.Path))
		}
	}
	sort.Strings(removed)
	return removed
}

func validatePackageReleaseReadiness(packageRoot, targetVersion string, managed map[string]manifestFile) error {
	if _, ok := managed[strings.ToLower(PackageReleaseStatusName)]; !ok {
		return fmt.Errorf("candidate does not manage %s", PackageReleaseStatusName)
	}
	var release packageReleaseManifest
	ok, err := readJSON(filepath.Join(packageRoot, PackageReleaseStatusName), &release)
	if err != nil {
		return fmt.Errorf("read %s: %w", PackageReleaseStatusName, err)
	}
	if !ok || !release.ReleaseReady {
		return fmt.Errorf("%s does not certify release_ready=true", PackageReleaseStatusName)
	}
	if release.ContractVersion != PackageReleaseStatusContract || !sameVersion(release.TargetVersion, targetVersion) {
		return fmt.Errorf("%s does not certify target version %q", PackageReleaseStatusName, targetVersion)
	}
	if release.AutomaticUpdateApply != nil && !*release.AutomaticUpdateApply {
		return fmt.Errorf("%s disables automatic_update_apply", PackageReleaseStatusName)
	}
	return nil
}

func sameVersion(left, right string) bool { return SameVersion(left, right) }

func comparePackageVersions(left, right string) int { return CompareVersions(left, right) }

func managedInstallMode(rel string, archived fs.FileMode, goos string) fs.FileMode {
	if strings.EqualFold(strings.TrimSpace(goos), "windows") {
		return archived.Perm()
	}
	rel = strings.ToLower(canonicalRelativePath(rel))
	if strings.HasPrefix(rel, "bin/") || strings.HasSuffix(rel, ".sh") || strings.HasSuffix(rel, ".command") {
		return 0o755
	}
	if archived.Perm() == 0 {
		return 0o644
	}
	return archived.Perm()
}

func validateManagedPath(rel string) error {
	if rel == "" || strings.ContainsRune(rel, '\x00') {
		return fmt.Errorf("empty or NUL path")
	}
	rel = strings.ReplaceAll(rel, "\\", "/")
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "//") || hasDrivePrefix(rel) || filepath.VolumeName(rel) != "" {
		return fmt.Errorf("absolute path")
	}
	parts := strings.Split(rel, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return fmt.Errorf("unclean path")
		}
	}
	first := strings.ToLower(parts[0])
	protected := map[string]bool{".runtime": true, ".updates": true, "versions": true, "current": true, "data": true, "cache": true, "caches": true, "database": true, "databases": true, "db": true, "vector": true, "vectors": true, "chromadb": true, "mariadb": true, "secrets": true}
	if protected[first] || (first == "bin" && len(parts) > 1 && strings.EqualFold(parts[1], "runtime")) {
		return fmt.Errorf("protected path")
	}
	base := strings.ToLower(parts[len(parts)-1])
	managedEnvironmentTemplate := len(parts) == 1 && (base == ".env.full.example" || base == ".env.source.example")
	if !managedEnvironmentTemplate && (base == ".env" || strings.HasPrefix(base, ".env.")) {
		return fmt.Errorf("protected environment file")
	}
	for _, s := range []string{".db", ".sqlite", ".sqlite3", ".pem", ".key"} {
		if strings.HasSuffix(base, s) {
			return fmt.Errorf("protected data or secret file")
		}
	}
	return nil
}

func canonicalRelativePath(v string) string {
	return strings.ReplaceAll(strings.TrimSpace(v), "\\", "/")
}

func rollback(root string, paths rootPaths, state State, clearPending bool) (Result, error) {
	return rollbackWithDB(root, paths, state, clearPending, nil)
}

func rollbackWithDB(root string, paths rootPaths, state State, clearPending bool, db DBHooks, faults ...func(string)) (Result, error) {
	if state.Status != "rolling_back" && state.Status != "db_restored" && state.Status != "pointer_restored" {
		if err := checkpoint(paths, &state, "rolling_back", faults...); err != nil {
			return Result{}, err
		}
	}
	if state.Status == "rolling_back" {
		if state.DB.MigrationStarted {
			if db == nil {
				return Result{}, fmt.Errorf("database recovery requires migration hooks")
			}
			hitFault(faults, "before:db_restore")
			if err := db.Restore(dbHookCheckpoint(root, paths, state)); err != nil {
				return Result{}, err
			}
			hitFault(faults, "after:db_restore")
		}
		if err := checkpoint(paths, &state, "db_restored", faults...); err != nil {
			return Result{}, err
		}
	}
	if state.Status == "db_restored" {
		for i := len(state.Journal) - 1; i >= 0; i-- {
			e := state.Journal[i]
			hitFault(faults, "before:restore:"+e.Path)
			if err := validateManagedPath(e.Path); err != nil {
				return Result{}, err
			}
			target := filepath.Join(root, filepath.FromSlash(e.Path))
			if e.Existed {
				backup := filepath.Join(paths.updates, filepath.FromSlash(e.BackupPath))
				info, err := os.Lstat(backup)
				if err != nil {
					return Result{}, err
				}
				mode := info.Mode().Perm()
				if e.Mode != nil {
					mode = *e.Mode
				}
				if err := replaceFile(backup, target, mode, nil); err != nil {
					return Result{}, err
				}
			} else {
				if err := removeManagedFile(target); err != nil {
					return Result{}, err
				}
			}
			hitFault(faults, "after:restore:"+e.Path)
		}
		if state.NewPointer != "" {
			hitFault(faults, "before:pointer_restore")
			if err := setPointer(root, state.OldPointer); err != nil {
				return Result{}, err
			}
			hitFault(faults, "after:pointer_restore")
		}
		if err := checkpoint(paths, &state, "pointer_restored", faults...); err != nil {
			return Result{}, err
		}
	}
	if clearPending {
		if err := os.Remove(paths.pending); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Result{}, err
		}
		if err := syncDir(paths.updates); err != nil {
			return Result{}, err
		}
	}
	state.TargetVersion = ""
	if state.Adoption && len(state.Journal) > 0 {
		manifest, err := readPackageManifest(filepath.Join(root, ManifestName))
		if err != nil {
			return Result{}, err
		}
		state.CurrentVersion = manifest.PackageVersion
	}
	if err := checkpoint(paths, &state, "rolled_back", faults...); err != nil {
		return Result{}, err
	}
	if err := clearBackupJournal(paths, &state, "rollback_cleanup_failed"); err != nil {
		return Result{}, err
	}
	return Result{ContractVersion: ResultContract, Action: "rollback", Status: "rolled_back", CurrentVersion: state.CurrentVersion, Message: "update rolled back"}, nil
}

func removeManagedFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func replaceFile(src, target string, mode fs.FileMode, integrity *manifestFile) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp := target + ".update-tmp"
	_ = os.Remove(tmp)
	if err := copyFile(src, tmp, mode); err != nil {
		return err
	}
	// Verify the exact copy to be installed, before replacing the target. A
	// changed extracted payload uses the existing apply-failure rollback journal.
	// Backups and the self-excluded package manifest have no manifest entry.
	if integrity != nil {
		if err := verifyFileIntegrity(tmp, *integrity); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	if err := osfile.Rename(tmp, target); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(target, mode.Perm()); err != nil {
		return err
	}
	return syncDir(filepath.Dir(target))
}

func copyFile(src, dst string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	syncErr := errors.Join(out.Chmod(mode.Perm()), out.Sync())
	closeErr := out.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		os.Remove(dst)
		if copyErr != nil {
			return copyErr
		}
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}
	return nil
}

func writeJSONAtomic(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err := WriteAtomic(path, append(data, '\n')); err != nil {
		return err
	}
	if err := os.Remove(path + ".previous"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// WriteAtomic writes a synced same-directory temporary file and atomically replaces path.
func WriteAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".update-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := osfile.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func inside(path, root string) bool {
	p, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	r, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(r, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
func safeSegment(v string) string {
	var b strings.Builder
	for _, r := range v {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 || b.String() == "." || b.String() == ".." {
		return "update"
	}
	return b.String()
}
func hasDrivePrefix(v string) bool {
	return len(v) >= 2 && ((v[0] >= 'a' && v[0] <= 'z') || (v[0] >= 'A' && v[0] <= 'Z')) && v[1] == ':'
}
func now() string                            { return time.Now().UTC().Format(time.RFC3339Nano) }
func updateErr(code string, err error) error { return &UpdateError{Code: code, Err: err} }
