package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/packageupdate"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

type v2RoleModel struct {
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Reasoning string `json:"reasoning"`
	HasKey    bool   `json:"has_key"`
	KeySet    bool   `json:"key_set"`
	KeyLast4  string `json:"key_last4"`
	URL       string `json:"url"`
}

// v2ModelCapabilities describes a chat connection; endpoint is its custom
// address ("" = the provider's own).
func v2ModelCapabilities(id, model, reasoning, endpoint string) map[string]any {
	return map[string]any{"reasoning_choices": provider.ReasoningChoices(id, model), "reasoning_value": provider.NormalizeReasoning(model, reasoning),
		"preset_targets": presetTargets(store.ModelPreset{Provider: id}), "tier_support": provider.ServiceTierSupport(id), "claude_cache_supported": id == "claude",
		"provider_capability": provider.Describe(id, model, endpoint)}
}

// v2RoleCapabilities is v2ModelCapabilities for a role: the embedding and
// decision roles call other APIs than chat. Only the critic's requests have a
// reusable prefix, so the Claude cache choice does nothing for another role.
func v2RoleCapabilities(role string, m v2RoleModel) map[string]any {
	out := v2ModelCapabilities(m.Provider, m.Model, m.Reasoning, m.URL)
	if role != "critic" {
		out["claude_cache_supported"] = false
	}
	switch role {
	case "embedding":
		out["provider_capability"] = provider.DescribeEmbedding(m.Provider, m.Model, m.URL)
	case "decision":
		out["provider_capability"] = provider.DescribeDecision(m.Provider, m.URL)
	}
	return out
}

