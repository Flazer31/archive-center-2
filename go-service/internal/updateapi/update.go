package updateapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"archivecenter2/goservice/internal/osfile"
	"archivecenter2/goservice/internal/packageupdate"
)

// ApplyExitCode requests an update after the backend and managed DB exit.
const ApplyExitCode = 75

type Config struct {
	Root             string
	Repository       string
	APIBase          string
	CurrentVersion   string
	RequestShutdown  func(int)
	Client           *http.Client
	MaxDownloadBytes int64
}

type Server struct {
	Cfg          Config
	approvalMu   sync.Mutex
	approved     bool
	assetLock    chan struct{}
	verified     map[string]updateCacheMetadata // Accessed only while holding assetLock.
	writePending func(string, pendingPackageUpdate) error
	retryDelay   func(failed int) time.Duration // the wait after the n-th failed release check (n from 1)
}

// releaseCheckAttempts bounds the requests of one release check.
const releaseCheckAttempts = 3

// releaseRetryDelay waits half a second, then a second.
func releaseRetryDelay(failed int) time.Duration {
	return min(500*time.Millisecond<<max(failed-1, 0), 4*time.Second)
}

func New(cfg Config) *Server {
	return newServer(cfg, time.Minute)
}

func newServer(cfg Config, idleTimeout time.Duration) *Server {
	if cfg.Client == nil {
		cfg.Client = http.DefaultClient
	}
	client := *cfg.Client
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = updateTransport{transport, idleTimeout}
	cfg.Client = &client
	if strings.TrimSpace(cfg.APIBase) == "" {
		cfg.APIBase = "https://api.github.com"
	}
	return &Server{Cfg: cfg, assetLock: make(chan struct{}, 1), writePending: writePendingPackageUpdate, retryDelay: releaseRetryDelay}
}

// Serialize the check and staging transactions so they can share a single download.
func (s *Server) lockUpdateAssets(ctx context.Context) error {
	select {
	case s.assetLock <- struct{}{}:
		if err := ctx.Err(); err != nil {
			s.unlockUpdateAssets()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) unlockUpdateAssets() { <-s.assetLock }

// RoundTrip also runs for each redirect, including redirects followed while
// checking release metadata. Keep the client's redirect limits and hooks.
type updateTransport struct {
	base        http.RoundTripper
	idleTimeout time.Duration
}

func (tr updateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := validateUpdateDownloadURL(req.URL.String()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(req.Context())
	timer := time.AfterFunc(tr.idleTimeout, func() { cancel(context.DeadlineExceeded) })
	resp, err := tr.base.RoundTrip(req.WithContext(ctx))
	timer.Stop()
	if err != nil {
		cancel(err)
		return nil, context.Cause(ctx)
	}
	resp.Body = &updateBody{ReadCloser: resp.Body, timer: timer, idleTimeout: tr.idleTimeout, cancel: cancel}
	return resp, nil
}

type updateBody struct {
	io.ReadCloser
	timer       *time.Timer
	idleTimeout time.Duration
	cancel      context.CancelCauseFunc
}

func (b *updateBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.idleTimeout)
	n, err := b.ReadCloser.Read(p)
	b.timer.Stop()
	return n, err
}

func (b *updateBody) Close() error {
	b.cancel(nil)
	return b.ReadCloser.Close()
}

func (s *Server) Routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET /update/check":    s.handleUpdateCheck,
		"POST /update/apply":   s.handleUpdateApply,
		"GET /update/status":   s.handleUpdateStatus,
		"POST /update/cleanup": s.handleUpdateCleanup,
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	return mux
}

func (s *Server) notConfigured(w http.ResponseWriter) bool {
	if strings.TrimSpace(s.Cfg.Repository) != "" {
		return false
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "not_configured", "message": "업데이트 위치가 설정되지 않았어요",
		"current_version": s.Cfg.CurrentVersion, "update_available": false,
		"apply_supported": false, "download_supported": false,
	})
	return true
}

var (
	errUpdatePlatformUnsupported = errors.New("update platform is unsupported")
	errUpdatePlatformMismatch    = errors.New("requested update platform does not match the running backend")
)

type githubReleaseResponse struct {
	TagName     string              `json:"tag_name"`
	Name        string              `json:"name"`
	HTMLURL     string              `json:"html_url"`
	Draft       bool                `json:"draft"`
	Prerelease  bool                `json:"prerelease"`
	PublishedAt string              `json:"published_at"`
	Assets      []githubAssetRecord `json:"assets"`
}

type githubAssetRecord struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
	ContentType        string `json:"content_type"`
	Digest             string `json:"digest"`
}

type updateAssetInfo struct {
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	DownloadURL string `json:"download_url,omitempty"`
	Digest      string `json:"-"`
}

type updateCheckResult struct {
	Status              string           `json:"status"`
	PolicyVersion       string           `json:"policy_version"`
	Repository          string           `json:"repository"`
	Channel             string           `json:"channel"`
	CurrentVersion      string           `json:"current_version"`
	LatestVersion       string           `json:"latest_version"`
	UpdateAvailable     bool             `json:"update_available"`
	Platform            string           `json:"platform"`
	RuntimeOS           string           `json:"runtime_os"`
	RuntimeArch         string           `json:"runtime_arch"`
	Distribution        string           `json:"distribution,omitempty"`
	SelectedAsset       *updateAssetInfo `json:"selected_asset,omitempty"`
	ApplySupported      bool             `json:"apply_supported"`
	DownloadSupported   bool             `json:"download_supported"`
	ReleaseTag          string           `json:"release_tag"`
	ReleaseName         string           `json:"release_name"`
	ReleaseURL          string           `json:"release_url"`
	ReleasePrerelease   bool             `json:"release_prerelease"`
	ReleasePublishedAt  string           `json:"release_published_at"`
	CompatibleAssetNote string           `json:"compatible_asset_note,omitempty"`
	CompatibilityStatus string           `json:"compatibility_status"`
	CompatibilityReason string           `json:"compatibility_reason,omitempty"`
}

