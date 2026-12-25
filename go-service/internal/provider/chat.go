package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Config is the critic's model connection (memory generation), as the
// settings screen sets it. The providers and their addresses follow AC1
// (source/go-service/internal/httpapi/proxy_provider.go, llm_settings_view.go).
type Config struct {
	Options
	Provider  string // an Info.ID
	Model     string
	URL       string // empty: the provider's default address
	Key       string // Vertex AI: the service account JSON
	Reasoning string // "" (default), Info.Reasoning, or "on"/"off" for Gemma 4
	// NoRedirect: a redirect is not followed, so the key and the text go
	// only to the address set (preprocessing); a 3xx is a failure. Off
	// for the critic, as before.
	NoRedirect bool
}

// Info describes a provider for the settings screen.
type Info struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	DefaultURL string   `json:"default_url"`
	NeedsURL   bool     `json:"needs_url"` // the address must be given (no default)
	NeedsKey   bool     `json:"needs_key"`
	Reasoning  []string `json:"reasoning"` // choices besides "" (default)
	// DefaultModel: the model suggested when the provider is picked
	// (embedding providers)
	DefaultModel string `json:"default_model,omitempty"`
}

var (
	effort      = []string{"low", "medium", "high"}
	claudeLevel = []string{"off", "low", "medium", "high", "max"}
	ollamaLevel = []string{"off", "low", "medium", "high"}
)

// Providers are AC1's thirteen, in its order, and NanoGPT (1.3).
var Providers = []Info{
	{ID: "openai", Label: "OpenAI", DefaultURL: "https://api.openai.com/v1", NeedsKey: true, Reasoning: effort},
	{ID: "claude", Label: "Claude", DefaultURL: "https://api.anthropic.com", NeedsKey: true, Reasoning: claudeLevel},
	{ID: "gemini", Label: "Gemini", DefaultURL: "https://generativelanguage.googleapis.com/v1beta", NeedsKey: true, Reasoning: effort},
	{ID: "llmgateway", Label: "LLM Gateway", DefaultURL: "https://api.llmgateway.io/v1", NeedsKey: true, Reasoning: effort},
	{ID: "vertex", Label: "Vertex AI", DefaultURL: "https://aiplatform.googleapis.com/v1/projects/PROJECT_ID/locations/global/publishers/google/models", NeedsKey: true, Reasoning: effort},
	{ID: "openrouter", Label: "OpenRouter", DefaultURL: "https://openrouter.ai/api/v1", NeedsKey: true, Reasoning: effort},
	{ID: "opencode", Label: "OpenCode", DefaultURL: "https://opencode.ai/zen/v1", NeedsKey: true, Reasoning: effort},
	{ID: "opencode-go", Label: "OpenCode Go", DefaultURL: "https://opencode.ai/zen/go/v1", NeedsKey: true, Reasoning: effort},
	{ID: "neuralwatt", Label: "Neuralwatt", DefaultURL: "https://api.neuralwatt.com/v1", NeedsKey: true, Reasoning: effort},
	{ID: "vercel", Label: "Vercel AI Gateway", DefaultURL: "https://ai-gateway.vercel.sh/v1", NeedsKey: true, Reasoning: effort},
	// NanoGPT (OpenAI-compatible). One entry for pay-as-you-go and
	// subscription users alike: NanoGPT bills by the key's own setting
	// (subscription first / subscription only / pay-as-you-go), not by address.
	{ID: "nanogpt", Label: "NanoGPT", DefaultURL: "https://nano-gpt.com/api/v1", NeedsKey: true, Reasoning: effort},
	{ID: "copilot", Label: "GitHub Copilot", DefaultURL: "https://api.githubcopilot.com", NeedsKey: true, Reasoning: effort},
	// Ollama's own cloud API by default (users run the large models there,
	// not on their PC); a local Ollama is its address typed in
	{ID: "ollama", Label: "Ollama", DefaultURL: "https://ollama.com", Reasoning: ollamaLevel},
	{ID: "custom", Label: "직접 입력 (OpenAI 호환)", NeedsURL: true, NeedsKey: false, Reasoning: effort},
}

// Find returns the provider with this id.
func Find(id string) (Info, bool) {
	if id == HostProviderID {
		return HostChatProvider, true
	}
	if id == "openai-compat" {
		id = "custom"
	}
	for _, p := range Providers {
		if p.ID == id {
			return p, true
		}
	}
	return Info{}, false
}

// Errors for a configuration that cannot make a call (stable codes on the
// settings screen).
var (
	ErrUnknownProvider = errors.New("unknown_provider")
	ErrModelRequired   = errors.New("model_required")
	ErrURLRequired     = errors.New("url_required")
	ErrKeyRequired     = errors.New("key_required")
	ErrBadReasoning    = errors.New("bad_reasoning")
)

