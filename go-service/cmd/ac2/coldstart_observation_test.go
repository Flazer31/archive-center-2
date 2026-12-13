package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
)

const testObservationError = "max_allowed_packet exceeded; password=private-example"

type observationTestSink struct{ err error }

func (s *observationTestSink) Write(records []observe.Record) ([]observe.Record, error) {
	if s.err != nil {
		return nil, s.err
	}
	return records, nil
}

func (s *observationTestSink) Ready() error { return nil }

func TestStatusObservationFailureAndRecovery(t *testing.T) {
	sink := &observationTestSink{err: errors.New(testObservationError)}
	worker := generate.NewWorker(nil, nil, "", time.Minute)
	st := newStatus(nil, &models{}, worker)
	initial := getStatus(t, st)
	if obs := initial["observation"].(map[string]any); obs["failing"] != false || obs["write_failures"] != float64(0) || obs["db_max_allowed_packet"] != nil {
		t.Fatalf("initial observation = %v", obs)
	}
	st.observe = observe.NewServer(sink)
	batch := observe.Batch{Events: []json.RawMessage{json.RawMessage(`{}`)}}
	if _, _, _, err := st.observe.Apply(batch); err == nil {
		t.Fatal("expected observation failure")
	}
	failing := getStatus(t, st)
	obs := failing["observation"].(map[string]any)
	lastAt, _ := obs["last_error_at"].(string)
	lastError, _ := obs["last_error"].(string)
	if at, err := time.Parse(time.RFC3339, lastAt); err != nil || !at.Equal(st.observe.ObservationState().LastErrorAt.Truncate(time.Second)) ||
		obs["failing"] != true || obs["consecutive_failures"] != float64(1) || obs["write_failures"] != float64(1) ||
		obs["packet_too_large"] != true || !strings.Contains(lastError, "max_allowed_packet") || strings.Contains(lastError, "private-example") {
		t.Fatalf("failing observation = %v", obs)
	}
	sink.err = nil
	if _, _, _, err := st.observe.Apply(batch); err != nil {
		t.Fatal(err)
	}
	recovered := getStatus(t, st)
	obs = recovered["observation"].(map[string]any)
	if obs["failing"] != false || obs["consecutive_failures"] != float64(0) || obs["write_failures"] != float64(1) ||
		obs["packet_too_large"] != false || obs["last_error"] != "" || obs["last_error_at"] != nil ||
		failing["chip"] != initial["chip"] || recovered["chip"] != initial["chip"] {
		t.Fatalf("recovered observation = %v, chip = %v", obs, recovered["chip"])
	}
}

// A chat with no history needs only these store operations for preview and backfill.
type emptyBackfillPipelineStore struct{ pipeline.Store }

func (emptyBackfillPipelineStore) LoadSession(string) (*lifecycle.Session, bool, error) {
	return nil, false, nil
}

type emptyBackfillGenerationStore struct{ generate.Store }

func (emptyBackfillGenerationStore) DoneKeys(string) (map[string]bool, error) { return nil, nil }
func (emptyBackfillGenerationStore) Grants(string) (map[int]bool, error)      { return nil, nil }
func (emptyBackfillGenerationStore) Grant(string, []memory.Source) error      { return nil }

type backfillObservationStore struct {
	emptyBackfillGenerationStore
	session *lifecycle.Session
	grants  map[int]bool
}

func (s *backfillObservationStore) LoadSession(key string) (*lifecycle.Session, bool, error) {
	return s.session, s.session != nil && s.session.Key == key, nil
}

func (s *backfillObservationStore) SaveSession(session *lifecycle.Session, _ []lifecycle.Event, _ []lifecycle.Rename) error {
	s.session = session
	return nil
}

func (*backfillObservationStore) RawTextsOf(string, func(json.RawMessage)) error { return nil }

func (s *backfillObservationStore) Grants(string) (map[int]bool, error) { return s.grants, nil }

func (s *backfillObservationStore) Grant(_ string, sources []memory.Source) error {
	for _, source := range sources {
		s.grants[source.Turn] = true
	}
	return nil
}