type updateApplyRequest struct {
	TargetVersion  string `json:"target_version,omitempty"`
	CurrentVersion string `json:"current_version"`
	Platform       string `json:"platform"`
}

type pendingPackageUpdate = packageupdate.Pending

func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /update/check", s.handleUpdateCheck)
	mux.HandleFunc("POST /update/apply", s.handleUpdateApply)
	mux.HandleFunc("GET /update/status", s.handleUpdateStatus)
	mux.HandleFunc("POST /update/cleanup", s.handleUpdateCleanup)
}

func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if s.notConfigured(w) {
		return
	}
	root, err := s.updateStagingRoot()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "update_staging_invalid", err.Error())
		return
	}
	out := map[string]any{
		"status":          "idle",
		"policy_version":  "update-status.v1",
		"current_version": s.Cfg.CurrentVersion,
		"apply_supported": s.updateApplySupported(),
	}
	pendingExists := false
	stateStatus := ""
	var pendingValue map[string]any
	var stateValue map[string]any
	for _, item := range []struct {
		name string
		path string
	}{
		{name: "pending", path: filepath.Join(root, "pending-update.json")},
		{name: "state", path: filepath.Join(root, "update-state.json")},
	} {
		data, readErr := os.ReadFile(item.path)
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if readErr != nil {
			writeError(w, http.StatusInternalServerError, "update_status_read_failed", readErr.Error())
			return
		}
		var value map[string]any
		if json.Unmarshal(data, &value) == nil {
			out[item.name] = value
			if item.name == "pending" {
				pendingExists = true
				pendingValue = value
			}
			if item.name == "state" {
				stateValue = value
				if status, ok := value["status"].(string); ok {
					stateStatus = strings.TrimSpace(status)
				}
			}
		}
	}
	var versionSource map[string]any
	pendingTarget, _ := pendingValue["target_version"].(string)
	stateTarget, _ := stateValue["target_version"].(string)
	sameTarget := packageupdate.SameVersion(pendingTarget, stateTarget)
	backupDir, _ := stateValue["backup_dir"].(string)
	cleanupPending := stateStatus == "committed_cleanup_pending" || (stateStatus == "committed" && (backupDir != "" || (pendingExists && sameTarget)))
	out["committed_cleanup_pending"] = cleanupPending
	switch stateStatus {
	case "applying", "prepared", "db_backup_ready", "migrating", "db_migrated", "switching", "rolling_back", "db_restored", "pointer_restored", "applied_pending_health":
		out["status"] = stateStatus
		versionSource = stateValue
	default:
		if pendingExists && !((stateStatus == "committed" || stateStatus == "committed_cleanup_pending") && sameTarget) {
			out["status"] = "pending_next_start"
			versionSource = pendingValue
		} else if stateStatus != "" {
			if cleanupPending {
				stateStatus = "committed_cleanup_pending"
			}
			out["status"] = stateStatus
			versionSource = stateValue
		}
	}
	if s.Cfg.RequestShutdown == nil {
		out["compatibility_status"] = "managed_launcher_unavailable"
		out["compatibility_reason"] = "the backend was not started by an update-aware managed launcher"
	} else if err := validateUpdateApplyHelper(root); err != nil {
		out["compatibility_status"] = "apply_helper_unavailable"
		out["compatibility_reason"] = err.Error()
	} else {
		out["compatibility_status"] = "apply_helper_available"
	}
	for _, key := range []string{"current_version", "target_version"} {
		if value, ok := versionSource[key].(string); ok && strings.TrimSpace(value) != "" {
			out[key] = strings.TrimSpace(value)
		}
	}
	artifacts, err := packageupdate.InspectArtifacts(filepath.Dir(root))
	if err != nil {
		out["artifact_error"] = err.Error()
	} else {
		if len(s.assetLock) != 0 {
			for i := range artifacts {
				if !artifacts[i].Active && strings.HasPrefix(artifacts[i].Path, ".updates/") {
					artifacts[i].Active = true
					artifacts[i].Owner = "staging"
				}
			}
		}
		out["artifacts"] = artifacts
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleUpdateCleanup(w http.ResponseWriter, r *http.Request) {
	if s.notConfigured(w) {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	s.approvalMu.Lock()
	defer s.approvalMu.Unlock()
	if err := s.lockUpdateAssets(r.Context()); err != nil {
		writeError(w, http.StatusRequestTimeout, "update_cleanup_interrupted", err.Error())
		return
	}
	defer s.unlockUpdateAssets()
	if err := packageupdate.CleanupArtifact(s.Cfg.Root, req.Path); err != nil {
		writeError(w, http.StatusConflict, "update_cleanup_failed", err.Error())
		return
	}
	s.verified = nil
	writeJSON(w, http.StatusOK, map[string]any{"status": "cleaned", "path": req.Path})
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if s.notConfigured(w) {
		return
	}
	current := strings.TrimSpace(s.Cfg.CurrentVersion)
	if supplied := strings.TrimSpace(r.URL.Query().Get("current_version")); supplied != "" && !packageupdate.SameVersion(supplied, current) {
		writeBadRequest(w, "current_version must match the running backend version")
		return
	}
	platform := strings.TrimSpace(r.URL.Query().Get("platform"))
	result, err := s.resolveLatestUpdate(r.Context(), current, platform)
	if err != nil {
		if writeUpdatePlatformError(w, err) {
			return
		}
		writeError(w, http.StatusBadGateway, "update_check_failed", err.Error())
		return
	}
	if result.UpdateAvailable {
		if err := s.preflightUpdateAsset(r.Context(), current, result.LatestVersion, *result.SelectedAsset); err != nil {
			result.UpdateAvailable = false
			result.CompatibilityStatus = updateCompatibilityStatus(err)
			result.CompatibilityReason = err.Error()
		} else {
			result.CompatibilityStatus = "compatible"
			result.CompatibilityReason = "candidate package passed direct-update preflight"
		}
	} else if result.CompatibilityStatus == "not_newer" {
		if err := s.lockUpdateAssets(r.Context()); err == nil {
			if root, err := s.updateStagingRoot(); err == nil {
				_ = s.pruneUpdateCache(root)
			}
			s.unlockUpdateAssets()
		}
	}
	writeJSON(w, http.StatusOK, result)
}

// approvalPending is called while holding approvalMu. The v1 pending contract
// carries the same binding across a backend restart.
func (s *Server) approvalPending() bool {
	if s.approved {
		return true
	}
	root, err := s.updateStagingRoot()
	if err != nil {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(root, "pending-update.json"))
	if err != nil {
		return false
	}
	var pending pendingPackageUpdate
	return json.Unmarshal(raw, &pending) == nil && pending.Approved && packageupdate.SameVersion(pending.CurrentVersion, s.Cfg.CurrentVersion)
}

func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	s.approvalMu.Lock()
	defer s.approvalMu.Unlock()
	if s.notConfigured(w) {
		return
	}
	unlockApproval, err := packageupdate.LockUpdateApproval(s.Cfg.Root)
	if err != nil {
		writeError(w, http.StatusConflict, "update_approval_busy", err.Error())
		return
	}
	defer unlockApproval()
	if s.approvalPending() {
		writeError(w, http.StatusConflict, "update_already_approved", "an approved update is awaiting shutdown")
		return
	}
	requestShutdown := s.Cfg.RequestShutdown
	if requestShutdown == nil {
		writeError(w, http.StatusServiceUnavailable, "update_apply_unmanaged", "the backend was not started by an update-aware managed launcher")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "update_ack_flush_unsupported", "the HTTP transport cannot flush the update acknowledgement")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	var req updateApplyRequest
	if err := decoder.Decode(&req); err != nil && err != io.EOF {
		writeBadRequest(w, "invalid update apply request: "+err.Error())
		return
	}
	current := strings.TrimSpace(s.Cfg.CurrentVersion)
	if supplied := strings.TrimSpace(req.CurrentVersion); supplied != "" && !packageupdate.SameVersion(supplied, current) {
		writeBadRequest(w, "current_version must match the running backend version")
		return
	}
	root, err := s.updateStagingRoot()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "update_staging_invalid", err.Error())
		return
	}
	if err := validateUpdateApplyHelper(root); err != nil {
		writeError(w, http.StatusServiceUnavailable, "update_apply_helper_invalid", err.Error())
		return
	}
	result, err := s.resolveLatestUpdate(r.Context(), current, strings.TrimSpace(req.Platform))
	if err != nil {
		if writeUpdatePlatformError(w, err) {
			return
		}
		writeError(w, http.StatusBadGateway, "update_check_failed", err.Error())
		return
	}
	if !result.UpdateAvailable {
		writeUpdateUnavailable(w, result)
		return
	}
	if req.TargetVersion != "" && packageupdate.CompareVersions(req.TargetVersion, result.LatestVersion) != 0 {
		writeError(w, http.StatusConflict, "update_target_changed", "the approved target differs from the current release")
		return
	}
	asset := result.SelectedAsset
	if asset == nil || strings.TrimSpace(asset.DownloadURL) == "" {
		writeError(w, http.StatusNotFound, "update_asset_not_found", "no compatible update asset was found")
		return
	}
	staged, err := s.downloadAndStageUpdateAsset(r.Context(), current, result.LatestVersion, *asset, true)
	if err != nil {
		writeUpdateDownloadError(w, err)
		return
	}
	if staged["pending_path"] == "" {
		writeError(w, http.StatusServiceUnavailable, "update_apply_helper_invalid", "pending update was not persisted")
		return
	}
	s.approved = true
	staged["status"] = "accepted"
	staged["policy_version"] = "update-apply.v1"
	staged["runtime_os"] = result.RuntimeOS
	staged["runtime_arch"] = result.RuntimeArch
	if result.Distribution != "" {
		staged["distribution"] = result.Distribution
	}
	staged["platform"] = result.Platform
	staged["apply_timing"] = "after_backend_exit"
	staged["shutdown_requested"] = true
	staged["exit_code"] = ApplyExitCode
	staged["next_step"] = "managed_launcher_apply_pending_update"
	writeJSON(w, http.StatusOK, staged)
	flusher.Flush()
	requestShutdown(ApplyExitCode)
}

