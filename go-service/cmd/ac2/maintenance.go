package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
	"archivecenter2/goservice/internal/embed"
	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

type maintenanceStore interface {
	embed.Store
	SessionKeysContext(context.Context) ([]string, error)
	LoadSessionContext(context.Context, string) (*lifecycle.Session, bool, error)
	CurrentJobsContext(context.Context, []memory.Source) ([]int64, error)
	HaveEmbeddingsContext(context.Context, string, []string) (map[string]bool, error)
	ForgetVectorsContext(context.Context, string, []string) error
}

func linkedDocHashesContext(ctx context.Context, db maintenanceStore, space string, jobs []int64) (map[string]string, error) {
	if links, ok := db.(interface {
		LinkedDocHashesContext(context.Context, string, []int64) (map[string]string, error)
	}); ok {
		return links.LinkedDocHashesContext(ctx, space, jobs)
	}
	return nil, nil
}

type maintenance struct {
	baseCtx    context.Context
	db         *store.DB
	mods       *models
	worker     *generate.Worker
	pipe       *pipeline.Pipeline
	server     *observe.Server
	status     *status
	clearCold  func()
	upkeepGate *upkeepGate

	reindexMu      sync.Mutex
	reindexCancels map[uint64]context.CancelCauseFunc
	nextReindex    uint64
	resetting      int
}

var errReset = errors.New("the database is resetting")

func (m *maintenance) reindexContext(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	stop := func() bool { return false }
	if m.baseCtx != nil {
		stop = context.AfterFunc(m.baseCtx, func() { cancel(context.Cause(m.baseCtx)) })
		if m.baseCtx.Err() != nil {
			cancel(context.Cause(m.baseCtx))
		}
	}
	m.reindexMu.Lock()
	m.nextReindex++
	id := m.nextReindex
	if m.resetting > 0 {
		cancel(errReset)
	}
	if m.reindexCancels == nil {
		m.reindexCancels = make(map[uint64]context.CancelCauseFunc)
	}
	m.reindexCancels[id] = cancel
	m.reindexMu.Unlock()
	return ctx, func() {
		stop()
		cancel(nil)
		m.reindexMu.Lock()
		delete(m.reindexCancels, id)
		m.reindexMu.Unlock()
	}
}

func (m *maintenance) cancelReindex() func() {
	m.reindexMu.Lock()
	m.resetting++
	for _, cancel := range m.reindexCancels {
		cancel(errReset)
	}
	m.reindexMu.Unlock()
	return func() {
		m.reindexMu.Lock()
		m.resetting--
		m.reindexMu.Unlock()
	}
}

func (m *maintenance) lockReindexSettings(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if m.mods.save.TryLock() {
		return nil
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ticker.C:
			if m.mods.save.TryLock() {
				return nil
			}
		}
	}
}

// reindex previews the exact current document targets with GET; POST asks the
// existing worker/backlog to index them. Neither path generates memories.
func (m *maintenance) reindex(w http.ResponseWriter, r *http.Request) {
	m.reindexWithStore(w, r, m.db)
}

