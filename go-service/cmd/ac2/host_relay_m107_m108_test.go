package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// m107Decider answers every question after a moment and counts the requests
// open at once.
type m107Decider struct {
	mu              sync.Mutex
	now, most, asks int
}

func (d *m107Decider) Ask(_ context.Context, _ string, qs []provider.Question) (provider.Answers, error) {
	d.mu.Lock()
	d.asks++
	d.now++
	d.most = max(d.most, d.now)
	d.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	yes := map[string]float64{}
	for _, q := range qs {
		yes[q.ID] = 0.1
	}
	d.mu.Lock()
	d.now--
	d.mu.Unlock()
	return provider.Answers{Yes: yes, Calls: 1}, nil
}

func (d *m107Decider) Model() string { return "m107" }

func (d *m107Decider) Connection() (string, string, string) {
	return provider.HostProviderID, "", "m107"
}

// One basic line and 193 wide ones are 1 + 4 requests: with the slots of one
// preprocessing they are never five at once.
func TestM107BothGroupsShareFourSlots(t *testing.T) {
	d := &m107Decider{}
	if !decidesOnHost(d) {
		t.Fatal("the fixture is not a Host decision model")
	}
	var wide []string
	for i := range 193 {
		wide = append(wide, fmt.Sprintf("wide-%d", i))
	}
	state := t.Name() + time.Now().String() // nothing cached from another run
	line := func(id string) string { return "line " + id }
	slots := newPrepSlots()
	var wg sync.WaitGroup
	for _, ids := range [][]string{{"basic-0"}, wide} {
		wg.Go(func() {
			var rec store.PreprocessRecord
			got, err := askUnrelatedIn(t.Context(), slots, d, state, ids, line, &rec)
			if err != nil || len(got) != len(ids) || rec.Asked != len(ids) {
				t.Errorf("%d lines: %d answers, asked %d, %v", len(ids), len(got), rec.Asked, err)
			}
		})
	}
	wg.Wait()
	if d.asks != 5 || d.most > relaySlots {
		t.Fatalf("%d requests, %d at once; want 5, at most %d", d.asks, d.most, relaySlots)
	}
	if prepParallel > relaySlots {
		t.Fatalf("a preprocessing sends %d at once, the plugin runs %d", prepParallel, relaySlots)
	}
}

type m107Result struct {
	text string
	err  error
}

func m107Call(ctx context.Context, b *relayBroker, prompt string) <-chan m107Result {
	out := make(chan m107Result, 1)
	go func() {
		text, err := b.Call(ctx, provider.HostRequest{Prompt: prompt})
		out <- m107Result{text, err}
	}()
	return out
}

// m107Poll polls as the plugin does: its boot id and nothing else.
func m107Poll(t *testing.T, b *relayBroker) (relayDelivery, map[string]any) {
	t.Helper()
	a := callMem(t, b.pollHandler, "POST", "/host-relay/poll", `{"boot_id":"tab"}`)
	var job relayDelivery
	if a.Code != 200 || json.Unmarshal([]byte(a.Raw), &job) != nil || job.ID == "" {
		t.Fatalf("poll = %d %s", a.Code, a.Raw)
	}
	return job, a.V
}

func m107Complete(t *testing.T, b *relayBroker, job relayDelivery, ok bool, content string) bool {
	t.Helper()
	body, _ := json.Marshal(relayCompletion{ID: job.ID, BootID: job.BootID, OK: ok, Content: content})
	a := callMem(t, b.completeHandler, "POST", "/host-relay/complete", string(body))
	accepted, isBool := a.V["accepted"].(bool)
	if a.Code != 200 || !isBool {
		t.Fatalf("complete = %d %s", a.Code, a.Raw)
	}
	return accepted
}

// m107Fill gives the plugin all the jobs it runs at once.
func m107Fill(ctx context.Context, t *testing.T, b *relayBroker) ([]relayDelivery, []<-chan m107Result) {
	t.Helper()
	var jobs []relayDelivery
	var calls []<-chan m107Result
	for i := range relaySlots {
		calls = append(calls, m107Call(ctx, b, fmt.Sprintf("held-%d", i)))
		job, _ := m107Poll(t, b)
		jobs = append(jobs, job)
	}
	return jobs, calls
}