func (s *Server) resolveLatestUpdate(ctx context.Context, currentVersion, platform string) (*updateCheckResult, error) {
	repo := strings.TrimSpace(s.Cfg.Repository)
	if !isSafeGitHubRepo(repo) {
		return nil, fmt.Errorf("invalid update repository %q", repo)
	}
	var err error
	platform, err = authoritativeUpdatePlatform(platform, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	release, err := s.fetchGitHubLatestRelease(ctx, repo)
	if err != nil {
		return nil, err
	}
	latest := versionFromTag(release.TagName)
	selected := selectUpdateAsset(platform, release.Assets)
	result := &updateCheckResult{
		Status:              "ok",
		PolicyVersion:       "update-check.v2",
		Repository:          repo,
		Channel:             "stable",
		CurrentVersion:      strings.TrimSpace(currentVersion),
		LatestVersion:       latest,
		UpdateAvailable:     false,
		Platform:            platform,
		RuntimeOS:           runtime.GOOS,
		RuntimeArch:         runtime.GOARCH,
		Distribution:        detectRuntimeDistribution(runtime.GOOS),
		SelectedAsset:       selected,
		ApplySupported:      s.updateApplySupported(),
		DownloadSupported:   selected != nil,
		ReleaseTag:          release.TagName,
		ReleaseName:         release.Name,
		ReleaseURL:          release.HTMLURL,
		ReleasePrerelease:   release.Prerelease,
		ReleasePublishedAt:  release.PublishedAt,
		CompatibilityStatus: "not_newer",
	}
	if compareVersions(latest, currentVersion) <= 0 {
		result.CompatibilityReason = "the latest release is not newer than the running backend"
		return result, nil
	}
	if selected == nil {
		result.CompatibleAssetNote = "no asset name matched the requested platform"
		result.CompatibilityStatus = "platform_asset_missing"
		result.CompatibilityReason = "the release does not contain a package for the running OS and CPU"
		return result, nil
	}
	if s.Cfg.RequestShutdown == nil {
		result.CompatibilityStatus = "managed_launcher_unavailable"
		result.CompatibilityReason = "the backend was not started by an update-aware managed launcher"
		return result, nil
	}
	root, err := s.updateStagingRoot()
	if err != nil {
		result.CompatibilityStatus = "installed_package_invalid"
		result.CompatibilityReason = err.Error()
		return result, nil
	}
	if err := validateUpdateApplyHelper(root); err != nil {
		result.CompatibilityStatus = "apply_helper_unavailable"
		result.CompatibilityReason = err.Error()
		return result, nil
	}
	// The handlers verify the archive before advertising compatibility or writing pending state.
	result.UpdateAvailable = true
	return result, nil
}

func writeUpdateUnavailable(w http.ResponseWriter, result *updateCheckResult) {
	if result != nil && result.CompatibilityStatus == "not_newer" {
		writeError(w, http.StatusConflict, "update_not_newer", result.CompatibilityReason)
		return
	}
	status := "update_incompatible"
	message := "the latest release cannot be applied directly to this installation"
	if result != nil {
		if strings.TrimSpace(result.CompatibilityStatus) != "" {
			status = result.CompatibilityStatus
		}
		if strings.TrimSpace(result.CompatibilityReason) != "" {
			message = result.CompatibilityReason
		}
	}
	writeError(w, http.StatusConflict, status, message)
}

func updateCompatibilityStatus(err error) string {
	var updateErr *packageupdate.UpdateError
	if errors.As(err, &updateErr) && strings.TrimSpace(updateErr.Code) != "" {
		return "preflight_" + strings.TrimSpace(updateErr.Code)
	}
	return "preflight_failed"
}

var errUpdateCacheFallback = errors.New("cached update fallback failed")

func writeUpdateDownloadError(w http.ResponseWriter, err error) {
	var updateErr *packageupdate.UpdateError
	if !errors.Is(err, errUpdateCacheFallback) && errors.As(err, &updateErr) {
		writeError(w, http.StatusConflict, updateCompatibilityStatus(err), err.Error())
		return
	}
	writeError(w, http.StatusBadGateway, "update_download_failed", err.Error())
}

func (s *Server) fetchGitHubLatestRelease(ctx context.Context, repo string) (*githubReleaseResponse, error) {
	base := strings.TrimRight(strings.TrimSpace(s.Cfg.APIBase), "/")
	if err := validateUpdateDownloadURL(base); err != nil {
		return nil, err
	}
	url := base + "/repos/" + repo + "/releases/latest"
	for attempt := 1; ; attempt++ {
		release, temporary, err := s.requestLatestRelease(ctx, url)
		if err == nil {
			return release, nil
		}
		if !temporary || attempt == releaseCheckAttempts || ctx.Err() != nil {
			return nil, err
		}
		timer := time.NewTimer(s.retryDelay(attempt))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
}

// requestLatestRelease asks once. temporary tells that asking again may help.
func (s *Server) requestLatestRelease(ctx context.Context, url string) (release *githubReleaseResponse, temporary bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Archive-Center-2-Updater")
	resp, err := s.Cfg.Client.Do(req)
	if err != nil {
		return nil, transientTransportError(err), err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, temporaryStatus(resp.StatusCode), releaseStatusError(resp)
	}
	release = &githubReleaseResponse{}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(release); err != nil {
		return nil, transientTransportError(err), err
	}
	if strings.TrimSpace(release.TagName) == "" {
		return nil, false, fmt.Errorf("github latest release response had no tag_name")
	}
	return release, false, nil
}

func temporaryStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// transientTransportError: the connection failed on the way. A cancelled
// request, an answer that stalled for the whole idle timeout and an address
// the update policy refuses fail the same way again.
func transientTransportError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var network net.Error
	return errors.As(err, &network) && network.Timeout() || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, new(*net.OpError)) || errors.As(err, new(*net.DNSError))
}

