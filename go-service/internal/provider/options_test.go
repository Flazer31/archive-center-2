package provider

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func u5ptr[T any](v T) *T { return &v }

// Exercise the actual public constructor and HTTP transports, with a local
// server returning each provider's envelope. No real provider is called.
func TestFlexSingleShot(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		fallback *bool
		calls    int32
		success  bool
	}{
		{"unsupported", 400, "service_tier flex is unsupported", nil, 2, true},
		{"content", 400, "invalid content", nil, 1, false},
		{"structured content", 400, `{"error":{"param":"messages","message":"invalid content about flex service tier"}}`, nil, 1, false},
		{"limited", 429, "capacity", nil, 2, true},
		{"rate limit", 429, `{"error":{"code":"rate_limit_exceeded"}}`, nil, 2, true},
		{"flex unavailable", 429, "Flex unavailable, please try again", nil, 2, true},
		{"quota", 429, `{"error":{"code":"insufficient_quota","message":"Rate limit reached. Check your plan and billing details."}}`, nil, 1, false},
		{"billing", 429, "capacity blocked by billing limit", nil, 1, false},
		{"credits", 429, "account has no credits remaining", nil, 1, false},
		{"plan limit", 429, "rate limit: account plan limit reached", nil, 1, false},
		{"unknown 429", 429, "unexpected error", nil, 1, false},
		{"unavailable", 503, "capacity", nil, 2, true},
		{"503 insufficient capacity", 503, `{"error":{"message":"insufficient capacity, try again"}}`, nil, 2, true},
		{"503 insufficient capacity raw", 503, "insufficient capacity", nil, 2, true},
		{"503 monthly budget exhausted", 503, `{"error":{"message":"monthly budget exhausted"}}`, nil, 1, false},
		{"503 access denied code", 503, `{"error":{"code":"access_denied","message":"Request rejected"}}`, nil, 1, false},
		{"503 exceeded your quota", 503, `{"error":{"message":"you have exceeded your quota"}}`, nil, 1, false},
		{"503 word boundaries", 503, `{"error":{"code":"capacity_planning","message":"accreditation service unavailable"}}`, nil, 2, true},
		{"503_camel_quota_exceeded", 503, `{"error":{"code":"QuotaExceeded","message":"Request rejected"}}`, nil, 1, false},
		{"503_camel_billing_disabled", 503, `{"error":{"code":"BillingDisabled","message":"Request rejected"}}`, nil, 1, false},
		{"503_camel_api_key_invalid", 503, `{"error":{"code":"APIKeyInvalid","message":"Request rejected"}}`, nil, 1, false},
		{"503_camel_capacity_planning", 503, `{"error":{"code":"CapacityPlanning","message":"accreditation check"}}`, nil, 2, true},
		{"503 spend limit", 503, `{"error":{"type":"spend-limit","message":"Request rejected"}}`, nil, 1, false},
		{"503 billing", 503, "capacity blocked by billing limit", nil, 1, false},
		{"503 spending limit", 503, `{"error":{"code":"spending_limit_exceeded"}}`, nil, 1, false},
		{"503 monthly budget", 503, `{"error":{"code":"monthly_budget_exceeded"}}`, nil, 1, false},
		{"503 quota", 503, `{"error":{"code":"insufficient_quota"}}`, nil, 1, false},
		{"503 credits", 503, "account has no credits remaining", nil, 1, false},
		{"503 balance", 503, "insufficient balance", nil, 1, false},
		{"disabled", 429, "capacity", u5ptr(false), 1, false},
		{"auth", 401, "invalid service_tier flex", nil, 1, false},
		{"forbidden", 403, "invalid service_tier flex", nil, 1, false},
		{"second failure", 429, "rate limit on both tiers", nil, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				call := calls.Add(1)
				if call == 1 && body["service_tier"] != "flex" || call > 1 && body["service_tier"] != nil {
					t.Error("unexpected tier", body["service_tier"])
				}
				if call == 1 || !tc.success {
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.body)
					return
				}
				fmt.Fprint(w, `{"choices":[{"message":{"content":"standard"}}]}`)
			}))
			defer s.Close()
			c, err := New(Config{Provider: "openai", Model: "test", URL: s.URL, Key: "synthetic",
				Options: Options{ServiceTier: "flex", FlexFallbackStandard: tc.fallback}})
			if err != nil {
				t.Fatal(err)
			}
			r, err := c.Chat(context.Background(), "fixture")
			if calls.Load() != tc.calls || tc.success && (err != nil || r.Content != "standard") || !tc.success && err == nil {
				t.Fatalf("calls=%d result=%+v err=%v", calls.Load(), r, err)
			}
		})
	}
}

