// Package observe is the step-1 backend: it receives RisuAI host observations
// from the AC2 plugin and records them as JSON lines. It makes no decisions.
package observe

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
	"archivecenter2/goservice/internal/serve"
)

const (
	ServiceName     = "ac2-go"
	ContractVersion = "observation.v1"
	MaxBodyBytes    = 256 << 20 // the plugin batches up to 8 MiB; one large chat snapshot may be bigger
)

// Build metadata: release tags/manifests use MachineVersion; the UI uses the
// display name. Both may be supplied by the release build with -ldflags -X.
var ServiceVersion = "2.1.0"
var MachineVersion = "2.1.0"

// BuildCommit and BuildDirty can be set with linker flags for snapshot builds.
var BuildCommit = ""
var BuildDirty = ""

func BuildMetadata() (commit string, dirty bool) {
	info, _ := debug.ReadBuildInfo()
	return resolveBuildMetadata(BuildCommit, BuildDirty, info)
}

func resolveBuildMetadata(commit, dirty string, info *debug.BuildInfo) (string, bool) {
	if commit = strings.TrimSpace(commit); commit != "" {
		return commit, dirty == "true" || dirty == "1"
	}
	modified := false
	if info != nil {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				commit = setting.Value
			case "vcs.modified":
				modified = setting.Value == "true"
			}
		}
	}
	if commit == "" {
		return "unknown", false
	}
	return commit, modified
}

// Stable error codes returned to the plugin.
const (
	CodeBadRequest          = "bad_request"
	CodeUnsupportedContract = "unsupported_contract"
	CodeStoreWriteFailed    = "store_write_failed"
	CodeApplyFailed         = "apply_failed"
	CodeMethodNotAllowed    = "method_not_allowed"
	CodeNeedFull            = "need_full"
)

// ErrNeedFull (Processor.Process): a chat came as what changed since an
// earlier snapshot that is not known here (a restart, a lost event). It is
// no failure: the plugin sends the batch again with whole snapshots.
var ErrNeedFull = errors.New("observation base unknown: whole snapshot needed")

// Batch is what the plugin posts to /observe.
type Batch struct {
	Contract      string `json:"contract"`
	PluginVersion string `json:"plugin_version"`
	ActiveBootID  string `json:"active_boot_id,omitempty"`
	// DroppedBefore counts observations the plugin's outbox discarded
	// (overflow) before this batch; it is stored as a gap record.
	DroppedBefore int               `json:"dropped_before"`
	Events        []json.RawMessage `json:"events"`
}

// Record is one stored line: the raw event plus receive metadata.
type Record struct {
	ReceivedAt    string          `json:"received_at"`
	ReceiveSeq    uint64          `json:"receive_seq"`
	PluginVersion string          `json:"plugin_version"`
	ActiveBootID  string          `json:"active_boot_id,omitempty"`
	Event         json.RawMessage `json:"event"`
}

// Sink stores records. The file sink is the production one; tests use a memory sink.
type Sink interface {
	// Write stores records and returns the ones that were new (a resent
	// event already stored is not returned).
	Write(records []Record) ([]Record, error)
	Ready() error
}

// Processor handles records after they are stored (lifecycle pipeline).
type Processor interface {
	// Process returns true when the plugin should resend texts it sent as
	// fingerprints only, and an error when applying failed (the plugin keeps
	// the batch and resends it; ErrNeedFull asks for whole snapshots). It is
	// called for several batches at the same time.
	Process(records []Record) (bool, error)
	Diagnostics() map[string]any
}

// ChatLister is a Processor that names the chats events are about, each
// once. Batches of one chat are then stored and applied one after another, in
// the order they came; with a processor that does not, no batch waits.
type ChatLister interface {
	Chats(events []json.RawMessage) []string
}

