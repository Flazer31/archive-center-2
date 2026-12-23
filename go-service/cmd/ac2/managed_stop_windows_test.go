package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A copy of this test binary stands in for a running backend: with this
// variable it only waits, so stop.ps1 can be pointed at its PID.
func init() {
	if os.Getenv("AC2_STOP_HELPER") == "1" {
		time.Sleep(2 * time.Minute)
		os.Exit(0)
	}
}

func stopFixtureCopy(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
}

type stopHelper struct {
	cmd  *exec.Cmd
	done chan error
}

func startStopHelper(t *testing.T, exe, data string) *stopHelper {
	t.Helper()
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "AC2_STOP_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &stopHelper{cmd: cmd, done: make(chan error, 1)}
	go func() { h.done <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		select {
		case <-h.done:
		case <-time.After(10 * time.Second):
		}
	})
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "backend.pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *stopHelper) exited(within time.Duration) bool {
	select {
	case <-h.done:
		return true
	case <-time.After(within):
		return false
	}
}

// runStopChain runs a cmd file with arguments through cmd.exe, quoting the
// whole command line itself (cmd /s strips only the outer quotes).
func runStopChain(t *testing.T, script string, args ...string) (string, error) {
	t.Helper()
	line := `"` + script + `"`
	for _, a := range args {
		line += ` "` + a + `"`
	}
	cmd := exec.Command(os.Getenv("ComSpec"))
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `/d /s /c "` + line + `"`}
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// M-133: 02_AC2_종료.cmd → bin\stop.cmd → bin\stop.ps1 forwards the data
// option; the custom-data instance stops, the other instance does not, and
// a backend running from root\versions\<ver>\bin\ac2.exe is recognized.
func TestStopScriptCustomDataAndVersionedBackend(t *testing.T) {
	if _, err := exec.LookPath("powershell"); err != nil {
		t.Skip("powershell not available")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "AC2 install")
	stopFixtureCopy(t, filepath.Join("..", "..", "..", "02_AC2_종료.cmd"), filepath.Join(root, "02_AC2_종료.cmd"))
	for _, name := range []string{"stop.cmd", "stop.ps1"} {
		stopFixtureCopy(t, filepath.Join("..", "..", "..", "bin", name), filepath.Join(root, "bin", name))
		stopFixtureCopy(t, filepath.Join("..", "..", "..", "bin", name), filepath.Join(root, "versions", "1.2.0", "bin", name))
	}
	flatExe := filepath.Join(root, "bin", "ac2.exe")
	versionedExe := filepath.Join(root, "versions", "1.2.0", "bin", "ac2.exe")
	stopFixtureCopy(t, self, flatExe)
	stopFixtureCopy(t, self, versionedExe)
	// no ac2-updater.exe: an explicit data option never needs the default lookup

	t.Run("relative_double_dash_via_chain", func(t *testing.T) {
		custom := startStopHelper(t, versionedExe, filepath.Join(root, "custom data"))
		other := startStopHelper(t, flatExe, filepath.Join(root, "other data"))
		out, err := runStopChain(t, filepath.Join(root, "02_AC2_종료.cmd"), "--data", "custom data")
		if err != nil {
			t.Fatalf("stop chain failed: %v\n%s", err, out)
		}
		if !custom.exited(15 * time.Second) {
			t.Fatalf("custom-data versioned backend still running\n%s", out)
		}
		if other.exited(500 * time.Millisecond) {
			t.Fatal("another instance was stopped")
		}
	})
	t.Run("equals_form_from_versioned_script", func(t *testing.T) {
		// relative to the common install root, also from root\versions\<ver>\bin
		flat := startStopHelper(t, flatExe, filepath.Join(root, "equals data"))
		out, err := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File",
			filepath.Join(root, "versions", "1.2.0", "bin", "stop.ps1"), "--data=equals data").CombinedOutput()
		if err != nil {
			t.Fatalf("versioned stop.ps1 failed: %v\n%s", err, out)
		}
		if !flat.exited(15 * time.Second) {
			t.Fatalf("root\\bin backend not stopped from the versioned script\n%s", out)
		}
	})
	t.Run("legacy_Data_absolute", func(t *testing.T) {
		data := filepath.Join(t.TempDir(), "abs data")
		versioned := startStopHelper(t, versionedExe, data)
		out, err := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File",
			filepath.Join(root, "bin", "stop.ps1"), "-Data", data).CombinedOutput()
		if err != nil {
			t.Fatalf("stop.ps1 -Data failed: %v\n%s", err, out)
		}
		if !versioned.exited(15 * time.Second) {
			t.Fatalf("versioned backend not stopped with -Data\n%s", out)
		}
	})
	t.Run("foreign_process_refused", func(t *testing.T) {
		foreignExe := filepath.Join(t.TempDir(), "other install", "bin", "ac2.exe")
		stopFixtureCopy(t, self, foreignExe)
		data := filepath.Join(t.TempDir(), "foreign data")
		foreign := startStopHelper(t, foreignExe, data)
		// UTF-8 console output, so the Korean refusal can be matched
		script := "[Console]::OutputEncoding = [Text.Encoding]::UTF8; & '" + filepath.Join(root, "bin", "stop.ps1") + "' -Data '" + data + "'"
		out, err := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", script).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "이 설치의 백엔드 프로세스가 아닙니다") {
			t.Fatalf("foreign process not refused: %v\n%s", err, out)
		}
		if foreign.exited(500 * time.Millisecond) {
			t.Fatal("a process of another install was stopped")
		}
	})
}
