package updateapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"archivecenter2/goservice/internal/packageupdate"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUpdateValidatesEachRedirect(t *testing.T) {
	const start = "https://github.com/fixture/project/releases/download/test/asset.zip"
	const cdn = "https://release-assets.githubusercontent.com/asset"
	const denied = "http://other.invalid/asset"
	var seen []string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		address := r.URL.String()
		seen = append(seen, address)
		next := ""
		switch address {
		case start:
			next = cdn
		case cdn:
			next = denied
		default:
			return nil, fmt.Errorf("unexpected transport destination %s", address)
		}
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {next}}, Body: http.NoBody}, nil
	})}
	s := New(Config{Client: client})
	_, _, err := s.downloadUpdateAsset(t.Context(), updateAssetInfo{DownloadURL: start}, filepath.Join(t.TempDir(), "asset.zip"))
	if err == nil || !strings.Contains(err.Error(), "update URL must use HTTPS") || len(seen) != 2 {
		t.Fatalf("redirects visited %v, error %v", seen, err)
	}
}

func TestUpdateInterruptsIdleResponses(t *testing.T) {
	for _, phase := range []string{"headers", "body"} {
		t.Run(phase, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected method %s", r.Method)
				}
				if phase == "body" {
					if r.URL.Path != "/asset" {
						t.Errorf("unexpected asset path %s", r.URL.Path)
					}
					fmt.Fprint(w, "partial")
					w.(http.Flusher).Flush()
				} else if r.URL.Path != "/repos/fixture/project/releases/latest" {
					t.Errorf("unexpected release path %s", r.URL.Path)
				}
				select {
				case <-r.Context().Done():
				case <-time.After(time.Second):
					fmt.Fprint(w, `{"tag_name":"v1.0.0"}`)
				}
			}))
			defer server.Close()
			s := newServer(Config{APIBase: server.URL}, 100*time.Millisecond)
			var err error
			if phase == "headers" {
				_, err = s.fetchGitHubLatestRelease(t.Context(), "fixture/project")
			} else {
				path := filepath.Join(t.TempDir(), "asset.zip")
				_, _, err = s.downloadUpdateAsset(t.Context(), updateAssetInfo{DownloadURL: server.URL + "/asset"}, path)
				if entries, readErr := os.ReadDir(filepath.Dir(path)); readErr != nil || len(entries) != 0 {
					t.Errorf("partial download directory entries = %v, %v; want empty", entries, readErr)
				}
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("stalled %s error=%v, want deadline exceeded", phase, err)
			}
		})
	}
}

const htmlErrorPage = "<!DOCTYPE html>\n<html><head><title>Unicorn!</title></head><body>504</body></html>"

// releaseFixture answers the release check with the given statuses in order
// (the last one again after that); waits are recorded, not slept.
func releaseFixture(t *testing.T, body, contentType string, statuses ...int) (s *Server, calls *atomic.Int32, waits *[]int) {
	t.Helper()
	calls, waits = &atomic.Int32{}, &[]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := int(calls.Add(1))
		status := statuses[min(n, len(statuses))-1]
		if status == http.StatusOK {
			fmt.Fprint(w, `{"tag_name":"v9.9.9"}`)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	s = New(Config{APIBase: server.URL})
	s.retryDelay = func(failed int) time.Duration { *waits = append(*waits, failed); return 0 }
	return s, calls, waits
}

func TestReleaseCheckRetriesTemporaryStatus(t *testing.T) {
	for _, status := range []int{429, 500, 502, 503, 504} {
		s, calls, waits := releaseFixture(t, htmlErrorPage, "text/html", status, status, 200)
		release, err := s.fetchGitHubLatestRelease(t.Context(), "fixture/project")
		if err != nil || release.TagName != "v9.9.9" || calls.Load() != 3 || fmt.Sprint(*waits) != "[1 2]" {
			t.Fatalf("%d: %+v after %d calls, waits %v: %v", status, release, calls.Load(), *waits, err)
		}
	}
	if a, b := releaseRetryDelay(1), releaseRetryDelay(2); a <= 0 || b <= a || releaseRetryDelay(20) > 4*time.Second {
		t.Fatalf("backoff %v, %v, %v", a, b, releaseRetryDelay(20))
	}
}

func TestReleaseCheckErrorIsConcise(t *testing.T) {
	const want = "github latest release returned HTTP 504 (temporary upstream error)"
	for name, tc := range map[string]struct{ body, contentType, want string }{
		"web page":              {htmlErrorPage, "text/html; charset=utf-8", want},
		"web page without type": {"\n " + htmlErrorPage, "text/plain", want},
		"typed as a web page":   {"Gateway", "text/html", want},
		"empty":                 {"", "", want},
		"API message":           {`{"message":"try later"}`, "application/json", want + `: {"message":"try later"}`},
	} {
		s, calls, _ := releaseFixture(t, tc.body, tc.contentType, 504)
		_, err := s.fetchGitHubLatestRelease(t.Context(), "fixture/project")
		if err == nil || err.Error() != tc.want || calls.Load() != 3 {
			t.Errorf("%s: %d calls, error %q", name, calls.Load(), err)
		}
	}
}

func TestReleaseCheckDoesNotRetryOtherStatus(t *testing.T) {
	for _, status := range []int{403, 404} {
		s, calls, _ := releaseFixture(t, `{"message":"Not Found"}`, "application/json", status)
		_, err := s.fetchGitHubLatestRelease(t.Context(), "fixture/project")
		if err == nil || calls.Load() != 1 || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d: ", status)) || strings.Contains(err.Error(), "temporary") {
			t.Errorf("%d: %d calls, error %v", status, calls.Load(), err)
		}
	}
}

