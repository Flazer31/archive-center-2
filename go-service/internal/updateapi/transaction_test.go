package updateapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"archivecenter2/goservice/internal/packageupdate"
)

func TestApprovedTargetCannotBeOverwrittenThroughShutdown(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	first := testZIP(t, "1.1.0", "")
	second := testZIP(t, "1.2.0", "")
	var latest atomic.Int32
	latest.Store(1)
	release := releaseServerWithMetadata(t, func() []byte {
		if latest.Load() == 1 {
			return first
		}
		return second
	}, func(r *githubReleaseResponse) {
		if latest.Load() == 2 {
			r.TagName = "v1.2.0"
		}
	})
	started, resume := make(chan struct{}), make(chan struct{})
	var shutdowns atomic.Int32
	s := New(Config{Root: root, Repository: "fixture/project", CurrentVersion: "1.0.0", APIBase: release.URL, RequestShutdown: func(code int) {
		if code != ApplyExitCode {
			t.Errorf("exit=%d", code)
		}
		if shutdowns.Add(1) == 1 {
			close(started)
			<-resume
		}
	}})
	a, b := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { a <- serveUpdate(s, http.MethodPost, "/update/apply") }()
	waitForUpdateSignal(t, started)
	latest.Store(2)
	other := New(s.Cfg)
	if rec := serveUpdate(other, http.MethodPost, "/update/apply"); rec.Code != http.StatusConflict {
		t.Fatalf("other backend overwrote approval: %d %s", rec.Code, rec.Body)
	}
	go func() { b <- serveUpdate(s, http.MethodPost, "/update/apply") }()
	close(resume)
	if got := awaitUpdateResponse(t, a); got.Code != http.StatusOK {
		t.Fatalf("first apply: %s", got.Body)
	}
	if got := awaitUpdateResponse(t, b); got.Code != http.StatusConflict {
		t.Fatalf("second apply: %d %s", got.Code, got.Body)
	}
	got := serveUpdate(s, http.MethodPost, "/update/download")
	if got.Code != http.StatusNotFound {
		t.Fatalf("retired download route: %d", got.Code)
	}
	raw, err := os.ReadFile(filepath.Join(root, ".updates", "pending-update.json"))
	var pending packageupdate.Pending
	if err != nil || json.Unmarshal(raw, &pending) != nil || pending.TargetVersion != "1.1.0" || shutdowns.Load() != 1 {
		t.Fatalf("approved binding lost: %s %v shutdowns=%d", raw, err, shutdowns.Load())
	}
	assertFileBytes(t, pending.AssetPath, first)
	restarted := New(s.Cfg)
	if rec := serveUpdate(restarted, http.MethodPost, "/update/apply"); rec.Code != http.StatusConflict {
		t.Fatalf("persisted approval was lost: %d %s", rec.Code, rec.Body)
	}
}

func TestApplyNoShutdownIfHelperDisappearsDuringDownload(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	archive := testZIP(t, "1.1.0", "")
	helper := "bin/ac2-updater"
	if runtime.GOOS == "windows" {
		helper += ".exe"
	}
	release := releaseServer(t, func() []byte {
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(helper))); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("remove helper: %v", err)
		}
		return archive
	})
	var shutdowns atomic.Int32
	s := New(Config{Root: root, Repository: "fixture/project", CurrentVersion: "1.0.0", APIBase: release.URL, RequestShutdown: func(int) { shutdowns.Add(1) }})
	rec := serveUpdate(s, http.MethodPost, "/update/apply")
	if rec.Code == http.StatusOK || shutdowns.Load() != 0 {
		t.Fatalf("helper missing accepted: %d %s shutdown=%d", rec.Code, rec.Body, shutdowns.Load())
	}
	if _, err := os.Stat(filepath.Join(root, ".updates", "pending-update.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending unexpectedly exists: %v", err)
	}
}

