package provider

import "testing"

// Every way to type one address gives the same endpoint; another path, host,
// project or model in the address does not.
func TestResolvedChatEndpoint(t *testing.T) {
	const (
		watt   = "https://api.neuralwatt.com/v1/chat/completions"
		claude = "https://api.anthropic.com/v1/messages"
		gemini = "https://generativelanguage.googleapis.com/v1beta/models/g:generateContent"
		vertex = "https://aiplatform.googleapis.com/v1/projects/p1/locations/global/publishers/google/models/g:generateContent"
		native = "http://127.0.0.1:11434/api/chat"
		compat = "http://127.0.0.1:11434/v1/chat/completions"
	)
	for _, tc := range []struct{ id, model, address, key, want string }{
		{"neuralwatt", "m", "", "", watt},
		{"neuralwatt", "m", "https://api.neuralwatt.com/v1", "", watt},
		{"neuralwatt", "m", " HTTPS://API.NEURALWATT.COM:443/v1/ ", "", watt},
		{"neuralwatt", "m", watt + "/", "", watt},
		{"custom", "m", watt, "", watt},
		{"openai-compat", "m", watt + "#x", "", watt},
		{"custom", "m", "http://X:80/v1", "", "http://x/v1/chat/completions"},
		{"custom", "m", "http://x:443/v1", "", "http://x:443/v1/chat/completions"},
		{"custom", "m", "https://x/Proxy/v1?a=B", "", "https://x/Proxy/v1/chat/completions?a=B"},
		{"custom", "m", "https://x/v1/responses/", "", "https://x/v1/responses"},
		{"custom", "glm-5", "https://x/api/paas/v4", "", "https://x/api/paas/v4/chat/completions"},
		{"claude", "m", "", "", claude},
		{"claude", "m", "https://api.anthropic.com", "", claude},
		{"claude", "m", claude, "", claude},
		{"ollama", "m", "http://127.0.0.1:11434", "", native},
		{"ollama", "m", native, "", native},
		{"ollama", "m", "http://127.0.0.1:11434/v1", "", compat},
		{"ollama", "m", compat, "", compat},
		{"gemini", "g", "", "", gemini},
		{"gemini", " g ", "", "", gemini},
		{"gemini", "g", gemini, "", gemini},
		{"gemini", "h", "", "", "https://generativelanguage.googleapis.com/v1beta/models/h:generateContent"},
		{"vertex", "g", "", `{"project_id":"p1"}`, vertex},
		{"vertex", "g", vertex, "", vertex},
		{"vertex", "g", "", `{"project_id":"p2"}`, "https://aiplatform.googleapis.com/v1/projects/p2/locations/global/publishers/google/models/g:generateContent"},
		{"opencode", "claude-x", "", "", "https://opencode.ai/zen/v1/messages"},
		{"opencode", "gpt-5", "https://opencode.ai/zen/v1/responses", "", "https://opencode.ai/zen/v1/responses"},
		{"opencode-go", "kimi", "", "", "https://opencode.ai/zen/go/v1/chat/completions"},
		{HostProviderID, "otherAx", "https://x/v1", "", ""},
		{"unknown", "m", "https://x/v1", "", ""},
		{"", "m", "https://x/v1", "", ""},
		{"custom", "m", " ", "", ""},
	} {
		if got := ResolvedChatEndpoint(Config{Provider: tc.id, Model: tc.model, URL: tc.address, Key: tc.key}); got != tc.want {
			t.Errorf("%s %q %q: %s, want %s", tc.id, tc.model, tc.address, got, tc.want)
		}
	}
}

// Spaces around the model's name change neither the transport nor the
// address: the connection New makes is the one ResolvedChatEndpoint tells.
func TestResolvedChatEndpointIsTheOneCalled(t *testing.T) {
	const want = "https://opencode.ai/zen/v1/responses"
	for _, model := range []string{"gpt-5", " gpt-5 "} {
		c := Config{Provider: "opencode", Model: model, Key: "k"}
		if got := ResolvedChatEndpoint(c); got != want {
			t.Errorf("%q resolved to %s, want %s", model, got, want)
		}
		chat, err := New(c)
		if err != nil {
			t.Fatal(err)
		}
		r, ok := chat.(responsesChat)
		if !ok {
			t.Fatalf("%q is called through %T, want responsesChat", model, chat)
		}
		if r.endpoint != want || r.c.Model != "gpt-5" {
			t.Errorf("%q calls %s with model %q, want %s with gpt-5", model, r.endpoint, r.c.Model, want)
		}
	}
}
