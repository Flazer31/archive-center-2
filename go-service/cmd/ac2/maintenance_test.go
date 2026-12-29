package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/embed"
	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/secret"
	"archivecenter2/goservice/internal/store"
)

type maintenanceFixture struct {
	m        *maintenance
	mu       sync.Mutex
	texts    []string
	requests int
	fail     bool
	block    <-chan struct{}
	entered  chan<- struct{}
	jobs     map[string][]int64
}

func newMaintenanceFixture(t *testing.T, model string) *maintenanceFixture {
	t.Helper()
	f := &maintenanceFixture{jobs: map[string][]int64{}}
	db := modelsDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "synthetic-secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests++
		f.mu.Unlock()
		var req struct {
			Model  string          `json:"model"`
			Input  json.RawMessage `json:"input"`
			Inputs [][]string      `json:"inputs"`
			Type   string          `json:"input_type"`
		}
		path := "/embeddings"
		contextual := strings.HasPrefix(model, "voyage-context-")
		if contextual {
			path = "/contextualizedembeddings"
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != model || req.Type != "document" || r.URL.Path != path {
			t.Errorf("unexpected synthetic embedding request: path=%s model=%s type=%s", r.URL.Path, req.Model, req.Type)
			http.Error(w, "unexpected request", 400)
			return
		}
		var texts []string
		if contextual {
			if len(req.Inputs) != 1 {
				t.Error("expected one contextual turn")
				http.Error(w, "unexpected groups", 400)
				return
			}
			texts = req.Inputs[0]
		} else if err := json.Unmarshal(req.Input, &texts); err != nil {
			t.Error(err)
			http.Error(w, "bad input", 400)
			return
		}
		f.mu.Lock()
		f.texts = append(f.texts, texts...)
		fail, block, entered := f.fail, f.block, f.entered
		f.mu.Unlock()
		if entered != nil {
			entered <- struct{}{}
		}
		if block != nil {
			select {
			case <-block:
			case <-r.Context().Done():
				return
			}
		}
		if fail {
			http.Error(w, "synthetic failure", 503)
			return
		}
		data := []map[string]any{}
		for i := range texts {
			data = append(data, map[string]any{"index": i, "embedding": []float32{1, 0, 0}})
		}
		if contextual {
			data = []map[string]any{{"index": 0, "data": data}}
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]int{"total_tokens": len(texts)}})
	}))
	t.Cleanup(fake.Close)
	w := generate.NewWorker(db, nil, "", time.Minute)
	mods := &models{db: db, box: box, worker: w}
	mods.apply(store.ModelSettings{CriticSet: true, Retries: store.DefaultRetries, EmbedProvider: "voyageai", EmbedModel: model, EmbedURL: fake.URL, EmbedKey: "synthetic-not-a-real-key"}, false)
	if err := db.SetModelSettings(box, mods.saved); err != nil {
		t.Fatal(err)
	}
	w.Index = func(ctx context.Context, jobs []int64) error {
		v := mods.query()
		if v == nil {
			return nil
		}
		_, err := embed.Index(ctx, db, v, v.SpaceKey(), jobs, 64)
		return err
	}
	pipe := pipeline.New(db)
	pipe.Changed = func(s *lifecycle.Session) { w.Notify(s.Key, memory.Own(s)) }
	pipe.Label = func(key, char, chat string) {
		if err := db.SetChatLabel(key, char, chat); err != nil {
			t.Error(err)
		}
	}
	srv := observe.NewServer(store.RawSink{DB: db})
	srv.After = withGeneration{pipe, w}
	st := newStatus(db, mods, w)
	w.Event = st.workerEvent
	_, clearCold := backfillHandlers(pipe, w, db, srv)
	f.m = &maintenance{db: db, mods: mods, worker: w, pipe: pipe, server: srv, status: st, clearCold: clearCold}
	return f
}

func (f *maintenanceFixture) seed(t *testing.T, chat string, bodies ...string) {
	t.Helper()
	var rows []string
	for i, body := range bodies {
		rows = append(rows, memRow(2*i, "user", fmt.Sprintf("%s-u%d", chat, i), "", body), memRow(2*i+1, "char", fmt.Sprintf("%s-a%d", chat, i), "g", "답변"))
	}
	rec := memEvent(1, "load", chat, rows...)
	// Each chat has its own plugin boot in this fixture.
	rec.Event = json.RawMessage(strings.Replace(string(rec.Event), `"boot_id":"b"`, `"boot_id":"`+chat+`"`, 1))
	_, _, _, err := f.m.server.Apply(observe.Batch{PluginVersion: "synthetic", Events: []json.RawMessage{rec.Event}})
	if err != nil {
		t.Fatal(err)
	}
	err = f.m.pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) {
		for i, tr := range s.ActiveTurns() {
			j, err := f.m.db.JobFor(memory.SourceOf(s.Key, tr))
			if err != nil {
				t.Fatal(err)
			}
			out, _ := memory.Parse(fmt.Sprintf(`{"entities":[{"id":"n","name":"%s"}],"memories":[{"id":"m","kind":"fact","about":"n","body":%q}]}`, chat, bodies[i]))
			if _, err := f.m.db.SaveGeneration(j, store.Generation{Output: out}); err != nil {
				t.Fatal(err)
			}
			f.jobs[chat] = append(f.jobs[chat], j.ID)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *maintenanceFixture) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.m.worker.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("worker did not stop")
		}
	})
}

