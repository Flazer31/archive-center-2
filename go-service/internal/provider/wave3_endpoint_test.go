package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"testing"
)

// chatEndpoint is the address newChat calls for a configuration.
func chatEndpoint(t *testing.T, c Config) string {
	t.Helper()
	c.Key = "k"
	made, err := newChat(c)
	if err != nil {
		t.Fatalf("%+v: %v", c, err)
	}
	switch m := made.(type) {
	case openAIChat:
		return m.endpoint
	case responsesChat:
		return m.endpoint
	case claudeChat:
		return m.endpoint
	case geminiChat:
		return m.endpoint
	case Ollama:
		return appendPath(m.URL, "/api/chat")
	}
	t.Fatalf("%s: %T", c.Provider, made)
	return ""
}

// Only the path is completed: the query and a proxy's path stay as typed.
func TestM110ChatEndpoints(t *testing.T) {
	for _, tc := range []struct{ id, model, address, want string }{
		{"custom", "m", "https://x/v1?region=a", "https://x/v1/chat/completions?region=a"},
		{"custom", "m", "https://x/v1/?region=a", "https://x/v1/chat/completions?region=a"},
		{"custom", "m", "https://x/v1/chat/completions?api-version=1&b=c/", "https://x/v1/chat/completions?api-version=1&b=c/"},
		{"custom", "m", "https://x/proxy/v1", "https://x/proxy/v1/chat/completions"},
		{"custom", "m", "https://x/proxy/", "https://x/proxy/v1/chat/completions"},
		{"custom", "m", "https://x", "https://x/v1/chat/completions"},
		{"custom", "m", "https://x/a%2Fb/v1", "https://x/a%2Fb/v1/chat/completions"},
		{"openai", "m", "https://x/v1/responses?a=b", "https://x/v1/responses?a=b"},
		{"openai", "m", "", "https://api.openai.com/v1/chat/completions"},
		{"copilot", "m", "", "https://api.githubcopilot.com/chat/completions"},
		{"claude", "m", "", "https://api.anthropic.com/v1/messages"},
		{"claude", "m", "https://x/v1", "https://x/v1/messages"},
		{"claude", "m", "https://x/proxy/v1?a=b", "https://x/proxy/v1/messages?a=b"},
		{"claude", "m", "https://x/v1/messages?a=b", "https://x/v1/messages?a=b"},
		{"gemini", "g", "", "https://generativelanguage.googleapis.com/v1beta/models/g:generateContent"},
		{"gemini", "g", "https://generativelanguage.googleapis.com?a=b", "https://generativelanguage.googleapis.com/v1beta/models/g:generateContent?a=b"},
		{"gemini", "g", "https://x/v1beta?a=b", "https://x/v1beta/models/g:generateContent?a=b"},
		{"gemini", "g", "https://x/v1beta/models/h?a=b", "https://x/v1beta/models/h:generateContent?a=b"},
		{"gemini", "g", "https://x/v1beta/models/h:streamGenerateContent?alt=sse", "https://x/v1beta/models/h:streamGenerateContent?alt=sse"},
		{"opencode", "claude-x", "https://x/zen/v1?a=b", "https://x/zen/v1/messages?a=b"},
		{"opencode", "gpt-5", "https://x/zen/v1?a=b", "https://x/zen/v1/responses?a=b"},
		{"opencode", "gemini-3", "https://x/zen/v1?a=b", "https://x/zen/v1/models/gemini-3:generateContent?a=b"},
		{"opencode", "kimi", "https://x/zen/v1?a=b", "https://x/zen/v1/chat/completions?a=b"},
		{"ollama", "m", "http://x:1?a=b", "http://x:1/api/chat?a=b"},
		{"ollama", "m", "http://x:1/api/chat?a=b", "http://x:1/api/chat?a=b"},
		{"ollama", "m", "http://x:1/v1?a=b", "http://x:1/v1/chat/completions?a=b"},
	} {
		if got := chatEndpoint(t, Config{Provider: tc.id, Model: tc.model, URL: tc.address}); got != tc.want {
			t.Errorf("%s %s: %s, want %s", tc.id, tc.address, got, tc.want)
		}
	}
	if got, want := vertexEndpoint("https://x/models?a=b", "g"), "https://x/models/g:generateContent?a=b"; got != want {
		t.Errorf("vertex: %s, want %s", got, want)
	}
}

