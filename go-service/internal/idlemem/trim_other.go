//go:build !windows

package idlemem

// trimWorkingSet: debug.FreeOSMemory already returned the pages here.
func trimWorkingSet() {}
