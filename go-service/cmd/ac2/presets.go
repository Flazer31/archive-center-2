package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

type presetInput struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	Provider  string           `json:"provider"`
	Model     string           `json:"model"`
	URL       string           `json:"url"`
	Key       *string          `json:"key"`
	ClearKey  bool             `json:"clear_key"`
	Reasoning string           `json:"reasoning"`
	Options   provider.Options `json:"options"`
}

type presetView struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	Provider  string           `json:"provider"`
	Model     string           `json:"model"`
	URL       string           `json:"url"`
	Origin    string           `json:"origin"`
	HasKey    bool             `json:"has_key"`
	Reasoning string           `json:"reasoning"`
	Options   provider.Options `json:"options"`
}

func publicPreset(p store.ModelPreset) presetView {
	return presetView{p.ID, p.Name, p.Provider, p.Model, p.URL, p.Origin, p.Key != "", p.Reasoning, p.Options}
}

func (req presetInput) record(previous store.ModelPreset) (store.ModelPreset, error) {
	p := store.ModelPreset{ID: strings.TrimSpace(req.ID), Name: strings.TrimSpace(req.Name), Provider: req.Provider, Model: strings.TrimSpace(req.Model), URL: strings.TrimSpace(req.URL), Reasoning: req.Reasoning, Options: req.Options}
	if p.Name == "" || len(p.Name) > 256 || len(p.ID) > 128 {
		return p, errors.New("invalid_preset")
	}
	if err := p.Options.Check(); err != nil {
		return p, err
	}
	chat, chatOK := provider.Find(p.Provider)
	decision, decisionOK := provider.FindDecision(p.Provider)
	if !chatOK && !decisionOK {
		return p, provider.ErrUnknownProvider
	}
	if p.Provider == "risuai_host" {
		p.URL = ""
		if p.Model == "" {
			p.Model = "otherAx"
		}
		cfg := provider.Config{Provider: p.Provider, Model: p.Model, Options: p.Options}
		return p, cfg.Check()
	}
	if p.URL == "" {
		if chatOK {
			p.URL = chat.DefaultURL
		} else {
			p.URL = decision.DefaultURL
		}
	}
	if p.URL == "" {
		return p, provider.ErrURLRequired
	}
	u, err := url.Parse(p.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return p, errors.New("invalid_url")
	}
	p.Origin = endpointOrigin(p.URL, "")
	switch {
	case req.Key != nil && strings.TrimSpace(*req.Key) != "":
		p.Key = strings.TrimSpace(*req.Key)
	case req.ClearKey || req.Key != nil:
	case p.ID == previous.ID && p.Provider == previous.Provider && p.Origin == previous.Origin:
		p.Key = previous.Key
	}
	if chatOK && !(decisionOK && p.Model == "") {
		cfg := presetConfig(p)
		if err := checkChatConfig(cfg, true); err != nil {
			return p, err
		}
	}
	return p, nil
}

// presetConfig copies only the saved credential for this preset. The
// ordinary provider vault is never consulted during apply.
func presetConfig(p store.ModelPreset) provider.Config {
	return provider.Config{Provider: p.Provider, Model: p.Model, URL: p.URL, Key: p.Key, Reasoning: p.Reasoning, Options: p.Options, NoRedirect: true}
}