func TestM110EmbeddingAndDecisionEndpoints(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{openAIEmbedEndpoint("https://x/v1?a=b"), "https://x/v1/embeddings?a=b"},
		{openAIEmbedEndpoint("https://x/v1/embeddings?a=b"), "https://x/v1/embeddings?a=b"},
		{openAIEmbedEndpoint("https://x/v1/chat/completions?a=b"), "https://x/v1/embeddings?a=b"},
		{geminiEmbedEndpoint("https://x/v1beta?a=b", "g"), "https://x/v1beta/models/g:embedContent?a=b"},
		{geminiEmbedEndpoint("https://x/v1beta/models/h:generateContent?a=b", "g"), "https://x/v1beta/models/h:embedContent?a=b"},
		{vertexEmbedEndpoint("https://x/models?a=b", "g"), "https://x/models/g:embedContent?a=b"},
		{ollamaEmbedEndpoint("http://x:1/v1?a=b"), "http://x:1/api/embed?a=b"},
		{ollamaEmbedEndpoint("http://x:1/api/embed"), "http://x:1/api/embed"},
		{voyageEmbedEndpoint("https://x/v1?a=b"), "https://x/v1/embeddings?a=b"},
		{voyageEmbedEndpoint("https://x/v1/contextualizedembeddings?a=b"), "https://x/v1/embeddings?a=b"},
		{voyageContextEndpoint("https://x/v1/embeddings?a=b"), "https://x/v1/contextualizedembeddings?a=b"},
		{decisionEndpoint("https://x?a=b", "ollama"), "https://x/v1/systemone?a=b"},
		{decisionEndpoint("https://x/v1?a=b", "ollama"), "https://x/v1/systemone?a=b"},
		{decisionEndpoint("https://x/v1/systemone?a=b", "ollama"), "https://x/v1/systemone?a=b"},
		{decisionEndpoint("https://x/v1beta/decisions?a=b", "gemini"), "https://x/v1beta/decisions?a=b"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s, want %s", tc.got, tc.want)
		}
	}
}

// The three shapes streamGenerateContent answers in read as one answer.
func TestM110GeminiStreamAnswers(t *testing.T) {
	const (
		one   = `{"candidates":[{"content":{"parts":[{"text":"private","thought":true},{"text":"hel"}]}}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`
		two   = `{"candidates":[{"content":{"parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":5}}`
		wrong = `{"error":{"code":503,"message":"overloaded g-key"}}`
	)
	var raw string
	var path, query string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query = r.URL.Path, r.URL.RawQuery
		io.WriteString(w, raw)
	}))
	defer s.Close()
	c := Config{Provider: "gemini", Model: "g", URL: s.URL + "/v1beta/models/g:streamGenerateContent?alt=sse", Key: "g-key"}
	for name, body := range map[string]string{
		"sse":     ": hi\r\nevent: x\r\ndata: " + one + "\r\n\r\ndata: " + two + "\r\n\r\n",
		"no end":  "data: " + one + "\n\ndata: " + two,
		"array":   "[" + one + ",\n" + two + "]",
		"objects": one + "\n" + two,
	} {
		raw = body
		r := chat(t, c)
		if r.Content != "hello" || r.PromptTokens != 3 || r.OutputTokens != 5 {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if path != "/v1beta/models/g:streamGenerateContent" || query != "alt=sse" {
		t.Errorf("called %s?%s", path, query)
	}
	made, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"error after text": "data: " + one + "\n\ndata: " + wrong + "\n\n",
		"broken event":     "data: " + one + "\n\ndata: {\"candidates\":[\n\n",
		"broken array":     "[" + one + ",",
	} {
		raw = body
		r, err := made.Chat(context.Background(), "prompt")
		if err == nil || r.Content != "" || strings.Contains(err.Error(), "g-key") {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
}

// What an address carries is neither shown nor put in an error.
func TestM110AddressCredentialsMasked(t *testing.T) {
	c := Describe("custom", "m", "https://me:pw-secret@x/v1?key=q-secret&lone-secret")
	if c.Endpoint != "https://x/v1/chat/completions?key=***&***" {
		t.Errorf("endpoint %q", c.Endpoint)
	}
	s := httptest.NewServer(http.NotFoundHandler())
	address := s.URL + "/v1?key=q-secret"
	s.Close() // refused from here on
	made, err := New(Config{Provider: "custom", Model: "m", URL: address})
	if err != nil {
		t.Fatal(err)
	}
	_, chatErr := made.Chat(context.Background(), "prompt")
	_, embedErr := Voyage{URL: address, Model: "v", Key: "voyage-api-secret"}.Embed(context.Background(), []string{"a"}, "query")
	for _, err := range []error{chatErr, embedErr} {
		if err == nil || strings.Contains(err.Error(), "voyage-api-secret") || strings.Contains(err.Error(), "q-secret") || !strings.Contains(err.Error(), "key=***") {
			t.Errorf("error %v", err)
		}
	}
}

// echoQuery carries a key as it is, one that is percent-encoded and two
// ordinary settings; echoSecrets are every form of the credentials.
const echoQuery = "key=q-secret&sig=s%2Bi%2Fg%3Dsecret&alt=sse&api-version=2024-06-01"

var echoSecrets = []string{"q-secret", "s%2Bi%2Fg%3Dsecret", "s+i/g=secret", "p%40w-secret", "p@w-secret", "bWU6cEB3LXNlY3JldA=="}

// echoedAddress is what a proxy shows of a request: its address, encoded and
// decoded, and the login the client made of the user and password.
func echoedAddress(r *http.Request) string {
	plain, _ := url.QueryUnescape(r.URL.RawQuery)
	return "no route http://me:p%40w-secret@" + r.Host + r.URL.String() + " (" + plain + ", me:p@w-secret, Basic bWU6cEB3LXNlY3JldA==): version 2024-06-01 is not supported"
}

func checkEcho(t *testing.T, name string, err error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: no error", name)
		return
	}
	for _, secret := range echoSecrets {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %s left in %v", name, secret, err)
		}
	}
	for _, kept := range []string{"no route", "alt=sse", "version 2024-06-01 is not supported"} {
		if !strings.Contains(err.Error(), kept) {
			t.Errorf("%s: %q gone from %v", name, kept, err)
		}
	}
}

