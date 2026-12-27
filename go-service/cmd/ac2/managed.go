package main

// The package start file uses this launcher. It owns a separate MariaDB
// instance and invokes the same backend, with no credentials in argv.
import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
	"archivecenter2/goservice/internal/idlemem"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/osfile"
	"archivecenter2/goservice/internal/packageupdate"
	"archivecenter2/goservice/internal/secret"
	"archivecenter2/goservice/internal/serve"
	"archivecenter2/goservice/internal/store"
	"github.com/go-sql-driver/mysql"
)

// Release identity and digest come from the official MariaDB archive's
// sha256sums.txt. This is a dependency pin, not memory-selection policy.
const mariaWindowsURL = "https://archive.mariadb.org/mariadb-13.0.2/winx64-packages/mariadb-13.0.2-winx64.zip"
const mariaWindowsSHA = "ba9cefd6674b3f2f7bc67334c05305dc7c919643d76836e10767e70db0b5fb74"

type installConfig struct {
	BackendPort  int    `json:"backend_port"`
	DatabasePort int    `json:"database_port"`
	RootPassword string `json:"root_password"`
	AppPassword  string `json:"app_password"`
	// the managed MariaDB's innodb-buffer-pool-size ("256M"); empty = by RAM
	MariaDBBufferPool string `json:"mariadb_buffer_pool,omitempty"`
}

func freePort(preferred int) (int, error) {
	return freePortExcept(preferred, 0)
}

func freePortExcept(preferred, excluded int) (int, error) {
	if preferred == excluded {
		preferred = 0
	}
	for {
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(preferred)))
		if err != nil {
			if preferred == 0 {
				return 0, err
			}
			preferred = 0
			continue
		}
		defer l.Close()
		port := l.Addr().(*net.TCPAddr).Port
		if port != excluded {
			return port, nil
		}
		// Keep the excluded port bound until the next allocation completes.
		preferred = 0
	}
}

func installSettings(data string, port int) (installConfig, error) {
	name := filepath.Join(data, "install.json")
	var c installConfig
	b, err := os.ReadFile(name)
	if err == nil {
		if err = json.Unmarshal(b, &c); err != nil {
			return c, err
		}
		dbPort, err := freePortExcept(c.DatabasePort, port)
		if err != nil {
			return c, fmt.Errorf("MariaDB 포트 충돌: %d 포트와 대체 포트를 열 수 없습니다: %w", c.DatabasePort, err)
		}
		if c.BackendPort == port && c.DatabasePort == dbPort {
			return c, nil
		}
		c.BackendPort, c.DatabasePort = port, dbPort
		b, err = json.MarshalIndent(c, "", "  ")
		if err == nil {
			err = secret.WriteFile(name, b)
		}
		return c, err
	}
	if !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	c.BackendPort = port
	if c.DatabasePort, err = freePortExcept(0, port); err != nil {
		return c, fmt.Errorf("MariaDB에 사용할 로컬 포트를 열 수 없습니다: %w", err)
	}
	for _, dst := range []*string{&c.RootPassword, &c.AppPassword} {
		b := make([]byte, 32)
		if _, err = rand.Read(b); err != nil {
			return c, err
		}
		*dst = hex.EncodeToString(b)
	}
	b, err = json.MarshalIndent(c, "", "  ")
	if err == nil {
		err = secret.WriteFile(name, b)
	}
	return c, err
}

func (c installConfig) connection(user, password, database string) string {
	v := mysql.NewConfig()
	v.User, v.Passwd, v.DBName = user, password, database
	v.Net, v.Addr = "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(c.DatabasePort))
	v.ParseTime = true
	v.MaxAllowedPacket = 0
	v.Timeout, v.ReadTimeout, v.WriteTimeout = 5*time.Second, 30*time.Second, 30*time.Second
	return v.FormatDSN()
}

func managedMariaDBArgs(port int, data, pool, initSQL, base, socket string) []string {
	args := []string{
		"--no-defaults", "--datadir=" + data, "--bind-address=127.0.0.1",
		"--port=" + strconv.Itoa(port), "--skip-log-bin", "--innodb-buffer-pool-size=" + pool,
		"--loose-aria-pagecache-buffer-size=8M", "--loose-key-buffer-size=4M",
		"--max-connections=80", "--max-allowed-packet=256M", "--init-file=" + initSQL,
	}
	if base != "" {
		args = append(args, "--basedir="+base, "--console")
	}
	if socket != "" {
		args = append(args, "--socket="+socket)
	}
	return args
}

