package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
	"archivecenter2/goservice/internal/updateapi"
)

// The two lists are the 2.1.0 route decision, written out: the code is
// checked against them, not the other way round.
var retiredRoutes = strings.Fields(`
	/hud /status /injection
	/host-relay/roles
	/maintenance/reindex /maintenance/reset /hud/retry
	/settings/hud /settings/memory /settings/models /settings/decision /settings/decision/test
	/settings/preprocess /settings/narrative /settings/prompt /settings/publisher-prompt
	/models/presets /models/presets/delete /models/presets/apply
	/memory/list /memory/detail /memory/edit /memory/delete /memory/hold /memory/turn/remake /injection/trace
	/memory/backfill /memory/backfill/cancel /memory/backfill/preview /memory/hypa
	/worldline /worldline/turn
	/chats /chats/compare /chats/delete /chats/copy /chats/move /chats/attach /chats/turns
	/body /body/scan /body/settings /body/person /body/record /body/record/delete
	/names /names/edit /names/merge /names/unmerge /names/merge/preview /names/dedup/preview /names/dedup`)

var keptV2Routes = strings.Fields(`
	/v2/runtime /v2/runtime/retry /v2/deliveries/latest /v2/deliveries/candidates /v2/turn
	/v2/memories /v2/memories/detail /v2/memories/edit /v2/memories/delete /v2/memories/hold
	/v2/memories/turn/remake /v2/memories/trace /v2/memories/graph
	/v2/body /v2/body/settings /v2/body/person /v2/body/record /v2/body/record/delete /v2/body/scan
	/v2/names /v2/names/edit /v2/names/merge /v2/names/unmerge /v2/names/merge/preview /v2/names/dedup /v2/names/dedup/preview
	/v2/chats /v2/chats/compare /v2/chats/delete /v2/chats/copy /v2/chats/move /v2/chats/attach /v2/chats/turns
	/v2/chats/backfill /v2/chats/backfill/preview /v2/chats/backfill/cancel /v2/chats/hypa
	/v2/worldline /v2/worldline/turn
	/v2/settings /v2/settings/capabilities /v2/settings/models /v2/settings/models/test /v2/settings/memory /v2/settings/decision /v2/settings/decision/test
	/v2/settings/preprocess /v2/settings/narrative /v2/settings/prompt /v2/settings/publisher-prompt /v2/settings/hud
	/v2/models/presets /v2/models/presets/apply /v2/models/presets/delete
	/v2/system /v2/system/reindex /v2/system/reset /v2/system/storage /v2/system/storage/cleanup /v2/recovery /v2/recovery/check /v2/recovery/apply /v2/recovery/cleanup`)

// wave3Server registers what the backend serves with a database, in the
// order main does.
func wave3Server(t *testing.T, server *observe.Server, relay *relayBroker, h *hud, maint *maintenance) func(method, path, body, token string) memAnswer {
	t.Helper()
	server.Token = observe.FixedToken("wave3-token")
	registerDatabaseRoutes(server, relay, h, maint)
	root := t.TempDir()
	for route, handler := range updateapi.New(updateapi.Config{Root: root, CurrentVersion: observe.MachineVersion}).Routes() {
		server.Routes[route] = handler
	}
	registerV2System(server, root, maint.db)
	public := server.Public().ServeHTTP
	return func(method, path, body, token string) memAnswer {
		t.Helper()
		return callMem(t, func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(observe.TokenHeader, token)
			public(w, r)
		}, method, path, body)
	}
}