func v2Settings(routes map[string]http.HandlerFunc, st *status) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{}
		for key, path := range map[string]string{
			"models": "/settings/models", "presets": "/models/presets",
			"decision": "/settings/decision", "preprocess": "/settings/preprocess",
			"narrative": "/settings/narrative", "memory": "/settings/memory",
			"critic_prompt": "/settings/prompt", "publisher_prompt": "/settings/publisher-prompt",
			"hud": "/settings/hud",
		} {
			value, failure := v2Read(r, path, routes[path])
			if failure != nil {
				v2ForwardError(w, failure)
				return
			}
			out[key] = value
		}
		var models struct{ Critic, Embedding v2RoleModel }
		var decision v2RoleModel
		var preprocess, narrative struct {
			AIOwn bool        `json:"ai_own"`
			AI    v2RoleModel `json:"ai"`
		}
		_ = json.Unmarshal(out["models"].(json.RawMessage), &models)
		_ = json.Unmarshal(out["decision"].(json.RawMessage), &decision)
		_ = json.Unmarshal(out["preprocess"].(json.RawMessage), &preprocess)
		_ = json.Unmarshal(out["narrative"].(json.RawMessage), &narrative)
		roles := []map[string]any{}
		relay := map[string]bool{}
		for _, role := range []struct {
			id    string
			model v2RoleModel
			own   bool
		}{
			{"critic", models.Critic, true}, {"embedding", models.Embedding, true}, {"decision", decision, true},
			{"preprocess", preprocess.AI, preprocess.AIOwn}, {"narrative", narrative.AI, narrative.AIOwn},
		} {
			m := role.model
			active := relayRoleActive(m.Provider, role.own)
			if role.id != "embedding" {
				relay[role.id] = active
			}
			roles = append(roles, map[string]any{"id": role.id, "provider": m.Provider, "model": m.Model, "own_connection": role.own, "has_key": m.HasKey || m.KeySet, "key_last4": m.KeyLast4,
				"relay_active": active, "capabilities": v2RoleCapabilities(role.id, m)})
		}
		out["role_list"] = roles
		out["relay"] = map[string]any{"roles": relay}
		targets := map[string][]string{}
		for _, p := range provider.Providers {
			targets[p.ID] = presetTargets(store.ModelPreset{Provider: p.ID})
		}
		for _, p := range provider.DecisionProviders {
			targets[p.ID] = presetTargets(store.ModelPreset{Provider: p.ID})
		}
		for _, p := range provider.EmbedProviders {
			if _, ok := targets[p.ID]; !ok {
				targets[p.ID] = presetTargets(store.ModelPreset{Provider: p.ID})
			}
		}
		out["policy"] = map[string]any{
			"roles":           []string{"critic", "embedding", "preprocess", "decision", "narrative"},
			"gemma_reasoning": map[string]any{"choices": provider.ReasoningChoices("gemini", "gemma4"), "capabilities_path": "/v2/settings/capabilities"},
			"preset_targets":  targets, "tier_support": tierSupport(),
			"preset_kinds":              []string{store.PresetKindChat, store.PresetKindDecision, store.PresetKindEmbedding},
			"claude_cache_modes":        []string{"", "off", "ephemeral_5m", "ephemeral_1h"},
			"transport_modes":           store.MemoryTransportModes,
			"ttl_guard_default_seconds": 0,
			"ttl_guard":                 map[string]any{"min_seconds": 0, "default_window_when_enabled_seconds": 300, "default_enabled": false},
			"concurrency_modes":         []string{provider.ConcurrencyAuto, provider.ConcurrencySerial, provider.ConcurrencyParallel},
			"max_concurrency_lanes":     provider.MaxRequestLanes,
			"default_cloud_concurrency": provider.DefaultCloudEmbedConcurrency,
			"relay_roles":               []string{"critic", "preprocess", "decision", "narrative"},
			"input_rewrite_position":    "input_rewrite.span.message_index",
			"name_memory_categories":    []string{"fact", "view"},
			"saved_key_status_fields":   []string{"has_key", "key_last4"},
			"non_hoist_user_delivery":   true, // the memory settings have this choice
			// 2.2: choices an older backend's settings do not have
			"shift_terminal_cache_point": true,
			"cache_cost":                 true,
			"num_ctx_providers":          []string{"ollama"},
			"json_format_hint_providers": provider.JSONFormatHintProviders,
		}
		var ceilings struct {
			MemoryChars   int `json:"memory_chars"`
			SecretChars   int `json:"secret_chars"`
			BodyChars     int `json:"body_chars"`
			TendencyChars int `json:"tendency_chars"`
		}
		if err := json.Unmarshal(out["memory"].(json.RawMessage), &ceilings); err != nil {
			storeFailed(w, 500, err)
			return
		}
		out["budgets"] = map[string]any{"general_default": store.DefaultMemoryChars, "secret_default": store.DefaultSecretChars, "body": ceilings.BodyChars, "tendency": ceilings.TendencyChars, "body_default": store.DefaultBodyChars, "tendency_default": store.DefaultTendencyChars, "preprocessing": preprocessingLimits()}
		guide, err := st.db.NarrativeSettings(st.mods.box)
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		last := st.lastBudgetDelivery(r.URL.Query().Get("chat_id"))
		budget, err := st.featureBudgetSummary(ceilings.MemoryChars, ceilings.SecretChars, ceilings.BodyChars, ceilings.TendencyChars, guide, last)
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		out["budget_summary"] = budget
		v2JSON(w, out)
	}
}

func budgetDelivery(raw json.RawMessage) *injection {
	var last struct {
		injection
		None bool `json:"none"`
	}
	if json.Unmarshal(raw, &last) != nil || last.None {
		return nil
	}
	return &last.injection
}

