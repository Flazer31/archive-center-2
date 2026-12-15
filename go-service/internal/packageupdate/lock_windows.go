package packageupdate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

func canonicalPath(path string) (string, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return filepath.EvalSymlinks(path)
	}
	// Follow junctions when opening the path, including when it is a directory.
	handle, err := syscall.CreateFile(name, 0,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return filepath.EvalSymlinks(path)
	}
	defer syscall.CloseHandle(handle)

	buf := make([]uint16, syscall.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(handle), &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return filepath.EvalSymlinks(path)
		}
		if n >= uint32(len(buf)) {
			buf = make([]uint16, n+1)
			continue
		}
		resolved := syscall.UTF16ToString(buf[:n])
		if unc, ok := strings.CutPrefix(resolved, `\\?\UNC\`); ok {
			return `\\` + unc, nil
		}
		return strings.TrimPrefix(resolved, `\\?\`), nil
	}
}

func lockFile(f *os.File, shared bool) (func(), error) {
	return lockFileByte(f, 0, shared)
}

func lockLauncherHandoff(f *os.File) (func(), error) {
	return lockFileByte(f, 1, false)
}

func lockFileByte(f *os.File, position uint32, shared bool) (func(), error) {
	handle := windows.Handle(f.Fd())
	offset := windows.Overlapped{Offset: position}
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if !shared {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	err := windows.LockFileEx(handle, flags, 0, 1, 0, &offset)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return nil, errLauncherBusy
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = windows.UnlockFileEx(handle, 0, 1, 0, &offset) }, nil
}

// Windows already prevents removing a running executable.
func pinRunnerDirectory(string) (func(), error) {
	return func() {}, nil
}