// releaseStatusError names the status and, unless it is a web page, what the
// answer said.
func releaseStatusError(resp *http.Response) error {
	message := fmt.Sprintf("github latest release returned HTTP %d", resp.StatusCode)
	if temporaryStatus(resp.StatusCode) {
		message += " (temporary upstream error)"
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	text := strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff"))
	if text != "" && !strings.HasPrefix(text, "<") && !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "html") {
		message += ": " + text
	}
	return errors.New(message)
}

func selectUpdateAsset(platform string, assets []githubAssetRecord) *updateAssetInfo {
	platform = normalizeUpdatePlatform(platform)
	for _, preferUpdatePayload := range []bool{true, false} {
		for _, asset := range assets {
			if !strings.HasSuffix(strings.ToLower(asset.Name), ".zip") {
				continue
			}
			if !assetMatchesPlatform(asset.Name, platform) {
				continue
			}
			isUpdatePayload := strings.Contains(comparableAssetName(asset.Name), "update package")
			if isUpdatePayload != preferUpdatePayload {
				continue
			}
			return &updateAssetInfo{
				Name:        asset.Name,
				Size:        asset.Size,
				DownloadURL: asset.BrowserDownloadURL,
				Digest:      asset.Digest,
			}
		}
	}
	return nil
}