// managedPipeDrain bounds how long Wait keeps reading a helper's output pipes
// after the helper itself exited (a descendant may still hold them open).
const managedPipeDrain = 5 * time.Second

// managedStopGrace is how long a managed process gets after a graceful stop
// signal before it is killed.
const managedStopGrace = 15 * time.Second

// managedModelFlags are the backend's model flags. The launcher forwards each
// one given explicitly on its command line, empty values included, to the
// backend it starts; unset ones keep the backend's own defaults.
var managedModelFlags = []string{"gen-model", "gen-ollama", "gen-think", "gen-retries", "embed-model"}

func explicitModelArgs(fs *flag.FlagSet) []string {
	wanted := map[string]bool{}
	for _, name := range managedModelFlags {
		wanted[name] = true
	}
	var out []string
	fs.Visit(func(f *flag.Flag) {
		if wanted[f.Name] {
			// name=value keeps an explicit empty value and a value starting with "-"
			out = append(out, "-"+f.Name+"="+f.Value.String())
		}
	})
	return out
}

func managedChildArgs(data string, c installConfig, listen, cert, key, updateRepo, updateAPI string, updateAware bool, modelArgs []string) []string {
	childArgs := []string{"-data", data, "-port", strconv.Itoa(c.BackendPort), "-listen", listen}
	childArgs = append(childArgs, "-update-repo", updateRepo, "-update-api", updateAPI)
	if updateAware {
		childArgs = append(childArgs, "-update-managed")
	}
	if cert != "" {
		childArgs = append(childArgs, "-tls-cert", cert, "-tls-key", key)
	}
	return append(childArgs, modelArgs...)
}

// mariaDBNeedsInit reports whether dbData still has to be bootstrapped (the
// same test initializeMariaDB applies); only then is mariadb-install-db needed.
func mariaDBNeedsInit(dbData string) (bool, error) {
	_, err := os.Stat(filepath.Join(dbData, "mysql"))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return false, err
}

// posixMariaDBTools finds the system server and, only for a fresh data
// directory, the bootstrap tool.
func posixMariaDBTools(lookPath func(string) (string, error), needInit bool) (daemon, initTool string, err error) {
	if daemon, err = lookPath("mariadbd"); err != nil {
		return "", "", err
	}
	if needInit {
		if initTool, err = lookPath("mariadb-install-db"); err != nil {
			return "", "", fmt.Errorf("새 DB 데이터 폴더를 만들려면 mariadb-install-db가 필요합니다: %w", err)
		}
	}
	return daemon, initTool, nil
}