func TestFlexDeadlineReserve(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		switch calls.Add(1) {
		case 1:
			if body["service_tier"] != "flex" {
				t.Error("first attempt did not use flex")
			}
			<-release
		case 2:
			if body["service_tier"] != nil {
				t.Error("standard attempt retained flex")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
		}
	}))
	defer s.Close()
	defer close(release)
	c, err := New(Config{Provider: "custom", Model: "test", URL: s.URL,
		Options: Options{ServiceTier: "flex", TimeoutMS: u5ptr(int64(800))}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := c.Chat(context.Background(), "fixture")
	if err != nil || result.Content != "ok" || calls.Load() != 2 {
		t.Fatalf("deadline reserve: %+v %v calls=%d", result, err, calls.Load())
	}
}

func TestServiceTierNativeAndUnsupported(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	sa, _ := json.Marshal(serviceAccount{ClientEmail: "test@local", PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	var tokens atomic.Int32
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"access_token":"fixture-%d","expires_in":3600,"token":"fixture"}`, tokens.Add(1))
	}))
	defer token.Close()
	oldVertex, oldCopilot := vertexTokenURL, copilotTokenURL
	vertexTokenURL, copilotTokenURL = token.URL, token.URL
	t.Cleanup(func() { vertexTokenURL, copilotTokenURL = oldVertex, oldCopilot })
	for _, tc := range []struct{ id, kind, answer string }{
		{"gemini", "gemini", `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`},
		{"vertex", "vertex", `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`},
		{"openai", "openai", `{"choices":[{"message":{"content":"ok"}}]}`},
		{"llmgateway", "openai", `{"choices":[{"message":{"content":"ok"}}]}`},
		{"vercel", "openai", `{"choices":[{"message":{"content":"ok"}}]}`},
		{"nanogpt", "openai", `{"choices":[{"message":{"content":"ok"}}]}`},
		{"openrouter", "", `{"choices":[{"message":{"content":"ok"}}]}`},
		{"claude", "", `{"content":[{"type":"text","text":"ok"}]}`},
		{"ollama", "", `{"message":{"content":"ok"}}`},
		{"copilot", "", `{"choices":[{"message":{"content":"ok"}}]}`},
	} {
		for _, tier := range []string{"flex", "priority", "standard"} {
			t.Run(tc.id+"/"+tier, func(t *testing.T) {
				if got := ServiceTierSupport(tc.id); got != tc.kind {
					t.Fatalf("support = %q, want %q", got, tc.kind)
				}
				var calls atomic.Int32
				s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]any
					json.NewDecoder(r.Body).Decode(&body)
					call := calls.Add(1)
					wantOA, wantGemini, wantVertex, wantType := "", "", "", ""
					if call == 1 {
						switch tc.kind {
						case "openai":
							wantOA = tier
							if tier == "standard" {
								wantOA = "default"
							}
						case "gemini":
							if tier != "standard" {
								wantGemini = tier
							}
						case "vertex":
							if tier != "standard" {
								wantVertex, wantType = tier, "shared"
							}
						}
					}
					oa, _ := body["service_tier"].(string)
					gemini, _ := body["serviceTier"].(string)
					if oa != wantOA || gemini != wantGemini || r.Header.Get(vertexSharedRequestType) != wantVertex || r.Header.Get(vertexRequestType) != wantType {
						t.Errorf("wrong wire format: OpenAI=%q Gemini=%q Vertex=%q/%q", oa, gemini, r.Header.Get(vertexRequestType), r.Header.Get(vertexSharedRequestType))
					}
					if call == 1 && tier == "flex" && tc.kind != "" {
						w.WriteHeader(429)
						fmt.Fprint(w, "transient capacity")
						return
					}
					fmt.Fprint(w, tc.answer)
				}))
				defer s.Close()
				key := "synthetic"
				if tc.id == "vertex" {
					key = string(sa)
				}
				c, err := New(Config{Provider: tc.id, Model: "test", URL: s.URL, Key: key, Options: Options{
					ServiceTier: tier, ExtraBodyJSON: `{"service_tier":"ignored","serviceTier":"ignored"}`,
					ExtraHeadersJSON: `{"x-vertex-ai-llm-shared-request-type":"ignored"}`,
				}})
				if err != nil {
					t.Fatal(err)
				}
				result, err := c.Chat(context.Background(), "fixture")
				want := int32(1)
				if tier == "flex" && tc.kind != "" {
					want = 2
				}
				if err != nil || result.Content != "ok" || calls.Load() != want {
					t.Fatalf("result=%+v err=%v calls=%d", result, err, calls.Load())
				}
			})
		}
	}
	for _, id := range []string{"risuai_host", "anthropic"} {
		if SupportsServiceTier(id) {
			t.Errorf("unsupported tier advertised for %q", id)
		}
	}
	for _, tc := range []struct {
		name     string
		tier     string
		header   string
		statuses []int
	}{
		{"flex_unauthorized", "flex", "flex", []int{401}},
		{"standard_refresh_succeeds", "standard", "", []int{401, 200}},
		{"priority_refreshed_token_refused", "priority", "priority", []int{401, 401}},
		{"flex_forbidden", "flex", "flex", []int{403}},
	} {
		t.Run("vertex/"+tc.name, func(t *testing.T) {
			before := tokens.Load()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := calls.Add(1)
				if call > int32(len(tc.statuses)) {
					t.Error("extra request after authorization failure")
					w.WriteHeader(500)
					return
				}
				if r.Header.Get(vertexSharedRequestType) != tc.header || r.Header.Get("Authorization") != fmt.Sprintf("Bearer fixture-%d", before+call) {
					t.Errorf("call %d did not use the expected tier and token", call)
				}
				status := tc.statuses[call-1]
				w.WriteHeader(status)
				if status == 200 {
					fmt.Fprint(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`)
				} else {
					fmt.Fprint(w, "transient capacity")
				}
			}))
			defer server.Close()
			c, err := New(Config{Provider: "vertex", Model: "test", URL: server.URL, Key: string(sa), Options: Options{ServiceTier: tc.tier}})
			if err != nil {
				t.Fatal(err)
			}
			result, err := c.Chat(t.Context(), "fixture")
			want := int32(len(tc.statuses))
			success := tc.statuses[want-1] == 200
			if calls.Load() != want || tokens.Load()-before != want || (err == nil) != success || success && result.Content != "ok" {
				t.Fatalf("calls=%d tokens=%d result=%+v err=%v", calls.Load(), tokens.Load()-before, result, err)
			}
			if tc.statuses[want-1] == http.StatusUnauthorized {
				v := c.(*vertexChat)
				if !strings.Contains(err.Error(), "401") || v.token != "" || !v.until.IsZero() {
					t.Fatalf("401 must be returned and the cached token cleared: err=%v cached=%t", err, v.token != "" || !v.until.IsZero())
				}
			}
		})
	}
}

