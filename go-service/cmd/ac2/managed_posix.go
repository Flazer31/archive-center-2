//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func privateDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}

func lockInstall(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// hideChild gives a managed helper (MariaDB, install-db) its own process
// group, so its descendants can be signalled and verified as one unit. The
// launcher's signal handler stops it; a terminal Ctrl+C no longer reaches
// the database directly, which keeps the SQL SHUTDOWN path in charge.
func hideChild(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.WaitDelay = managedPipeDrain
}

// killManagedTree is the context-cancel action of an exec.CommandContext
// helper: the whole group, not only the leader a pipe-holding descendant
// would outlive.
func killManagedTree(cmd *exec.Cmd) error { return signalManagedGroup(cmd, syscall.SIGKILL) }

func ownChildren() (func(), error) { return func() {}, nil }

// signalManagedGroup signals the process group led by cmd's process. ESRCH
// (no member left) is not an error.
func signalManagedGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	pid := cmd.Process.Pid
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		err := cmd.Process.Signal(sig)
		if errors.Is(err, os.ErrProcessDone) {
			return nil
		}
		return err
	}
	if err := syscall.Kill(-pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// managedGroupAlive reports whether any member of cmd's own process group is
// still present (zombies of an unreaped leader count as present).
func managedGroupAlive(cmd *exec.Cmd) bool {
	if cmd.Process == nil || cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		return false
	}
	return syscall.Kill(-cmd.Process.Pid, 0) == nil
}

// stopManagedProcess ends a managed helper within a finite time: SIGTERM to
// its group, then SIGKILL after grace, then a bounded wait for the reaped
// exit (done is fed by cmd.Wait, which WaitDelay bounds even when a
// descendant keeps stdout/stderr open). Pipe EOF never counts as exit: the
// result is the leader's Wait result, and remaining group members are
// killed and checked until none is left or the deadline passes.
func stopManagedProcess(cmd *exec.Cmd, done chan error, grace time.Duration) (exited bool, result error) {
	_ = signalManagedGroup(cmd, syscall.SIGTERM)
	select {
	case result = <-done:
		exited = true
	case <-time.After(grace):
	}
	if !exited {
		_ = signalManagedGroup(cmd, syscall.SIGKILL)
		select {
		case result = <-done:
			exited = true
		case <-time.After(grace + managedPipeDrain):
		}
	}
	if !exited {
		return false, errors.New("managed process did not exit after SIGKILL")
	}
	reapManagedGroup(cmd, grace)
	return true, result
}

// reapManagedGroup kills descendants left in the leader's group after the
// leader itself has exited, and waits (bounded) until the group is empty.
func reapManagedGroup(cmd *exec.Cmd, limit time.Duration) bool {
	if !managedGroupAlive(cmd) {
		return true
	}
	_ = signalManagedGroup(cmd, syscall.SIGKILL)
	deadline := time.Now().Add(limit)
	for managedGroupAlive(cmd) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}