// A server that shows the address it was called at does not put the address's
// credentials in an error, whatever the call and wherever it shows it.
func TestM110EchoedAddressScrubbed(t *testing.T) {
	status, format := 400, "%s"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		fmt.Fprintf(w, format, echoedAddress(r))
	}))
	defer s.Close()
	base := strings.Replace(s.URL, "http://", "http://me:p%40w-secret@", 1)
	ctx := context.Background()
	chatErr := func(provider, path string) error {
		made, err := New(Config{Provider: provider, Model: "m", URL: base + path + "?" + echoQuery, Key: "api-key-0"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = made.Chat(ctx, "prompt")
		return err
	}
	chats := map[string]string{"custom": "/v1", "openai": "/v1/responses", "claude": "/v1", "gemini": "/v1beta/models/g:streamGenerateContent"}
	for provider, path := range chats {
		checkEcho(t, provider+" refusal", chatErr(provider, path))
	}
	voyage := Voyage{URL: base + "/v1?" + echoQuery, Model: "v", Key: "api-key-0"}
	_, err := voyage.Embed(ctx, []string{"a"}, "query")
	checkEcho(t, "voyage", err)
	_, err = voyage.EmbedGroups(ctx, [][]string{{"a"}}, "query")
	checkEcho(t, "voyage groups", err)
	embedder, err := NewEmbedder(EmbedConfig{Provider: "custom", Model: "m", URL: base + "/v1?" + echoQuery})
	if err != nil {
		t.Fatal(err)
	}
	_, err = embedder.Embed(ctx, []string{"a"}, "query")
	checkEcho(t, "embedding", err)
	decider, err := NewDecider(DecisionConfig{Provider: "ollama", URL: base + "?" + echoQuery})
	if err != nil {
		t.Fatal(err)
	}
	_, err = decider.Ask(ctx, "state", []Question{{ID: "a"}})
	checkEcho(t, "decision", err)

	status = 200 // an answer that is none
	for provider, path := range chats {
		checkEcho(t, provider+" unreadable", chatErr(provider, path))
	}
	format = "data: {\"error\":{\"message\":\"%s\"}}\n\n"
	checkEcho(t, "gemini stream error", chatErr("gemini", chats["gemini"]))
}

func TestM110URLSecrets(t *testing.T) {
	for _, tc := range []struct{ address, text, want string }{
		{"https://x/v1", "plain", "plain"},
		// named as a key: any length
		{"https://x/v1?key=ab1", "bad ab1", "bad ***"},
		// a name that says nothing, and a value alone
		{"https://x/v1?k=longer-value", "bad longer-value", "bad ***"},
		{"https://x/v1?lone-secret", "bad lone-secret", "bad ***"},
		// short: only in its place in the address
		{"https://x/v1?n=a&on", "bad n at /v1?n=a&on", "bad n at /v1******"},
		// ordinary settings stay readable
		{"https://x/v1?region=us-central1&alt=sse", "us-central1 sse", "us-central1 sse"},
		// a user alone is the key; with a password only that is
		{"https://token-only@x/v1", "bad token-only", "bad ***"},
		{"https://me:pw-secret@x/v1", "me and pw-secret", "me and ***"},
		// a short password: only in its place in the address, and as the login
		{"https://me:pw@x/v1", "me and pw at https://me:pw@x/v1, Basic bWU6cHc=", "me and pw at https://***x/v1, Basic ***"},
		{"https://me:p%40@x/v1", "p@ at me:p%40@x and me:p@@x", "p@ at ***x and ***x"},
		{"https://ab@x/v1", "about https://ab@x/v1", "about https://***x/v1"},
		// as JSON writes it, and as an address does
		{"https://x/v1?key=a%22b%3Csecret", `bad "a\"b\u003csecret"`, `bad "***"`},
		{"https://x/v1?key=a+b-secret", "a b-secret a+b-secret a%20b-secret", "*** *** ***"},
		// a / as JSON may write it, with & escaped or not, and as typed
		{"https://x/v1?key=abc%2Fdef", `{"error":"abc\/def"} abc/def abc%2Fdef`, `{"error":"***"} *** ***`},
		{"https://x/v1?key=abc%2F%26def", `abc\/&def abc\/\u0026def`, "*** ***"},
		{"https://x/v1?key=abc/d%20ef", `\/v1?key=abc\/d%20ef`, `\/v1?key=***`},
		{"https://me:pw%3F%3Fsecret@x/v1", `Basic bWU6cHc\/P3NlY3JldA==`, "Basic ***"},
	} {
		if got := scrub(tc.text, urlSecrets(tc.address)...); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.address, got, tc.want)
		}
	}
}

