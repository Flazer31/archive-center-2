package main

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/packageupdate"
	"archivecenter2/goservice/internal/serve"
	"archivecenter2/goservice/internal/store"
	"archivecenter2/goservice/internal/updateapi"
)

func TestMain(m *testing.M) {
	if os.Getenv("AC2_TEST_MIGRATION_HANG") == "1" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	if os.Getenv("AC2_TEST_UPDATE_CHILD") == "1" {
		if len(os.Args) > 1 && os.Args[1] == "run" {
			os.Exit(run(os.Args[1:]))
		}
		os.Exit(runUpdateChild())
	}
	os.Exit(m.Run())
}

func TestR2SupervisorStopsAfterAdoptionRollback(t *testing.T) {
	root := t.TempDir()
	updates := filepath.Join(root, ".updates")
	if err := os.MkdirAll(updates, 0700); err != nil {
		t.Fatal(err)
	}
	state := packageupdate.State{
		ContractVersion: packageupdate.StateContract, Status: "rolled_back",
		CurrentVersion: "2.0.0", Adoption: true,
		DB: packageupdate.DBCheckpoint{HasBackup: true, MigrationStarted: true, MigrationFailed: true},
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(updates, "update-state.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := runBackend(context.Background(), root, filepath.Join(root, "data"), "", nil, nil); !errors.Is(err, packageupdate.ErrAdoptionRolledBack) {
		t.Fatalf("supervisor did not stop: %v", err)
	}
}

func TestR3MigrationHookTimeout(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	name := "ac2"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), raw, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AC2_TEST_MIGRATION_HANG", "1")
	hooks := managedDBHooks{root: root, args: []string{"-port", "12345"}, timeout: 200 * time.Millisecond}
	start := time.Now()
	err = hooks.Migrate(packageupdate.DBCheckpoint{DataDir: root, TargetDir: root, OldVersion: "1.11.0", NewVersion: "2.0.0", HasBackup: true})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("migration timeout: %v elapsed=%v", err, time.Since(start))
	}
}

