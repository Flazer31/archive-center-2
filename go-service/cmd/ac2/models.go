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
	db     modelStore
	box    *secret.Box
	worker *generate.Worker

	flagCritic  provider.Config // from -gen-*; Provider "" = none
	flagRetries int             // -gen-retries
	flagEmbed   string          // -embed-model (a Voyage model)
	envKey      string          // VOYAGE_API_KEY (Voyage only)

	// The gates are made once and kept over every settings change, so calls
	// of the last connection still under way count with the new one's.
	gate       *provider.LLMGate // one slot: serialized models that do not share the critic's gate
	embedGate  *provider.LLMGate // queries and indexing together
	criticLane *provider.LLMGate // every critic but the host relay, for whichever role calls it
	save       sync.Mutex        // one change at a time: read, store, put to use
	mu         sync.RWMutex
	saved      store.ModelSettings
	embedder   *provider.Embedder
	problem    string // why the critic cannot run ("" = it can, or none is set)
	running    string // the critic connection in use (signature; "" = none yet)
	vectors    string // the embedding connection in use (signature; "" = none)
}

type modelStore interface {
	AdoptCanonicalLegacySpace(*provider.Embedder, bool) (bool, error)
	EmbeddingSpace(string) (string, int, error)
	VectorsWaiting(string) (int, error)
	MemoryBudgets() (int, int, error)
	MemoryPlacement() (string, string, error)
	MemoryTransport() (string, error)
	VaultKey(*secret.Box, string, string) (string, error)
	SetModelSettingsWithVault(*secret.Box, store.ModelSettings, []store.VaultCredential) error
	ModelCatalog(*secret.Box) ([]store.ModelPreset, []store.VaultPresence, error)
	ModelPreset(*secret.Box, string) (store.ModelPreset, error)
	SetModelPreset(*secret.Box, store.ModelPreset) error
	DeleteModelPreset(string) error
	DecisionSettings(*secret.Box) (store.DecisionSettings, error)
	DecisionOptions(string, string) (provider.Options, string, error)
	SetDecisionConnection(*secret.Box, store.DecisionSettings, provider.Options, string) error
	PreprocessSettings(*secret.Box) (store.PreprocessSettings, error)
	SetPreprocessSettings(*secret.Box, store.PreprocessSettings) error
	NarrativeSettings(*secret.Box) (store.NarrativeSettings, error)
	SetNarrativeSettings(*secret.Box, store.NarrativeSettings) error
	PublisherPrompt() (string, error)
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

// criticNow is the critic's configuration in effect; false when there is none.
func (m *models) criticNow() (provider.Config, bool) {
	m.mu.RLock()
	saved := m.saved
	m.mu.RUnlock()
	cfg, _ := m.critic(saved)
	return cfg, cfg.Provider != ""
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
	cfg, source := m.critic(s)
	var chat provider.Chatter
	// how many chats the worker may generate at once (0 = no bound: no critic,
	// or the host relay, which has no lanes of its own): as many as the
	// critic's gate lets call, so no call spends its own timeout waiting for a
	// slot. The gate is only resized, never exchanged for another: the calls
	// under way on the last settings count against the new limit.
	chatLimit := criticLanes(s, cfg)
	if chatLimit > 0 {
		m.criticGate().SetLimit(chatLimit)
	}
	problem := ""
	if cfg.Provider != "" {
		c, err := provider.New(cfg)
		if err != nil {
			problem = err.Error()
			log.Printf("critic: %s (%s)", problem, cfg.Provider)
		} else {
			chat = c
			if chatLimit > 0 {
				chat = provider.WrapChat(chat, m.criticGate(), provider.PriorityBackground)
			}
		}
	}
	ec, _ := m.embedding(s)
	v, err := provider.NewEmbedder(ec) // nil (no vectors) while it lacks something, e.g. a key
	if err != nil {
		v = nil
	}
	embedLimit := embedLanes(s, ec)
	m.embeddingGate().SetLimit(embedLimit)
	if m.worker != nil {
		m.worker.LimitAutomaticRunners(s.CriticConcurrency == 0 || chatLimit == 0, s.EmbedConcurrency == 0)
		m.worker.SetMaxIndexRunners(embedLimit)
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
			"preset_id": s.CriticPresetID, "has_key": cfg.Key != "", "gemini_cache_write_opt_out": cfg.GeminiCacheWriteOptOut,
			"num_ctx": cfg.NumCtx, "json_format_hint": cfg.JSONFormatHint,
			"provider": cfg.Provider, "model": cfg.Model, "url": cfg.URL, "reasoning": cfg.Reasoning, "retries": retries, "known_chars": s.KnownChars,
			"key_set": cfg.Key != "", "key_last4": last4(cfg.Key), "source": source, "problem": problem,
			"concurrency": s.CriticConcurrency, "effective_concurrency": criticLanes(s, cfg),
		},
		"embedding": map[string]any{
			"provider": ec.Provider, "model": ec.Model, "url": ec.URL, "key_set": ec.Key != "", "key_last4": last4(ec.Key), "key_source": esource,
			"ready": emb != nil, "vector_model": vectorModel, "suggestions": embedSuggestions,
			"space_key": spaceKey, "space_namespace": spaceNamespace, "dimension": dimension, "deployment_id": ec.DeploymentID, "reindex_state": reindexState, "vectors_waiting": waiting,
			"vectors_waiting_unknown": reindexState == "unknown",
			"concurrency":             s.EmbedConcurrency, "effective_concurrency": embedLanes(s, ec),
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
// one is sent; "provider": "" turns generation off. Either may carry
// "concurrency", its requests in flight (0 = automatic); left out or null, the
// saved one stays.
func (m *models) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
		case http.MethodPost:
			var req struct {
				RequestConcurrency *string `json:"request_concurrency"`
				Critic             *struct {
					provider.Options
					Provider    string   `json:"provider"`
					Model       string   `json:"model"`
					URL         string   `json:"url"`
					Reasoning   string   `json:"reasoning"`
					Retries     *int     `json:"retries"`
					KnownChars  *int     `json:"known_chars"`
					Key         string   `json:"key"`
					ClearKey    bool     `json:"clear_key"`
					Concurrency optLanes `json:"concurrency"`
				} `json:"critic"`
				Embedding *struct {
					Provider     string   `json:"provider"`
					Model        string   `json:"model"`
					URL          string   `json:"url"`
					Key          string   `json:"key"`
					ClearKey     bool     `json:"clear_key"`
					DeploymentID *string  `json:"deployment_id"`
					Concurrency  optLanes `json:"concurrency"`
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
			if req.Critic != nil && !req.Critic.Concurrency.ok() || req.Embedding != nil && !req.Embedding.Concurrency.ok() {
				modelsError(w, http.StatusBadRequest, "bad_concurrency_lanes")
				return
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
				if c.Concurrency.set {
					s.CriticConcurrency = c.Concurrency.val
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
				if e.Concurrency.set {
					s.EmbedConcurrency = e.Concurrency.val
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
				if errors.Is(err, store.ErrBadConcurrencyLanes) {
					modelsError(w, http.StatusBadRequest, "bad_concurrency_lanes")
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

// criticGate bounds the calls to the critic's connection, the worker's and
// the interactive ones together; apply sets its limit. The host relay does not
// use it.
func (m *models) criticGate() *provider.LLMGate {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.criticLane == nil {
		m.criticLane = provider.NewBoundedLLMGate(provider.DefaultCloudChatConcurrency)
	}
	return m.criticLane
}

// optLanes is a lane count as sent: left out or null (not set), an integer,
// or something else (bad). Decoding never fails, so the handlers can name
// what is wrong with it.
type optLanes struct {
	set bool
	val int
	bad bool
}

func (l *optLanes) UnmarshalJSON(data []byte) error {
	*l = optLanes{}
	if string(data) == "null" {
		return nil
	}
	l.set = true
	if err := json.Unmarshal(data, &l.val); err != nil {
		l.val, l.bad = 0, true
	}
	return nil
}

// ok reports whether what was sent is a count the user may set (nothing sent
// is).
func (l optLanes) ok() bool {
	if !l.set {
		return true
	}
	_, inRange := provider.NormalizeLanes(l.val)
	return !l.bad && inRange
}

// criticLanes is how many requests the critic may have in flight (0: no
// critic, or the host relay, which has no lanes of its own).
func criticLanes(s store.ModelSettings, cfg provider.Config) int {
	if cfg.Provider == "" || cfg.Provider == provider.HostProviderID {
		return 0
	}
	return provider.ResolveLanes(s.CriticConcurrency, s.RequestConcurrency, chatEndpointFor(cfg), cfg.Model, provider.DefaultCloudChatConcurrency)
}

// embedLanes is how many requests the embedding connection may have in
// flight, queries and indexing together.
func embedLanes(s store.ModelSettings, ec provider.EmbedConfig) int {
	return provider.ResolveLanes(s.EmbedConcurrency, s.RequestConcurrency, embedEndpointFor(ec), ec.Model, provider.DefaultCloudEmbedConcurrency)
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

// chatEndpointFor and embedEndpointFor are the address typed, else the
// provider's default one.
func chatEndpointFor(cfg provider.Config) string {
	endpoint := strings.TrimSpace(cfg.URL)
	if endpoint == "" {
		if p, ok := provider.Find(cfg.Provider); ok {
			endpoint = p.DefaultURL
		}
	}
	return endpoint
}

func embedEndpointFor(ec provider.EmbedConfig) string {
	endpoint := strings.TrimSpace(ec.URL)
	if endpoint == "" {
		if p, ok := provider.FindEmbed(ec.Provider); ok {
			endpoint = p.DefaultURL
		}
	}
	return endpoint
}

func serializeChat(mode string, cfg provider.Config) bool {
	return provider.ShouldSerialize(mode, chatEndpointFor(cfg), cfg.Model)
}

// gatedCritic is the critic in effect when its calls go through criticGate
// (false: no critic, or the host relay).
func (m *models) gatedCritic(s store.ModelSettings) (provider.Config, bool) {
	cfg, _ := m.critic(s)
	return cfg, cfg.Provider != "" && cfg.Provider != provider.HostProviderID
}

// sameChatModel reports whether two connections reach the same model at the
// same address, however it is typed and whichever provider entry it is under.
func sameChatModel(a, b provider.Config) bool {
	if a.Provider == "" || b.Provider == "" || a.Provider == provider.HostProviderID || b.Provider == provider.HostProviderID {
		return false
	}
	ea, eb := provider.ResolvedChatEndpoint(a), provider.ResolvedChatEndpoint(b)
	return ea != "" && ea == eb && strings.TrimSpace(a.Model) == strings.TrimSpace(b.Model)
}

// interactiveChat puts a role's calls before the worker's waiting ones: on the
// critic's gate when it calls the critic's own model, or when both are
// serialized (one local machine answers both), else on the serialized gate, or
// on none.
func (m *models) interactiveChat(base provider.Chatter, cfg provider.Config) provider.Chatter {
	m.mu.RLock()
	saved := m.saved
	m.mu.RUnlock()
	return m.interactiveChatWith(saved, base, cfg)
}

// interactiveChatWith is interactiveChat by the settings cfg was read from, so
// a critic saved meanwhile does not take its calls off the critic's gate.
func (m *models) interactiveChatWith(saved store.ModelSettings, base provider.Chatter, cfg provider.Config) provider.Chatter {
	serial := serializeChat(saved.RequestConcurrency, cfg)
	if critic, ok := m.gatedCritic(saved); ok && (sameChatModel(cfg, critic) || serial && serializeChat(saved.RequestConcurrency, critic)) {
		return provider.WrapChat(base, m.criticGate(), provider.PriorityInteractive)
	}
	if serial {
		return provider.WrapChat(base, m.llmGate(), provider.PriorityInteractive)
	}
	return base
}

// interactiveDecision does the same for a decision model, which is never the
// critic's own: only serialized ones wait.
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
	saved := m.saved
	m.mu.RUnlock()
	if provider.ShouldSerialize(saved.RequestConcurrency, endpoint, model) {
		if critic, ok := m.gatedCritic(saved); ok && serializeChat(saved.RequestConcurrency, critic) {
			return provider.WrapDecision(base, m.criticGate(), provider.PriorityInteractive)
		}
		return provider.WrapDecision(base, m.llmGate(), provider.PriorityInteractive)
	}
	return base
}
