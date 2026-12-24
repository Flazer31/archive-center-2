package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/secret"
	"archivecenter2/goservice/internal/store"
)

// embedSuggestions are the models the settings screen suggests per
// embedding provider (any model may be typed, as in AC1).
var embedSuggestions = map[string][]string{
	"voyageai": {"voyage-context-4", "voyage-4-large"},
	"openai":   {"text-embedding-3-small", "text-embedding-3-large"},
	"gemini":   {"gemini-embedding-001"},
	"vertex":   {"gemini-embedding-001", "text-embedding-005", "text-multilingual-embedding-002"},
	"ollama":   {"nomic-embed-text", "mxbai-embed-large", "bge-m3", "embeddinggemma", "qwen3-embedding"},
}

// models holds the connections the settings screen sets and puts them to
// use: the critic in the generation worker (from its next job), the
// embedding in delivery and indexing (from the next request). Until a
// setting is saved, the -gen-* flags and VOYAGE_API_KEY serve. Saving never
// calls a provider.
type models struct {
	db     *store.DB
	box    *secret.Box
	worker *generate.Worker

	flagCritic  provider.Config // from -gen-*; Provider "" = none
	flagRetries int             // -gen-retries
	flagEmbed   string          // -embed-model (a Voyage model)
	envKey      string          // VOYAGE_API_KEY (Voyage only)

	// The gates are made once and kept over every settings change, so calls
	// of the last connection still under way count with the new one's.
	gate      *provider.LLMGate // one slot: local or serialized chat models
	embedGate *provider.LLMGate // queries and indexing together
	cloudGate *provider.LLMGate // the critic on a cloud service
	save      sync.Mutex        // one change at a time: read, store, put to use
	mu        sync.RWMutex
	saved     store.ModelSettings
	embedder  *provider.Embedder
	problem   string // why the critic cannot run ("" = it can, or none is set)
	running   string // the critic connection in use (signature; "" = none yet)
	vectors   string // the embedding connection in use (signature; "" = none)
}

// signature names a connection by its provider, model and key (the key by a
// hash): what counts as another critic.
func signature(provider, model, key string) string {
	sum := sha256.Sum256([]byte(key))
	return strings.Join([]string{provider, model, hex.EncodeToString(sum[:8])}, "|")
}

// critic is the configuration in effect: the saved one ("off" when the
// screen saved none), else the flags.
func (m *models) critic(s store.ModelSettings) (provider.Config, string) {
	// a redirect is not followed: the key and the story go only to the
	// address set
	if s.CriticSet {
		if s.Provider == "" {
			return provider.Config{}, "off"
		}
		return provider.Config{Provider: s.Provider, Model: s.Model, URL: s.URL, Key: s.Key, Reasoning: s.Reasoning, Options: s.Options, NoRedirect: true}, "saved"
	}
	if m.flagCritic.Provider != "" {
		c := m.flagCritic
		c.NoRedirect = true
		return c, "flags"
	}
	return provider.Config{}, "none"
}

// embedding is the embedding connection in effect and where its key comes
// from: the saved provider (Voyage until one is saved, with the
// -embed-model flag), its saved model or the provider's default, and the
// saved key, else VOYAGE_API_KEY for the official Voyage origin.
func (m *models) embedding(s store.ModelSettings) (provider.EmbedConfig, string) {
	c := provider.EmbedConfig{Provider: s.EmbedProvider, Model: s.EmbedModel, URL: s.EmbedURL, Key: s.EmbedKey, DeploymentID: s.EmbedDeployment}
	if c.Provider == "" {
		c.Provider = "voyageai"
	}
	if c.Model == "" {
		if c.Provider == "voyageai" && m.flagEmbed != "" {
			c.Model = m.flagEmbed
		} else if p, ok := provider.FindEmbed(c.Provider); ok {
			c.Model = p.DefaultModel
		}
	}
	if c.Key != "" {
		return c, "saved"
	}
	if c.Provider == "voyageai" && m.envKey != "" {
		p, _ := provider.FindEmbed(c.Provider)
		if endpointOrigin(c.URL, p.DefaultURL) == endpointOrigin(p.DefaultURL, "") {
			c.Key = m.envKey
			return c, "env"
		}
	}
	return c, "none"
}

