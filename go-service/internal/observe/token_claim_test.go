package observe

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type claimReply struct {
	Code    string `json:"code"`
	Token   string `json:"token"`
	Checked bool   `json:"checked"`
	Closed  bool   `json:"closed"`
	At      string `json:"claimed_at"`
	Address string `json:"address"`
}

func claimRequest(t *testing.T, h http.Handler, address string) (int, claimReply) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/settings/token/claim", nil)
	r.RemoteAddr = address
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out claimReply
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return w.Code, out
}

func claimServer(tok *Token) *Server {
	s := NewServer(&memSink{})
	s.Token = tok
	return s
}

func TestClaimRejectsUntrustedOriginWithoutConsumingToken(t *testing.T) {
	tok, _, err := LoadToken(filepath.Join(t.TempDir(), "token.txt"))
	if err != nil {
		t.Fatal(err)
	}
	h := claimServer(tok).Public()
	for _, origin := range []string{"https://evil.example", "https://evil.ts.net", "http://foo.local"} {
		for _, method := range []string{http.MethodOptions, http.MethodPost} {
			req := httptest.NewRequest(method, "/settings/token/claim", nil)
			req.RemoteAddr = "[::1]:6001"
			req.Header.Set("Origin", origin)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || code(t, rec) != "forbidden" {
				t.Fatalf("%s %s: %d %s", method, origin, rec.Code, rec.Body)
			}
			if rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Header().Get("Access-Control-Allow-Private-Network") != "" {
				t.Fatalf("%s %s exposed CORS headers: %v", method, origin, rec.Header())
			}
		}
	}
	if status, reply := claimRequest(t, h, "127.0.0.1:6000"); status != http.StatusOK || reply.Token == "" {
		t.Fatalf("rejected origin consumed the claim: %d", status)
	}
}