func TestWave3PublicRoutes(t *testing.T) {
	if len(retiredRoutes) != 52 || len(keptV2Routes) != 63 {
		t.Fatalf("route lists: %d retired, %d v2", len(retiredRoutes), len(keptV2Routes))
	}
	server := observe.NewServer(nil)
	server.DatabaseReady = func() error { return errors.New("no database in this test") }
	st, h := &status{}, &hud{}
	maint := &maintenance{mods: &models{}, server: server, status: st}
	call := wave3Server(t, server, newRelayBroker(), h, maint)

	for _, path := range retiredRoutes {
		for _, method := range []string{"GET", "POST"} {
			if a := call(method, path, "{}", "wave3-token"); a.Code != 404 {
				t.Errorf("%s %s is still served: %d %s", method, path, a.Code, a.Raw)
			}
		}
	}
	if a := call("GET", "/status", "", ""); a.Code != 401 {
		t.Errorf("a retired path without a token: %d", a.Code)
	}

	// The operations stay, each under a retired path; all but the four views
	// /v2 builds itself are among them.
	ops := databaseOps(server, h, maint)
	for path, handler := range ops {
		if handler == nil || !slices.Contains(retiredRoutes, path) {
			t.Errorf("operation %s: nil=%t", path, handler == nil)
		}
	}
	for _, path := range retiredRoutes {
		own := slices.Contains([]string{"/hud", "/status", "/injection", "/host-relay/roles"}, path)
		if _, ok := ops[path]; ok == own {
			t.Errorf("operation %s registered=%t", path, ok)
		}
	}
	if maint.clearCold == nil {
		t.Error("the reset does not clear the backfill runs")
	}

	// Nothing else is registered.
	want := append([]string{"/v2/", "/memory/inject", "/host-relay/poll", "/host-relay/complete",
		"/update/status", "/update/check", "/update/apply", "/update/cleanup"}, keptV2Routes...)
	var got []string
	for route := range server.Routes {
		if _, path, ok := strings.Cut(route, " "); ok {
			route = path
		}
		got = append(got, route)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("registered routes:\n got %v\nwant %v", got, want)
	}

	// A method no operation takes is answered by the route itself.
	for _, path := range append([]string{"/memory/inject", "/host-relay/poll", "/host-relay/complete",
		"/update/status", "/update/check", "/update/apply", "/update/cleanup"}, keptV2Routes...) {
		if a := call("DELETE", path, "{}", "wave3-token"); a.Code != 405 {
			t.Errorf("DELETE %s: %d %s", path, a.Code, a.Raw)
		}
	}
	for path, code := range map[string]int{
		"/health": 200, "/ready": 503, "/version": 200, "/observe": 405, "/diagnostics": 200, "/diagnostics/report": 200,
		"/settings/token": 200, "/settings/token/rotate": 405, "/settings/token/check": 405, "/settings/token/claim": 405,
	} {
		if a := call("GET", path, "", "wave3-token"); a.Code != code {
			t.Errorf("GET %s: %d, want %d: %s", path, a.Code, code, a.Raw)
		}
	}
	if a := call("POST", "/v2/system/storage/cleanup", `{"legacy_backups":true}`, ""); a.Code != 401 {
		t.Errorf("cleanup without token: %d %s", a.Code, a.Raw)
	}
	for body, code := range map[string]string{`{"table":"ac16bak_fixture"}`: "invalid_request", `{"legacy_backups":true} {}`: "bad_request"} {
		if a := call("POST", "/v2/system/storage/cleanup", body, "wave3-token"); a.Code != 400 || a.V["code"] != code {
			t.Errorf("invalid cleanup options: %d %s", a.Code, a.Raw)
		}
	}
	if a := call("GET", "/v2/unknown", "", "wave3-token"); a.Code != 404 || a.V["code"] != "not_found" {
		t.Errorf("unknown ViewModel: %d %s", a.Code, a.Raw)
	}
	if a := call("GET", "/v2/deliveries", "", "wave3-token"); a.Code != 404 {
		t.Errorf("removed deliveries alias: %d %s", a.Code, a.Raw)
	}
}

// Without a database the retired paths are as unknown as with one, and what
// needs the database says that it is missing.
func TestWave3NoDatabaseRoutes(t *testing.T) {
	server := observe.NewServer(nil)
	server.Token = observe.FixedToken("wave3-token")
	registerNoDatabaseRoutes(server)
	root := t.TempDir()
	for route, handler := range updateapi.New(updateapi.Config{Root: root, CurrentVersion: observe.MachineVersion}).Routes() {
		server.Routes[route] = handler
	}
	registerV2System(server, root, nil)
	server.DatabaseReady = func() error { return errors.New("database not connected") }
	public := server.Public().ServeHTTP
	call := func(method, path, token string) memAnswer {
		t.Helper()
		return callMem(t, func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(observe.TokenHeader, token)
			public(w, r)
		}, method, path, "{}")
	}
	for _, path := range retiredRoutes {
		for _, method := range []string{"GET", "POST"} {
			if a := call(method, path, "wave3-token"); a.Code != 404 {
				t.Errorf("%s %s without a database: %d %s", method, path, a.Code, a.Raw)
			}
		}
	}
	if a := call("GET", "/status", ""); a.Code != 401 {
		t.Errorf("a retired path without a token: %d", a.Code)
	}
	needs := []string{"/memory/inject", "/host-relay/poll", "/host-relay/complete"}
	for _, path := range keptV2Routes {
		if path != "/v2/system" && !strings.HasPrefix(path, "/v2/recovery") {
			needs = append(needs, path)
		}
	}
	for _, path := range needs {
		if a := call("POST", path, "wave3-token"); a.Code != 503 || a.V["code"] != "database_not_ready" {
			t.Errorf("%s without a database: %d %s", path, a.Code, a.Raw)
		}
	}
	if a := call("GET", "/v2/system", "wave3-token"); a.Code != 200 || a.V["db_ready"] != false {
		t.Errorf("/v2/system without a database: %d %s", a.Code, a.Raw)
	}
	if a := call("GET", "/health", "wave3-token"); a.Code != 200 {
		t.Errorf("/health without a database: %d %s", a.Code, a.Raw)
	}
}

