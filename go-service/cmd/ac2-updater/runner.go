package main

// The start scripts run a preserved updater copy. This process is outside the
// managed parent's Job; it waits for that parent's DB shutdown and exit before
// replacing either installed executable.
import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"archivecenter2/goservice/internal/datapath"
	"archivecenter2/goservice/internal/idlemem"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/packageupdate"
	"archivecenter2/goservice/internal/serve"
	"archivecenter2/goservice/internal/store"
	"archivecenter2/goservice/internal/updateapi"
)

func supervise(root string, args []string, book *startupLog) error {
	root, err := packageupdate.ResolveInstallRoot(root)
	if err != nil {
		return err
	}
	data, args, err := resolveBackendData(root, args)
	if err != nil {
		return err
	}
	runner, err := os.Executable()
	if err != nil {
		return err
	}
	unpin, err := packageupdate.PinRunner(root, runner)
	if err != nil {
		return err
	}
	defer unpin()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	for {
		err := runBackend(ctx, root, data, runner, args, book)
		if exitCode(err) != updateapi.ApplyExitCode {
			return err
		}
		// Wait completed after DB shutdown and both install locks were released.
	}
}

func runBackend(ctx context.Context, root, data, runner string, args []string, book *startupLog) error {
	unlock, err := packageupdate.LockLauncherShared(root)
	if err != nil {
		return err
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()

	needsMutation, err := packageupdate.NeedsMutation(root)
	if err != nil {
		return err
	}
	var cmd *exec.Cmd
	var done chan error
	if needsMutation {
		unlock()
		var share func() error
		share, unlock, err = packageupdate.LockLauncherForUpdate(root)
		if packageupdate.IsLauncherBusy(err) {
			return packageupdate.ErrBackendBusy
		}
		if err != nil {
			return err
		}
		state, stateErr := packageupdate.Status(root)
		if stateErr != nil {
			return stateErr
		}
		if state.HealthRequired && state.DataDir != "" {
			data = state.DataDir
			if len(args) >= 2 && args[0] == "-data" {
				args = args[2:]
			}
			args = append([]string{"-data", data}, args...)
		}
		cmd, done, err = launchWithPendingUpdate(ctx, root, data, runner, args, book)
		if err != nil || cmd == nil {
			return err
		}
		if err := share(); err != nil {
			stopManaged(ctx, root, data, cmd, done, book)
			return err
		}
	} else {
		if ctx.Err() != nil {
			return nil // stopped before the child, which would not get the signal
		}
		cmd, done, err = startManaged(root, args, book)
		if err != nil {
			return err
		}
	}
	// From here this process only waits (done is buffered: an exit meanwhile
	// is not missed); supervise comes back here after each child restart.
	if ended, err := idlemem.Wait(ctx.Done(), done, nil); ended != idlemem.Stopped {
		return err
	}
	stopManaged(ctx, root, data, cmd, done, book)
	return nil
}

func launchWithPendingUpdate(ctx context.Context, root, data, runner string, args []string, book *startupLog) (*exec.Cmd, chan error, error) {
	log.Print("[시작] 보류된 업데이트 확인")
	// Apply owns backend.lock only while changing files. The supervisor
	// keeps launcher.lock through the child's startup and health decision.
	hooks := managedDBHooks{root: root, args: args}
	applied, applyErr := packageupdate.ApplyPendingWithDB(root, runner, data, hooks)
	if errors.Is(applyErr, packageupdate.ErrAdoptionRolledBack) {
		return nil, nil, applyErr
	}
	if errors.Is(applyErr, packageupdate.ErrBackendBusy) {
		return nil, nil, applyErr
	}
	if applyErr != nil {
		// ApplyPending already restores journaled files after an apply failure.
		log.Printf("업데이트 적용 실패: %v", applyErr)
		if _, err := packageupdate.RollbackWithDB(root, hooks); err != nil {
			return nil, nil, err
		}
	}
	if !applied.HealthRequired {
		adopted, err := packageupdate.AdoptVersionLayoutWithDB(root, data, hooks)
		if err != nil {
			return nil, nil, err
		}
		if adopted.HealthRequired {
			applied = adopted
		}
	}
	progress := newReadinessProgress()
	var owner string
	var startErr error
	if applied.HealthRequired {
		var state packageupdate.Result
		state, startErr = packageupdate.Status(root)
		if startErr == nil && state.DB.Generation == "fresh" && state.DB.BackupID != "" {
			owner = state.DB.BackupID
		}
	}
	var cmd *exec.Cmd
	var done chan error
	if startErr == nil && ctx.Err() != nil {
		// stopped meanwhile: a child started now would not get that signal
		if !applied.HealthRequired {
			return nil, nil, nil
		}
		startErr = ctx.Err()
	}
	if startErr == nil {
		cmd, done, startErr = startManagedWithOwner(root, args, book, owner, progress)
	}
	if !applied.HealthRequired {
		return cmd, done, startErr
	}

	// The update still owns the journal until the new backend is verified
	// and the package is committed or restored.
	if startErr == nil {
		startErr = waitReady(ctx, data, args, applied.TargetVersion, done, progress)
	}
	if startErr == nil {
		_, startErr = packageupdate.Commit(root)
		if startErr != nil {
			// A cleanup failure can follow a durable commit.
			state, stateErr := packageupdate.Status(root)
			if stateErr == nil && (state.Status == "committed" || state.Status == "committed_cleanup_pending") {
				log.Printf("업데이트 확정 후 정리 보류: %v", startErr)
				startErr = nil
			}
		}
		if startErr == nil {
			log.Printf("업데이트 확정: %s", applied.TargetVersion)
			return cmd, done, nil
		}
	}
	if cmd != nil {
		stopManaged(ctx, root, data, cmd, done, book)
	}
	// Rollback re-acquires backend.lock after the failed child has exited.
	rolledBack, err := packageupdate.RollbackWithDB(root, hooks)
	if err != nil {
		return nil, nil, fmt.Errorf("update failed (%v); rollback: %w", startErr, err)
	}
	if ctx.Err() != nil {
		return nil, nil, nil
	}
	if needed, err := packageupdate.NeedsMutation(root); err != nil {
		return nil, nil, fmt.Errorf("update failed (%v): %w", startErr, err)
	} else if needed {
		// A rolled-back root-compatible package needs adoption on the next launch.
		// Starting it directly would bypass the migration journal.
		return nil, nil, startErr
	}
	log.Printf("새 버전 시작 실패 (%v). 이전 프로그램 복원: %s", startErr, rolledBack.CurrentVersion)
	cmd, done, err = startManaged(root, args, book)
	if err != nil {
		return nil, nil, err
	}
	if err := waitReady(ctx, data, args, rolledBack.CurrentVersion, done); err != nil {
		stopManaged(ctx, root, data, cmd, done, book)
		return nil, nil, fmt.Errorf("restored backend readiness: %w", err)
	}
	log.Print("이전 버전 재시작 확인 완료")
	return cmd, done, nil
}

func startManaged(root string, args []string, book *startupLog, progress ...*readinessProgress) (*exec.Cmd, chan error, error) {
	return startManagedWithOwner(root, args, book, "", progress...)
}

func startManagedWithOwner(root string, args []string, book *startupLog, owner string, progress ...*readinessProgress) (*exec.Cmd, chan error, error) {
	log.Print("[시작] 백엔드 실행")
	name := "ac2"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	active, err := packageupdate.ActiveVersionRoot(root)
	if err != nil {
		return nil, nil, err
	}
	// first, so that a "--" or a word in args does not end the flags before it
	cmd := exec.Command(filepath.Join(active, "bin", name), append([]string{"-update-managed"}, args...)...)
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir = root
	cmd.Env = append(cmd.Environ(), store.FreshDBOwnerEnv+"="+owner)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if book != nil {
		cmd.Stdout, cmd.Stderr = book.out, book.err
	}
	if len(progress) != 0 {
		cmd.Stdout = progress[0].observe(cmd.Stdout)
		cmd.Stderr = progress[0].observe(cmd.Stderr)
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	return cmd, done, nil
}

var (
	// managedStopGrace holds the backend's own stop (up to 15 seconds), the
	// manager's 15-second SQL shutdown and the normal stop command.
	managedStopGrace = 45 * time.Second
	// signalStopWait is how long a child that got the user's Ctrl+C itself may
	// save and exit before the stop command ends its backend: as long as the
	// manager waits for the backend.
	signalStopWait = 15 * time.Second
	// stopByCommand: Windows has no signal to send to the child.
	stopByCommand = runtime.GOOS == "windows"
	runStopScript = stopScript // replaced by tests
)

// stopScript uses the existing normal stop owner: only the installation's
// backend exits; its managed parent remains alive to shut down MariaDB.
func stopScript(ctx context.Context, root, data string, book *startupLog) {
	stop := exec.CommandContext(ctx, "powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", filepath.Join(root, "bin", "stop.ps1"), "-Data", data)
	stop.Stdout, stop.Stderr = os.Stdout, os.Stderr
	if book != nil {
		stop.Stdout, stop.Stderr = book.out, book.err
	}
	_ = stop.Run()
}

// stopManaged ends the child and waits for its exit, which stays in done. ctx
// ends with a console signal (Ctrl+C in the start window), which reaches the
// child as well; while ctx still runs (a failed update) nothing asked the
// child to stop yet.
func stopManaged(ctx context.Context, root, data string, cmd *exec.Cmd, done chan error, book *startupLog) {
	select {
	case err := <-done:
		done <- err
		return
	default:
	}
	grace, cancel := context.WithTimeout(context.Background(), managedStopGrace)
	defer cancel()
	if stopByCommand {
		if ctx.Err() != nil {
			wait := time.NewTimer(signalStopWait)
			defer wait.Stop()
			select {
			case err := <-done:
				done <- err
				return
			case <-wait.C:
			}
		}
		runStopScript(grace, root, data, book)
	} else {
		_ = cmd.Process.Signal(os.Interrupt)
	}
	select {
	case err := <-done:
		done <- err
	case <-grace.Done():
		_ = cmd.Process.Kill()
		err := <-done
		done <- err
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		return exited.ExitCode()
	}
	return -1
}

// backendFlag reads one backend argument as Go's flag package does. ok is
// false where the flags end ("--", "-" or a word). Without "=" the flag's
// value is the next argument, except a bool's (backendBools).
func backendFlag(arg string) (key, value string, equal, ok bool) {
	if arg == "--" || arg == "-" || !strings.HasPrefix(arg, "-") {
		return "", "", false, false
	}
	key, value, equal = strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
	return key, value, equal, true
}

// backendBools are the backend's bool flags (cmd/ac2 main).
var backendBools = map[string]bool{"managed": true, "update-managed": true, "migration-only": true}

// argumentValue is the value the backend gets for a flag that takes one: the
// last one given before the flags end.
func argumentValue(args []string, name, fallback string) string {
	for i := 0; i < len(args); i++ {
		key, value, equal, ok := backendFlag(args[i])
		if !ok {
			break
		}
		if !equal {
			if backendBools[key] {
				continue
			}
			i++
			if i == len(args) {
				break
			}
			value = args[i]
		}
		if key == name {
			fallback = value
		}
	}
	return fallback
}

func readinessTimeout(args []string) time.Duration {
	managed := false
	for i := 0; i < len(args); i++ {
		key, value, equal, ok := backendFlag(args[i])
		if !ok {
			break
		}
		if key == "managed" {
			managed = true
			if equal {
				managed, _ = strconv.ParseBool(value)
			}
		} else if !equal && !backendBools[key] {
			i++ // its value
		}
	}
	if managed {
		return 210 * time.Second
	}
	return time.Minute
}

func waitReady(ctx context.Context, data string, args []string, expected string, done chan error, progress ...*readinessProgress) error {
	return waitReadyWithStall(ctx, data, args, expected, done, readinessTimeout(args), progress...)
}

func waitReadyWithStall(ctx context.Context, data string, args []string, expected string, done chan error, stall time.Duration, progress ...*readinessProgress) error {
	lastProgress := time.Now()
	var observed uint64
	var lastErr error

	client := &http.Client{
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	cert := argumentValue(args, "tls-cert", "")
	if cert != "" {
		certPEM, err := os.ReadFile(cert)
		if err != nil {
			return err
		}
		var leaf *pem.Block
		for len(certPEM) != 0 {
			leaf, certPEM = pem.Decode(certPEM)
			if leaf == nil || leaf.Type == "CERTIFICATE" {
				break
			}
		}
		if leaf == nil {
			return errors.New("readiness TLS certificate has no PEM certificate")
		}
		certificate, err := x509.ParseCertificate(leaf.Bytes)
		if err != nil {
			return fmt.Errorf("readiness TLS certificate: %w", err)
		}
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{
			// The configured leaf can be DNS-only while this probe dials loopback.
			// Require the exact certificate configured for this backend.
			InsecureSkipVerify: true,
			VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				if len(rawCerts) == 0 || !bytes.Equal(rawCerts[0], certificate.Raw) {
					return errors.New("readiness TLS leaf differs from the configured certificate")
				}
				return nil
			},
		}}
	}
	for {
		if len(progress) != 0 {
			if next := progress[0].sequence(); next != observed {
				observed = next
				lastProgress = time.Now()
			}
		}
		remaining := stall - time.Since(lastProgress)
		if remaining <= 0 {
			return fmt.Errorf("backend readiness timeout: stalled (last probe: %v)", lastErr)
		}
		probeCtx, cancel := context.WithTimeout(ctx, remaining)
		lastErr = probeReady(probeCtx, client, data, args, expected)
		cancel()
		if lastErr == nil {
			select {
			case err := <-done:
				done <- err
				return fmt.Errorf("managed process exited before readiness: %v", err)
			case <-ctx.Done():
				return ctx.Err()
			default:
				return nil
			}
		}
		select {
		case err := <-done:
			done <- err
			return fmt.Errorf("managed process exited before readiness (last probe: %v)", lastErr)
		case <-ctx.Done():
			return fmt.Errorf("backend readiness timeout or launcher stopped (last probe: %v)", lastErr)
		case <-time.After(min(time.Second, remaining)):
		}
	}
}

func probeReady(ctx context.Context, client *http.Client, data string, args []string, expected string) error {
	port, err := strconv.ParseInt(argumentValue(args, "port", strconv.Itoa(serve.DefaultPort)), 0, strconv.IntSize)
	if err != nil {
		return err
	}
	token, err := os.ReadFile(filepath.Join(data, "token.txt"))
	if err != nil {
		return errors.New("readiness token unavailable")
	}
	listen := argumentValue(args, "listen", serve.DefaultListen)
	if strings.TrimSpace(listen) == "" {
		listen = serve.DefaultListen
	}
	host := strings.TrimSpace(strings.Split(listen, ",")[0])
	if host == "all" || host == "0.0.0.0" {
		host = "127.0.0.1"
	} else if host == "::" {
		host = "::1"
	}
	scheme := "http"
	if argumentValue(args, "tls-cert", "") != "" {
		scheme = "https"
	}
	base := scheme + "://" + net.JoinHostPort(host, strconv.FormatInt(port, 10))
	for _, route := range []string{"/ready", "/version"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+route, nil)
		if err != nil {
			return err
		}
		req.Header.Set(observe.TokenHeader, strings.TrimSpace(string(token)))
		resp, err := client.Do(req)
		if err != nil {
			return errors.New("readiness connection unavailable")
		}
		var value struct {
			Status  string `json:"status"`
			Version string `json:"machine_version"`
		}
		err = json.NewDecoder(resp.Body).Decode(&value)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			return errors.New("readiness response unavailable")
		}
		if route == "/ready" && value.Status != "ready" {
			return errors.New("backend not ready")
		}
		if route == "/version" && !packageupdate.SameVersion(value.Version, expected) {
			return errors.New("backend version differs from update target")
		}
	}
	return nil
}

// Resolve once before launching; restarts and probes retain this same path.
// Scan the backend flag prefix with Go flag semantics.
func resolveBackendData(root string, args []string) (string, []string, error) {
	explicit := ""
	kept := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		key, value, equal, ok := backendFlag(arg)
		if !ok {
			kept = append(kept, args[i:]...)
			break
		}
		if key == "data" {
			if !equal {
				if i+1 >= len(args) {
					kept = append(kept, arg)
					continue
				}
				i++
				value = args[i]
			}
			explicit = value
			continue
		}
		kept = append(kept, arg)
		if !equal && !backendBools[key] && i+1 < len(args) {
			i++
			kept = append(kept, args[i])
		}
	}
	data, err := datapath.Resolve(explicit, root)
	if err != nil {
		return "", nil, err
	}
	normalized := append([]string{"-data", data}, kept...)
	return data, normalized, nil
}