func TestR3SupervisorRetriesFreshAdoption(t *testing.T) {
	root, data := t.TempDir(), t.TempDir()
	name := "bin/ac2"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	writeLauncherFixture(t, filepath.Join(root, name), string(raw))
	writeLauncherFixture(t, filepath.Join(root, "build.txt"), "2.0.0")
	writeLauncherFixture(t, filepath.Join(data, "token.txt"), "test-token")
	if err := packageupdate.WritePackageManifest(root, "2.0.0", []string{name, "build.txt"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AC2_TEST_UPDATE_CHILD", "1")
	t.Setenv(store.FreshDBOwnerEnv, "inherited-owner")
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	_, port, err := net.SplitHostPort(busy.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-data", data, "-port", port, "-listen", "127.0.0.1"}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := runBackend(ctx, root, data, "", args, nil); err == nil || errors.Is(err, packageupdate.ErrAdoptionRolledBack) {
		t.Fatalf("transient startup error: %v", err)
	}
	state, err := packageupdate.Status(root)
	if err != nil || state.Status != "rolled_back" {
		t.Fatalf("rollback: %+v %v", state, err)
	}
	busy.Close()
	if err := runBackend(ctx, root, data, "", args, nil); err != nil {
		t.Fatalf("fresh retry: %v", err)
	}
	state, err = packageupdate.Status(root)
	if err != nil || state.Status != "committed" {
		t.Fatalf("retry commit: %+v %v", state, err)
	}
}

func TestWindowsLauncherContinuationSurvivesReplacement(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires cmd.exe")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	startLog := filepath.Join(root, "startup.log")
	copyLauncherScript(t, root, "start.cmd")
	writeLauncherFixture(t, filepath.Join(bin, "start.ps1"), `
$path = Join-Path $PSScriptRoot 'start.cmd'
Move-Item -LiteralPath $path -Destination ($path + '.previous') -ErrorAction Stop
[IO.File]::WriteAllLines($path, @('@echo off', 'exit /b 99'))
exit 23
`)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "cmd.exe", "/d", "/c", "chcp 65001 >nul && bin\\start.cmd")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "AC2_START_CONSOLE=1", "AC2_SCRIPT_DIR="+bin+"\\", "AC2_START_LOG="+startLog)
	output, err := cmd.CombinedOutput()
	if exitCode(err) != 23 {
		t.Fatalf("launcher lost its parked continuation: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(bin, "start.cmd.previous")); err != nil {
		t.Fatalf("the fixture did not replace the running script: %v", err)
	}
	recorded, err := os.ReadFile(startLog)
	if err != nil || !strings.Contains(string(recorded), "종료 코드: 23") || !strings.Contains(string(recorded), "아무 키나 누르세요.") {
		t.Fatalf("missing failure and pause messages in the startup log: %v\n%s", err, recorded)
	}
}

func TestSecondLauncherCannotInspectOrRecoverWhileFirstOwnsLock(t *testing.T) {
	root := t.TempDir()
	unlock, err := packageupdate.LockLauncher(root)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	pending := filepath.Join(root, ".updates", "pending-update.json")
	const fixture = "invalid pending file for the recovery test"
	if err := os.WriteFile(pending, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := supervise(root, nil, nil); err == nil || err.Error() != "다른 업데이트 준비 또는 복구 작업이 진행 중입니다. 잠시 뒤 다시 시도해 주세요." {
		t.Fatalf("second supervisor was not refused by the lock: %v", err)
	}
	for _, action := range []string{"prepare-runner", "apply-pending", "commit", "rollback"} {
		if status := run([]string{action, "--root", root}); status != 1 {
			t.Errorf("%s returned %d during active recovery", action, status)
		}
	}
	raw, err := os.ReadFile(pending)
	if err != nil || string(raw) != fixture {
		t.Fatalf("pending state changed during the first launch: %v", err)
	}
}

func TestSecondLauncherLeavesStagedUpdateForRunningBackend(t *testing.T) {
	for _, tc := range []struct {
		name string
		lock func(string) (func(), error)
	}{
		{"supervisor_running", packageupdate.LockLauncherShared},
		{"supervisor_dead", packageupdate.LockBackendShared},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertLauncherLeavesStagedUpdate(t, tc.lock)
		})
	}
}

func assertLauncherLeavesStagedUpdate(t *testing.T, lock func(string) (func(), error)) {
	t.Helper()
	root := t.TempDir()
	unlock, err := lock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	name := "ac2"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	backend := filepath.Join(root, "bin", name)
	// With no mutation and the first shared lock held, the second launcher
	// should reach the backend exec call. Leave the executable absent here.
	var startErr *os.PathError
	if err := supervise(root, nil, nil); !errors.As(err, &startErr) || startErr.Path != backend || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second launcher did not reach backend startup: %v", err)
	}

	const installed = "running backend binary"
	writeLauncherFixture(t, backend, installed)
	pending := filepath.Join(root, ".updates", "pending-update.json")
	raw, err := json.Marshal(packageupdate.Pending{
		ContractVersion: packageupdate.PendingContract,
		CurrentVersion:  "1.0.0",
		TargetVersion:   "1.0.1",
		AssetPath:       ".updates/candidate.zip",
	})
	if err != nil {
		t.Fatal(err)
	}
	writeLauncherFixture(t, pending, string(raw))

	const busy = "실행 중인 Archive Center 2가 있어 지금은 업데이트를 적용할 수 없습니다. 실행 중인 창에서 업데이트를 마치거나 종료한 뒤 다시 시도해 주세요."
	if err := supervise(root, nil, nil); err == nil || err.Error() != busy {
		t.Fatalf("staged update did not report the running backend: %v", err)
	}
	for path, want := range map[string]string{backend: installed, pending: string(raw)} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s changed: %q, %v", path, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".updates", "update-state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second launcher wrote an update journal: %v", err)
	}
}