// apply puts settings to use: at a start (saved false) as they are; for a
// save on the settings screen (saved true) also, with another critic, the
// turns the last one could not make get their calls again, and with
// another embedding connection the missing vectors of every chat are
// filled.
func (m *models) apply(s store.ModelSettings, saved bool) {
	s.RequestConcurrency = concurrencyMode(s.RequestConcurrency)
	gate := m.llmGate()
	cfg, source := m.critic(s)
	var chat provider.Chatter
	problem := ""
	if cfg.Provider != "" {
		c, err := provider.New(cfg)
		if err != nil {
			problem = err.Error()
			log.Printf("critic: %s (%s)", problem, cfg.Provider)
		} else {
			chat = c
			if serializeChat(s.RequestConcurrency, cfg) {
				chat = provider.WrapChat(chat, gate, provider.PriorityBackground)
			} else if cfg.Provider != provider.HostProviderID {
				chat = provider.WrapChat(chat, m.cloudChatGate(), provider.PriorityBackground)
			}
		}
	}
	ec, _ := m.embedding(s)
	v, err := provider.NewEmbedder(ec) // nil (no vectors) while it lacks something, e.g. a key
	if err != nil {
		v = nil
	}
	embedLimit := provider.DefaultCloudEmbedConcurrency
	if serializeEmbed(s.RequestConcurrency, ec) {
		embedLimit = 1
	}
	m.embeddingGate().SetLimit(embedLimit)
	if m.worker != nil {
		m.worker.SetMaxIndexRunners(embedLimit)
		// a cloud critic starts no more chats than its gate lets call, so no
		// call spends its own timeout waiting for a slot
		chatLimit := 0
		if chat != nil && !serializeChat(s.RequestConcurrency, cfg) && cfg.Provider != provider.HostProviderID {
			chatLimit = provider.DefaultCloudChatConcurrency
		}
		m.worker.SetMaxChatRunners(chatLimit)
	}
	if m.db != nil && v.CanonicalLegacyEligible() {
		adopted, err := m.db.AdoptCanonicalLegacySpace(v, saved)
		if err != nil {
			log.Printf("embedding: adopt legacy space: %v", err)
		} else if adopted {
			log.Printf("embedding: promoted legacy vectors for %s into %s", v.VectorModel(), v.SpaceKey())
		}
	}
	m.mu.Lock()
	m.saved, m.embedder, m.problem = s, v, problem
	prev, prevVectors := m.running, m.vectors
	if chat != nil {
		m.running = signature(cfg.Provider+"|"+cfg.URL, cfg.Model, cfg.Key)
	}
	m.vectors = ""
	if v != nil {
		connection := ec.Provider + "|" + ec.URL
		if ec.DeploymentID != "" {
			connection += "|" + ec.DeploymentID
		}
		m.vectors = signature(connection, ec.Model, ec.Key)
	}
	changed := saved && chat != nil && prev != m.running
	refill := saved && v != nil && prevVectors != m.vectors
	m.mu.Unlock()
	if m.worker != nil {
		retries := s.Retries
		if source == "flags" {
			retries = m.flagRetries
		}
		if chat == nil {
			m.worker.Configure(nil, "", retries)
		} else {
			m.worker.Configure(chat, cfg.Model, retries)
		}
		m.worker.SetKnownMax(s.KnownChars)
		switch {
		case changed:
			m.worker.Rearm() // also runs every chat again, filling vectors
		case refill:
			if err := m.worker.Resume(); err != nil {
				log.Printf("embedding changed: resume: %v", err)
			}
		}
	}
}

// query is the embedding connection now, for delivery's query vector (nil =
// none). Its requests go before the indexer's waiting ones.
func (m *models) query() *provider.Embedder {
	return m.connection().WithGate(m.embeddingGate(), provider.PriorityInteractive)
}

// indexer is the same connection for indexing (nil = none).
func (m *models) indexer() *provider.Embedder {
	return m.connection().WithGate(m.embeddingGate(), provider.PriorityBackground)
}

func (m *models) connection() *provider.Embedder {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.embedder
}

func last4(k string) string {
	k = strings.TrimSpace(k)
	if len(k) <= 4 {
		return ""
	}
	return k[len(k)-4:]
}