func (f *maintenanceFixture) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.texts...)
}

func (f *maintenanceFixture) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func eventuallyMaintenance(t *testing.T, fn func() bool) {
	t.Helper()
	until := time.Now().Add(5 * time.Second)
	for time.Now().Before(until) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("maintenance state did not settle")
}

type cancellableMaintenanceStore struct {
	maintenanceStore
	keys func(context.Context) ([]string, error)
}

func (s cancellableMaintenanceStore) SessionKeysContext(ctx context.Context) ([]string, error) {
	return s.keys(ctx)
}

type maintenanceIndexStore struct{ generate.Store }

func (maintenanceIndexStore) LoadSession(key string) (*lifecycle.Session, bool, error) {
	return lifecycle.NewSession(key), true, nil
}

func (maintenanceIndexStore) CurrentJobs([]memory.Source) ([]int64, error) { return []int64{1}, nil }

func newCancellableMaintenance(t *testing.T, keys func(context.Context) ([]string, error)) (*maintenance, http.HandlerFunc, http.HandlerFunc) {
	t.Helper()
	emb, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "ollama", Model: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	m := &maintenance{
		mods:   &models{embedder: emb},
		worker: generate.NewWorker(maintenanceIndexStore{}, nil, "", time.Minute),
		pipe:   pipeline.New(nil), server: observe.NewServer(nil),
	}
	reindex := func(w http.ResponseWriter, r *http.Request) {
		m.reindexWithStore(w, r, cancellableMaintenanceStore{keys: keys})
	}
	reset := func(w http.ResponseWriter, r *http.Request) {
		m.resetWithStore(w, r, context.Context.Err)
	}
	return m, reindex, reset
}

func waitMaintenance[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for maintenance")
		var zero T
		return zero
	}
}

func serveMaintenance(ctx context.Context, handler http.HandlerFunc, method, path, body string) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body)))
		done <- rec
	}()
	return done
}

func TestMaintenanceResetPreemptsQueuedReindex(t *testing.T) {
	scanned := make(chan struct{}, 1)
	m, reindex, resetHandler := newCancellableMaintenance(t, func(context.Context) ([]string, error) {
		scanned <- struct{}{}
		return nil, nil
	})
	indexStarted, indexCancelled := make(chan struct{}), make(chan struct{})
	m.worker.Index = func(ctx context.Context, _ []int64) error {
		close(indexStarted)
		<-ctx.Done()
		close(indexCancelled)
		return ctx.Err()
	}
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); m.worker.Run(t.Context()) }()
	t.Cleanup(func() { waitMaintenance(t, workerDone) })
	m.worker.Reindex("chat:active-index")
	waitMaintenance(t, indexStarted)
	post := serveMaintenance(t.Context(), reindex, "POST", "/v2/system/reindex", `{"mode":"all"}`)
	eventuallyMaintenance(t, func() bool {
		if m.mods.save.TryLock() {
			m.mods.save.Unlock()
			return false
		}
		return true
	})
	reset := serveMaintenance(t.Context(), resetHandler, "POST", "/v2/system/reset", `{"phrase":"전체 DB 초기화"}`)
	if rec := waitMaintenance(t, post); rec.Code != http.StatusInternalServerError {
		t.Fatalf("interrupted reindex = %d %s", rec.Code, rec.Body)
	}
	waitMaintenance(t, indexCancelled)
	if rec := waitMaintenance(t, reset); rec.Code != http.StatusOK {
		t.Fatalf("reset = %d %s", rec.Code, rec.Body)
	}
	select {
	case <-scanned:
		t.Fatal("cancelled POST entered the scan")
	default:
	}
}

