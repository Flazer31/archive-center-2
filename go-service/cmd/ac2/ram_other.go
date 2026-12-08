//go:build !windows

package main

import "os"

// totalRAM is the host's physical memory in bytes (0: not known, as where
// there is no /proc/meminfo).
func totalRAM() uint64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	return meminfoTotal(string(b))
}