func assetMatchesPlatform(name, platform string) bool {
	comparable := " " + comparableAssetName(name) + " "
	tokens := comparableAssetName(normalizeUpdatePlatform(platform))
	return isSupportedUpdatePlatform(platform) && strings.Contains(comparable, " "+tokens+" ")
}

func comparableAssetName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	normalized := regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(lower, " ")
	return strings.Join(strings.Fields(normalized), " ")
}

func (s *Server) downloadAndStageUpdateAsset(ctx context.Context, currentVersion, latestVersion string, asset updateAssetInfo, requireApply ...bool) (map[string]any, error) {
	if err := s.lockUpdateAssets(ctx); err != nil {
		return nil, err
	}
	defer s.unlockUpdateAssets()
	root, err := s.prepareStagingRoot()
	if err != nil {
		return nil, err
	}
	target, err := updateAssetPath(root, latestVersion, asset)
	if err != nil {
		return nil, err
	}
	targetDir := filepath.Dir(target)
	if err := ensureUpdateDirectory(targetDir); err != nil {
		return nil, err
	}
	n, backup, err := s.stageUpdateAsset(ctx, root, currentVersion, latestVersion, asset, target)
	if err != nil {
		return nil, err
	}
	applySupported := updateApplyHelperAvailable(root)
	if !applySupported && len(requireApply) != 0 && requireApply[0] {
		return nil, errors.Join(fmt.Errorf("installed update helper disappeared before pending publication"), restoreStagedUpdate(target, backup))
	}
	pendingPath := ""
	if applySupported {
		pending := pendingPackageUpdate{
			ContractVersion: packageupdate.PendingContract,
			CurrentVersion:  strings.TrimSpace(currentVersion),
			TargetVersion:   strings.TrimSpace(latestVersion),
			AssetPath:       target,
			RequiredFiles:   RequiredPackageFiles(runtime.GOOS),
			Approved:        len(requireApply) != 0 && requireApply[0],
		}
		pendingPath = filepath.Join(root, "pending-update.json")
		previous, readErr := os.ReadFile(pendingPath)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return nil, errors.Join(readErr, restoreStagedUpdate(target, backup))
		}
		if err := s.writePending(pendingPath, pending); err != nil {
			// A write may fail after publishing the new record (directory sync).
			// Restore the prior binding as well as the staged archive.
			var restoreErr error
			if readErr == nil {
				restoreErr = packageupdate.WriteAtomic(pendingPath, previous)
			} else {
				restoreErr = os.Remove(pendingPath)
				if errors.Is(restoreErr, os.ErrNotExist) {
					restoreErr = nil
				}
			}
			return nil, errors.Join(err, restoreErr, restoreStagedUpdate(target, backup))
		}
	}
	if backup != "" {
		_ = os.Remove(backup)
	}
	// Staging has its own verified copy. Cache cleanup is best-effort.
	_ = s.pruneUpdateCache(root)
	return map[string]any{
		"status":            "ok",
		"policy_version":    "update-download.v1",
		"latest_version":    latestVersion,
		"asset_name":        asset.Name,
		"bytes":             n,
		"staged_path":       target,
		"apply_supported":   applySupported,
		"apply_timing":      "next_start",
		"pending_path":      pendingPath,
		"next_step":         map[bool]string{true: "restart_ac2_to_apply", false: "manual_apply_or_install_updater_helper"}[applySupported],
		"staging_directory": targetDir,
	}, nil
}