func TestU5AdvancedRequests(t *testing.T) {
	for _, tc := range []struct{ name, provider, model, path, nested, tokenKey, answer string }{
		{"chat", "custom", "plain", "/v1", "", "max_tokens", `{"choices":[{"message":{"content":"ok"}}]}`},
		{"responses", "custom", "gpt-5", "/responses", "", "max_output_tokens", `{"output":[{"content":[{"type":"output_text","text":"ok"}]}]}`},
		{"claude", "claude", "claude-4-6", "", "", "max_tokens", `{"content":[{"type":"text","text":"ok"}]}`},
		{"gemini", "gemini", "gemini-3", "", "generationConfig", "maxOutputTokens", `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`},
		{"ollama", "ollama", "plain", "", "options", "num_predict", `{"message":{"content":"ok"}}`},
		{"ollama_chat", "ollama", "plain", "/v1", "", "max_tokens", `{"choices":[{"message":{"content":"ok"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			var header http.Header
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = nil
				json.NewDecoder(r.Body).Decode(&got)
				header = r.Header.Clone()
				w.Write([]byte(tc.answer))
			}))
			defer srv.Close()
			cfg := Config{Provider: tc.provider, Model: tc.model, URL: srv.URL + tc.path, Key: "synthetic-only", Options: Options{
				Temperature: u5ptr(0.0), MaxTokens: u5ptr(1234), ExtraHeadersJSON: `{"X-U5":"sent","X-Count":7,"Authorization":"blocked"}`,
				ExtraBodyJSON: `{"top_p":0.8,"model":"blocked","messages":[],"contents":[]}`, ServiceTier: "standard", ClaudePromptCache: "ephemeral_1h",
			}}
			call := func(c Config) {
				p, err := New(c)
				if err != nil {
					t.Fatal(err)
				}
				if r, err := p.Chat(context.Background(), "instruction and source"); err != nil || r.Content != "ok" {
					t.Fatalf("call: %v %v", r, err)
				}
			}
			call(cfg)
			values := got
			if tc.nested != "" {
				values = got[tc.nested].(map[string]any)
			}
			if values["temperature"] != float64(0) || values[tc.tokenKey] != float64(1234) || got["top_p"] != 0.8 || header.Get("X-U5") != "sent" || header.Get("X-Count") != "7" {
				t.Fatalf("overrides did not reach %s", tc.name)
			}
			if got["model"] == "blocked" || header.Get("Authorization") == "blocked" {
				t.Fatal("protected AC1 field overwritten")
			}
			if ServiceTierSupport(tc.provider) == "openai" {
				if got["service_tier"] != "default" {
					t.Fatal("standard tier mapping")
				}
			} else if got["service_tier"] != nil {
				t.Fatal("tier on another transport")
			}
			if tc.provider == "claude" {
				cache, _ := got["cache_control"].(map[string]any)
				if cache["ttl"] != "1h" {
					t.Fatal("Claude cache")
				}
			} else if got["cache_control"] != nil {
				t.Fatal("cache on another provider")
			}
			// Removing all overrides recovers exactly the pre-U5 request body.
			cfg.Options = Options{}
			call(cfg)
			baseline := got
			if header.Get("X-U5") != "" || got["top_p"] != nil || got["service_tier"] != nil || got["cache_control"] != nil {
				t.Fatal("cleared setting persisted")
			}
			cfg.Options = Options{ExtraHeadersJSON: "  ", ExtraBodyJSON: "{}"}
			call(cfg)
			if !reflect.DeepEqual(got, baseline) {
				t.Fatal("empty overrides changed default request")
			}
		})
	}
}

func TestU5OptionsReasoningAndMerge(t *testing.T) {
	for _, tc := range []struct {
		provider, model, path, reasoning, key string
		maxTokens                             int
	}{
		{"openai", "gpt-5", "/v1", "high", "max_completion_tokens", 48000},
		{"openai", "o3", "/v1", "high", "max_completion_tokens", 48000},
		{"openrouter", "gpt-5", "/v1", "high", "max_tokens", 48000},
		{"custom", "gpt-5", "/responses", "high", "max_output_tokens", 48000},
		{"claude", "claude-sonnet-4-6", "", "high", "max_tokens", 48000},
		{"claude", "claude-sonnet-4-5", "", "high", "max_tokens", 48000},
	} {
		t.Run(tc.provider+tc.path+tc.model, func(t *testing.T) {
			var body map[string]any
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				json.NewDecoder(r.Body).Decode(&body)
				w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"output":[],"content":[]}`))
			}))
			defer s.Close()
			c, err := New(Config{Provider: tc.provider, Model: tc.model, URL: s.URL + tc.path, Key: "fake", Reasoning: tc.reasoning, Options: Options{MaxTokens: u5ptr(48000), Temperature: u5ptr(0.4)}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = c.Chat(context.Background(), "test"); err != nil {
				t.Fatal(err)
			}
			if body[tc.key] != float64(tc.maxTokens) || body["temperature"] != nil {
				t.Fatal("AC1 reasoning sampling/token mapping")
			}
		})
	}
	var body map[string]any
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
	}))
	defer s.Close()
	c, _ := New(Config{Provider: "gemini", Model: "gemini-3", URL: s.URL, Key: "fake", Reasoning: "high", Options: Options{Temperature: u5ptr(0.2), ExtraBodyJSON: `{"generationConfig":{"topP":0.7}}`}})
	c.Chat(context.Background(), "test")
	g := body["generationConfig"].(map[string]any)
	if g["temperature"] != 0.2 || g["topP"] != 0.7 || g["thinkingConfig"] == nil {
		t.Fatal("nested merge lost existing fields")
	}
}