func TestInAppUpdateHandsBackendLockToReplacement(t *testing.T) {
	exerciseSupervisorUpdate(t, "", "1", "2")
}

func TestLegacy111SupervisorCommitsCompatibleBridge(t *testing.T) {
	legacy := os.Getenv("AC2_LEGACY_RUNNER")
	if legacy == "" {
		t.Skip("set AC2_LEGACY_RUNNER to the 1.11.0 updater binary")
	}
	exerciseSupervisorUpdate(t, legacy, "1.11.0", "2.0.0")
}

func exerciseSupervisorUpdate(t *testing.T, legacy, oldVersion, newVersion string) {
	t.Helper()
	root, data, candidate := t.TempDir(), t.TempDir(), t.TempDir()
	name := "bin/ac2"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	writeLauncherFixture(t, filepath.Join(root, name), string(binary))
	writeLauncherFixture(t, filepath.Join(root, "build.txt"), oldVersion)
	if err := packageupdate.WritePackageManifest(root, oldVersion, []string{name, "build.txt"}); err != nil {
		t.Fatal(err)
	}
	// The executable doubles as a fixture on both OSes. The candidate's
	// version file tells the replacement which version to report.
	writeLauncherFixture(t, filepath.Join(candidate, name), string(binary))
	writeLauncherFixture(t, filepath.Join(candidate, "build.txt"), newVersion)
	releaseStatus := packageupdate.PackageReleaseStatusName
	writeLauncherFixture(t, filepath.Join(candidate, releaseStatus), fmt.Sprintf(
		`{"contract_version":%q,"target_version":%q,"release_ready":true}`, packageupdate.PackageReleaseStatusContract, newVersion))
	managed := []string{name, "build.txt", releaseStatus}
	if err := packageupdate.WritePackageManifest(candidate, newVersion, managed); err != nil {
		t.Fatal(err)
	}
	const asset = ".updates/candidate.zip"
	archive := filepath.Join(root, asset)
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z := zip.NewWriter(f)
	for _, path := range append(managed, packageupdate.ManifestName) {
		w, err := z.CreateHeader(&zip.FileHeader{Name: filepath.ToSlash(path), Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(filepath.Join(candidate, path))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(packageupdate.Pending{
		ContractVersion: packageupdate.PendingContract, CurrentVersion: oldVersion, TargetVersion: newVersion,
		AssetPath: asset, RequiredFiles: managed,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeLauncherFixture(t, filepath.Join(root, ".updates", "queued.json"), string(raw))
	writeLauncherFixture(t, filepath.Join(data, "token.txt"), "test-token")
	writeLauncherFixture(t, filepath.Join(data, "db.fixture"), "v19")

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(l.Addr().String())
	l.Close()
	if err != nil {
		t.Fatal(err)
	}
	runner := filepath.Join(root, ".updates", "runner", "ac2-fixture", filepath.Base(executable))
	if legacy != "" {
		binary, err = os.ReadFile(legacy)
		if err != nil {
			t.Fatal(err)
		}
	}
	writeLauncherFixture(t, runner, string(binary))
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, runner, "run", "--root", root, "--", "-data", data, "-port", port, "-listen", "127.0.0.1")
	cmd.Env = append(os.Environ(), "AC2_TEST_UPDATE_CHILD=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("supervisor: %v\n%s", err, output)
	}
	state, err := packageupdate.Status(root)
	if err != nil || state.Status != "committed" || state.CurrentVersion != newVersion {
		t.Fatalf("replacement was not committed: %+v, %v", state, err)
	}
	if body, err := os.ReadFile(filepath.Join(data, "db.fixture")); err != nil || string(body) != "v19" {
		t.Fatalf("compatibility handoff touched DB: %q %v", body, err)
	}
	if legacy != "" {
		if err := packageupdate.AdoptVersionLayout(root); err != nil {
			t.Fatal(err)
		}
		if versionRoot, err := packageupdate.ActiveVersionRoot(root); err != nil || versionRoot != filepath.Join(root, "versions", newVersion) {
			t.Fatalf("handoff pointer %s %v", versionRoot, err)
		}
	}
}

func runUpdateChild() int {
	run := func() (int, error) {
		root, err := os.Getwd()
		if err != nil {
			return 1, err
		}
		unlock, err := packageupdate.LockBackendShared(root)
		if err != nil {
			return 1, err
		}
		defer unlock()
		version, err := os.ReadFile(filepath.Join(root, "build.txt"))
		if err != nil {
			return 1, err
		}
		if string(version) == "1" || string(version) == "1.11.0" {
			updates := filepath.Join(root, ".updates")
			err := os.Rename(filepath.Join(updates, "queued.json"), filepath.Join(updates, "pending-update.json"))
			return updateapi.ApplyExitCode, err
		}
		state, err := packageupdate.Status(root)
		if err != nil {
			return 1, err
		}
		if state.HealthRequired && state.DB.Generation == "fresh" {
			if owner := os.Getenv(store.FreshDBOwnerEnv); owner == "" || owner != state.DB.BackupID {
				return 1, errors.New("managed child did not receive fresh transaction ownership")
			}
		}
		addr := "127.0.0.1:" + argumentValue(os.Args[1:], "port", "")
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			return 1, err
		}
		server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ready" {
				fmt.Fprint(w, `{"status":"ready"}`)
				return
			}
			fmt.Fprintf(w, `{"machine_version":%q}`, version)
		})}
		go server.Serve(listener)
		defer server.Close()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			state, err := packageupdate.Status(root)
			if err == nil && state.Status == "committed" {
				return 0, nil
			}
			time.Sleep(20 * time.Millisecond)
		}
		return 1, errors.New("replacement never observed commit")
	}
	code, err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return code
}