func TestReleaseCheckRetriesTransportError(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		calls int
	}{
		"dropped connection": {io.ErrUnexpectedEOF, 3},
		"refused":            {&net.OpError{Op: "dial", Err: errors.New("connection refused")}, 3},
		"other":              {errors.New("certificate is not trusted"), 1},
	} {
		calls := 0
		s := New(Config{APIBase: "https://api.invalid", Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, tc.err
		})}})
		s.retryDelay = func(int) time.Duration { return 0 }
		if _, err := s.fetchGitHubLatestRelease(t.Context(), "fixture/project"); err == nil || calls != tc.calls {
			t.Errorf("%s: %d calls, want %d: %v", name, calls, tc.calls, err)
		}
	}
}

func TestReleaseCheckCancelStopsRetries(t *testing.T) {
	s, calls, _ := releaseFixture(t, "", "", 503)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.retryDelay = func(int) time.Duration { cancel(); return time.Hour }
	done := make(chan error, 1)
	go func() {
		_, err := s.fetchGitHubLatestRelease(ctx, "fixture/project")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
			t.Fatalf("%d calls, error %v", calls.Load(), err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a cancelled check kept waiting for its retry")
	}
}

func TestUpdateProgressingDownloadCanExceedIdleTimeout(t *testing.T) {
	const idleTimeout = 300 * time.Millisecond
	const chunks = 5
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/asset" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		for i := 0; i < chunks; i++ {
			fmt.Fprint(w, "x")
			w.(http.Flusher).Flush()
			time.Sleep(idleTimeout / 3)
		}
	}))
	defer server.Close()
	s := newServer(Config{}, idleTimeout)
	path := filepath.Join(t.TempDir(), "asset.zip")
	n, _, err := s.downloadUpdateAsset(t.Context(), updateAssetInfo{DownloadURL: server.URL + "/asset"}, path)
	data, readErr := os.ReadFile(path)
	if err != nil || n != chunks || readErr != nil || string(data) != strings.Repeat("x", chunks) {
		t.Fatalf("progressing download: bytes=%d error=%v file=%q read error=%v", n, err, data, readErr)
	}
}

func TestUnconfiguredRoutesNeverCallNetwork(t *testing.T) {
	var calls atomic.Int32
	s := New(Config{CurrentVersion: "1.0.0", Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("unexpected network request")
	})}})
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/update/check"}, {http.MethodGet, "/update/status"},
		{http.MethodPost, "/update/apply"},
	} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(route.method, route.path, strings.NewReader("{}")))
		body := decodeResponse(t, rec)
		if rec.Code != http.StatusOK || body["status"] != "not_configured" || body["message"] != "업데이트 위치가 설정되지 않았어요" || body["apply_supported"] != false {
			t.Fatalf("%s: status=%d body=%v", route.path, rec.Code, body)
		}
	}
	if _, registered := s.Routes()["POST /update/download"]; registered {
		t.Fatal("retired download route is registered")
	}
	if rec := serveUpdate(s, http.MethodPost, "/update/download"); rec.Code != http.StatusNotFound {
		t.Fatalf("retired download route: %d %s", rec.Code, rec.Body)
	}
	if calls.Load() != 0 {
		t.Fatalf("unconfigured network requests = %d", calls.Load())
	}
}

func TestCheckDownloadsRealZIPAndDoesNotCreatePendingState(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	asset := testZIP(t, "1.1.0", "")
	var downloads atomic.Int32
	releaseServer := releaseServer(t, func() []byte { downloads.Add(1); return asset })
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: releaseServer.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) { t.Fatal("check requested shutdown") }})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/update/check", nil))
	body := decodeResponse(t, rec)
	if rec.Code != http.StatusOK || body["update_available"] != true || body["compatibility_status"] != "compatible" || body["latest_version"] != "1.1.0" {
		t.Fatalf("check status=%d body=%v", rec.Code, body)
	}
	selected, _ := body["selected_asset"].(map[string]any)
	if selected["name"] != testAssetName() || body["platform"] != runtime.GOOS+"-"+runtime.GOARCH {
		t.Fatalf("incorrect platform asset: %v", body)
	}
	if downloads.Load() != 1 {
		t.Fatalf("downloads=%d", downloads.Load())
	}
	assertNoPendingUpdate(t, root)
	for _, path := range []string{"update-state.json", "1.1.0"} {
		if _, err := os.Stat(filepath.Join(root, ".updates", path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("check wrote %s: %v", path, err)
		}
	}
}

func TestApplyVerifiesAndFlushesAcknowledgementBeforeShutdown(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	asset := testZIP(t, "1.1.0", "")
	var downloads atomic.Int32
	releaseServer := releaseServer(t, func() []byte { downloads.Add(1); return asset })
	rec := httptest.NewRecorder()
	shutdown := false
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: releaseServer.URL, CurrentVersion: "1.0.0", RequestShutdown: func(code int) {
		shutdown = true
		if code != ApplyExitCode || !rec.Flushed {
			t.Fatalf("shutdown before acknowledgement flush: code=%d flushed=%t", code, rec.Flushed)
		}
		body := decodeResponse(t, rec)
		if body["status"] != "accepted" || body["shutdown_requested"] != true || body["exit_code"] != float64(ApplyExitCode) {
			t.Fatalf("shutdown without valid acknowledgement: %v", body)
		}
		data, err := os.ReadFile(filepath.Join(root, ".updates", "pending-update.json"))
		if err != nil {
			t.Fatal(err)
		}
		var pending packageupdate.Pending
		if err := json.Unmarshal(data, &pending); err != nil {
			t.Fatal(err)
		}
		if pending.ContractVersion != packageupdate.PendingContract || pending.TargetVersion != "1.1.0" {
			t.Fatalf("pending=%+v", pending)
		}
		if err := packageupdate.PreflightCandidate(root, packageupdate.Candidate{CurrentVersion: pending.CurrentVersion, TargetVersion: pending.TargetVersion, AssetPath: pending.AssetPath, RequiredFiles: pending.RequiredFiles}); err != nil {
			t.Fatalf("pending not applicable: %v", err)
		}
	}})
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/update/apply", strings.NewReader("{}")))
	if rec.Code != http.StatusOK || !shutdown {
		t.Fatalf("apply status=%d shutdown=%t body=%s", rec.Code, shutdown, rec.Body.String())
	}
	if got := downloads.Load(); got != 1 {
		t.Fatalf("direct apply asset GETs = %d, want 1", got)
	}
	status := httptest.NewRecorder()
	s.Handler().ServeHTTP(status, httptest.NewRequest(http.MethodGet, "/update/status", nil))
	if body := decodeResponse(t, status); body["status"] != "pending_next_start" || body["target_version"] != "1.1.0" {
		t.Fatalf("status=%v", body)
	}
}

