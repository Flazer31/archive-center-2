package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// CopyOfflineMariaDB copies a stopped, exclusively owned MariaDB datadir.
// It verifies every copied file and returns a stable digest of paths and bytes.
func CopyOfflineMariaDB(source, destination string) (string, error) {
	info, err := os.Lstat(source)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("MariaDB source is not a real data directory")
	}
	if err := os.Mkdir(destination, 0700); err != nil {
		return "", err
	}
	digest := sha256.New()
	err = filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(destination, rel)
		if entry.IsDir() {
			fmt.Fprintf(digest, "%s\x00dir\n", filepath.ToSlash(rel))
			return os.Mkdir(target, 0700)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported MariaDB backup entry: %s", rel)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		hash := sha256.New()
		_, err = io.Copy(io.MultiWriter(out, hash), in)
		if err == nil {
			err = out.Sync()
		}
		closeErr := out.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		copyHash, err := hashFile(target)
		if err != nil {
			return err
		}
		if copyHash != hex.EncodeToString(hash.Sum(nil)) {
			return fmt.Errorf("MariaDB backup verification failed: %s", rel)
		}
		fmt.Fprintf(digest, "%s\x00%s\n", filepath.ToSlash(rel), copyHash)
		return nil
	})
	if err == nil {
		err = syncDatabaseTree(destination)
	}
	return hex.EncodeToString(digest.Sum(nil)), err
}

func syncDatabaseTree(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	var directories []string
	if err := filepath.WalkDir(path, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.IsDir() {
			directories = append(directories, p)
		}
		return err
	}); err != nil {
		return err
	}
	for i := len(directories) - 1; i >= 0; i-- {
		if err := SyncDatabaseDirectory(directories[i]); err != nil {
			return err
		}
	}
	return SyncDatabaseDirectory(filepath.Dir(path))
}

func SyncDatabaseDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}