func runManaged(dir string, port int, listen, cert, key, updateRepo, updateAPI string, updateAware bool, modelArgs []string, migrationOnly ...bool) (result error) {
	onlyMigration := len(migrationOnly) != 0 && migrationOnly[0]
	stage := "백엔드 포트 확인"
	log.Printf("[시작] 백엔드 포트 %d 확인", port)
	defer func() {
		if result != nil {
			log.Printf("오류: %s에서 멈췄습니다.", stage)
		}
	}()
	if !onlyMigration {
		if err := (serve.Config{Listen: listen, Port: port}).CheckAvailable(); err != nil {
			return err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	root := filepath.Dir(exe)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	data, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	stage = "데이터 폴더·설치 잠금 준비"
	log.Print("[시작] 데이터 폴더·설치 잠금 준비")
	if err = privateDirectory(data); err != nil {
		return err
	}
	unlock, err := lockInstall(filepath.Join(data, "run.lock"))
	if err != nil {
		return fmt.Errorf("이 설치의 시작 창이 이미 열려 있거나 데이터 폴더를 사용할 수 없습니다: %w", err)
	}
	defer unlock()
	cleanupJob, err := ownChildren()
	if err != nil {
		return err
	}
	defer cleanupJob()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stage = "설치 설정 준비"
	log.Print("[시작] 설치 설정 준비")
	c, err := installSettings(data, port)
	if err != nil {
		return fmt.Errorf("설치 설정을 준비하지 못했습니다: %w", err)
	}
	var daemon, initTool, base string
	stage = "MariaDB 준비"
	dbData := filepath.Join(data, "mariadb")
	needInit, err := mariaDBNeedsInit(dbData)
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		base, err = windowsMariaDB(ctx, needInit)
		daemon = filepath.Join(base, "bin", "mariadbd.exe")
		if needInit {
			initTool = filepath.Join(base, "bin", "mariadb-install-db.exe")
		}
	} else {
		log.Print("[1/5] 시스템에 설치된 MariaDB 실행 파일을 확인합니다.")
		daemon, initTool, err = posixMariaDBTools(exec.LookPath, needInit)
		if err == nil {
			// the backend needs MariaDB store.MinimumMariaDB or newer; an older system server
			// is told here, before it is started
			if v := systemMariaDBVersion(ctx, daemon); v != "" && store.CheckMariaDBVersion(v) != nil {
				return errors.New(mariaDBVersionHelp(v))
			}
			log.Print("[2/5] 시스템 MariaDB를 사용합니다. 별도 파일 내려받기·해시 확인은 필요하지 않습니다.")
			log.Print("[3/5] 시스템 MariaDB 준비 완료. 별도 압축 풀기는 필요하지 않습니다.")
		}
	}
	if err != nil {
		return fmt.Errorf("MariaDB를 준비하지 못했습니다. 시작 창의 오류와 인터넷 연결을 확인해 주세요: %w", err)
	}
	log.Print("[4/5] DB 초기화·계정·스키마 준비를 시작합니다.")
	stage = "DB 초기화·계정·스키마 준비"
	if err = initializeMariaDB(ctx, dbData, initTool, c); err != nil {
		return err
	}
	// init-file runs before clients are accepted. Credentials never appear
	// in a command line; both this file and the persisted config are private.
	initSQL := filepath.Join(data, "db-init.sql")
	sqlText := "CREATE DATABASE IF NOT EXISTS ac2 CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;\n" +
		"CREATE USER IF NOT EXISTS 'ac2'@'127.0.0.1' IDENTIFIED BY '" + c.AppPassword + "';\n" +
		"ALTER USER 'ac2'@'127.0.0.1' IDENTIFIED BY '" + c.AppPassword + "';\n" +
		"GRANT ALL PRIVILEGES ON ac2.* TO 'ac2'@'127.0.0.1';\n" +
		"ALTER USER 'root'@'localhost' IDENTIFIED BY '" + c.RootPassword + "';\n" +
		"DELETE FROM mysql.global_priv WHERE User='' OR (User='root' AND Host<>'localhost');\n" +
		"FLUSH PRIVILEGES;\n"
	if err = secret.WriteFile(initSQL, []byte(sqlText)); err != nil {
		return err
	}
	defer os.Remove(initSQL)
	pool, poolSource := resolveMariaDBBufferPool(mariadbBufferPoolFlag, os.Getenv("AC2_MARIADB_BUFFER_POOL"), c.MariaDBBufferPool, defaultMariaDBBufferPool)
	log.Printf("MariaDB innodb-buffer-pool-size=%s (%s)", pool, poolSource)
	var socket string
	if runtime.GOOS != "windows" {
		// UNIX socket paths have a small OS limit; the private TCP listener
		// remains the application's connection on every platform.
		h := sha256.Sum256([]byte(data))
		socket = filepath.Join(os.TempDir(), "ac2-"+hex.EncodeToString(h[:12])+".sock")
		defer os.Remove(socket)
	}
	dbPIDPath, err := createManagedPIDFile(dbData)
	if err != nil {
		return err
	}
	defer os.Remove(dbPIDPath)
	args := append(managedMariaDBArgs(c.DatabasePort, dbData, pool, initSQL, base, socket), "--pid-file="+dbPIDPath)
	logPath := filepath.Join(data, "mariadb.log")
	if err = secret.WriteFile(logPath, nil); err != nil {
		return err
	}
	dbLog, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer dbLog.Close()
	dbCmd := exec.Command(daemon, args...)
	hideChild(dbCmd)
	dbCmd.Stdout, dbCmd.Stderr = dbLog, dbLog
	if err = dbCmd.Start(); err != nil {
		return err
	}
	dbDone := make(chan error, 1)
	go func() { dbDone <- dbCmd.Wait() }()
	admin, err := sql.Open("mysql", c.connection("root", c.RootPassword, ""))
	if err != nil {
		stopManagedProcess(dbCmd, dbDone, managedStopGrace)
		return err
	}
	defer admin.Close()
	verified := false
	defer func() {
		defer func() {
			dbLog.Close()
			finishInstallLog(logPath, c)
		}()
		select {
		case <-dbDone:
			reapManagedGroup(dbCmd, managedStopGrace)
		default:
			if verified {
				shutdown, cancel := context.WithTimeout(context.Background(), managedStopGrace)
				defer cancel()
				if requestManagedDBShutdown(shutdown, admin, dbPIDPath, dbCmd.Process.Pid) == nil {
					select {
					case <-dbDone:
						reapManagedGroup(dbCmd, managedStopGrace)
						return
					case <-shutdown.Done():
					}
				}
			}
			if exited, _ := stopManagedProcess(dbCmd, dbDone, managedStopGrace); !exited {
				if onlyMigration && result == nil {
					result = errors.New("migration database did not shut down")
				}
				log.Printf("MariaDB 프로세스(PID %d)가 종료되지 않았습니다. 작업 관리자에서 확인해 주세요.", dbCmd.Process.Pid)
			}
		}
	}()
	ready, cancelReady := context.WithTimeout(ctx, 3*time.Minute)
	defer cancelReady()
	for {
		conn, err := managedDBConnection(ready, admin, dbPIDPath, dbCmd.Process.Pid)
		if err == nil {
			conn.Close()
			verified = true
			break
		}
		select {
		case e := <-dbDone:
			// Keep one completion for the shutdown owner above.
			dbDone <- e
			if port, err := freePort(c.DatabasePort); err != nil || port != c.DatabasePort {
				return fmt.Errorf("MariaDB 포트 충돌: 127.0.0.1:%d 포트가 이미 사용 중입니다", c.DatabasePort)
			}
			return fmt.Errorf("MariaDB가 시작되지 않았습니다. %s 로그를 확인해 주세요. 처음 실행이 중간에 끊겼다면 data 안 mariadb 폴더를 다른 이름으로 옮긴 뒤 다시 실행해 주세요", logPath)
		case <-ready.Done():
			return errors.New("MariaDB 연결 시간 초과. 시작 창과 data/mariadb.log를 확인해 주세요")
		case <-time.After(300 * time.Millisecond):
		}
	}
	if err = os.Remove(initSQL); err != nil {
		return err
	}
	if err = secret.WriteFile(filepath.Join(data, "mariadb.dsn"), []byte(c.connection("ac2", c.AppPassword, "ac2"))); err != nil {
		return err
	}
	if onlyMigration {
		db, err := store.Open(c.connection("ac2", c.AppPassword, "ac2"))
		if err != nil {
			return err
		}
		if err := db.Close(); err != nil {
			return err
		}
		if err := store.WriteManagedV20Ready(data); err != nil {
			log.Print("Could not write managed schema v20 completion marker")
		}
		return nil
	}
	child := exec.Command(exe, managedChildArgs(data, c, listen, cert, key, updateRepo, updateAPI, updateAware, modelArgs)...)
	stage = "백엔드 연결 준비"
	log.Print("[시작] 백엔드 연결 준비")
	child.Stdout, child.Stderr, child.Stdin = os.Stdout, os.Stderr, os.Stdin
	child.WaitDelay = managedPipeDrain
	if err = child.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	pidPath := filepath.Join(data, "backend.pid")
	if err = secret.WriteFile(pidPath, []byte(strconv.Itoa(child.Process.Pid))); err != nil {
		killManagedChild(child, done)
		return err
	}
	defer os.Remove(pidPath)
	// The database is verified and the backend started: from here this process
	// only waits (both channels are buffered: an exit meanwhile is not missed).
	switch ended, e := idlemem.Wait(ctx.Done(), done, dbDone); ended {
	case idlemem.ChildEnded:
		return e
	case idlemem.DatabaseEnded:
		dbDone <- e
		killManagedChild(child, done)
		return errors.New("MariaDB가 종료되었습니다. 시작 파일로 다시 실행해 주세요")
	default:
		stopManagedChild(child, done, managedStopGrace)
		return nil
	}
}

// stopManagedChild lets the backend finish what it is saving (stopBackend)
// while the DB still runs, and ends it when it has not exited within grace.
// A Ctrl+C in the start window reaches the backend itself; elsewhere than on
// Windows, which has no such signal, it is asked to stop here too.
func stopManagedChild(child *exec.Cmd, done chan error, grace time.Duration) {
	if runtime.GOOS != "windows" {
		_ = child.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-done:
	case <-time.After(grace):
		killManagedChild(child, done)
	}
}

// killManagedChild ends the backend immediately (as before) and waits for its
// reaped exit for a finite time only.
func killManagedChild(child *exec.Cmd, done chan error) {
	_ = child.Process.Kill()
	select {
	case <-done:
	case <-time.After(managedStopGrace + managedPipeDrain):
		log.Printf("백엔드 프로세스(PID %d)의 종료를 확인하지 못했습니다.", child.Process.Pid)
	}
}

func requestManagedDBShutdown(ctx context.Context, admin *sql.DB, pidPath string, pid int) error {
	conn, err := managedDBConnection(ctx, admin, pidPath, pid)
	if err != nil {
		return err
	}
	defer conn.Close()
	// MariaDB can close the connection before acknowledging SHUTDOWN.
	_, _ = conn.ExecContext(ctx, "SHUTDOWN")
	return nil
}

// Verify the specific connection used for shutdown. A replacement listener
// on the same port cannot receive a command on this connection.
func managedDBConnection(ctx context.Context, admin *sql.DB, pidPath string, pid int) (*sql.Conn, error) {
	conn, err := admin.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var reported string
	err = conn.QueryRowContext(ctx, "SELECT @@pid_file").Scan(&reported)
	if err == nil {
		if sameManagedPIDFile(pidPath, reported) {
			b, readErr := os.ReadFile(pidPath)
			if readErr == nil && strings.TrimSpace(string(b)) == strconv.Itoa(pid) {
				return conn, nil
			}
		}
		err = errors.New("MariaDB listener does not match the managed process")
	}
	conn.Close()
	return nil, err
}

func sameManagedPIDFile(expected, reported string) bool {
	if !filepath.IsAbs(expected) || !filepath.IsAbs(reported) {
		return false
	}
	expectedInfo, expectedErr := os.Stat(expected)
	reportedInfo, reportedErr := os.Stat(reported)
	if expectedErr == nil && reportedErr == nil {
		return os.SameFile(expectedInfo, reportedInfo)
	}
	if resolved, err := filepath.EvalSymlinks(expected); err == nil {
		expected = resolved
	}
	if resolved, err := filepath.EvalSymlinks(reported); err == nil {
		reported = resolved
	}
	expected, reported = filepath.Clean(expected), filepath.Clean(reported)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(expected, reported)
	}
	return expected == reported
}

