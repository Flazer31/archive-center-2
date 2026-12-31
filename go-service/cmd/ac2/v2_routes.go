package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"archivecenter2/goservice/internal/observe"
)

type v2Response struct {
	Code    int
	Body    bytes.Buffer
	headers http.Header
}

func newV2Response() *v2Response          { return &v2Response{headers: make(http.Header)} }
func (r *v2Response) Header() http.Header { return r.headers }
func (r *v2Response) WriteHeader(code int) {
	if r.Code == 0 {
		r.Code = code
	}
}
func (r *v2Response) Write(p []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.Body.Write(p)
}

// v2FlushResponse buffers like v2Response until the handler flushes: the first
// Flush sends the buffered answer (an error in the v2 envelope), and later
// writes go straight to dst. It has no Unwrap, which would let
// http.ResponseController flush dst past the buffer.
type v2FlushResponse struct {
	*v2Response
	dst     http.ResponseWriter
	flusher http.Flusher
	flushed bool
}

func (r *v2FlushResponse) WriteHeader(code int) {
	if !r.flushed {
		r.v2Response.WriteHeader(code)
	}
}

func (r *v2FlushResponse) Write(p []byte) (int, error) {
	if r.flushed {
		return r.dst.Write(p)
	}
	return r.v2Response.Write(p)
}

func (r *v2FlushResponse) Flush() {
	if !r.flushed {
		r.flushed = true
		v2Finish(r.dst, r.v2Response)
		r.Body.Reset()
	}
	r.flusher.Flush()
}

// ViewModels use existing domain operations for all mutations. The adapter
// supplies stable HTTP errors and the legacy operation's original path.
func v2Route(methods, path string, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(" "+methods+" ", " "+r.Method+" ") {
			v2Error(w, 405, "method_not_allowed", "allowed methods: "+methods)
			return
		}
		req := r.Clone(r.Context())
		req.URL.Path = path
		v2Forward(w, req, handler)
	}
}

func v2Error(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "error", "code": code, "detail": detail})
}

func v2Forward(w http.ResponseWriter, r *http.Request, handler http.HandlerFunc) {
	result := newV2Response()
	// A transport that cannot flush gets the plain buffer, so a handler that
	// needs a flush still sees that it has none.
	if flusher, ok := w.(http.Flusher); ok {
		fr := &v2FlushResponse{v2Response: result, dst: w, flusher: flusher}
		handler(fr, r)
		if fr.flushed {
			return
		}
	} else {
		handler(result, r)
	}
	v2Finish(w, result)
}

// v2Finish sends the buffered answer.
func v2Finish(w http.ResponseWriter, result *v2Response) {
	result.WriteHeader(http.StatusOK)
	if result.Code >= 400 {
		v2ForwardError(w, result)
		return
	}
	for k, values := range result.Header() {
		w.Header()[k] = values
	}
	w.WriteHeader(result.Code)
	_, _ = w.Write(result.Body.Bytes())
}