// Secrets that overlap are masked whole, and a mask is not masked again.
func TestScrubOverlappingSecrets(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		secrets    []string
		want       string
	}{
		{"short one first", "token=sk-secret", []string{"=s", "sk-secret"}, "token***"},
		{"given the other way", "token=sk-secret", []string{"sk-secret", "=s"}, "token***"},
		{"one inside another", "a sk-secret b", []string{"secret", "sk-secret", "sk"}, "a *** b"},
		{"chain", "<abcdef>", []string{"abc", "cde", "ef"}, "<***>"},
		{"overlaps itself", "<ababa>", []string{"aba"}, "<***>"},
		{"touching", "<ab>", []string{"a", "b"}, "<******>"},
		{"star", `{"seen":"*","pin":"123456"}`, []string{"*", "*", "123456"}, `{"seen":"***","pin":"***"}`},
		{"korean", "열쇠=비밀값 끝", []string{"=비", "비밀값"}, "열쇠*** 끝"},
		{"nothing to mask", "text", []string{"", " ", "longer than the text"}, "text"},
		{"empty text", "", []string{"a"}, ""},
	} {
		if got := scrub(tc.text, tc.secrets...); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A long answer made of a one-letter secret takes little memory beyond the
// masked text: the places found are not kept.
func TestScrubDenseSecretMemory(t *testing.T) {
	const size = 1 << 20
	text := strings.Repeat("a", size)
	for _, tc := range []struct {
		name     string
		secrets  []string
		want     string
		maxAlloc uint64
	}{
		{"touching", []string{"a"}, strings.Repeat("***", size), 24 << 20},
		{"overlapping", []string{"a", "aa"}, "***", 64 << 10},
		{"overlapping, the other way", []string{"aa", "a"}, "***", 64 << 10},
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got := scrub(text, tc.secrets...)
		runtime.ReadMemStats(&after)
		if got != tc.want {
			t.Errorf("%s: %d bytes, want %d", tc.name, len(got), len(tc.want))
		}
		used := after.TotalAlloc - before.TotalAlloc
		t.Logf("%s: %d bytes allocated", tc.name, used)
		if used > tc.maxAlloc {
			t.Errorf("%s: %d bytes allocated, at most %d", tc.name, used, tc.maxAlloc)
		}
	}
}

// A server may write a key into its JSON with & escaped or as it is.
func TestM110JSONEchoScrubbed(t *testing.T) {
	var body string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, body)
	}))
	defer s.Close()
	for _, provider := range []string{"custom", "ollama"} {
		made, err := New(Config{Provider: provider, Model: "m", URL: s.URL + "?key=abc%22%26def", Key: "api-key-0"})
		if err != nil {
			t.Fatal(err)
		}
		for _, body = range []string{`{"error":"abc\"&def"}`, `{"error":"abc\"\u0026def"}`} {
			_, err := made.Chat(context.Background(), "prompt")
			if err == nil || !strings.Contains(err.Error(), "***") || strings.Contains(err.Error(), "abc") || strings.Contains(err.Error(), "def") {
				t.Errorf("%s %s: %v", provider, body, err)
			}
		}
	}
}