func TestReadinessTimeoutUsesGoManagedBoolValues(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		managed bool
	}{
		{nil, false},
		{[]string{"-managed"}, true},
		{[]string{"--managed"}, true},
		{[]string{"-managed=1"}, true},
		{[]string{"--managed=t"}, true},
		{[]string{"-managed=0"}, false},
		{[]string{"--managed=false"}, false},
		{[]string{"-managed", "--managed=F"}, false},
		{[]string{"-managed=false", "--managed=TRUE"}, true},
		{[]string{"--", "-managed"}, false},
	} {
		want := time.Minute
		if tc.managed {
			want = 210 * time.Second
		}
		if got := readinessTimeout(tc.args); got != want {
			t.Errorf("%v: got %v, want %v", tc.args, got, want)
		}
	}
}

func TestWaitReadyPinsDNSCertificateWhenDialingLoopback(t *testing.T) {
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "token.txt"), []byte("fixture-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(observe.TokenHeader) != "fixture-token" {
			t.Error("readiness token missing")
		}
		fmt.Fprint(w, `{"status":"ready","machine_version":"expected"}`)
	}))
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"test.local"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	defer server.Close()
	certPath := filepath.Join(data, "server.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	args := []string{"-managed", "-listen=127.0.0.1", "-port=" + port, "-tls-cert=" + certPath}
	if err := waitReady(ctx, data, args, "expected", make(chan error)); err != nil {
		t.Fatal(err)
	}
	other := httptest.NewTLSServer(http.NotFoundHandler())
	defer other.Close()
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: other.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	done <- nil
	if err := waitReady(ctx, data, args, "expected", done); err == nil {
		t.Fatal("a different TLS leaf was trusted")
	}
}

