package provider

import (
	"context"
	"errors"
	"runtime"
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