func TestMaintenancePreviewCancellationAndReset(t *testing.T) {
	for _, mode := range []string{"client", "reset", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			entered, releaseScan := make(chan struct{}), make(chan struct{})
			var release sync.Once
			defer release.Do(func() { close(releaseScan) })
			cancelled := make(chan error, 1)
			m, reindex, resetHandler := newCancellableMaintenance(t, func(ctx context.Context) ([]string, error) {
				close(entered)
				<-ctx.Done()
				cancelled <- context.Cause(ctx)
				if mode == "reset" {
					<-releaseScan
				}
				return nil, ctx.Err()
			})
			base, shutdown := context.WithCancel(t.Context())
			defer shutdown()
			m.baseCtx = base
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			m.mods.save.Lock()
			preview := serveMaintenance(ctx, reindex, "GET", "/v2/system/reindex?mode=all", "")
			select {
			case <-entered:
				m.mods.save.Unlock()
			case <-time.After(5 * time.Second):
				m.mods.save.Unlock()
				t.Fatal("preview waited for settings lock")
			}
			wantCause := context.Canceled
			switch mode {
			case "client":
				cancel()
			case "shutdown":
				shutdown()
			case "reset":
				wantCause = errReset
				reset := serveMaintenance(t.Context(), resetHandler, "POST", "/v2/system/reset", `{"phrase":"전체 DB 초기화"}`)
				if rec := waitMaintenance(t, reset); rec.Code != http.StatusOK {
					t.Fatalf("reset during preview = %d %s", rec.Code, rec.Body)
				}
				release.Do(func() { close(releaseScan) })
			}
			if cause := waitMaintenance(t, cancelled); !errors.Is(cause, wantCause) {
				t.Fatalf("preview cancellation = %v, want %v", cause, wantCause)
			}
			if rec := waitMaintenance(t, preview); rec.Code != http.StatusInternalServerError {
				t.Fatalf("cancelled preview = %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestUpkeepGateCancelsDrainsAndResumes(t *testing.T) {
	var gate upkeepGate
	started, cancelled, drained := make(chan struct{}), make(chan struct{}), make(chan struct{})
	allowDrain := make(chan struct{})
	var releaseDrain sync.Once
	defer releaseDrain.Do(func() { close(allowDrain) })
	step := make(chan error, 1)
	go func() {
		step <- gate.step(t.Context(), func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			close(cancelled)
			<-allowDrain
			close(drained)
			return ctx.Err()
		})
	}()
	waitMaintenance(t, started)
	resetStarted, resetDone := make(chan struct{}), make(chan error, 1)
	allowReset := make(chan struct{})
	var releaseReset sync.Once
	defer releaseReset.Do(func() { close(allowReset) })
	go func() {
		resetDone <- gate.pause(func() error {
			select {
			case <-drained:
			default:
				return errors.New("upkeep still in flight inside reset")
			}
			close(resetStarted)
			<-allowReset
			return nil
		})
	}()
	waitMaintenance(t, cancelled)
	releaseDrain.Do(func() { close(allowDrain) })
	if err := waitMaintenance(t, step); !errors.Is(err, context.Canceled) {
		t.Fatalf("upkeep returned %v", err)
	}
	waitMaintenance(t, resetStarted)
	resumed := make(chan error, 1)
	go func() {
		resumed <- gate.step(t.Context(), func(ctx context.Context) error {
			select {
			case <-allowReset:
				return ctx.Err()
			default:
				return errors.New("upkeep ran inside reset")
			}
		})
	}()
	releaseReset.Do(func() { close(allowReset) })
	if err := waitMaintenance(t, resetDone); err != nil {
		t.Fatal(err)
	}
	if err := waitMaintenance(t, resumed); err != nil {
		t.Fatal(err)
	}
}

type unavailableVectorCount struct{ modelStore }

func (unavailableVectorCount) EmbeddingSpace(string) (string, int, error) { return "", 0, nil }
func (unavailableVectorCount) VectorsWaiting(string) (int, error) {
	return 0, errors.New("synthetic vector count read failure")
}

func TestMaintenanceReportsUnknownVectorCount(t *testing.T) {
	m, _, _ := newCancellableMaintenance(t, nil)
	m.mods.db = unavailableVectorCount{}
	st := newStatus(nil, m.mods, m.worker)
	st.observe = m.server
	mv := m.mods.view()
	emb := mv["embedding"].(map[string]any)
	if emb["reindex_state"] != "unknown" || emb["vectors_waiting"] != 0 || emb["vectors_waiting_unknown"] != true {
		t.Fatalf("model embedding status = %v", emb)
	}
	status := st.viewWithModels("", mv)["embedding"].(map[string]any)
	if status["waiting_vectors"] != 0 || status["vectors_waiting_unknown"] != true {
		t.Fatalf("runtime embedding status = %v", status)
	}
}

func TestMaintenanceReindexMissing(t *testing.T) {
	f := newMaintenanceFixture(t, "voyage-4-large")
	f.seed(t, "A", "A의 이미 저장된 기억", "A의 빠진 기억")
	f.seed(t, "B", "B의 빠진 기억")
	// Seed only A's first vector through the production indexer.
	if err := f.m.worker.Index(context.Background(), f.jobs["A"][:1]); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.texts = nil
	f.mu.Unlock()
	preview := callMem(t, f.m.reindex, "GET", "/maintenance/reindex?mode=missing", "")
	if preview.Code != 200 || preview.V["count"] != float64(2) || len(f.calls()) != 0 {
		t.Fatalf("preview %s", preview.Raw)
	}
	a := callMem(t, f.m.reindex, "POST", "/maintenance/reindex", `{"mode":"missing"}`)
	if a.Code != 200 || a.V["count"] != preview.V["count"] {
		t.Fatalf("queue %s", a.Raw)
	}
	if n, _ := f.m.db.VectorsWaiting(f.m.mods.query().SpaceKey()); n != 2 {
		t.Fatalf("waiting %d", n)
	}
	f.start(t)
	eventuallyMaintenance(t, func() bool {
		n, _ := f.m.db.VectorsWaiting(f.m.mods.query().SpaceKey())
		return n == 0 && f.m.worker.Diagnostics()["index_backlog_chats"] == 0
	})
	got := f.calls()
	sort.Strings(got)
	for _, s := range got {
		if strings.Contains(s, "이미 저장된") {
			t.Fatal("existing vector was called again")
		}
	}
	if len(got) != 2 || !strings.Contains(strings.Join(got, "\n"), "B의 빠진 기억") {
		t.Fatalf("wrong documents %v", got)
	}
}

func TestMaintenanceMissingReindexRestoresInvalidatedLinksWithoutReembedding(t *testing.T) {
	f := newMaintenanceFixture(t, "voyage-4-large")
	f.seed(t, "A", "The orchard gate stays locked.")
	f.seed(t, "B", "The old path leads to the river.")
	db, worker := f.m.db, f.m.worker
	jobs := f.jobs["A"]
	if err := worker.Index(t.Context(), jobs); err != nil {
		t.Fatal(err)
	}
	calls := f.requestCount()
	if calls == 0 {
		t.Fatal("initial indexing did not call the fixture provider")
	}
	space := f.m.mods.query().SpaceKey()
	local, _, err := db.LoadSession("chat:A")
	if err != nil {
		t.Fatal(err)
	}
	past, _, err := db.LoadSession("chat:B")
	if err != nil {
		t.Fatal(err)
	}
	scope := memory.Own(local)
	assertRanking := func(want string) {
		t.Helper()
		delivery, err := db.Deliver(scope, store.DeliveryRequest{
			Input: "The orchard gate stays locked.", Model: space, Query: []float32{1, 0, 0}, Chars: 2000,
		})
		if err != nil || delivery.Candidates != 1 || delivery.Ranked != want {
			t.Fatalf("delivery ranking = %q, want %q, candidates %d, error %v", delivery.Ranked, want, delivery.Candidates, err)
		}
	}
	assertRanking("similarity+recency")
	// Exercise manual repair with the production callback left unset.
	if err := db.SetPast(local.Key, memory.PastOf(past)); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPast(local.Key, nil); err != nil {
		t.Fatal(err)
	}
	assertRanking("recency")
	links, err := db.LinkedDocHashesContext(t.Context(), space, jobs)
	if err != nil || len(links) != 0 {
		t.Fatalf("links after detach = %v, error %v", links, err)
	}
	path := "/v2/system/reindex"
	call := wave3Server(t, f.m.server, newRelayBroker(), newHUD(db, f.m.pipe, worker, f.m.status), f.m)
	preview := func(want float64) {
		t.Helper()
		got := call("GET", path+"?mode=missing&chat_id=A", "", "wave3-token")
		if got.Code != 200 || got.V["count"] != want {
			t.Fatalf("missing preview = %d %s, want count %v", got.Code, got.Raw, want)
		}
	}
	preview(1)
	assertRanking("recency")
	post := call("POST", path, `{"chat_id":"A","mode":"missing"}`, "wave3-token")
	if post.Code != 200 || post.V["count"] != float64(1) {
		t.Fatalf("missing reindex = %d %s", post.Code, post.Raw)
	}
	assertRanking("similarity+recency")
	preview(0)
	f.start(t)
	eventuallyMaintenance(t, func() bool { return worker.Diagnostics()["index_backlog_chats"] == 0 })
	if err := worker.Maintain(func() error {
		if extra := f.requestCount() - calls; extra != 0 {
			t.Errorf("missing reindex made %d additional embedding provider calls", extra)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAttachSchedulesReindexOfExistingJobs(t *testing.T) {
	f := newMaintenanceFixture(t, "voyage-4-large")
	f.seed(t, "A", "Local record.")
	f.seed(t, "B", "Earlier record.")
	db, worker := f.m.db, f.m.worker
	for _, jobs := range f.jobs {
		if err := worker.Index(t.Context(), jobs); err != nil {
			t.Fatal(err)
		}
	}
	space := f.m.mods.query().SpaceKey()
	jobs := f.jobs["A"]
	before, err := db.LinkedDocHashesContext(t.Context(), space, jobs)
	if err != nil || len(before) != 1 {
		t.Fatalf("initial links = %v, error %v", before, err)
	}
	// Leave the store callback unset so the endpoint must enqueue the work.
	call := wave3Server(t, f.m.server, newRelayBroker(), newHUD(db, f.m.pipe, worker, f.m.status), f.m)
	if got := call("POST", "/v2/chats/attach", `{"chat_id":"A","chats":["B"]}`, "wave3-token"); got.Code != 200 {
		t.Fatalf("attach = %d %s", got.Code, got.Raw)
	}
	if n := worker.Diagnostics()["index_backlog_chats"]; n != 1 {
		t.Fatalf("attach queued %v chats for indexing, want 1", n)
	}
	links, err := db.LinkedDocHashesContext(t.Context(), space, jobs)
	if err != nil || len(links) != 0 {
		t.Fatalf("links before queued indexing = %v, error %v", links, err)
	}
	f.start(t)
	eventuallyMaintenance(t, func() bool {
		links, err := db.LinkedDocHashesContext(t.Context(), space, jobs)
		if err != nil {
			t.Fatal(err)
		}
		return reflect.DeepEqual(links, before)
	})
}

func TestMaintenanceReindexAllSelectedChat(t *testing.T) {
	f := newMaintenanceFixture(t, "voyage-4-large")
	f.seed(t, "A", "A의 첫 기억", "A의 둘째 기억")
	f.seed(t, "B", "B의 기억")
	for _, jobs := range f.jobs {
		if err := f.m.worker.Index(context.Background(), jobs); err != nil {
			t.Fatal(err)
		}
	}
	// Another model's vectors must survive a forced refresh.
	other := store.TextHash("another model")
	if err := f.m.db.SaveEmbeddings("old-model", []string{other}, [][]float32{{0, 1, 0}}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.texts = nil
	f.mu.Unlock()
	a := callMem(t, f.m.reindex, "POST", "/maintenance/reindex", `{"chat_id":"A","mode":"all"}`)
	if a.Code != 200 || a.V["count"] != float64(len(f.jobs["A"])) {
		t.Fatalf("all %s", a.Raw)
	}
	f.start(t)
	eventuallyMaintenance(t, func() bool {
		n, _ := f.m.db.VectorsWaiting(f.m.mods.query().SpaceKey())
		return n == 0 && f.m.worker.Diagnostics()["index_backlog_chats"] == 0
	})
	got := f.calls()
	if len(got) != len(f.jobs["A"]) {
		t.Fatalf("calls %v", got)
	}
	for _, s := range got {
		if !strings.Contains(s, "A의") {
			t.Fatalf("unselected chat called: %s", s)
		}
	}
	if _, ok, err := f.m.db.Embedding("old-model", other); err != nil || !ok {
		t.Fatal("other model lost")
	}
}

func TestMaintenanceContextualReindex(t *testing.T) {
	const model = "voyage-context-4"
	f := newMaintenanceFixture(t, model)
	f.seed(t, "A", "A의 첫 턴", "A의 빠진 턴")
	f.seed(t, "B", "B의 다른 턴")
	for _, jobs := range f.jobs {
		if err := f.m.worker.Index(context.Background(), jobs); err != nil {
			t.Fatal(err)
		}
	}
	docs, err := embed.Documents(f.m.db, model, f.jobs["A"][1:])
	if err != nil {
		t.Fatal(err)
	}
	var hashes []string
	for _, h := range docs {
		hashes = append(hashes, h)
	}
	if err := f.m.db.ForgetVectors(f.m.mods.query().SpaceKey(), hashes); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.texts = nil
	f.mu.Unlock()
	p := callMem(t, f.m.reindex, "GET", "/maintenance/reindex?mode=missing&chat_id=A", "")
	if p.Code != 200 || p.V["count"] != float64(len(docs)) {
		t.Fatal(p.Raw)
	}
	if a := callMem(t, f.m.reindex, "POST", "/maintenance/reindex", `{"chat_id":"A","mode":"missing"}`); a.Code != 200 {
		t.Fatal(a.Raw)
	}
	f.start(t)
	eventuallyMaintenance(t, func() bool {
		n, _ := f.m.db.VectorsWaiting(f.m.mods.query().SpaceKey())
		return n == 0 && f.m.worker.Diagnostics()["index_backlog_chats"] == 0
	})
	got := strings.Join(f.calls(), "\n")
	if !strings.Contains(got, "A의 빠진 턴") || strings.Contains(got, "A의 첫 턴") || strings.Contains(got, "B의 다른 턴") {
		t.Fatalf("wrong contextual group %s", got)
	}
	if err := f.m.worker.Maintain(func() error { f.mu.Lock(); f.texts = nil; f.mu.Unlock(); return nil }); err != nil {
		t.Fatal(err)
	}
	if a := callMem(t, f.m.reindex, "POST", "/maintenance/reindex", `{"chat_id":"A","mode":"all"}`); a.Code != 200 || a.V["count"] != float64(len(f.jobs["A"])) {
		t.Fatal(a.Raw)
	}
	eventuallyMaintenance(t, func() bool {
		n, _ := f.m.db.VectorsWaiting(f.m.mods.query().SpaceKey())
		return n == 0 && f.m.worker.Diagnostics()["index_backlog_chats"] == 0
	})
	got = strings.Join(f.calls(), "\n")
	if !strings.Contains(got, "A의 첫 턴") || !strings.Contains(got, "A의 빠진 턴") || strings.Contains(got, "B의 다른 턴") {
		t.Fatalf("wrong forced contextual groups %s", got)
	}
}

func TestMaintenanceEmbeddingOffAndFailure(t *testing.T) {
	f := newMaintenanceFixture(t, "voyage-4-large")
	f.seed(t, "A", "실패를 시험할 기억")
	f.m.mods.apply(store.ModelSettings{CriticSet: true, EmbedModel: "voyage-4-large"}, false)
	before := f.m.worker.Diagnostics()
	a := callMem(t, f.m.reindex, "POST", "/maintenance/reindex", `{"mode":"all"}`)
	if a.Code != 400 || a.V["code"] != "embedding_off" || len(f.calls()) != 0 || !reflect.DeepEqual(before, f.m.worker.Diagnostics()) {
		t.Fatalf("off %s", a.Raw)
	}
	saved, err := f.m.db.ModelSettings(f.m.mods.box)
	if err != nil {
		t.Fatal(err)
	}
	f.m.mods.apply(saved, false)
	f.mu.Lock()
	f.fail = true
	f.mu.Unlock()
	a = callMem(t, f.m.reindex, "POST", "/maintenance/reindex", `{"mode":"missing"}`)
	if a.Code != 200 {
		t.Fatal(a.Raw)
	}
	f.start(t)
	eventuallyMaintenance(t, func() bool { return f.m.worker.Diagnostics()["index_failures"] == 1 })
	v := getStatus(t, f.m.status)["embedding"].(map[string]any)
	if v["waiting_vectors"] != float64(1) || v["failures"] != float64(1) || v["index_failing"] != true {
		t.Fatalf("failure progress %v", v)
	}
}

func TestMaintenanceResetAndFreshObservation(t *testing.T) {
	f := newMaintenanceFixture(t, "voyage-4-large")
	f.seed(t, "A", "초기화할 기억")
	f.seed(t, "B", "다른 채팅의 기억")
	for _, jobs := range f.jobs {
		if err := f.m.worker.Index(context.Background(), jobs); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.m.db.SetMemoryBudgets(1234, 2345); err != nil {
		t.Fatal(err)
	}
	saved, err := f.m.db.ModelSettings(f.m.mods.box)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := observe.LoadToken(filepath.Join(t.TempDir(), "synthetic-token.txt"))
	if err != nil {
		t.Fatal(err)
	}
	f.m.server.Token = tok
	f.m.status.workerEvent("index_failed", "chat:A", 0, fmt.Errorf("synthetic failure"))
	f.m.status.injected("A", store.Delivery{}, "", 1, 1, 1, nil, false, nil)
	cold, clearCold := backfillHandlers(f.m.pipe, f.m.worker, f.m.db, f.m.server)
	f.m.clearCold = clearCold
	// A pending cold run and queue must not survive reset.
	recCold := memEvent(1, "load", "cold", memRow(0, "user", "cold-u", "", "지난 입력"), memRow(1, "char", "cold-a", "g", "지난 답변"))
	if _, _, _, err := f.m.server.Apply(observe.Batch{Events: []json.RawMessage{recCold.Event}}); err != nil {
		t.Fatal(err)
	}
	if a := callMem(t, cold, "POST", "/memory/backfill", `{"chat_id":"cold"}`); a.Code != 200 || len(a.V["turns"].([]any)) == 0 {
		t.Fatal("cold run fixture was not queued")
	}
	clock := filepath.Join(t.TempDir(), "cache-clock.json")
	if err := f.m.status.requests.AttachClockFile(clock); err != nil {
		t.Fatal(err)
	}
	f.m.status.requests.begin("A", []store.TextPrint{cachePrint("user", "input")}, nil, time.Now())
	if _, err := os.Stat(clock); err != nil {
		t.Fatal(err)
	}
	keysBefore, _ := f.m.db.SessionKeys()
	for _, phrase := range []string{"", "전체 DB 초기화 ", " 전체 DB 초기화", "잘못된 문구"} {
		body, _ := json.Marshal(map[string]string{"phrase": phrase})
		a := callMem(t, f.m.reset, "POST", "/maintenance/reset", string(body))
		keys, _ := f.m.db.SessionKeys()
		if a.Code != 400 || len(keys) != len(keysBefore) {
			t.Fatalf("wrong phrase changed data: %s", a.Raw)
		}
	}
	a := callMem(t, f.m.reset, "POST", "/maintenance/reset", `{"phrase":"전체 DB 초기화"}`)
	if a.Code != 200 {
		t.Fatal(a.Raw)
	}
	if _, err := os.Stat(clock); !os.IsNotExist(err) {
		t.Fatalf("the reset kept the cache clock file: %v", err)
	}
	raw := dbSQL(t, f.m.db)
	rows, err := raw.Query(`SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE()`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	rows.Close()
	for _, table := range tables {
		if table == "settings" {
			continue
		}
		// ac2_schema and ac2_schema_meta are persistent schema metadata (version and migration
		// completion), like settings; it is not chat data.
		if table == "ac2_schema" || table == "ac2_schema_meta" {
			continue
		}
		var n int
		if err := raw.QueryRow("SELECT COUNT(*) FROM `" + table + "`").Scan(&n); err != nil || n != 0 {
			t.Fatalf("reset table %s rows=%d err=%v", table, n, err)
		}
	}
	var version int
	if err := raw.QueryRow(`SELECT schema_version FROM ac2_schema_meta WHERE id=1`).Scan(&version); err != nil || version != 20 {
		t.Fatalf("reset schema version=%d err=%v", version, err)
	}
	after, err := f.m.db.ModelSettings(f.m.mods.box)
	if err != nil || !reflect.DeepEqual(saved, after) {
		t.Fatal("saved model settings changed")
	}
	if c, s, _ := f.m.db.MemoryBudgets(); c != 1234 || s != 2345 {
		t.Fatal("budgets changed")
	}
	if f.m.server.Token != tok {
		t.Fatal("access token replaced")
	}
	if d := f.m.pipe.Diagnostics(); d["sessions"] != 0 || d["snapshots_applied"] != uint64(0) {
		t.Fatalf("pipeline not cleared %v", d)
	}
	d := f.m.worker.Diagnostics()
	for _, k := range []string{"generation_waiting_chats", "index_backlog_chats", "index_failures", "generation_retry_waiting_chats", "generation_given_up_turns"} {
		if d[k] != 0 {
			t.Fatalf("worker %s not cleared", k)
		}
	}
	v := getStatus(t, f.m.status)
	if len(v["activity"].([]any)) != 0 || v["injection"] != nil || v["embedding"].(map[string]any)["index_failing"] != false {
		t.Fatal("status history remained")
	}
	if p := callMem(t, cold, "GET", "/memory/backfill?chat_id=cold", ""); p.V["total"] != float64(0) {
		t.Fatal("cold run remained")
	}
	// Same boot and seq as before: reset must have cleared raw dedup and
	// pipeline progress as well as sessions/texts. New data is observed again.
	rec := memEvent(1, "load", "A", memRow(0, "user", "fresh", "", "새 관찰"))
	rec.Event = json.RawMessage(strings.Replace(string(rec.Event), `"boot_id":"b"`, `"boot_id":"A"`, 1))
	n, _, _, err := f.m.server.Apply(observe.Batch{Events: []json.RawMessage{rec.Event}})
	if err != nil || n != 1 {
		t.Fatalf("new observation n=%d err=%v", n, err)
	}
	f.m.pipe.WithSession("chat:A", func(s *lifecycle.Session) {
		if len(s.ActiveTurns()) != 1 || s.ActiveTurns()[0].Members[0].Data != "새 관찰" {
			t.Fatal("fresh observation not applied")
		}
	})
}

func TestMaintenanceResetWaitsForInFlightIndex(t *testing.T) {
	f := newMaintenanceFixture(t, "voyage-4-large")
	f.seed(t, "A", "진행 중인 색인")
	block, entered := make(chan struct{}), make(chan struct{}, 1)
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(block) }) })
	f.mu.Lock()
	f.block, f.entered = block, entered
	f.mu.Unlock()
	a := callMem(t, f.m.reindex, "POST", "/maintenance/reindex", `{"mode":"missing"}`)
	if a.Code != 200 {
		t.Fatal(a.Raw)
	}
	f.start(t)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("index did not start")
	}
	done := make(chan memAnswer, 1)
	go func() {
		done <- callMem(t, f.m.reset, "POST", "/maintenance/reset", `{"phrase":"전체 DB 초기화"}`)
	}()
	select {
	case a = <-done:
		if a.Code != 200 {
			t.Fatal(a.Raw)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reset did not cancel and drain the running index")
	}
	// The server's response gate is still closed: reset had to cancel the
	// in-flight HTTP request, then drain its failure before clearing state.
	release.Do(func() { close(block) })
	keys, err := f.m.db.SessionKeys()
	if err != nil || len(keys) != 0 {
		t.Fatal("running index restored chat data")
	}
	if d := f.m.worker.Diagnostics(); d["generation_waiting_chats"] != 0 || d["index_backlog_chats"] != 0 {
		t.Fatalf("work was restored: %v", d)
	}
	if v := getStatus(t, f.m.status); len(v["activity"].([]any)) != 0 || v["embedding"].(map[string]any)["state"] != "unknown" {
		t.Fatal("late index result restored status")
	}
}

func TestResetSurvivesClientDisconnectAfterAdmission(t *testing.T) {
	for _, tc := range []struct {
		name     string
		shutdown bool
	}{{name: "disconnect"}, {name: "shutdown", shutdown: true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMaintenanceFixture(t, "voyage-4-large")
			f.seed(t, "A", "retained until commit")
			base, stop := context.WithCancel(context.Background())
			defer stop()
			f.m.baseCtx = base
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			raw, err := sql.Open("mysql", os.Getenv("AC2_TEST_MARIADB_DSN")+"ac2_test_models")
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			holder, err := raw.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close()
			if _, err := holder.ExecContext(ctx, "LOCK TABLES raw_observations READ"); err != nil {
				t.Fatal(err)
			}
			unlock := func() {
				if _, err := holder.ExecContext(context.Background(), "UNLOCK TABLES"); err != nil {
					t.Error(err)
				}
			}
			defer unlock()

			req := httptest.NewRequestWithContext(ctx, "POST", "/maintenance/reset", strings.NewReader(`{"phrase":"전체 DB 초기화"}`))
			resp := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				f.m.reset(resp, req)
			}()
			eventuallyMaintenance(t, func() bool {
				var waiting int
				err := raw.QueryRow("SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE DB=DATABASE() AND INFO LIKE 'DELETE FROM %raw_observations%'").Scan(&waiting)
				return err == nil && waiting == 1
			})
			cancel()
			if tc.shutdown {
				stop()
			} else {
				unlock()
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("admitted reset did not finish")
			}
			keys, err := f.m.db.SessionKeys()
			if tc.shutdown {
				if resp.Code != 500 || err != nil || len(keys) != 1 {
					t.Fatalf("shutdown should roll back, response=%d keys=%v err=%v", resp.Code, keys, err)
				}
			} else if resp.Code != 200 || err != nil || len(keys) != 0 {
				t.Fatalf("disconnect should commit, response=%d keys=%v err=%v", resp.Code, keys, err)
			}
		})
	}
}

// A cold start after the data is reset: the backend has no record of the
// chat, and the run's request carries the plugin's fresh snapshot with the
// texts; the snapshot is read first and its earlier turns are asked for.
// Without it the run finds nothing (the reported bug); a snapshot whose
// texts came as fingerprints only asks the plugin to send them again.
func TestColdStartReadsTheSnapshotItCarries(t *testing.T) {
	f := newMaintenanceFixture(t, "voyage-4-large")
	cold, _ := backfillHandlers(f.m.pipe, f.m.worker, f.m.db, f.m.server)
	if a := callMem(t, cold, "POST", "/memory/backfill", `{"chat_id":"fresh"}`); a.Code != 200 || coldTurns(a) != 0 {
		t.Fatalf("no record, no snapshot: %d %s", a.Code, a.Raw)
	}
	snap := memEvent(1, "load", "fresh", memRow(0, "user", "f-u1", "", "첫 입력"), memRow(1, "char", "f-a1", "g1", "첫 답"),
		memRow(2, "user", "f-u2", "", "둘째 입력"), memRow(3, "char", "f-a2", "g2", "둘째 답"))
	batch, _ := json.Marshal(observe.Batch{Contract: observe.ContractVersion, Events: []json.RawMessage{snap.Event}})
	a := callMem(t, cold, "POST", "/memory/backfill", `{"chat_id":"fresh","observation":`+string(batch)+`}`)
	if a.Code != 200 || coldTurns(a) != 2 || a.V["resend_text"] != false {
		t.Fatalf("with the snapshot: %d %s", a.Code, a.Raw)
	}
	// texts as fingerprints only (the plugin thought they were sent): asked again
	hashOnly := observe.Record{Event: json.RawMessage(`{"boot_id":"b","seq":2,"hook":"load","stored_chat":{"chat_id":"other","rows":[{"i":0,"role":"user","chat_id":"o-u1","data":{"len":3,"h":"0000000000000001"}},{"i":1,"role":"char","chat_id":"o-a1","data":{"len":3,"h":"0000000000000002"}}]}}`)}
	batch, _ = json.Marshal(observe.Batch{Contract: observe.ContractVersion, Events: []json.RawMessage{hashOnly.Event}})
	if a := callMem(t, cold, "POST", "/memory/backfill", `{"chat_id":"other","observation":`+string(batch)+`}`); a.Code != 200 || a.V["resend_text"] != true {
		t.Fatalf("fingerprints only: %d %s", a.Code, a.Raw)
	}
}

func coldTurns(a memAnswer) int {
	l, _ := a.V["turns"].([]any)
	return len(l)
}