func TestClaudeThinkingMaxTokens(t *testing.T) {
	const outputTokens = 8192
	type request struct {
		MaxTokens int `json:"max_tokens"`
		Thinking  struct {
			Type         string `json:"type"`
			BudgetTokens int    `json:"budget_tokens"`
		}
	}
	got := make(chan request, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		got <- body
		w.Write([]byte(`{"content":[{"type":"text","text":"ok"}]}`))
	}))
	defer srv.Close()
	check := func(t *testing.T, model, reasoning, extra, thinking string, configuredTokens, budget, maxTokens int) {
		t.Helper()
		c, err := New(Config{Provider: "claude", Model: model, Reasoning: reasoning, URL: srv.URL, Key: "fake",
			Options: Options{MaxTokens: u5ptr(configuredTokens), ExtraBodyJSON: extra}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Chat(context.Background(), "scan"); err != nil {
			t.Fatal(err)
		}
		body := <-got
		if body.Thinking.Type != thinking || body.Thinking.BudgetTokens != budget || body.MaxTokens != maxTokens || body.MaxTokens <= budget {
			t.Fatalf("sent %+v, want thinking=%q budget=%d max_tokens=%d above budget", body, thinking, budget, maxTokens)
		}
	}
	for _, model := range []string{"claude-sonnet-4-5", "claude-3-7-sonnet"} {
		for _, tc := range []struct {
			reasoning         string
			budget, maxTokens int
		}{
			{"low", 2048, 8192},
			{"medium", 8192, 16384},
			{"high", 16384, 24576},
			{"max", 32000, 40192},
		} {
			t.Run(model+"/"+tc.reasoning, func(t *testing.T) {
				check(t, model, tc.reasoning, "", "enabled", outputTokens, tc.budget, tc.maxTokens)
			})
		}
	}
	t.Run("configured ceiling above budget", func(t *testing.T) {
		check(t, "claude-sonnet-4-5", "high", "", "enabled", 48000, 16384, 48000)
	})
	t.Run("off", func(t *testing.T) {
		check(t, "claude-sonnet-4-5", "off", "", "", outputTokens, 0, outputTokens)
	})
	t.Run("non-thinking model", func(t *testing.T) {
		check(t, "claude-3-5-sonnet", "high", "", "", outputTokens, 0, outputTokens)
	})
	t.Run("adaptive", func(t *testing.T) {
		check(t, "claude-sonnet-4-6", "high", "", "adaptive", outputTokens, 0, outputTokens)
	})
	t.Run("custom budget", func(t *testing.T) {
		check(t, "claude-sonnet-4-5", "low", `{"thinking":{"budget_tokens":12000}}`, "enabled", outputTokens, 12000, 20192)
	})
	t.Run("custom thinking", func(t *testing.T) {
		check(t, "claude-sonnet-4-5", "off", `{"thinking":{"type":"enabled","budget_tokens":12000}}`, "enabled", outputTokens, 12000, 20192)
	})
	t.Run("explicit extra ceiling", func(t *testing.T) {
		check(t, "claude-sonnet-4-5", "low", `{"thinking":{"budget_tokens":12000}," max_tokens ":16000}`, "enabled", outputTokens, 12000, 16000)
	})
}

func TestU5TimeoutAndJSON(t *testing.T) {
	for _, raw := range []string{"{", "[]", "null", `{} {}`} {
		for _, headers := range []bool{true, false} {
			o := Options{}
			code := "bad_extra_body_json"
			if headers {
				o.ExtraHeadersJSON = raw
				code = "bad_extra_headers_json"
			} else {
				o.ExtraBodyJSON = raw
			}
			if err := o.Check(); err == nil || err.Error() != code {
				t.Fatalf("%s was accepted", raw)
			}
		}
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(150 * time.Millisecond):
		}
	}))
	defer s.Close()
	for _, p := range []string{"custom", "ollama"} {
		c, err := New(Config{Provider: p, Model: "test", URL: s.URL, Options: Options{TimeoutMS: u5ptr(int64(40))}})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = c.Chat(context.Background(), "test")
		if err == nil || !strings.Contains(err.Error(), "deadline") || time.Since(start) > time.Second {
			t.Fatal("configured timeout not used")
		}
	}
}

