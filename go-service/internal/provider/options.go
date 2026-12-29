package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Options are optional critic request overrides. Nil numbers keep the old
// transport defaults; temperature zero is an explicit sampling value.
type Options struct {
	TimeoutMS            *int64   `json:"timeout_ms"`
	Temperature          *float64 `json:"temperature"`
	MaxTokens            *int     `json:"max_tokens"`
	ExtraHeadersJSON     string   `json:"extra_headers_json"`
	ExtraBodyJSON        string   `json:"extra_body_json"`
	ServiceTier          string   `json:"service_tier"`
	FlexFallbackStandard *bool    `json:"flex_fallback_standard"`
	AllowPlugins         bool     `json:"allow_plugins"`
	ClaudePromptCache    string   `json:"claude_prompt_cache"`
	// GeminiCacheWriteOptOut (2.2) asks Gemini not to write a cache, on
	// every request of the connection. Off by default.
	GeminiCacheWriteOptOut bool `json:"gemini_cache_write_opt_out"`
	// NumCtx (2.2) is Ollama's context size; 0 leaves the server's own.
	NumCtx int `json:"num_ctx"`
	// JSONFormatHint (2.2) asks a local server for JSON only. Off by default;
	// a server that refuses the field is asked again without it.
	JSONFormatHint bool `json:"json_format_hint"`
}

// JSONFormatHintProviders are the providers JSONFormatHint is offered for.
var JSONFormatHintProviders = []string{"ollama", "custom"}

// addLocalHints adds the context size and the JSON hint a local model was
// given, never over a field the user's extra body set. It returns the body key
// of the hint it added ("" for none), so a refused hint can be taken out.
func addLocalHints(c Config, transport string, body map[string]any) string {
	if transport == "ollama" && c.NumCtx > 0 {
		if _, set := body["options"]; !set {
			body["options"] = map[string]any{}
		}
		if options, ok := body["options"].(map[string]any); ok {
			if _, set := options["num_ctx"]; !set {
				options["num_ctx"] = c.NumCtx
			}
		}
	}
	if !c.JSONFormatHint || c.Provider == "ollama" && (ollamaThinking(c.Reasoning) || c.URL != "" && !IsLocalEndpoint(c.URL, "")) {
		return ""
	}
	key, value := "", any(nil)
	switch {
	case transport == "ollama":
		if ollamaThinking(body["think"]) {
			return ""
		}
		key, value = "format", "json"
	case transport == "chat" && (c.Provider == "ollama" ||
		(c.Provider == "custom" || c.Provider == "openai-compat") && IsLocalEndpoint(c.URL, "")):
		key, value = "response_format", map[string]any{"type": "json_object"}
	default:
		return ""
	}
	if _, set := body[key]; set {
		return ""
	}
	body[key] = value
	return key
}

func ollamaThinking(think any) bool {
	switch think {
	case nil, false, "", "off", "none":
		return false
	default:
		return true
	}
}

var jsonHintNamed = regexp.MustCompile(`(?i)\b(?:response_format|json_object|json mode)\b|\b(?:unknown|unrecognized|unsupported|unexpected)\s+(?:field|parameter|argument)\s*[:=]?\s*["'\x60]format["'\x60]|\b(?:invalid|unsupported)\s+["'\x60]?format["'\x60]?\b[^\n]{0,100}\bjson\b`)

// refusesJSONHint reports a 400 that names the hint's field.
func refusesJSONHint(status int, raw []byte, hint string) bool {
	if status != http.StatusBadRequest {
		return false
	}
	message := string(raw)
	var envelope struct{ Error json.RawMessage }
	if json.Unmarshal(raw, &envelope) == nil && len(envelope.Error) != 0 {
		if json.Unmarshal(envelope.Error, &message) != nil {
			var detail struct{ Message, Param string }
			if json.Unmarshal(envelope.Error, &detail) == nil {
				if detail.Param != "" {
					return detail.Param == hint
				}
				message = detail.Message
			}
		}
	}
	return jsonHintNamed.MatchString(message) || hint == "format" && strings.EqualFold(strings.TrimSpace(message), "invalid format")
}