// Check reports what the configuration lacks for a call.
func (c Config) Check() error {
	if err := c.Options.Check(); err != nil {
		return err
	}
	p, ok := Find(c.Provider)
	if !ok {
		return ErrUnknownProvider
	}
	if c.Provider == "risuai_host" {
		return checkHostMode(c.Model)
	}
	if strings.TrimSpace(c.Model) == "" {
		return ErrModelRequired
	}
	if p.NeedsURL && strings.TrimSpace(c.URL) == "" {
		return ErrURLRequired
	}
	if p.NeedsKey && strings.TrimSpace(c.Key) == "" {
		return ErrKeyRequired
	}
	if c.Reasoning != "" {
		found := isGemma4(c.Model) && (c.Reasoning == "on" || c.Reasoning == "off")
		for _, r := range p.Reasoning {
			found = found || r == c.Reasoning
		}
		if !found {
			return ErrBadReasoning
		}
	}
	return nil
}

// Chatter is one model connection.
type Chatter interface {
	Chat(ctx context.Context, prompt string) (Result, error)
}

// New makes the connection the configuration describes.
func New(c Config) (Chatter, error) {
	p, err := newChat(c)
	if err != nil {
		return nil, err
	}
	if c.CallTimeout() > 0 {
		return timedChat{p, c.Options}, nil
	}
	return p, nil
}

func newChat(c Config) (Chatter, error) {
	c.Reasoning = NormalizeReasoning(c.Model, c.Reasoning)
	if err := c.Check(); err != nil {
		return nil, err
	}
	return connect(c), nil
}

// connect makes the connection of a configuration without checking that it is
// complete. It alone decides the transport and the address called
// (ResolvedChatEndpoint reads the address from it).
func connect(c Config) Chatter {
	c.Model = strings.TrimSpace(c.Model) // it picks OpenCode's transport and is in Gemini's and Vertex AI's address
	p, _ := Find(c.Provider)
	base := trimAddress(c.URL)
	if base == "" {
		base = p.DefaultURL
	}
	c.URL = base
	switch c.Provider {
	case "risuai_host":
		return hostChat{mode: hostMode(c.Model), allowPlugins: c.AllowPlugins}
	case "ollama":
		// the typed address is followed: an OpenAI-style one
		// (…/v1/chat/completions, …/v1) is called as it is, Ollama's
		// reasoning_effort taking the setting ("none" for off); otherwise
		// the native /api/chat at it
		if p := urlPath(base); strings.HasSuffix(p, "/chat/completions") || strings.HasSuffix(p, "/v1") {
			if c.Reasoning == "off" {
				c.Reasoning = "none"
			}
			return openAIChat{c: c, endpoint: openAIChatEndpoint(base, c.Provider, false)}
		}
		base = editPath(base, func(p string) string { return strings.TrimSuffix(p, "/api/chat") })
		var think any
		switch c.Reasoning {
		case "off":
			think = false
		case "on", "low", "medium", "high":
			think = c.Reasoning
			if isGemma4(c.Model) {
				think = true
			}
		}
		o := Ollama{URL: base, Model: c.Model, Think: think, Key: c.Key, Options: c.Options}
		if c.NoRedirect {
			o.HTTP = &http.Client{Timeout: 10 * time.Minute, CheckRedirect: noRedirect}
		}
		return o
	case "claude":
		return claudeChat{c: c, endpoint: claudeEndpoint(base)}
	case "gemini":
		return geminiChat{c: c, endpoint: geminiEndpoint(base, c.Model)}
	case "vertex":
		return &vertexChat{c: c}
	case "opencode", "opencode-go":
		return openCode(c, base)
	default:
		if strings.HasSuffix(urlPath(base), "/responses") {
			return responsesChat{c: c, endpoint: appendPath(base, "")}
		}
		glm := isGLM(c.Model, base, c.Provider)
		return openAIChat{c: c, endpoint: openAIChatEndpoint(base, c.Provider, glm), glm: glm}
	}
}

// ResolvedChatEndpoint is the address a configuration's calls are posted to,
// in one form for comparing: a base address, the full one and an empty one
// (the provider's default) give the same. "" when there is none (the host
// relay, an unknown provider, no address). It can hold a credential typed into
// the address: it is not for showing.
func ResolvedChatEndpoint(c Config) string {
	p, ok := Find(c.Provider)
	if !ok || c.Provider == HostProviderID || trimAddress(c.URL) == "" && p.DefaultURL == "" {
		return ""
	}
	switch m := connect(c).(type) {
	case openAIChat:
		return comparableAddress(m.endpoint)
	case responsesChat:
		return comparableAddress(m.endpoint)
	case claudeChat:
		return comparableAddress(m.endpoint)
	case geminiChat:
		return comparableAddress(m.endpoint)
	case Ollama:
		return comparableAddress(m.endpoint())
	case *vertexChat:
		// a key that cannot be read leaves PROJECT_ID in the address
		var sa serviceAccount
		_ = json.Unmarshal([]byte(c.Key), &sa)
		return comparableAddress(m.endpoint(sa))
	}
	return ""
}

var gemma4ModelRe = regexp.MustCompile(`(?i)gemma[-_]?4`)

func isGemma4(model string) bool { return gemma4ModelRe.MatchString(model) }

// NormalizeReasoning converts legacy Gemma effort levels to its on/off switch.
func NormalizeReasoning(model, level string) string {
	if isGemma4(model) {
		switch level {
		case "low", "medium", "high":
			return "on"
		}
	}
	return level
}

// ReasoningChoices uses the same model test as the request validator.
func ReasoningChoices(providerID, model string) []string {
	if isGemma4(model) {
		return []string{"", "off", "on"}
	}
	if p, ok := Find(providerID); ok {
		return append([]string{""}, p.Reasoning...)
	}
	return []string{""}
}