func TestCheckRejectsCorruptZIPAndManifestIntegrityMismatch(t *testing.T) {
	for _, damage := range []string{"corrupt", "hash", "size"} {
		t.Run(damage, func(t *testing.T) {
			root := installTestPackage(t, "1.0.0")
			asset := testZIP(t, "1.1.0", damage)
			releaseServer := releaseServer(t, func() []byte { return asset })
			s := New(Config{Root: root, Repository: "fixture/project", APIBase: releaseServer.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) { t.Fatal("invalid package requested shutdown") }})
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/update/check", nil))
			body := decodeResponse(t, rec)
			if rec.Code != http.StatusOK || body["update_available"] != false || !strings.HasPrefix(fmt.Sprint(body["compatibility_status"]), "preflight_") {
				t.Fatalf("invalid package accepted: %v", body)
			}
			if _, err := os.Stat(filepath.Join(root, ".updates", "pending-update.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid package staged: %v", err)
			}
		})
	}
}

func TestChangedDownloadCannotBecomePending(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	good, bad := testZIP(t, "1.1.0", ""), testZIP(t, "1.1.0", "hash")
	var downloads atomic.Int32
	releaseServer := releaseServer(t, func() []byte {
		if downloads.Add(1) == 1 {
			return good
		}
		return bad
	})
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: releaseServer.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) { t.Fatal("changed package requested shutdown") }})
	checkForCompatibleUpdate(t, s, root)
	if err := os.WriteFile(testCachedArchive(root), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/update/apply", strings.NewReader("{}")))
	if rec.Code != http.StatusBadGateway || decodeResponse(t, rec)["code"] != "update_download_failed" {
		t.Fatalf("changed package accepted: %d %s", rec.Code, rec.Body.String())
	}
	if got := downloads.Load(); got != 2 {
		t.Fatalf("check and failed fallback asset GETs = %d, want 2", got)
	}
	assertNoStagedUpdate(t, root)
}

func TestDirectPostIncompatiblePackageReturnsConflict(t *testing.T) {
	for _, action := range []string{"download", "apply"} {
		for _, damage := range []string{"corrupt", "hash"} {
			t.Run(action+"/"+damage, func(t *testing.T) {
				root := installTestPackage(t, "1.0.0")
				asset := testZIP(t, "1.1.0", damage)
				var downloads atomic.Int32
				release := releaseServer(t, func() []byte { downloads.Add(1); return asset })
				s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0",
					RequestShutdown: func(int) { t.Fatal("invalid package requested shutdown") }})
				rec := serveUpdateAction(t, s, http.MethodPost, action)
				body := decodeResponse(t, rec)
				message, _ := body["message"].(string)
				if rec.Code != http.StatusConflict || !strings.HasPrefix(fmt.Sprint(body["code"]), "preflight_") || message == "" {
					t.Fatalf("direct %s returned %d, %v", action, rec.Code, body)
				}
				if got := downloads.Load(); got != 1 {
					t.Fatalf("asset GETs = %d, want 1", got)
				}
				assertNoStagedUpdate(t, root)
			})
		}
	}
}

func TestFailedRetryPreservesExistingPendingUpdate(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	good, bad := testZIP(t, "1.1.0", ""), testZIP(t, "1.1.0", "hash")
	var downloads atomic.Int32
	release := releaseServer(t, func() []byte {
		if downloads.Add(1) == 1 {
			return good
		}
		return bad
	})
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) {}})
	first := stageUpdateForTest(t, s)
	if first.Code != http.StatusOK {
		t.Fatalf("initial stage status = %d, %s", first.Code, first.Body)
	}
	body := decodeResponse(t, first)
	pendingPath, stagedPath := fmt.Sprint(body["pending_path"]), fmt.Sprint(body["staged_path"])
	pending, err := os.ReadFile(pendingPath)
	if err != nil {
		t.Fatal(err)
	}
	assertFileBytes(t, stagedPath, good)
	retry := stageUpdateForTest(t, s)
	if retry.Code != http.StatusConflict || downloads.Load() != 2 {
		t.Fatalf("retry status = %d, asset GETs = %d, body = %s", retry.Code, downloads.Load(), retry.Body)
	}
	assertFileBytes(t, pendingPath, pending)
	assertFileBytes(t, stagedPath, good)
	if err := verifyUpdateCandidate(filepath.Join(root, ".updates"), "1.0.0", "1.1.0", stagedPath); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(stagedPath))
	if err != nil || len(entries) != 1 || entries[0].Name() != testAssetName() {
		t.Fatalf("staging directory after failed retry = %v, %v", entries, err)
	}
}