// A server may write a key's / into its JSON as \/.
func TestM110JSONSolidusEchoScrubbed(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `{"error":"abc\/def"}`)
	}))
	defer s.Close()
	for _, provider := range []string{"custom", "ollama"} {
		made, err := New(Config{Provider: provider, Model: "m", URL: s.URL + "?key=abc%2Fdef", Key: "api-key-0"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = made.Chat(context.Background(), "prompt")
		if err == nil || !strings.Contains(err.Error(), "***") || strings.Contains(err.Error(), "abc") || strings.Contains(err.Error(), "def") {
			t.Errorf("%s: %v", provider, err)
		}
	}
}

// Ollama's errors are without the address's credentials too.
func TestM110OllamaEchoScrubbed(t *testing.T) {
	var format string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		fmt.Fprintf(w, format, echoedAddress(r))
	}))
	defer s.Close()
	o := Ollama{URL: strings.Replace(s.URL, "http://", "http://me:p%40w-secret@", 1) + "?" + echoQuery, Model: "m"}
	for _, format = range []string{"%s", `{"error":"%s"}`, `{"message":{"content":"%s"}}`} {
		_, err := o.Chat(context.Background(), "prompt")
		checkEcho(t, "ollama "+format, err)
	}
}

// A streamed answer is whole only with its finishReason: one cut between two
// events reads well but is not all of it. One plain object is no stream.
func TestM110GeminiStreamNeedsFinish(t *testing.T) {
	const (
		one   = `{"candidates":[{"content":{"parts":[{"text":"hel"}]}}]}`
		two   = `{"candidates":[{"content":{"parts":[{"text":"lo"}]}}],"usageMetadata":{"candidatesTokenCount":5}}`
		empty = `{"candidates":[{"content":{"parts":[{"text":"lo"}]},"finishReason":""}]}`
		stop  = `{"candidates":[{"content":{"parts":[{"text":"lo"}]},"finishReason":"STOP"}]}`
		last  = `{"candidates":[{"finishReason":"MAX_TOKENS"}]}`
		block = `{"promptFeedback":{"blockReason":"SAFETY"}}`
	)
	var raw string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, raw) }))
	defer s.Close()
	c := Config{Provider: "gemini", Model: "g", URL: s.URL + "/v1beta/models/g:streamGenerateContent?alt=sse", Key: "g-key"}
	made, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"sse":           "data: " + one + "\n\ndata: " + two + "\n\n",
		"one event":     "data: " + one + "\n\n",
		"empty finish":  "data: " + one + "\n\ndata: " + empty + "\n\n",
		"array":         "[" + one + "," + two + "]",
		"objects":       one + "\n" + two,
		"other's reach": "data: " + one + "\n\ndata: {\"candidates\":[{\"index\":1,\"finishReason\":\"STOP\"}]}\n\n",
	} {
		raw = body
		r, err := made.Chat(context.Background(), "prompt")
		if err == nil || r.Content != "" || !strings.Contains(err.Error(), "finishReason") {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
	for name, tc := range map[string]struct{ body, want string }{
		"sse":        {"data: " + one + "\n\ndata: " + stop + "\n\n", "hello"},
		"finish own": {"data: " + one + "\n\ndata: " + last + "\n\n", "hel"},
		"array":      {"[" + one + "," + stop + "]", "hello"},
		"plain":      {one, "hel"},
	} {
		raw = tc.body
		if r, err := made.Chat(context.Background(), "prompt"); err != nil || r.Content != tc.want {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
	raw = "data: " + block + "\n\n" // refused before any text: the reason is shown as before
	if _, err := made.Chat(context.Background(), "prompt"); err == nil || !strings.Contains(err.Error(), `"blockReason":"SAFETY"`) {
		t.Errorf("blocked: %v", err)
	}
}

func TestM110Capability(t *testing.T) {
	c := Describe("openai", "gpt-5", "")
	if c.Transport != "chat" || c.Endpoint != "" || !c.Batch.Supported || c.Batch.Format != "openai" || c.Batch.Note == "" || len(c.Tiers) != 3 {
		t.Errorf("openai %+v", c)
	}
	for _, tier := range c.Tiers {
		if tier.Note == "" || tier.Deprecated || tier.PaidStandard != (tier.ID == "standard") {
			t.Errorf("tier %+v", tier)
		}
	}
	if own := Describe("openai", "gpt-5", "https://api.openai.com/v1/"); own.Endpoint != "" || !own.Batch.Supported {
		t.Errorf("the provider's own address is no custom one: %+v", own)
	}
	if other := Describe("openai", "gpt-5", "https://x/v1"); other.Endpoint == "" || other.Batch.Supported {
		t.Errorf("another server's batch is not known: %+v", other)
	}
	if bad := Describe("custom", "m", "x/v1"); bad.Endpoint != "" || bad.EndpointGuide != unreadableAddress {
		t.Errorf("unreadable address: %+v", bad)
	}
	for id, transport := range map[string]string{"claude": "claude", "gemini": "gemini", "vertex": "vertex", "ollama": "ollama", "custom": "chat", HostProviderID: "host", "nope": ""} {
		c := Describe(id, "", "")
		if c.Transport != transport || c.Tiers == nil {
			t.Errorf("%s: %+v", id, c)
		}
		if c.Batch.Supported != (id == "claude" || id == "gemini") {
			t.Errorf("%s batch: %+v", id, c.Batch)
		}
	}
	raw, err := json.Marshal(Describe("claude", "m", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"transport":`, `"endpoint":""`, `"endpoint_guide":`, `"tiers":[]`, `"batch":{"supported":true`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("%s not in %s", key, raw)
		}
	}
	if e := DescribeEmbedding("voyageai", "voyage-context-4", "https://x/v1?k=v"); e.Transport != "embedding" || e.Endpoint != "https://x/v1/contextualizedembeddings?k=***" || e.Tiers == nil {
		t.Errorf("embedding %+v", e)
	}
	if d := DescribeDecision("gemini", "https://x/v1beta"); d.Transport != "decision" || d.Endpoint != "https://x/v1beta/decisions" || d.Tiers == nil {
		t.Errorf("decision %+v", d)
	}
}

// A tier marked as ending is still sent, and an unset fallback still falls
// back once: the mark only advises.
func TestM110DeprecatedFlexIsStillUsed(t *testing.T) {
	tierEnds["openai/flex"] = "2099년에 끝납니다."
	t.Cleanup(func() { delete(tierEnds, "openai/flex") })
	var marked bool
	for _, tier := range Describe("openai", "gpt-5", "").Tiers {
		if tier.ID == "flex" {
			marked = tier.Deprecated && strings.HasPrefix(tier.Note, "2099년에 끝납니다.")
		} else if tier.Deprecated {
			t.Errorf("%s marked too", tier.ID)
		}
	}
	if !marked {
		t.Error("flex is not marked")
	}
	var tiers []any
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		tiers = append(tiers, body["service_tier"])
		if len(tiers) == 1 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer s.Close()
	r := chat(t, Config{Provider: "openai", Model: "m", URL: s.URL, Key: "k", Options: Options{ServiceTier: "flex"}})
	if r.Content != "ok" || len(tiers) != 2 || tiers[0] != "flex" || tiers[1] != nil {
		t.Errorf("tiers %v answer %+v", tiers, r)
	}
}