func objectJSON(raw, code string) (map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var obj map[string]any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if !json.Valid([]byte(raw)) || decoder.Decode(&obj) != nil || obj == nil {
		return nil, errors.New(code)
	}
	return obj, nil
}

// Check validates the two JSON object editors before anything is saved.
func (o Options) Check() error {
	if _, err := objectJSON(o.ExtraHeadersJSON, "bad_extra_headers_json"); err != nil {
		return err
	}
	_, err := objectJSON(o.ExtraBodyJSON, "bad_extra_body_json")
	return err
}

func (o Options) CallTimeout() time.Duration {
	if o.TimeoutMS != nil && *o.TimeoutMS > 0 {
		return time.Duration(*o.TimeoutMS) * time.Millisecond
	}
	return 0
}

// ServiceTierSupport identifies the wire format used by a provider.
func ServiceTierSupport(id string) string {
	switch id {
	case "openai", "custom", "openai-compat", "neuralwatt", "llmgateway", "vercel", "nanogpt":
		return "openai"
	case "gemini", "vertex":
		return id
	default:
		return ""
	}
}

func SupportsServiceTier(id string) bool { return ServiceTierSupport(id) != "" }

type timedChat struct {
	Chatter
	Options
}

func (c timedChat) Chat(ctx context.Context, prompt string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, c.CallTimeout())
	defer cancel()
	return c.Chatter.Chat(ctx, prompt)
}

// blockedExtraHeader: a header the request sets itself, never a user's extra one.
func blockedExtraHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "authorization", "content-type", "accept", "x-goog-api-key", "x-api-key", "anthropic-version", "host", "content-length":
		return true
	}
	return false
}

// sentExtraHeader is the value a user's extra header is sent with, and whether
// it is sent at all. What is sent (applyOptions) and what is masked
// (extraHeaderSecrets) are both decided here.
func sentExtraHeader(name string, v any) (string, bool) {
	if blockedExtraHeader(name) {
		return "", false
	}
	switch v.(type) {
	case string, json.Number, float64, bool:
		s := fmt.Sprint(v)
		return s, strings.TrimSpace(s) != ""
	}
	return "", false
}

// mergeBody follows AC1's recursive extra body merge and protected root keys.
func mergeBody(dst, src map[string]any, root bool) {
	for k, v := range src {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if root {
			switch strings.ToLower(k) {
			case "input":
				if _, owned := dst["input"]; owned {
					continue
				}
			case "model", "messages", "contents", "system", "systeminstruction", "api_key", "apikey", "provider", "endpoint", "stream":
				continue
			}
		}
		a, aok := dst[k].(map[string]any)
		b, bok := v.(map[string]any)
		if aok && bok {
			mergeBody(a, b, false)
		} else {
			dst[k] = v
		}
	}
}

// requestJSON applies overrides at the transport boundary, including Ollama.
// Typed sampling is applied before extra body, as in AC1.
func requestJSON(ctx context.Context, c Config, transport, endpoint string, headers map[string]string, body map[string]any, keys ...string) (int, []byte, error) {
	if err := applyOptions(c, transport, headers, body); err != nil {
		return 0, nil, err
	}
	geminiCacheOptOut(c, transport, body)
	hint := addLocalHints(c, transport, body)
	keys = append(keys, extraHeaderSecrets(c.ExtraHeadersJSON)...)
	status, raw, err := sendJSON(ctx, c, endpoint, headers, body, keys...)
	if err != nil && hint != "" && refusesJSONHint(status, raw, hint) {
		delete(body, hint)
		return sendJSON(ctx, c, endpoint, headers, body, keys...)
	}
	return status, raw, err
}