type Server struct {
	// applyMu is held for reading over a batch's raw write and apply, and
	// alone by maintenance (Reset). Batches of different chats do not wait
	// for each other; those of one chat do in takeTurn, taken after it.
	applyMu sync.RWMutex
	sink    Sink
	now     func() time.Time
	// After, when set, runs on records once they are stored.
	After Processor
	// Routes are more endpoints served with the same CORS (set before
	// Handler is called).
	Routes map[string]http.HandlerFunc
	// Token is checked on every request; without one the server answers
	// nothing.
	Token *Token
	// DatabaseReady is supplied by the full backend. A nil callback keeps
	// observation-only in-process users' existing readiness contract.
	DatabaseReady func() error
	// Connection is prepared by the listener owner, before Public is served.
	Connection serve.ConnectionInfo
	// Diagnostic projections are supplied by their existing runtime owners.
	DataDirectory      string
	DatabaseConfigured bool
	ReportSettings     func() ReportSettings
	ReportFailures     func() []ReportFailure
	ReportSecrets      func() []string
	startedAt          time.Time

	mu                  sync.Mutex
	seq                 uint64
	received            uint64
	failures            uint64
	lastError           string
	consecutiveFailures uint64
	lastFailureAt       time.Time
	lastLoggedErr       string
	lastLoggedAt        time.Time
	suppressedLogs      uint64
	// failing are the chats whose last batch failed, and when: the failure
	// streak ends when each of them was observed again or is abandoned, not
	// with another chat's success.
	failing map[string]time.Time
	// lastIn is the last batch let in for each chat, closed when it is done
	// (takeTurn).
	lastIn map[string]chan struct{}
}

// failureAbandoned ends the failure of a chat whose failed batch is not sent
// again (the plugin was closed, or its outbox let the batch go) at the next
// success of any chat, whatever other chats failed meanwhile. The plugin sends
// a failed batch again within about a minute.
const failureAbandoned = 10 * time.Minute

// ObservationState describes the current observation failure streak and lifetime failure count.
type ObservationState struct {
	Failing             bool      `json:"failing"`
	ConsecutiveFailures uint64    `json:"consecutive_failures"`
	WriteFailures       uint64    `json:"write_failures"`
	LastError           string    `json:"last_error,omitempty"`
	LastErrorAt         time.Time `json:"last_error_at,omitempty"`
	PacketTooLarge      bool      `json:"packet_too_large,omitempty"`
}

// ObservationState returns the active failure, if any, and the cumulative count.
func (s *Server) ObservationState() ObservationState {
	if s == nil {
		return ObservationState{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := ObservationState{
		Failing:             s.consecutiveFailures > 0,
		ConsecutiveFailures: s.consecutiveFailures,
		WriteFailures:       s.failures,
	}
	if out.Failing {
		out.LastError = diagnostics.ErrorSummary(s.lastError)
		out.LastErrorAt = s.lastFailureAt
		out.PacketTooLarge = IsPacketTooLargeError(out.LastError)
	}
	return out
}

// IsPacketTooLargeError recognizes packet limit errors from the driver and MariaDB.
func IsPacketTooLargeError(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "max_allowed_packet") ||
		strings.Contains(text, "packet for query is too large") ||
		strings.Contains(text, "error 1153") ||
		strings.Contains(text, "er_net_packet_too_large")
}

func NewServer(sink Sink) *Server {
	return &Server{sink: sink, now: time.Now, startedAt: time.Now()}
}

// Public is what the backend serves: every request must carry the access
// token (Token); a server without one answers nothing.
func (s *Server) Public() http.Handler {
	return cors(s.requireToken(validateWriteBody(s.routes())))
}

// Handler serves the same routes without the token check. Only tests and
// in-process callers use it; the listener serves Public.
func (s *Server) Handler() http.Handler {
	return cors(validateWriteBody(s.routes()))
}

// Validate the complete write body before any handler can change state.
// Some established operations (claim, rotate, update apply) accept no body.
func validateWriteBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			// Observation already consumes and unmarshals its entire body
			// before applying it. Avoid a second large snapshot allocation.
			if r.URL.Path == "/observe" {
				next.ServeHTTP(w, r)
				return
			}
			limit := int64(MaxBodyBytes)
			path := strings.TrimPrefix(r.URL.Path, "/v2")
			switch {
			case path == "/host-relay/poll", path == "/settings/models/test", path == "/settings/decision/test":
				limit = 4096
			case path == "/host-relay/complete":
				limit = 16 << 20
			case path == "/diagnostics/report":
				limit = 4 << 20
			case path == "/body/scan":
				limit = 8192
			case strings.HasPrefix(path, "/models/presets"):
				limit = 256 << 10
			case strings.HasPrefix(path, "/update/"), strings.HasPrefix(path, "/recovery/"):
				limit = 1 << 20
			}
			body := http.MaxBytesReader(w, r.Body, limit)
			defer body.Close()
			raw, err := io.ReadAll(body)
			if err != nil {
				writeError(w, http.StatusBadRequest, CodeBadRequest, "body unreadable or too large")
				return
			}
			if len(raw) != 0 && (!json.Valid(raw) || bytes.TrimSpace(raw)[0] != '{') {
				writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid json")
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.health)
	mux.HandleFunc("/ready", s.ready)
	mux.HandleFunc("/version", s.version)
	mux.HandleFunc("/observe", s.observe)
	mux.HandleFunc("/diagnostics", s.diagnostics)
	mux.HandleFunc("/diagnostics/report", s.diagnosticReport)
	if s.Token != nil {
		mux.HandleFunc("/settings/token", s.tokenInfo)
		mux.HandleFunc("/settings/token/rotate", s.tokenRotate)
		mux.HandleFunc("/settings/token/check", s.tokenCheck)
		mux.HandleFunc("/settings/token/claim", s.tokenClaim)
	}
	for path, h := range s.Routes {
		mux.HandleFunc(path, h)
	}
	return mux
}