// systemMariaDBVersion is the version "mariadbd --version" reports
// ("mariadbd  Ver 10.11.13-MariaDB-0ubuntu0.24.04.1 for ..." gives
// "10.11.13"); "" when it cannot be read (then the backend still checks).
func systemMariaDBVersion(ctx context.Context, daemon string) string {
	cmd := exec.CommandContext(ctx, daemon, "--no-defaults", "--version") // as it is started
	hideChild(cmd)
	cmd.Cancel = func() error { return killManagedTree(cmd) }
	out, err := cmd.Output()
	reapManagedGroup(cmd, managedStopGrace)
	if err != nil && !helperExitedCleanly(cmd, err) {
		return ""
	}
	return mariaDBVersionIn(string(out))
}

// helperExitedCleanly: the helper itself exited with success and only the
// bounded pipe drain gave up on a descendant that kept the pipe open.
func helperExitedCleanly(cmd *exec.Cmd, err error) bool {
	return errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success()
}

var mariaDBVersionRe = regexp.MustCompile(`(?:^|\s)Ver\s+(\d+\.\d+\.\d+)`) // the server version, not a path

func mariaDBVersionIn(s string) string {
	if m := mariaDBVersionRe.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// databaseOpenHelp is what the start window shows when the backend cannot
// open the database: the credential-free readiness message, and for an old
// server (nothing secret in it) which version it is and what to install.
func databaseOpenHelp(err error) []string {
	lines := []string{observe.DatabaseHelp}
	var old store.VersionError
	if errors.As(err, &old) {
		lines = append(lines, mariaDBVersionHelp(old.Version))
	}
	return lines
}

// mariaDBVersionHelp tells an old MariaDB apart from other connection
// problems, with what to install.
func mariaDBVersionHelp(version string) string {
	return "이 PC의 MariaDB " + version + "은(는) 지원하지 않습니다. AC2는 MariaDB " + store.MinimumMariaDB + " 이상(같은 계열 안에서)이 필요합니다. " +
		"배포판 저장소나 MariaDB 공식 저장소(https://mariadb.org/download/)에서 그 이상을 설치한 뒤 다시 실행해 주세요. " +
		"시스템 MariaDB를 바꾸면 기존에 쓰던 MariaDB 서비스도 함께 바뀌니, 그 DB를 쓰는 다른 프로그램이 있다면 먼저 백업하고 MariaDB의 업그레이드 안내를 확인해 주세요."
}

// createManagedPIDFile makes the managed server's unique PID file inside its
// own data directory (dbData, ready after initializeMariaDB): a confined
// system mariadbd (Linux AppArmor) may write only under its datadir, not the
// parent data folder. The file is closed; the caller removes it.
func createManagedPIDFile(dbData string) (string, error) {
	pidFile, err := os.CreateTemp(dbData, "mariadb-*.pid")
	if err != nil {
		return "", err
	}
	name := pidFile.Name()
	if err = pidFile.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

func initializeMariaDB(ctx context.Context, dbData, initTool string, c installConfig) error {
	if _, err := os.Stat(filepath.Join(dbData, "mysql")); errors.Is(err, os.ErrNotExist) {
		if initTool == "" {
			return errors.New("새 MariaDB 데이터 폴더를 만들 초기화 도구(mariadb-install-db)를 찾지 못했습니다")
		}
		log.Print("[4/5] MariaDB 전용 데이터 폴더를 초기화합니다.")
		// Only a successful bootstrap is published as the final data directory.
		// An interrupted bootstrap leaves this owned sibling for the next run.
		staging := dbData + ".init"
		if err := os.RemoveAll(staging); err != nil {
			return err
		}
		if err := privateDirectory(staging); err != nil {
			return err
		}
		args := []string{"--datadir=" + staging}
		if runtime.GOOS == "windows" {
			args = append(args, "--silent")
		} else {
			args = append([]string{"--no-defaults"}, append(args, "--auth-root-authentication-method=normal", "--skip-test-db")...)
		}
		cmd := exec.CommandContext(ctx, initTool, args...)
		hideChild(cmd)
		cmd.Cancel = func() error { return killManagedTree(cmd) }
		out := &helperOutput{}
		cmd.Stdout, cmd.Stderr = out, out
		e := cmd.Run()
		// a bootstrap server left behind in the tool's group would hold staging
		reapManagedGroup(cmd, managedStopGrace)
		if e != nil && !helperExitedCleanly(cmd, e) {
			message := out.String()
			if strings.TrimSpace(message) == "" {
				message = e.Error()
			}
			return fmt.Errorf("MariaDB 초기화 실패: %s", scrubInstallLog(message, c))
		}
		if owner := strings.TrimSpace(os.Getenv(store.FreshDBOwnerEnv)); owner != "" {
			if err := store.WriteManagedFreshOwner(staging, owner); err != nil {
				return err
			}
		}
		// Earlier versions created the final folder before bootstrapping, so an
		// early failure there left it empty; Windows cannot rename onto it.
		// os.Remove deletes only an empty directory and never removes files.
		if err := os.Remove(dbData); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("MariaDB 데이터 폴더 %s에 이전 파일이 남아 있습니다. 다른 이름으로 옮긴 뒤 다시 실행해 주세요: %w", dbData, err)
		}
		return osfile.Rename(staging, dbData)
	} else if err != nil {
		return err
	} else {
		if err := privateDirectory(dbData); err != nil {
			return err
		}
		log.Print("[4/5] DB 초기화는 이미 준비됨. 계정·스키마를 준비합니다.")
	}
	return nil
}

// helperOutputLimit is the most of a helper's output kept for its error.
const helperOutputLimit = 64 << 10

// helperOutput keeps the end of a helper's combined output.
type helperOutput struct {
	kept []byte
	cut  bool
}

func (o *helperOutput) Write(p []byte) (int, error) {
	o.kept = append(o.kept, p...)
	if len(o.kept) > 2*helperOutputLimit {
		o.kept = o.kept[:copy(o.kept, o.kept[len(o.kept)-helperOutputLimit:])]
		o.cut = true
	}
	return len(p), nil
}

// String starts at a complete line, so a credential is never shown without
// the beginning its masking needs.
func (o *helperOutput) String() string {
	text := string(o.kept)
	if o.cut {
		_, text, _ = strings.Cut(text, "\n")
	}
	return text
}

func scrubInstallLog(s string, c installConfig) string {
	return diagnostics.Redact(s, c.AppPassword, c.RootPassword)
}

// finishInstallLog masks the server log after a run (a bootstrap error may
// quote an SQL statement) and bounds it: the end a report can show stays, as
// much before it goes to one previous file, and a long run's whole log is
// never read into memory. The text is masked before it is cut in two. A log
// within the bound that has nothing to mask is left as it is.
func finishInstallLog(logPath string, c installConfig) {
	raw, cut, err := diagnostics.ReadTail(logPath, 2*diagnostics.TailBytes, c.AppPassword, c.RootPassword)
	if err != nil {
		return
	}
	text := scrubInstallLog(string(raw), c)
	if !cut && len(raw) <= diagnostics.TailBytes && text == string(raw) {
		return
	}
	if text == "" {
		// never an empty log for one that had text
		text = "[너무 긴 값이 있어 이 로그의 마지막 줄은 남기지 않습니다.]\n"
	}
	at := diagnostics.TailStart(text, diagnostics.TailBytes)
	if older := text[:at]; older != "" {
		older = older[diagnostics.TailStart(older, diagnostics.TailBytes):]
		if err := writePreviousInstallLog(logPath+diagnostics.PreviousLogSuffix, older); err != nil {
			log.Printf("MariaDB 로그의 앞부분을 따로 남기지 못했습니다: %v", err)
		}
	}
	secret.WriteFile(logPath, []byte(text[at:]))
}

// writePreviousInstallLog replaces an earlier run's file only: a link or a
// folder of that name stays as it is.
func writePreviousInstallLog(name, text string) error {
	info, err := os.Lstat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s: 일반 파일이 아닙니다", name)
	}
	return secret.WriteFile(name, []byte(text))
}

