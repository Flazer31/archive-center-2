package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"archivecenter2/goservice/internal/secret"
	"golang.org/x/sys/windows"
)

func privateDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + u.User.Sid.String() + ")(A;OICI;FA;;;SY)")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

func lockInstall(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err = secret.Restrict(path); err != nil {
		f.Close()
		return nil, err
	}
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

func hideChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	// A descendant holding an output pipe cannot keep Wait open forever.
	cmd.WaitDelay = managedPipeDrain
}

// stopManagedProcess on Windows: the job object owns descendants, so the
// process itself is terminated and its reaped exit is awaited for a finite
// time (WaitDelay bounds any pipe a descendant still holds).
func stopManagedProcess(cmd *exec.Cmd, done chan error, grace time.Duration) (exited bool, result error) {
	_ = cmd.Process.Kill()
	select {
	case result = <-done:
		return true, result
	case <-time.After(grace + managedPipeDrain):
		return false, errors.New("managed process did not exit after termination")
	}
}

func reapManagedGroup(cmd *exec.Cmd, limit time.Duration) bool { return true }

// killManagedTree: descendants belong to the launcher's job object.
func killManagedTree(cmd *exec.Cmd) error { return cmd.Process.Kill() }

// Descendants inherit this job. Closing the start window cannot orphan the
// package's DB/backend; ordinary termination uses SQL SHUTDOWN first.
func ownChildren() (func(), error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, windows.CurrentProcess())
	}
	if err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	// Do not explicitly close the job here: this process is itself in it.
	// Windows closes the handle at process exit, after deferred DB shutdown.
	return func() {}, nil
}