// A plugin that runs four jobs does not poll until one ends. The fifth job
// waits for it past the grace, and the next poll gets it.
func TestM107FifthJobWaitsForAFreeSlot(t *testing.T) {
	b := newRelayBroker()
	b.grace = 200 * time.Millisecond
	jobs, calls := m107Fill(t.Context(), t, b)

	fifth := m107Call(t.Context(), b, "fifth")
	select {
	case r := <-fifth:
		t.Fatalf("the fifth job did not wait: %+v", r)
	case <-time.After(4 * b.grace):
	}
	if !m107Complete(t, b, jobs[2], true, "answer") {
		t.Fatal("a running job's answer was refused")
	}
	if r := <-calls[2]; r.err != nil || r.text != "answer" {
		t.Fatalf("held job = %+v", r)
	}
	job, _ := m107Poll(t, b)
	if job.Prompt != "fifth" {
		t.Fatalf("the free slot got %q", job.Prompt)
	}
	if !m107Complete(t, b, job, true, "fifth answer") {
		t.Fatal("the fifth answer was refused")
	}
	if r := <-fifth; r.err != nil || r.text != "fifth answer" {
		t.Fatalf("fifth = %+v", r)
	}

	// three jobs held, a slot free and no poll: the plugin is gone
	time.Sleep(b.grace)
	started := time.Now()
	if r := <-m107Call(t.Context(), b, "nobody asks"); r.err == nil || r.err.Error() != "host_relay_offline" {
		t.Fatalf("with a slot free and no poll = %+v", r)
	}
	if took := time.Since(started); took > 10*b.grace {
		t.Fatalf("offline after %v, grace %v", took, b.grace)
	}
}

// Waiting for a slot spends the job's own time and never more.
func TestM107WaitingJobEndsAtItsOwnDeadline(t *testing.T) {
	b := newRelayBroker()
	b.grace = 150 * time.Millisecond
	m107Fill(t.Context(), t, b)
	ctx, cancel := context.WithTimeout(t.Context(), 4*b.grace)
	defer cancel()
	if r := <-m107Call(ctx, b, "waits"); !errors.Is(r.err, context.DeadlineExceeded) {
		t.Fatalf("waiting job = %+v, want its deadline", r)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.jobs) != relaySlots {
		t.Fatalf("%d jobs left, want the %d held", len(b.jobs), relaySlots)
	}
}

// Without a plugin, or with one that is gone and holds nothing, a job is
// refused after the grace.
func TestM107OfflineWithoutAPlugin(t *testing.T) {
	b := newRelayBroker()
	b.grace, b.pollTime = 150*time.Millisecond, 10*time.Millisecond
	offline := func(when string) {
		t.Helper()
		if r := <-m107Call(t.Context(), b, when); r.err == nil || r.err.Error() != "host_relay_offline" {
			t.Fatalf("%s: %+v", when, r)
		}
	}
	offline("no plugin ever polled")
	if a := callMem(t, b.pollHandler, "POST", "/host-relay/poll", `{"boot_id":"tab"}`); a.Code != 204 {
		t.Fatalf("idle poll = %d %s", a.Code, a.Raw)
	}
	offline("a plugin polled and is gone")

	b.pollTime = 5 * time.Second
	ctx, cancel := context.WithCancel(t.Context())
	_, calls := m107Fill(ctx, t, b)
	cancel()
	for _, call := range calls {
		<-call
	}
	time.Sleep(b.grace)
	offline("a full plugin is gone and holds nothing")
}

// A 2.0 plugin polls while it runs four jobs and refuses the fifth itself.
func TestM107PluginThatPollsWhileFullStillRefuses(t *testing.T) {
	b := newRelayBroker()
	m107Fill(t.Context(), t, b)
	fifth := m107Call(t.Context(), b, "fifth")
	job, _ := m107Poll(t, b)
	if job.Prompt != "fifth" || !m107Complete(t, b, job, false, "") {
		t.Fatalf("fifth claim = %+v", job)
	}
	if r := <-fifth; r.err == nil || r.err.Error() != "host_relay_failed" {
		t.Fatalf("refused job = %+v", r)
	}
}

// f04Beat polls as the 2.1 plugin does: it tells the jobs it runs.
func f04Beat(t *testing.T, b *relayBroker, running ...string) memAnswer {
	t.Helper()
	return callMem(t, b.pollHandler, "POST", "/host-relay/poll?running="+strings.Join(running, ","), `{"boot_id":"tab"}`)
}

func f04IDs(jobs []relayDelivery) []string {
	var ids []string
	for _, job := range jobs {
		ids = append(ids, job.ID)
	}
	return ids
}

