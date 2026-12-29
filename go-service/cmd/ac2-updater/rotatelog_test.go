package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
)

func rotateWriteFile(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func rotateNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir) // sorted by name
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestPruneRemovesOnlyLauncherLogsWithoutTheirStartLog(t *testing.T) {
	dir := t.TempDir()
	hour := time.Now().Add(-time.Hour)
	removed := []string{
		"start-20261224-010203.log.1",
		"start-20261224-010203-4567.log.1",     // start.sh
		"start-20261224-010203-089-4567.log.1", // start.ps1
		"start-0-32767.log.1",                  // start.cmd
		"start-32767-0.log.1",
	}
	kept := []string{
		"start-notes.log.1",
		"start-99999-99999.log.1",
		"start-32768-0.log.1",
		"start-0-32768.log.1",
		"start-2026.log.1",
		"start-2026-07.log.1",
		"start-20261224.log.1",
		"start-20261224-010203-notes.log.1",
		"my-start-20261224-010203.log.1",
		"start-20261224-020202.log", // its previous file is still in use
		"start-20261224-020202.log.1",
	}
	for _, name := range append(slices.Clone(removed), kept...) {
		path := filepath.Join(dir, name)
		rotateWriteFile(t, path, "x\n")
		if err := os.Chtimes(path, hour, hour); err != nil {
			t.Fatal(err)
		}
	}
	// a start that is rotating just now
	rotateWriteFile(t, filepath.Join(dir, "start-20261224-030303.log.1"), "x\n")
	kept = append(kept, "start-20261224-030303.log.1")
	// an empty folder could be removed as well
	folder := filepath.Join(dir, "start-20261224-040404.log.1")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(folder, hour, hour); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, filepath.Base(folder))

	const own = "start-20261224-050505-1.log"
	b, err := openStartupLog(filepath.Join(dir, own), io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	b.close()
	kept = append(kept, own)
	slices.Sort(kept)
	if got := rotateNames(t, dir); !slices.Equal(got, kept) {
		t.Fatalf("left:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(kept, "\n"))
	}
}

func TestRegularLogModeRejectsLinksAndOtherNonRegularFiles(t *testing.T) {
	for _, mode := range []os.FileMode{os.ModeSymlink | 0o600, os.ModeIrregular, os.ModeDir, os.ModeNamedPipe, os.ModeDevice} {
		if err := regularLogMode(mode); err != errNotLogFile {
			t.Errorf("mode %v: got %v, want %v", mode, err, errNotLogFile)
		}
	}
	if err := regularLogMode(0o600); err != nil {
		t.Fatalf("regular file refused: %v", err)
	}
}

// rotateRefused writes several times the limit to a log whose previous file
// is not to be replaced: every line is written, the log stays bounded and no
// other file appears.
func rotateRefused(t *testing.T, name string) {
	t.Helper()
	const limit = 1000
	before := rotateNames(t, filepath.Dir(name))
	l, err := openRotatingLog(name, limit)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for i := 0; i < 300; i++ {
		line := m135Lines(i, i+1)
		if n, err := io.WriteString(l, line); err != nil || n != len(line) {
			t.Fatalf("line %d: %d %v", i, n, err)
		}
		if got := m135Read(t, name); !strings.HasSuffix(got, line) || len(got) > 3*limit {
			t.Fatalf("line %d: lost, or the log has %d bytes", i, len(got))
		}
	}
	want := append(before, filepath.Base(name))
	slices.Sort(want)
	if got := rotateNames(t, filepath.Dir(name)); !slices.Equal(got, want) {
		t.Fatalf("files %v, want %v", got, want)
	}
}

func TestRotationNeverReplacesAForeignPreviousFile(t *testing.T) {
	t.Run("folder", func(t *testing.T) {
		name := filepath.Join(t.TempDir(), "start-20261224-010203-1.log")
		previous := name + diagnostics.PreviousLogSuffix
		if err := os.Mkdir(previous, 0o700); err != nil {
			t.Fatal(err)
		}
		rotateRefused(t, name)
		if info, err := os.Lstat(previous); err != nil || !info.IsDir() {
			t.Fatalf("the folder is gone: %v", err)
		}
		if err := copyLogTail(name, previous, 1000); err == nil {
			t.Fatal("a folder was replaced")
		}
		if err := writeLogInPlace(previous, strings.NewReader("log\n")); err == nil {
			t.Fatal("a folder was written")
		}
		if got := rotateNames(t, filepath.Dir(name)); !slices.Equal(got, []string{filepath.Base(name), filepath.Base(previous)}) {
			t.Fatalf("files left behind: %v", got)
		}
	})
	t.Run("file of the user", func(t *testing.T) {
		name := filepath.Join(t.TempDir(), "start-notes.log")
		rotateWriteFile(t, name+diagnostics.PreviousLogSuffix, "my notes\n")
		rotateRefused(t, name)
		if got := m135Read(t, name+diagnostics.PreviousLogSuffix); got != "my notes\n" {
			t.Fatalf("the user's file changed: %q", got)
		}
	})
	for _, exists := range []bool{true, false} {
		label := "link to a file"
		if !exists {
			label = "link to nothing"
		}
		t.Run(label, func(t *testing.T) {
			name := filepath.Join(t.TempDir(), "start-20261224-010203-1.log")
			previous := name + diagnostics.PreviousLogSuffix
			target := filepath.Join(t.TempDir(), "target.txt")
			if exists {
				rotateWriteFile(t, target, "my notes\n")
			}
			if err := os.Symlink(target, previous); err != nil {
				t.Skipf("filesystem symlink unavailable (the mode and folder tests cover refusal): %v", err)
			}
			rotateRefused(t, name)
			if err := copyLogTail(name, previous, 1000); err == nil {
				t.Fatal("a link was replaced")
			}
			if err := writeLogInPlace(previous, strings.NewReader("log\n")); err == nil {
				t.Fatal("a link was followed")
			}
			if got, err := os.Readlink(previous); err != nil || got != target {
				t.Fatalf("the link changed: %q %v", got, err)
			}
			if !exists {
				if _, err := os.Lstat(target); !os.IsNotExist(err) {
					t.Fatalf("the link's target was created: %v", err)
				}
			} else if got := m135Read(t, target); got != "my notes\n" {
				t.Fatalf("the link's target changed: %q", got)
			}
		})
	}
}

// The log and its previous file may both be held open on Windows (a viewer,
// a virus scan): neither can be renamed or renamed onto then.
func TestRotationWhileBothFilesAreHeldOpen(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "start-20261224-010203-1.log")
	previous := name + diagnostics.PreviousLogSuffix
	rotateWriteFile(t, previous, "older part, longer than the next one: "+m135Lines(0, 100))
	old := m135Lines(100, 140)
	l, err := openRotatingLog(name, int64(len(old)))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := io.WriteString(l, old); err != nil {
		t.Fatal(err)
	}
	for _, held := range []string{name, previous} {
		reader, err := os.Open(held)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
	}
	if _, err := io.WriteString(l, "newest\n"); err != nil {
		t.Fatal(err)
	}
	if got := m135Read(t, previous); got != old {
		t.Fatalf("previous file: %d bytes, want %d", len(got), len(old))
	}
	if got := m135Read(t, name); got != "newest\n" {
		t.Fatalf("current file: %q", got)
	}
	if got := rotateNames(t, dir); !slices.Equal(got, []string{filepath.Base(name), filepath.Base(previous)}) {
		t.Fatalf("files %v", got)
	}
}

func TestLogWrittenInPlace(t *testing.T) {
	name := filepath.Join(t.TempDir(), "start-20261224-010203-1.log.1")
	for _, text := range []string{"a new file, longer than the next text\n", "shorter\n"} {
		if err := writeLogInPlace(name, strings.NewReader(text)); err != nil {
			t.Fatal(err)
		}
		if got := m135Read(t, name); got != text {
			t.Fatalf("%q, want %q", got, text)
		}
	}
}