func TestClaimAllowsTrustedOrigins(t *testing.T) {
	for _, origin := range []string{
		"", "https://risuai.xyz", "https://web.risuai.net",
		"http://127.0.0.1:5173", "https://[::1]:6001", "http://localhost:6001",
		"http://192.168.1.5:6001", "http://100.64.0.5:6001", "http://169.254.1.2",
		"tauri://localhost", "http://tauri.localhost", "https://tauri.localhost",
		"capacitor://localhost", "app://localhost",
	} {
		t.Run(origin, func(t *testing.T) {
			tok, _, err := LoadToken(filepath.Join(t.TempDir(), "token.txt"))
			if err != nil {
				t.Fatal(err)
			}
			h := claimServer(tok).Public()
			for _, method := range []string{http.MethodOptions, http.MethodPost} {
				req := httptest.NewRequest(method, "/settings/token/claim", nil)
				req.RemoteAddr = "[::1]:6001"
				if origin != "" {
					req.Header.Set("Origin", origin)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				headers := rec.Header()
				if headers.Get("Access-Control-Allow-Origin") != origin || headers.Get("Vary") != "Origin" {
					t.Fatalf("%s CORS: %v", method, headers)
				}
				if origin != "" && (headers.Get("Access-Control-Allow-Headers") != "Content-Type, X-AC2-Token" ||
					headers.Get("Access-Control-Allow-Methods") != "POST, OPTIONS" ||
					headers.Get("Access-Control-Allow-Private-Network") != "true") {
					t.Fatalf("%s CORS: %v", method, headers)
				}
				if method == http.MethodOptions {
					if rec.Code != http.StatusNoContent {
						t.Fatalf("preflight: %d %s", rec.Code, rec.Body)
					}
					continue
				}
				var reply claimReply
				if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != http.StatusOK || reply.Token == "" {
					t.Fatalf("claim failed: %d (%v)", rec.Code, err)
				}
			}
		})
	}
}

func TestClaimOriginRejectsMisleadingHostsAndMalformedOrigins(t *testing.T) {
	for _, origin := range []string{
		"", "null", "http://risuai.xyz", "https://risuai.xyz.evil.example", "https://evilrisuai.xyz",
		"https://risuai.xyz:8443",
		"https://risuai.xyz@evil.example", "https://evil.example@risuai.xyz", "https://risuai.xyz/path",
		"https://risuai.xyz?x", "https://risuai.xyz, https://evil.example", "http://100.128.0.5",
		"https://8.8.8.8", "tauri://evil.example",
	} {
		if isTrustedClaimOrigin(origin) {
			t.Errorf("trusted %q", origin)
		}
	}
}

func TestFirstTokenClaimOnceAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chosen-data", "token.txt")
	tok, made, err := LoadToken(path)
	if err != nil || !made {
		t.Fatalf("fresh token: made=%v err=%v", made, err)
	}
	s := claimServer(tok)
	at := time.Now().UTC().Truncate(time.Second)
	s.now = func() time.Time { return at }
	address := "127.0.0.1:6000"
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	h := s.Public()
	status, first := claimRequest(t, h, address)
	if status != http.StatusOK || first.Token != tok.Value() || !first.Checked || !first.Closed || first.At != at.Format(time.RFC3339) || first.Address != address {
		t.Fatalf("first claim: status=%d metadata=%+v token_matches=%v", status, withoutClaimToken(first), first.Token == tok.Value())
	}
	if strings.Contains(logs.String(), tok.Value()) || !strings.Contains(logs.String(), "첫 토큰이 "+address+"에 할당됨") || !strings.Contains(logs.String(), first.At) || strings.Count(logs.String(), "할당됨") != 1 {
		t.Fatal("assignment log must have one address/time line and no token")
	}
	raw, err := os.ReadFile(path + ".claim.json")
	var saved claimReply
	if err != nil || json.Unmarshal(raw, &saved) != nil || !saved.Closed || saved.At != first.At || saved.Address != first.Address || strings.Contains(string(raw), tok.Value()) {
		t.Fatalf("persisted assignment differs or contains token: err=%v", err)
	}
	assertClosed := func(h http.Handler) {
		t.Helper()
		code, next := claimRequest(t, h, "127.0.0.1:6001")
		if code != http.StatusConflict || next.Code != "token_claim_closed" || next.Token != "" || next.At != first.At || next.Address != first.Address || !next.Closed {
			t.Fatalf("closed claim: status=%d reply=%+v", code, withoutClaimToken(next))
		}
	}
	assertClosed(h)
	if rec := send(h, http.MethodGet, "/version", first.Token, ""); rec.Code != http.StatusOK {
		t.Fatalf("assigned token cannot connect: %d", rec.Code)
	}
	again, made, err := LoadToken(path)
	if err != nil || made {
		t.Fatalf("restart: made=%v err=%v", made, err)
	}
	assertClosed(claimServer(again).Public())
	if _, _, err := again.Rotate(); err != nil {
		t.Fatal(err)
	}
	assertClosed(claimServer(again).Public())
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	reopened, made, err := LoadToken(path)
	if err != nil || !made || reopened.Value() == tok.Value() {
		t.Fatalf("delete and restart: made=%v err=%v", made, err)
	}
	status, fresh := claimRequest(t, claimServer(reopened).Public(), "127.0.0.1:6002")
	if status != http.StatusOK || fresh.Token != reopened.Value() || fresh.Address != "127.0.0.1:6002" {
		t.Fatal("deleting token.txt did not reopen first assignment with the new token")
	}
}

func TestFirstTokenClaimSealedByAuthenticationOrRotation(t *testing.T) {
	for _, rotate := range []bool{false, true} {
		name := "valid token header"
		if rotate {
			name = "rotation"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "token.txt")
			tok, _, err := LoadToken(path)
			if err != nil {
				t.Fatal(err)
			}
			h := claimServer(tok).Public()
			req := httptest.NewRequest(http.MethodGet, "/version", nil)
			address := req.RemoteAddr
			if rotate {
				if _, _, err := tok.Rotate(); err != nil {
					t.Fatal(err)
				}
				address = "rotated"
			} else {
				req.Header.Set(TokenHeader, tok.Value())
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("GET /version: %d", w.Code)
				}
			}
			status, reply := claimRequest(t, h, "127.0.0.1:6003")
			if status != http.StatusConflict || reply.Address != address || !reply.Closed || reply.Token != "" {
				t.Fatalf("claim returned code %d and metadata %+v", status, withoutClaimToken(reply))
			}
			raw, err := os.ReadFile(path + ".claim.json")
			var saved claimReply
			if err != nil || json.Unmarshal(raw, &saved) != nil || !saved.Closed || saved.Address != address {
				t.Fatalf("claim record was not persisted: %v", err)
			}
		})
	}
}