// sendJSON posts a finished body, with the Flex tier's one standard retry.
func sendJSON(ctx context.Context, c Config, endpoint string, headers map[string]string, body map[string]any, keys ...string) (int, []byte, error) {
	configured := *httpClient
	if c.CallTimeout() > 0 {
		configured.Timeout = c.CallTimeout()
	}
	if c.NoRedirect {
		configured.CheckRedirect = noRedirect
	} else {
		configured.CheckRedirect = nil
	}
	client := &configured
	flexSelected := body["service_tier"] == "flex" || body["serviceTier"] == "flex" || headers[vertexSharedRequestType] == "flex"
	if !flexSelected || c.FlexFallbackStandard != nil && !*c.FlexFallbackStandard {
		return doJSONClient(ctx, client, endpoint, headers, body, keys...)
	}

	// Both attempts share the caller's deadline and the configured call cap.
	// Reserve part of that budget for standard when Flex itself times out.
	deadline := time.Now().Add(client.Timeout)
	if parent, ok := ctx.Deadline(); ok && parent.Before(deadline) {
		deadline = parent
	}
	within, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	reserve := min(time.Until(deadline)/4, 15*time.Second)
	flex, stop := context.WithDeadline(within, deadline.Add(-reserve))
	status, raw, err := doJSONClient(flex, client, endpoint, headers, body, keys...)
	timedOut := errors.Is(flex.Err(), context.DeadlineExceeded)
	stop()
	if err == nil || within.Err() != nil || !flexFailure(status, raw, timedOut) {
		return status, raw, err
	}
	clearTier(headers, body)
	status, raw, err = doJSONClient(within, client, endpoint, headers, body, keys...)
	if err != nil {
		err = standardFallbackError{err}
	}
	return status, raw, err
}

type standardFallbackError struct{ error }

func (e standardFallbackError) Unwrap() error { return e.error }

