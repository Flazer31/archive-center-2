// Command ac2 runs the AC2 backend. It listens on all addresses by default;
// -listen can restrict it to chosen IPs. Every request carries the access token kept in <data>/token.txt
// (made on first start). -tls-cert/-tls-key serve HTTPS.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"

	"archivecenter2/goservice/internal/datapath"
	"archivecenter2/goservice/internal/diagnostics"
	"archivecenter2/goservice/internal/embed"
	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/outbounddns"
	"archivecenter2/goservice/internal/packageupdate"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/secret"
	"archivecenter2/goservice/internal/serve"
	"archivecenter2/goservice/internal/store"
	"archivecenter2/goservice/internal/tlsroots"
	"archivecenter2/goservice/internal/updateapi"
)

// releaseRepo is where a released build looks for newer versions (turn
// the update check on now that releases are on GitHub). Nothing is asked
// of it until the user presses the update check.
const releaseRepo = "Flazer31/archive-center-2"

// updateRepoDefault is the update repository when no -update-repo flag is
// given: AC2_UPDATE_GITHUB_REPO when set ("off" = none), else releaseRepo.
func updateRepoDefault(env string) string {
	if env = strings.TrimSpace(env); env != "" {
		return env
	}
	return releaseRepo
}

func main() {
	os.Exit(runBackend())
}

// databaseOpenErrorLine is the log line for a failed store.Open. DSNs and
// connection errors can contain credentials: the cause is logged with the
// DSN and password hidden, and a DSN that does not parse (its pieces may
// appear in the driver error in forms the full DSN does not match) logs no
// driver error at all.
func databaseOpenErrorLine(dsn string, err error) string {
	cfg, perr := mysql.ParseDSN(dsn)
	if perr != nil {
		return "DB 열기 실패 원인: DB 접속 문자열(DSN) 형식이 올바르지 않습니다 (비밀번호 보호를 위해 상세 오류는 기록하지 않음)"
	}
	secrets := []string{dsn}
	if cfg.Passwd != "" {
		secrets = append(secrets, cfg.Passwd)
	}
	return "DB 열기 실패 원인: " + diagnostics.ErrorSummary(diagnostics.Redact(err.Error(), secrets...))
}