func TestStopManagedReapsStuckChildBeforeRollback(t *testing.T) {
	if os.Getenv("AC2_TEST_STUCK_MANAGER") == "1" {
		signal.Ignore(os.Interrupt)
		unlock, err := packageupdate.LockBackendShared(".")
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		fmt.Println("ready")
		time.Sleep(time.Minute)
		return
	}
	root := t.TempDir()
	data := t.TempDir() // No backend.pid: the real Windows stop script has nothing to stop.
	if runtime.GOOS == "windows" {
		stop, err := os.ReadFile("../../../bin/stop.ps1")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(root, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "bin", "stop.ps1"), stop, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	updates := filepath.Join(root, ".updates")
	if err := os.Mkdir(updates, 0o700); err != nil {
		t.Fatal(err)
	}
	const journal = `{"contract_version":"ac2.update-state.v1","status":"applied_pending_health","current_version":"1","target_version":"2","journal":[{"path":"candidate-only.bin"}]}`
	if err := os.WriteFile(filepath.Join(updates, "update-state.json"), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(root, "candidate-only.bin")
	if err := os.WriteFile(candidate, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	guard, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(guard, os.Args[0], "-test.run=^TestStopManagedReapsStuckChildBeforeRollback$")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "AC2_TEST_STUCK_MANAGER=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		cancel()
		cmd.Wait()
		t.Fatalf("child readiness %q, %v", line, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if _, err := packageupdate.Rollback(root); !errors.Is(err, packageupdate.ErrBackendBusy) {
		t.Fatalf("rollback while the failed child still owns backend.lock: %v", err)
	}
	oldGrace := managedStopGrace
	managedStopGrace = time.Second
	defer func() { managedStopGrace = oldGrace }()
	start := time.Now()
	stopManaged(context.Background(), root, data, cmd, done, nil)
	if guard.Err() != nil || time.Since(start) < managedStopGrace {
		t.Fatalf("stop did not reap child after grace: elapsed %v, guard %v", time.Since(start), guard.Err())
	}
	if err := <-done; err == nil || cmd.ProcessState == nil {
		t.Fatalf("child completion %v, state %v", err, cmd.ProcessState)
	}
	result, err := packageupdate.Rollback(root)
	if err != nil || result.Status != "rolled_back" {
		t.Fatalf("rollback %+v, %v", result, err)
	}
	if _, err := os.Stat(candidate); !os.IsNotExist(err) {
		t.Fatalf("candidate survived rollback: %v", err)
	}
}

// stopCommandRuns makes stopManaged stop by command, as on Windows, and
// counts the command's runs. The command lets the child exit.
func stopCommandRuns(t *testing.T, wait time.Duration, done chan error) *int {
	t.Helper()
	oldWait, oldByCommand, oldScript := signalStopWait, stopByCommand, runStopScript
	t.Cleanup(func() { signalStopWait, stopByCommand, runStopScript = oldWait, oldByCommand, oldScript })
	runs := 0
	signalStopWait, stopByCommand = wait, true
	runStopScript = func(context.Context, string, string, *startupLog) {
		runs++
		done <- errors.New("ended by the stop command")
	}
	return &runs
}

// Ctrl+C reaches the backend too: it may finish saving, and the stop command,
// which would cut it off, is not needed.
func TestStopManagedLetsASignaledChildFinish(t *testing.T) {
	done := make(chan error, 1)
	runs := stopCommandRuns(t, time.Minute, done)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	exit := errors.New("own exit")
	time.AfterFunc(100*time.Millisecond, func() { done <- exit })
	start := time.Now()
	stopManaged(ctx, "", "", &exec.Cmd{}, done, nil)
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("the stop went on for %v after the child's exit", elapsed)
	}
	if *runs != 0 {
		t.Fatalf("the stop command ran %d times", *runs)
	}
	select {
	case err := <-done:
		if err != exit {
			t.Fatalf("exit %v", err)
		}
	default:
		t.Fatal("the child's exit is lost")
	}
}

func TestStopManagedRunsTheStopCommandAfterTheWait(t *testing.T) {
	done := make(chan error, 1)
	const wait = 200 * time.Millisecond
	runs := stopCommandRuns(t, wait, done)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	stopManaged(ctx, "", "", &exec.Cmd{}, done, nil)
	if elapsed := time.Since(start); elapsed < wait || *runs != 1 || len(done) != 1 {
		t.Fatalf("after %v: %d runs, %d exits", elapsed, *runs, len(done))
	}
}

// A failed update stops a child that got no signal: waiting for it would only
// delay the return to the previous version.
func TestStopManagedDoesNotWaitWithoutASignal(t *testing.T) {
	done := make(chan error, 1)
	runs := stopCommandRuns(t, time.Minute, done)
	start := time.Now()
	stopManaged(context.Background(), "", "", &exec.Cmd{}, done, nil)
	if elapsed := time.Since(start); elapsed > 20*time.Second || *runs != 1 || len(done) != 1 {
		t.Fatalf("after %v: %d runs, %d exits", elapsed, *runs, len(done))
	}
}

// A child started after the Ctrl+C would not have got it and be waited for.
func TestNoChildStartsAfterTheStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	root := t.TempDir() // no backend in it: starting one fails
	if err := runBackend(ctx, root, filepath.Join(root, "data"), "", nil, nil); err != nil {
		t.Fatalf("a backend was started after the stop: %v", err)
	}
}

func TestStopManagedGraceHoldsEveryStep(t *testing.T) {
	const databaseStop = 15 * time.Second // managedStopGrace of cmd/ac2
	if left := managedStopGrace - signalStopWait - databaseStop; left < 10*time.Second {
		t.Fatalf("%v left for the stop command", left)
	}
}

func TestLauncherArgumentsMatchBackendFlagOverrides(t *testing.T) {
	for _, args := range [][]string{
		{"-data", "package-data", "-data", "chosen-data"},
		{"-data=package-data", "--data=chosen-data"},
		nil,
	} {
		flags := flag.NewFlagSet("backend", flag.ContinueOnError)
		data := flags.String("data", "default-data", "")
		if err := flags.Parse(args); err != nil {
			t.Fatal(err)
		}
		if got := argumentValue(args, "data", "default-data"); got != *data {
			t.Fatalf("launcher data %q differs from backend data %q for %v", got, *data, args)
		}
	}
}

func TestProbeUsesTokenReadyAndMachineVersion(t *testing.T) {
	data := t.TempDir()
	const token = "synthetic-runner-token"
	if err := os.WriteFile(filepath.Join(data, "token.txt"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	ready, version, calls := "ready", "2.3.4", []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(observe.TokenHeader) != token {
			t.Error("probe omitted existing access token")
			w.WriteHeader(401)
			return
		}
		calls = append(calls, r.URL.Path)
		if r.URL.Path == "/ready" {
			json.NewEncoder(w).Encode(map[string]any{"status": ready})
			return
		}
		if r.URL.Path == "/version" {
			json.NewEncoder(w).Encode(map[string]any{"version": "display name", "machine_version": version})
			return
		}
		t.Error("unexpected probe route")
		w.WriteHeader(404)
	}))
	defer server.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err := os.WriteFile(filepath.Join(data, "install.json"), []byte(`{"backend_port":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-port", port, "-listen", "all"}
	probe := func() error { return probeReady(context.Background(), server.Client(), data, args, version) }
	if err := probe(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "/ready,/version" {
		t.Fatalf("wrong readiness probes %v", calls)
	}
	if err := probeReady(context.Background(), server.Client(), data, args, "different-machine-version"); err == nil {
		t.Fatal("accepted wrong backend version")
	}
	ready = "not_ready"
	if err := probe(); err == nil {
		t.Fatal("committed a backend that is not ready")
	}
	if err := os.Remove(filepath.Join(data, "token.txt")); err != nil {
		t.Fatal(err)
	}
	before := len(calls)
	if err := probe(); err == nil || len(calls) != before {
		t.Fatal("probe invented a token or sent an unauthenticated request")
	}
}

type probeTransport func(*http.Request) (*http.Response, error)

func (f probeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProbeDefaultsToFixedPortWithoutInstallSettings(t *testing.T) {
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "token.txt"), []byte("synthetic-probe-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	client := &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
		_, port, err := net.SplitHostPort(r.URL.Host)
		if err != nil || port != fmt.Sprint(serve.DefaultPort) || r.Header.Get(observe.TokenHeader) != "synthetic-probe-token" {
			t.Fatal("probe ignored the fixed default port or existing token")
		}
		calls++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ready","machine_version":"synthetic-version"}`))}, nil
	})}
	if err := probeReady(context.Background(), client, data, nil, "synthetic-version"); err != nil || calls != 2 {
		t.Fatalf("fixed-port probe failed: %v (%d calls)", err, calls)
	}
}