type updateCacheMetadata struct {
	Version     string `json:"version"`
	AssetName   string `json:"asset_name"`
	DownloadURL string `json:"download_url"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
}

const updateCacheSidecar = "asset.json"

func (m updateCacheMetadata) matches(version string, asset updateAssetInfo) bool {
	return m.Version == version && m.AssetName == asset.Name && m.DownloadURL == asset.DownloadURL && m.Size == asset.Size
}

func (a updateAssetInfo) releaseSHA256() string {
	digest, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(a.Digest)), "sha256:")
	if !ok || len(digest) != 2*sha256.Size {
		return ""
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return ""
	}
	return digest
}

func (s *Server) pruneUpdateCache(root string) error {
	s.verified = nil
	if err := checkUpdateDirectory(root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return os.RemoveAll(filepath.Join(root, "cache"))
}

func (s *Server) preflightUpdateAsset(ctx context.Context, currentVersion, targetVersion string, asset updateAssetInfo) error {
	if err := s.lockUpdateAssets(ctx); err != nil {
		return err
	}
	defer s.unlockUpdateAssets()
	root, err := s.prepareStagingRoot()
	if err != nil {
		return err
	}
	cache := filepath.Join(root, "cache")
	target, err := updateAssetPath(cache, targetVersion, asset)
	if err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(root, ".candidate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	archive := filepath.Join(tmpDir, filepath.Base(target))
	out, err := os.OpenFile(archive, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, cacheErr := s.verifyCachedUpdate(cache, target, targetVersion, asset, out)
	if err := out.Close(); err != nil {
		return err
	}
	if cacheErr == nil {
		if err := verifyUpdateCandidate(root, currentVersion, targetVersion, archive); err == nil {
			return nil
		}
	}
	// Keep only the current candidate. Publish the archive and sidecar together
	// by renaming their temporary directory after verification.
	if err := s.pruneUpdateCache(root); err != nil {
		return err
	}
	if err := ensureUpdateDirectory(cache); err != nil {
		return err
	}
	_, digest, err := s.downloadUpdateAsset(ctx, asset, archive)
	if err != nil {
		return err
	}
	if err := verifyUpdateCandidate(root, currentVersion, targetVersion, archive); err != nil {
		return err
	}
	metadata := updateCacheMetadata{targetVersion, asset.Name, asset.DownloadURL, asset.Size, digest}
	data, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, updateCacheSidecar), data, 0o600); err != nil {
		return err
	}
	if err := osfile.Rename(tmpDir, filepath.Dir(target)); err != nil {
		return err
	}
	s.verified = map[string]updateCacheMetadata{target: metadata}
	return nil
}

func (s *Server) stageUpdateAsset(ctx context.Context, root, currentVersion, targetVersion string, asset updateAssetInfo, target string) (int64, string, error) {
	cache := filepath.Join(root, "cache")
	archive, err := updateAssetPath(cache, targetVersion, asset)
	if err != nil {
		return 0, "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".stage-*.zip")
	if err != nil {
		return 0, "", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	n, cacheErr := s.verifyCachedUpdate(cache, archive, targetVersion, asset, tmp)
	if err := tmp.Close(); err != nil {
		return 0, "", err
	}
	verifyTemp := func() error {
		return verifyUpdateCandidate(root, currentVersion, targetVersion, tmpPath)
	}
	if cacheErr == nil && verifyTemp() == nil {
		backup, err := s.publishStagedUpdate(root, currentVersion, targetVersion, tmpPath, target)
		return n, backup, err
	}
	// A previously verified candidate can be missing or damaged. A trusted
	// release digest also lets a new server detect a bad on-disk cache entry.
	fallback := s.verified[archive].matches(targetVersion, asset)
	if !fallback && asset.releaseSHA256() != "" {
		_, err := os.Lstat(archive)
		fallback = !errors.Is(err, os.ErrNotExist)
	}
	n, _, err = s.downloadUpdateAsset(ctx, asset, tmpPath)
	if err != nil {
		return 0, "", errors.Join(err, s.pruneUpdateCache(root))
	}
	var backup string
	if err = verifyTemp(); err == nil {
		backup, err = s.publishStagedUpdate(root, currentVersion, targetVersion, tmpPath, target)
	}
	if err != nil {
		err = errors.Join(err, s.pruneUpdateCache(root))
		if fallback {
			err = fmt.Errorf("%w: %w", errUpdateCacheFallback, err)
		}
	}
	return n, backup, err
}

// publishStagedUpdate leaves the backup for the caller to finalize after
// the pending manifest is written.
func (s *Server) publishStagedUpdate(root, currentVersion, targetVersion, tmp, target string) (string, error) {
	backup, err := s.backupStagedUpdate(target)
	if err != nil {
		return "", err
	}
	if err := osfile.Rename(tmp, target); err != nil {
		if backup != "" {
			_ = os.Remove(backup)
		}
		return "", err
	}
	if err := verifyUpdateCandidate(root, currentVersion, targetVersion, target); err != nil {
		return "", errors.Join(err, restoreStagedUpdate(target, backup))
	}
	return backup, nil
}

func restoreStagedUpdate(target, backup string) error {
	if backup == "" {
		return os.Remove(target)
	}
	if err := osfile.Rename(backup, target); err != nil {
		return errors.Join(fmt.Errorf("restore previous update from %s: %w", backup, err), os.Remove(target))
	}
	return nil
}

func (s *Server) backupStagedUpdate(target string) (string, error) {
	maxBytes := s.maxDownloadBytes()
	previous, err := openUpdateFile(target, maxBytes)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer previous.Close()
	backup, err := os.CreateTemp(filepath.Dir(target), ".previous-*.zip")
	if err != nil {
		return "", err
	}
	n, copyErr := io.Copy(backup, io.LimitReader(previous, maxBytes+1))
	if err := errors.Join(copyErr, backup.Close(), validateUpdateAssetSize(n, maxBytes, 0)); err != nil {
		_ = os.Remove(backup.Name())
		return "", err
	}
	return backup.Name(), nil
}

func verifyUpdateCandidate(stagingRoot, currentVersion, targetVersion, archive string) error {
	return packageupdate.PreflightCandidate(filepath.Dir(stagingRoot), packageupdate.Candidate{
		CurrentVersion: currentVersion,
		TargetVersion:  targetVersion,
		AssetPath:      archive,
		RequiredFiles:  RequiredPackageFiles(runtime.GOOS),
	})
}

func updateAssetPath(root, version string, asset updateAssetInfo) (string, error) {
	if err := validateUpdateDownloadURL(asset.DownloadURL); err != nil {
		return "", err
	}
	versionDir := sanitizePathSegment(version)
	if versionDir == "" {
		versionDir = "latest"
	}
	fileName := sanitizeAssetFileName(asset.Name)
	target := filepath.Join(root, versionDir, fileName)
	if !filepath.IsLocal(versionDir) || strings.EqualFold(versionDir, "cache") ||
		!filepath.IsLocal(fileName) || strings.Contains(fileName, ":") ||
		!strings.HasSuffix(strings.ToLower(fileName), ".zip") || !pathInside(target, root) {
		return "", fmt.Errorf("invalid update asset path")
	}
	return target, nil
}

func (s *Server) prepareStagingRoot() (string, error) {
	root, err := s.updateStagingRoot()
	if err != nil {
		return "", err
	}
	return root, ensureUpdateDirectory(root)
}

func ensureUpdateDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return checkUpdateDirectory(path)
}

func checkUpdateDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("unsafe update directory: %s", path)
	}
	return nil
}

func (s *Server) verifyCachedUpdate(cache, archive, version string, asset updateAssetInfo, dst io.Writer) (int64, error) {
	expected := asset.releaseSHA256()
	if expected == "" {
		verified := s.verified[archive]
		if !verified.matches(version, asset) || verified.SHA256 == "" {
			return 0, fmt.Errorf("cached update has no trusted SHA-256")
		}
		expected = verified.SHA256
	}
	for _, dir := range []string{cache, filepath.Dir(archive)} {
		if err := checkUpdateDirectory(dir); err != nil {
			return 0, err
		}
	}
	sidecar := filepath.Join(filepath.Dir(archive), updateCacheSidecar)
	const metadataLimit = 4 << 10
	metaFile, err := openUpdateFile(sidecar, metadataLimit)
	if err != nil {
		return 0, err
	}
	defer metaFile.Close()
	data, err := io.ReadAll(io.LimitReader(metaFile, metadataLimit+1))
	if err != nil {
		return 0, err
	}
	var meta updateCacheMetadata
	if len(data) > metadataLimit || json.Unmarshal(data, &meta) != nil ||
		!meta.matches(version, asset) {
		return 0, fmt.Errorf("cached update metadata does not match release asset")
	}
	n, digest, err := s.hashUpdateArchive(archive, asset, dst)
	if err != nil {
		return 0, err
	}
	if digest != meta.SHA256 || digest != expected {
		return 0, fmt.Errorf("cached update SHA-256 mismatch")
	}
	return n, nil
}

func openUpdateFile(path string, maxBytes int64) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, fmt.Errorf("unsafe or oversized update file: %s", path)
	}
	// Windows resolves the identity of path-based file info lazily. Load it
	// before opening the file so the later comparison uses that identity.
	if runtime.GOOS == "windows" && !os.SameFile(info, info) {
		return nil, fmt.Errorf("cannot identify update file: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err == nil && opened.Mode().IsRegular() && opened.Size() <= maxBytes && os.SameFile(info, opened) {
		return f, nil
	}
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("unsafe or changed update file: %s", path)
}

func (s *Server) hashUpdateArchive(path string, asset updateAssetInfo, dst io.Writer) (int64, string, error) {
	maxBytes := s.maxDownloadBytes()
	f, err := openUpdateFile(path, maxBytes)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, hash), io.LimitReader(f, maxBytes+1))
	if err != nil {
		return 0, "", err
	}
	if err := validateUpdateAssetSize(n, maxBytes, asset.Size); err != nil {
		return 0, "", err
	}
	return n, fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func (s *Server) downloadUpdateAsset(ctx context.Context, asset updateAssetInfo, target string) (int64, string, error) {
	if err := validateUpdateDownloadURL(asset.DownloadURL); err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.DownloadURL, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("User-Agent", "Archive-Center-2-Updater")
	resp, err := s.Cfg.Client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return 0, "", fmt.Errorf("asset download returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	maxBytes := s.maxDownloadBytes()
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return 0, "", err
	}
	out, err := os.CreateTemp(filepath.Dir(target), ".asset-")
	if err != nil {
		return 0, "", err
	}
	defer os.Remove(out.Name())
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, hash), io.LimitReader(resp.Body, maxBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return 0, "", copyErr
	}
	if closeErr != nil {
		return 0, "", closeErr
	}
	if err := validateUpdateAssetSize(n, maxBytes, asset.Size); err != nil {
		return 0, "", err
	}
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	if expected := asset.releaseSHA256(); expected != "" && digest != expected {
		return 0, "", fmt.Errorf("downloaded update SHA-256 does not match release digest")
	}
	return n, digest, osfile.Rename(out.Name(), target)
}

func (s *Server) maxDownloadBytes() int64 {
	if s.Cfg.MaxDownloadBytes > 0 {
		return s.Cfg.MaxDownloadBytes
	}
	return 1024 * 1024 * 1024
}

func validateUpdateAssetSize(n, maxBytes, expected int64) error {
	if n > maxBytes {
		return fmt.Errorf("download exceeded configured limit")
	}
	if expected > 0 && n != expected {
		return fmt.Errorf("update asset size differs from release metadata: got %d, want %d", n, expected)
	}
	return nil
}

func RequiredPackageFiles(goos string) []string {
	binary, helper, start := "bin/ac2", "bin/ac2-updater", "bin/start.sh"
	launcherFiles := []string{"01_AC2_start.sh", "03_AC2_diagnostics.sh"}
	if goos == "darwin" {
		launcherFiles = append(launcherFiles, "01_AC2_start.command")
	}
	if strings.EqualFold(strings.TrimSpace(goos), "windows") {
		binary += ".exe"
		helper += ".exe"
		start = "bin/start.cmd"
		launcherFiles = []string{"bin/start.ps1", "bin/stop.ps1", "bin/stop.cmd", "01_AC2_시작.cmd", "02_AC2_종료.cmd", "03_AC2_진단.cmd"}
	}
	return append([]string{binary, helper, start, packageupdate.PackageReleaseStatusName, "archive-center-2.js"}, launcherFiles...)
}

func (s *Server) updateStagingRoot() (string, error) {
	root, err := packageupdate.ResolveInstallRoot(strings.TrimSpace(s.Cfg.Root))
	if err != nil {
		return "", err
	}
	return filepath.Join(root, ".updates"), nil
}

func (s *Server) updateApplySupported() bool {
	if s.Cfg.RequestShutdown == nil {
		return false
	}
	root, err := s.updateStagingRoot()
	return err == nil && updateApplyHelperAvailable(root)
}

func updateApplyHelperAvailable(stagingRoot string) bool {
	return validateUpdateApplyHelper(stagingRoot) == nil
}

func validateUpdateApplyHelper(stagingRoot string) error {
	cleanStagingRoot := filepath.Clean(stagingRoot)
	root := filepath.Dir(cleanStagingRoot)
	if !strings.EqualFold(filepath.Base(cleanStagingRoot), ".updates") {
		return fmt.Errorf("update staging directory must be the package .updates directory")
	}
	if err := packageupdate.ValidateInstalledApplyHelper(root); err != nil {
		return fmt.Errorf("installed update helper validation failed: %w", err)
	}
	return nil
}

func writePendingPackageUpdate(path string, pending pendingPackageUpdate) error {
	data, err := json.MarshalIndent(pending, "", "  ")
	if err != nil {
		return err
	}
	return packageupdate.WriteAtomic(path, append(data, '\n'))
}

func isSafeGitHubRepo(repo string) bool {
	return regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`).MatchString(strings.TrimSpace(repo))
}