func runBackend() int {
	log.SetOutput(diagnostics.IndentedLog(os.Stderr))
	port := flag.Int("port", serve.DefaultPort, "fixed backend port")
	listen := flag.String("listen", serve.DefaultListen, "comma separated listen IPs, or all (default); 127.0.0.1 for this PC only")
	tlsCert := flag.String("tls-cert", "", "HTTPS certificate file (with -tls-key)")
	tlsKey := flag.String("tls-key", "", "HTTPS key file")
	dataDir := flag.String("data", "", "persistent data directory (default: per-user shared directory)")
	dsn := flag.String("mariadb-dsn", "", "MariaDB DSN for the ac2 database; empty = observation log file only")
	// memory generation until the settings screen saves a critic; empty model = none
	genModel := flag.String("gen-model", "", "Ollama model for memory generation, e.g. deepseek-v4.1-flash:cloud; empty = no generation")
	genURL := flag.String("gen-ollama", "http://127.0.0.1:11434", "Ollama URL for memory generation")
	genThink := flag.String("gen-think", "low", "generation think setting: low|medium|high|true|false")
	genRetries := flag.Int("gen-retries", 3, "model calls a turn gets again after a failed one (waits 1, 5, 30 minutes)")
	// memory vectors (Voyage AI; key from the VOYAGE_API_KEY environment variable); empty = off
	embedModel := flag.String("embed-model", "voyage-context-4", "Voyage model for memory vectors: voyage-context-4 (a turn's memories embedded with the turn as context) or another, e.g. voyage-4-large; empty = no vectors")
	managed := flag.Bool("managed", false, "start the package's own MariaDB and backend together")
	flag.StringVar(&mariadbBufferPoolFlag, "mariadb-buffer-pool", "", "with -managed: MariaDB innodb-buffer-pool-size, e.g. 256M or 1G; empty = AC2_MARIADB_BUFFER_POOL, install.json, else by RAM")
	updateRepo := flag.String("update-repo", updateRepoDefault(os.Getenv("AC2_UPDATE_GITHUB_REPO")), "update repository owner/name; off = do not look for updates")
	updateAPI := flag.String("update-api", os.Getenv("AC2_UPDATE_API_BASE"), "GitHub Releases API base URL")
	updateAware := flag.Bool("update-managed", false, "internal: update-aware package launcher")
	migrationOnly := flag.Bool("migration-only", false, "internal: migrate the backed-up managed database")
	flag.Parse()
	if *updateRepo == "off" {
		*updateRepo = ""
	}
	executable, err := os.Executable()
	if err != nil {
		log.Print(err)
		return 1
	}
	packageRoot := installRootOf(executable)
	var unlockBackend func()
	var migrationData string
	if *migrationOnly {
		state, stateErr := packageupdate.Status(packageRoot)
		if stateErr != nil || state.Status != "migrating" {
			log.Print("database migration requires the updater journal")
			return 1
		}
		migrationData = state.DataDir
	} else {
		unlockBackend, err = lockInstalledBackend(packageRoot, executable, *updateAware)
	}
	if err != nil {
		log.Printf("백엔드 설치 잠금: %v", err)
		return 1
	}
	if *migrationOnly && (!*managed || filepath.Clean(*dataDir) != filepath.Clean(migrationData)) {
		log.Print("database migration data directory does not match the updater journal")
		return 1
	}
	if unlockBackend != nil {
		defer unlockBackend()
	}
	base, err := os.Getwd()
	if *managed {
		base = filepath.Dir(executable)
		err = nil
	}
	if err == nil {
		*dataDir, err = datapath.Resolve(*dataDir, base)
	}
	if err != nil {
		log.Print(err)
		return 1
	}
	log.Printf("데이터 폴더: %s", *dataDir)
	tlsroots.ConfigureTermuxCertFile()
	outbounddns.ConfigureOutboundDNSServers(os.Getenv("AC2_DNS_SERVERS"))
	if *managed {
		if err := runManaged(*dataDir, *port, *listen, *tlsCert, *tlsKey, *updateRepo, *updateAPI, *updateAware, explicitModelArgs(flag.CommandLine), *migrationOnly); err != nil {
			var exited *exec.ExitError
			if errors.As(err, &exited) {
				return exited.ExitCode()
			}
			log.Print(err)
			return 1
		}
		return 0
	}
	cfg := serve.Config{Listen: *listen, Port: *port, TLSCert: *tlsCert, TLSKey: *tlsKey}
	if err := cfg.CheckAvailable(); err != nil {
		log.Print(err)
		return 1
	}
	managedDSN := *dsn == ""
	if managedDSN {
		b, err := os.ReadFile(filepath.Join(*dataDir, "mariadb.dsn"))
		if err == nil {
			*dsn = strings.TrimSpace(string(b))
		} else if !errors.Is(err, os.ErrNotExist) {
			log.Printf("DB 연결 파일을 읽지 못했습니다. 패키지 시작 파일로 다시 실행해 주세요.")
		}
	}

	var server *observe.Server
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	var db *store.DB
	var legacyHealth bool
	var reportModelSecrets func() []string
	if *dsn != "" {
		var err error
		log.Print("[시작] DB 연결·스키마 준비")
		opts := store.OpenOptions{}
		if _, statErr := os.Stat(filepath.Join(packageRoot, ".updates")); !errors.Is(statErr, os.ErrNotExist) {
			pending, handoffErr := packageupdate.LegacyHandoffPending(packageRoot)
			opts.LegacyHandoffPending = pending
			opts.BlockLegacyMigration = handoffErr != nil || *updateAware
		}
		db, err = store.OpenWithOptions(*dsn, opts)
		legacyHealth = opts.LegacyHandoffPending && errors.Is(err, store.ErrLegacyMigrationPending)
		if err != nil {
			log.Print(databaseOpenErrorLine(*dsn, err))
			for _, line := range databaseOpenHelp(err) {
				log.Print(line)
			}
		}
	}
	var startWork func() // the generation worker and the upkeep, once listening
	var parts backendParts
	if db != nil {
		parts.db = db.Close
		defer db.Close() // on an early return; closed again it does nothing
		if managedDSN {
			if err := store.WriteManagedV20Ready(*dataDir); err != nil {
				log.Print("Could not write managed schema v20 completion marker")
			}
		}
		log.Print("[4/5] DB 초기화·계정·스키마 준비 완료.")
		// a dropped reply's raw observations are cleared and old ones deleted
		// in the background, a few at a time, until the backend stops (#1);
		// it starts once the backend listens (its first step may build
		// indexes on a large table)
		db.SetAsyncObservationScrub(true)
		upkeep, stopUpkeep := context.WithCancel(context.Background())
		defer stopUpkeep()
		server = observe.NewServer(store.RawSink{DB: db})
		pipe := pipeline.New(db)
		server.After = pipe
		log.Printf("storing in MariaDB")
		// API keys are kept sealed with a key file of the backend's own
		box, err := secret.LoadBox(filepath.Join(*dataDir, "secret.key"))
		if err != nil {
			log.Fatalf("key file: %v", err)
		}
		// the generation worker always runs; it waits while no critic is set
		worker := generate.NewWorker(db, nil, "", 10*time.Minute)
		db.OnScopeLinksInvalidated = worker.Reindex
		relay := newRelayBroker()
		provider.SetHostRelay(relay)
		defer provider.SetHostRelay(nil)
		mods := &models{db: db, box: box, worker: worker, flagEmbed: *embedModel, envKey: os.Getenv("VOYAGE_API_KEY"), flagRetries: *genRetries}
		if *genModel != "" {
			reasoning := *genThink
			switch reasoning {
			case "true":
				reasoning = ""
			case "false":
				reasoning = "off"
			}
			mods.flagCritic = provider.Config{Provider: "ollama", Model: *genModel, URL: *genURL, Reasoning: reasoning}
		}
		saved, err := db.ModelSettings(box)
		if err != nil {
			log.Fatalf("model settings: %v", err)
		}
		mods.apply(saved, false)
		worker.Index = func(ctx context.Context, jobs []int64) error {
			v := mods.indexer()
			if v == nil {
				return nil // no vectors without a key; filled once one is set
			}
			_, err := embed.Index(ctx, db, v, v.SpaceKey(), jobs, 64)
			return err
		}
		st := newStatus(db, mods, worker)
		if err := st.requests.AttachClockFile(filepath.Join(*dataDir, "cache-clock.json")); err != nil {
			log.Printf("cache clock: load: %s", diagnostics.ErrorSummary(err.Error()))
		}
		st.observe = server
		server.ReportSettings = mods.diagnosticSettings
		server.ReportFailures = st.diagnosticFailures
		reportModelSecrets = mods.diagnosticSecrets
		worker.Event = st.workerEvent
		hud := newHUD(db, pipe, worker, st)
		gate := &upkeepGate{}
		maint := &maintenance{db: db, mods: mods, worker: worker, pipe: pipe, server: server, status: st, baseCtx: baseCtx, upkeepGate: gate}
		registerDatabaseRoutes(server, relay, hud, maint)
		pipe.Changed = func(s *lifecycle.Session) { worker.Notify(s.Key, memory.WithPast(s)) }
		pipe.Label = func(key, charName, chatName string) {
			if err := db.SetChatLabel(key, charName, chatName); err != nil {
				log.Printf("chat label %s: %v", key, err)
			}
		}
		// after a restart, every stored chat goes on by itself (turns left to
		// make, kept answers, missing vectors), independently per chat
		if err := worker.Resume(); err != nil {
			log.Printf("memory generation: resume: %v", err)
		}
		// both start once the backend listens: nothing is being saved while a
		// startup error can still end the process
		startWork = func() {
			go worker.Run(context.Background()) // until worker.Stop
			upkeepDone := make(chan struct{})
			go func() {
				defer close(upkeepDone)
				rawUpkeep(upkeep, db, gate)
			}()
			parts.worker = worker.Stop
			parts.upkeep = func(ctx context.Context) error {
				stopUpkeep()
				select {
				case <-upkeepDone:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		server.After = withGeneration{pipe, worker}
		view := mods.view()["critic"].(map[string]any)
		log.Printf("memory generation: %v %v (%v)", view["provider"], view["model"], view["source"])
	} else {
		name := "observations-" + time.Now().Format("20060102-150405") + ".jsonl"
		sink, err := observe.NewFileSink(filepath.Join(*dataDir, "observations"), name)
		if err != nil {
			log.Fatalf("sink: %v", err)
		}
		server = observe.NewServer(sink)
		registerNoDatabaseRoutes(server)
		log.Printf("observation log %s", sink.Path())
	}
	server.DataDirectory = *dataDir
	server.DatabaseConfigured = *dsn != ""
	server.ReportSecrets = func() []string {
		values := []string{*dsn}
		if reportModelSecrets != nil {
			values = append(values, reportModelSecrets()...)
		}
		return values
	}
	server.DatabaseReady = func() error {
		if legacyHealth {
			return store.ProbeLegacyDatabase(*dsn)
		}
		if db == nil {
			return errors.New("database not connected")
		}
		return (store.RawSink{DB: db}).Ready()
	}
	tokenPath := filepath.Join(*dataDir, "token.txt")
	tok, made, err := observe.LoadToken(tokenPath)
	if err != nil {
		log.Fatalf("access token: %v", err)
	}
	server.Token = tok
	shutdown := make(chan int, 1)
	updates := updateapi.Config{Root: packageRoot, Repository: *updateRepo, APIBase: *updateAPI, CurrentVersion: observe.MachineVersion}
	if *updateAware {
		updates.RequestShutdown = func(code int) {
			select {
			case shutdown <- code:
			default:
			}
		}
	}
	for route, handler := range updateapi.New(updates).Routes() {
		server.Routes[route] = handler
	}
	registerV2System(server, packageRoot, db)
	last4, _ := tok.Info()
	if made {
		// shown in plain text this once only, when the token is made
		// (10-28): after this only its end is printed
		log.Printf("새 접속 토큰이 만들어졌습니다. 이 화면에서 한 번만 보여 줍니다. 지금 반드시 복사해 플러그인 설정 → 연결에 넣고, 안전한 곳에 보관하세요:\n\n    %s\n\n(파일: %s)", tok.Value(), tokenPath)
	} else {
		log.Printf("access token: %s (ends with %s)", tokenPath, last4)
	}
	if !tok.Checked() {
		log.Printf("접속 토큰 확인이 꺼져 있습니다: 토큰 없이도 접속됩니다 (설정 → 연결에서 켤 수 있어요)")
	}
	connection, err := cfg.ConnectionInfo()
	if err != nil {
		log.Printf("접속 주소 목록을 읽지 못했습니다: %v", err)
	}
	if !tok.Checked() {
		log.Print("WARNING: token authentication disabled (token.txt.off); CORS allows any origin")
	}
	server.Connection = connection
	addrs, err := cfg.Addrs()
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	if *tlsCert == "" {
		for _, addr := range addrs {
			host, _, _ := net.SplitHostPort(addr)
			if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
				log.Print("WARNING: plain HTTP listener exposes credentials and chat data to non-loopback peers")
				break
			}
		}
	}
	servers, _, errs, err := serve.Start(cfg, server.Public())
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	parts.http = func(ctx context.Context) error {
		cancelBase()
		return stopHTTP(ctx, servers)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	scheme := "http"
	if *tlsCert != "" {
		scheme = "https"
	}
	commit, dirty := observe.BuildMetadata()
	dirtyLabel := ""
	if dirty {
		dirtyLabel = " (dirty)"
	}
	log.Printf("[5/5] %s %s listening on %s (%s) commit=%s%s", observe.ServiceName, observe.ServiceVersion, strings.Join(addrs, ", "), scheme, commit, dirtyLabel)
	log.Printf("[5/5] AC2 시작: DB 연결 후 플러그인에서 연결 시험을 해 주세요. 종료: Ctrl+C 또는 종료 파일. 데이터: %s", *dataDir)
	if connection.LocalURL != "" {
		log.Printf("이 PC: %s", connection.LocalURL)
	}
	log.Print(connection.RemoteHint)
	if runtime.GOOS == "windows" {
		log.Print("Windows에서 처음 시작할 때 방화벽 허용 창이 뜰 수 있어요. 다른 기기에서 연결하려면 허용해 주세요.")
	}
	log.Print("[준비 완료] 백엔드가 실행 중입니다. 위 주소로 플러그인에서 연결 시험을 해 주세요.")
	if startWork != nil {
		startWork()
	}
	// The install lock (unlockBackend) is released by its defer, after the DB
	// is closed.
	select {
	case code := <-shutdown:
		stopBackend(parts, updateStopBounds, log.Printf)
		return code
	case sig := <-signals:
		// a second Ctrl+C ends the process at once; not a SIGTERM, which the
		// launcher sends along with the Ctrl+C the start window gave both
		signal.Reset(os.Interrupt)
		log.Printf("[종료] %v 신호를 받았습니다. 진행 중인 저장을 마치고 종료합니다. 한 번 더 누르면 바로 종료합니다.", sig)
		stopBackend(parts, signalStopBounds, log.Printf)
		return 0
	case err := <-errs:
		log.Print(err)
		stopBackend(parts, signalStopBounds, log.Printf)
		return 1
	}
}

// registerNoDatabaseRoutes answers what needs a database with the missing
// dependency, so a settings screen does not meet a 404. The paths retired in
// 2.1 are unknown (404), as they are with a database.
func registerNoDatabaseRoutes(server *observe.Server) {
	server.Routes = map[string]http.HandlerFunc{
		"/memory/inject":       observe.DatabaseUnavailable,
		"/host-relay/poll":     observe.DatabaseUnavailable,
		"/host-relay/complete": observe.DatabaseUnavailable,
		"/v2/": func(w http.ResponseWriter, r *http.Request) {
			v2Error(w, http.StatusServiceUnavailable, "database_not_ready", observe.DatabaseHelp)
		},
	}
}

// backendParts are the ways to stop what the backend runs; a part it does
// not run is nil.
type backendParts struct {
	http   func(context.Context) error // no request is admitted, those going on end
	worker func(context.Context) error // no generation is admitted, runs going on end
	upkeep func(context.Context) error
	db     func() error
}

// stopBounds are how long each part may take to stop.
type stopBounds struct{ http, worker, upkeep, db time.Duration }

func (b stopBounds) total() time.Duration { return b.http + b.worker + b.upkeep + b.db }

var (
	// a signal, or a listener that failed: in all less than managedStopGrace,
	// the longest a launcher waits for a process it stops
	signalStopBounds = stopBounds{http: 3 * time.Second, worker: 6 * time.Second, upkeep: 2 * time.Second, db: 2 * time.Second}
	// an update or a restart asked over HTTP, whose answer is still being
	// sent: the launcher only waits for the exit
	updateStopBounds = stopBounds{http: 15 * time.Second, worker: 6 * time.Second, upkeep: 2 * time.Second, db: 2 * time.Second}
)

// stopBackend stops the backend's parts one after the other, each user of
// the DB before the DB itself. A part that does not end within its bound is
// logged and left: what it had not saved is rolled back by the DB, and the
// next start goes on from what is stored.
func stopBackend(parts backendParts, bounds stopBounds, logf func(string, ...any)) {
	closeDB := func(ctx context.Context) error {
		done := make(chan error, 1)
		go func() { done <- parts.db() }()
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if parts.db == nil {
		closeDB = nil
	}
	for _, part := range []struct {
		name  string
		bound time.Duration
		stop  func(context.Context) error
	}{
		{"HTTP", bounds.http, parts.http},
		{"memory generation", bounds.worker, parts.worker},
		{"upkeep", bounds.upkeep, parts.upkeep},
		{"DB", bounds.db, closeDB},
	} {
		if part.stop == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), part.bound)
		err := part.stop(ctx)
		cancel()
		if err != nil {
			logf("shutdown: %s: %v", part.name, err)
		}
	}
}

// stopHTTP ends the HTTP servers together: no connection is accepted any
// more, requests going on may finish until ctx ends, and then their
// connections are closed.
func stopHTTP(ctx context.Context, servers []*http.Server) error {
	errs := make([]error, len(servers))
	var wait sync.WaitGroup
	for i, srv := range servers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if errs[i] = srv.Shutdown(ctx); errs[i] != nil {
				srv.Close()
			}
		}()
	}
	wait.Wait()
	return errors.Join(errs...)
}