// Gemma 4 has a switch, not effort levels. Keep legacy saved levels enabled
// and translate the switch to valid OpenAI-compatible effort values.
func reasoningEffort(model, level string) string {
	if isGemma4(model) {
		switch level {
		case "off":
			return "none"
		case "on", "low", "medium", "high":
			return "high"
		}
	}
	return level
}

// urlPath is an address's path without a trailing slash, in lower case.
func urlPath(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimRight(u.Path, "/"))
}

// openAIChatEndpoint completes a base address as AC1 does
// (proxyOpenAIChatEndpoint): a GLM base (/api/paas/v4) takes no /v1.
func openAIChatEndpoint(base, provider string, glm bool) string {
	return editPath(base, func(p string) string {
		switch {
		case strings.HasSuffix(p, "/chat/completions"):
			return p
		case strings.HasSuffix(p, "/v1"), provider == "copilot", glm:
			return p + "/chat/completions"
		}
		return p + "/v1/chat/completions"
	})
}

// isGLM is AC1's proxyIsGLMLike: a GLM model or a Zhipu address.
func isGLM(model, endpoint, provider string) bool {
	model, endpoint = strings.ToLower(strings.TrimSpace(model)), strings.ToLower(endpoint)
	return regexp.MustCompile(`^glm[-\d.]`).MatchString(model) ||
		regexp.MustCompile(`(?:open\.)?bigmodel\.cn|zhipu`).MatchString(endpoint) ||
		(provider == "custom" && strings.HasPrefix(model, "glm"))
}

// glmEffort is the reasoning_effort GLM takes for a setting, as AC1 sends it:
// GLM-5.3 takes low and high, earlier models high.
func glmEffort(model, reasoning string) string {
	if reasoning == "low" && glm53(model) {
		return "low"
	}
	return "high"
}

func glm53(model string) bool {
	m := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(model)), "_", "-")
	return regexp.MustCompile(`(^|/)glm-5[.-]3($|[-:])`).MatchString(m)
}

// geminiEndpoint completes a Gemini address as AC1 does
// (proxyNormalizeGeminiEndpoint): a full address with its method (also
// :streamGenerateContent, whose answer geminiAnswer reads) or a
// /models/<model> one is kept; a base takes /models/<model>:generateContent.
func geminiEndpoint(base, model string) string {
	google := googleHost(base)
	return editPath(base, func(p string) string {
		switch {
		case regexp.MustCompile(`:[a-zA-Z]+$`).MatchString(p):
			return p
		case regexp.MustCompile(`(?i)/models/[^/:]+$`).MatchString(p):
			return p + ":generateContent"
		case google:
			p += "/v1beta"
		}
		return p + "/models/" + model + ":generateContent"
	})
}

// googleHost reports an address that ends at Google's Gemini host, without a
// version in its path.
func googleHost(base string) bool {
	head, _, _ := strings.Cut(base, "?")
	return regexp.MustCompile(`(?i)generativelanguage\.googleapis\.com/*$`).MatchString(head)
}

func claudeEndpoint(base string) string {
	return editPath(base, func(p string) string {
		switch {
		case strings.Contains(p, "/v1/"), strings.HasSuffix(p, "/messages"):
			return p
		case strings.HasSuffix(p, "/v1"):
			return p + "/messages"
		}
		return p + "/v1/messages"
	})
}

// openCode picks the model's own transport, as AC1 does: Claude-style for
// claude-/qwen3. (and minimax- on Go), Gemini for gemini-, the Responses API
// for gpt-/grok-/muse-spark-, chat completions otherwise.
func openCode(c Config, base string) Chatter {
	m := strings.ToLower(c.Model)
	// an address with the transport's own path takes it (AC1)
	switch path := urlPath(base); {
	case strings.HasSuffix(path, "/chat/completions"):
		return openAIChat{c: c, endpoint: appendPath(base, ""), glm: isGLM(c.Model, base, c.Provider)}
	case strings.HasSuffix(path, "/responses"):
		return responsesChat{c: c, endpoint: appendPath(base, "")}
	case strings.HasSuffix(path, "/messages"):
		return claudeChat{c: c, endpoint: appendPath(base, "")}
	case strings.Contains(path, "/models/"):
		return geminiChat{c: c, endpoint: geminiEndpoint(base, c.Model)}
	}
	switch {
	case strings.HasPrefix(m, "claude-"), strings.HasPrefix(m, "qwen3."), c.Provider == "opencode-go" && strings.HasPrefix(m, "minimax-"):
		return claudeChat{c: c, endpoint: appendPath(base, "/messages")}
	case strings.HasPrefix(m, "gemini-"):
		return geminiChat{c: c, endpoint: appendPath(base, "/models/"+c.Model+":generateContent")}
	case strings.HasPrefix(m, "gpt-"), strings.HasPrefix(m, "grok-"), strings.HasPrefix(m, "muse-spark-"):
		return responsesChat{c: c, endpoint: appendPath(base, "/responses")}
	}
	return openAIChat{c: c, endpoint: appendPath(base, "/chat/completions"), glm: isGLM(c.Model, base, c.Provider)}
}

