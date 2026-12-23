//go:build !windows

package main

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// M-51: a grandchild that keeps stdout/stderr open must not keep the
// launcher waiting. The helper exits; Wait returns within the bounded pipe
// drain, the exit is the helper's own (pipe EOF is not awaited as exit),
// and the left-behind group member is killed.
func TestManagedHelperPipeHolderBoundedWait(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "sh", "-c", "sleep 60 & echo started")
	hideChild(cmd)
	cmd.Cancel = func() error { return killManagedTree(cmd) }
	start := time.Now()
	out, err := cmd.Output()
	elapsed := time.Since(start)
	if err != nil && !helperExitedCleanly(cmd, err) {
		t.Fatalf("helper result: %v", err)
	}
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("expected the bounded drain to end Wait, got %v", err)
	}
	if elapsed > managedPipeDrain+5*time.Second {
		t.Fatalf("Wait took %v with a pipe-holding grandchild", elapsed)
	}
	if !strings.Contains(string(out), "started") {
		t.Fatalf("helper output lost: %q", out)
	}
	if !reapManagedGroup(cmd, 5*time.Second) || managedGroupAlive(cmd) {
		t.Fatal("pipe-holding grandchild left running")
	}
}

// M-51: stopping a managed process whose group ignores SIGTERM and holds
// the output pipe ends in finite time: SIGTERM, then SIGKILL to the group,
// then the reaped exit; no member is left.
func TestManagedStopIgnoringGroupIsBounded(t *testing.T) {
	var out bytes.Buffer
	cmd := exec.Command("sh", "-c", "trap '' TERM; sleep 60 & sleep 60")
	cmd.Stdout, cmd.Stderr = &out, &out
	hideChild(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	time.Sleep(200 * time.Millisecond)
	grace := 500 * time.Millisecond
	start := time.Now()
	exited, _ := stopManagedProcess(cmd, done, grace)
	elapsed := time.Since(start)
	if !exited {
		t.Fatal("stop reported no exit")
	}
	if elapsed > 2*grace+managedPipeDrain+3*time.Second {
		t.Fatalf("stop took %v", elapsed)
	}
	if cmd.ProcessState == nil {
		t.Fatal("exit not reaped")
	}
	if managedGroupAlive(cmd) {
		t.Fatal("group members left after stop")
	}
}

// M-51: the leader honours SIGTERM but a grandchild ignoring it still holds
// stdout. The leader's exit is reported after the bounded drain, and the
// grandchild is then killed.
func TestManagedStopLeaderExitsGrandchildHoldsPipe(t *testing.T) {
	var out bytes.Buffer
	cmd := exec.Command("sh", "-c", "trap 'exit 0' TERM; (trap '' TERM; exec sleep 60) & sleep 60 & wait")
	cmd.Stdout, cmd.Stderr = &out, &out
	hideChild(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	time.Sleep(200 * time.Millisecond)
	grace := 2 * time.Second
	start := time.Now()
	exited, result := stopManagedProcess(cmd, done, grace)
	elapsed := time.Since(start)
	if !exited {
		t.Fatal("stop reported no exit")
	}
	if elapsed > 2*grace+managedPipeDrain+3*time.Second {
		t.Fatalf("stop took %v", elapsed)
	}
	if result != nil && !errors.Is(result, exec.ErrWaitDelay) {
		var exit *exec.ExitError
		if !errors.As(result, &exit) {
			t.Fatalf("unexpected stop result %v", result)
		}
	}
	if managedGroupAlive(cmd) {
		t.Fatal("grandchild holding the pipe left running")
	}
}