func TestPendingWriteFailurePreservesExistingPendingAndStagedZIP(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	firstZIP, secondZIP := testZIP(t, "1.1.0", ""), testZIP(t, "1.1.0", "different")
	var downloads atomic.Int32
	release := releaseServer(t, func() []byte {
		if downloads.Add(1) == 1 {
			return firstZIP
		}
		return secondZIP
	})
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0",
		RequestShutdown: func(int) { t.Fatal("download requested shutdown") }})
	first := stageUpdateForTest(t, s)
	if first.Code != http.StatusOK {
		t.Fatalf("initial stage status = %d, %s", first.Code, first.Body)
	}
	result := decodeResponse(t, first)
	pendingPath, stagedPath := fmt.Sprint(result["pending_path"]), fmt.Sprint(result["staged_path"])
	pending, err := os.ReadFile(pendingPath)
	if err != nil {
		t.Fatal(err)
	}
	assertFileBytes(t, stagedPath, firstZIP)
	check := serveUpdate(s, http.MethodGet, "/update/check")
	if check.Code != http.StatusOK || decodeResponse(t, check)["compatibility_status"] != "compatible" {
		t.Fatalf("replacement preflight status = %d, %s", check.Code, check.Body)
	}
	cache := testCachedArchive(root)
	assertFileBytes(t, cache, secondZIP)

	const failure = "injected pending write failure"
	s.writePending = func(path string, candidate pendingPackageUpdate) error {
		if path != pendingPath || candidate.AssetPath != stagedPath {
			t.Fatalf("pending write for %q points to %q", path, candidate.AssetPath)
		}
		assertFileBytes(t, stagedPath, secondZIP)
		return errors.New(failure)
	}
	retry := stageUpdateForTest(t, s)
	if retry.Code != http.StatusBadGateway || !strings.Contains(retry.Body.String(), failure) || downloads.Load() != 2 {
		t.Fatalf("retry status = %d, asset GETs = %d, body = %s", retry.Code, downloads.Load(), retry.Body)
	}
	assertFileBytes(t, pendingPath, pending)
	assertFileBytes(t, stagedPath, firstZIP)
	assertFileBytes(t, cache, secondZIP)
	entries, err := os.ReadDir(filepath.Dir(stagedPath))
	if err != nil || len(entries) != 1 || entries[0].Name() != testAssetName() {
		t.Fatalf("staging directory after pending write failure = %v, %v", entries, err)
	}
}

func TestPendingUpdateUsesUniqueTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	pendingPath := filepath.Join(dir, "pending-update.json")
	legacyTmp := pendingPath + ".tmp"
	sentinel := []byte("reserved by another writer")
	if err := os.WriteFile(legacyTmp, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	pending := pendingPackageUpdate{ContractVersion: packageupdate.PendingContract, TargetVersion: "1.1.0"}
	if err := writePendingPackageUpdate(pendingPath, pending); err != nil {
		t.Fatal(err)
	}
	pending.TargetVersion = "1.2.0"
	if err := writePendingPackageUpdate(pendingPath, pending); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(pendingPath)
	var got pendingPackageUpdate
	if err != nil || json.Unmarshal(data, &got) != nil || got.TargetVersion != pending.TargetVersion {
		t.Fatalf("pending = %s, read error = %v", data, err)
	}
	assertFileBytes(t, legacyTmp, sentinel)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("pending directory entries = %v, %v; want only pending and sentinel", entries, err)
	}
}

func TestCheckReusesVerifiedAsset(t *testing.T) {
	for _, action := range []string{"check", "download", "apply"} {
		t.Run(action, func(t *testing.T) {
			root := installTestPackage(t, "1.0.0")
			asset := testZIP(t, "1.1.0", "")
			var downloads atomic.Int32
			release := releaseServer(t, func() []byte { downloads.Add(1); return asset })
			shutdown := false
			s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) { shutdown = true }})
			checkForCompatibleUpdate(t, s, root)
			if action == "check" {
				checkForCompatibleUpdate(t, s, root)
			} else {
				rec := serveUpdateAction(t, s, http.MethodPost, action)
				body := decodeResponse(t, rec)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s status=%d body=%v", action, rec.Code, body)
				}
				staged, err := os.ReadFile(fmt.Sprint(body["staged_path"]))
				if err != nil || !bytes.Equal(staged, asset) {
					t.Fatalf("staged bytes differ: %v", err)
				}
				assertCachePruned(t, s)
			}
			if got := downloads.Load(); got != 1 {
				t.Fatalf("check then %s asset GETs = %d, want 1", action, got)
			}
			if shutdown != (action == "apply") {
				t.Fatalf("unexpected shutdown state for %s: %t", action, shutdown)
			}
		})
	}
}

func TestNotNewerCheckPrunesCache(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	asset := testZIP(t, "1.1.0", "")
	var notNewer atomic.Bool
	var downloads atomic.Int32
	release := releaseServerWithMetadata(t, func() []byte { downloads.Add(1); return asset }, func(r *githubReleaseResponse) {
		if notNewer.Load() {
			r.TagName = "v1.0.0"
		}
	})
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) {}})
	checkForCompatibleUpdate(t, s, root)
	notNewer.Store(true)
	rec := serveUpdate(s, http.MethodGet, "/update/check")
	body := decodeResponse(t, rec)
	if rec.Code != http.StatusOK || body["compatibility_status"] != "not_newer" || body["update_available"] != false || downloads.Load() != 1 {
		t.Fatalf("not_newer status = %d, body = %v, asset GETs = %d", rec.Code, body, downloads.Load())
	}
	assertCachePruned(t, s)
}