// cors lets the sandboxed plugin call the service. Every request carries
// the access token; where the
// service listens (loopback by default, a Tailscale IP, or all
// addresses) is set separately.
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin, methods := "*", "GET, POST, OPTIONS"
		if r.URL.Path == "/settings/token/claim" {
			w.Header().Add("Vary", "Origin")
			origins := r.Header.Values("Origin")
			origin, methods = "", "POST, OPTIONS"
			if len(origins) != 0 {
				if len(origins) != 1 || !isTrustedClaimOrigin(origins[0]) {
					writeError(w, http.StatusForbidden, "forbidden", "origin is not trusted for token claim")
					return
				}
				origin = origins[0]
			}
		}
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, "+TokenHeader)
			w.Header().Set("Access-Control-Allow-Methods", methods)
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

const DatabaseHelp = "백엔드가 데이터베이스에 연결되지 않았습니다. 패키지의 시작 파일로 다시 실행해 주세요. 시작 창의 MariaDB 오류와 디스크 여유 공간을 확인한 뒤 다시 시도해 주세요."

func DatabaseUnavailable(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"status": "not_ready", "code": "database_not_ready", "message": DatabaseHelp,
		"components": map[string]any{"database": "not_connected"},
	})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if s.DatabaseReady != nil && s.DatabaseReady() != nil {
		DatabaseUnavailable(w, r)
		return
	}
	if err := s.sink.Ready(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":     "not_ready",
			"components": map[string]any{"observation_log": err.Error()},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ready",
		"components": map[string]any{"observation_log": "ok", "database": s.DatabaseReady != nil},
	})
}

func (s *Server) version(w http.ResponseWriter, r *http.Request) {
	commit, dirty := BuildMetadata()
	writeJSON(w, http.StatusOK, map[string]any{
		"service":         ServiceName,
		"version":         ServiceVersion,
		"machine_version": MachineVersion,
		"build_commit":    commit,
		"build_dirty":     dirty,
		"contract":        ContractVersion,
		"connection":      s.Connection,
	})
}

func (s *Server) observe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, CodeMethodNotAllowed, "POST only")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil || len(body) > MaxBodyBytes {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "body unreadable or too large")
		return
	}
	var batch Batch
	if err := json.Unmarshal(body, &batch); err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "invalid json")
		return
	}
	if batch.Contract != ContractVersion {
		writeError(w, http.StatusBadRequest, CodeUnsupportedContract, "expected "+ContractVersion)
		return
	}
	stored, resend, code, err := s.Apply(batch)
	if code == CodeNeedFull {
		writeJSON(w, http.StatusOK, map[string]any{"status": CodeNeedFull, "need_full": true, "stored": stored})
		return
	}
	if err != nil {
		message := diagnostics.ErrorSummary(err.Error())
		out := map[string]any{"status": "error", "code": code, "message": message, "detail": message}
		if IsPacketTooLargeError(err.Error()) {
			out["packet_too_large"] = true
		}
		writeJSON(w, http.StatusInternalServerError, out)
		return
	}
	out := map[string]any{"status": "ok", "stored": stored}
	if resend {
		out["resend_text"] = true
	}
	if s.After != nil {
		// the version of eventDelta (ingest) this backend reads: the plugin
		// sends whole snapshots to one that does not say so
		out["delta"] = 1
	}
	writeJSON(w, http.StatusOK, out)
}