func TestU5OptionChoicesAndNumbers(t *testing.T) {
	var body map[string]any
	var header string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		decoder.Decode(&body)
		header = r.Header.Get("X-Number")
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"content":[{"type":"text","text":"ok"}]}`))
	}))
	defer s.Close()
	for _, id := range []string{"openai", "neuralwatt", "custom", "openai-compat"} {
		for _, tier := range []string{"standard", "flex", "priority"} {
			c, err := New(Config{Provider: id, Model: "test", URL: s.URL, Key: "synthetic", Options: Options{ServiceTier: tier}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Chat(context.Background(), "test"); err != nil {
				t.Fatal(err)
			}
			want := tier
			if tier == "standard" {
				want = "default"
			}
			if body["service_tier"] != want {
				t.Fatalf("%s tier %s", id, tier)
			}
		}
	}
	for _, mode := range []string{"off", "ephemeral_5m", "ephemeral_1h"} {
		c, _ := New(Config{Provider: "claude", Model: "claude-sonnet-4-6", URL: s.URL, Key: "synthetic", Options: Options{ClaudePromptCache: mode}})
		if _, err := c.Chat(context.Background(), "test"); err != nil {
			t.Fatal(err)
		}
		if mode == "off" {
			if body["cache_control"] != nil {
				t.Fatal("cache off")
			}
			continue
		}
		cache, _ := body["cache_control"].(map[string]any)
		if cache["type"] != "ephemeral" {
			t.Fatal("cache type")
		}
		if mode == "ephemeral_1h" && cache["ttl"] != "1h" {
			t.Fatal("1h cache")
		}
		if mode == "ephemeral_5m" && cache["ttl"] != nil {
			t.Fatal("5m cache")
		}
	}
	c, _ := New(Config{Provider: "custom", Model: "test", URL: s.URL, Options: Options{ExtraHeadersJSON: `{"X-Number":9007199254740993}`, ExtraBodyJSON: `{"seed":9007199254740993}`}})
	if _, err := c.Chat(context.Background(), "test"); err != nil {
		t.Fatal(err)
	}
	seed, _ := body["seed"].(json.Number)
	if header != "9007199254740993" || seed.String() != header {
		t.Fatal("extra JSON number lost precision")
	}
}

func TestU5TimeoutOverridesTransportDefault(t *testing.T) {
	old := httpClient
	httpClient = &http.Client{Timeout: 2 * time.Millisecond}
	defer func() { httpClient = old }()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(40 * time.Millisecond)
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer s.Close()
	c, err := New(Config{Provider: "custom", Model: "test", URL: s.URL, Options: Options{TimeoutMS: u5ptr(int64(500))}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Chat(context.Background(), "test"); err != nil {
		t.Fatalf("old client timeout overrode saved timeout: %v", err)
	}
	c, _ = New(Config{Provider: "custom", Model: "test", URL: s.URL})
	if _, err := c.Chat(context.Background(), "test"); err == nil {
		t.Fatal("unset timeout changed transport default")
	}
}

func TestW2C1FlexRejectsBillingAuthQuotaBeforeTierClassification(t *testing.T) {
	for _, message := range []string{
		"service_tier unavailable / quota exceeded", "service tier invalid: billing disabled", "capacity unavailable: authentication failed", "flex tier unavailable: permission denied",
		"capacity unavailable: AccessDenied", "capacity unavailable: quotas exceeded", "capacity unavailable: budgets exhausted",
		"capacity unavailable: payments rejected", "capacity unavailable: balances depleted", "capacity unavailable: spends limited",
	} {
		for _, status := range []int{400, 429, 503, 504} {
			if flexFailure(status, []byte(message), false) {
				t.Fatalf("paid escalation: %d %q", status, message)
			}
		}
	}
}

func TestW2C1ResponsesInputAndClaudeMergedNumbers(t *testing.T) {
	body := map[string]any{"input": "original"}
	if err := applyOptions(Config{Provider: "openai", Options: Options{ExtraBodyJSON: `{"input":"injected"}`}}, "responses", map[string]string{}, body); err != nil || body["input"] != "original" {
		t.Fatalf("input=%v err=%v", body, err)
	}
	for _, number := range []any{1000, float64(1000), json.Number("1000")} {
		body := map[string]any{"max_tokens": number, "thinking": map[string]any{"budget_tokens": 2000}}
		if err := applyOptions(Config{Provider: "claude"}, "claude", map[string]string{}, body); err != nil || tokenCount(body["max_tokens"]) != 3000 {
			t.Fatalf("headroom=%v err=%v", body, err)
		}
	}
}

func TestW2C1NoRedirectAcrossChatTransports(t *testing.T) {
	follow := 0
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		follow++
		t.Errorf("redirect followed: authorization present %v, body size %d", r.Header.Get("Authorization") != "", r.ContentLength)
	}))
	defer destination.Close()
	for _, status := range []int{301, 302, 303, 307, 308} {
		source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", destination.URL)
			w.WriteHeader(status)
		}))
		for _, id := range []string{"custom", "openai", "claude", "gemini", "ollama", "openrouter", "opencode", "opencode-go"} {
			c, err := New(Config{Provider: id, URL: source.URL, Model: "fixture", Key: "fixture-key", NoRedirect: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = c.Chat(context.Background(), "fixture prompt"); err == nil {
				t.Fatalf("%s accepted 3xx %d", id, status)
			}
		}
		c, err := New(Config{Provider: "custom", URL: source.URL + "/responses", Model: "fixture", Key: "fixture-key", NoRedirect: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = c.Chat(context.Background(), "fixture prompt"); err == nil {
			t.Fatalf("Responses accepted 3xx %d", status)
		}
		source.Close()
	}
	if follow != 0 {
		t.Fatalf("redirect count %d", follow)
	}
}
