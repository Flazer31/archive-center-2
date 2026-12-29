package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
)

// localServer answers as Ollama's own API and as an OpenAI-compatible one. It
// refuses the first call with refuse (when set) and keeps every body.
func localServer(t *testing.T, refuse, content string) (string, *[]map[string]any) {
	t.Helper()
	bodies := &[]map[string]any{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		*bodies = append(*bodies, body)
		if refuse != "" && len(*bodies) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, refuse)
			return
		}
		text, _ := json.Marshal(content)
		fmt.Fprintf(w, `{"message":{"content":%s},"choices":[{"message":{"content":%s}}]}`, text, text)
	}))
	t.Cleanup(s.Close)
	return s.URL, bodies
}

func localCall(t *testing.T, c Config) (Result, error) {
	t.Helper()
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return p.Chat(context.Background(), "fixture")
}

func TestNativeOllamaJSONFormatHintEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, address, reasoning string
		want                     any
	}{
		{"default cloud", "", "off", nil},
		{"explicit cloud", "https://ollama.com", "off", nil},
		{"loopback thinking off", "loopback", "off", "json"},
		{"loopback thinking on", "loopback", "high", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, bodies := localServer(t, "", "ok")
			target, err := url.Parse(local)
			if err != nil {
				t.Fatal(err)
			}
			address := tc.address
			if address == "loopback" {
				address = local
			}
			native := connect(Config{Provider: "ollama", URL: address, Model: "gemma", Reasoning: tc.reasoning,
				Options: Options{JSONFormatHint: true}}).(Ollama)
			if tc.address != "loopback" {
				native.HTTP = &http.Client{Transport: voyageRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.URL.Host != "ollama.com" || req.URL.Path != "/api/chat" {
						return nil, fmt.Errorf("unexpected native endpoint %s", req.URL)
					}
					req = req.Clone(req.Context())
					req.URL.Scheme, req.URL.Host = target.Scheme, target.Host
					return http.DefaultTransport.RoundTrip(req)
				})}
			}
			answer, err := native.Chat(context.Background(), "fixture")
			if err != nil || answer.Content != "ok" || len(*bodies) != 1 || (*bodies)[0]["format"] != tc.want {
				t.Fatalf("answer %q, requests %v, error %v, want format %v", answer.Content, *bodies, err, tc.want)
			}
		})
	}
}

func TestNumCtx(t *testing.T) {
	for _, tc := range []struct {
		name, provider, path, extra string
		numCtx                      int
		want                        any
	}{
		{"set", "ollama", "", "", 8192, float64(8192)},
		{"default", "ollama", "", "", 0, nil},
		{"the user's own stands", "ollama", "", `{"options":{"num_ctx":4096}}`, 8192, float64(4096)},
		{"beside the user's other options", "ollama", "", `{"options":{"top_k":5}}`, 8192, float64(8192)},
		{"not on the /v1 address", "ollama", "/v1", "", 8192, nil},
		{"another provider", "custom", "/v1", "", 8192, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, bodies := localServer(t, "", "ok")
			if _, err := localCall(t, Config{Provider: tc.provider, Model: "gemma", URL: url + tc.path, Options: Options{NumCtx: tc.numCtx, ExtraBodyJSON: tc.extra}}); err != nil {
				t.Fatal(err)
			}
			options, _ := (*bodies)[0]["options"].(map[string]any)
			if options["num_ctx"] != tc.want {
				t.Fatalf("body %v, want num_ctx %v", (*bodies)[0], tc.want)
			}
			if tc.want == nil && (*bodies)[0]["options"] != nil {
				t.Fatalf("options added by default: %v", (*bodies)[0])
			}
		})
	}
}

func TestJSONFormatHint(t *testing.T) {
	object := map[string]any{"type": "json_object"}
	for _, tc := range []struct {
		name, provider, path, extra, key string
		hint                             bool
		want                             any
	}{
		{"ollama off", "ollama", "", "", "format", false, nil},
		{"ollama on", "ollama", "", "", "format", true, "json"},
		{"ollama, the user's own stands", "ollama", "", `{"format":"mine"}`, "format", true, "mine"},
		{"ollama at /v1", "ollama", "/v1", "", "response_format", true, object},
		{"custom off", "custom", "/v1", "", "response_format", false, nil},
		{"custom on", "custom", "/v1", "", "response_format", true, object},
		{"custom, the user's own stands", "custom", "/v1", `{"response_format":{"type":"text"}}`, "response_format", true, map[string]any{"type": "text"}},
		{"not for a cloud provider", "openai", "/v1", "", "response_format", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const answer = "<think>a plan</think><ACFinal>{}</ACFinal>"
			url, bodies := localServer(t, "", answer)
			r, err := localCall(t, Config{Provider: tc.provider, Model: "gemma", URL: url + tc.path, Key: "synthetic", Options: Options{JSONFormatHint: tc.hint, ExtraBodyJSON: tc.extra}})
			if err != nil || r.Content != answer {
				t.Fatalf("content %q, %v", r.Content, err)
			}
			if got := (*bodies)[0][tc.key]; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("%s = %v, want %v", tc.key, got, tc.want)
			}
		})
	}
}

