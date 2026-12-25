package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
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
	// RemainingMS is the time left when the job was handed out: a device whose
	// clock differs from the backend's ends its model call by this.
	RemainingMS int64 `json:"remaining_ms"`
	// CancelledIDs answers a poll in place of a job (its ID is empty then):
	// jobs the plugin still runs and nobody waits for.
	CancelledIDs []string `json:"-"`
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

// relayHost is one plugin (a boot of it).
type relayHost struct {
	open  int                  // its polls held now
	heard time.Time            // its last poll or answer
	ended map[string]time.Time // jobs ended here that it may still run, and until when
}

type relayBroker struct {
	mu                     sync.Mutex
	jobs                   map[string]*relayJob
	hosts                  map[string]*relayHost
	changed                chan struct{}
	next                   uint64
	grace, pollTime, lease time.Duration
	beat                   time.Duration // how long the poll of a full plugin is held
	silence                time.Duration // a plugin not heard of for this long is gone
	freed                  time.Time     // a full plugin last ended a job
}

// relaySlots is how many jobs a plugin runs at once (RELAY_SLOTS in the
// plugin). While it runs that many its polls get no job: they tell that it is
// still there, and it is told of the jobs nobody waits for.
const relaySlots = 4

func newRelayBroker() *relayBroker {
	return &relayBroker{jobs: make(map[string]*relayJob), hosts: make(map[string]*relayHost), changed: make(chan struct{}),
		grace: 3 * time.Second, pollTime: 20 * time.Second, lease: 120 * time.Second,
		beat: 3 * time.Second, silence: 6 * time.Second}
}

// there reports whether a plugin polls, or did a moment ago. b.mu is held.
func (b *relayBroker) there(h *relayHost, now time.Time) bool {
	return h.open > 0 || now.Sub(h.heard) < b.silence
}

// hear notes that a plugin polled or answered, and forgets those that are
// gone. b.mu is held.
func (b *relayBroker) hear(boot string) *relayHost {
	now := time.Now()
	for key, h := range b.hosts {
		if key != boot && !b.there(h, now) {
			delete(b.hosts, key)
		}
	}
	h := b.hosts[boot]
	if h == nil {
		h = &relayHost{ended: map[string]time.Time{}}
		b.hosts[boot] = h
	}
	h.heard = now
	return h
}

// full reports whether a plugin that is there runs all the jobs it runs at
// once, those nobody waits for any more among them. b.mu is held.
func (b *relayBroker) full(boot string, now time.Time) bool {
	h := b.hosts[boot]
	if h == nil || !b.there(h, now) {
		return false
	}
	held := 0
	for _, job := range b.jobs {
		if job.delivery.BootID == boot {
			held++
		}
	}
	for _, until := range h.ended {
		if now.Before(until) {
			held++
		}
	}
	return held >= relaySlots
}

// wake tells the open polls that the jobs changed. b.mu is held.
func (b *relayBroker) wake() {
	close(b.changed)
	b.changed = make(chan struct{})
}

// drop ends a job here. The plugin that took it may run it on: its slot
// counts as taken until the plugin says otherwise (release) or the job's own
// time is over. b.mu is held.
func (b *relayBroker) drop(job *relayJob) {
	if b.jobs[job.delivery.ID] != job {
		return
	}
	delete(b.jobs, job.delivery.ID)
	if h := b.hosts[job.delivery.BootID]; h != nil {
		h.ended[job.delivery.ID] = job.delivery.Deadline.Add(b.grace)
		b.wake()
	}
}

// release notes that a plugin no longer runs an ended job. b.mu is held.
func (b *relayBroker) release(boot, id string) {
	h := b.hosts[boot]
	if h == nil {
		return
	}
	if _, ok := h.ended[id]; !ok {
		return
	}
	if now := time.Now(); b.full(boot, now) {
		b.freed = now
	}
	delete(h.ended, id)
}

// over lists the jobs a plugin runs that nobody waits for. One whose own time
// is up is left out: the plugin ends it by itself. b.mu is held.
func (b *relayBroker) over(boot string, running []string, now time.Time) []string {
	var ids []string
	for _, id := range running {
		if job := b.jobs[id]; job != nil && job.delivery.BootID == boot {
			continue
		}
		if h := b.hosts[boot]; h != nil {
			if until, ok := h.ended[id]; ok && !now.Before(until.Add(-b.grace)) {
				continue
			}
		}
		ids = append(ids, id)
	}
	return ids
}