func detectUpdatePlatform(goos, goarch string) string {
	return goos + "-" + goarch
}

func authoritativeUpdatePlatform(supplied, goos, goarch string) (string, error) {
	detected := detectUpdatePlatform(strings.ToLower(strings.TrimSpace(goos)), strings.ToLower(strings.TrimSpace(goarch)))
	if !isSupportedUpdatePlatform(detected) {
		return "", fmt.Errorf("%w: runtime %s/%s", errUpdatePlatformUnsupported, goos, goarch)
	}
	if strings.TrimSpace(supplied) == "" {
		return detected, nil
	}
	requested := normalizeUpdatePlatform(supplied)
	if !isSupportedUpdatePlatform(requested) {
		return "", fmt.Errorf("%w: %s", errUpdatePlatformUnsupported, supplied)
	}
	if requested != detected {
		return "", fmt.Errorf("%w: requested %s, runtime %s", errUpdatePlatformMismatch, requested, detected)
	}
	return detected, nil
}

func isSupportedUpdatePlatform(platform string) bool {
	switch normalizeUpdatePlatform(platform) {
	case "windows-amd64", "linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "android-arm64":
		return true
	default:
		return false
	}
}

func writeUpdatePlatformError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, errUpdatePlatformMismatch):
		writeError(w, http.StatusBadRequest, "update_platform_mismatch", err.Error())
		return true
	case errors.Is(err, errUpdatePlatformUnsupported):
		writeError(w, http.StatusBadRequest, "update_platform_unsupported", err.Error())
		return true
	default:
		return false
	}
}