func TestSimultaneousZipAndSidecarSwapRejected(t *testing.T) {
	for _, releaseDigest := range []bool{false, true} {
		t.Run(fmt.Sprintf("release_digest=%t", releaseDigest), func(t *testing.T) {
			root := installTestPackage(t, "1.0.0")
			good, swapped := testZIP(t, "1.1.0", ""), testZIP(t, "1.1.0", "different")
			// A ZIP comment changes the archive size without changing package contents.
			if len(swapped) < len(good) {
				swapped = padTestZIP(t, swapped, len(good))
			} else {
				good = padTestZIP(t, good, len(swapped))
			}
			if len(good) != len(swapped) || bytes.Equal(good, swapped) {
				t.Fatal("expected distinct, equal-size ZIPs")
			}
			var downloads atomic.Int32
			release := releaseServerWithMetadata(t, func() []byte { downloads.Add(1); return good }, func(r *githubReleaseResponse) {
				r.Assets[1].Size = int64(len(good))
				if releaseDigest {
					r.Assets[1].Digest = fmt.Sprintf("sha256:%x", sha256.Sum256(good))
				}
			})
			cfg := Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) {}}
			s := New(cfg)
			checkForCompatibleUpdate(t, s, root)
			archive := testCachedArchive(root)
			writeCachedFixture(t, archive, release.URL, int64(len(swapped)), swapped)
			if err := verifyUpdateCandidate(filepath.Join(root, ".updates"), "1.0.0", "1.1.0", archive); err != nil {
				t.Fatalf("swapped ZIP must pass preflight: %v", err)
			}
			if releaseDigest {
				s = New(cfg)
			}
			rec := serveUpdate(s, http.MethodPost, "/update/apply")
			if rec.Code != http.StatusOK || downloads.Load() != 2 {
				t.Fatalf("apply status = %d, asset GETs = %d, body = %s", rec.Code, downloads.Load(), rec.Body)
			}
			assertFileBytes(t, fmt.Sprint(decodeResponse(t, rec)["staged_path"]), good)
			assertCachePruned(t, s)
		})
	}
}

func TestCacheReuseAcrossServerRestart(t *testing.T) {
	for _, tc := range []struct {
		name, digest string
		wantGETs     int32
	}{
		{name: "without digest", wantGETs: 2},
		{name: "malformed digest", digest: "sha256:invalid", wantGETs: 2},
		{name: "trusted digest", digest: "trusted", wantGETs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := installTestPackage(t, "1.0.0")
			asset := testZIP(t, "1.1.0", "")
			digest := tc.digest
			if digest == "trusted" {
				digest = fmt.Sprintf("SHA256:%X", sha256.Sum256(asset))
			}
			var downloads atomic.Int32
			release := releaseServerWithMetadata(t, func() []byte { downloads.Add(1); return asset }, func(r *githubReleaseResponse) {
				r.Assets[1].Digest = digest
			})
			cfg := Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) {}}
			checkForCompatibleUpdate(t, New(cfg), root)
			rec := serveUpdate(New(cfg), http.MethodPost, "/update/apply")
			if rec.Code != http.StatusOK || downloads.Load() != tc.wantGETs {
				t.Fatalf("apply status = %d, asset GETs = %d, want %d, body = %s", rec.Code, downloads.Load(), tc.wantGETs, rec.Body)
			}
			assertFileBytes(t, fmt.Sprint(decodeResponse(t, rec)["staged_path"]), asset)
		})
	}
}

func TestFreshArchiveReleaseDigestMismatch(t *testing.T) {
	for _, action := range []string{"check", "download", "apply"} {
		t.Run(action, func(t *testing.T) {
			root := installTestPackage(t, "1.0.0")
			asset := testZIP(t, "1.1.0", "")
			var downloads atomic.Int32
			release := releaseServerWithMetadata(t, func() []byte { downloads.Add(1); return asset }, func(r *githubReleaseResponse) {
				r.Assets[1].Digest = "sha256:" + strings.Repeat("0", 64)
			})
			s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0",
				RequestShutdown: func(int) { t.Fatal("digest mismatch requested shutdown") }})
			method := http.MethodPost
			if action == "check" {
				method = http.MethodGet
			}
			rec := serveUpdateAction(t, s, method, action)
			body := decodeResponse(t, rec)
			if action == "check" {
				if rec.Code != http.StatusOK || body["update_available"] != false || !strings.Contains(fmt.Sprint(body["compatibility_reason"]), "release digest") {
					t.Fatalf("check returned %d, %v", rec.Code, body)
				}
			} else if rec.Code != http.StatusBadGateway || body["code"] != "update_download_failed" || !strings.Contains(fmt.Sprint(body["message"]), "release digest") {
				t.Fatalf("%s returned %d, %v", action, rec.Code, body)
			}
			if got := downloads.Load(); got != 1 {
				t.Fatalf("asset GETs = %d, want 1", got)
			}
			assertNoStagedUpdate(t, root)
			if _, err := os.Stat(testCachedArchive(root)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("digest mismatch populated the cache: %v", err)
			}
		})
	}
}

func TestTamperedCacheFetchesFreshAsset(t *testing.T) {
	for _, action := range []string{"check", "apply"} {
		t.Run(action, func(t *testing.T) {
			root := installTestPackage(t, "1.0.0")
			asset := testZIP(t, "1.1.0", "")
			var downloads atomic.Int32
			release := releaseServer(t, func() []byte { downloads.Add(1); return asset })
			s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) {}})
			checkForCompatibleUpdate(t, s, root)
			archive := testCachedArchive(root)
			// Use a different ZIP that still passes package preflight. Only the
			// cache digest should reject it.
			tampered := testZIP(t, "1.1.0", "different")
			if err := os.WriteFile(archive, tampered, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := verifyUpdateCandidate(filepath.Join(root, ".updates"), "1.0.0", "1.1.0", archive); err != nil {
				t.Fatalf("tampered ZIP should still pass package preflight: %v", err)
			}
			if action == "check" {
				checkForCompatibleUpdate(t, s, root)
			} else {
				rec := httptest.NewRecorder()
				s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/update/apply", strings.NewReader("{}")))
				if rec.Code != http.StatusOK {
					t.Fatalf("apply status=%d body=%s", rec.Code, rec.Body.String())
				}
				archive = fmt.Sprint(decodeResponse(t, rec)["staged_path"])
			}
			got, err := os.ReadFile(archive)
			if err != nil || !bytes.Equal(got, asset) || downloads.Load() != 2 {
				t.Fatalf("fresh ZIP missing: read=%v original=%t asset GETs=%d, want 2", err, bytes.Equal(got, asset), downloads.Load())
			}
		})
	}
}

