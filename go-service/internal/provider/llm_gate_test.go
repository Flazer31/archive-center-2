package provider

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsLocalEndpoint(t *testing.T) {
	for _, tc := range []struct {
		url, model string
		want       bool
	}{
		{"http://127.0.0.1:11434", "gemma", true}, {"http://localhost", "m", true},
		{"http://[::1]:1234", "m", true}, {"http://192.168.1.2", "m", true},
		{"http://10.2.3.4", "m", true}, {"http://172.16.1.1", "m", true},
		{"http://172.31.255.255", "m", true}, {"http://172.32.0.1", "m", false},
		{"http://100.88.1.2", "m", true}, {"http://100.63.255.255", "m", false},
		{"http://100.128.0.0", "m", false}, {"https://host.tail123.ts.net", "m", true},
		{"http://BOX.LOCAL.:1234", "m", true}, {"http://169.254.1.2", "m", true},
		{"http://[fd00::1]", "m", true}, {"http://[fe80::1]", "m", true},
		{"http://[::ffff:192.168.1.2]", "m", true},
		{"http://localhost", " Gemma:CLOUD ", false}, {"https://api.openai.com", "m", false},
		{"http://localhost", "gemma4:31b-cloud", false},
		{"http://localhost", "deepseek-v4.1-flash:cloud", false},
		{"http://localhost", " Gemma4:31B-CLOUD ", false},
		{"http://localhost", "gemma-cloud", true},
		{"https://my-ddns.example.com", "m", false}, {"http://localhost.example.com", "m", false},
		{"", "m", false}, {"://bad", "m", false},
	} {
		t.Run(tc.url+tc.model, func(t *testing.T) {
			if got := IsLocalEndpoint(tc.url, tc.model); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestShouldSerialize(t *testing.T) {
	for _, mode := range []string{"", ConcurrencyAuto, ConcurrencySerial, ConcurrencyParallel} {
		for _, local := range []bool{false, true} {
			url := "https://api.openai.com"
			if local {
				url = "http://localhost"
			}
			want := mode == ConcurrencySerial || (mode != ConcurrencyParallel && local)
			if got := ShouldSerialize(mode, url, "m"); got != want {
				t.Fatalf("%s local=%v: %v", mode, local, got)
			}
		}
	}
	for _, raw := range []string{"", "auto", "serial", "parallel", "AUTO", " serial", "bad"} {
		mode, ok := NormalizeConcurrency(raw)
		want := raw == "" || raw == "auto" || raw == "serial" || raw == "parallel"
		if ok != want || (ok && mode == "") || (!ok && mode != "") {
			t.Fatalf("normalize %q: %q %v", raw, mode, ok)
		}
	}
}

func waitQueued(t *testing.T, g *LLMGate, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		g.mu.Lock()
		got := len(g.waiters)
		g.mu.Unlock()
		if got == n {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("waiter did not queue")
}

func TestLLMGatePeak(t *testing.T) {
	g := NewLLMGate()
	start := make(chan struct{})
	var wg sync.WaitGroup
	var active, peak atomic.Int32
	for _, p := range []int{PriorityBackground, PriorityInteractive, PriorityInteractive} {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			<-start
			release, err := g.Acquire(context.Background(), p)
			if err != nil {
				t.Error(err)
				return
			}
			defer release()
			n := active.Add(1)
			for old := peak.Load(); n > old; old = peak.Load() {
				if peak.CompareAndSwap(old, n) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			active.Add(-1)
		}(p)
	}
	close(start)
	wg.Wait()
	if peak.Load() != 1 {
		t.Fatalf("peak=%d", peak.Load())
	}
}

func TestLLMGatePriorityFIFO(t *testing.T) {
	g := NewLLMGate()
	release, _ := g.Acquire(context.Background(), PriorityBackground)
	order := make(chan int, 4)
	for i, p := range []int{PriorityBackground, PriorityInteractive, PriorityInteractive, PriorityBackground} {
		go func(i, p int) {
			r, err := g.Acquire(context.Background(), p)
			if err != nil {
				return
			}
			defer r()
			order <- i
		}(i, p)
		waitQueued(t, g, i+1)
	}
	release()
	release()
	for _, want := range []int{1, 2, 0, 3} {
		select {
		case got := <-order:
			if got != want {
				t.Fatalf("got %d want %d", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("stuck")
		}
	}
}

func TestLLMGateCancellation(t *testing.T) {
	g := NewLLMGate()
	release, _ := g.Acquire(context.Background(), PriorityBackground)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := g.Acquire(ctx, PriorityInteractive); done <- err }()
	waitQueued(t, g, 1)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel blocked")
	}
	release()
	r, err := g.Acquire(context.Background(), PriorityInteractive)
	if err != nil {
		t.Fatal(err)
	}
	r()
	if _, err = g.Acquire(ctx, PriorityInteractive); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type panicChat struct{}

func (panicChat) Chat(context.Context, string) (Result, error) { panic("test") }

type timeoutChat struct {
	panicChat
	timeout time.Duration
}

func (c timeoutChat) CallTimeout() time.Duration { return c.timeout }

func TestWrapChatCallTimeout(t *testing.T) {
	for _, tc := range []struct {
		name string
		base Chatter
		want time.Duration
	}{
		{"configured", timeoutChat{timeout: 37 * time.Second}, 37 * time.Second},
		{"zero", timeoutChat{}, 0},
		{"unsupported", panicChat{}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := WrapChat(tc.base, NewLLMGate(), PriorityBackground)
			timed, ok := wrapped.(interface{ CallTimeout() time.Duration })
			if !ok {
				t.Fatal("wrapped chat does not expose CallTimeout")
			}
			if got := timed.CallTimeout(); got != tc.want {
				t.Fatalf("CallTimeout() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLLMGatePanicRelease(t *testing.T) {
	g := NewLLMGate()
	func() {
		defer func() {
			if recover() == nil {
				t.Error("missing panic")
			}
		}()
		WrapChat(panicChat{}, g, PriorityInteractive).Chat(context.Background(), "")
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r, err := g.Acquire(ctx, PriorityBackground)
	if err != nil {
		t.Fatal(err)
	}
	r()
}

type gateProbe struct{ active, peak atomic.Int32 }

func (p *gateProbe) call() {
	n := p.active.Add(1)
	for old := p.peak.Load(); n > old; old = p.peak.Load() {
		if p.peak.CompareAndSwap(old, n) {
			break
		}
	}
	time.Sleep(time.Millisecond)
	p.active.Add(-1)
}
func (p *gateProbe) Chat(context.Context, string) (Result, error) { p.call(); return Result{}, nil }
func (p *gateProbe) Ask(context.Context, string, []Question) (Answers, error) {
	p.call()
	return Answers{}, nil
}
func (*gateProbe) Model() string                        { return "gemma" }
func (*gateProbe) Connection() (string, string, string) { return "ollama", "http://localhost", "gemma" }

func TestLLMGateSharedWrappers(t *testing.T) {
	g := NewLLMGate()
	p := &gateProbe{}
	start := make(chan struct{})
	var wg sync.WaitGroup
	calls := []func(){
		func() { WrapChat(p, g, PriorityBackground).Chat(context.Background(), "") },
		func() { WrapChat(p, g, PriorityInteractive).Chat(context.Background(), "") },
		func() { WrapDecision(p, g, PriorityInteractive).Ask(context.Background(), "", nil) },
	}
	for _, call := range calls {
		wg.Add(1)
		go func(call func()) { defer wg.Done(); <-start; call() }(call)
	}
	close(start)
	wg.Wait()
	if p.peak.Load() != 1 {
		t.Fatalf("shared peak=%d", p.peak.Load())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := WrapChat(p, g, PriorityInteractive).Chat(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := WrapDecision(p, g, PriorityInteractive).Ask(ctx, "", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestLLMGateCancelHandoff(t *testing.T) {
	for i := 0; i < 200; i++ {
		g := NewLLMGate()
		release, _ := g.Acquire(context.Background(), PriorityBackground)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			r, err := g.Acquire(ctx, PriorityInteractive)
			if err == nil {
				r()
			}
		}()
		waitQueued(t, g, 1)
		go release()
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("canceled acquire stuck")
		}
		check, stop := context.WithTimeout(context.Background(), time.Second)
		r, err := g.Acquire(check, PriorityBackground)
		stop()
		if err != nil {
			t.Fatal("slot leaked", err)
		}
		r()
	}
}

func TestNormalizeLanes(t *testing.T) {
	for _, tc := range []struct {
		n, want int
		ok      bool
	}{{0, 0, true}, {1, 1, true}, {MaxRequestLanes, MaxRequestLanes, true}, {-1, 0, false}, {MaxRequestLanes + 1, 0, false}} {
		if got, ok := NormalizeLanes(tc.n); got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeLanes(%d) = %d %t, want %d %t", tc.n, got, ok, tc.want, tc.ok)
		}
	}
}

func TestResolveLanes(t *testing.T) {
	const local, cloud = "http://127.0.0.1:11434", "https://api.neuralwatt.com/v1"
	for _, tc := range []struct {
		name         string
		explicit     int
		mode, url    string
		cloudDefault int
		want         int
	}{
		{"local, automatic", 0, ConcurrencyAuto, local, 4, 1},
		{"cloud, automatic", 0, ConcurrencyAuto, cloud, 4, 4},
		{"cloud, serial", 0, ConcurrencySerial, cloud, 4, 1},
		{"local, parallel", 0, ConcurrencyParallel, local, 4, 4},
		{"own number on a local endpoint", 2, ConcurrencyAuto, local, 4, 2},
		{"own number over serial", 8, ConcurrencySerial, cloud, 4, 8},
		{"own number below the default", 1, ConcurrencyParallel, cloud, 4, 1},
		{"no default", 0, ConcurrencyAuto, cloud, 0, 1},
	} {
		if got := ResolveLanes(tc.explicit, tc.mode, tc.url, "m", tc.cloudDefault); got != tc.want {
			t.Errorf("%s: %d lanes, want %d", tc.name, got, tc.want)
		}
	}
}

func gateState(g *LLMGate) (inUse, waiting int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inUse, len(g.waiters)
}

func TestLLMGateBoundedPeak(t *testing.T) {
	for _, limit := range []int{-1, 0, 1} {
		if got := NewBoundedLLMGate(limit).effectiveLimit(); got != 1 {
			t.Fatalf("limit %d gives %d slots", limit, got)
		}
	}
	g := NewBoundedLLMGate(4)
	hold := make(chan struct{})
	entered := make(chan struct{}, 12)
	var wg sync.WaitGroup
	var active, peak, completed atomic.Int32
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			release, err := g.Acquire(context.Background(), p)
			if err != nil {
				t.Error(err)
				return
			}
			defer release()
			n := active.Add(1)
			for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
			}
			entered <- struct{}{}
			<-hold
			active.Add(-1)
			completed.Add(1)
		}(i % 2)
	}
	for i := 0; i < 4; i++ {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("the gate did not fill its slots")
		}
	}
	waitQueued(t, g, 8)
	close(hold)
	wg.Wait()
	if peak.Load() != 4 || completed.Load() != 12 {
		t.Fatalf("peak=%d completed=%d", peak.Load(), completed.Load())
	}
	if inUse, waiting := gateState(g); inUse != 0 || waiting != 0 {
		t.Fatalf("leaked: in use %d, waiting %d", inUse, waiting)
	}
}

func TestLLMGateSetLimit(t *testing.T) {
	g := NewLLMGate()
	first, err := g.Acquire(context.Background(), PriorityBackground)
	if err != nil {
		t.Fatal(err)
	}
	type grant struct {
		i       int
		release func()
	}
	granted := make(chan grant, 5)
	for i, p := range []int{PriorityBackground, PriorityBackground, PriorityInteractive, PriorityInteractive, PriorityBackground} {
		go func(i, p int) {
			r, err := g.Acquire(context.Background(), p)
			if err != nil {
				t.Error(err)
				return
			}
			granted <- grant{i, r}
		}(i, p)
		waitQueued(t, g, i+1)
	}
	take := func(n int) map[int]func() {
		t.Helper()
		got := map[int]func(){}
		for len(got) < n {
			select {
			case x := <-granted:
				got[x.i] = x.release
			case <-time.After(2 * time.Second):
				t.Fatalf("granted %d of %d", len(got), n)
			}
		}
		return got
	}
	// two more slots go to the interactive waiters, ahead of older background ones
	g.SetLimit(3)
	up := take(2)
	if up[2] == nil || up[3] == nil {
		t.Fatal("a background waiter went before an interactive one")
	}
	if inUse, waiting := gateState(g); inUse != 3 || waiting != 3 {
		t.Fatalf("after scale-up: in use %d, waiting %d", inUse, waiting)
	}
	// with fewer slots the calls under way drain before a waiter starts
	g.SetLimit(0)
	first()
	up[2]()
	if inUse, waiting := gateState(g); inUse != 1 || waiting != 3 {
		t.Fatalf("while draining: in use %d, waiting %d", inUse, waiting)
	}
	up[3]()
	for _, want := range []int{0, 1, 4} {
		next := take(1)
		if next[want] == nil {
			t.Fatalf("waiter %d was not next", want)
		}
		if inUse, _ := gateState(g); inUse != 1 {
			t.Fatalf("one slot, in use %d", inUse)
		}
		next[want]()
	}
	if inUse, waiting := gateState(g); inUse != 0 || waiting != 0 {
		t.Fatalf("leaked: in use %d, waiting %d", inUse, waiting)
	}
}

func TestEmbedderGateBoundsRequests(t *testing.T) {
	var none *Embedder
	if none.WithGate(NewLLMGate(), PriorityInteractive) != nil {
		t.Fatal("no connection became one")
	}
	var p gateProbe
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.call()
		if strings.HasSuffix(r.URL.Path, "/contextualizedembeddings") {
			io.WriteString(w, `{"data":[{"index":0,"data":[{"index":0,"embedding":[1,0]}]}]}`)
			return
		}
		io.WriteString(w, `{"data":[{"index":0,"embedding":[1,0]}]}`)
	}))
	defer s.Close()
	for _, tc := range []struct {
		provider, model string
		texts           []string
	}{
		{"neuralwatt", "nw-embed", []string{"a", "b", "c"}},
		{"voyageai", "voyage-4-large", []string{"a"}},
		{"voyageai", "voyage-context-4", []string{"a"}},
	} {
		t.Run(tc.model, func(t *testing.T) {
			p.peak.Store(0)
			base, err := NewEmbedder(EmbedConfig{Provider: tc.provider, Model: tc.model, URL: s.URL + "/v1", Key: "synthetic"})
			if err != nil {
				t.Fatal(err)
			}
			g := NewBoundedLLMGate(2)
			e := base.WithGate(g, PriorityBackground)
			if base.gate != nil || e.SpaceKey() != base.SpaceKey() {
				t.Fatal("the gate changed the connection it was made from")
			}
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					var err error
					if e.Contextual() {
						_, err = e.EmbedGroups(context.Background(), [][]string{tc.texts}, "document")
					} else {
						_, err = e.Embed(context.Background(), tc.texts, "document")
					}
					if err != nil {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			if peak := p.peak.Load(); peak < 1 || peak > 2 {
				t.Fatalf("peak %d, want at most 2", peak)
			}
			if inUse, waiting := gateState(g); inUse != 0 || waiting != 0 {
				t.Fatalf("leaked: in use %d, waiting %d", inUse, waiting)
			}
		})
	}
}

// A query's request goes before the next text of a batch under way.
func TestEmbedderGateQueryPreemptsIndexing(t *testing.T) {
	arrived, answer := make(chan string), make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input string `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		select {
		case arrived <- body.Input:
		case <-r.Context().Done():
			return
		}
		select {
		case <-answer:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, `{"data":[{"embedding":[1,0]}]}`)
	}))
	defer s.Close()
	base, err := NewEmbedder(EmbedConfig{Provider: "neuralwatt", Model: "nw-embed", URL: s.URL + "/v1", Key: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g := NewLLMGate()
	done := make(chan error, 2)
	next := func(want string) {
		t.Helper()
		select {
		case got := <-arrived:
			if got != want {
				t.Fatalf("request %q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("no request for %q", want)
		}
	}
	go func() {
		_, err := base.WithGate(g, PriorityBackground).Embed(ctx, []string{"doc1", "doc2", "doc3"}, "document")
		done <- err
	}()
	next("doc1")
	go func() {
		_, err := base.WithGate(g, PriorityInteractive).Embed(ctx, []string{"query"}, "query")
		done <- err
	}()
	waitQueued(t, g, 1)
	answer <- struct{}{}
	for _, want := range []string{"query", "doc2", "doc3"} {
		next(want)
		answer <- struct{}{}
	}
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if inUse, waiting := gateState(g); inUse != 0 || waiting != 0 {
		t.Fatalf("leaked: in use %d, waiting %d", inUse, waiting)
	}
}

// A Vertex 401 gives its slot back: a queued query is answered before the new
// token is bought and before the refused document is sent again.
func TestVertexRetryLetsQueryGoFirst(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	sa, _ := json.Marshal(serviceAccount{ClientEmail: "test@local", PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	queryDone := make(chan struct{})
	var tokens atomic.Int32
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		n := tokens.Add(1)
		if n > 1 { // the renewal lasts until the query is answered
			select {
			case <-queryDone:
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprintf(w, `{"access_token":"token-%d","expires_in":3600}`, n)
	}))
	defer token.Close()
	old := vertexTokenURL
	vertexTokenURL = token.URL
	defer func() { vertexTokenURL = old }()

	var mu sync.Mutex
	var order []string
	firstArrived, refuse := make(chan struct{}), make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Content.Parts) != 1 {
			t.Errorf("unexpected request: %+v %v", body, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		order = append(order, body.Content.Parts[0].Text+" "+r.Header.Get("Authorization"))
		first := len(order) == 1
		mu.Unlock()
		if first {
			close(firstArrived)
			select {
			case <-refuse:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"status":"ACCESS_TOKEN_EXPIRED"}}`)
			return
		}
		io.WriteString(w, `{"embedding":{"values":[1,2]}}`)
	}))
	defer model.Close()

	base, err := NewEmbedder(EmbedConfig{Provider: "vertex", Model: "model", URL: model.URL, Key: string(sa)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g := NewBoundedLLMGate(1)
	indexed, answered := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := base.WithGate(g, PriorityBackground).Embed(ctx, []string{"doc"}, "document")
		indexed <- err
	}()
	select {
	case <-firstArrived:
	case err := <-indexed:
		t.Fatalf("indexing ended before its request: %v", err)
	}
	go func() {
		_, err := base.WithGate(g, PriorityInteractive).Embed(ctx, []string{"query"}, "query")
		answered <- err
	}()
	waitQueued(t, g, 1)
	close(refuse)
	if err := <-answered; err != nil {
		t.Fatalf("the query waited for the retry: %v", err)
	}
	close(queryDone)
	if err := <-indexed; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(order, ", "); got != "doc Bearer token-1, query Bearer token-1, doc Bearer token-2" {
		t.Fatalf("request order: %s", got)
	}
	if inUse, waiting := gateState(g); inUse != 0 || waiting != 0 {
		t.Fatalf("leaked: in use %d, waiting %d", inUse, waiting)
	}
}

func TestW2C1GateStartsOnlyAfterAcquire(t *testing.T) {
	gate := NewLLMGate()
	release, err := gate.Acquire(context.Background(), PriorityBackground)
	if err != nil {
		t.Fatal(err)
	}
	var started, called atomic.Int32
	c := WrapChat(w2c1ChatFunc(func(context.Context, string) (Result, error) { called.Add(1); return Result{}, nil }), gate, PriorityBackground)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	start := func() error { started.Add(1); return nil }
	if _, err := ChatWithStart(ctx, c, "fixture", start); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait err=%v", err)
	}
	if started.Load() != 0 || called.Load() != 0 {
		t.Fatal("wait spent an attempt")
	}
	release()
	if _, err := ChatWithStart(context.Background(), c, "fixture", start); err != nil || started.Load() != 1 || called.Load() != 1 {
		t.Fatalf("execution count start=%d call=%d err=%v", started.Load(), called.Load(), err)
	}
}

type w2c1ChatFunc func(context.Context, string) (Result, error)

func (f w2c1ChatFunc) Chat(ctx context.Context, prompt string) (Result, error) { return f(ctx, prompt) }