func TestFirstTokenClaimRejectsNoCORSWithoutConsumingClaim(t *testing.T) {
	tok, _, err := LoadToken(filepath.Join(t.TempDir(), "token.txt"))
	if err != nil {
		t.Fatal(err)
	}
	h := claimServer(tok).Public()
	req := httptest.NewRequest(http.MethodPost, "/settings/token/claim", nil)
	req.Header.Set("Sec-Fetch-Mode", "no-cors")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), tok.Value()) {
		t.Fatalf("no-cors claim: status %d", w.Code)
	}
	if code, reply := claimRequest(t, h, "127.0.0.1:6004"); code != http.StatusOK || reply.Token != tok.Value() {
		t.Fatalf("first claim after rejection: status %d", code)
	}
}

func withoutClaimToken(v claimReply) claimReply { v.Token = ""; return v }

func TestFirstTokenClaimConcurrent(t *testing.T) {
	tok, _, err := LoadToken(filepath.Join(t.TempDir(), "token.txt"))
	if err != nil {
		t.Fatal(err)
	}
	h := claimServer(tok).Public()
	start := make(chan struct{})
	type result struct {
		code  int
		reply claimReply
	}
	done := make(chan result, 2)
	for _, address := range []string{"127.0.0.1:6005", "127.0.0.1:6006"} {
		go func() {
			<-start
			code, reply := claimRequest(t, h, address)
			done <- result{code, reply}
		}()
	}
	close(start)
	a, b := <-done, <-done
	if a.code != http.StatusOK {
		a, b = b, a
	}
	if a.code != http.StatusOK || a.reply.Token != tok.Value() || b.code != http.StatusConflict || b.reply.Token != "" || a.reply.At != b.reply.At || a.reply.Address != b.reply.Address {
		t.Fatalf("concurrent assignment: codes %d, %d; matching metadata=%v", a.code, b.code, a.reply.Address == b.reply.Address)
	}
}

func TestFirstTokenClaimExistingFileStartsClosed(t *testing.T) {
	t.Run("existing before this feature", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "token.txt")
		value, err := newTokenValue()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		tok, made, err := LoadToken(path)
		if err != nil || made {
			t.Fatalf("existing load: made=%v err=%v", made, err)
		}
		status, out := claimRequest(t, claimServer(tok).Public(), "127.0.0.1:6007")
		if status != http.StatusConflict || out.Token != "" || !out.Closed || out.At != "" || out.Address != "" {
			t.Fatalf("existing file should be closed without invented assignment metadata: %d %+v", status, withoutClaimToken(out))
		}
	})
	t.Run("restart without having claimed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "token.txt")
		if _, _, err := LoadToken(path); err != nil {
			t.Fatal(err)
		}
		tok, made, err := LoadToken(path)
		if err != nil || made {
			t.Fatalf("restart: made=%v err=%v", made, err)
		}
		status, out := claimRequest(t, claimServer(tok).Public(), "127.0.0.1:6007")
		if status != http.StatusConflict || out.Token != "" || !out.Closed {
			t.Fatal("an existing token reopened on restart")
		}
	})
}