func downloadProgressText(received, total int64) string {
	const bytesPerMB = 1_000_000
	if total <= 0 {
		return fmt.Sprintf("[1/5] 내려받기: %.1f MB 받음", float64(received)/bytesPerMB)
	}
	return fmt.Sprintf("[1/5] 내려받기: %.1f / %.1f MB (%.1f%%)", float64(received)/bytesPerMB, float64(total)/bytesPerMB, float64(received)/float64(total)*100)
}

type downloadProgress struct {
	received, total int64
	last            time.Time
}

func (p *downloadProgress) Write(b []byte) (int, error) {
	p.received += int64(len(b))
	if time.Since(p.last) >= time.Second {
		p.print()
	}
	return len(b), nil
}

func (p *downloadProgress) print() {
	log.Print(downloadProgressText(p.received, p.total))
	p.last = time.Now()
}

func windowsMariaDB(ctx context.Context, needInit bool) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		profile, homeErr := os.UserHomeDir()
		if homeErr != nil {
			return "", homeErr
		}
		cache = filepath.Join(profile, "AppData", "Local")
	}
	version := strings.TrimSuffix(strings.TrimPrefix(path.Base(mariaWindowsURL), "mariadb-"), "-winx64.zip")
	dest := filepath.Join(cache, "ArchiveCenter2", "runtime", "mariadb", version)
	return prepareWindowsMariaDB(ctx, dest, mariaWindowsURL, mariaWindowsSHA, needInit)
}