func TestBackfillWaitsForUnknownObservationTexts(t *testing.T) {
	const key = "chat:C"
	db := &backfillObservationStore{grants: map[int]bool{}}
	seed := memEvent(1, "load", "C", memRow(0, "user", "u1", "", "Earlier prompt"),
		memRow(1, "char", "a1", "g1", "Stale reply"))
	if resend, err := pipeline.New(db).Process([]observe.Record{seed}); err != nil || resend {
		t.Fatalf("seed stale turn: resend_text=%v, err=%v", resend, err)
	}
	pipe := pipeline.New(db)
	server := observe.NewServer(&observationTestSink{})
	server.After = pipe
	worker := generate.NewWorker(db, nil, "", time.Minute)
	h, _ := backfillHandlers(pipe, worker, nil, server)

	const body = `{"chat_id":"C","observation":{"contract":"observation.v1","events":[
		{"boot_id":"b","seq":2,"hook":"load","stored_chat":{"chat_id":"C","rows":[
			{"i":0,"role":"user","chat_id":"u1","data":{"len":3,"h":"0000000000000001"}},
			{"i":1,"role":"char","chat_id":"a1","generation_id":"g1","data":{"len":3,"h":"0000000000000002"}}
		]}}]}}`
	a := callMem(t, h, http.MethodPost, "/memory/backfill", body)
	turns, ok := a.V["turns"].([]any)
	if a.Code != http.StatusOK || a.V["resend_text"] != true || !ok || len(turns) != 0 {
		t.Errorf("backfill with unknown fingerprints: %d %s", a.Code, a.Raw)
	}
	if grants, err := db.Grants(key); err != nil || len(grants) != 0 {
		t.Errorf("backfill grants for stale turn: %v, err=%v", grants, err)
	}
}

func TestBackfillObservationFailureAndRecovery(t *testing.T) {
	sink := &observationTestSink{err: errors.New(testObservationError)}
	server := observe.NewServer(sink)
	worker := generate.NewWorker(emptyBackfillGenerationStore{}, nil, "", time.Minute)
	h, _ := backfillHandlers(pipeline.New(emptyBackfillPipelineStore{}), worker, nil, server)
	call := func(method, path, body string, wantStatus int) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		var v map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != wantStatus || rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "private-example") {
			t.Fatalf("unsanitized response: %s", rec.Body.String())
		}
		return v
	}
	const withObservation = `{"chat_id":"C","observation":{"contract":"observation.v1","events":[{"hook":"load"}]}}`
	failed := call(http.MethodPost, "/memory/backfill", withObservation, http.StatusInternalServerError)
	message, _ := failed["message"].(string)
	if failed["code"] != observe.CodeStoreWriteFailed || failed["packet_too_large"] != true || !strings.Contains(message, "max_allowed_packet") {
		t.Fatalf("backfill failure = %v", failed)
	}
	for _, response := range []map[string]any{
		call(http.MethodGet, "/memory/backfill/preview?chat_id=C", "", http.StatusOK),
		call(http.MethodPost, "/memory/backfill/preview", withObservation, http.StatusOK),
		call(http.MethodPost, "/memory/backfill", `{"chat_id":"C"}`, http.StatusOK),
	} {
		if response["observation_failing"] != true || response["observation_failures"] != float64(1) ||
			response["observation_error"] != message || response["observation_packet_too_large"] != true {
			t.Fatalf("observation warning = %v", response)
		}
	}
	sink.err = errors.New("disk full")
	failed = call(http.MethodPost, "/memory/backfill", withObservation, http.StatusInternalServerError)
	if failed["code"] != observe.CodeStoreWriteFailed || failed["packet_too_large"] != false || failed["message"] != "disk full" {
		t.Fatalf("non-packet failure = %v", failed)
	}
	sink.err = nil
	for _, response := range []map[string]any{
		call(http.MethodPost, "/memory/backfill", withObservation, http.StatusOK),
		call(http.MethodGet, "/memory/backfill/preview?chat_id=C", "", http.StatusOK),
	} {
		for key := range response {
			if strings.HasPrefix(key, "observation_") {
				t.Fatalf("stale observation warning = %v", response)
			}
		}
	}
}

type backfillPadding struct{ remaining int }

func (p *backfillPadding) Read(b []byte) (int, error) {
	if p.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(b), p.remaining)
	for i := range b[:n] {
		b[i] = ' '
	}
	p.remaining -= n
	return n, nil
}

func TestBackfillRejectsOversizedObservationBody(t *testing.T) {
	h, _ := backfillHandlers(nil, nil, nil, nil)
	const validJSON = `{"chat_id":"C"}`
	// Unknown length, with a complete JSON object before the oversized tail.
	padding := &backfillPadding{remaining: observe.MaxBodyBytes + 10}
	body := io.MultiReader(strings.NewReader(validJSON), padding)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/memory/backfill", body))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "too large") ||
		padding.remaining != len(validJSON)+9 {
		t.Fatalf("oversized body = %d %s, unread padding = %d", rec.Code, rec.Body.String(), padding.remaining)
	}
	req := httptest.NewRequest(http.MethodPost, "/memory/backfill/preview", strings.NewReader(validJSON))
	req.ContentLength = observe.MaxBodyBytes + 1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "too large") {
		t.Fatalf("oversized content length = %d %s", rec.Code, rec.Body.String())
	}
}
