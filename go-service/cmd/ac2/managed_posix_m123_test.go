//go:build !windows

package main

import (
	"os/exec"
	"testing"
	"time"
)

func startStopTestChild(t *testing.T, script string) (*exec.Cmd, chan error) {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	time.Sleep(200 * time.Millisecond) // the trap is set
	return cmd, done
}

// M-123: the launcher asks the backend to stop and lets it end by itself.
func TestM123ManagedStopLetsTheBackendFinish(t *testing.T) {
	cmd, done := startStopTestChild(t, "trap 'sleep 0.3; exit 7' TERM; while :; do sleep 0.05; done")
	start := time.Now()
	stopManagedChild(cmd, done, 10*time.Second)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stop took %v", elapsed)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 7 {
		t.Fatalf("the backend did not end by itself: %v", cmd.ProcessState)
	}
}

// M-123: a backend that does not stop is ended after the grace.
func TestM123ManagedStopEndsABackendThatStays(t *testing.T) {
	cmd, done := startStopTestChild(t, "trap '' TERM; while :; do sleep 0.05; done")
	grace := 500 * time.Millisecond
	start := time.Now()
	stopManagedChild(cmd, done, grace)
	if elapsed := time.Since(start); elapsed < grace || elapsed > grace+5*time.Second {
		t.Fatalf("stop took %v", elapsed)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.Success() {
		t.Fatalf("the backend was not ended: %v", cmd.ProcessState)
	}
}