func flexFailure(status int, raw []byte, timedOut bool) bool {
	message := string(raw)
	acronymBoundary := regexp.MustCompile(`(\p{Lu})(\p{Lu}\p{Ll})`)
	camelBoundary := regexp.MustCompile(`([\p{Ll}\p{Nd}])(\p{Lu})`)
	separators := strings.NewReplacer("_", " ", "-", " ", ".", " ", ":", " ", "/", " ")
	normalize := func(value string) string {
		value = acronymBoundary.ReplaceAllString(value, "$1 $2")
		value = camelBoundary.ReplaceAllString(value, "$1 $2")
		return strings.ToLower(separators.Replace(value))
	}
	var codes string
	var envelope struct {
		Error map[string]any `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) == nil {
		for _, field := range []string{"code", "type", "status"} {
			if value, ok := envelope.Error[field].(string); ok {
				codes += " " + value
			}
		}
		if value, ok := envelope.Error["message"].(string); ok {
			message = value
		}
	}
	codes = normalize(codes)
	message = normalize(message)
	// Pad alphanumeric tokens so denial words and phrases match at word boundaries.
	words := func(value string) string {
		return " " + strings.Join(strings.FieldsFunc(value, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsNumber(r)
		}), " ") + " "
	}
	codeWords := words(codes)
	denialText := words(message) + codeWords
	for _, denied := range []string{
		"quota", "quotas", "billing", "budget", "budgets", "spend", "spends", "spending",
		"payment", "payments", "credit", "credits", "balance", "balances",
		"credential", "credentials", "unauthorized", "unauthenticated", "forbidden", "authentication",
		"access denied", "permission denied", "api key", "invalid key", "invalid grant", "account limit",
		"cost limit", "plan limit", "spend limit", "insufficient quota", "insufficient credit",
		"insufficient balance", "insufficient fund", "insufficient funds", "out of credits", "usage limit", "rate plan",
	} {
		if strings.Contains(denialText, " "+denied+" ") {
			return false
		}
	}
	for _, denied := range []string{"cost", "plan", "auth"} {
		if strings.Contains(codeWords, " "+denied+" ") {
			return false
		}
	}
	message += " " + codes
	switch status {
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return status == http.StatusServiceUnavailable ||
			strings.Contains(message, "capacity") || strings.Contains(message, "rate limit") ||
			strings.Contains(message, "too many requests") ||
			strings.Contains(message, "overloaded") ||
			strings.Contains(message, "flex") && (strings.Contains(message, "unavailable") ||
				strings.Contains(message, "not available") || strings.Contains(message, "try again"))
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return true
	case http.StatusBadRequest:
		return invalidServiceTier(raw)
	case 0, http.StatusOK:
		return timedOut
	default:
		return false
	}
}

func invalidServiceTier(raw []byte) bool {
	var response struct {
		Error struct {
			Param   string `json:"param"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	m := strings.ToLower(string(raw))
	if json.Unmarshal(raw, &response) == nil && response.Error.Message != "" {
		e := response.Error
		if e.Param != "" && !mentionsServiceTier(strings.ToLower(e.Param)) {
			return false
		}
		m = strings.ToLower(e.Message + " " + e.Code + " " + e.Param)
	}
	if !mentionsServiceTier(m) {
		return false
	}
	for _, rejection := range []string{"unsupported", "not support", "doesn't support", "invalid", "unavailable", "not available", "not allowed", "unknown", "not enabled", "unrecognized"} {
		if strings.Contains(m, rejection) {
			return true
		}
	}
	return false
}

func mentionsServiceTier(s string) bool {
	return strings.Contains(s, "service_tier") || strings.Contains(s, "servicetier") ||
		strings.Contains(s, "service tier") || strings.Contains(s, "flex tier") ||
		strings.Contains(s, "shared-request-type")
}

const vertexRequestType = "X-Vertex-Ai-Llm-Request-Type"
const vertexSharedRequestType = "X-Vertex-Ai-Llm-Shared-Request-Type"

func clearTier(headers map[string]string, body map[string]any) {
	for key := range body {
		if strings.EqualFold(key, "service_tier") || strings.EqualFold(key, "serviceTier") {
			delete(body, key)
		}
	}
	for key := range headers {
		if strings.EqualFold(key, vertexRequestType) || strings.EqualFold(key, vertexSharedRequestType) {
			delete(headers, key)
		}
	}
}

func applyOptions(c Config, transport string, headers map[string]string, body map[string]any) error {
	if transport == "gemini" || transport == "ollama" {
		name := "generationConfig"
		if transport == "ollama" {
			name = "options"
		}
		if c.Temperature != nil || c.MaxTokens != nil {
			cfg, _ := body[name].(map[string]any)
			if cfg == nil {
				cfg = map[string]any{}
				body[name] = cfg
			}
			if c.Temperature != nil {
				cfg["temperature"] = *c.Temperature
			}
			if c.MaxTokens != nil {
				k := "maxOutputTokens"
				if transport == "ollama" {
					k = "num_predict"
				}
				cfg[k] = *c.MaxTokens
			}
		}
	} else {
		if c.Temperature != nil {
			body["temperature"] = *c.Temperature
		}
		if c.MaxTokens != nil {
			key := "max_tokens"
			if transport == "responses" {
				key = "max_output_tokens"
			}
			if transport == "chat" && openAIReasoningModel(c.Model) && c.Reasoning != "" && c.Provider != "ollama" && c.Provider != "openrouter" && c.Provider != "vercel" && c.Provider != "llmgateway" && c.Provider != "neuralwatt" && c.Provider != "nanogpt" {
				key = "max_completion_tokens"
				delete(body, "max_tokens")
			}
			body[key] = *c.MaxTokens
		}
		// AC1 omits temperature with Claude thinking and GPT reasoning.
		if transport == "claude" && body["thinking"] != nil || (transport == "chat" || transport == "responses") && openAIReasoningModel(c.Model) && c.Reasoning != "" && c.Provider != "ollama" {
			delete(body, "temperature")
		}
	}
	extra, err := objectJSON(c.ExtraBodyJSON, "bad_extra_body_json")
	if err != nil {
		return err
	}
	mergeBody(body, extra, true)
	if transport == "claude" {
		thinking, _ := body["thinking"].(map[string]any)
		output := tokenCount(body["max_tokens"])
		budget := tokenCount(thinking["budget_tokens"])
		if budget > 0 && output > 0 && output <= budget {
			body["max_tokens"] = output + budget
		}
	}
	h, err := objectJSON(c.ExtraHeadersJSON, "bad_extra_headers_json")
	if err != nil {
		return err
	}
	for k, v := range h {
		s, sent := sentExtraHeader(k, v)
		if !sent {
			continue
		}
		k = strings.TrimSpace(k)
		for name := range headers {
			if strings.EqualFold(name, k) {
				delete(headers, name)
			}
		}
		headers[http.CanonicalHeaderKey(k)] = s
	}
	tier := c.ServiceTier
	switch ServiceTierSupport(c.Provider) {
	case "openai":
		// Preserve the existing OpenAI-compatible standard mapping and
		// the extra body field when no typed option was selected.
		extra, hasExtra := body["service_tier"]
		clearTier(headers, body)
		if tier == "standard" || tier == "auto" {
			tier = "default"
		}
		if tier != "" {
			body["service_tier"] = tier
		} else if hasExtra {
			body["service_tier"] = extra
		}
	case "gemini":
		clearTier(headers, body)
		if tier == "flex" || tier == "priority" {
			body["serviceTier"] = tier
		}
	case "vertex":
		clearTier(headers, body)
		if tier == "flex" || tier == "priority" {
			headers[vertexRequestType] = "shared"
			headers[vertexSharedRequestType] = tier
		}
	default:
		clearTier(headers, body)
	}
	if c.Provider == "claude" {
		// claudeChat uses block content only for the explicit prefix breakpoint.
		// Remove automatic caching even if extra body supplied it. A request
		// without a reusable prefix gets no breakpoint: a root cache_control
		// would pay the cache write of a prompt that is never sent again.
		if _, split := body["messages"].([]map[string]any); split && transport == "claude" {
			delete(body, "cache_control")
		}
	}
	return nil
}

// geminiCacheOptOut turns the cache write off when the user asked to, also for
// a request with a reusable prefix (WithCachePrefix): the choice is explicit.
// A cache_control of the user's own extra body stands.
func geminiCacheOptOut(c Config, transport string, body map[string]any) {
	if !c.GeminiCacheWriteOptOut || transport != "gemini" || c.Provider != "gemini" && c.Provider != "vertex" {
		return
	}
	if _, set := body["cache_control"]; !set {
		body["cache_control"] = map[string]any{"mode": "off"}
	}
}

func claudeCacheControl(mode string) map[string]any {
	switch mode {
	case "ephemeral_5m":
		return map[string]any{"type": "ephemeral"}
	case "ephemeral_1h":
		return map[string]any{"type": "ephemeral", "ttl": "1h"}
	default:
		return nil
	}
}

func tokenCount(value any) int64 {
	switch n := value.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	case json.Number:
		if v, err := n.Int64(); err == nil {
			return v
		}
		if v, err := n.Float64(); err == nil {
			return int64(v)
		}
	}
	return 0
}

// AC1 proxyOpenAIReasoningModel: these models take a completion-token ceiling
// with reasoning, rather than max_tokens on ordinary chat completions.
func openAIReasoningModel(model string) bool {
	return regexp.MustCompile(`(^|/)(?:gpt[-_]?5(?:$|[-_.:])|o[134](?:$|[-_:]))`).MatchString(strings.ToLower(strings.TrimSpace(model)))
}
