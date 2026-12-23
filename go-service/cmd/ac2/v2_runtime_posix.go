//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

func readProcess(pid int) processMemory {
	out := processMemory{PID: pid}
	if runtime.GOOS == "darwin" {
		raw, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "ppid=,rss=,comm=").Output()
		fields := strings.Fields(string(raw))
		if err == nil && len(fields) >= 3 {
			out.Parent, _ = strconv.Atoi(fields[0])
			if rss, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				rss *= 1024
				out.WorkingSet = &rss
			}
			out.Name = strings.Join(fields[2:], " ")
		}
		return out
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(val)
		if len(f) == 0 {
			continue
		}
		switch key {
		case "Name":
			out.Name = f[0]
		case "PPid":
			out.Parent, _ = strconv.Atoi(f[0])
		case "VmRSS":
			if rss, err := strconv.ParseUint(f[0], 10, 64); err == nil {
				rss *= 1024
				out.WorkingSet = &rss
			}
		}
	}
	raw, err = os.ReadFile(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
	if err == nil {
		var private uint64
		var found bool
		for _, line := range strings.Split(string(raw), "\n") {
			key, val, ok := strings.Cut(line, ":")
			if !ok || (key != "Private_Clean" && key != "Private_Dirty" && key != "Private_Hugetlb") {
				continue
			}
			f := strings.Fields(val)
			if len(f) > 0 {
				if n, err := strconv.ParseUint(f[0], 10, 64); err == nil {
					private += n * 1024
					found = true
				}
			}
		}
		if found {
			out.Private = &private
		}
	}
	return out
}