// view is what the settings screen shows: values, which key is set (its end
// only), and the choices, all decided here.
func (m *models) view() map[string]any {
	m.mu.RLock()
	s, problem, emb := m.saved, m.problem, m.embedder
	m.mu.RUnlock()
	cfg, source := m.critic(s)
	ec, esource := m.embedding(s)
	vectorModel := ""
	spaceKey := ""
	spaceNamespace := ""
	dimension := 0
	reindexState := "off"
	waiting := 0
	if emb != nil {
		vectorModel = emb.VectorModel()
		spaceNamespace = emb.SpaceKey()
		reindexState = "unknown"
		if m.db != nil {
			spaceKey, dimension, _ = m.db.EmbeddingSpace(spaceNamespace)
			if n, err := m.db.VectorsWaiting(spaceNamespace); err == nil {
				waiting = n
				reindexState = "ready"
				if n > 0 {
					reindexState = "reindex_required"
				}
			}
		}
	}
	retries := s.Retries
	if source == "flags" {
		retries = m.flagRetries // as apply gives the worker
	}
	return map[string]any{
		"critic": map[string]any{
			"timeout_ms": cfg.TimeoutMS, "temperature": cfg.Temperature, "max_tokens": cfg.MaxTokens,
			"extra_headers_json": cfg.ExtraHeadersJSON, "extra_body_json": cfg.ExtraBodyJSON,
			"service_tier": cfg.ServiceTier, "claude_prompt_cache": cfg.ClaudePromptCache, "flex_fallback_standard": cfg.FlexFallbackStandard, "allow_plugins": cfg.AllowPlugins,
			"preset_id": s.CriticPresetID, "has_key": cfg.Key != "",
			"provider": cfg.Provider, "model": cfg.Model, "url": cfg.URL, "reasoning": cfg.Reasoning, "retries": retries, "known_chars": s.KnownChars,
			"key_set": cfg.Key != "", "key_last4": last4(cfg.Key), "source": source, "problem": problem,
		},
		"embedding": map[string]any{
			"provider": ec.Provider, "model": ec.Model, "url": ec.URL, "key_set": ec.Key != "", "key_last4": last4(ec.Key), "key_source": esource,
			"ready": emb != nil, "vector_model": vectorModel, "suggestions": embedSuggestions,
			"space_key": spaceKey, "space_namespace": spaceNamespace, "dimension": dimension, "deployment_id": ec.DeploymentID, "reindex_state": reindexState, "vectors_waiting": waiting,
		},
		"request_concurrency":    concurrencyMode(s.RequestConcurrency),
		"providers":              provider.Providers,
		"embed_providers":        provider.EmbedProviders,
		"host_provider":          provider.HostChatProvider,
		"host_modes":             provider.HostModes,
		"service_tier_providers": tierProviders(),
		"service_tier_support":   tierSupport(),
	}
}

func modelsError(w http.ResponseWriter, status int, code string) {
	settingsError(w, status, code)
}

