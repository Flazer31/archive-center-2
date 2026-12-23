package main

import (
	"syscall"
	"testing"
)

func blockOwnerRead(t *testing.T, path string) func() error {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	release := func() error {
		if handle == syscall.InvalidHandle {
			return nil
		}
		if err := syscall.CloseHandle(handle); err != nil {
			return err
		}
		handle = syscall.InvalidHandle
		return nil
	}
	t.Cleanup(func() { _ = release() })
	return release
}
