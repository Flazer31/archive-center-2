package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestSplitCachePrefix(t *testing.T) {
	const prefix = "fixed 지시\n"
	for _, hint := range []string{"", "other", prefix + "tail", prefix + "tail longer"} {
		if _, _, ok := splitCachePrefix(WithCachePrefix(t.Context(), hint), prefix+"tail"); ok {
			t.Fatalf("unexpected split for %q", hint)
		}
	}
	ctx := WithCachePrefix(WithSession(t.Context(), "session"), prefix)
	if p, s, ok := splitCachePrefix(ctx, prefix+"tail"); !ok || p != prefix || s != "tail" || SessionOf(ctx) != "session" {
		t.Fatalf("split = %q, %q, %v", p, s, ok)
	}
	if CachePrefixOf(t.Context()) != "" {
		t.Fatal("unhinted context has prefix")
	}
}

func TestClaudeCachePrefixWire(t *testing.T) {
	const prefix = "fixed 지시\n"
	const suffix = "\nKNOWN:\nold\nTHIS TURN (T2):\nnew\n"
	const prompt = prefix + suffix
	for _, tc := range []struct {
		name, mode, hint, extra string
		split                   bool
	}{
		{name: "5m", mode: "ephemeral_5m", hint: prefix, split: true},
		{name: "1h", mode: "ephemeral_1h", hint: prefix, split: true},
		{name: "off", mode: "off", hint: prefix},
		{name: "unset", hint: prefix},
		{name: "unsplit 5m", mode: "ephemeral_5m"},
		{name: "unsplit 1h", mode: "ephemeral_1h"},
		{name: "mismatch", mode: "ephemeral_5m", hint: "other"},
		{name: "empty suffix", mode: "ephemeral_1h", hint: prompt},
		{name: "extra body automatic cache", mode: "ephemeral_5m", hint: prefix, extra: `{"cache_control":{"type":"ephemeral","ttl":"1h"}}`, split: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}]}`)
			}))
			defer s.Close()
			timeout := int64(10000)
			c, err := New(Config{Provider: "claude", Model: "claude-sonnet-4-6", URL: s.URL, Key: "synthetic", Options: Options{TimeoutMS: &timeout, ClaudePromptCache: tc.mode, ExtraBodyJSON: tc.extra}})
			if err != nil {
				t.Fatal(err)
			}
			// Exercise timedChat and the LLMGate together on every request.
			c = WrapChat(c, NewLLMGate(), PriorityBackground)
			ctx := t.Context()
			if tc.hint != "" {
				ctx = WithCachePrefix(ctx, tc.hint)
			}
			if _, err := c.Chat(ctx, prompt); err != nil {
				t.Fatal(err)
			}
			var cc any
			switch tc.mode {
			case "ephemeral_5m":
				cc = map[string]any{"type": "ephemeral"}
			case "ephemeral_1h":
				cc = map[string]any{"type": "ephemeral", "ttl": "1h"}
			}
			var content any = prompt
			if tc.split {
				content = []any{map[string]any{"type": "text", "text": prefix, "cache_control": cc}, map[string]any{"type": "text", "text": suffix}}
			}
			// Only an explicit reusable prefix is cached: the root never is.
			cc = nil
			want := []any{map[string]any{"role": "user", "content": content}}
			if !reflect.DeepEqual(body["messages"], want) || !reflect.DeepEqual(body["cache_control"], cc) || body["system"] != nil {
				t.Fatalf("wire messages = %#v, root cache = %#v", body["messages"], body["cache_control"])
			}
			if tc.split {
				blocks := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
				if blocks[0].(map[string]any)["text"].(string)+blocks[1].(map[string]any)["text"].(string) != prompt {
					t.Fatal("split changed prompt bytes")
				}
				if _, exists := body["cache_control"]; exists {
					t.Fatal("root cache_control present")
				}
			}
		})
	}
}

// 2.2 C4: only Gemini, only when asked to, and then also for a request with a
// reusable prefix.
func TestGeminiCacheWriteOptOutWire(t *testing.T) {
	off := map[string]any{"mode": "off"}
	for _, tc := range []struct {
		name, provider, hint, extra string
		optOut                      bool
		want                        any
	}{
		{name: "default", provider: "gemini"},
		{name: "single shot", provider: "gemini", optOut: true, want: off},
		{name: "reusable prefix", provider: "gemini", optOut: true, hint: "fixed", want: off},
		{name: "reusable prefix, default", provider: "gemini", hint: "fixed"},
		{name: "reusable prefix, own extra body", provider: "gemini", optOut: true, hint: "fixed", extra: `{"cache_control":{"mode":"auto"}}`, want: map[string]any{"mode": "auto"}},
		{name: "own extra body", provider: "gemini", optOut: true, extra: `{"cache_control":{"mode":"auto"}}`, want: map[string]any{"mode": "auto"}},
		{name: "claude", provider: "claude", optOut: true},
		{name: "openai", provider: "openai", optOut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"choices":[{"message":{"content":"ok"}}],"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`)
			}))
			defer s.Close()
			c, err := New(Config{Provider: tc.provider, Model: "test", URL: s.URL, Key: "synthetic", Options: Options{GeminiCacheWriteOptOut: tc.optOut, ExtraBodyJSON: tc.extra}})
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if tc.hint != "" {
				ctx = WithCachePrefix(ctx, tc.hint)
			}
			if _, err := c.Chat(ctx, "fixed prompt"); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(body["cache_control"], tc.want) {
				t.Fatalf("cache_control = %#v, want %#v", body["cache_control"], tc.want)
			}
		})
	}
	// Vertex AI sends the same request; other transports are left alone
	for transport, want := range map[string]any{"gemini": off, "chat": nil} {
		body := map[string]any{}
		geminiCacheOptOut(Config{Provider: "vertex", Options: Options{GeminiCacheWriteOptOut: true}}, transport, body)
		if !reflect.DeepEqual(body["cache_control"], want) {
			t.Fatalf("vertex %s: %#v", transport, body)
		}
	}
}

