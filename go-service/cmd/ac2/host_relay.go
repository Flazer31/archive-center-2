package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
)

type relayDelivery struct {
	ID       string    `json:"id"`
	BootID   string    `json:"boot_id"`
	Deadline time.Time `json:"deadline"`
	provider.HostRequest
}

type relayCompletion struct {
	ID      string `json:"id"`
	BootID  string `json:"boot_id"`
	OK      bool   `json:"ok"`
	Content string `json:"content"`
	Error   string `json:"error"`
}

type relayJob struct {
	delivery relayDelivery
	ctx      context.Context
	claimBy  time.Time
	claimed  chan struct{}
	finished chan relayCompletion
	order    uint64
}

type relayBroker struct {
	mu                     sync.Mutex
	jobs                   map[string]*relayJob
	changed                chan struct{}
	next                   uint64
	grace, pollTime, lease time.Duration
}

func newRelayBroker() *relayBroker {
	return &relayBroker{jobs: make(map[string]*relayJob), changed: make(chan struct{}),
		grace: 3 * time.Second, pollTime: 20 * time.Second, lease: 120 * time.Second}
}

func (b *relayBroker) Call(ctx context.Context, req provider.HostRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, b.lease)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	deadline, _ := ctx.Deadline()
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	key := hex.EncodeToString(id[:])
	t := time.NewTimer(b.grace)
	defer t.Stop()
	job := &relayJob{delivery: relayDelivery{ID: key, Deadline: deadline, HostRequest: req},
		ctx: ctx, claimBy: time.Now().Add(b.grace), claimed: make(chan struct{}), finished: make(chan relayCompletion, 1)}
	b.mu.Lock()
	b.next++
	job.order = b.next
	b.jobs[key] = job
	close(b.changed)
	b.changed = make(chan struct{})
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.jobs, key)
		b.mu.Unlock()
	}()

	select {
	case <-job.claimed:
	case <-t.C:
		b.mu.Lock()
		claimed := job.delivery.BootID != ""
		if !claimed {
			delete(b.jobs, key)
		}
		b.mu.Unlock()
		if !claimed {
			return "", errors.New("host_relay_offline")
		}
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case result := <-job.finished:
		if !result.OK {
			// The Host error can contain credentials or story text.
			return "", errors.New("host_relay_failed")
		}
		return result.Content, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (b *relayBroker) poll(ctx context.Context, boot string) *relayDelivery {
	ctx, cancel := context.WithTimeout(ctx, b.pollTime)
	defer cancel()
	for ctx.Err() == nil {
		b.mu.Lock()
		changed := b.changed
		now := time.Now()
		var next *relayJob
		for _, job := range b.jobs {
			if job.delivery.BootID == "" && now.Before(job.claimBy) && job.ctx.Err() == nil && (next == nil || job.order < next.order) {
				next = job
			}
		}
		if next != nil && ctx.Err() == nil {
			next.delivery.BootID = boot
			delivery := next.delivery
			close(next.claimed)
			b.mu.Unlock()
			return &delivery
		}
		b.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil
		}
	}
	return nil
}

func (b *relayBroker) complete(result relayCompletion) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	job := b.jobs[result.ID]
	if job == nil || job.delivery.BootID == "" || job.delivery.BootID != result.BootID ||
		job.ctx.Err() != nil || !time.Now().Before(job.delivery.Deadline) {
		return false
	}
	delete(b.jobs, result.ID)
	job.finished <- result
	return true
}

// Relay prompts require the server token even when the general token check
// was disabled for the other application routes.
func hostRelayAuth(server *observe.Server, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get(observe.TokenHeader)
		if server.Token == nil || got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(server.Token.Value())) != 1 {
			settingsError(w, http.StatusUnauthorized, "host_relay_token_required")
			return
		}
		next(w, r)
	}
}

// Null means settings could not be read; the host keeps its last known role.
func relayRoleActive(providerID string, own bool) bool {
	return own && providerID == provider.HostProviderID
}

func (m *models) relayRoles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		settingsError(w, 405, "method_not_allowed")
		return
	}
	m.mu.RLock()
	cfg, _ := m.critic(m.saved)
	m.mu.RUnlock()
	roles := map[string]any{"critic": relayRoleActive(cfg.Provider, true), "preprocess": nil, "decision": nil, "narrative": nil}
	if p, err := m.db.PreprocessSettings(m.box); err == nil {
		roles["preprocess"] = relayRoleActive(p.AI.Provider, p.AIOwn)
	}
	if d, err := m.db.DecisionSettings(m.box); err == nil {
		roles["decision"] = relayRoleActive(d.Provider, true)
	}
	if n, err := m.db.NarrativeSettings(m.box); err == nil {
		roles["narrative"] = relayRoleActive(n.AI.Provider, n.AIOwn)
	}
	writePresetJSON(w, map[string]any{"roles": roles})
}

func (b *relayBroker) pollHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BootID string `json:"boot_id"`
	}
	switch r.Method {
	case http.MethodGet:
		req.BootID = r.URL.Query().Get("boot_id")
	case http.MethodPost:
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
			settingsError(w, http.StatusBadRequest, "bad_request")
			return
		}
	default:
		settingsError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	req.BootID = strings.TrimSpace(req.BootID)
	if req.BootID == "" || len(req.BootID) > 256 {
		settingsError(w, http.StatusBadRequest, "invalid_boot_id")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	job := b.poll(r.Context(), req.BootID)
	if job == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(job)
}

func (b *relayBroker) completeHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		settingsError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	var result relayCompletion
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&result) != nil ||
		result.ID == "" || result.BootID == "" {
		settingsError(w, http.StatusBadRequest, "bad_request")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"accepted": b.complete(result)})
}
