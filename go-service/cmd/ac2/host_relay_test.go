package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func TestHostRelayOfflineAndExpired(t *testing.T) {
	broker := newRelayBroker()
	broker.grace = 25 * time.Millisecond
	broker.lease = 100 * time.Millisecond
	if _, err := broker.Call(context.Background(), provider.HostRequest{}); err == nil || err.Error() != "host_relay_offline" {
		t.Fatalf("offline call = %v", err)
	}
	broker.mu.Lock()
	n := len(broker.jobs)
	broker.mu.Unlock()
	if n != 0 {
		t.Fatal("offline job left in broker")
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := broker.Call(ctx, provider.HostRequest{Prompt: "cancel fixture"})
		errCh <- err
	}()
	job := broker.poll(context.Background(), "tab")
	cancel()
	if job == nil {
		t.Fatal("job not claimed")
	}
	if err := <-errCh; err != context.Canceled || broker.complete(relayCompletion{ID: job.ID, BootID: "tab", OK: true}) {
		t.Fatalf("canceled job accepted or produced wrong error: %v", err)
	}

	go func() {
		_, err := broker.Call(context.Background(), provider.HostRequest{Prompt: "expiry fixture"})
		errCh <- err
	}()
	job = broker.poll(context.Background(), "tab")
	if job == nil {
		t.Fatal("expiry job not claimed")
	}
	if err := <-errCh; err != context.DeadlineExceeded || broker.complete(relayCompletion{ID: job.ID, BootID: "tab", OK: true}) {
		t.Fatalf("expired job accepted or produced wrong error: %v", err)
	}
}

func TestHostRelaySimultaneousAuthenticatedTraffic(t *testing.T) {
	broker := newRelayBroker()
	broker.pollTime = 300 * time.Millisecond
	token, _, err := observe.LoadToken(filepath.Join(t.TempDir(), "token.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := token.SetChecked(false); err != nil {
		t.Fatal(err)
	}
	api := observe.NewServer(nil)
	api.Token = token
	api.Routes = map[string]http.HandlerFunc{
		"/host-relay/poll":     hostRelayAuth(api, broker.pollHandler),
		"/host-relay/complete": hostRelayAuth(api, broker.completeHandler),
	}
	s := httptest.NewServer(api.Public())
	defer s.Close()
	send := func(method, path string, body any, auth bool) (int, []byte, error) {
		raw, _ := json.Marshal(body)
		r, err := http.NewRequest(method, s.URL+path, bytes.NewReader(raw))
		if err != nil {
			return 0, nil, err
		}
		r.Header.Set("Content-Type", "application/json")
		if auth {
			r.Header.Set(observe.TokenHeader, token.Value())
		}
		resp, err := s.Client().Do(r)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		return resp.StatusCode, data, err
	}
	if code, _, err := send(http.MethodGet, "/host-relay/poll?boot_id=anon", nil, false); err != nil || code != 401 {
		t.Fatalf("anonymous poll = %d %v", code, err)
	}
	if code, _, err := send(http.MethodPost, "/host-relay/complete", relayCompletion{}, false); err != nil || code != 401 {
		t.Fatalf("anonymous complete = %d %v", code, err)
	}
	complete := func(job relayDelivery, boot, result string) bool {
		code, data, err := send(http.MethodPost, "/host-relay/complete", relayCompletion{ID: job.ID, BootID: boot, OK: true, Content: result}, true)
		var got struct {
			Accepted bool `json:"accepted"`
		}
		if err != nil || code != 200 || json.Unmarshal(data, &got) != nil {
			t.Errorf("complete: code=%d body=%s err=%v", code, data, err)
		}
		return got.Accepted
	}
	const count = 8
	jobs := make(chan relayDelivery, count)
	var workers sync.WaitGroup
	for i := 0; i < count; i++ {
		workers.Go(func() {
			boot, prompt := fmt.Sprint("boot-", i), fmt.Sprint("fixture-", i)
			call := make(chan string, 1)
			go func() {
				got, err := broker.Call(context.Background(), provider.HostRequest{Mode: "otherAx", Prompt: prompt})
				if err != nil {
					t.Errorf("call %s: %v", prompt, err)
				}
				call <- got
			}()
			code, data, err := send(http.MethodPost, "/host-relay/poll", map[string]string{"boot_id": boot}, true)
			var job relayDelivery
			if err != nil || code != 200 || json.Unmarshal(data, &job) != nil || job.BootID != boot || job.Mode != "otherAx" || job.AllowPlugins || job.Deadline.IsZero() {
				t.Errorf("poll: code=%d body=%s err=%v", code, data, err)
				return
			}
			jobs <- job
			if complete(job, "wrong-"+boot, "invalid") || !complete(job, boot, job.Prompt) || complete(job, boot, "duplicate") {
				t.Errorf("completion ownership violated for %s", job.ID)
			}
			if got := <-call; got != prompt {
				t.Errorf("result crossed requests: got %q want %q", got, prompt)
			}
		})
	}
	workers.Wait()
	close(jobs)
	ids := map[string]bool{}
	for job := range jobs {
		if job.ID == "" || ids[job.ID] {
			t.Fatalf("duplicate claim: %+v", job)
		}
		ids[job.ID] = true
	}
	if len(ids) != count {
		t.Fatalf("claimed %d/%d jobs", len(ids), count)
	}
	if code, _, err := send(http.MethodGet, "/host-relay/poll?boot_id=idle", nil, true); err != nil || code != 204 {
		t.Fatalf("empty long poll = %d %v", code, err)
	}
}

func hostCriticFixture(t *testing.T, broker *relayBroker, mode string, retries int, timeout *int64) (*hud, memory.Source) {
	t.Helper()
	provider.SetHostRelay(broker)
	t.Cleanup(func() { provider.SetHostRelay(nil) })
	h := hudFixture(t, "", 0)
	h.st.mods.apply(store.ModelSettings{
		CriticSet: true, Provider: provider.HostProviderID, Model: "submodel",
		Options: provider.Options{AllowPlugins: true, TimeoutMS: timeout}, RequestConcurrency: mode, Retries: retries,
	}, false)
	const chat = "host-critic"
	u, a := memRow(0, "user", "u1", "", "question"), memRow(1, "char", "a1", "g1", "relay evidence")
	for i, rows := range [][]string{{u}, {u, a}, {u, a, memRow(2, "user", "u2", "", "next")}} {
		if _, err := h.pipe.Process([]observe.Record{memEvent(i+1, "beforeRequest", chat, rows...)}); err != nil {
			t.Fatal(err)
		}
	}
	var src memory.Source
	if err := h.pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) {
		src = memory.On(memory.Own(s))[0].Source
	}); err != nil {
		t.Fatal(err)
	}
	return h, src
}