func TestWave3RoutesWorkMariaDB(t *testing.T) {
	h := hudFixture(t, "", 0)
	db := h.db
	// no embedding key: the real /memory/inject must not call a service here
	h.st.mods.envKey = ""
	h.st.mods.apply(store.ModelSettings{}, false)
	if h.st.mods.query() != nil {
		t.Fatal("the fixture would call the embedding service")
	}
	injectionSeed(t, h, "A")
	server := observe.NewServer(store.RawSink{DB: db})
	server.After = h.pipe
	server.DatabaseReady = (store.RawSink{DB: db}).Ready
	h.st.observe = server
	relay := newRelayBroker()
	relay.pollTime = 20 * time.Millisecond
	call := wave3Server(t, server, relay, h, &maintenance{db: db, mods: h.st.mods, worker: h.worker, pipe: h.pipe, server: server, status: h.st})
	expect := func(method, path, body string, code int) memAnswer {
		t.Helper()
		a := call(method, path, body, "wave3-token")
		if a.Code != code {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, a.Code, code, a.Raw)
		}
		return a
	}
	for _, path := range []string{"/health", "/ready", "/version", "/diagnostics", "/diagnostics/report", "/settings/token",
		"/v2/runtime?chat_id=A", "/v2/memories?chat_id=A", "/v2/worldline?chat_id=A", "/v2/chats", "/v2/chats/turns?chat_id=A",
		"/v2/names?chat_id=A", "/v2/body?chat_id=A", "/v2/settings", "/v2/settings/capabilities?provider=openai", "/v2/system"} {
		expect("GET", path, "", 200)
	}
	expect("POST", "/observe", `{"contract":"`+observe.ContractVersion+`","events":[{"boot_id":"w3","seq":1,"hook":"input"}]}`, 200)
	expect("POST", "/memory/inject", `{"chat_id":"A","input":"리나의 약속과 생각"}`, 200)
	expect("GET", "/host-relay/poll?boot_id=w3", "", 204)
	if a := expect("POST", "/host-relay/complete", `{"id":"none","boot_id":"w3","ok":true}`, 200); a.V["accepted"] != false {
		t.Fatalf("unknown host job accepted: %s", a.Raw)
	}

	// A retired write changes nothing; the same write through /v2 does.
	before, _, err := db.MemoryBudgets()
	if err != nil {
		t.Fatal(err)
	}
	expect("POST", "/settings/memory", `{"memory_chars":1234}`, 404)
	if now, _, err := db.MemoryBudgets(); err != nil || now != before {
		t.Fatalf("a retired path wrote: %d -> %d (%v)", before, now, err)
	}
	expect("POST", "/v2/settings/memory", `{"memory_chars":1234}`, 200)
	if now, _, err := db.MemoryBudgets(); err != nil || now != 1234 {
		t.Fatalf("/v2 write: %d (%v)", now, err)
	}

	// The settings that make an earlier delivery stale still count as changes.
	epoch := func() uint64 {
		h.st.requests.mu.Lock()
		defer h.st.requests.mu.Unlock()
		return h.st.requests.settingsEpoch
	}
	for _, path := range []string{"/v2/settings/prompt", "/v2/settings/publisher-prompt", "/v2/settings/narrative", "/v2/settings/preprocess", "/v2/settings/decision", "/v2/models/presets/apply", "/v2/settings/models"} {
		was := epoch()
		call("POST", path, "{}", "wave3-token")
		if now := epoch(); now != was+2 {
			t.Errorf("%s: settings epoch %d -> %d", path, was, now)
		}
	}
}