func v2Delivery(st *status) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		chat := r.URL.Query().Get("chat_id")
		var role *store.SpoilerRole
		if chat != "" {
			var err error
			role, err = spoilerMask(st.db, r, "chat:"+chat)
			if err != nil {
				storeFailed(w, 500, err)
				return
			}
		}
		latest, failure := v2Read(r, "/injection", st.injectionHandler(role))
		if failure != nil {
			v2ForwardError(w, failure)
			return
		}
		chars, secret, err := st.db.MemoryBudgets()
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		guide, err := st.db.NarrativeSettings(st.mods.box)
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		bodyChars, tendencyChars, err := st.db.BodyBudgets()
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		var latestID struct {
			ID        int64                  `json:"delivery_id"`
			None      bool                   `json:"none"`
			CharsMax  int                    `json:"chars_max"`
			SecretMax int                    `json:"secret_max"`
			Narrative *store.NarrativeRecord `json:"narrative"`
		}
		_ = json.Unmarshal(latest, &latestID)
		var monitor map[string]any
		if role == nil {
			monitor = st.requests.cacheView(chat, latestID.ID)
		}
		configured := map[string]int{"general": chars, "secret": secret, "body": bodyChars, "tendency": tendencyChars}
		budget, err := st.featureBudgetSummary(chars, secret, bodyChars, tendencyChars, guide, budgetDelivery(latest))
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		guideChars := guide.Chars
		if !latestID.None {
			chars, secret = latestID.CharsMax, latestID.SecretMax
			if latestID.Narrative != nil {
				guideChars = latestID.Narrative.CharsMax
			}
		}
		v2JSON(w, map[string]any{"delivery": latest, "ceilings": map[string]int{
			"general": chars, "secret": secret, "body": bodyChars, "tendency": tendencyChars},
			"configured_ceilings": configured,
			"feature_ceilings":    map[string]any{"narrative": guideChars, "preprocessing": preprocessingLimits()},
			"cache_monitor":       monitor,
			"budget_summary":      budget,
		})
	}
}

func preprocessingLimits() map[string]int {
	return map[string]int{"wide_general_candidate_chars": prepWide, "wide_secret_candidate_chars": prepWide, "decision_context_turns": decisionTurns, "decision_concurrency": prepParallel, "deadline_seconds": int(prepTimeout / time.Second)}
}

func (h *requestHistory) cacheView(chat string, deliveryID int64) map[string]any {
	out := map[string]any{"enabled": false, "usage": nil, "usage_status": "off", "delivery_id": nil, "system_hoist_risk": nil}
	h.mu.Lock()
	entry := h.chats[chat]
	var id int64
	var g *cacheGuard
	if entry != nil {
		id, g = entry.monitorID, entry.monitor
	}
	h.mu.Unlock()
	if g == nil || id != deliveryID || deliveryID == 0 {
		if deliveryID != 0 {
			out["enabled"] = nil
			out["usage_status"] = "unavailable"
		}
		return out
	}
	out["enabled"] = g.UsageStatus != ""
	out["usage_status"] = g.UsageStatus
	if g.UsageStatus == "" {
		out["usage_status"] = "off"
	}
	out["usage"] = g.MeasuredUsage
	out["delivery_id"] = id
	out["system_hoist_risk"] = slices.Contains(g.Reasons, "pocketrisu_system_hoisted")
	out["guard"] = g
	if g.CacheCost != nil {
		out["cache_cost"] = g.CacheCost
	}
	return out
}

func v2Runtime(h *hud, st *status) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		chat := r.URL.Query().Get("chat_id")
		models := st.mods.view()
		hv, err := h.viewWithCritic(chat, models["critic"].(map[string]any))
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		sv := st.viewWithModels(chat, models)
		var timing any
		if in, ok := sv["injection"].(*injection); ok && in != nil {
			timing = deliveryTiming(in)
		}
		out := map[string]any{"status": sv, "hud": hv, "memory": runtimeMemory(st.db.RuntimeDatabasePID()), "delivery_timing": timing}
		// a count to look at: without it the rest of the view still answers
		if use, err := st.db.CriticCacheUse("chat:" + chat); err != nil {
			log.Printf("runtime: critic cache use: %s", diagnostics.ErrorSummary(err.Error()))
		} else {
			out["critic_cache_read_tokens"], out["critic_cache_write_tokens"], out["critic_prompt_tokens"] = use.Read, use.Write, use.Prompt
			if use.ReadMissing {
				out["critic_cache_read_missing"] = true
			}
			if use.Jobs > 0 && st.mods != nil {
				if cfg, ok := st.mods.criticNow(); ok {
					out["critic_cache"] = criticCacheView(cfg, use, time.Now())
				}
			}
		}
		v2JSON(w, out)
	}
}

