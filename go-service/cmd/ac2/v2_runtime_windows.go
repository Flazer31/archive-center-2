package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

type processMemoryCounters struct {
	Size, PageFaultCount uint32
	PeakWorkingSet, WorkingSet, QuotaPeakPagedPool, QuotaPagedPool,
	QuotaPeakNonPagedPool, QuotaNonPagedPool, PagefileUsage, PeakPagefileUsage,
	PrivateUsage uintptr
}

var getProcessMemoryInfo = windows.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

func readProcess(pid int) processMemory {
	out := processMemory{PID: pid}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err == nil {
		defer windows.CloseHandle(snap)
		var entry windows.ProcessEntry32
		entry.Size = uint32(unsafe.Sizeof(entry))
		for e := windows.Process32First(snap, &entry); e == nil; e = windows.Process32Next(snap, &entry) {
			if int(entry.ProcessID) == pid {
				out.Parent = int(entry.ParentProcessID)
				out.Name = windows.UTF16ToString(entry.ExeFile[:])
				break
			}
		}
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(pid))
	if err != nil {
		return out
	}
	defer windows.CloseHandle(handle)
	var counters processMemoryCounters
	counters.Size = uint32(unsafe.Sizeof(counters))
	ok, _, _ := getProcessMemoryInfo.Call(uintptr(handle), uintptr(unsafe.Pointer(&counters)), uintptr(counters.Size))
	if ok != 0 {
		ws, private := uint64(counters.WorkingSet), uint64(counters.PrivateUsage)
		out.WorkingSet, out.Private = &ws, &private
	}
	return out
}
