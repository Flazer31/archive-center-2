package idlemem

import "syscall"

var setProcessWorkingSetSizeEx = syscall.NewLazyDLL("kernel32.dll").NewProc("SetProcessWorkingSetSizeEx")

// trimWorkingSet asks Windows to drop this process's resident pages; pages
// still in use come back on their next access. A failure is ignored.
func trimWorkingSet() {
	if setProcessWorkingSetSizeEx.Find() != nil {
		return
	}
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return
	}
	_, _, _ = setProcessWorkingSetSizeEx.Call(uintptr(process), ^uintptr(0), ^uintptr(0), 0)
}