func TestCachedArchiveWithMatchingDigestStillRequiresPreflight(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	damaged := testZIP(t, "1.1.0", "hash")
	var downloads atomic.Int32
	release := releaseServerWithMetadata(t, func() []byte { downloads.Add(1); return damaged }, func(r *githubReleaseResponse) {
		r.Assets[1].Digest = fmt.Sprintf("sha256:%x", sha256.Sum256(damaged))
	})
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) {}})
	archive := testCachedArchive(root)
	writeCachedFixture(t, archive, release.URL, 0, damaged)
	rec := serveUpdate(s, http.MethodPost, "/update/apply")
	if rec.Code != http.StatusBadGateway || decodeResponse(t, rec)["code"] != "update_download_failed" || downloads.Load() != 1 {
		t.Fatalf("preflight fallback: status=%d asset GETs=%d, want 1, body=%s", rec.Code, downloads.Load(), rec.Body)
	}
	assertNoStagedUpdate(t, root)
	assertCachePruned(t, s)
}

func TestCheckReplacesStaleCachedRelease(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	versions := []string{"1.1.0", "1.2.0"}
	archives := [][]byte{testZIP(t, versions[0], ""), testZIP(t, versions[1], "")}
	var latest, downloads atomic.Int32
	var release *httptest.Server
	release = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/fixture/project/releases/latest":
			i := latest.Load()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v" + versions[i],
				"assets":   []map[string]any{{"name": testAssetName(), "browser_download_url": release.URL + "/package.zip", "size": len(archives[i])}},
			})
		case "/package.zip":
			downloads.Add(1)
			_, _ = w.Write(archives[latest.Load()])
		default:
			t.Errorf("unexpected release request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(release.Close)
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) {}})
	checkForCompatibleUpdate(t, s, root)
	latest.Store(1)
	checkForCompatibleUpdate(t, s, root)
	checkForCompatibleUpdate(t, s, root)
	if got := downloads.Load(); got != 2 {
		t.Fatalf("asset GETs across two releases = %d, want 2", got)
	}
	cache := filepath.Join(root, ".updates", "cache")
	entries, err := os.ReadDir(cache)
	if err != nil || len(entries) != 1 || entries[0].Name() != versions[1] {
		t.Fatalf("cache entries = %v, %v; want only %s", entries, err, versions[1])
	}
}

func TestWaitingRequestCancelsWhileDownloadInFlight(t *testing.T) {
	exerciseConcurrentCheckAndApply(t, true)
}

func TestConcurrentCheckAndApplyShareDownload(t *testing.T) {
	exerciseConcurrentCheckAndApply(t, false)
}

func exerciseConcurrentCheckAndApply(t *testing.T, cancelApply bool) {
	t.Helper()
	root := installTestPackage(t, "1.0.0")
	asset := testZIP(t, "1.1.0", "")
	started, resume := make(chan struct{}), make(chan struct{})
	var downloads, shutdowns, metadataRequests atomic.Int32
	secondMetadata := make(chan struct{})
	release := releaseServerWithMetadata(t, func() []byte {
		if downloads.Add(1) == 1 {
			close(started)
			<-resume
		}
		return asset
	}, func(r *githubReleaseResponse) {
		if metadataRequests.Add(1) == 2 {
			close(secondMetadata)
		}
	})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0",
		RequestShutdown: func(int) { shutdowns.Add(1) }})
	checked, applied := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { checked <- serveUpdate(s, http.MethodGet, "/update/check") }()
	waitForUpdateSignal(t, started)
	ctx := t.Context()
	if cancelApply {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
	}
	go func() {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/update/apply", strings.NewReader("{}")))
		applied <- rec
	}()
	waitForUpdateSignal(t, secondMetadata)
	if cancelApply {
		rec := awaitUpdateResponse(t, applied)
		body := decodeResponse(t, rec)
		if rec.Code != http.StatusBadGateway || body["code"] != "update_download_failed" || body["message"] != context.DeadlineExceeded.Error() {
			t.Fatalf("waiting apply status=%d body=%v", rec.Code, body)
		}
	}
	close(resume)
	check := awaitUpdateResponse(t, checked)
	if check.Code != http.StatusOK || decodeResponse(t, check)["compatibility_status"] != "compatible" {
		t.Fatalf("concurrent check status=%d body=%s", check.Code, check.Body)
	}
	if cancelApply {
		assertNoStagedUpdate(t, root)
		assertFileBytes(t, testCachedArchive(root), asset)
		if shutdowns.Load() != 0 {
			t.Fatal("cancelled apply requested shutdown")
		}
	} else {
		apply := awaitUpdateResponse(t, applied)
		if apply.Code != http.StatusOK || shutdowns.Load() != 1 {
			t.Fatalf("concurrent apply status=%d body=%s, shutdowns=%d", apply.Code, apply.Body, shutdowns.Load())
		}
		body := decodeResponse(t, apply)
		stagedPath := fmt.Sprint(body["staged_path"])
		assertFileBytes(t, stagedPath, asset)
		data, err := os.ReadFile(fmt.Sprint(body["pending_path"]))
		var pending pendingPackageUpdate
		if err != nil || json.Unmarshal(data, &pending) != nil || pending.AssetPath != stagedPath || pending.TargetVersion != "1.1.0" {
			t.Fatalf("concurrent pending = %s, read error = %v", data, err)
		}
		assertCachePruned(t, s)
	}
	if got := downloads.Load(); got != 1 {
		t.Fatalf("concurrent asset GETs = %d, want 1", got)
	}
}

func waitForUpdateSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for release server")
	}
}

func awaitUpdateResponse(t *testing.T, responses <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case rec := <-responses:
		return rec
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for update response")
		return nil
	}
}

func checkForCompatibleUpdate(t *testing.T, s *Server, root string) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/update/check", nil))
	body := decodeResponse(t, rec)
	if rec.Code != http.StatusOK || body["update_available"] != true || body["compatibility_status"] != "compatible" {
		t.Fatalf("check status=%d body=%v", rec.Code, body)
	}
	assertNoPendingUpdate(t, root)
}

func assertNoPendingUpdate(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, ".updates", "pending-update.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("check wrote pending state: %v", err)
	}
}

func assertNoStagedUpdate(t *testing.T, root string) {
	t.Helper()
	assertNoPendingUpdate(t, root)
	entries, err := os.ReadDir(filepath.Join(root, ".updates", "1.1.0"))
	if !errors.Is(err, os.ErrNotExist) && (err != nil || len(entries) != 0) {
		t.Fatalf("staging directory should be empty: %v, %v", entries, err)
	}
}

func assertCachePruned(t *testing.T, s *Server) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(s.Cfg.Root, ".updates", "cache")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cache directory remained after pruning: %v", err)
	}
	if len(s.verified) != 0 {
		t.Fatal("in-process verification remained after pruning")
	}
}

func assertFileBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s: read=%v, bytes=%d, want %d exact bytes", path, err, len(got), len(want))
	}
}

func serveUpdate(s *Server, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("{}")))
	return rec
}

// stageUpdateForTest exercises the production staging operation before approval.
// The HTTP download route is retired; apply still uses this staging operation.
func stageUpdateForTest(t *testing.T, s *Server) *httptest.ResponseRecorder {
	t.Helper()
	current := s.Cfg.CurrentVersion
	result, err := s.resolveLatestUpdate(t.Context(), current, "")
	if err != nil {
		t.Fatal(err)
	}
	if !result.UpdateAvailable || result.SelectedAsset == nil {
		t.Fatalf("fixture update unavailable: %+v", result)
	}
	rec := httptest.NewRecorder()
	staged, err := s.downloadAndStageUpdateAsset(t.Context(), current, result.LatestVersion, *result.SelectedAsset)
	if err != nil {
		writeUpdateDownloadError(rec, err)
	} else {
		writeJSON(rec, http.StatusOK, staged)
	}
	return rec
}

func serveUpdateAction(t *testing.T, s *Server, method, action string) *httptest.ResponseRecorder {
	t.Helper()
	if action == "download" {
		return stageUpdateForTest(t, s)
	}
	return serveUpdate(s, method, "/update/"+action)
}

func padTestZIP(t *testing.T, data []byte, size int) []byte {
	t.Helper()
	const endRecordSize = 22
	commentSize := size - len(data)
	if commentSize < 0 || commentSize > 65535 || !bytes.Equal(data[len(data)-endRecordSize:len(data)-endRecordSize+4], []byte("PK\x05\x06")) {
		t.Fatal("cannot pad fixture ZIP")
	}
	out := make([]byte, size)
	copy(out, data)
	binary.LittleEndian.PutUint16(out[len(data)-2:len(data)], uint16(commentSize))
	return out
}

func writeCachedFixture(t *testing.T, archive, baseURL string, size int64, data []byte) {
	t.Helper()
	dir := filepath.Dir(archive)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive, data, 0o600); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(updateCacheMetadata{
		Version: "1.1.0", AssetName: testAssetName(), DownloadURL: baseURL + "/package.zip",
		Size: size, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, updateCacheSidecar), meta, 0o600); err != nil {
		t.Fatal(err)
	}
}

func testCachedArchive(root string) string {
	return filepath.Join(root, ".updates", "cache", "1.1.0", testAssetName())
}

func TestCurrentVersionAndPlatformMismatchBeforeNetwork(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	var calls atomic.Int32
	s := New(Config{Root: root, Repository: "fixture/project", CurrentVersion: "1.0.0", RequestShutdown: func(int) { t.Fatal("mismatch shutdown") }, Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("unexpected network")
	})}})
	otherPlatform := "linux-arm64"
	if detectUpdatePlatform(runtime.GOOS, runtime.GOARCH) == otherPlatform {
		otherPlatform = "windows-amd64"
	}
	for _, route := range []struct{ method, path, body string }{
		{http.MethodGet, "/update/check?current_version=9.9.9", ""},
		{http.MethodGet, "/update/check?platform=" + otherPlatform, ""},
		{http.MethodPost, "/update/apply", `{"current_version":"9.9.9"}`},
		{http.MethodPost, "/update/apply", `{"platform":"` + otherPlatform + `"}`},
	} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(route.method, route.path, strings.NewReader(route.body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("mismatch accepted: %d %s", rec.Code, rec.Body.String())
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("mismatch network calls=%d", calls.Load())
	}
}

func TestDownloadStagesVerifiedPackageWithoutShutdown(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	asset := testZIP(t, "1.1.0", "")
	releaseServer := releaseServer(t, func() []byte { return asset })
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: releaseServer.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) { t.Fatal("download requested shutdown") }})
	rec := stageUpdateForTest(t, s)
	body := decodeResponse(t, rec)
	if rec.Code != http.StatusOK || body["apply_timing"] != "next_start" {
		t.Fatalf("download status=%d body=%v", rec.Code, body)
	}
	staged, err := os.ReadFile(fmt.Sprint(body["staged_path"]))
	if err != nil || !bytes.Equal(staged, asset) {
		t.Fatalf("staged bytes differ: %v", err)
	}
}