func (m *maintenance) reindexWithStore(w http.ResponseWriter, r *http.Request, db maintenanceStore) {
	var req struct {
		ChatID string `json:"chat_id"`
		Mode   string `json:"mode"`
	}
	switch r.Method {
	case http.MethodGet:
		req.ChatID, req.Mode = r.URL.Query().Get("chat_id"), r.URL.Query().Get("mode")
	case http.MethodPost:
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			settingsError(w, 400, "bad_request")
			return
		}
	default:
		settingsError(w, 405, "method_not_allowed")
		return
	}
	if req.Mode != "missing" && req.Mode != "all" {
		settingsError(w, 400, "bad_reindex_mode")
		return
	}
	ctx, finish := m.reindexContext(r.Context())
	defer finish()
	queue := r.Method == http.MethodPost
	count, chats := 0, 0
	scan := func(ctx context.Context, space string) error {
		keys := []string{"chat:" + req.ChatID}
		if req.ChatID == "" {
			var err error
			keys, err = db.SessionKeysContext(ctx)
			if err != nil {
				return err
			}
		}
		for _, key := range keys {
			if err := context.Cause(ctx); err != nil {
				return err
			}
			s, found, err := db.LoadSessionContext(ctx, key)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			var sources []memory.Source
			for _, t := range memory.On(memory.Own(s)) {
				sources = append(sources, t.Source)
				if t.Inherited {
					sources = append(sources, t.OwnSource())
				}
			}
			jobs, err := db.CurrentJobsContext(ctx, sources)
			if err != nil {
				return err
			}
			docs, err := embed.DocumentsContext(ctx, db, space, jobs)
			if err != nil {
				return err
			}
			hashes := make([]string, 0, len(docs))
			for _, hash := range docs {
				hashes = append(hashes, hash)
			}
			have, err := db.HaveEmbeddingsContext(ctx, space, hashes)
			if err != nil {
				return err
			}
			var linked map[string]string
			if req.Mode == "missing" && strings.HasPrefix(space, "space:") {
				linked, err = linkedDocHashesContext(ctx, db, space, jobs)
				if err != nil {
					return err
				}
			}
			n := 0
			for id, hash := range docs {
				if req.Mode == "all" || !have[hash] || (linked != nil && linked[id] != hash) {
					n++
				}
			}
			count += n
			if n == 0 {
				continue
			}
			chats++
			if queue {
				// Commit document links before queueing so existing status counts
				// include records which have never had an indexing attempt.
				if err := context.Cause(ctx); err != nil {
					return err
				}
				if _, err := embed.LinkDocumentsContext(ctx, db, space, jobs); err != nil {
					return err
				}
				if req.Mode == "all" {
					if err := context.Cause(ctx); err != nil {
						return err
					}
					if err := db.ForgetVectorsContext(ctx, space, hashes); err != nil {
						return err
					}
				}
				if err := context.Cause(ctx); err != nil {
					return err
				}
				m.worker.Reindex(key)
			}
		}
		return context.Cause(ctx)
	}
	var model string
	embeddingOff := false
	err := func() error {
		if queue {
			// Keep the model fixed while linking and invalidating its documents.
			if err := m.lockReindexSettings(ctx); err != nil {
				return err
			}
			defer m.mods.save.Unlock()
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		v := m.mods.query()
		if v == nil {
			embeddingOff = true
			return nil
		}
		model = v.VectorModel()
		space := v.SpaceKey()
		if queue {
			return m.worker.MaintainContext(ctx, func(ctx context.Context) error { return scan(ctx, space) })
		}
		return scan(ctx, space)
	}()
	if cause := context.Cause(ctx); cause != nil {
		err = cause
	}
	if err != nil {
		storeFailed(w, 500, err)
		return
	}
	if embeddingOff {
		settingsError(w, 400, "embedding_off")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"count": count, "chats": chats, "model": model, "mode": req.Mode, "queued": queue})
}

func (m *maintenance) reset(w http.ResponseWriter, r *http.Request) {
	m.resetWithStore(w, r, m.db.ResetData)
}

func (m *maintenance) resetWithStore(w http.ResponseWriter, r *http.Request, resetData func(context.Context) error) {
	if r.Method != http.MethodPost {
		settingsError(w, 405, "method_not_allowed")
		return
	}
	var req struct {
		Phrase string `json:"phrase"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		settingsError(w, 400, "bad_request")
		return
	}
	if req.Phrase != "전체 DB 초기화" {
		settingsError(w, 400, "reset_phrase_mismatch")
		return
	}
	if err := r.Context().Err(); err != nil {
		storeFailed(w, 500, err)
		return
	}
	resumeReindex := m.cancelReindex()
	defer resumeReindex()
	m.mods.save.Lock()
	defer m.mods.save.Unlock()
	err := m.server.Reset(func() error {
		return m.worker.Reset(func() error {
			var history *requestHistory
			if m.status != nil {
				history = &m.status.requests
			}
			err := history.withResetLock(func() error {
				if err := m.pipe.Reset(func() error {
					if err := r.Context().Err(); err != nil {
						return err
					}
					resetCtx := context.WithoutCancel(r.Context())
					if m.baseCtx != nil {
						ctx, cancel := context.WithCancel(resetCtx)
						defer cancel()
						stop := context.AfterFunc(m.baseCtx, cancel)
						defer stop()
						if m.baseCtx.Err() != nil {
							return m.baseCtx.Err()
						}
						resetCtx = ctx
					}
					return m.upkeepGate.pause(func() error { return resetData(resetCtx) })
				}); err != nil {
					return err
				}
				m.worker.Clear()
				if m.status != nil {
					m.status.mu.Lock()
					m.status.events, m.status.last = nil, map[string]*injection{}
					m.status.index, m.status.query = vectorPath{}, vectorPath{}
					hud := m.status.hud
					m.status.mu.Unlock()
					// The data is already gone. Report any cache clock cleanup error.
					if err := history.clear(); err != nil {
						log.Printf("cache clock: clear: %s", diagnostics.ErrorSummary(err.Error()))
					}
					if hud != nil {
						hud.clear()
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			if m.clearCold != nil {
				m.clearCold()
			}
			return nil
		})
	})
	if err != nil {
		storeFailed(w, 500, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"status": "ok", "settings_preserved": true})
}