// installRootOf is the common install root of an installed executable, the
// same for root/bin/ac2 and root/versions/<ver>/bin/ac2, so update locks and
// update routes never split between the two layouts. An executable outside
// a bin folder (a development build) keeps the earlier parent-of-parent root.
func installRootOf(executable string) string {
	// ResolveInstallRoot recognizes the package's own lower-case "bin"
	if filepath.Base(filepath.Dir(executable)) == "bin" {
		if root, err := packageupdate.ResolveInstallRoot(executable); err == nil {
			return root
		}
	}
	return filepath.Dir(filepath.Dir(executable))
}

func lockInstalledBackend(root, executable string, updateAware bool) (func(), error) {
	installed := updateAware
	for _, marker := range []string{packageupdate.ManifestName, ".updates"} {
		if _, err := os.Lstat(filepath.Join(root, marker)); !errors.Is(err, os.ErrNotExist) {
			installed = true
		}
	}
	if !installed && !strings.EqualFold(filepath.Base(filepath.Dir(executable)), "bin") {
		return nil, nil
	}
	unlock, err := packageupdate.LockBackendShared(root)
	if err != nil && !installed && !packageupdate.IsLauncherBusy(err) {
		// A development binary under bin can run from a read-only tree.
		return nil, nil
	}
	return unlock, err
}

// withGeneration adds the generation counts to the lifecycle diagnostics.
type withGeneration struct {
	*pipeline.Pipeline
	w *generate.Worker
}

func (g withGeneration) Diagnostics() map[string]any {
	d := g.Pipeline.Diagnostics()
	for k, v := range g.w.Diagnostics() {
		d[k] = v
	}
	return d
}
