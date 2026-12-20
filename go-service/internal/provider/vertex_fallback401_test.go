package provider

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Flex answers 503, the Standard fallback answers 401: the rejected token is
// forgotten (the next call buys a new one), and no further paid attempt is
// made in this call (no vertexUnauthorized retry after a Flex request).
func TestVertexFlexFallback401ForgetsToken(t *testing.T) {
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
	old := vertexTokenURL
	vertexTokenURL = token.URL
	t.Cleanup(func() { vertexTokenURL = old })

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			if r.Header.Get(vertexSharedRequestType) != "flex" {
				t.Error("first attempt did not use flex")
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, "transient capacity")
		case 2:
			if r.Header.Get(vertexSharedRequestType) != "" {
				t.Error("standard fallback kept the flex header")
			}
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, "token expired")
		default:
			t.Error("extra paid request after the fallback 401")
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	c, err := New(Config{Provider: "vertex", Model: "test", URL: server.URL, Key: string(sa), Options: Options{ServiceTier: "flex"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Chat(t.Context(), "fixture")
	var u vertexUnauthorized
	if err == nil || !strings.Contains(err.Error(), "401") || errors.As(err, &u) {
		t.Fatalf("err = %v", err)
	}
	if calls.Load() != 2 || tokens.Load() != 1 {
		t.Fatalf("calls=%d tokens=%d", calls.Load(), tokens.Load())
	}
	v := c.(*vertexChat)
	if v.token != "" || !v.until.IsZero() {
		t.Fatal("the token the Standard fallback was refused with is still kept")
	}
}