// The callers of four running jobs give up before the deadline. The plugin is
// told at once, and a new call waits for the slot it lets go instead of
// finding it offline.
func TestF04CancelledJobsAreToldAndTheNextCallRuns(t *testing.T) {
	b := newRelayBroker()
	b.grace, b.beat = 200*time.Millisecond, 5*time.Second
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	jobs, calls := m107Fill(ctx, t, b)
	ids := f04IDs(jobs)

	told := make(chan memAnswer, 1)
	go func() { told <- f04Beat(t, b, ids...) }()
	time.Sleep(50 * time.Millisecond) // the plugin's poll is held
	cancelled := time.Now()
	cancel()
	for _, call := range calls {
		if r := <-call; !errors.Is(r.err, context.Canceled) {
			t.Fatalf("cancelled job = %+v", r)
		}
	}
	next := m107Call(t.Context(), b, "next")

	// each poll tells what ended by then; the plugin polls on until all did
	left := slices.Clone(ids)
	for a := <-told; len(left) > 0; a = f04Beat(t, b, left...) {
		var got struct {
			ID        string   `json:"id"`
			Cancelled []string `json:"cancelled_ids"`
		}
		if a.Code != 200 || json.Unmarshal([]byte(a.Raw), &got) != nil || got.ID != "" || len(got.Cancelled) == 0 {
			t.Fatalf("poll of a full plugin = %d %s", a.Code, a.Raw)
		}
		left = slices.DeleteFunc(left, func(id string) bool { return slices.Contains(got.Cancelled, id) })
		if len(left) == 0 {
			break
		}
	}
	if took := time.Since(cancelled); took > b.beat/2 {
		t.Fatalf("told after %v", took)
	}

	a := f04Beat(t, b)
	var job relayDelivery
	if a.Code != 200 || json.Unmarshal([]byte(a.Raw), &job) != nil || job.Prompt != "next" {
		t.Fatalf("poll with free slots = %d %s", a.Code, a.Raw)
	}
	if !m107Complete(t, b, job, true, "answer") {
		t.Fatal("the next answer was refused")
	}
	if r := <-next; r.err != nil || r.text != "answer" {
		t.Fatalf("next = %+v", r)
	}
}

// Until the plugin says that it let a cancelled job go, its slot is taken: a
// call past the grace waits and is not told that the plugin is offline.
func TestF04CancelledSlotStaysTakenUntilReleased(t *testing.T) {
	b := newRelayBroker()
	b.grace = 150 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	jobs, calls := m107Fill(ctx, t, b)
	cancel()
	for _, call := range calls {
		<-call
	}
	next := m107Call(t.Context(), b, "next")
	select {
	case r := <-next:
		t.Fatalf("the plugin still runs four jobs: %+v", r)
	case <-time.After(4 * b.grace):
	}
	if m107Complete(t, b, jobs[0], true, "nobody waits") {
		t.Fatal("a cancelled job's answer was accepted")
	}
	job, _ := m107Poll(t, b)
	if job.Prompt != "next" || !m107Complete(t, b, job, true, "answer") {
		t.Fatalf("the free slot got %+v", job)
	}
	if r := <-next; r.err != nil || r.text != "answer" {
		t.Fatalf("next = %+v", r)
	}
}

// A full plugin gets no job, only the word that it is there, and a job of its
// own that still has its caller is never told as cancelled.
func TestF04FullPluginGetsNoJob(t *testing.T) {
	b := newRelayBroker()
	b.beat = 100 * time.Millisecond
	jobs, _ := m107Fill(t.Context(), t, b)
	next := m107Call(t.Context(), b, "next")
	if a := f04Beat(t, b, f04IDs(jobs)...); a.Code != 204 {
		t.Fatalf("poll of a full plugin = %d %s", a.Code, a.Raw)
	}
	if !m107Complete(t, b, jobs[0], true, "answer") {
		t.Fatal("a running job's answer was refused")
	}
	a := f04Beat(t, b, f04IDs(jobs[1:])...)
	var job relayDelivery
	if a.Code != 200 || json.Unmarshal([]byte(a.Raw), &job) != nil || job.Prompt != "next" {
		t.Fatalf("poll with a free slot = %d %s", a.Code, a.Raw)
	}
	if !m107Complete(t, b, job, true, "done") {
		t.Fatal("the next answer was refused")
	}
	if r := <-next; r.err != nil || r.text != "done" {
		t.Fatalf("next = %+v", r)
	}
}