// Credential exchanges use this client directly and must never follow redirects.
var httpClient = &http.Client{Timeout: 15 * time.Minute, CheckRedirect: noRedirect}

// noRedirect answers a redirect with the redirect itself (not followed).
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// doJSONClient posts body and returns the status and the raw answer. Every
// credential the request carries (its auth headers, its address, and the keys
// passed) is masked in an error text before it is shortened.
func doJSONClient(ctx context.Context, client *http.Client, url string, headers map[string]string, body any, keys ...string) (int, []byte, error) {
	secrets := append(append(credentials(headers), urlSecrets(url)...), keys...)
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return 0, nil, requestError(err, secrets...) // the address can hold a key
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, requestError(err, secrets...)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return res.StatusCode, nil, errors.New(scrub(err.Error(), secrets...))
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return res.StatusCode, raw, fmt.Errorf("provider %d: %s", res.StatusCode, truncate(scrub(string(raw), secrets...), 8000))
	}
	return res.StatusCode, raw, nil
}

type sessionKey struct{}

// WithSession gives the calls made with ctx the chat they are for, as AC1
// gives a provider its chat session id (OpenCode Go's x-opencode-session).
func WithSession(ctx context.Context, chat string) context.Context {
	return context.WithValue(ctx, sessionKey{}, chat)
}

// SessionOf is the chat WithSession gave ctx ("" = none).
func SessionOf(ctx context.Context) string {
	sid, _ := ctx.Value(sessionKey{}).(string)
	return sid
}

type cachePrefixKey struct{}

// WithCachePrefix identifies the fixed instruction prefix of a chat prompt.
func WithCachePrefix(ctx context.Context, prefix string) context.Context {
	return context.WithValue(ctx, cachePrefixKey{}, prefix)
}

// CachePrefixOf returns the fixed prefix, or an empty string when absent.
func CachePrefixOf(ctx context.Context) string {
	prefix, _ := ctx.Value(cachePrefixKey{}).(string)
	return prefix
}

func splitCachePrefix(ctx context.Context, prompt string) (prefix, suffix string, ok bool) {
	prefix = CachePrefixOf(ctx)
	if prefix == "" || len(prompt) <= len(prefix) || !strings.HasPrefix(prompt, prefix) {
		return "", "", false
	}
	return prefix, prompt[len(prefix):], true
}

// openCodeGoSession is the x-opencode-session OpenCode Go gets, as AC1
// sends it: the chat's id hashed, "archive-center-auxiliary" outside a chat.
func openCodeGoSession(ctx context.Context) string {
	sid := SessionOf(ctx)
	if strings.TrimSpace(sid) == "" {
		sid = "archive-center-auxiliary"
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(sid)))
	return fmt.Sprintf("archive-center-%x", sum[:16])
}

// withProvider adds the headers a provider needs on every transport: OpenCode
// Go takes a session and a User-Agent (AC1 proxy_provider.go).
func withProvider(ctx context.Context, c Config, headers map[string]string) map[string]string {
	if c.Provider == "opencode-go" {
		headers["x-opencode-session"] = openCodeGoSession(ctx)
		headers["User-Agent"] = "ArchiveCenter/4.5.0"
	}
	return headers
}

// credentials are the secret values of a request's auth headers.
func credentials(headers map[string]string) []string {
	var out []string
	for k, v := range headers {
		switch {
		case strings.EqualFold(k, "authorization"):
			out = append(out, strings.TrimPrefix(v, "Bearer "), v)
		case descriptiveHeader(k):
		default:
			out = append(out, authForms(v)...)
		}
	}
	return out
}

// descriptiveHeader: a header that only says what the request is carries no
// credential when the program sets it; a user's own value for it is masked by
// extraHeaderSecrets.
func descriptiveHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "content-type", "accept", "anthropic-version", "anthropic-beta", "user-agent":
		return true
	}
	return false
}

// authForms are a header value and, when it names its scheme ("Bearer x"),
// the token alone: a server can show either.
func authForms(value string) []string {
	value = strings.TrimSpace(value)
	out := []string{value}
	if scheme, token, ok := strings.Cut(value, " "); ok {
		switch strings.ToLower(scheme) {
		case "bearer", "basic", "token":
			if token = strings.TrimSpace(token); token != "" {
				out = append(out, token)
			}
		}
	}
	return out
}

// extraHeaderSecrets are the values of a user's extra headers to mask: every
// one that is sent, whatever its name or length (a PIN, a token in User-Agent),
// each also as JSON or an address writes it. Only true and false are no secret.
func extraHeaderSecrets(raw string) []string {
	headers, err := objectJSON(raw, "")
	if err != nil {
		return nil // no call is made with it
	}
	var out []string
	for name, v := range headers {
		value, sent := sentExtraHeader(name, v)
		if _, flag := v.(bool); flag || !sent {
			continue
		}
		for _, form := range authForms(value) {
			out = append(out, plainForms(form)...)
		}
	}
	return out
}

