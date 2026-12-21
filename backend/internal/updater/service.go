package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
)

const (
	defaultAPIURL      = "https://api.github.com/repos/%s/releases?per_page=30"
	defaultLatestURL   = "https://github.com/%s/releases/latest"
	defaultDownloadURL = "https://github.com/%s/releases/download"
	defaultPort        = 8790
	keepBackupsMax     = 3
	defaultKeepBackups = 1
	// KeepBackupsMax 是本地更新器允许保留的最大备份份数。
	KeepBackupsMax = keepBackupsMax
)

// Options configures a Service. Zero values pick the production defaults:
// leorunloop/muxpool2api releases, GitHub download URLs, 10s discovery timeout,
// 30s first automatic check and a 300s poll interval.
type Options struct {
	AccountsDir string
	Version     string
	Repository  string

	// Base URLs are injectable for tests; empty means GitHub.
	ReleasesAPIURL   string
	LatestReleaseURL string
	DownloadBaseURL  string

	// RequestDir is MUXPOOL2API_UPDATE_REQUEST_DIR: the root updater's spool.
	RequestDir string
	// RootDir is the application root holding updates/ (local mode) and is
	// also reported as "root" in bridge requests.
	RootDir string
	// TargetPath is the gateway executable to replace; defaults to exe path.
	TargetPath string
	// AssetName overrides muxpool2api-<GOOS>-<GOARCH>[.exe].
	AssetName string

	Client          *http.Client
	Now             func() time.Time
	Timeout         time.Duration
	DownloadTimeout time.Duration
	FirstDelay      time.Duration
	PollInterval    time.Duration
	Port            int
	Logf            func(format string, args ...any)

	// BridgeTrustNonRoot accepts bridge files owned by any user. By default
	// only root or the gateway's own effective uid are trusted.
	BridgeTrustNonRoot bool
}

type installMode int

const (
	modeLocal installMode = iota
	modeBridge
	modeDisabled
)

