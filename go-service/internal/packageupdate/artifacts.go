package packageupdate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Artifact describes a staged archive, extraction directory or backup.
type Artifact struct {
	Path   string `json:"path"`
	Owner  string `json:"owner"`
	Bytes  int64  `json:"bytes"`
	Active bool   `json:"active"`
}

// InspectArtifacts is read-only. Callers serialize staging and cleanup against
// their update operations so reported owners cannot change during deletion.
func InspectArtifacts(root string) ([]Artifact, error) {
	root, paths, err := resolveRoot(root)
	if err != nil {
		return nil, err
	}
	pending, exists, err := readPending(paths.pending)
	if err != nil {
		return nil, err
	}
	state, _, err := readState(paths.state)
	if err != nil {
		return nil, err
	}
	pendingPath := pending.AssetPath
	if !filepath.IsAbs(pendingPath) {
		pendingPath = filepath.Join(root, filepath.FromSlash(pendingPath))
	}
	pendingPath = filepath.Clean(pendingPath)
	entries, err := os.ReadDir(paths.updates)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	artifacts := []Artifact{}
	add := func(abs, owner string, active bool) error {
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			return err
		}
		if exists && (sameDirectory(abs, pendingPath) || inside(pendingPath, abs)) {
			owner, active = "pending:"+pending.TargetVersion, true
		}
		var size int64
		if err := filepath.WalkDir(abs, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type().IsRegular() {
				info, err := entry.Info()
				if err != nil {
					return err
				}
				size += info.Size()
			}
			return nil
		}); err != nil {
			return err
		}
		artifacts = append(artifacts, Artifact{Path: filepath.ToSlash(rel), Owner: owner, Bytes: size, Active: active})
		return nil
	}
	isZIP := func(name string) bool { return strings.HasSuffix(strings.ToLower(name), ".zip") }
	for _, top := range entries {
		dir := filepath.Join(paths.updates, top.Name())
		if !top.IsDir() {
			if isZIP(top.Name()) {
				if err := add(dir, "abandoned:archive", false); err != nil {
					return nil, err
				}
			}
			continue
		}
		if top.Name() == "runner" {
			continue
		}
		children, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			abs := filepath.Join(dir, child.Name())
			topName := top.Name()
			if topName != "backups" && topName != "extracted" && topName != "cache" && !isZIP(child.Name()) {
				continue
			}
			owner, active := "abandoned:"+topName, false
			switch {
			case state.BackupDir != "" && sameDirectory(abs, filepath.Join(paths.updates, filepath.FromSlash(state.BackupDir))):
				owner, active = "journal:"+state.TargetVersion, true
			case topName == "extracted" && rollbackRequired(state.Status):
				owner, active = "journal:"+state.TargetVersion, true
			case topName == "cache":
				owner = "download_cache"
			}
			if err := add(abs, owner, active); err != nil {
				return nil, err
			}
		}
	}
	current, err := readPointer(root)
	if err != nil {
		return nil, err
	}
	versions, err := os.ReadDir(filepath.Join(root, "versions"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range versions {
		if !entry.IsDir() {
			continue
		}
		rel := filepath.ToSlash(filepath.Join("versions", entry.Name()))
		owner, active := "version:"+entry.Name(), false
		if rel == current {
			owner, active = "current:"+entry.Name(), true
		}
		if (rollbackRequired(state.Status) || state.Status == "applied_pending_health") && (rel == state.OldPointer || rel == state.NewPointer || strings.HasPrefix(entry.Name(), ".stage-")) {
			owner, active = "journal:"+state.TargetVersion, true
		}
		if err := add(filepath.Join(root, filepath.FromSlash(rel)), owner, active); err != nil {
			return nil, err
		}
	}
	return artifacts, nil
}

// CleanupArtifact removes exactly the selected unowned artifact. A shared
// launcher lock rules out an updater transaction while the owner is checked.
func CleanupArtifact(root, relative string) error {
	root, err := ResolveInstallRoot(root)
	if err != nil {
		return err
	}
	unlock, err := LockLauncherShared(root)
	if err != nil {
		return err
	}
	defer unlock()
	approval, err := LockUpdateApproval(root)
	if err != nil {
		return err
	}
	defer approval()
	artifacts, err := InspectArtifacts(root)
	if err != nil {
		return err
	}
	for _, artifact := range artifacts {
		if artifact.Path != relative {
			continue
		}
		if artifact.Active {
			return fmt.Errorf("artifact belongs to %s", artifact.Owner)
		}
		confined, err := os.OpenRoot(root)
		if err != nil {
			return err
		}
		defer confined.Close()
		return confined.RemoveAll(filepath.FromSlash(relative))
	}
	return fmt.Errorf("unknown update artifact %q", relative)
}