// scrub masks every non-empty secret in s. The places where secrets stand in s
// are read from left to right, those that overlap are joined, and each is then
// written as one mask: no part of a secret is left where two overlap, and a mask
// is not read again, so a secret such as "*" does not make it grow. Only the next
// place of each secret is held, so a long answer full of a short one takes no
// memory beyond the masked text.
func scrub(s string, secrets ...string) string {
	if s == "" {
		return ""
	}
	var list []string
	seen := map[string]bool{}
	for _, k := range secrets {
		if k = strings.TrimSpace(k); k != "" && !seen[k] {
			seen[k] = true
			list = append(list, k)
		}
	}
	if len(list) == 0 {
		return s
	}
	next := make([]int, len(list)) // where each secret stands next, or -1
	for j, k := range list {
		next[j] = strings.Index(s, k)
	}
	var out strings.Builder
	done := 0 // s is written up to here
	for {
		start := -1
		for _, at := range next {
			if at >= 0 && (start < 0 || at < start) {
				start = at
			}
		}
		if start < 0 {
			break
		}
		end := start
		for j, k := range list {
			if next[j] == start {
				end = max(end, start+len(k))
			}
		}
		for extended := true; extended; {
			extended = false
			for j, k := range list {
				for next[j] >= 0 && next[j] < end {
					if to := next[j] + len(k); to > end {
						end, extended = to, true
					}
					// one that ends within the mask adds nothing to it
					next[j] = indexFrom(s, k, max(next[j]+1, end-len(k)+1))
				}
			}
		}
		out.WriteString(s[done:start])
		out.WriteString("***")
		done = end
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// indexFrom is where k first stands in s at from or after it, or -1.
func indexFrom(s, k string, from int) int {
	if from >= len(s) {
		return -1
	}
	i := strings.Index(s[from:], k)
	if i < 0 {
		return -1
	}
	return from + i
}

// scrub masks the connection's own credentials (its key, those in its address
// and its extra headers) and the others given.
func (c Config) scrub(s string, others ...string) string {
	own := append(append(urlSecrets(c.URL), c.Key), extraHeaderSecrets(c.ExtraHeadersJSON)...)
	return scrub(s, append(own, others...)...)
}

// ---- OpenAI-compatible chat completions ----

type openAIChat struct {
	c        Config
	endpoint string
	glm      bool // GLM takes thinking and its own effort values
}

func (o openAIChat) Chat(ctx context.Context, prompt string) (Result, error) {
	headers := map[string]string{}
	key := o.c.Key
	switch o.c.Provider {
	case "copilot":
		tok, err := copilotToken(ctx, key)
		if err != nil {
			return Result{}, err
		}
		for k, v := range copilotHeaders {
			headers[k] = v
		}
		headers["Authorization"] = "Bearer " + tok
	case "openrouter":
		headers["HTTP-Referer"] = "https://risuai.xyz"
		headers["X-Title"] = "Archive Center"
		fallthrough
	default:
		if key != "" {
			headers["Authorization"] = "Bearer " + key
		}
	}
	started := time.Now()
	_, raw, err := requestJSON(ctx, o.c, "chat", o.endpoint, withProvider(ctx, o.c, headers), o.body(prompt), key)
	if err != nil {
		return Result{}, err
	}
	r, err := openAIAnswer(raw, o.c)
	r.Seconds = time.Since(started).Seconds()
	return r, err
}

// body is the request of one prompt, before the options.
func (o openAIChat) body(prompt string) map[string]any {
	body := map[string]any{"model": o.c.Model, "stream": false, "messages": []map[string]string{{"role": "user", "content": prompt}}}
	if o.c.Reasoning != "" {
		// OpenRouter and Vercel take a reasoning object, the others the effort
		switch {
		case o.glm && o.c.Provider != "openrouter" && o.c.Provider != "vercel":
			// OpenCode Go's GLM-5.3 takes the effort only (AC1)
			if !(o.c.Provider == "opencode-go" && glm53(o.c.Model)) {
				body["thinking"] = map[string]any{"type": "enabled"}
			}
			body["reasoning_effort"] = glmEffort(o.c.Model, o.c.Reasoning)
		case o.c.Provider == "openrouter" || o.c.Provider == "vercel":
			body["reasoning"] = map[string]any{"effort": reasoningEffort(o.c.Model, o.c.Reasoning)}
		default:
			body["reasoning_effort"] = reasoningEffort(o.c.Model, o.c.Reasoning)
		}
	}
	return body
}

// openAIAnswer reads a chat completions answer.
func openAIAnswer(raw []byte, c Config) (Result, error) {
	var out struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        *int `json:"prompt_tokens"`
			CompletionTokens    *int `json:"completion_tokens"`
			PromptTokensDetails struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return Result{}, fmt.Errorf("%s: unreadable answer: %s", c.Provider, truncate(c.scrub(string(raw)), 8000))
	}
	m := out.Choices[0].Message
	thinking := m.ReasoningContent
	if thinking == "" {
		thinking = m.Reasoning
	}
	return Result{Content: m.Content, Thinking: thinking, PromptTokens: tokenValue(out.Usage.PromptTokens), OutputTokens: tokenValue(out.Usage.CompletionTokens), PromptTokenCount: out.Usage.PromptTokens, OutputTokenCount: out.Usage.CompletionTokens, CacheReadTokens: tokenValue(out.Usage.PromptTokensDetails.CachedTokens), CacheReadTokenCount: out.Usage.PromptTokensDetails.CachedTokens}, nil
}

// ---- OpenAI Responses API (OpenCode gpt-/grok- models) ----

type responsesChat struct {
	c        Config
	endpoint string
}

func (o responsesChat) Chat(ctx context.Context, prompt string) (Result, error) {
	started := time.Now()
	_, raw, err := requestJSON(ctx, o.c, "responses", o.endpoint, withProvider(ctx, o.c, map[string]string{"Authorization": "Bearer " + o.c.Key}), o.body(prompt), o.c.Key)
	if err != nil {
		return Result{}, err
	}
	r, err := responsesAnswer(raw, o.c)
	r.Seconds = time.Since(started).Seconds()
	return r, err
}

// body is the request of one prompt, before the options.
func (o responsesChat) body(prompt string) map[string]any {
	body := map[string]any{"model": o.c.Model, "input": prompt, "stream": false}
	if o.c.Reasoning != "" {
		body["reasoning"] = map[string]any{"effort": reasoningEffort(o.c.Model, o.c.Reasoning)}
	}
	return body
}

// responsesAnswer reads a Responses API answer.
func responsesAnswer(raw []byte, c Config) (Result, error) {
	var out struct {
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage struct {
			InputTokens        *int `json:"input_tokens"`
			OutputTokens       *int `json:"output_tokens"`
			InputTokensDetails struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Result{}, fmt.Errorf("%s: unreadable answer: %s", c.Provider, truncate(c.scrub(string(raw)), 8000))
	}
	var text strings.Builder
	for _, item := range out.Output {
		for _, part := range item.Content {
			if part.Type == "output_text" {
				text.WriteString(part.Text)
			}
		}
	}
	return Result{Content: text.String(), PromptTokens: tokenValue(out.Usage.InputTokens), OutputTokens: tokenValue(out.Usage.OutputTokens), PromptTokenCount: out.Usage.InputTokens, OutputTokenCount: out.Usage.OutputTokens, CacheReadTokens: tokenValue(out.Usage.InputTokensDetails.CachedTokens), CacheReadTokenCount: out.Usage.InputTokensDetails.CachedTokens}, nil
}

// ---- Claude (Anthropic messages) ----

// claudeMaxTokens is the answer ceiling a Claude request must name; thinking
// budgets come on top.
const claudeMaxTokens = 32000

type claudeChat struct {
	c        Config
	endpoint string
}

// claudeThinking is how a Claude model takes reasoning (AC1
// proxyClaudeThinkingMode): "adaptive" from 4.6 and 5 on, "budget" for 3.7
// and 4.0-4.5, "none" otherwise.
func claudeThinking(model string) string {
	m := strings.NewReplacer(".", "-", "_", "-").Replace(strings.ToLower(model))
	match := regexp.MustCompile(`claude(?:-[a-z]+)*-(\d+)(?:-(\d{1,2})(?:-|$))?`).FindStringSubmatch(m)
	if match == nil {
		return "none"
	}
	major, _ := strconv.Atoi(match[1])
	minor := -1
	if match[2] != "" {
		minor, _ = strconv.Atoi(match[2])
	}
	switch {
	case major >= 5 || (major == 4 && minor >= 6):
		return "adaptive"
	case (major == 3 && minor == 7) || (major == 4 && minor <= 5):
		return "budget"
	}
	return "none"
}

var claudeBudget = map[string]int{"low": 2048, "medium": 8192, "high": 16384, "max": 32000}

func (o claudeChat) Chat(ctx context.Context, prompt string) (Result, error) {
	started := time.Now()
	_, raw, err := requestJSON(ctx, o.c, "claude", o.endpoint, withProvider(ctx, o.c, map[string]string{"x-api-key": o.c.Key, "anthropic-version": "2023-06-01"}), o.body(ctx, prompt), o.c.Key)
	if err != nil {
		return Result{}, err
	}
	r, err := claudeAnswer(raw, o.c)
	r.Seconds = time.Since(started).Seconds()
	return r, err
}

// body is the request of one prompt, before the options.
func (o claudeChat) body(ctx context.Context, prompt string) map[string]any {
	body := map[string]any{"model": o.c.Model, "max_tokens": claudeMaxTokens, "stream": false, "messages": []map[string]string{{"role": "user", "content": prompt}}}
	if cc := claudeCacheControl(o.c.ClaudePromptCache); o.c.Provider == "claude" && cc != nil {
		if prefix, suffix, ok := splitCachePrefix(ctx, prompt); ok {
			body["messages"] = []map[string]any{{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": prefix, "cache_control": cc},
					{"type": "text", "text": suffix},
				},
			}}
		}
	}
	if o.c.Reasoning != "" && o.c.Reasoning != "off" {
		switch claudeThinking(o.c.Model) {
		case "adaptive":
			body["thinking"] = map[string]any{"type": "adaptive"}
			body["output_config"] = map[string]any{"effort": o.c.Reasoning}
		case "budget":
			b := claudeBudget[o.c.Reasoning]
			body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": b}
			body["max_tokens"] = claudeMaxTokens + b
		}
	}
	return body
}

// claudeAnswer reads an Anthropic messages answer.
func claudeAnswer(raw []byte, c Config) (Result, error) {
	var out struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"content"`
		Usage struct {
			InputTokens      *int `json:"input_tokens"`
			OutputTokens     *int `json:"output_tokens"`
			CacheReadTokens  *int `json:"cache_read_input_tokens"`
			CacheWriteTokens *int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Result{}, fmt.Errorf("%s: unreadable answer: %s", c.Provider, truncate(c.scrub(string(raw)), 8000))
	}
	var text, thinking strings.Builder
	for _, part := range out.Content {
		switch part.Type {
		case "text":
			text.WriteString(part.Text)
		case "thinking":
			thinking.WriteString(part.Thinking)
		}
	}
	return Result{Content: text.String(), Thinking: thinking.String(), PromptTokens: tokenValue(out.Usage.InputTokens), OutputTokens: tokenValue(out.Usage.OutputTokens), PromptTokenCount: out.Usage.InputTokens, OutputTokenCount: out.Usage.OutputTokens, CacheReadTokens: tokenValue(out.Usage.CacheReadTokens), CacheReadTokenCount: out.Usage.CacheReadTokens, CacheWriteTokens: tokenValue(out.Usage.CacheWriteTokens), CacheWriteTokenCount: out.Usage.CacheWriteTokens}, nil
}

// ---- Gemini (generateContent) ----

type geminiChat struct {
	c        Config
	endpoint string
	bearer   string      // Vertex AI: an access token instead of the key header
	vertex   *vertexChat // Vertex AI: the token keeper, told of a 401
}

var geminiLevelModelRe = regexp.MustCompile(`(?:^|/)gemini-(?:[3-9]|[1-9]\d+)(?:\D|$)`)

// geminiThinking: 2.5 models take a budget, 3 and later a level (AC1
// proxyGeminiThinkingMode).
func geminiThinking(model, level string) map[string]any {
	m := strings.ToLower(model)
	switch {
	case isGemma4(model) && level != "":
		if level == "off" {
			return map[string]any{"includeThoughts": false, "thinkingLevel": "minimal"}
		}
		return map[string]any{"includeThoughts": false, "thinkingLevel": "high"}
	case strings.Contains(m, "gemini-2.5"):
		return map[string]any{"includeThoughts": false, "thinkingBudget": map[string]int{"low": 1024, "medium": 8192, "high": 24576}[level]}
	case geminiLevelModelRe.MatchString(m):
		if level == "medium" && strings.Contains(m, "gemini-3-pro-preview") {
			level = "high" // that model takes low and high only
		}
		return map[string]any{"includeThoughts": false, "thinkingLevel": level}
	}
	return nil
}

// body is the request of one prompt, before the options.
func (o geminiChat) body(prompt string) map[string]any {
	body := map[string]any{"contents": []map[string]any{{"role": "user", "parts": []map[string]string{{"text": prompt}}}}}
	if o.c.Reasoning != "" {
		if tc := geminiThinking(o.c.Model, o.c.Reasoning); tc != nil {
			body["generationConfig"] = map[string]any{"thinkingConfig": tc}
		}
	}
	return body
}

func (o geminiChat) Chat(ctx context.Context, prompt string) (Result, error) {
	headers := map[string]string{"x-goog-api-key": o.c.Key}
	if o.bearer != "" {
		headers = map[string]string{"Authorization": "Bearer " + o.bearer}
	}
	started := time.Now()
	status, raw, err := requestJSON(ctx, o.c, "gemini", o.endpoint, withProvider(ctx, o.c, headers), o.body(prompt), o.c.Key)
	var fallback standardFallbackError
	if status == http.StatusUnauthorized && o.vertex != nil {
		// A rejected token is never kept, also when the 401 came from the
		// Standard fallback after a Flex 503; only the retry is withheld then,
		// so a Flex request never pays for another attempt.
		o.vertex.forgetToken(o.bearer)
		if err != nil && !errors.As(err, &fallback) && o.c.ServiceTier != "flex" {
			return Result{}, vertexUnauthorized{err} // vertexChat retries once
		}
	}
	if err != nil {
		return Result{}, err
	}
	r, err := geminiAnswer(raw, o.c, o.bearer)
	r.Seconds = time.Since(started).Seconds()
	return r, err
}

// geminiAnswer reads a generateContent answer, or a streamGenerateContent
// one put together (geminiWhole).
func geminiAnswer(raw []byte, c Config, bearer string) (Result, error) {
	raw, failed := geminiWhole(raw)
	if failed != "" {
		return Result{}, fmt.Errorf("%s: stream error: %s", c.Provider, truncate(c.scrub(failed, bearer), 8000))
	}
	var out struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		Usage struct {
			Prompt        *int `json:"promptTokenCount"`
			Candidates    *int `json:"candidatesTokenCount"`
			CachedContent *int `json:"cachedContentTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Candidates) == 0 {
		return Result{}, fmt.Errorf("%s: unreadable answer: %s", c.Provider, truncate(c.scrub(string(raw), bearer), 8000))
	}
	var text strings.Builder
	for _, part := range out.Candidates[0].Content.Parts {
		if !part.Thought {
			text.WriteString(part.Text)
		}
	}
	// Keep empty received answers distinct from failed calls for generation's
	// existing retry/storage contract. Log only reasons, never thought text.
	if strings.TrimSpace(text.String()) == "" {
		// Diagnostics are best effort and cannot change the answer contract.
		var diagnostic struct {
			Candidates []struct {
				FinishReason json.RawMessage `json:"finishReason"`
			} `json:"candidates"`
			PromptFeedback json.RawMessage `json:"promptFeedback"`
		}
		if json.Unmarshal(raw, &diagnostic) == nil {
			var finish, block string
			if len(diagnostic.Candidates) > 0 {
				_ = json.Unmarshal(diagnostic.Candidates[0].FinishReason, &finish)
			}
			var feedback struct {
				BlockReason string `json:"blockReason"`
			}
			if json.Unmarshal(diagnostic.PromptFeedback, &feedback) == nil {
				block = feedback.BlockReason
			}
			if finish != "" && finish != "STOP" || block != "" {
				log.Printf("%s: empty answer: finishReason=%q blockReason=%q", c.Provider,
					truncate(c.scrub(finish, bearer), 200), truncate(c.scrub(block, bearer), 200))
			}
		}
	}
	return Result{Content: text.String(), PromptTokens: tokenValue(out.Usage.Prompt), OutputTokens: tokenValue(out.Usage.Candidates), PromptTokenCount: out.Usage.Prompt, OutputTokenCount: out.Usage.Candidates, CacheReadTokens: tokenValue(out.Usage.CachedContent), CacheReadTokenCount: out.Usage.CachedContent}, nil
}

