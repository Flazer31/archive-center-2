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
	"unicode/utf8"

	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

type presetInput struct {
	ID          string           `json:"id"`
	Kind        string           `json:"kind"`
	Name        string           `json:"name"`
	Provider    string           `json:"provider"`
	Model       string           `json:"model"`
	URL         string           `json:"url"`
	Key         *string          `json:"key"`
	ClearKey    bool             `json:"clear_key"`
	Reasoning   string           `json:"reasoning"`
	Options     provider.Options `json:"options"`
	Concurrency optLanes         `json:"concurrency"` // requests in flight (0 = automatic); left out or null, a saved preset keeps its own
}

type presetView struct {
	ID               string           `json:"id"`
	Kind             string           `json:"kind"`
	Name             string           `json:"name"`
	Provider         string           `json:"provider"`
	Model            string           `json:"model"`
	URL              string           `json:"url"`
	Origin           string           `json:"origin"`
	HasKey           bool             `json:"has_key"`
	Reasoning        string           `json:"reasoning"`
	Options          provider.Options `json:"options"`
	Concurrency      int              `json:"concurrency"`
	SupportedTargets []string         `json:"supported_targets"`
}

func publicPreset(p store.ModelPreset) presetView {
	return presetView{
		ID: p.ID, Kind: presetKind(p), Name: p.Name, Provider: p.Provider,
		Model: p.Model, URL: p.URL, Origin: p.Origin, HasKey: p.Key != "",
		Reasoning: p.Reasoning, Options: p.Options, Concurrency: p.Concurrency, SupportedTargets: presetTargets(p),
	}
}

func legacyDecisionAllowed(p store.ModelPreset, decision provider.DecisionProvider) bool {
	return p.Provider != "ollama" || p.Origin == "" || p.Origin == endpointOrigin(decision.DefaultURL, "")
}

func presetKind(p store.ModelPreset) string {
	switch p.Kind {
	case store.PresetKindChat, store.PresetKindDecision, store.PresetKindEmbedding:
		return p.Kind
	case "":
		_, chatOK := provider.Find(p.Provider)
		decision, decisionOK := provider.FindDecision(p.Provider)
		_, embedOK := provider.FindEmbed(p.Provider)
		if !chatOK && decisionOK {
			return store.PresetKindDecision
		}
		if chatOK && decisionOK && strings.TrimSpace(p.Model) == "" && legacyDecisionAllowed(p, decision) {
			return store.PresetKindDecision
		}
		if !chatOK && !decisionOK && embedOK {
			return store.PresetKindEmbedding
		}
	}
	return store.PresetKindChat
}

func presetTargets(p store.ModelPreset) []string {
	targets := []string{}
	switch p.Kind {
	case store.PresetKindChat:
		if _, ok := provider.Find(p.Provider); ok {
			return []string{"critic", "narrative", "preprocess"}
		}
	case store.PresetKindDecision:
		if _, ok := provider.FindDecision(p.Provider); ok {
			return []string{"decision"}
		}
	case store.PresetKindEmbedding:
		if _, ok := provider.FindEmbed(p.Provider); ok {
			return []string{"embedding"}
		}
	case "":
		_, chatOK := provider.Find(p.Provider)
		decision, decisionOK := provider.FindDecision(p.Provider)
		_, embedOK := provider.FindEmbed(p.Provider)
		isLegacyEmptyDecision := chatOK && decisionOK && strings.TrimSpace(p.Model) == "" && legacyDecisionAllowed(p, decision)
		if chatOK && !isLegacyEmptyDecision {
			targets = append(targets, "critic", "narrative", "preprocess")
		}
		if decisionOK && legacyDecisionAllowed(p, decision) {
			targets = append(targets, "decision")
		}
		if !chatOK && !decisionOK && embedOK {
			targets = append(targets, "embedding")
		}
	}
	return targets
}