// A server that does not know the field is asked once more without it; any
// other refusal, and one of the user's own field, is told as it is.
func TestJSONFormatHintRetry(t *testing.T) {
	for _, tc := range []struct {
		name, provider, path, refuse, extra, key string
		calls                                    int
	}{
		{"ollama", "ollama", "", `{"error":"invalid format"}`, "", "format", 2},
		{"custom", "custom", "/v1", `{"error":{"message":"response_format is not supported"}}`, "", "response_format", 2},
		{"another reason", "custom", "/v1", `{"error":{"message":"wrong information in messages"}}`, "", "response_format", 1},
		{"invalid date format", "ollama", "", `{"error":"invalid date format"}`, "", "format", 1},
		{"invalid format in messages", "ollama", "", `{"error":{"param":"messages","message":"invalid format in JSON payload"}}`, "", "format", 1},
		{"invalid number format", "custom", "/v1", `{"error":{"message":"invalid number format"}}`, "", "response_format", 1},
		{"unknown format field", "ollama", "", `{"error":"json: unknown field \"format\""}`, "", "format", 2},
		{"unsupported JSON format", "ollama", "", `{"error":"unsupported format: json"}`, "", "format", 2},
		{"the user's own field", "ollama", "", `{"error":"invalid format"}`, `{"format":"mine"}`, "format", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, bodies := localServer(t, tc.refuse, "ok")
			r, err := localCall(t, Config{Provider: tc.provider, Model: "gemma", URL: url + tc.path, Options: Options{JSONFormatHint: true, NumCtx: 8192, ExtraBodyJSON: tc.extra}})
			if len(*bodies) != tc.calls || (err == nil) != (tc.calls == 2) {
				t.Fatalf("%d calls, want %d: %v", len(*bodies), tc.calls, err)
			}
			if (*bodies)[0][tc.key] == nil {
				t.Fatalf("the first call had no hint: %v", (*bodies)[0])
			}
			if tc.calls == 1 {
				return
			}
			second := (*bodies)[1]
			if _, has := second[tc.key]; has || r.Content != "ok" {
				t.Fatalf("second call %v, content %q", second, r.Content)
			}
			delete((*bodies)[0], tc.key)
			if !reflect.DeepEqual((*bodies)[0], second) {
				t.Fatalf("the retry changed more than the hint: %v, %v", (*bodies)[0], second)
			}
		})
	}
}

func TestJSONFormatHintOllamaEndpointScope(t *testing.T) {
	for _, tc := range []struct {
		transport, url, want string
	}{
		{"ollama", "", "format"},
		{"ollama", "http://localhost:11434", "format"},
		{"ollama", "https://ollama.com", ""},
		{"chat", "http://localhost:11434/v1", "response_format"},
		{"chat", "https://ollama.com/v1", ""},
	} {
		body := map[string]any{}
		if got := addLocalHints(Config{Provider: "ollama", URL: tc.url, Options: Options{JSONFormatHint: true}}, tc.transport, body); got != tc.want {
			t.Errorf("%s %q: hint %q, want %q (body %v)", tc.transport, tc.url, got, tc.want, body)
		}
	}
}

func TestJSONFormatHintOllamaThinking(t *testing.T) {
	for _, tc := range []struct {
		path, reasoning, extra, hint string
		wantHint                     bool
	}{
		{"", "high", "", "format", false},
		{"", "off", "", "format", true},
		{"", "", `{"think":true}`, "format", false},
		{"/v1", "low", "", "response_format", false},
		{"/v1", "off", "", "response_format", true},
	} {
		t.Run(tc.path+"/"+tc.reasoning+tc.extra, func(t *testing.T) {
			url, bodies := localServer(t, "", "ok")
			_, err := localCall(t, Config{Provider: "ollama", Model: "gemma", URL: url + tc.path, Reasoning: tc.reasoning,
				Options: Options{JSONFormatHint: true, ExtraBodyJSON: tc.extra}})
			if err != nil || len(*bodies) != 1 {
				t.Fatalf("request: %v %v", *bodies, err)
			}
			if _, has := (*bodies)[0][tc.hint]; has != tc.wantHint {
				t.Fatalf("body = %v, want %s present: %v", (*bodies)[0], tc.hint, tc.wantHint)
			}
		})
	}
}

func TestJSONFormatHintCompatibleEndpointScope(t *testing.T) {
	for _, id := range []string{"custom", "openai-compat"} {
		for _, tc := range []struct {
			address string
			local   bool
		}{
			{"http://localhost:8080/v1", true}, {"http://127.0.0.1:8080/v1", true}, {"http://[::1]:8080/v1", true},
			{"http://10.0.0.6/v1", true}, {"http://172.16.1.2/v1", true}, {"http://192.168.0.3/v1", true},
			{"http://100.64.0.6/v1", true}, {"https://worker.tail123.ts.net/v1", true}, {"http://[fd7a:115c:a1e0::1]/v1", true},
			{"https://api.example.com/v1", false}, {"http://8.8.8.8/v1", false},
			{"https://localhost.api.example.com/v1", false},
		} {
			body := map[string]any{}
			added := addLocalHints(Config{Provider: id, URL: tc.address, Options: Options{JSONFormatHint: true}}, "chat", body)
			if _, has := body["response_format"]; has != tc.local || (added != "") != tc.local {
				t.Errorf("%s %s: hint key %q, body %v, local %t", id, tc.address, added, body, tc.local)
			}
		}
	}
}