func TestWaitReadyObservesExitedManager(t *testing.T) {
	done := make(chan error, 1)
	done <- nil
	if err := waitReady(context.Background(), t.TempDir(), nil, "expected", done); err == nil {
		t.Fatal("accepted exited manager")
	}
	if _, ok := <-done; !ok {
		t.Fatal("lost completion for shutdown owner")
	}
}

func TestResolvedDataArgumentsMatchBackend(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AC2_DATA_DIR", filepath.Join(root, "shared"))
	for _, args := range [][]string{
		nil,
		{"-managed", "-data", "first", "--data=last", "-port", "3123"},
		{"--", "-data", "ignored"},
		{"positional", "-data", "ignored"},
		{"-tls-cert", "-data=certificate-name", "-managed=false"},
	} {
		data, normalized, err := resolveBackendData(root, args)
		if err != nil {
			t.Fatal(err)
		}
		flags := flag.NewFlagSet("backend", flag.ContinueOnError)
		parsed := flags.String("data", "", "")
		flags.Bool("managed", false, "")
		flags.Int("port", 0, "")
		flags.String("tls-cert", "", "")
		if err := flags.Parse(normalized); err != nil {
			t.Fatal(err)
		}
		if *parsed != data {
			t.Fatalf("child data %q differs from probe %q", *parsed, data)
		}
		want := filepath.Join(root, "shared")
		if len(args) > 0 && args[0] == "-managed" {
			want = filepath.Join(root, "last")
		}
		if data != want {
			t.Fatalf("got %q want %q", data, want)
		}
	}
}

