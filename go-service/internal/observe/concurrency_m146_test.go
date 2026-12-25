package observe

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

const oneEvent = `{"contract":"observation.v1","events":[{"boot_id":"b","seq":1,"hook":"input"}]}`

// quietSink takes everything, from several batches at once.
type quietSink struct{}

func (quietSink) Write(r []Record) ([]Record, error) { return r, nil }
func (quietSink) Ready() error                       { return nil }

func observeReply(t *testing.T, s *Server) (int, map[string]any) {
	t.Helper()
	rec := do(t, s.Handler(), "POST", "/observe", oneEvent)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return rec.Code, body
}

// M-146: a reset ends the failure streak, its time and what was logged of
// it; a reset that failed leaves them as they were.
func TestM146ResetClearsTheFailureStreak(t *testing.T) {
	s := NewServer(quietSink{})
	p := &fakeProcessor{err: errors.New("save failed")}
	s.After = p
	for i := 0; i < 3; i++ {
		if status, _ := observeReply(t, s); status != 500 {
			t.Fatalf("status %d", status)
		}
	}
	before := s.ObservationState()
	if !before.Failing || before.ConsecutiveFailures != 3 || before.WriteFailures != 3 || before.LastErrorAt.IsZero() || s.suppressedLogs != 2 {
		t.Fatalf("fixture: %+v, %d suppressed", before, s.suppressedLogs)
	}
	failed := errors.New("reset failed")
	if err := s.Reset(func() error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("reset: %v", err)
	}
	if after := s.ObservationState(); after != before || s.suppressedLogs != 2 || s.lastLoggedErr == "" || s.received != 3 {
		t.Fatalf("a failed reset changed %+v to %+v", before, after)
	}
	if err := s.Reset(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if after := s.ObservationState(); after != (ObservationState{}) {
		t.Fatalf("after a reset: %+v", after)
	}
	if s.suppressedLogs != 0 || s.lastLoggedErr != "" || !s.lastLoggedAt.IsZero() || !s.lastFailureAt.IsZero() || s.received != 0 {
		t.Fatal("a reset kept some of the failure streak")
	}
	// the next failure is the first of a new streak
	observeReply(t, s)
	if after := s.ObservationState(); after.ConsecutiveFailures != 1 || s.suppressedLogs != 0 {
		t.Fatalf("the first failure after a reset: %+v", after)
	}
}

// A delta without its base is answered with need_full: not a success the
// plugin could take as stored, and no failure.
func TestObserveNeedFullIsNoFailure(t *testing.T) {
	s := NewServer(quietSink{})
	p := &fakeProcessor{err: fmt.Errorf("batch: %w", ErrNeedFull)}
	s.After = p
	status, body := observeReply(t, s)
	if status != 200 || body["status"] != "need_full" || body["need_full"] != true || body["stored"] != 1.0 || body["delta"] != nil {
		t.Fatalf("status %d, %v", status, body)
	}
	if state := s.ObservationState(); state != (ObservationState{}) {
		t.Fatalf("counted as a failure: %+v", state)
	}
	p.err = nil
	if status, body = observeReply(t, s); status != 200 || body["status"] != "ok" || body["need_full"] != nil {
		t.Fatalf("status %d, %v", status, body)
	}
}

// Only a backend that applies observations says it reads deltas.
func TestObserveSaysItReadsDeltas(t *testing.T) {
	s := NewServer(quietSink{})
	if status, body := observeReply(t, s); status != 200 || body["delta"] != nil {
		t.Fatalf("no processor: %d %v", status, body)
	}
	s.After = &fakeProcessor{}
	if status, body := observeReply(t, s); status != 200 || body["delta"] != 1.0 {
		t.Fatalf("with a processor: %d %v", status, body)
	}
}

// meetingProcessor returns once two batches are in it at the same time.
type meetingProcessor struct {
	fakeProcessor
	in  atomic.Int32
	met chan struct{}
}

func (m *meetingProcessor) Process([]Record) (bool, error) {
	if m.in.Add(1) == 2 {
		close(m.met)
	}
	select {
	case <-m.met:
		return false, nil
	case <-time.After(20 * time.Second):
		return false, errors.New("the other batch did not come in")
	}
}

// M-124: a batch does not wait for another chat's batch at the server.
func TestM124BatchesAreAppliedAtTheSameTime(t *testing.T) {
	s := NewServer(quietSink{})
	s.After = &meetingProcessor{met: make(chan struct{})}
	batch := Batch{Contract: ContractVersion, Events: []json.RawMessage{json.RawMessage(`{"hook":"input"}`)}}
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, _, _, err := s.Apply(batch)
			errs <- err
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

// waitingProcessor stays in a batch until told.
type waitingProcessor struct {
	fakeProcessor
	entered, release chan struct{}
}

func (w *waitingProcessor) Process([]Record) (bool, error) {
	close(w.entered)
	<-w.release
	return false, nil
}

// A reset still waits for the batch being applied.
func TestM146ResetWaitsForTheRunningBatch(t *testing.T) {
	s := NewServer(quietSink{})
	p := &waitingProcessor{entered: make(chan struct{}), release: make(chan struct{})}
	s.After = p
	applied := make(chan struct{})
	go func() {
		defer close(applied)
		_, _, _, _ = s.Apply(Batch{Contract: ContractVersion, Events: []json.RawMessage{json.RawMessage(`{"hook":"input"}`)}})
	}()
	<-p.entered
	var released atomic.Bool
	reset := make(chan error, 1)
	go func() {
		reset <- s.Reset(func() error {
			if !released.Load() {
				return errors.New("reset during a batch")
			}
			return nil
		})
	}()
	time.Sleep(20 * time.Millisecond)
	released.Store(true)
	close(p.release)
	<-applied
	if err := <-reset; err != nil {
		t.Fatal(err)
	}
}
