//go:build !windows

package packageupdate

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func canonicalPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

func lockFile(f *os.File, shared bool) (func(), error) {
	fd := int(f.Fd())
	mode := syscall.LOCK_EX
	if shared {
		mode = syscall.LOCK_SH
	}
	err := syscall.Flock(fd, mode|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return nil, errLauncherBusy
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = syscall.Flock(fd, syscall.LOCK_UN) }, nil
}

func lockLauncherHandoff(f *os.File) (func(), error) {
	// flock covers the whole file. Use the containing directory to serialize
	// exclusive acquisitions across the switch from LOCK_EX to LOCK_SH.
	return pinRunnerDirectory(filepath.Dir(f.Name()))
}

func pinRunnerDirectory(path string) (func(), error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	unlock, err := lockFile(dir, false)
	if err != nil {
		dir.Close()
		return nil, err
	}
	return func() {
		unlock()
		dir.Close()
	}, nil
}
