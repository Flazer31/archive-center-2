package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"archivecenter2/goservice/internal/packageupdate"
	"archivecenter2/goservice/internal/serve"
	"archivecenter2/goservice/internal/store"
)

// managedDBHooks operates only on the package-owned, offline MariaDB data
// directory. packageupdate holds backend.lock for every hook invocation.
type managedDBHooks struct {
	root    string
	args    []string
	timeout time.Duration
}

func crossesV20(c packageupdate.DBCheckpoint) bool {
	oldVersion, _ := packageupdate.ParseVersion(c.OldVersion)
	newVersion, _ := packageupdate.ParseVersion(c.NewVersion)
	return oldVersion[0] < 2 && newVersion[0] >= 2
}

func needsV2PlusBackup(c packageupdate.DBCheckpoint) bool {
	oldVersion, _ := packageupdate.ParseVersion(c.OldVersion)
	newVersion, _ := packageupdate.ParseVersion(c.NewVersion)
	return oldVersion[0] >= 2 && newVersion[0] >= 2 && packageupdate.CompareVersions(c.OldVersion, c.NewVersion) != 0
}

func (h managedDBHooks) Backup(c packageupdate.DBCheckpoint) (string, bool, error) {
	crossing := crossesV20(c)
	if !crossing && !needsV2PlusBackup(c) {
		return "unchanged", false, nil
	}
	if crossing {
		pending, err := packageupdate.LegacyHandoffPending(h.root)
		if err != nil {
			return "", false, err
		}
		if pending {
			return "", false, store.ErrLegacyMigrationPending
		}
	}
	if argumentValue(h.args, "mariadb-dsn", "") != "" {
		if crossing {
			return "", false, errors.New("managed migration requires the package-owned database")
		}
		return "external", false, nil
	}
	if err := os.MkdirAll(c.DataDir, 0700); err != nil {
		return "", false, err
	}
	unlock, err := packageupdate.LockDatabaseOffline(c.DataDir)
	if err != nil {
		return "", false, err
	}
	defer unlock()
	source := filepath.Join(c.DataDir, "mariadb")
	info, err := os.Lstat(source)
	if errors.Is(err, os.ErrNotExist) {
		return "fresh", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if crossing && info.IsDir() && info.Mode()&os.ModeSymlink == 0 && store.IsManagedV20ReadyOffline(c.DataDir) {
		return "already_v20", false, nil
	}
	if !crossing && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return "symlink", false, nil
	}
	digest, err := store.CopyOfflineMariaDB(source, filepath.Join(c.BackupDir, "mariadb-v20"))
	return digest, err == nil, err
}

func (h managedDBHooks) Migrate(c packageupdate.DBCheckpoint) error {
	if !c.HasBackup || (!crossesV20(c) && !needsV2PlusBackup(c)) {
		return nil
	}
	name := "ac2"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	port := argumentValue(h.args, "port", "")
	if port == "" {
		var settings struct {
			BackendPort int `json:"backend_port"`
		}
		if raw, err := os.ReadFile(filepath.Join(c.DataDir, "install.json")); err == nil {
			if err := json.Unmarshal(raw, &settings); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		port = strconv.Itoa(settings.BackendPort)
		if settings.BackendPort == 0 {
			port = strconv.Itoa(serve.DefaultPort)
		}
	}
	args := []string{"-managed", "-migration-only", "-data", c.DataDir,
		"-port", port}
	timeout := h.timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(c.TargetDir, "bin", name), args...)
	cmd.Dir = h.root
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("database migration: %w", ctx.Err())
	}
	return err
}

func (h managedDBHooks) Restore(c packageupdate.DBCheckpoint) error {
	crossing := crossesV20(c)
	if !crossing && !needsV2PlusBackup(c) {
		return nil
	}
	if !c.HasBackup && c.Generation != "fresh" {
		return nil
	}
	if _, err := os.Stat(c.DataDir); errors.Is(err, os.ErrNotExist) && !c.HasBackup {
		return nil
	} else if err != nil {
		return err
	}
	unlock, err := packageupdate.LockDatabaseOffline(c.DataDir)
	if err != nil {
		return err
	}
	defer unlock()
	target := filepath.Join(c.DataDir, "mariadb")
	if !c.HasBackup {
		if c.BackupID == "" {
			return nil
		}
		trash := target + ".v20-fresh-remove-" + filepath.Base(c.BackupID)
		if _, err := os.Lstat(trash); err == nil {
			_, targetErr := os.Lstat(target)
			if targetErr != nil && !errors.Is(targetErr, os.ErrNotExist) {
				return targetErr
			}
			if errors.Is(targetErr, os.ErrNotExist) {
				if err := os.Remove(filepath.Join(c.DataDir, store.ManagedV20ReadyFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			if err := os.RemoveAll(trash); err != nil {
				return err
			}
			return store.SyncDatabaseDirectory(c.DataDir)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		info, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		owned, err := store.HasManagedFreshOwner(target, c.BackupID)
		if err != nil {
			return err
		}
		if !owned {
			return nil
		}
		if err := os.Remove(filepath.Join(c.DataDir, store.ManagedV20ReadyFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(target, trash); err != nil {
			return err
		}
		if err := store.SyncDatabaseDirectory(c.DataDir); err != nil {
			return err
		}
		if err := os.RemoveAll(trash); err != nil {
			return err
		}
		return store.SyncDatabaseDirectory(c.DataDir)
	}
	// A restore can itself be interrupted. The immutable backup is retained
	// until the journal commits the restored database and binary.
	stage, old := target+".v20-restore-stage", target+".v20-restore-old"
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	digest, err := store.CopyOfflineMariaDB(filepath.Join(c.BackupDir, "mariadb-v20"), stage)
	if err != nil {
		return err
	}
	if digest != c.Generation {
		return fmt.Errorf("database restore backup digest mismatch")
	}
	if crossing {
		if err := os.Remove(filepath.Join(c.DataDir, store.ManagedV20ReadyFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := store.SyncDatabaseDirectory(c.DataDir); err != nil {
		return err
	}
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if err := os.Rename(target, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(stage, target); err != nil {
		return err
	}
	if err := store.SyncDatabaseDirectory(c.DataDir); err != nil {
		return err
	}
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	return store.SyncDatabaseDirectory(c.DataDir)
}
