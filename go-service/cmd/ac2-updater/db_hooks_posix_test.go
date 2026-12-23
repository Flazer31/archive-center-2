//go:build !windows

package main

import (
	"os"
	"testing"
)

func blockOwnerRead(t *testing.T, path string) func() error {
	t.Helper()
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	release := func() error { return os.Chmod(path, 0600) }
	t.Cleanup(func() { _ = release() })
	if _, err := os.ReadFile(path); err == nil {
		t.Skip("file permissions do not prevent reads for this user")
	} else if !os.IsPermission(err) {
		t.Fatal(err)
	}
	return release
}