// Apply stores a batch and applies it, as /observe does: it returns how
// many records were new, whether the plugin should resend texts, and on
// failure the stable error code. A batch already stored is applied again
// (resending is safe). CodeNeedFull comes with ErrNeedFull and is not
// counted as a failure, nor as a success.
func (s *Server) Apply(batch Batch) (int, bool, string, error) {
	s.applyMu.RLock()
	defer s.applyMu.RUnlock()
	if s.DatabaseConfigured && s.After == nil {
		return 0, false, CodeStoreWriteFailed, errors.New("configured database unavailable")
	}
	var chats []string
	if lister, ok := s.After.(ChatLister); ok {
		chats = lister.Chats(batch.Events)
	}
	// from the raw write on: a batch whose write is slow is not overtaken by a
	// later one of the same chat, which would leave it to be passed over as old
	defer s.takeTurn(chats)()
	records := s.stamp(batch)
	stored, err := s.sink.Write(records)
	if err != nil {
		s.noteFailure(err, chats...)
		return 0, false, CodeStoreWriteFailed, err
	}
	resend := false
	if s.After != nil {
		// every record, also ones already stored: a resent batch may carry
		// observations that were stored but not applied
		resend, err = s.After.Process(records)
		if errors.Is(err, ErrNeedFull) {
			return len(stored), false, CodeNeedFull, err
		}
		if err != nil {
			s.noteFailure(err, chats...)
			return len(stored), false, CodeApplyFailed, err
		}
	}
	s.noteSuccess(chats)
	return len(stored), resend, "", nil
}

// takeTurn gives a batch its place behind the batches of the same chats let
// in before it, waits until those are done and returns the end of its own
// turn. It takes its place in every chat at once, so a batch only ever waits
// for earlier ones, and two that share chats cannot wait for each other.
func (s *Server) takeTurn(chats []string) (done func()) {
	mine := make(chan struct{})
	var before []chan struct{}
	s.mu.Lock()
	if s.lastIn == nil {
		s.lastIn = map[string]chan struct{}{}
	}
	for _, chat := range chats {
		if last := s.lastIn[chat]; last != nil && last != mine {
			before = append(before, last)
		}
		s.lastIn[chat] = mine
	}
	s.mu.Unlock()
	for _, last := range before {
		<-last
	}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, chat := range chats {
			if s.lastIn[chat] == mine {
				delete(s.lastIn, chat)
			}
		}
		close(mine)
	}
}

func (s *Server) diagnostics(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := map[string]any{
		"received_events": s.received,
		"write_failures":  s.failures,
		"last_error":      s.lastError,
	}
	s.mu.Unlock()
	if s.After != nil {
		out["lifecycle"] = s.After.Diagnostics()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) stamp(batch Batch) []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := s.now().UTC().Format(time.RFC3339Nano)
	events := batch.Events
	if batch.DroppedBefore > 0 {
		gap, _ := json.Marshal(map[string]any{"hook": "gap", "dropped_before": batch.DroppedBefore})
		events = append([]json.RawMessage{gap}, events...)
	}
	out := make([]Record, 0, len(events))
	for _, ev := range events {
		s.seq++
		out = append(out, Record{ReceivedAt: at, ReceiveSeq: s.seq, PluginVersion: batch.PluginVersion, ActiveBootID: batch.ActiveBootID, Event: ev})
	}
	s.received += uint64(len(out))
	return out
}

// noteSuccess ends the failures of these chats, and the streak with the last
// one. A failure without a chat known ends with any success.
func (s *Server) noteSuccess(chats []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, chat := range chats {
		delete(s.failing, chat)
	}
	now := s.now()
	for chat, at := range s.failing {
		if now.Sub(at) >= failureAbandoned {
			delete(s.failing, chat)
		}
	}
	if len(s.failing) > 0 {
		return
	}
	s.consecutiveFailures = 0
	s.lastLoggedErr = ""
	s.suppressedLogs = 0
}

func (s *Server) noteFailure(err error, chats ...string) {
	s.mu.Lock()
	now := s.now()
	if s.failing == nil {
		s.failing = map[string]time.Time{}
	}
	for _, chat := range chats {
		s.failing[chat] = now
	}
	s.failures++
	s.consecutiveFailures++
	s.lastError = err.Error()
	s.lastFailureAt = now
	summary := diagnostics.ErrorSummary(s.lastError)
	if s.consecutiveFailures > 1 && summary == s.lastLoggedErr && now.Sub(s.lastLoggedAt) < 60*time.Second {
		s.suppressedLogs++
		s.mu.Unlock()
		return
	}
	suppressed := s.suppressedLogs
	s.lastLoggedErr, s.lastLoggedAt, s.suppressedLogs = summary, now, 0
	s.mu.Unlock()
	log.Printf("observation failed (suppressed=%d): %s", suppressed, summary)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, detail string) {
	writeJSON(w, status, map[string]any{"status": "error", "code": code, "detail": detail})
}

var errNotReady = errors.New("observation log not writable")