func TestCacheUsageWire(t *testing.T) {
	const prompt = "fixed 지시\nKNOWN: dynamic"
	for _, tc := range []struct {
		name, provider, path, answer, usage, zero, missing string
		write                                              bool
		input                                              map[string]any
	}{
		{"claude", "claude", "", `"content":[{"type":"text","text":"ok"}]`, `"usage":{"cache_read_input_tokens":42,"cache_creation_input_tokens":17}`, `"usage":{"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`, `"usage":{}`, true, nil},
		{"chat", "openai", "", `"choices":[{"message":{"content":"ok"}}]`, `"usage":{"prompt_tokens_details":{"cached_tokens":42}}`, `"usage":{"prompt_tokens_details":{"cached_tokens":0}}`, `"usage":{"prompt_tokens_details":{}}`, false, map[string]any{"messages": []any{map[string]any{"role": "user", "content": prompt}}}},
		{"responses", "openai", "/responses", `"output":[{"content":[{"type":"output_text","text":"ok"}]}]`, `"usage":{"input_tokens_details":{"cached_tokens":42}}`, `"usage":{"input_tokens_details":{"cached_tokens":0}}`, `"usage":{"input_tokens_details":null}`, false, map[string]any{"input": prompt}},
		{"gemini", "gemini", "", `"candidates":[{"content":{"parts":[{"text":"ok"}]}}]`, `"usageMetadata":{"cachedContentTokenCount":42}`, `"usageMetadata":{"cachedContentTokenCount":0}`, `"usageMetadata":{}`, false, map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": prompt}}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, usage := range []struct {
				name, wire  string
				read, write *int
			}{
				{"present", tc.usage, cacheTestInt(42), cacheTestInt(17)},
				{"zero", tc.zero, cacheTestInt(0), cacheTestInt(0)},
				{"missing", tc.missing, nil, nil},
				{"omitted usage", "", nil, nil},
			} {
				t.Run(usage.name, func(t *testing.T) {
					s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var body map[string]any
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
							t.Error(err)
						}
						for key, want := range tc.input {
							if !reflect.DeepEqual(body[key], want) {
								t.Errorf("%s = %#v, want %#v", key, body[key], want)
							}
						}
						if usage.wire == "" {
							fmt.Fprintf(w, "{%s}", tc.answer)
						} else {
							fmt.Fprintf(w, "{%s,%s}", tc.answer, usage.wire)
						}
					}))
					defer s.Close()
					c, err := New(Config{Provider: tc.provider, Model: "test", URL: s.URL + tc.path, Key: "synthetic", Options: Options{ClaudePromptCache: "ephemeral_5m"}})
					if err != nil {
						t.Fatal(err)
					}
					got, err := c.Chat(WithCachePrefix(context.Background(), "fixed 지시"), prompt)
					if err != nil {
						t.Fatal(err)
					}
					wantWrite := usage.write
					if !tc.write {
						wantWrite = nil
					}
					if got.Content != "ok" || got.CacheReadTokens != tokenValue(usage.read) || !reflect.DeepEqual(got.CacheReadTokenCount, usage.read) || got.CacheWriteTokens != tokenValue(wantWrite) || !reflect.DeepEqual(got.CacheWriteTokenCount, wantWrite) {
						t.Fatalf("usage = %+v", got)
					}
				})
			}
		})
	}
}

func cacheTestInt(n int) *int { return &n }