// A tab closed with four jobs and no last word: once it was not heard of for
// a while a new call is refused after the grace, not at the jobs' deadline.
// While it polls it counts as there, however long its jobs run.
func TestP203VanishedFullPluginIsOffline(t *testing.T) {
	b := newRelayBroker()
	if b.silence > 6*time.Second || b.grace > 3*time.Second || b.beat >= b.silence {
		t.Fatalf("a closed tab is noticed after %v, grace %v, beat %v", b.silence, b.grace, b.beat)
	}
	b.grace, b.beat, b.silence = 150*time.Millisecond, 100*time.Millisecond, 400*time.Millisecond
	jobs, _ := m107Fill(t.Context(), t, b)

	next := m107Call(t.Context(), b, "waits")
	for began := time.Now(); time.Since(began) < 3*b.silence; {
		if a := f04Beat(t, b, f04IDs(jobs)...); a.Code != 204 {
			t.Fatalf("poll of a full plugin = %d %s", a.Code, a.Raw)
		}
	}
	select {
	case r := <-next:
		t.Fatalf("the plugin polls and runs four jobs: %+v", r)
	default:
	}

	// no poll any more
	if r := <-next; r.err == nil || r.err.Error() != "host_relay_offline" {
		t.Fatalf("waiting call = %+v", r)
	}
	started := time.Now()
	if r := <-m107Call(t.Context(), b, "after"); r.err == nil || r.err.Error() != "host_relay_offline" {
		t.Fatalf("call to a closed tab = %+v", r)
	}
	if took := time.Since(started); took > 10*b.grace {
		t.Fatalf("offline after %v, grace %v", took, b.grace)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.jobs) != relaySlots {
		t.Fatalf("%d jobs left, want the %d held", len(b.jobs), relaySlots)
	}
}

// The delivery tells the time left, an answer after it is not accepted, and
// the next job goes as usual.
func TestM108RemainingTimeAndLateAnswer(t *testing.T) {
	b := newRelayBroker()
	b.lease = 250 * time.Millisecond
	call := m107Call(t.Context(), b, "slow")
	job, raw := m107Poll(t, b)
	left, ok := raw["remaining_ms"].(float64)
	if !ok || left <= 0 || left > 250 {
		t.Fatalf("remaining_ms = %v", raw["remaining_ms"])
	}
	if text, _ := raw["deadline"].(string); text == "" || job.Deadline.IsZero() {
		t.Fatalf("deadline = %v", raw["deadline"])
	}
	if r := <-call; !errors.Is(r.err, context.DeadlineExceeded) {
		t.Fatalf("expired job = %+v", r)
	}
	if m107Complete(t, b, job, true, "late") {
		t.Fatal("an answer after the deadline was accepted")
	}
	b.lease = 5 * time.Second
	call = m107Call(t.Context(), b, "next")
	job, _ = m107Poll(t, b)
	if !m107Complete(t, b, job, true, "in time") {
		t.Fatal("the next answer was refused")
	}
	if r := <-call; r.err != nil || r.text != "in time" {
		t.Fatalf("next = %+v", r)
	}
}

// M-113: an empty vector is no vector. The other text's vector of the same
// answer is kept, and nothing is read from an empty list.
func TestM113EmptyQueryVectors(t *testing.T) {
	input, recent := []float32{1, 2}, []float32{3, 4}
	empty := []float32{}
	for _, model := range []string{"voyage-4-large", "voyage-context-4"} {
		for _, tc := range []struct {
			name       string
			batch      [2][]float32 // input, recent asked together
			alone      []float32    // input asked again
			wantInput  []float32
			wantRecent []float32
			requests   int32
		}{
			{"recent empty", [2][]float32{input, empty}, input, input, nil, 1},
			{"input empty once", [2][]float32{empty, recent}, input, input, recent, 2},
			{"input always empty", [2][]float32{empty, recent}, empty, nil, recent, 2},
			{"all empty", [2][]float32{empty, empty}, empty, nil, nil, 2},
			{"both", [2][]float32{input, recent}, input, input, recent, 1},
		} {
			t.Run(model+"/"+strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
				var requests atomic.Int32
				s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					var body struct {
						Input  []string   `json:"input"`
						Inputs [][]string `json:"inputs"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					vectors := [][]float32{tc.alone}
					if len(body.Input)+len(body.Inputs) == 2 {
						vectors = tc.batch[:]
					}
					data := []map[string]any{}
					for i, v := range vectors {
						if len(body.Inputs) > 0 {
							data = append(data, map[string]any{"index": i, "data": []map[string]any{{"index": 0, "embedding": v}}})
						} else {
							data = append(data, map[string]any{"index": i, "embedding": v})
						}
					}
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(map[string]any{"data": data})
				}))
				defer s.Close()
				v, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "voyageai", Model: model, URL: s.URL, Key: "synthetic-key"})
				if err != nil {
					t.Fatal(err)
				}
				q, r, inputErr, recentErr := queryVectors(t.Context(), v, "input text", "recent text")
				if !slices.Equal(q, tc.wantInput) || (inputErr == nil) != (tc.wantInput != nil) {
					t.Errorf("input vector %v, error %v; want %v", q, inputErr, tc.wantInput)
				}
				if !slices.Equal(r, tc.wantRecent) || (recentErr == nil) != (tc.wantRecent != nil) {
					t.Errorf("recent vector %v, error %v; want %v", r, recentErr, tc.wantRecent)
				}
				if got := requests.Load(); got != tc.requests {
					t.Errorf("%d requests, want %d", got, tc.requests)
				}
			})
		}
	}
}
