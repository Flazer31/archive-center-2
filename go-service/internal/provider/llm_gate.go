package provider

import (
	"context"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	ConcurrencyAuto     = "auto"
	ConcurrencySerial   = "serial"
	ConcurrencyParallel = "parallel"
	PriorityInteractive = 1
	PriorityBackground  = 0
)

func NormalizeConcurrency(raw string) (string, bool) {
	switch raw {
	case "", ConcurrencyAuto:
		return ConcurrencyAuto, true
	case ConcurrencySerial, ConcurrencyParallel:
		return raw, true
	default:
		return "", false
	}
}

func IsLocalEndpoint(rawURL, model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if strings.HasSuffix(m, ":cloud") || (strings.Contains(m, ":") && strings.HasSuffix(m, "-cloud")) {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".ts.net") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

func ShouldSerialize(mode, rawURL, model string) bool {
	switch mode {
	case ConcurrencySerial:
		return true
	case ConcurrencyParallel:
		return false
	default:
		return IsLocalEndpoint(rawURL, model)
	}
}

// How many requests to a cloud service may be in flight at once until the
// user sets a number. A service refuses requests over its own slot limit, so
// a start with many chats must not send one per chat.
const (
	DefaultCloudEmbedConcurrency = 4
	DefaultCloudChatConcurrency  = 4
	// MaxRequestLanes is the most the user may set for one model.
	MaxRequestLanes = 64
)

// NormalizeLanes checks a user's lane count: 0 (automatic) to MaxRequestLanes.
func NormalizeLanes(n int) (int, bool) {
	if n < 0 || n > MaxRequestLanes {
		return 0, false
	}
	return n, true
}

// ResolveLanes is how many requests a connection may have in flight: the
// user's own number for it, else one where requests are serialized, else the
// cloud default.
func ResolveLanes(explicit int, mode, rawURL, model string, cloudDefault int) int {
	if explicit > 0 {
		return explicit
	}
	if ShouldSerialize(mode, rawURL, model) {
		return 1
	}
	return max(cloudDefault, 1)
}

type gateWaiter struct {
	ready    chan struct{}
	priority int
	granted  bool
}

// LLMGate bounds the calls in flight. Interactive waiters go before
// background ones; each priority's waiters are served FIFO. Its zero value is
// a one-slot gate ready for use.
type LLMGate struct {
	mu      sync.Mutex
	limit   int // below 1: one slot
	inUse   int
	waiters []*gateWaiter
}

// NewLLMGate makes a one-slot gate.
func NewLLMGate() *LLMGate { return &LLMGate{} }

// NewBoundedLLMGate makes a gate of limit slots (at least one).
func NewBoundedLLMGate(limit int) *LLMGate { return &LLMGate{limit: max(limit, 1)} }

// SetLimit changes the number of slots (at least one). More slots wake
// waiters at once; with fewer, the calls under way finish and no waiter
// starts until the count is below the new limit.
func (g *LLMGate) SetLimit(limit int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.limit = max(limit, 1)
	g.dispatchLocked()
}

func (g *LLMGate) effectiveLimit() int { return max(g.limit, 1) }

func (g *LLMGate) Acquire(ctx context.Context, priority int) (func(), error) {
	g.mu.Lock()
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		return nil, err
	}
	if g.inUse < g.effectiveLimit() && len(g.waiters) == 0 {
		g.inUse++
		g.mu.Unlock()
		return g.releaseFunc(), nil
	}
	w := &gateWaiter{ready: make(chan struct{}), priority: priority}
	g.waiters = append(g.waiters, w)
	g.mu.Unlock()
	select {
	case <-w.ready:
		if err := ctx.Err(); err != nil {
			g.release()
			return nil, err
		}
		return g.releaseFunc(), nil
	case <-ctx.Done():
		g.mu.Lock()
		granted := w.granted
		if !granted {
			for i, queued := range g.waiters {
				if queued == w {
					g.waiters = append(g.waiters[:i], g.waiters[i+1:]...)
					break
				}
			}
		}
		g.mu.Unlock()
		if granted {
			g.release()
		}
		return nil, ctx.Err()
	}
}

func (g *LLMGate) releaseFunc() func() {
	var once sync.Once
	return func() { once.Do(g.release) }
}

func (g *LLMGate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inUse > 0 {
		g.inUse--
	}
	g.dispatchLocked()
}

// dispatchLocked hands the free slots to waiters; g.mu is held.
func (g *LLMGate) dispatchLocked() {
	for g.inUse < g.effectiveLimit() && len(g.waiters) > 0 {
		next := 0
		for i, w := range g.waiters {
			if w.priority == PriorityInteractive {
				next = i
				break
			}
		}
		w := g.waiters[next]
		g.waiters = append(g.waiters[:next], g.waiters[next+1:]...)
		g.inUse++
		w.granted = true
		close(w.ready)
	}
}

type gatedChat struct {
	Chatter
	gate     *LLMGate
	priority int
}

func WrapChat(base Chatter, gate *LLMGate, priority int) Chatter {
	return gatedChat{base, gate, priority}
}

func (c gatedChat) CallTimeout() time.Duration {
	if t, ok := c.Chatter.(interface{ CallTimeout() time.Duration }); ok {
		return t.CallTimeout()
	}
	return 0
}

// ChatWithStart runs a callback after a slot has been acquired and before
// entering the underlying provider.
func ChatWithStart(ctx context.Context, c Chatter, prompt string, start func() error) (Result, error) {
	if gated, ok := c.(interface {
		ChatWithStart(context.Context, string, func() error) (Result, error)
	}); ok {
		return gated.ChatWithStart(ctx, prompt, start)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := start(); err != nil {
		return Result{}, err
	}
	return c.Chat(ctx, prompt)
}

func (c gatedChat) Chat(ctx context.Context, prompt string) (Result, error) {
	return c.ChatWithStart(ctx, prompt, func() error { return nil })
}

func (c gatedChat) ChatWithStart(ctx context.Context, prompt string, start func() error) (Result, error) {
	release, err := c.gate.Acquire(ctx, c.priority)
	if err != nil {
		return Result{}, err
	}
	defer release()
	return ChatWithStart(ctx, c.Chatter, prompt, start)
}

// DecisionClient preserves the connection identity used by preprocessing's cache.
type DecisionClient interface {
	Ask(context.Context, string, []Question) (Answers, error)
	Model() string
	Connection() (service, endpoint, model string)
}

type gatedDecision struct {
	DecisionClient
	gate     *LLMGate
	priority int
}

func WrapDecision(base DecisionClient, gate *LLMGate, priority int) DecisionClient {
	return gatedDecision{base, gate, priority}
}

func (d gatedDecision) Ask(ctx context.Context, state string, qs []Question) (Answers, error) {
	release, err := d.gate.Acquire(ctx, d.priority)
	if err != nil {
		return Answers{}, err
	}
	defer release()
	return d.DecisionClient.Ask(ctx, state, qs)
}
