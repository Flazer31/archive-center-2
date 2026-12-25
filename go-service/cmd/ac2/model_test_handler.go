package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// modelTestPrompt is all a chat connection test sends.
const modelTestPrompt = "연결 시험입니다. OK라고만 짧게 답해 주세요."

var errNoVector = errors.New("no_vector")

// testHandler is POST /v2/settings/models/test {"target"}: it asks the saved
// connection of one role once (one paid call) and tells whether it answered.
// It only reads: no setting, status or index changes, and a delivery under way
// stays valid. The call takes its turn in the same gates as the role's own.
func (m *models) testHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			settingsError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		var req struct {
			Target string `json:"target"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			settingsError(w, http.StatusBadRequest, "bad_request")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		switch req.Target {
		case "critic", "preprocess", "narrative":
			m.testChat(ctx, w, req.Target)
		case "embedding":
			m.testEmbedding(ctx, w)
		default:
			settingsError(w, http.StatusBadRequest, "bad_target")
		}
	}
}

// testChatConfig is a role's saved connection, whether or not the role is
// turned on, and whether it is the critic's (the one in saved).
func (m *models) testChatConfig(saved store.ModelSettings, target string) (cfg provider.Config, borrowed bool, err error) {
	own := false
	if target != "critic" {
		if m.db == nil {
			return cfg, false, errors.New("no database")
		}
		if target == "preprocess" {
			s, err := m.db.PreprocessSettings(m.box)
			if err != nil {
				return cfg, false, err
			}
			cfg, own = s.AI, s.AIOwn
		} else {
			s, err := m.db.NarrativeSettings(m.box)
			if err != nil {
				return cfg, false, err
			}
			cfg, own = s.AI, s.AIOwn
		}
	}
	if !own {
		cfg, _ = m.critic(saved)
	}
	cfg.NoRedirect = true // the key goes only to the address set
	noFallback := false
	cfg.FlexFallbackStandard = &noFallback // one call: the Flex set answers, or the test fails
	return cfg, target != "critic" && !own, nil
}

func (m *models) testChat(ctx context.Context, w http.ResponseWriter, target string) {
	// one reading of the settings gives both the connection and its gate
	m.mu.RLock()
	saved := m.saved
	m.mu.RUnlock()
	cfg, borrowed, err := m.testChatConfig(saved, target)
	if err != nil {
		storeFailed(w, http.StatusInternalServerError, err)
		return
	}
	refuse := func(code string) {
		if !borrowed {
			settingsError(w, http.StatusBadRequest, code)
			return
		}
		// as settingsError, and that it is the critic's connection
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]any{"status": "error", "code": code, "detail": http.StatusText(http.StatusBadRequest), "borrowed_critic": true})
	}
	if cfg.Provider == "" {
		code := "ai_off"
		if target == "critic" {
			code = "critic_off"
		}
		refuse(code)
		return
	}
	base, err := provider.New(cfg)
	if err != nil {
		refuse(err.Error())
		return
	}
	start := time.Now()
	res, err := m.interactiveChatWith(saved, base, cfg).Chat(ctx, modelTestPrompt)
	out := map[string]any{"ok": err == nil && strings.TrimSpace(res.Content) != "", "target": target, "ms": time.Since(start).Milliseconds(),
		"provider": cfg.Provider, "model": strings.TrimSpace(cfg.Model), "borrowed_critic": borrowed}
	switch {
	case err != nil:
		out["error"] = err.Error() // keys are masked by the provider package
	case out["ok"] == false:
		out["error"] = "no_answer"
	}
	v2JSON(w, out)
}

func (m *models) testEmbedding(ctx context.Context, w http.ResponseWriter) {
	m.mu.RLock()
	saved, emb := m.saved, m.embedder
	m.mu.RUnlock()
	ec, _ := m.embedding(saved)
	if emb == nil {
		code := "embed_off"
		if _, err := provider.NewEmbedder(ec); err != nil {
			code = err.Error()
		}
		settingsError(w, http.StatusBadRequest, code)
		return
	}
	start := time.Now()
	vec, err := testVector(ctx, emb.WithGate(m.embeddingGate(), provider.PriorityInteractive))
	out := map[string]any{"ok": err == nil, "target": "embedding", "ms": time.Since(start).Milliseconds(),
		"provider": emb.Provider(), "model": emb.VectorModel(), "dims": len(vec)}
	if err != nil {
		out["error"] = err.Error()
	}
	v2JSON(w, out)
}

// testVector embeds one short query as delivery does (queryVector), through
// the contextualized endpoint for a voyage-context model.
func testVector(ctx context.Context, e *provider.Embedder) ([]float32, error) {
	const text = "연결 시험"
	var vectors [][]float32
	var err error
	if e.Contextual() {
		var r provider.GroupEmbedding
		if r, err = e.EmbedGroups(ctx, [][]string{{text}}, "query"); len(r.Vectors) > 0 {
			vectors = r.Vectors[0]
		}
	} else {
		var r provider.Embedding
		r, err = e.Embed(ctx, []string{text}, "query")
		vectors = r.Vectors
	}
	if errors.Is(err, provider.ErrNoVector) {
		return nil, errNoVector
	}
	if err != nil {
		return nil, err
	}
	vec := firstVector(vectors)
	if !searchableVector(vec) {
		return nil, errNoVector
	}
	return vec, nil
}

// searchableVector: a vector a search can use has a length, only finite
// numbers and a direction.
func searchableVector(vec []float32) bool {
	direction := false
	for _, x := range vec {
		if f := float64(x); math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
		direction = direction || x != 0
	}
	return direction
}
