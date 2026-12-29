package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
)

// startLogLimit is the most of one start log file. One previous file is kept
// beside it (diagnostics.PreviousLogSuffix), so one start keeps at most two.
const startLogLimit = 4 << 20

// launcherLog is a start log name as the start scripts make it:
//
//	start.cmd  start-<0..32767>-<0..32767>.log (%RANDOM% twice)
//	start.sh   start-yyyyMMdd-HHmmss-<pid>.log
//	start.ps1  start-yyyyMMdd-HHmmss-fff-<pid>.log
//
// and the time alone. Any other start-*.log is a file someone else made.
const launcherRandom = `(?:0|[1-9]\d{0,3}|[12]\d{4}|3[01]\d{3}|32[0-6]\d{2}|327[0-5]\d|3276[0-7])`

var launcherLog = regexp.MustCompile(`^start-(?:` + launcherRandom + `-` + launcherRandom + `|\d{8}-\d{6}(?:-\d{3})?(?:-\d+)?)\.log$`)

var errNotLogFile = errors.New("not a regular log file")

// rotatingLog appends to one file and moves it aside at limit. It is the only
// writer while the runner lives, so it can close, rename and reopen the file
// (an open file cannot be renamed on Windows). A rotation that fails only
// postpones the rotation: the write that caused it still goes to the file.
// The caller serializes its use.
type rotatingLog struct {
	name    string
	limit   int64
	file    *os.File
	size    int64
	next    int64 // after a failed rotation: the size to try again at
	regular bool
	closed  bool
	owns    bool // the previous file was written here
}

func openRotatingLog(name string, limit int64) (*rotatingLog, error) {
	l := &rotatingLog{name: name, limit: limit}
	if err := l.reopen(); err != nil {
		return nil, err
	}
	if l.size >= limit {
		l.rotate()
	}
	return l, nil
}

func (l *rotatingLog) reopen() error {
	f, err := os.OpenFile(l.name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.file, l.size, l.regular = f, info.Size(), info.Mode().IsRegular()
	return nil
}

func (l *rotatingLog) Write(p []byte) (int, error) {
	if l.closed {
		return 0, os.ErrClosed
	}
	if l.size > 0 && l.size+int64(len(p)) > max(l.limit, l.next) {
		l.rotate()
	}
	if l.file == nil {
		if err := l.reopen(); err != nil {
			return 0, err
		}
	}
	n, err := l.file.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *rotatingLog) Close() error {
	l.closed = true
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

func (l *rotatingLog) rotate() {
	if !l.regular {
		return
	}
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
	previous := l.name + diagnostics.PreviousLogSuffix
	moved := false
	if l.mayReplace(previous) {
		if l.size <= l.limit && os.Rename(l.name, previous) == nil {
			moved, l.owns = true, true
		} else if copyLogTail(l.name, previous, l.limit) == nil {
			// larger than the limit (an earlier version's log), or a reader
			// holds the file open on Windows
			moved, l.owns = os.Truncate(l.name, 0) == nil, true
		}
	}
	if !moved && l.size >= 2*l.limit {
		// no previous file can be written at all: the log stays bounded
		moved = os.Truncate(l.name, 0) == nil
	}
	l.next = 0
	if l.reopen() == nil && !moved {
		l.next = l.size + l.limit/16
	}
}

// mayReplace: the previous file's name is free, or holds an earlier part of
// this log. A link, a folder or a file someone else put there stays as it is.
func (l *rotatingLog) mayReplace(previous string) bool {
	exists, err := freeOrRegular(previous)
	return err == nil && (!exists || l.owns || launcherLog.MatchString(filepath.Base(l.name)))
}

// freeOrRegular refuses a name that holds anything but a regular file; links
// are not followed.
func freeOrRegular(name string) (exists bool, err error) {
	info, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, regularLogMode(info.Mode())
}

func regularLogMode(mode os.FileMode) error {
	if !mode.IsRegular() {
		return errNotLogFile
	}
	return nil
}

// copyLogTail puts at most the last limit bytes of from, starting at a
// complete line, in place of to. They are written to a new file first.
func copyLogTail(from, to string, limit int64) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	at := info.Size() - limit
	if at <= 0 {
		at = 0
	} else if at, err = nextLogLine(src, at); err != nil {
		return err
	}
	tail := io.NewSectionReader(src, at, info.Size()-at)
	tmp, err := os.CreateTemp(filepath.Dir(to), filepath.Base(to)+".*.tmp")
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(tmp, tail)
	if err = errors.Join(copyErr, tmp.Close()); err == nil {
		if _, err = freeOrRegular(to); err == nil {
			if os.Rename(tmp.Name(), to) == nil {
				return nil
			}
			// Windows renames neither a file someone holds open nor onto one
			if _, err = tail.Seek(0, io.SeekStart); err == nil {
				err = writeLogInPlace(to, tail)
			}
		}
	}
	os.Remove(tmp.Name())
	return err
}

// writeLogInPlace writes a regular file anew where it is, or a new one. An
// existing file that is opened must be the one looked at, so a link put there
// meanwhile is refused before anything is cut.
func writeLogInPlace(name string, content io.Reader) error {
	expected, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(f, content)
		if err := errors.Join(copyErr, f.Close()); err != nil {
			os.Remove(name) // created just now
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if err := regularLogMode(expected.Mode()); err != nil {
		return err
	}
	f, err := os.OpenFile(name, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	opened, err := f.Stat()
	if err == nil && !os.SameFile(expected, opened) {
		err = errNotLogFile
	}
	if err == nil {
		err = f.Truncate(0)
	}
	if err == nil {
		_, err = io.Copy(f, content)
	}
	return errors.Join(err, f.Close())
}

// nextLogLine is where the first complete line after at starts; the end of
// the file when there is none.
func nextLogLine(f *os.File, at int64) (int64, error) {
	buffer := make([]byte, 32<<10)
	for {
		n, err := f.ReadAt(buffer, at)
		if i := bytes.IndexByte(buffer[:n], '\n'); i >= 0 {
			return at + int64(i) + 1, nil
		}
		at += int64(n)
		if errors.Is(err, io.EOF) {
			return at, nil
		}
		if err != nil {
			return 0, err
		}
	}
}

// pruneRotatedLogs removes previous files whose start log is gone: the start
// scripts keep the newest start-*.log files and do not know the rotated name.
// Only regular files beside a name the start scripts make are removed.
func pruneRotatedLogs(name string) {
	if base := filepath.Base(name); !strings.HasPrefix(base, "start-") || !strings.HasSuffix(base, ".log") {
		return
	}
	dir := filepath.Dir(name)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		current, rotated := strings.CutSuffix(entry.Name(), diagnostics.PreviousLogSuffix)
		if !rotated || !launcherLog.MatchString(current) {
			continue
		}
		// another running start may be between its rename and its new file
		if info, err := entry.Info(); err != nil || regularLogMode(info.Mode()) != nil || time.Since(info.ModTime()) < time.Minute {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, current)); errors.Is(err, os.ErrNotExist) {
			os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