func TestStatusPrioritizesActiveStateAndDoesNotContactReleaseServer(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	staging := filepath.Join(root, ".updates")
	if err := os.MkdirAll(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "pending-update.json"), []byte(`{"target_version":"1.1.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "update-state.json"), []byte(`{"status":"applied_pending_health","current_version":"1.0.0","target_version":"1.2.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(Config{Root: root, Repository: "fixture/project", CurrentVersion: "1.0.0", Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { t.Fatal("status contacted network"); return nil, nil })}})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/update/status", nil))
	if body := decodeResponse(t, rec); body["status"] != "applied_pending_health" || body["target_version"] != "1.2.0" {
		t.Fatalf("active state not preferred: %v", body)
	}
}

func TestAC2PlatformAssetsAndRequiredFiles(t *testing.T) {
	platforms := []string{"windows-amd64", "linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "android-arm64"}
	for _, platform := range platforms {
		for _, assetPlatform := range platforms {
			if got := assetMatchesPlatform("ac2-1.1.0-"+assetPlatform+".zip", platform); got != (platform == assetPlatform) {
				t.Fatalf("asset=%s platform=%s matched=%t", assetPlatform, platform, got)
			}
		}
		goos, _, _ := strings.Cut(platform, "-")
		for _, rel := range RequiredPackageFiles(goos) {
			if strings.HasPrefix(rel, "data/") || strings.HasPrefix(rel, "bin/runtime/") || strings.Contains(rel, "mariadb-schema") || strings.Contains(rel, "archive-center-updater") {
				t.Fatalf("AC1 or preserved file in required list: %s", rel)
			}
		}
	}
}

func TestURLPolicyAllowsHTTPSAndLoopbackOnly(t *testing.T) {
	for _, raw := range []string{"https://example.test/package.zip", "http://127.0.0.1:1234/package.zip", "http://[::1]:1234/package.zip"} {
		if err := validateUpdateDownloadURL(raw); err != nil {
			t.Fatalf("valid URL %q: %v", raw, err)
		}
	}
	for _, raw := range []string{"http://example.test/package.zip", "http://127.0.0.1.example.test/package.zip", "file:///tmp/package.zip", "https:///package.zip"} {
		if err := validateUpdateDownloadURL(raw); err == nil {
			t.Fatalf("invalid URL accepted: %q", raw)
		}
	}
}

func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response JSON: %v body=%s", err, rec.Body.String())
	}
	return body
}

func installTestPackage(t *testing.T, version string) string {
	t.Helper()
	root := t.TempDir()
	paths := RequiredPackageFiles(runtime.GOOS)
	for _, rel := range paths {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("installed:"+rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := packageupdate.WritePackageManifest(root, version, paths); err != nil {
		t.Fatal(err)
	}
	return root
}

func testAssetName() string { return "ac2-1.1.0-" + runtime.GOOS + "-" + runtime.GOARCH + ".zip" }

func releaseServer(t *testing.T, asset func() []byte) *httptest.Server {
	t.Helper()
	return releaseServerWithMetadata(t, asset, nil)
}

func releaseServerWithMetadata(t *testing.T, asset func() []byte, configure func(*githubReleaseResponse)) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/fixture/project/releases/latest":
			if r.Header.Get("Accept") != "application/vnd.github+json" {
				t.Error("GitHub Accept header missing")
			}
			release := githubReleaseResponse{TagName: "v1.1.0", Name: "synthetic candidate", Assets: []githubAssetRecord{
				{Name: "ac2-1.1.0-unsupported.zip", BrowserDownloadURL: srv.URL + "/wrong-asset"},
				{Name: testAssetName(), BrowserDownloadURL: srv.URL + "/package.zip"},
			}}
			if configure != nil {
				configure(&release)
			}
			_ = json.NewEncoder(w).Encode(release)
		case "/package.zip":
			if r.Method != http.MethodGet {
				t.Errorf("asset method = %s, want GET", r.Method)
			}
			_, _ = w.Write(asset())
		default:
			t.Errorf("unexpected release request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testZIP(t *testing.T, version, damage string) []byte {
	t.Helper()
	if damage == "corrupt" {
		return []byte("invalid ZIP")
	}
	files := map[string][]byte{}
	for _, rel := range RequiredPackageFiles(runtime.GOOS) {
		files[rel] = []byte("candidate:" + rel)
	}
	if damage == "different" {
		files["archive-center-2.js"] = []byte("different candidate")
	}
	readiness, err := json.Marshal(map[string]any{"contract_version": packageupdate.PackageReleaseStatusContract, "target_version": version, "release_ready": true, "automatic_update_apply": true})
	if err != nil {
		t.Fatal(err)
	}
	files[packageupdate.PackageReleaseStatusName] = readiness
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	entries := make([]map[string]any, 0, len(paths))
	for _, path := range paths {
		body := files[path]
		hash := sha256.Sum256(body)
		digest := fmt.Sprintf("%x", hash)
		size := len(body)
		if path == "archive-center-2.js" {
			if damage == "hash" {
				digest = strings.Repeat("0", len(digest))
			}
			if damage == "size" {
				size++
			}
		}
		entries = append(entries, map[string]any{"path": path, "sha256": digest, "size_bytes": size})
	}
	manifest, err := json.Marshal(map[string]any{"schema_version": packageupdate.ManifestContract, "package_version": version, "files": entries})
	if err != nil {
		t.Fatal(err)
	}
	files[packageupdate.ManifestName] = manifest
	paths = append(paths, packageupdate.ManifestName)
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, path := range paths {
		w, err := zw.Create("candidate/" + path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(w, bytes.NewReader(files[path])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