func TestHostRelayBackgroundCritic(t *testing.T) {
	timeout := int64(60000)
	for _, wrap := range []struct {
		name, mode string
		timeout    *int64
	}{
		{"timed", provider.ConcurrencyParallel, &timeout},
		{"gated", provider.ConcurrencySerial, nil},
		{"gated_timed", provider.ConcurrencySerial, &timeout},
	} {
		for _, operation := range []string{"Maintain", "WithChatOperation", "Reset"} {
			t.Run(wrap.name+"/"+operation, func(t *testing.T) {
				broker := newRelayBroker()
				broker.pollTime = 3 * time.Second
				h, src := hostCriticFixture(t, broker, wrap.mode, 0, wrap.timeout)
				progress := h.worker.Progress
				events := make(chan generate.Progress, 4)
				h.worker.Progress = func(p generate.Progress) {
					progress(p)
					if p.Source == src.Key() && (p.Kind == "generating" || p.Kind == "generation_finished") {
						events <- p
					}
				}
				hudRun(t, h.worker)

				poll := func() relayDelivery {
					t.Helper()
					rec := httptest.NewRecorder()
					broker.pollHandler(rec, httptest.NewRequest(http.MethodGet, "/host-relay/poll?boot_id=mock-tab", nil))
					var job relayDelivery
					if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &job) != nil ||
						job.Mode != "submodel" || !job.AllowPlugins || !strings.Contains(job.Prompt, "relay evidence") {
						t.Fatalf("poll = %d %s", rec.Code, rec.Body)
					}
					return job
				}
				complete := func(job relayDelivery) bool {
					t.Helper()
					raw, err := json.Marshal(relayCompletion{ID: job.ID, BootID: job.BootID, OK: true,
						Content: `{"memories":[{"id":"m1","kind":"fact","body":"synthetic relay memory"}]}`})
					if err != nil {
						t.Fatal(err)
					}
					rec := httptest.NewRecorder()
					broker.completeHandler(rec, httptest.NewRequest(http.MethodPost, "/host-relay/complete", bytes.NewReader(raw)))
					var reply struct{ Accepted bool }
					if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &reply) != nil {
						t.Fatalf("complete = %d %s", rec.Code, rec.Body)
					}
					return reply.Accepted
				}
				stalled := poll()
				if p := <-events; p.Kind != "generating" {
					t.Fatalf("first HUD event = %+v", p)
				}
				if job, ok, err := h.db.ActiveJob(src); err != nil || !ok || job.Attempts != 0 {
					t.Fatalf("stalled job already charged: %+v, exists=%v, err=%v", job, ok, err)
				}

				// A separate interactive relay request remains claimable and
				// completable even when the worker's background lane yields.
				interactive := make(chan error, 1)
				go func() {
					resp, err := broker.Call(t.Context(), provider.HostRequest{Prompt: "interactive fixture"})
					if err == nil && resp != "interactive result" {
						err = fmt.Errorf("interactive response = %q", resp)
					}
					interactive <- err
				}()
				other := broker.poll(t.Context(), "interactive-tab")
				if other == nil || other.Prompt != "interactive fixture" {
					t.Fatalf("interactive claim = %+v", other)
				}

				op := h.worker.Maintain
				if operation == "WithChatOperation" {
					op = h.worker.WithChatOperation
				} else if operation == "Reset" {
					op = h.worker.Reset
				}
				finished := make(chan error, 1)
				started := time.Now()
				go func() {
					finished <- op(func() error {
						if operation == "Reset" {
							h.worker.Clear()
						}
						return nil
					})
				}()
				select {
				case err := <-finished:
					elapsed := time.Since(started)
					t.Logf("%s completed in %s", operation, elapsed)
					if elapsed >= 200*time.Millisecond {
						t.Fatalf("operation took %s", elapsed)
					}
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(200 * time.Millisecond):
					t.Fatal("operation waited on the stalled Host")
				}
				select {
				case p := <-events:
					if p.Kind != "generation_finished" || p.Err != nil {
						t.Fatalf("preempted HUD event = %+v", p)
					}
				default:
					t.Fatal("no finish event for preempted generation")
				}
				if complete(stalled) {
					t.Fatal("accepted a late completion for the preempted request")
				}
				if !broker.complete(relayCompletion{ID: other.ID, BootID: other.BootID, OK: true, Content: "interactive result"}) {
					t.Fatal("maintenance preempted the interactive request")
				}
				if err := <-interactive; err != nil {
					t.Fatal(err)
				}
				job, ok, err := h.db.ActiveJob(src)
				if err != nil || !ok || job.Attempts != 0 || job.State != "requested" || !job.NextAt.IsZero() {
					t.Fatalf("preempted job = %+v, exists=%v, err=%v", job, ok, err)
				}
				d := h.worker.Diagnostics()
				if d["generation_failures"] != 0 || d["generation_retry_waiting_chats"] != 0 {
					t.Fatalf("preemption was recorded as a failure: %+v", d)
				}
				if operation == "Reset" {
					if state := h.worker.Chat(src.Session); state.Waiting || state.Running {
						t.Fatalf("reset retained preempted work: %+v", state)
					}
					return
				}
				resumed := poll()
				if resumed.ID == stalled.ID || !complete(resumed) {
					t.Fatal("redispatched relay request did not complete")
				}
				hudWait(t, func() bool { return h.worker.Diagnostics()["generation_runs"] == 1 })
				job, ok, err = h.db.ActiveJob(src)
				if err != nil || !ok || job.State != "done" || job.Attempts != 1 {
					t.Fatalf("resumed job = %+v, exists=%v, err=%v", job, ok, err)
				}
			})
		}
	}
}

func TestHostRelayBackgroundOfflineRetries(t *testing.T) {
	broker := newRelayBroker()
	broker.grace = time.Second
	h, src := hostCriticFixture(t, broker, provider.ConcurrencyAuto, 1, nil)
	hudRun(t, h.worker)
	hudWait(t, func() bool {
		broker.mu.Lock()
		defer broker.mu.Unlock()
		return len(broker.jobs) == 1
	})
	finished := make(chan error, 1)
	go func() { finished <- h.worker.Maintain(func() error { return nil }) }()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("maintenance waited for an unclaimed relay request")
	}
	hudWait(t, func() bool { return h.worker.Chat(src.Session).RetryWaiting })
	job, ok, err := h.db.ActiveJob(src)
	if err != nil || !ok || job.State != "failed" || job.Attempts != 1 ||
		!job.NextAt.After(time.Now()) || !strings.Contains(job.Notes, "host_relay_offline") {
		t.Fatalf("offline job = %+v, exists=%v, err=%v", job, ok, err)
	}
	if d := h.worker.Diagnostics(); d["generation_failures"] != 1 || d["generation_retry_waiting_chats"] != 1 {
		t.Fatalf("offline call did not leave a normal scheduled retry: %+v", d)
	}
}