// busyUntil is how long an unclaimed job may still wait for a plugin that is
// there but takes no job now: a grace from now while one is full (no longer
// than it counts as there), else a grace after a full one ended a job (it is
// about to ask again). Zero when there is none. b.mu is held.
func (b *relayBroker) busyUntil(now time.Time) time.Time {
	var last time.Time
	for boot, h := range b.hosts {
		if !b.full(boot, now) {
			continue
		}
		until := now.Add(b.grace)
		if gone := h.heard.Add(b.silence); h.open == 0 && gone.Before(until) {
			until = gone
		}
		if until.After(last) {
			last = until
		}
	}
	if until := b.freed.Add(b.grace); last.IsZero() && until.After(now) {
		return until
	}
	return last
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
	b.wake()
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.drop(job)
		b.mu.Unlock()
	}()

	for claimed := false; !claimed; {
		select {
		case <-job.claimed:
			claimed = true
		case <-t.C:
			b.mu.Lock()
			claimed = job.delivery.BootID != ""
			if !claimed {
				until := b.busyUntil(time.Now())
				if until.IsZero() {
					b.drop(job)
					b.mu.Unlock()
					return "", errors.New("host_relay_offline")
				}
				// a plugin is there and works on its other jobs: this one
				// waits for a free slot, within its own deadline
				job.claimBy = until
				t.Reset(time.Until(until))
				b.wake()
			}
			b.mu.Unlock()
		case <-ctx.Done():
			return "", ctx.Err()
		}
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

// poll waits for a job for a plugin. running are the jobs it runs now, nil
// from one that does not tell (2.0). With every slot taken it gets no job.
func (b *relayBroker) poll(ctx context.Context, boot string, running ...string) *relayDelivery {
	full, hold := len(running) >= relaySlots, b.pollTime
	if full {
		hold = min(hold, b.beat)
	}
	ctx, cancel := context.WithTimeout(ctx, hold)
	defer cancel()
	b.mu.Lock()
	h := b.hear(boot)
	h.open++
	if running != nil {
		for id := range h.ended {
			if !slices.Contains(running, id) {
				b.release(boot, id)
			}
		}
	}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		h.open--
		h.heard = time.Now()
		b.mu.Unlock()
	}()
	for ctx.Err() == nil {
		b.mu.Lock()
		changed := b.changed
		now := time.Now()
		if ids := b.over(boot, running, now); len(ids) > 0 {
			b.mu.Unlock()
			return &relayDelivery{CancelledIDs: ids}
		}
		var next *relayJob
		for _, job := range b.jobs {
			if !full && job.delivery.BootID == "" && now.Before(job.claimBy) && job.ctx.Err() == nil && (next == nil || job.order < next.order) {
				next = job
			}
		}
		if next != nil && ctx.Err() == nil {
			next.delivery.BootID = boot
			delivery := next.delivery
			delivery.RemainingMS = max(0, delivery.Deadline.Sub(now).Milliseconds())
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

// complete hands an answer to its waiting call. It is false for a job that
// already ended (expired, cancelled, answered) or belongs to another plugin.
func (b *relayBroker) complete(result relayCompletion) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hear(result.BootID)
	job := b.jobs[result.ID]
	if job != nil && job.delivery.BootID != result.BootID {
		return false
	}
	accepted := job != nil && job.ctx.Err() == nil && time.Now().Before(job.delivery.Deadline)
	if job != nil {
		b.drop(job)
	}
	b.release(result.BootID, result.ID) // in time or not, its slot is free
	if accepted {
		job.finished <- result
	}
	return accepted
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
	// ?running= lists the jobs the plugin runs now; one without it does not tell
	var running []string
	if query := r.URL.Query(); query.Has("running") {
		running = append([]string{}, strings.FieldsFunc(query.Get("running"), func(c rune) bool { return c == ',' })...)
	}
	job := b.poll(r.Context(), req.BootID, running...)
	if job == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if job.ID == "" {
		json.NewEncoder(w).Encode(map[string][]string{"cancelled_ids": job.CancelledIDs})
		return
	}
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