// windowsMariaReady: the server is always needed; the bootstrap tool only
// when a new DB data directory is initialized.
func windowsMariaReady(dir string, needInit bool) bool {
	names := []string{"mariadbd.exe"}
	if needInit {
		names = append(names, "mariadb-install-db.exe")
	}
	for _, name := range names {
		if info, err := os.Stat(filepath.Join(dir, "bin", name)); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func prepareWindowsMariaDB(ctx context.Context, dest, downloadURL, digest string, needInit bool) (string, error) {
	runtimeDir := filepath.Dir(dest)
	if windowsMariaReady(dest, needInit) {
		log.Printf("[1/5] 공용 위치의 MariaDB를 사용합니다(%s)", dest)
		log.Print("[2/5] MariaDB 해시 확인: 이미 준비됨.")
		log.Print("[3/5] MariaDB 압축 풀기: 이미 준비됨.")
		return dest, nil
	}
	if _, err := os.Lstat(dest); err == nil {
		log.Printf("[1/5] 공용 위치의 MariaDB(%s)에 새 DB 초기화 도구가 없어 공식 배포본을 다시 받습니다", dest)
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		return "", err
	}
	archive, err := os.CreateTemp(runtimeDir, "mariadb-download-*.zip")
	if err != nil {
		return "", err
	}
	defer os.Remove(archive.Name())
	log.Printf("[1/5] MariaDB를 공용 위치(%s)에 한 번만 내려받습니다", dest)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		archive.Close()
		return "", fmt.Errorf("MariaDB 내려받기 요청을 만들지 못했습니다: %w", err)
	}
	response, err := (&http.Client{Timeout: 20 * time.Minute}).Do(req)
	if err != nil {
		archive.Close()
		return "", fmt.Errorf("MariaDB 내려받기 실패. 인터넷 연결을 확인해 주세요: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		archive.Close()
		return "", fmt.Errorf("MariaDB 내려받기 실패: 서버 응답 HTTP %d", response.StatusCode)
	}
	h := sha256.New()
	progress := &downloadProgress{total: response.ContentLength}
	progress.print()
	_, err = io.Copy(io.MultiWriter(archive, h, progress), response.Body)
	closeErr := archive.Close()
	if err != nil {
		return "", fmt.Errorf("MariaDB 내려받기 실패. 인터넷 연결과 디스크 공간을 확인해 주세요: %w", err)
	}
	if closeErr != nil {
		return "", closeErr
	}
	progress.print()
	log.Print("[2/5] 내려받은 MariaDB 파일의 SHA-256 해시 확인을 시작합니다.")
	if hex.EncodeToString(h.Sum(nil)) != digest {
		return "", errors.New("MariaDB 파일의 SHA-256 해시가 공식 배포본과 다릅니다. 시작 파일로 다시 내려받아 주세요")
	}
	log.Print("[2/5] MariaDB 해시 확인 성공.")
	log.Print("[3/5] MariaDB 압축 풀기를 시작합니다.")
	stage, err := os.MkdirTemp(runtimeDir, "mariadb-extract-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage) // stage is an owned directory under runtimeDir
	if err = extractMariaZip(archive.Name(), stage); err != nil {
		return "", err
	}
	if !windowsMariaReady(stage, needInit) {
		return "", errors.New("내려받은 MariaDB에 필요한 실행 파일(mariadbd/mariadb-install-db)이 없습니다. 시작 파일로 다시 실행해 주세요")
	}
	aside := ""
	if _, existingErr := os.Lstat(dest); existingErr == nil {
		if windowsMariaReady(dest, needInit) {
			// another start finished the shared install meanwhile
			log.Printf("[3/5] 공용 위치의 MariaDB를 사용합니다(%s)", dest)
			return dest, nil
		}
		// An incomplete shared runtime (no bootstrap tool) is set aside, never
		// merged into; a server still running from it keeps it in place.
		if aside, err = os.MkdirTemp(runtimeDir, "mariadb-incomplete-"); err != nil {
			return "", err
		}
		os.Remove(aside)
		if err = osfile.Rename(dest, aside); err != nil {
			return "", fmt.Errorf("공용 MariaDB 폴더 %s에 새 DB 초기화 도구가 없고 교체할 수도 없습니다. 다른 AC2 시작 창을 모두 닫은 뒤 다시 실행해 주세요: %w", dest, err)
		}
	}
	if err = osfile.Rename(stage, dest); err != nil {
		if windowsMariaReady(dest, needInit) {
			log.Printf("[3/5] 공용 위치의 MariaDB를 사용합니다(%s)", dest)
			err = nil
		} else if aside != "" {
			// the earlier runtime goes back for installs that only need the server
			if _, e := os.Lstat(dest); errors.Is(e, os.ErrNotExist) && osfile.Rename(aside, dest) == nil {
				aside = ""
			}
		}
	}
	if aside != "" {
		os.RemoveAll(aside) // aside is an owned directory under runtimeDir
	}
	if err != nil {
		return "", err
	}
	log.Print("[3/5] MariaDB 압축 풀기 완료.")
	return dest, nil
}

// extractMariaZip unpacks the official archive (one top-level release
// directory, stripped) with the shared safe-ZIP policy of package updates:
// entry count and total size limits, exact written bytes, no path outside
// dest, regular files only. On error the caller discards dest.
func extractMariaZip(name, dest string) error {
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return err
	}
	if err := packageupdate.ExtractSafeZIP(name, dest, true); err != nil {
		return fmt.Errorf("MariaDB ZIP을 안전하게 풀지 못했습니다: %w", err)
	}
	return nil
}