// Installation is the state shown by the panel. UpdatedAt is only present for
// bridge status files (local status keeps Python's three-key shape).
type Installation struct {
	State     string `json:"state"`
	Version   string `json:"version"`
	Message   string `json:"message"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// UpdatesResponse is GET /updates.
type UpdatesResponse struct {
	Status
	InstallEnabled bool         `json:"install_enabled"`
	Installation   Installation `json:"installation"`
}

// CheckResponse is POST /updates/check.
type CheckResponse struct {
	Status
	OK             bool         `json:"ok"`
	InstallEnabled bool         `json:"install_enabled"`
	Installation   Installation `json:"installation"`
}

// BackupInfo is one row of /updates/backups. Version is the version a restore
// would land on; DirVersion is the backup directory suffix (the update target).
type BackupInfo struct {
	Version    string  `json:"version"`
	DirVersion string  `json:"dir_version"`
	CreatedAt  string  `json:"created_at"`
	Files      int     `json:"files"`
	Complete   bool    `json:"complete"`
	Reason     string  `json:"reason"`
	SizeMB     float64 `json:"size_mb"`
	Source     string  `json:"source"`
}

// BackupsResponse is GET /updates/backups.
type BackupsResponse struct {
	Source          string       `json:"source"`
	Backups         []BackupInfo `json:"backups"`
	CurrentVersion  string       `json:"current_version"`
	KeepBackups     int          `json:"keep_backups"`
	KeepBackupsMax  int          `json:"keep_backups_max"`
	RollbackEnabled bool         `json:"rollback_enabled"`
}

// QueuedResponse is the 202 body of install/rollback.
type QueuedResponse struct {
	OK      bool   `json:"ok"`
	State   string `json:"state"`
	Version string `json:"version"`
	Message string `json:"message"`
}

// RequestError is a user-facing refusal (HTTP 409 in the server layer). Its
// message is shown in the panel verbatim.
type RequestError struct{ Message string }

func (e *RequestError) Error() string { return e.Message }

func normalizeReleaseTag(tag string) (string, bool) {
	if !strings.HasPrefix(tag, "v") || !IsStableTag(tag) {
		return "", false
	}
	return strings.TrimPrefix(tag, "v"), true
}

var validVisibleStates = map[string]bool{
	"idle": true, "queued": true, "downloading": true, "verifying": true,
	"backing_up": true, "stopping": true, "applying": true, "restoring": true,
	"restarting": true, "checking": true, "succeeded": true, "restored": true,
	"rolling_back": true, "rolled_back": true, "failed": true, "unavailable": true,
}

var activeStates = map[string]bool{
	"queued": true, "downloading": true, "verifying": true, "backing_up": true,
	"stopping": true, "applying": true, "restoring": true, "restarting": true,
	"checking": true, "rolling_back": true,
}

func isActiveState(state string) bool { return activeStates[state] }

func idleInstallation() Installation { return Installation{State: "idle"} }

// Service owns the checker, installation jobs and their goroutines.
type Service struct {
	opts         Options
	settings     *core.Settings
	checker      *Checker
	mode         installMode
	root         string
	targetPath   string
	assetName    string
	repo         string
	apiURL       string
	latestURL    string
	downloadBase string
	requestDir   string
	port         int

	mu         sync.Mutex
	installing bool
	started    bool
	closed     bool
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	closeOnce  sync.Once
}

func isSafeAssetName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name && !strings.ContainsAny(name, "/\\\x00")
}

func resolveOptions(o Options) Options {
	if strings.TrimSpace(o.Version) == "" {
		o.Version = Version
	}
	o.Version = strings.TrimSpace(o.Version)
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.DownloadTimeout <= 0 {
		o.DownloadTimeout = 5 * time.Minute
	}
	if o.FirstDelay <= 0 {
		o.FirstDelay = 30 * time.Second
	}
	if o.PollInterval <= 0 {
		o.PollInterval = 300 * time.Second
	}
	if o.Port == 0 {
		o.Port = defaultPort
	}
	if !isSafeAssetName(o.AssetName) {
		o.AssetName = defaultAsset
	}
	if o.RequestDir == "" {
		o.RequestDir = strings.TrimSpace(os.Getenv("MUXPOOL2API_UPDATE_REQUEST_DIR"))
	}
	o.Repository = RepositoryFromEnv(strings.TrimSpace(o.Repository))
	if o.ReleasesAPIURL == "" {
		o.ReleasesAPIURL = fmt.Sprintf(defaultAPIURL, o.Repository)
	}
	if o.LatestReleaseURL == "" {
		o.LatestReleaseURL = fmt.Sprintf(defaultLatestURL, o.Repository)
	}
	if o.DownloadBaseURL == "" {
		o.DownloadBaseURL = fmt.Sprintf(defaultDownloadURL, o.Repository)
	}
	o.DownloadBaseURL = strings.TrimRight(o.DownloadBaseURL, "/")
	if o.RootDir == "" || o.TargetPath == "" {
		if o.RootDir == "" && o.TargetPath != "" {
			o.RootDir = filepath.Dir(o.TargetPath)
		}
		if o.RootDir == "" || o.TargetPath == "" {
			exe, err := os.Executable()
			if err == nil {
				if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
					exe = resolved
				}
				if o.RootDir == "" {
					o.RootDir = filepath.Dir(exe)
				}
				if o.TargetPath == "" {
					o.TargetPath = exe
				}
			}
		}
		if o.RootDir == "" {
			o.RootDir = "."
		}
		if o.TargetPath == "" {
			o.TargetPath = filepath.Join(o.RootDir, "muxpool2api"+map[bool]string{true: ".exe", false: ""}[runtime.GOOS == "windows"])
		}
	}
	o.RootDir = filepath.Clean(o.RootDir)
	return o
}

func detectMode(o Options) installMode {
	if os.Getenv("MUXPOOL2API_UPDATE_INSTALL_ENABLED") != "1" {
		return modeLocal
	}
	if o.RequestDir == "" {
		return modeDisabled
	}
	st, err := os.Stat(o.RequestDir)
	if err != nil || !st.IsDir() {
		return modeDisabled
	}
	return modeBridge
}

// New builds a Service. Nothing runs until Start is called; Close must be
// called to stop the background loop and join in-flight installs.
func New(opts Options) *Service {
	o := resolveOptions(opts)
	s := &Service{
		opts:         o,
		settings:     core.OpenSettings(o.AccountsDir),
		mode:         detectMode(o),
		root:         o.RootDir,
		targetPath:   o.TargetPath,
		assetName:    o.AssetName,
		repo:         o.Repository,
		apiURL:       o.ReleasesAPIURL,
		latestURL:    o.LatestReleaseURL,
		downloadBase: strings.TrimRight(o.DownloadBaseURL, "/"),
		requestDir:   o.RequestDir,
		port:         o.Port,
	}
	s.checker = newChecker(s.settings, o.AccountsDir, o.Version, o.Repository, o.ReleasesAPIURL, o.LatestReleaseURL, o.Client, o.Now, o.Timeout, o.Logf)
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Start launches the background checker. The first check runs after
// FirstDelay (startup catch-up); subsequent checks poll every PollInterval.
// Idempotent; does nothing after Close. The loop stops when ctx is cancelled
// or Service.Close is called.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started || s.closed {
		s.mu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.ctx, s.cancel = context.WithCancel(ctx)
	runCtx := s.ctx
	s.started = true
	s.wg.Add(2)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		select {
		case <-ctx.Done():
			s.cancel()
		case <-runCtx.Done():
		}
	}()
	go func() {
		defer s.wg.Done()
		s.runLoop(runCtx)
	}()
}

func (s *Service) runLoop(ctx context.Context) {
	if !sleepCtx(ctx, s.opts.FirstDelay) {
		return
	}
	startup := true
	for {
		if ctx.Err() != nil {
			return
		}
		s.checker.Check(ctx, false, startup)
		startup = false
		if !sleepCtx(ctx, s.opts.PollInterval) {
			return
		}
	}
}

// Close cancels the loop and any in-flight install/rollback and waits for all
// Service goroutines to exit. Safe to call multiple times.
func (s *Service) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		cancel := s.cancel
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		s.wg.Wait()
	})
}

// Status returns GET /updates.
func (s *Service) Status() UpdatesResponse {
	st := s.checker.Status()
	enabled, inst := s.installationStatus()
	return UpdatesResponse{Status: st, InstallEnabled: enabled, Installation: inst}
}

// CheckNow performs a manual check and returns POST /updates/check.
func (s *Service) CheckNow(ctx context.Context) CheckResponse {
	st := s.checker.Check(ctx, true, false)
	enabled, inst := s.installationStatus()
	return CheckResponse{Status: st, OK: true, InstallEnabled: enabled, Installation: inst}
}

// Backups returns GET /updates/backups.
func (s *Service) Backups() BackupsResponse {
	resp := BackupsResponse{
		Source:          "",
		Backups:         []BackupInfo{},
		CurrentVersion:  s.checker.CurrentVersion(),
		KeepBackups:     s.keepBackups(),
		KeepBackupsMax:  keepBackupsMax,
		RollbackEnabled: s.mode != modeDisabled,
	}
	switch s.mode {
	case modeBridge:
		resp.Source = "systemd"
		resp.Backups = s.bridgeBackups()
	case modeLocal:
		resp.Source = "local"
		resp.Backups = listLocalBackups(s.root)
	case modeDisabled:
		// 更新安装被禁用：source 与 backups 保持空，与 Python 一致。
	}
	return resp
}

// PruneLocalBackups 立即按保留上限清理本地旧备份，返回实际删除的备份版本列表。
func (s *Service) PruneLocalBackups(keep int) []string {
	if s == nil || s.mode != modeLocal {
		return nil
	}
	if keep < 0 {
		keep = 0
	}
	if keep > keepBackupsMax {
		keep = keepBackupsMax
	}
	return pruneLocalBackups(s.root, keep)
}

func (s *Service) keepBackups() int {
	data, err := s.settings.Load()
	if err != nil {
		return defaultKeepBackups
	}
	raw, ok := data["keep_backups"]
	if !ok {
		return defaultKeepBackups
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return defaultKeepBackups
	}
	if n < 0 {
		n = 0
	}
	if n > keepBackupsMax {
		n = keepBackupsMax
	}
	return n
}

// Install queues installation of the release found by the last successful
// check. In bridge mode it writes request.json; locally it starts a goroutine.
func (s *Service) Install(ctx context.Context) (QueuedResponse, error) {
	st := s.checker.Status()
	if st.LastError != "" {
		return QueuedResponse{}, &RequestError{Message: "请先成功检查更新"}
	}
	if !st.UpdateAvailable {
		return QueuedResponse{}, &RequestError{Message: "当前没有可安装的新版本"}
	}
	if st.LatestTag == "" || st.ReleaseURL == "" {
		return QueuedResponse{}, &RequestError{Message: "请先点击立即检查更新"}
	}
	if s.mode == modeDisabled {
		return QueuedResponse{}, &RequestError{Message: "安装更新服务尚未配置"}
	}
	target, ok := normalizeReleaseTag(st.LatestTag)
	if !ok || !IsNewer(target, s.checker.CurrentVersion()) {
		return QueuedResponse{}, &RequestError{Message: "目标版本无效或不高于当前版本"}
	}
	if s.mode == modeBridge {
		return s.enqueueBridge("install", target, "更新任务已排队")
	}
	return s.enqueueLocalInstall(target)
}

// Rollback queues restoring a complete backup. version is the backup's
// Version field (the previous installed version), with or without a "v".
func (s *Service) Rollback(ctx context.Context, version string) (QueuedResponse, error) {
	if strings.TrimSpace(version) == "" {
		return QueuedResponse{}, &RequestError{Message: "请选择要回退的版本"}
	}
	if s.mode == modeDisabled {
		return QueuedResponse{}, &RequestError{Message: "安装更新服务尚未配置"}
	}
	target, ok := normalizeTarget(version)
	if !ok {
		return QueuedResponse{}, &RequestError{Message: "回退目标版本无效"}
	}
	if curTag := tagOf(s.checker.CurrentVersion()); curTag != "" && curTag == "v"+target {
		return QueuedResponse{}, &RequestError{Message: "回退目标与当前版本相同"}
	}
	if s.mode == modeBridge {
		found := false
		for _, b := range s.bridgeBackups() {
			if b.Complete && b.Version == target {
				found = true
				break
			}
		}
		if !found {
			return QueuedResponse{}, &RequestError{Message: fmt.Sprintf("没有可回退到 %s 的完整备份", target)}
		}
		return s.enqueueBridge("rollback", target, "回退任务已排队")
	}
	if _, ok := findLocalBackup(s.root, target); !ok {
		return QueuedResponse{}, &RequestError{Message: fmt.Sprintf("没有可回退到 %s 的完整备份", target)}
	}
	return s.enqueueLocalRollback(target)
}