func TestStatusCommittedCleanupAndNewPendingAreDistinct(t *testing.T) {
	root := installTestPackage(t, "1.1.0")
	dir := filepath.Join(root, ".updates")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := packageupdate.State{ContractVersion: packageupdate.StateContract, Status: "committed_cleanup_pending", CurrentVersion: "1.1.0", TargetVersion: "1.1.0"}
	raw, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(dir, "update-state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(Config{Root: root, Repository: "fixture/project", CurrentVersion: "1.1.0"})
	for _, target := range []string{"1.1.0", "1.2.0"} {
		if err := writePendingPackageUpdate(filepath.Join(dir, "pending-update.json"), pendingPackageUpdate{ContractVersion: packageupdate.PendingContract, CurrentVersion: "1.1.0", TargetVersion: target, AssetPath: filepath.Join(dir, target+".zip")}); err != nil {
			t.Fatal(err)
		}
		body := decodeResponse(t, serveUpdate(s, http.MethodGet, "/update/status"))
		want := "committed_cleanup_pending"
		if target == "1.2.0" {
			want = "pending_next_start"
		}
		if body["status"] != want || body["committed_cleanup_pending"] != true || body["target_version"] != target {
			t.Fatalf("status: %v", body)
		}
	}
}

func TestMissingAssetReasonAndSharedCompactVersion(t *testing.T) {
	root := installTestPackage(t, "1.11.0")
	archive := testZIP(t, "1.11.1rc1", "")
	var missing atomic.Bool
	missing.Store(true)
	release := releaseServerWithMetadata(t, func() []byte { return archive }, func(r *githubReleaseResponse) {
		r.TagName = "v1.11.1rc1"
		if missing.Load() {
			r.Assets = nil
		}
	})
	s := New(Config{Root: root, Repository: "fixture/project", CurrentVersion: "1.11.0", APIBase: release.URL, RequestShutdown: func(int) {}})
	body := decodeResponse(t, serveUpdate(s, http.MethodGet, "/update/check"))
	if body["compatibility_status"] != "platform_asset_missing" || body["compatibility_reason"] == "" || body["update_available"] != false {
		t.Fatalf("missing asset status=%v", body)
	}
	missing.Store(false)
	body = decodeResponse(t, serveUpdate(s, http.MethodGet, "/update/check"))
	if body["compatibility_status"] != "compatible" || body["update_available"] != true {
		t.Fatalf("compact version status=%v", body)
	}
	req := httptest.NewRequest(http.MethodPost, "/update/apply", strings.NewReader(`{"target_version":"v1.11.1-rc.1"}`))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply compact target=%d %s", rec.Code, rec.Body)
	}
	result, err := packageupdate.ApplyPending(root)
	if err != nil || result.TargetVersion != "1.11.1rc1" {
		t.Fatalf("apply=%+v %v", result, err)
	}
}

func TestRequiredEntryPointsAreIndependentOfPackageProducer(t *testing.T) {
	for goos, required := range map[string][]string{
		"windows": {"bin/ac2.exe", "bin/ac2-updater.exe", "bin/start.cmd", "bin/start.ps1", "bin/stop.cmd", "bin/stop.ps1", "01_AC2_\uC2DC\uC791.cmd", "02_AC2_\uC885\uB8CC.cmd", "03_AC2_\uC9C4\uB2E8.cmd"},
		"linux":   {"bin/ac2", "bin/ac2-updater", "bin/start.sh", "01_AC2_start.sh", "03_AC2_diagnostics.sh"},
		"android": {"bin/ac2", "bin/ac2-updater", "bin/start.sh", "01_AC2_start.sh", "03_AC2_diagnostics.sh"},
		"darwin":  {"bin/ac2", "bin/ac2-updater", "bin/start.sh", "01_AC2_start.sh", "03_AC2_diagnostics.sh", "01_AC2_start.command"},
	} {
		for _, path := range required {
			if !slices.Contains(RequiredPackageFiles(goos), path) {
				t.Errorf("%s missing %s", goos, path)
			}
		}
	}
}

func TestApplyPendingPublicationFailureNeverRequestsExit(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	archive := testZIP(t, "1.1.0", "")
	release := releaseServer(t, func() []byte { return archive })
	var exits atomic.Int32
	s := New(Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0", RequestShutdown: func(int) { exits.Add(1) }})
	s.writePending = func(path string, pending pendingPackageUpdate) error {
		if err := writePendingPackageUpdate(path, pending); err != nil {
			return err
		}
		return errors.New("failure after pending publication")
	}
	if got := serveUpdate(s, http.MethodPost, "/update/apply"); got.Code == http.StatusOK || exits.Load() != 0 {
		t.Fatalf("failed publication accepted: %d %s exits=%d", got.Code, got.Body, exits.Load())
	}
	if _, err := os.Stat(filepath.Join(root, ".updates", "pending-update.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed publication left pending: %v", err)
	}
}

func TestCleanupAPIPreservesActiveOwner(t *testing.T) {
	root := installTestPackage(t, "1.0.0")
	dir := filepath.Join(root, ".updates", "1.1.0")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	active, orphan := filepath.Join(dir, "active.zip"), filepath.Join(dir, "abandoned.zip")
	for _, path := range []string{active, orphan} {
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := writePendingPackageUpdate(filepath.Join(root, ".updates", "pending-update.json"), pendingPackageUpdate{ContractVersion: packageupdate.PendingContract, CurrentVersion: "1.0.0", TargetVersion: "1.1.0", AssetPath: active}); err != nil {
		t.Fatal(err)
	}
	s := New(Config{Root: root, Repository: "fixture/project", CurrentVersion: "1.0.0"})
	for _, tc := range []struct {
		path string
		code int
	}{{".updates/1.1.0/active.zip", http.StatusConflict}, {".updates/1.1.0/abandoned.zip", http.StatusOK}} {
		body, _ := json.Marshal(map[string]string{"path": tc.path})
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/update/cleanup", strings.NewReader(string(body))))
		if rec.Code != tc.code {
			t.Fatalf("cleanup %s: %d %s", tc.path, rec.Code, rec.Body)
		}
	}
	assertFileBytes(t, active, []byte("fixture"))
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan not removed %v", err)
	}
}