// handler answers GET /settings/models (the view) and POST with the changes:
// {"critic": {"provider","model","url","reasoning","retries","key","clear_key"},
// "embedding": {"model","key","clear_key"}}. A key is replaced only when a new
// one is sent; "provider": "" turns generation off.
func (m *models) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
		case http.MethodPost:
			var req struct {
				RequestConcurrency *string `json:"request_concurrency"`
				Critic             *struct {
					provider.Options
					Provider   string `json:"provider"`
					Model      string `json:"model"`
					URL        string `json:"url"`
					Reasoning  string `json:"reasoning"`
					Retries    *int   `json:"retries"`
					KnownChars *int   `json:"known_chars"`
					Key        string `json:"key"`
					ClearKey   bool   `json:"clear_key"`
				} `json:"critic"`
				Embedding *struct {
					Provider     string  `json:"provider"`
					Model        string  `json:"model"`
					URL          string  `json:"url"`
					Key          string  `json:"key"`
					ClearKey     bool    `json:"clear_key"`
					DeploymentID *string `json:"deployment_id"`
				} `json:"embedding"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				modelsError(w, http.StatusBadRequest, "bad_request")
				return
			}
			if req.RequestConcurrency != nil {
				if _, ok := provider.NormalizeConcurrency(*req.RequestConcurrency); !ok {
					modelsError(w, http.StatusBadRequest, "bad_request_concurrency")
					return
				}
			}
			m.save.Lock()
			defer m.save.Unlock()
			m.mu.RLock()
			s := m.saved
			m.mu.RUnlock()
			if req.RequestConcurrency != nil {
				s.RequestConcurrency = concurrencyMode(*req.RequestConcurrency)
			}
			var vault []store.VaultCredential
			if c := req.Critic; c != nil {
				prior := s
				origin := chatOrigin(c.Provider, c.URL)
				originChanged := c.Provider == s.Provider && origin != chatOrigin(s.Provider, s.URL)
				newScope := c.Provider != s.Provider || originChanged
				if newScope {
					vault = activeVault(prior)
					s.Key, s.CriticPresetID = "", ""
				}
				s.CriticSet = true
				s.Provider, s.Model, s.URL, s.Reasoning = c.Provider, strings.TrimSpace(c.Model), strings.TrimSpace(c.URL), c.Reasoning
				if c.Retries != nil {
					s.Retries = *c.Retries
				}
				if c.KnownChars != nil {
					s.KnownChars = *c.KnownChars
				}
				s.Options = c.Options
				if err := s.Options.Check(); err != nil {
					modelsError(w, http.StatusBadRequest, err.Error())
					return
				}
				key := strings.TrimSpace(c.Key)
				switch {
				case key != "":
					s.Key, s.CriticPresetID = key, ""
				case c.ClearKey:
					s.Key = ""
				case newScope && vaultOrigin(s.Provider, origin):
					var err error
					s.Key, err = m.db.VaultKey(m.box, s.Provider, origin)
					if err != nil {
						modelsError(w, http.StatusInternalServerError, "store_failed")
						return
					}
				}
				if s.Provider == provider.HostProviderID {
					s.URL, s.Key = "", ""
					if s.Model == "" {
						s.Model = "otherAx"
					}
				}
				if s.Provider != "" {
					cfg, _ := m.critic(s)
					err := checkChatConfig(cfg, c.ClearKey || originChanged && prior.Key != "")
					if err != nil {
						modelsError(w, http.StatusBadRequest, err.Error())
						return
					}
				}
				if s.CriticPresetID == "" && vaultOrigin(s.Provider, origin) && (s.Key != "" || c.ClearKey) {
					vault = append(vault, store.VaultCredential{Provider: s.Provider, Origin: origin, Key: s.Key})
				}
			}
			if e := req.Embedding; e != nil {
				cur, _ := m.embedding(s)
				if e.Provider == "" {
					e.Provider = cur.Provider // no provider sent: the one in effect
				}
				p, ok := provider.FindEmbed(e.Provider)
				if !ok {
					modelsError(w, http.StatusBadRequest, "unknown_provider")
					return
				}
				if p.NeedsURL && strings.TrimSpace(e.URL) == "" {
					modelsError(w, http.StatusBadRequest, "url_required")
					return
				}
				if e.Provider != cur.Provider || endpointOrigin(cur.URL, p.DefaultURL) != endpointOrigin(e.URL, p.DefaultURL) {
					s.EmbedKey = ""
				}
				s.EmbedProvider, s.EmbedModel, s.EmbedURL = e.Provider, strings.TrimSpace(e.Model), strings.TrimSpace(e.URL)
				if e.DeploymentID != nil {
					s.EmbedDeployment = strings.TrimSpace(*e.DeploymentID)
				} else if e.Provider != cur.Provider || s.EmbedModel != cur.Model || s.EmbedURL != cur.URL {
					s.EmbedDeployment = ""
				}
				if e.ClearKey {
					s.EmbedKey = ""
				}
				if strings.TrimSpace(e.Key) != "" {
					s.EmbedKey = strings.TrimSpace(e.Key)
				}
			}
			if err := m.db.SetModelSettingsWithVault(m.box, s, vault); err != nil {
				if errors.Is(err, store.ErrBadRetries) {
					modelsError(w, http.StatusBadRequest, "bad_retries")
					return
				}
				if errors.Is(err, store.ErrBadKnownChars) {
					modelsError(w, http.StatusBadRequest, "bad_known_chars")
					return
				}
				modelsError(w, http.StatusInternalServerError, "store_failed")
				return
			}
			m.apply(s, true)
		default:
			modelsError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(m.view())
	}
}

func concurrencyMode(raw string) string {
	mode, _ := provider.NormalizeConcurrency(raw)
	if mode == "" {
		return provider.ConcurrencyAuto
	}
	return mode
}
func (m *models) llmGate() *provider.LLMGate {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gate == nil {
		m.gate = provider.NewLLMGate()
	}
	return m.gate
}

// embeddingGate bounds the embedding requests in flight; apply sets its limit.
func (m *models) embeddingGate() *provider.LLMGate {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.embedGate == nil {
		m.embedGate = provider.NewBoundedLLMGate(provider.DefaultCloudEmbedConcurrency)
	}
	return m.embedGate
}

// cloudChatGate bounds the critic's calls to a cloud service.
func (m *models) cloudChatGate() *provider.LLMGate {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cloudGate == nil {
		m.cloudGate = provider.NewBoundedLLMGate(provider.DefaultCloudChatConcurrency)
	}
	return m.cloudGate
}
func endpointOrigin(endpoint, fallback string) string {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		endpoint = fallback
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return endpoint
	}
	scheme := strings.ToLower(u.Scheme)
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if scheme == "https" && port == "443" || scheme == "http" && port == "80" {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host
}

func chatOrigin(id, address string) string {
	p, _ := provider.Find(id)
	return endpointOrigin(address, p.DefaultURL)
}

func chatEndpointOriginChanged(id, old, next string) bool {
	return chatOrigin(id, old) != chatOrigin(id, next)
}

func vaultOrigin(id, origin string) bool {
	return id != "" && id != "risuai_host" && origin != ""
}

func activeVault(s store.ModelSettings) []store.VaultCredential {
	origin := chatOrigin(s.Provider, s.URL)
	if s.CriticSet && s.CriticPresetID == "" && s.Key != "" && vaultOrigin(s.Provider, origin) {
		return []store.VaultCredential{{Provider: s.Provider, Origin: origin, Key: s.Key}}
	}
	return nil
}

func checkChatConfig(cfg provider.Config, allowNoKey bool) error {
	if allowNoKey && strings.TrimSpace(cfg.Key) == "" {
		// Config.Check validates the key's presence before validating the
		// reasoning choice. This copy is never passed to a provider.
		cfg.Key = "validation only"
	}
	return cfg.Check()
}

func serializeChat(mode string, cfg provider.Config) bool {
	endpoint := strings.TrimSpace(cfg.URL)
	if endpoint == "" {
		if p, ok := provider.Find(cfg.Provider); ok {
			endpoint = p.DefaultURL
		}
	}
	return provider.ShouldSerialize(mode, endpoint, cfg.Model)
}

// serializeEmbed is serializeChat for the embedding connection.
func serializeEmbed(mode string, ec provider.EmbedConfig) bool {
	endpoint := strings.TrimSpace(ec.URL)
	if endpoint == "" {
		if p, ok := provider.FindEmbed(ec.Provider); ok {
			endpoint = p.DefaultURL
		}
	}
	return provider.ShouldSerialize(mode, endpoint, ec.Model)
}

func (m *models) interactiveChat(base provider.Chatter, cfg provider.Config) provider.Chatter {
	m.mu.RLock()
	mode := m.saved.RequestConcurrency
	m.mu.RUnlock()
	if serializeChat(mode, cfg) {
		return provider.WrapChat(base, m.llmGate(), provider.PriorityInteractive)
	}
	return base
}
func (m *models) interactiveDecision(base provider.DecisionClient) provider.DecisionClient {
	service, endpoint, model := base.Connection()
	if service == provider.HostProviderID {
		var o provider.Options
		if m.db != nil {
			o, _, _ = m.db.DecisionOptions(service, model)
		}
		base = provider.NewHostDecision(model, o)
		_, endpoint, _ = base.Connection()
	}
	m.mu.RLock()
	mode := m.saved.RequestConcurrency
	m.mu.RUnlock()
	if provider.ShouldSerialize(mode, endpoint, model) {
		return provider.WrapDecision(base, m.llmGate(), provider.PriorityInteractive)
	}
	return base
}