func TestFirstTokenClaimCheckOffDoesNotAssign(t *testing.T) {
	tok, _, err := LoadToken(filepath.Join(t.TempDir(), "token.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := tok.SetChecked(false); err != nil {
		t.Fatal(err)
	}
	h := claimServer(tok).Public()
	if rec := send(h, http.MethodGet, "/version", "", ""); rec.Code != http.StatusOK {
		t.Fatal("check off broke normal connection")
	}
	status, out := claimRequest(t, h, "127.0.0.1:6007")
	if status != http.StatusOK || out.Checked || out.Token != "" || out.Closed || out.At != "" || out.Address != "" {
		t.Fatal("check off consumed or disclosed the first token")
	}
	if err := tok.SetChecked(true); err != nil {
		t.Fatal(err)
	}
	status, out = claimRequest(t, h, "127.0.0.1:6007")
	if status != http.StatusOK || out.Token != tok.Value() {
		t.Fatal("check off consumed first assignment")
	}
}

func TestFirstTokenClaimDoesNotChangeOtherRequests(t *testing.T) {
	tok, _, err := LoadToken(filepath.Join(t.TempDir(), "token.txt"))
	if err != nil {
		t.Fatal(err)
	}
	h := claimServer(tok).Public()
	if rec := send(h, http.MethodPost, "/settings/token/claim", "incorrect-synthetic-token", ""); rec.Code != http.StatusUnauthorized || code(t, rec) != CodeTokenInvalid {
		t.Fatal("an incorrect supplied token bypassed the existing token check")
	}
	for _, path := range []string{"/version", "/settings/token", "/settings/token/rotate"} {
		if rec := send(h, http.MethodPost, path, "", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("ordinary request without token passed: %s", path)
		}
	}
	if rec := send(h, http.MethodOptions, "/settings/token/claim", "", ""); rec.Code != http.StatusNoContent {
		t.Fatal("preflight failed")
	}
	if rec := send(h, http.MethodGet, "/settings/token/claim", "", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatal("non-POST consumed assignment")
	}
	status, out := claimRequest(t, h, "127.0.0.1:6007")
	if status != http.StatusOK || out.Token != tok.Value() {
		t.Fatal("unrelated request consumed assignment")
	}
}

func TestW2C1ClaimRequiresLoopbackPeer(t *testing.T) {
	tok, _, err := LoadToken(filepath.Join(t.TempDir(), "token.txt"))
	if err != nil {
		t.Fatal(err)
	}
	h := claimServer(tok).Public()
	for _, peer := range []string{"192.168.1.2:4000", "100.64.0.2:4000", "[2001:db8::1]:4000", "malformed"} {
		r := httptest.NewRequest(http.MethodPost, "/settings/token/claim", nil)
		r.RemoteAddr = peer
		r.Header.Set("Origin", "https://risuai.xyz")
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 || strings.Contains(w.Body.String(), tok.Value()) {
			t.Fatalf("peer %s claim code=%d", peer, w.Code)
		}
	}
	if code, out := claimRequest(t, h, "[::1]:4000"); code != 200 || out.Token != tok.Value() {
		t.Fatalf("IPv6 loopback code=%d", code)
	}
}

func TestW2C1TokenFailureRateLimit(t *testing.T) {
	tok := FixedToken("fixture-secret")
	s := claimServer(tok)
	now := time.Now()
	s.now = func() time.Time { return now }
	h := s.Public()
	req := func(token, peer string) int {
		r := httptest.NewRequest(http.MethodGet, "/version", nil)
		r.RemoteAddr = peer
		r.Header.Set(TokenHeader, token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < 25; i++ {
		if status := req("", "127.0.0.1:5000"); status != 401 {
			t.Fatalf("empty token %d: %d", i, status)
		}
	}
	for i := 0; i < 25; i++ {
		want := 401
		if i >= 20 {
			want = 429
		}
		if status := req("wrong", "127.0.0.1:5000"); status != want {
			t.Fatalf("failure %d: %d", i, status)
		}
	}
	if status := req("fixture-secret", "127.0.0.1:5001"); status != 200 {
		t.Fatalf("valid token after failures status=%d", status)
	}
	now = now.Add(time.Minute)
	if status := req("fixture-secret", "127.0.0.1:5002"); status != 200 {
		t.Fatalf("window did not reset: %d", status)
	}
}
