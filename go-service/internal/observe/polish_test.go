package observe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// chatProcessor names the chats of its events (their "chat") and fails the
// batches of the chats in fail.
type chatProcessor struct {
	fakeProcessor
	fail map[string]error
}

func chatOf(raw json.RawMessage) string {
	var e struct {
		Chat string `json:"chat"`
	}
	_ = json.Unmarshal(raw, &e)
	return e.Chat
}

func (p *chatProcessor) Chats(events []json.RawMessage) []string {
	var out []string
	for _, raw := range events {
		if chat := chatOf(raw); chat != "" && !slices.Contains(out, chat) {
			out = append(out, chat)
		}
	}
	return out
}

func (p *chatProcessor) Process(records []Record) (bool, error) {
	for _, rec := range records {
		if err := p.fail[chatOf(rec.Event)]; err != nil {
			return false, err
		}
	}
	return false, nil
}

// batchOf is a batch with one event of each chat.
func batchOf(n int, chats ...string) Batch {
	b := Batch{Contract: ContractVersion}
	for _, chat := range chats {
		b.Events = append(b.Events, json.RawMessage(fmt.Sprintf(`{"chat":%q,"n":%d}`, chat, n)))
	}
	return b
}

// One chat's success does not end another chat's failure, nor have it logged
// anew; the chat's own success does, or a reset.
func TestPolishAFailureLastsUntilItsChatSucceeds(t *testing.T) {
	var logs bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	now := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	s := NewServer(quietSink{})
	s.now = func() time.Time { return now }
	saveFailed := errors.New("save failed")
	p := &chatProcessor{fail: map[string]error{"A": saveFailed}}
	s.After = p
	apply := func(chats ...string) {
		t.Helper()
		var want error
		for _, chat := range chats {
			if want == nil {
				want = p.fail[chat]
			}
		}
		if _, _, _, err := s.Apply(batchOf(1, chats...)); !errors.Is(err, want) {
			t.Fatalf("%v: %v, want %v", chats, err, want)
		}
	}
	streak := func(want uint64) {
		t.Helper()
		if got := s.ObservationState(); got.ConsecutiveFailures != want || got.Failing != (want > 0) {
			t.Fatalf("failure state %+v, want a streak of %d", got, want)
		}
	}

	for i := 0; i < 3; i++ {
		apply("A")
		apply("B")
		now = now.Add(10 * time.Second)
	}
	apply() // a batch of no chat
	streak(3)
	if n := strings.Count(logs.String(), "observation failed"); n != 1 || s.suppressedLogs != 2 {
		t.Fatalf("%d log lines, %d left out: %s", n, s.suppressedLogs, &logs)
	}
	// a batch to be sent again whole is no success
	p.fail["A"] = ErrNeedFull
	apply("A")
	streak(3)
	delete(p.fail, "A")
	apply("A", "B")
	streak(0)
	if s.suppressedLogs != 0 || s.lastLoggedErr != "" {
		t.Fatal("the streak's log was kept")
	}

	// each failed chat has to succeed
	p.fail["A"], p.fail["C"] = saveFailed, saveFailed
	apply("A")
	apply("C")
	delete(p.fail, "A")
	apply("A")
	streak(2)
	delete(p.fail, "C")
	apply("C")
	streak(0)

	p.fail["A"] = saveFailed
	apply("A")
	if err := s.Reset(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	streak(0)
	p.fail["C"] = saveFailed
	apply("C")
	delete(p.fail, "C")
	apply("C")
	streak(0) // chat A's failure went with the reset
}

// A batch that failed and is never sent again does not keep the backend
// failing for good.
func TestPolishAnAbandonedFailureEnds(t *testing.T) {
	oldWriter := log.Writer()
	log.SetOutput(&bytes.Buffer{})
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	now := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	s := NewServer(quietSink{})
	s.now = func() time.Time { return now }
	s.After = &chatProcessor{fail: map[string]error{"A": errors.New("save failed")}}
	if _, _, _, err := s.Apply(batchOf(1, "A")); err == nil {
		t.Fatal("fixture: chat A did not fail")
	}
	for _, step := range []struct {
		after   time.Duration
		failing bool
	}{{failureAbandoned - time.Second, true}, {time.Second, false}} {
		now = now.Add(step.after)
		if _, _, _, err := s.Apply(batchOf(1, "B")); err != nil {
			t.Fatal(err)
		}
		if got := s.ObservationState(); got.Failing != step.failing {
			t.Fatalf("after %v more: %+v", step.after, got)
		}
	}
}

// Each chat's failure is abandoned on its own: another chat's later failure
// does not keep it.
func TestCloseoutAnAbandonedFailureEndsOnItsOwn(t *testing.T) {
	oldWriter := log.Writer()
	log.SetOutput(&bytes.Buffer{})
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	start := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	now := start
	s := NewServer(quietSink{})
	s.now = func() time.Time { return now }
	saveFailed := errors.New("save failed")
	p := &chatProcessor{fail: map[string]error{"A": saveFailed, "B": saveFailed, "C": saveFailed}}
	s.After = p
	apply := func(after time.Duration, chat string, failing bool) {
		t.Helper()
		now = start.Add(after)
		if _, _, _, err := s.Apply(batchOf(1, chat)); !errors.Is(err, p.fail[chat]) {
			t.Fatalf("chat %s: %v", chat, err)
		}
		if got := s.ObservationState(); got.Failing != failing {
			t.Fatalf("chat %s after %v: %+v", chat, after, got)
		}
	}
	apply(0, "A", true)
	apply(9*time.Minute, "B", true)
	delete(p.fail, "B")
	apply(9*time.Minute+30*time.Second, "B", true) // chat A may still come again
	apply(11*time.Minute, "B", false)
	if len(s.failing) != 0 {
		t.Fatalf("still failing: %v", s.failing)
	}

	// a failure not abandoned yet stays when an older one ends
	apply(20*time.Minute, "A", true)
	apply(29*time.Minute, "C", true)
	apply(31*time.Minute, "B", true)
	if _, ok := s.failing["C"]; !ok || len(s.failing) != 1 {
		t.Fatalf("failing: %v, want chat C", s.failing)
	}
}

// orderSink notes the batches of chat A in the order they are written; the
// first one waits for release.
type orderSink struct {
	mu               sync.Mutex
	order            []string
	entered, release chan struct{}
}

func (k *orderSink) Write(records []Record) ([]Record, error) {
	if chatOf(records[0].Event) != "A" {
		return records, nil
	}
	k.mu.Lock()
	first := len(k.order) == 0
	k.order = append(k.order, string(records[0].Event))
	k.mu.Unlock()
	if first {
		close(k.entered)
		<-k.release
	}
	return records, nil
}

func (k *orderSink) Ready() error { return nil }

// The batches of a chat go in one after another in the order they came, those
// of another chat meanwhile.
func TestPolishBatchesOfAChatKeepTheirOrder(t *testing.T) {
	sink := &orderSink{entered: make(chan struct{}), release: make(chan struct{})}
	s := NewServer(sink)
	s.After = &chatProcessor{}
	last := func() chan struct{} {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.lastIn["A"]
	}
	const batches = 6
	done := make(chan error, batches)
	var want []string
	for i := 1; i <= batches; i++ {
		batch, before := batchOf(i, "A", "C"), last()
		want = append(want, string(batch.Events[0]))
		go func() {
			_, _, _, err := s.Apply(batch)
			done <- err
		}()
		for deadline := time.Now().Add(20 * time.Second); last() == before; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("batch %d did not come in", i)
			}
		}
	}
	<-sink.entered
	other := make(chan error, 1)
	go func() {
		_, _, _, err := s.Apply(batchOf(1, "B"))
		other <- err
	}()
	select {
	case err := <-other:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("another chat waits")
	}
	if len(done) != 0 {
		t.Error("a batch overtook the one being written")
	}
	close(sink.release)
	for i := 0; i < batches; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("still waiting")
		}
	}
	if !slices.Equal(sink.order, want) {
		t.Fatalf("written in the order %v", sink.order)
	}
	if len(s.lastIn) != 0 {
		t.Fatalf("%d chats still have a batch", len(s.lastIn))
	}
}