func v2ForwardError(w http.ResponseWriter, result *v2Response) {
	var e struct {
		Code           string `json:"code"`
		Detail         string `json:"detail"`
		Message        string `json:"message"`
		OriginID       string `json:"origin_id"`
		PacketTooLarge bool   `json:"packet_too_large"`
	}
	_ = json.Unmarshal(result.Body.Bytes(), &e)
	if e.Code == "" {
		e.Code = "request_failed"
	}
	if e.Detail == "" {
		e.Detail = e.Message
	}
	if e.Detail == "" {
		e.Detail = http.StatusText(result.Code)
	}
	out := map[string]any{"status": "error", "code": e.Code, "detail": e.Detail}
	if e.OriginID != "" {
		out["origin_id"] = e.OriginID
	}
	if e.PacketTooLarge {
		out["packet_too_large"] = true
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(result.Code)
	_ = json.NewEncoder(w).Encode(out)
}

// Read an existing public projection, without an additional HTTP request.
func v2Read(r *http.Request, path string, handler http.HandlerFunc) (json.RawMessage, *v2Response) {
	req := r.Clone(r.Context())
	req.Method = http.MethodGet
	req.URL.Path = path
	result := newV2Response()
	handler(result, req)
	result.WriteHeader(http.StatusOK)
	if result.Code >= 400 {
		return nil, result
	}
	return json.RawMessage(result.Body.Bytes()), nil
}

func v2JSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

// databaseOps are the backend's own operations under their original paths.
// The handlers choose an action by these paths, so /v2 passes them on; they
// are not served themselves.
func databaseOps(server *observe.Server, hud *hud, maint *maintenance) map[string]http.HandlerFunc {
	db, pipe, worker, mods, st := maint.db, maint.pipe, maint.worker, maint.mods, maint.status
	decision := decisionHandler(db, mods.box, mods) // one save lock for both paths
	cold, clearCold := backfillHandlers(pipe, worker, db, server)
	maint.clearCold = clearCold // one run list for the paths and the reset
	ops := map[string]http.HandlerFunc{
		"/maintenance/reindex":       maint.reindex,
		"/maintenance/reset":         maint.reset,
		"/hud/retry":                 hud.handler(),
		"/settings/hud":              hud.handler(),
		"/injection/trace":           st.traceHandler(),
		"/settings/memory":           settingsHandler(db),
		"/settings/models":           mods.handler(),
		"/models/presets":            mods.presetsHandler(""),
		"/models/presets/delete":     mods.presetsHandler("delete"),
		"/models/presets/apply":      mods.presetsHandler("apply"),
		"/settings/decision":         decision,
		"/settings/decision/test":    decision,
		"/settings/preprocess":       preprocessHandler(mods),
		"/settings/narrative":        narrativeHandler(mods),
		"/settings/prompt":           promptHandler(db),
		"/settings/publisher-prompt": publisherPromptHandler(db),
		"/memory/backfill":           cold,
		"/memory/backfill/cancel":    cold,
		"/memory/backfill/preview":   cold,
		"/memory/hypa":               hypaHandler(pipe, worker, db, server),
		"/memory/list":               memoriesHandler(pipe, db, worker, st),
		"/memory/detail":             memoriesHandler(pipe, db, worker, st),
		"/memory/edit":               memoriesHandler(pipe, db, worker, st),
		"/memory/delete":             memoriesHandler(pipe, db, worker, st),
		"/memory/hold":               memoriesHandler(pipe, db, worker, st),
		"/worldline":                 worldlineHandler(pipe, db),
		"/worldline/turn":            worldlineHandler(pipe, db),
		"/chats":                     chatsHandler(db),
		"/chats/compare":             chatCompareHandler(db),
		"/chats/delete":              chatOpsHandler(pipe, db, worker, st),
		"/chats/copy":                chatOpsHandler(pipe, db, worker, st),
		"/chats/move":                chatOpsHandler(pipe, db, worker, st),
		"/chats/attach":              attachHandler(pipe, db, worker),
		"/body":                      bodyHandler(pipe, db),
		"/body/scan":                 bodyScanHandler(pipe, db, mods),
		"/body/settings":             bodyHandler(pipe, db),
		"/body/person":               bodyHandler(pipe, db),
		"/body/record":               bodyHandler(pipe, db),
		"/body/record/delete":        bodyHandler(pipe, db),
		"/chats/turns":               turnsHandler(pipe, db, worker, st),
		"/memory/turn/remake":        turnsHandler(pipe, db, worker, st),
		"/names":                     namesHandler(pipe, db, worker),
		"/names/edit":                namesHandler(pipe, db, worker),
		"/names/merge":               namesHandler(pipe, db, worker),
		"/names/unmerge":             namesHandler(pipe, db, worker),
		"/names/merge/preview":       namesPreviewHandler(db),
		"/names/dedup/preview":       namesDedupHandler(pipe, db, worker),
		"/names/dedup":               namesDedupHandler(pipe, db, worker),
	}
	for _, path := range []string{"/settings/models", "/models/presets/apply", "/settings/decision", "/settings/preprocess", "/settings/narrative", "/settings/prompt", "/settings/publisher-prompt"} {
		ops[path] = st.requests.settingsMutation(ops[path])
	}
	return ops
}

// registerDatabaseRoutes sets what is served with a database: the memory and
// host model traffic, and /v2 over the operations above.
func registerDatabaseRoutes(server *observe.Server, relay *relayBroker, hud *hud, maint *maintenance) {
	server.Routes = map[string]http.HandlerFunc{
		"/memory/inject":       injectHandler(server, maint.pipe, maint.db, maint.mods.query, maint.status),
		"/host-relay/poll":     hostRelayAuth(server, relay.pollHandler),
		"/host-relay/complete": hostRelayAuth(server, relay.completeHandler),
	}
	ops := databaseOps(server, hud, maint)
	if maint.db != nil {
		for _, path := range []string{"/memory/list", "/memory/detail"} {
			server.Routes[path] = v2Route("GET", path, ops[path])
		}
	}
	registerV2(server, ops, hud, maint.status, maint)
}

func registerV2(server *observe.Server, ops map[string]http.HandlerFunc, hud *hud, st *status, maint *maintenance) {
	routes := server.Routes
	routes["/v2/system/storage"] = v2Route("GET", "/v2/system/storage", v2Storage(maint.db))
	routes["/v2/system/storage/cleanup"] = v2Route("POST", "/v2/system/storage/cleanup", v2StorageCleanup(maint.db))
	routes["/v2/"] = func(w http.ResponseWriter, r *http.Request) { v2Error(w, 404, "not_found", "unknown ViewModel") }
	aliases := []struct{ path, method, legacy string }{
		{"/v2/memories/detail", "GET", "/memory/detail"},
		{"/v2/memories/edit", "POST", "/memory/edit"},
		{"/v2/memories/delete", "POST", "/memory/delete"},
		{"/v2/memories/hold", "POST", "/memory/hold"},
		{"/v2/memories/turn/remake", "POST", "/memory/turn/remake"},
		{"/v2/body/settings", "POST", "/body/settings"},
		{"/v2/body/person", "POST", "/body/person"},
		{"/v2/body/record", "POST", "/body/record"},
		{"/v2/body/record/delete", "POST", "/body/record/delete"},
		{"/v2/body/scan", "POST", "/body/scan"},
		{"/v2/names", "GET", "/names"},
		{"/v2/names/edit", "POST", "/names/edit"},
		{"/v2/names/merge", "POST", "/names/merge"},
		{"/v2/names/unmerge", "POST", "/names/unmerge"},
		{"/v2/names/merge/preview", "POST", "/names/merge/preview"},
		{"/v2/names/dedup/preview", "POST", "/names/dedup/preview"},
		{"/v2/names/dedup", "POST", "/names/dedup"},
		{"/v2/chats", "GET", "/chats"},
		{"/v2/chats/compare", "GET", "/chats/compare"},
		{"/v2/chats/delete", "POST", "/chats/delete"},
		{"/v2/chats/copy", "POST", "/chats/copy"},
		{"/v2/chats/move", "POST", "/chats/move"},
		{"/v2/chats/attach", "GET POST", "/chats/attach"},
		{"/v2/chats/turns", "GET", "/chats/turns"},
		{"/v2/chats/backfill", "GET POST", "/memory/backfill"},
		{"/v2/chats/backfill/preview", "GET POST", "/memory/backfill/preview"},
		{"/v2/chats/backfill/cancel", "POST", "/memory/backfill/cancel"},
		{"/v2/chats/hypa", "GET POST", "/memory/hypa"},
		{"/v2/system/reindex", "GET POST", "/maintenance/reindex"},
		{"/v2/system/reset", "POST", "/maintenance/reset"},
		{"/v2/runtime/retry", "POST", "/hud/retry"},
	}
	for _, a := range aliases {
		routes[a.path] = v2Route(a.method, a.legacy, ops[a.legacy])
	}
	routes["/v2/runtime"] = v2Route("GET", "/v2/runtime", v2Runtime(hud, st))
	routes["/v2/body"] = v2Route("GET", "/body", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		q.Set("view", "v2")
		r.URL.RawQuery = q.Encode()
		ops["/body"](w, r)
	})
	routes["/v2/deliveries/latest"] = v2Route("GET", "/v2/deliveries/latest", v2Delivery(st))
	routes["/v2/turn"] = v2Route("GET", "/v2/turn", v2Delivery(st))
	routes["/v2/deliveries/candidates"] = v2Route("GET", "/injection/trace", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("delivery_id") == "" {
			settingsError(w, 400, "invalid_delivery_id")
			return
		}
		ops["/injection/trace"](w, r)
	})
	routes["/v2/memories/trace"] = v2Route("GET", "/injection/trace", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("delivery_id") == "" && q.Get("summary") == "" && (q.Get("view") == "" || q.Get("view") == "heatmap") {
			chat := q.Get("chat_id")
			if chat == "" {
				settingsError(w, 400, "chat_required")
				return
			}
			role, err := spoilerMask(st.db, r, "chat:"+chat)
			if err != nil {
				storeFailed(w, 500, err)
				return
			}
			if role != nil {
				st.maskedTraceViews(w, r, chat, "heatmap", 50, role)
				return
			}
			rows, err := st.db.DeliveryHeatmap("chat:" + chat)
			if err != nil {
				storeFailed(w, 500, err)
				return
			}
			v2JSON(w, map[string]any{"chat": chat, "deliveries": rows})
			return
		}
		if q.Get("delivery_id") == "" {
			q.Set("limit", "50")
			if q.Get("view") != "changes" {
				q.Set("view", "index")
			}
		}
		r.URL.RawQuery = q.Encode()
		ops["/injection/trace"](w, r)
	})
	routes["/v2/memories/graph"] = v2Route("GET", "/v2/memories/graph", v2Graph(maint.pipe, maint.db))
	routes["/v2/memories"] = v2Route("GET", "/memory/list", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		q.Set("view", "v2")
		r.URL.RawQuery = q.Encode()
		ops["/memory/list"](w, r)
	})
	routes["/v2/worldline"] = v2Route("GET", "/worldline", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		q.Set("memory_dots", "false")
		q.Set("view", "v2")
		r.URL.RawQuery = q.Encode()
		ops["/worldline"](w, r)
	})
	routes["/v2/worldline/turn"] = v2Route("GET", "/worldline/turn", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("turn_id") == "" {
			settingsError(w, 400, "turn_id_required")
			return
		}
		q := r.URL.Query()
		q.Set("view", "v2")
		r.URL.RawQuery = q.Encode()
		ops["/worldline/turn"](w, r)
	})
	if maint.db != nil {
		registerV2Props(routes, maint.db)
		registerV2Awareness(routes, maint.db)
	}
	routes["/v2/settings"] = v2Route("GET", "/v2/settings", v2SettingsWithProps(v2Settings(ops, st), maint.db))
	routes["/v2/settings/capabilities"] = v2Route("GET", "/v2/settings/capabilities", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		v2JSON(w, v2ModelCapabilities(q.Get("provider"), q.Get("model"), q.Get("reasoning"), q.Get("url")))
	})
	for _, path := range []string{"models", "memory", "decision", "decision/test", "preprocess", "narrative", "prompt", "publisher-prompt", "hud"} {
		legacy := "/settings/" + path
		methods := "POST"
		if path == "memory" {
			methods = "GET POST"
		}
		routes["/v2"+legacy] = v2Route(methods, legacy, ops[legacy])
	}
	// it only reads the saved settings: no settingsMutation, so a delivery
	// made before it stays valid
	routes["/v2/settings/models/test"] = v2Route("POST", "/v2/settings/models/test", maint.mods.testHandler())
	for _, suffix := range []string{"", "/apply", "/delete"} {
		legacy := "/models/presets" + suffix
		routes["/v2"+legacy] = v2Route("POST", legacy, ops[legacy])
	}
}
