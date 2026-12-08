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
	"sync"
	"sync/atomic"
	"testing"
)

// A 401 (ACCESS_TOKEN_EXPIRED) on the kept token is answered within the same
// call: the token is forgotten, a new one is bought and the request is sent
// once more, so an expired token does not use up a generation attempt. When
// the new token is refused too, the call fails after that one retry (no loop).
func TestVertexRenewsTokenAfter401(t *testing.T) {
	for _, tc := range []struct {
		kind      string
		refuseAll bool
	}{{"chat", false}, {"embedding", false}, {"chat", true}, {"embedding", true}} {
		kind := tc.kind
		name := kind
		if tc.refuseAll {
			name += "/fresh token refused"
		}
		t.Run(name, func(t *testing.T) {
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			der, err := x509.MarshalPKCS8PrivateKey(key)
			if err != nil {
				t.Fatal(err)
			}
			sa, _ := json.Marshal(serviceAccount{ClientEmail: "test@local", PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
			var mu sync.Mutex
			var tokens int
			var bearers []string
			token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Method != "POST" || r.ParseForm() != nil || r.Form.Get("assertion") == "" {
					t.Error("unexpected token request")
				}
				tokens++
				fmt.Fprintf(w, `{"access_token":"token-%d","expires_in":3600}`, tokens)
			}))
			defer token.Close()
			old := vertexTokenURL
			vertexTokenURL = token.URL
			defer func() { vertexTokenURL = old }()
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				path := "/model:generateContent"
				if kind == "embedding" {
					path = "/model:embedContent"
				}
				if r.Method != "POST" || r.URL.Path != path {
					t.Errorf("unexpected model request %s %s", r.Method, r.URL.Path)
				}
				bearers = append(bearers, r.Header.Get("Authorization"))
				if tc.refuseAll || len(bearers) == 1 || r.Header.Get("Authorization") != "Bearer token-2" {
					w.WriteHeader(401)
					fmt.Fprint(w, `{"error":{"status":"ACCESS_TOKEN_EXPIRED"}}`)
					return
				}
				if kind == "chat" {
					fmt.Fprint(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`)
				} else {
					fmt.Fprint(w, `{"embedding":{"values":[1,2]}}`)
				}
			}))
			defer model.Close()
			var call func() error
			if kind == "chat" {
				ch, err := New(Config{Provider: "vertex", Model: "model", URL: model.URL, Key: string(sa)})
				if err != nil {
					t.Fatal(err)
				}
				call = func() error {
					result, err := ch.Chat(context.Background(), "test")
					if err == nil && result.Content != "ok" {
						t.Errorf("answer %q", result.Content)
					}
					return err
				}
			} else {
				e, err := NewEmbedder(EmbedConfig{Provider: "vertex", Model: "model", URL: model.URL, Key: string(sa)})
				if err != nil {
					t.Fatal(err)
				}
				call = func() error {
					v, err := e.Embed(context.Background(), []string{"test"}, "document")
					if err == nil && !reflect.DeepEqual(v.Vectors, [][]float32{{1, 2}}) {
						t.Errorf("vector %v", v)
					}
					return err
				}
			}
			err = call()
			if tc.refuseAll {
				if err == nil || !strings.Contains(err.Error(), "provider 401") || !strings.Contains(err.Error(), "device clock") {
					t.Fatalf("a refused fresh token must fail the call with the 401: %v", err)
				}
			} else if err != nil {
				t.Fatalf("the 401 must be answered within the call: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			// exactly one renewal and one resend, also when both are refused
			if tokens != 2 || !reflect.DeepEqual(bearers, []string{"Bearer token-1", "Bearer token-2"}) {
				t.Fatalf("token requests=%d, model bearers=%v", tokens, bearers)
			}
		})
	}
}

func TestVertexTokenExpiryUsesWallClock(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, `{"access_token":"test","expires_in":3600}`)
	}))
	defer s.Close()
	old := vertexTokenURL
	vertexTokenURL = s.URL
	defer func() { vertexTokenURL = old }()
	v := &vertexChat{}
	if _, err := v.accessToken(t.Context(), serviceAccount{ClientEmail: "test@local", PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))}); err != nil {
		t.Fatal(err)
	}
	if v.until != v.until.Round(0) {
		t.Fatalf("expiry retains monotonic reading: %v", v.until)
	}
	if requests.Load() != 1 {
		t.Fatalf("token requests=%d", requests.Load())
	}
}