func detectRuntimeDistribution(goos string) string {
	if !strings.EqualFold(strings.TrimSpace(goos), "linux") {
		return ""
	}
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	return parseOSReleaseDistribution(string(data))
}

func parseOSReleaseDistribution(data string) string {
	for _, line := range strings.Split(data, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || key != "ID" {
			continue
		}
		value = strings.TrimSpace(value)
		if unquoted, unquoteErr := strconv.Unquote(value); unquoteErr == nil {
			value = unquoted
		}
		return strings.ToLower(strings.TrimSpace(value))
	}
	return ""
}

func normalizeUpdatePlatform(platform string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(platform)), "_", "-")
}

func versionFromTag(tag string) string { return packageupdate.VersionFromTag(tag) }

func compareVersions(a, b string) int { return packageupdate.CompareVersions(a, b) }

func validateUpdateDownloadURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err == nil && strings.TrimSpace(parsed.Hostname()) != "" {
		if strings.EqualFold(parsed.Scheme, "https") {
			return nil
		}
		// HTTP is only for the isolated loopback release-server test.
		if strings.EqualFold(parsed.Scheme, "http") {
			if ip := net.ParseIP(parsed.Hostname()); ip != nil && ip.IsLoopback() {
				return nil
			}
		}
	}
	return fmt.Errorf("update URL must use HTTPS (HTTP is allowed only on loopback)")
}

func sanitizeAssetFileName(name string) string {
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	if base == "." || base == string(filepath.Separator) {
		return ""
	}
	base = strings.ReplaceAll(base, "\x00", "")
	return base
}

func sanitizePathSegment(value string) string {
	s := regexp.MustCompile(`[^A-Za-z0-9_.-]+`).ReplaceAllString(strings.TrimSpace(value), "_")
	return strings.Trim(s, "._-")
}

func pathInside(child, parent string) bool {
	childFull, err := filepath.Abs(child)
	if err != nil {
		return false
	}
	parentFull, err := filepath.Abs(parent)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(parentFull, childFull)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"status": "error", "code": code, "message": message})
}

func writeBadRequest(w http.ResponseWriter, message string) {
	writeError(w, http.StatusBadRequest, "bad_request", message)
}
