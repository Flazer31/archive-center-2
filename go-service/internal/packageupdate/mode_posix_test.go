//go:build !windows

package packageupdate

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestRestoreOriginalModeUnderRestrictiveUmask(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app": "old"}, map[string]string{"bin/app": "new"}, nil)
	path := filepath.Join(root, "bin", "app")
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	if _, err := ApplyPending(root); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(root); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("restored mode=%v %v", info, err)
	}
}