func registerV2System(server *observe.Server, packageRoot string, db *store.DB) {
	read := func(r *http.Request, paths map[string]string) map[string]any {
		out := map[string]any{}
		for key, path := range paths {
			value, failure := v2Read(r, path, server.Handler().ServeHTTP)
			if failure != nil {
				var result any
				if json.Unmarshal(failure.Body.Bytes(), &result) == nil {
					out[key] = result
				} else {
					out[key] = map[string]any{"status": "error", "code": "request_failed", "detail": http.StatusText(failure.Code)}
				}
			} else {
				out[key] = value
			}
		}
		return out
	}
	server.Routes["/v2/system"] = v2Route("GET", "/v2/system", func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		var ready bool
		var ms *int64
		if server.DatabaseReady != nil {
			ready = server.DatabaseReady() == nil
			elapsed := time.Since(start).Milliseconds()
			ms = &elapsed
		}
		out := read(r, map[string]string{"version": "/version", "readiness": "/ready", "token": "/settings/token", "diagnostics": "/diagnostics"})
		out["db_latency_ms"] = ms
		out["db_ready"] = ready
		if db != nil {
			if version, err := db.RuntimeDatabaseVersion(); err == nil {
				out["database_version"] = version
				out["database_compatible"] = store.CheckMariaDBVersion(version) == nil
			}
		}
		out["host_latency_ms"] = nil
		out["go_elapsed_ms"] = time.Since(start).Milliseconds()
		v2JSON(w, out)
	})
	server.Routes["/v2/recovery"] = v2Route("GET", "/v2/recovery", func(w http.ResponseWriter, r *http.Request) {
		out := read(r, map[string]string{"update": "/update/status", "version": "/version", "readiness": "/ready"})
		out["running_version"] = observe.MachineVersion
		out["asset_check_path"] = "/v2/recovery/check"
		out["asset_check"] = nil
		out["missing_asset_reason"] = nil
		if r.URL.Query().Get("check") == "true" {
			checked, failure := v2Read(r, "/update/check", server.Handler().ServeHTTP)
			if failure != nil {
				v2ForwardError(w, failure)
				return
			}
			out["asset_check"] = checked
			var asset struct {
				Selected json.RawMessage `json:"selected_asset"`
				Reason   string          `json:"compatibility_reason"`
			}
			if json.Unmarshal(checked, &asset) == nil && len(asset.Selected) == 0 {
				out["missing_asset_reason"] = asset.Reason
			}
		}
		out["database_version"] = nil
		out["database_compatible"] = nil
		if db != nil {
			if version, err := db.RuntimeDatabaseVersion(); err == nil {
				out["database_version"] = version
				out["database_compatible"] = store.CheckMariaDBVersion(version) == nil
			}
		}
		out["installed_version"] = nil
		out["installed_version_reason"] = "manifest_unavailable"
		if root, err := packageupdate.ActiveVersionRoot(packageRoot); err == nil {
			raw, err := os.ReadFile(filepath.Join(root, packageupdate.ManifestName))
			var manifest struct {
				Version string `json:"package_version"`
			}
			if err == nil && json.Unmarshal(raw, &manifest) == nil && manifest.Version != "" {
				out["installed_version"] = manifest.Version
				out["installed_version_reason"] = ""
			}
		}
		state, err := packageupdate.Status(packageRoot)
		out["rollback_eligible"] = nil
		if err == nil {
			out["journal_status"] = state.Status
			out["rollback_eligible"] = slices.Contains([]string{"applying", "prepared", "db_backup_ready", "migrating", "db_migrated", "switching", "rolling_back", "db_restored", "pointer_restored", "applied_pending_health"}, state.Status)
		}
		v2JSON(w, out)
	})
	for _, a := range []struct{ method, path, legacy string }{
		{"GET", "/v2/recovery/check", "GET /update/check"},
		{"POST", "/v2/recovery/apply", "POST /update/apply"},
		{"POST", "/v2/recovery/cleanup", "POST /update/cleanup"},
	} {
		_, path, _ := strings.Cut(a.legacy, " ")
		server.Routes[a.path] = v2Route(a.method, path, server.Routes[a.legacy])
	}
}