func TestSharedPathAcrossPackageRootsDoesNotTouchFiles(t *testing.T) {
	shared := t.TempDir()
	t.Setenv("AC2_DATA_DIR", shared)
	contents := map[string]string{"token.txt": "synthetic-token", "secret.key": "synthetic-key", "install.json": `{"backend_port":3123,"app_password":"synthetic"}`}
	for name, value := range contents {
		if err := os.WriteFile(filepath.Join(shared, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		root := t.TempDir()
		data, _, err := resolveBackendData(root, nil)
		if err != nil || data != shared {
			t.Fatalf("data %q: %v", data, err)
		}
		for name, want := range contents {
			got, err := os.ReadFile(filepath.Join(data, name))
			if err != nil || string(got) != want {
				t.Fatalf("%s changed: %v", name, err)
			}
		}
		if _, err := os.Stat(filepath.Join(root, "data")); !os.IsNotExist(err) {
			t.Fatal("resolver created package data")
		}
	}
}

func TestNormalizedArgumentsPreserveMalformedDataFlag(t *testing.T) {
	t.Setenv("AC2_DATA_DIR", t.TempDir())
	_, args, err := resolveBackendData(t.TempDir(), []string{"-managed", "-data"})
	if err != nil {
		t.Fatal(err)
	}
	flags := flag.NewFlagSet("backend", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.String("data", "", "")
	flags.Bool("managed", false, "")
	if err := flags.Parse(args); err == nil {
		t.Fatal("normalized a missing data value into valid arguments")
	}
}

// The readiness failure names the last probe's reason, so the start log
// shows why the new version was rolled back.
func TestWaitReadyTimeoutNamesLastProbe(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	// no token.txt in the data folder: every probe fails for that reason
	err := waitReady(ctx, t.TempDir(), nil, "expected", done)
	if err == nil || !strings.Contains(err.Error(), "readiness token unavailable") || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("timeout error without the probe reason: %v", err)
	}
}
