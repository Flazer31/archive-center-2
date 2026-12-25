package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
)

var installLogConfig = installConfig{RootPassword: strings.Repeat("Qz7k", 16), AppPassword: "synthetic-app-password"}

func finishedInstallLog(t *testing.T, text string) (name, kept string) {
	t.Helper()
	name = filepath.Join(t.TempDir(), "mariadb.log")
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	finishInstallLog(name, installLogConfig)
	return name, readInstallLog(t, name)
}

func readInstallLog(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallLogIsNotEmptiedByALongUnterminatedLine(t *testing.T) {
	text := "ready for connections\n" + strings.Repeat("plain words ", diagnostics.TailBytes/len("plain words ")+100)
	name, kept := finishedInstallLog(t, text)
	older := readInstallLog(t, name+diagnostics.PreviousLogSuffix)
	if len(kept) != diagnostics.TailBytes || older+kept != text {
		t.Fatalf("kept %d and %d of %d bytes", len(older), len(kept), len(text))
	}
	// far longer than what is read, every cut beside or inside the password
	_, kept = finishedInstallLog(t, strings.Repeat(installLogConfig.RootPassword+" ", 2*diagnostics.TailBytes/65+1000))
	if kept == "" || len(kept) > diagnostics.TailBytes || strings.Contains(kept, "Qz7") {
		t.Fatalf("%d bytes kept, or the password is left", len(kept))
	}
	// nothing of the line can be shown
	_, kept = finishedInstallLog(t, "password="+strings.Repeat("Qz7k", diagnostics.TailBytes/2+100))
	if kept == "" || len(kept) > 1000 || strings.Contains(kept, "Qz7") {
		t.Fatalf("%d bytes kept, or the password is left", len(kept))
	}
}

func TestInstallLogKeepsAMaskedPreviousPart(t *testing.T) {
	line := "ALTER USER " + installLogConfig.RootPassword + " " + strings.Repeat("plain words ", 40) + "\n"
	name, kept := finishedInstallLog(t, strings.Repeat(line, 2*diagnostics.TailBytes/len(line)+100)+"shutdown complete\n")
	older := readInstallLog(t, name+diagnostics.PreviousLogSuffix)
	for _, part := range []string{older, kept} {
		if part == "" || len(part) > diagnostics.TailBytes || strings.Contains(part, "Qz7") || !strings.HasPrefix(part, "ALTER USER [가림] plain") {
			t.Fatalf("part of %d bytes: %q", len(part), part[:min(len(part), 200)])
		}
	}
	if !strings.HasSuffix(older, "plain words \n") || !strings.HasSuffix(kept, "shutdown complete\n") {
		t.Fatal("the parts do not end at a line")
	}
}

func TestInstallLogWithinTheBoundIsRewrittenOnlyToMask(t *testing.T) {
	name := filepath.Join(t.TempDir(), "mariadb.log")
	const plain = "2026-12-24 1:02:03 0 [Note] ready for connections\nlast line without an end"
	if err := os.WriteFile(name, []byte(plain), 0o600); err != nil {
		t.Fatal(err)
	}
	hour := time.Now().Add(-time.Hour)
	if err := os.Chtimes(name, hour, hour); err != nil {
		t.Fatal(err)
	}
	finishInstallLog(name, installLogConfig)
	if info, err := os.Stat(name); err != nil || time.Since(info.ModTime()) < 30*time.Minute {
		t.Fatalf("a log with nothing to mask was written again: %v", err)
	}
	if got := readInstallLog(t, name); got != plain {
		t.Fatalf("log %q", got)
	}
	name, kept := finishedInstallLog(t, "query: ALTER USER "+installLogConfig.RootPassword+"\nready\n")
	if kept != "query: ALTER USER [가림]\nready\n" {
		t.Fatalf("log %q", kept)
	}
	if _, err := os.Lstat(name + diagnostics.PreviousLogSuffix); !os.IsNotExist(err) {
		t.Fatalf("a short log got a previous part: %v", err)
	}
}

func TestInstallLogPreviousPartIsNeverWrittenThroughALink(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "mariadb.log")
	folder := name + diagnostics.PreviousLogSuffix
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(strings.Repeat("plain words\n", diagnostics.TailBytes/12+100)), 0o600); err != nil {
		t.Fatal(err)
	}
	finishInstallLog(name, installLogConfig)
	if info, err := os.Lstat(folder); err != nil || !info.IsDir() {
		t.Fatalf("the folder is gone: %v", err)
	}
	if kept := readInstallLog(t, name); kept == "" || len(kept) > diagnostics.TailBytes {
		t.Fatalf("%d bytes kept", len(kept))
	}
	target, link := filepath.Join(dir, "target.txt"), filepath.Join(dir, "link.log.1")
	if err := os.WriteFile(target, []byte("my notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Logf("no symbolic links here; the folder shows the refusal: %v", err)
		return
	}
	if err := writePreviousInstallLog(link, "log\n"); err == nil {
		t.Fatal("a link was replaced")
	}
	if got, err := os.Readlink(link); err != nil || got != target || readInstallLog(t, target) != "my notes\n" {
		t.Fatalf("the link or its target changed: %q %v", got, err)
	}
}