// geminiWhole turns the chunks of a streamed Gemini answer (a JSON array,
// server-sent events, or one object after another) into the one answer
// generateContent gives. An answer that is one object is returned as it is,
// and so is one that is none of these: the caller reports it unreadable.
// failed is an error the stream carried after a 200, or that it ended without
// a finishReason (cut between two chunks): the text before it is no whole
// answer. A refused prompt has no text and no finishReason, the caller reports
// its reason.
func geminiWhole(raw []byte) (whole []byte, failed string) {
	body := bytes.TrimSpace(raw)
	if len(body) == 0 || body[0] == '{' && json.Valid(body) {
		return raw, ""
	}
	var chunks []json.RawMessage
	switch body[0] {
	case '[':
		if json.Unmarshal(body, &chunks) != nil {
			return raw, ""
		}
	case '{':
		dec := json.NewDecoder(bytes.NewReader(body))
		for {
			var chunk json.RawMessage
			err := dec.Decode(&chunk)
			if err == io.EOF {
				break
			}
			if err != nil {
				return raw, ""
			}
			chunks = append(chunks, chunk)
		}
	default:
		chunks = eventData(body)
	}
	if len(chunks) == 0 {
		return raw, ""
	}
	set := func(m json.RawMessage) bool { return len(m) > 0 && string(m) != "null" }
	parts := []json.RawMessage{}
	usage := map[string]json.RawMessage{}
	var finish, feedback json.RawMessage
	answered := false
	for _, chunk := range chunks {
		var c struct {
			Error      json.RawMessage `json:"error"`
			Candidates []struct {
				Index   int `json:"index"`
				Content struct {
					Parts []json.RawMessage `json:"parts"`
				} `json:"content"`
				FinishReason json.RawMessage `json:"finishReason"`
			} `json:"candidates"`
			Usage          map[string]json.RawMessage `json:"usageMetadata"`
			PromptFeedback json.RawMessage            `json:"promptFeedback"`
		}
		if json.Unmarshal(chunk, &c) != nil {
			return raw, ""
		}
		if set(c.Error) {
			return nil, string(c.Error)
		}
		for _, candidate := range c.Candidates {
			if candidate.Index != 0 {
				continue // the first answer, as from generateContent
			}
			answered = true
			parts = append(parts, candidate.Content.Parts...)
			if set(candidate.FinishReason) && string(candidate.FinishReason) != `""` {
				finish = candidate.FinishReason
			}
		}
		for name, value := range c.Usage {
			usage[name] = value // counts so far: the last one is the total
		}
		if set(c.PromptFeedback) {
			feedback = c.PromptFeedback
		}
	}
	if answered && finish == nil {
		return nil, strings.TrimSpace("the answer stopped before its finishReason " + string(feedback))
	}
	out := map[string]any{"usageMetadata": usage}
	if answered {
		out["candidates"] = []any{map[string]any{"content": map[string]any{"parts": parts}, "finishReason": finish}}
	}
	if feedback != nil {
		out["promptFeedback"] = feedback
	}
	whole, err := json.Marshal(out)
	if err != nil {
		return raw, ""
	}
	return whole, ""
}

// eventData is the JSON of each server-sent event, nil when one is not JSON
// (or the body is no event stream).
func eventData(body []byte) []json.RawMessage {
	var out []json.RawMessage
	var event []string
	text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(body))
	for _, line := range append(strings.Split(text, "\n"), "") {
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			event = append(event, strings.TrimPrefix(data, " "))
			continue
		}
		if line != "" || len(event) == 0 {
			continue // another field, a comment, or no event yet
		}
		data := strings.TrimSpace(strings.Join(event, "\n"))
		event = nil
		if data == "" || data == "[DONE]" {
			continue
		}
		if !json.Valid([]byte(data)) {
			return nil
		}
		out = append(out, json.RawMessage(data))
	}
	return out
}