func (m *models) presetsHandler(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m.save.Lock()
		defer m.save.Unlock()
		if r.Method == http.MethodGet && action == "" {
			presets, vault, err := m.db.ModelCatalog(m.box)
			if err != nil {
				settingsError(w, 500, "store_failed")
				return
			}
			out := make([]presetView, 0, len(presets))
			for _, p := range presets {
				out = append(out, publicPreset(p))
			}
			slices.SortFunc(out, func(a, b presetView) int {
				if byName := strings.Compare(a.Name, b.Name); byName != 0 {
					return byName
				}
				return strings.Compare(a.ID, b.ID)
			})
			slices.SortFunc(vault, func(a, b store.VaultPresence) int {
				if byProvider := strings.Compare(a.Provider, b.Provider); byProvider != 0 {
					return byProvider
				}
				return strings.Compare(a.Origin, b.Origin)
			})
			writePresetJSON(w, map[string]any{"presets": out, "vault": vault})
			return
		}
		if r.Method != http.MethodPost {
			settingsError(w, 405, "method_not_allowed")
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
		if action == "" {
			var req presetInput
			if dec.Decode(&req) != nil {
				settingsError(w, 400, "bad_request")
				return
			}
			req.ID = strings.TrimSpace(req.ID)
			if req.ID == "" {
				var id [16]byte
				if _, err := rand.Read(id[:]); err != nil {
					settingsError(w, 500, "store_failed")
					return
				}
				req.ID = hex.EncodeToString(id[:])
			}
			old, err := m.db.ModelPreset(m.box, req.ID)
			if err != nil && !errors.Is(err, store.ErrModelPresetNotFound) {
				settingsError(w, 500, "store_failed")
				return
			}
			p, err := req.record(old)
			if err != nil {
				settingsError(w, 400, err.Error())
				return
			}
			if err := m.db.SetModelPreset(m.box, p); err != nil {
				settingsError(w, 500, "store_failed")
				return
			}
			writePresetJSON(w, publicPreset(p))
			return
		}

		var req struct {
			ID     string `json:"id"`
			Target string `json:"target"`
		}
		if dec.Decode(&req) != nil || strings.TrimSpace(req.ID) == "" {
			settingsError(w, 400, "bad_request")
			return
		}
		req.ID = strings.TrimSpace(req.ID)
		if action == "delete" {
			if err := m.db.DeleteModelPreset(req.ID); err != nil {
				presetStoreError(w, err)
				return
			}
			writePresetJSON(w, map[string]any{"id": req.ID, "deleted": true})
			return
		}

		p, err := m.db.ModelPreset(m.box, req.ID)
		if err != nil {
			presetStoreError(w, err)
			return
		}
		cfg := presetConfig(p)
		if p.Provider != "risuai_host" && endpointOrigin(p.URL, "") != p.Origin {
			settingsError(w, 500, "store_failed")
			return
		}
		switch req.Target {
		case "critic", "preprocess", "narrative":
			// A preset whose key was cleared remains configurable. The
			// corresponding role reports key_required before a model call.
			if err := checkChatConfig(cfg, true); err != nil {
				settingsError(w, 400, err.Error())
				return
			}
		case "decision":
			if _, ok := provider.FindDecision(p.Provider); !ok {
				settingsError(w, 400, "unsupported_target_provider")
				return
			}
		default:
			settingsError(w, 400, "invalid_target")
			return
		}
		if err := m.applyPreset(req.Target, p, cfg); err != nil {
			presetStoreError(w, err)
			return
		}
		writePresetJSON(w, map[string]any{"id": req.ID, "target": req.Target, "applied": true})
	}
}

func (m *models) applyPreset(target string, p store.ModelPreset, cfg provider.Config) error {
	switch target {
	case "critic":
		m.mu.RLock()
		s := m.saved
		m.mu.RUnlock()
		vault := activeVault(s)
		s.CriticSet, s.CriticPresetID = true, p.ID
		s.Provider, s.Model, s.URL, s.Key, s.Reasoning, s.Options = cfg.Provider, cfg.Model, cfg.URL, cfg.Key, cfg.Reasoning, cfg.Options
		if err := m.db.SetModelSettingsWithVault(m.box, s, vault); err != nil {
			return err
		}
		m.apply(s, true)
		return nil
	case "preprocess":
		s, err := m.db.PreprocessSettings(m.box)
		if err != nil {
			return err
		}
		s.AI, s.AIOwn = cfg, true
		return m.db.SetPreprocessSettings(m.box, s)
	case "narrative":
		s, err := m.db.NarrativeSettings(m.box)
		if err != nil {
			return err
		}
		s.AI, s.AIOwn = cfg, true
		return m.db.SetNarrativeSettings(m.box, s)
	case "decision":
		return m.db.SetDecisionConnection(m.box, store.DecisionSettings{Provider: cfg.Provider, Model: cfg.Model, URL: cfg.URL, Key: cfg.Key}, cfg.Options, cfg.Reasoning)
	}
	return errors.New("invalid_target")
}

func writePresetJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(data)
}

func presetStoreError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrModelPresetNotFound) {
		settingsError(w, 404, "preset_not_found")
	} else {
		settingsError(w, 500, "store_failed")
	}
}