func (req presetInput) record(previous store.ModelPreset) (store.ModelPreset, error) {
	p := store.ModelPreset{ID: strings.TrimSpace(req.ID), Name: strings.TrimSpace(req.Name), Provider: req.Provider, Model: strings.TrimSpace(req.Model), URL: strings.TrimSpace(req.URL), Reasoning: req.Reasoning, Options: req.Options}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" && previous.ID != "" && p.ID == previous.ID && previous.Kind != "" {
		kind = previous.Kind
	}
	switch kind {
	case "", store.PresetKindChat, store.PresetKindDecision, store.PresetKindEmbedding:
		p.Kind = kind
	default:
		return p, errors.New("invalid_preset_kind")
	}
	p.Reasoning = provider.NormalizeReasoning(p.Model, p.Reasoning)
	if p.Name == "" || utf8.RuneCountInString(p.Name) > 256 || len(p.ID) > 128 {
		return p, errors.New("invalid_preset")
	}
	if err := p.Options.Check(); err != nil {
		return p, err
	}
	if !req.Concurrency.ok() {
		return p, errors.New("bad_concurrency_lanes")
	}
	// a decision model and the host relay have no lanes of their own
	if presetKind(p) != store.PresetKindDecision && p.Provider != provider.HostProviderID {
		p.Concurrency = req.Concurrency.val
		if !req.Concurrency.set && previous.ID != "" && p.ID == previous.ID {
			p.Concurrency = previous.Concurrency
		}
	}
	chat, chatOK := provider.Find(p.Provider)
	decision, decisionOK := provider.FindDecision(p.Provider)
	embed, embedOK := provider.FindEmbed(p.Provider)
	var providerURL string
	checkChat := false
	switch kind {
	case store.PresetKindChat:
		if !chatOK {
			return p, provider.ErrUnknownProvider
		}
		providerURL, checkChat = chat.DefaultURL, true
	case store.PresetKindDecision:
		if !decisionOK {
			return p, provider.ErrUnknownProvider
		}
		p.Reasoning = ""
		if p.Provider == provider.HostProviderID {
			p.Options = provider.Options{AllowPlugins: p.Options.AllowPlugins}
		} else {
			p.Options = provider.Options{}
		}
		providerURL = decision.DefaultURL
	case store.PresetKindEmbedding:
		if !embedOK {
			return p, provider.ErrUnknownProvider
		}
		p.Reasoning, p.Options = "", provider.Options{}
		if p.Model == "" && embed.DefaultModel == "" {
			return p, provider.ErrModelRequired
		}
		providerURL = embed.DefaultURL
	case "":
		switch {
		case chatOK:
			providerURL, checkChat = chat.DefaultURL, !(decisionOK && p.Model == "")
		case decisionOK:
			providerURL = decision.DefaultURL
		case embedOK:
			providerURL = embed.DefaultURL
		default:
			return p, provider.ErrUnknownProvider
		}
	}
	if p.Provider == provider.HostProviderID {
		p.URL = ""
		if p.Model == "" {
			p.Model = "otherAx"
		}
		cfg := provider.Config{Provider: p.Provider, Model: p.Model, Options: p.Options}
		return p, cfg.Check()
	}
	defaultURL := p.URL == ""
	if defaultURL {
		p.URL = providerURL
	}
	if p.URL == "" {
		return p, provider.ErrURLRequired
	}
	u, err := url.Parse(p.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return p, errors.New("invalid_url")
	}
	p.Origin = endpointOrigin(p.URL, "")
	if defaultURL {
		p.URL = ""
	}
	switch {
	case req.Key != nil && strings.TrimSpace(*req.Key) != "":
		p.Key = strings.TrimSpace(*req.Key)
	case req.ClearKey || req.Key != nil:
	case p.ID == previous.ID && p.Provider == previous.Provider && p.Origin == previous.Origin && ((previous.Kind == p.Kind && presetKind(previous) == presetKind(p)) || (previous.Kind == "" && p.Kind == presetKind(previous))):
		p.Key = previous.Key
	}
	if checkChat {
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

// Resolve the provider default only when the preset did not specify a URL.
func presetConfigForRole(p store.ModelPreset, role string) provider.Config {
	cfg := presetConfig(p)
	if cfg.URL == "" {
		switch role {
		case "decision":
			if info, ok := provider.FindDecision(cfg.Provider); ok {
				cfg.URL = info.DefaultURL
			}
		case "embedding":
			if info, ok := provider.FindEmbed(cfg.Provider); ok {
				cfg.URL = info.DefaultURL
			}
		default:
			if info, ok := provider.Find(cfg.Provider); ok {
				cfg.URL = info.DefaultURL
			}
		}
	}
	return cfg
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

		switch req.Target {
		case "critic", "preprocess", "narrative", "decision", "embedding":
		default:
			settingsError(w, 400, "invalid_target")
			return
		}
		p, err := m.db.ModelPreset(m.box, req.ID)
		if err != nil {
			presetStoreError(w, err)
			return
		}
		if !slices.Contains(presetTargets(p), req.Target) {
			settingsError(w, 400, "unsupported_target_provider")
			return
		}
		cfg := presetConfigForRole(p, req.Target)
		if p.Provider != "risuai_host" && (p.URL != "" || p.Key != "") && endpointOrigin(cfg.URL, "") != p.Origin {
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
		case "embedding":
			embed, ok := provider.FindEmbed(p.Provider)
			if !ok {
				settingsError(w, 400, "unsupported_target_provider")
				return
			}
			if embed.NeedsURL && strings.TrimSpace(p.URL) == "" {
				settingsError(w, 400, "url_required")
				return
			}
			if strings.TrimSpace(p.Model) == "" && embed.DefaultModel == "" {
				settingsError(w, 400, "model_required")
				return
			}
		}
		if err := m.applyPreset(req.Target, p, cfg); err != nil {
			presetStoreError(w, err)
			return
		}
		writePresetJSON(w, map[string]any{"id": req.ID, "target": req.Target, "applied": true})
	}
}

func effectiveEmbedURL(c provider.EmbedConfig) string {
	u := strings.TrimRight(strings.TrimSpace(c.URL), "/")
	if u == "" {
		if info, ok := provider.FindEmbed(c.Provider); ok {
			u = strings.TrimRight(strings.TrimSpace(info.DefaultURL), "/")
		}
	}
	return u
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
		if p.Provider != provider.HostProviderID { // the host relay has no lanes: the saved count stays for the next critic
			s.CriticConcurrency = p.Concurrency
		}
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
	case "embedding":
		m.mu.RLock()
		s := m.saved
		m.mu.RUnlock()
		vault := activeVault(s)
		prevEmbed, _ := m.embedding(s)
		s.EmbedProvider = p.Provider
		s.EmbedModel = strings.TrimSpace(p.Model)
		s.EmbedURL = strings.TrimSpace(p.URL)
		s.EmbedKey = p.Key
		s.EmbedConcurrency = p.Concurrency
		nextEmbed, _ := m.embedding(s)
		if nextEmbed.Provider != prevEmbed.Provider || nextEmbed.Model != prevEmbed.Model || effectiveEmbedURL(nextEmbed) != effectiveEmbedURL(prevEmbed) {
			s.EmbedDeployment = ""
		}
		if err := m.db.SetModelSettingsWithVault(m.box, s, vault); err != nil {
			return err
		}
		m.apply(s, true)
		return nil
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
