package updater

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
)

const (
	checkIntervalSeconds = 24 * 60 * 60
	startupWindowSeconds = 60 * 60
	startupBudget        = 6
	startupChecksKept    = 12
	lastErrorMaxLen      = 240
	statusTimeLayout     = "2006-01-02 15:04:05"
)

// Status is the JSON shape of GET /updates and POST /updates/check (which adds
// ok/install_enabled/installation on top). Optional fields are always present,
// using empty strings / null, matching the Python gateway.
type Status struct {
	CurrentVersion  string  `json:"current_version"`
	LatestVersion   *string `json:"latest_version"`
	UpdateAvailable bool    `json:"update_available"`
	Enabled         bool    `json:"enabled"`
	Checking        bool    `json:"checking"`
	LastAttempt     string  `json:"last_attempt"`
	LastSuccess     string  `json:"last_success"`
	LastError       string  `json:"last_error"`
	ReleaseURL      string  `json:"release_url"`
	LatestTag       string  `json:"latest_tag"`
	PublishedAt     string  `json:"published_at"`
	Skipped         string  `json:"skipped,omitempty"`
}

// Latest is the release information remembered from a successful check. Only
// version is ever persisted; URL/tag stay in memory.
type Latest struct {
	Version     string
	Tag         string
	URL         string
	PublishedAt string
	Newer       bool
}

// Checker owns release discovery and the throttle/startup-budget state. All
// mutable fields are guarded by mu; checkMu serialises check executions so a
// concurrent manual check is skipped ("already running") instead of queued.
type Checker struct {
	settings       *core.Settings
	accountsDir    string
	currentVersion string
	repo           string
	apiURL         string
	latestURL      string
	client         *http.Client
	now            func() time.Time
	timeout        time.Duration
	logf           func(string, ...any)

	checkMu sync.Mutex
	mu      sync.Mutex

	checking      bool
	latest        Latest
	lastAttempt   float64
	lastSuccess   float64
	lastError     string
	startupChecks []float64
}

func epoch(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

func epochTime(sec float64) time.Time {
	whole := math.Floor(sec)
	nsec := (sec - whole) * 1e9
	return time.Unix(int64(whole), int64(nsec))
}

func formatEpoch(sec float64) string {
	if sec <= 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		return ""
	}
	return epochTime(sec).Local().Format(statusTimeLayout)
}

func parseEpoch(raw json.RawMessage) float64 {
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0
	}
	if f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

type checkerSnapshot struct {
	lastAttempt   float64
	lastSuccess   float64
	startupChecks []float64
	latestVersion string
}

func loadCheckerState(settings *core.Settings, currentVersion string) (checkerSnapshot, Latest) {
	var snap checkerSnapshot
	var latest Latest
	data, err := settings.Load()
	if err != nil {
		return snap, latest
	}
	raw, ok := data["update_check_state"]
	if !ok {
		return snap, latest
	}
	obj := core.RawObject(raw)
	if obj == nil {
		return snap, latest
	}
	snap.lastAttempt = parseEpoch(obj["last_attempt"])
	snap.lastSuccess = parseEpoch(obj["last_success"])
	snap.latestVersion = truncateRunes(strings.TrimSpace(core.RawString(obj, "latest_version")), 32)
	for _, item := range core.RawArray(obj, "startup_checks") {
		if ts := parseEpoch(item); ts > 0 {
			snap.startupChecks = append(snap.startupChecks, ts)
		}
	}
	sort.Float64s(snap.startupChecks)
	if len(snap.startupChecks) > startupChecksKept {
		snap.startupChecks = append([]float64(nil), snap.startupChecks[len(snap.startupChecks)-startupChecksKept:]...)
	}
	if snap.latestVersion != "" {
		latest = Latest{Version: snap.latestVersion, Newer: IsNewer(snap.latestVersion, currentVersion)}
	}
	return snap, latest
}

func newChecker(settings *core.Settings, accountsDir, currentVersion, repo, apiURL, latestURL string, client *http.Client, now func() time.Time, timeout time.Duration, logf func(string, ...any)) *Checker {
	if now == nil {
		now = time.Now
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	c := &Checker{
		settings:       settings,
		accountsDir:    accountsDir,
		currentVersion: currentVersion,
		repo:           repo,
		apiURL:         apiURL,
		latestURL:      latestURL,
		client:         client,
		now:            now,
		timeout:        timeout,
		logf:           logf,
	}
	snap, latest := loadCheckerState(settings, currentVersion)
	c.lastAttempt = snap.lastAttempt
	c.lastSuccess = snap.lastSuccess
	c.startupChecks = snap.startupChecks
	c.latest = latest
	return c
}

func (c *Checker) enabled() bool {
	data, err := c.settings.Load()
	if err != nil {
		return false
	}
	return core.RawBool(data, "update_check_enabled")
}

// proxyURL resolves the configured proxy slot for this check. Disabled,
// missing or unknown slots fall back to a direct request.
func (c *Checker) proxyURL() string {
	data, err := c.settings.Load()
	if err != nil {
		return ""
	}
	id := truncateRunes(strings.TrimSpace(core.RawString(data, "update_check_proxy_slot")), 64)
	if id == "" {
		return ""
	}
	slot := core.FindProxySlot(c.accountsDir, id)
	if slot == nil || !slot.Enabled {
		return ""
	}
	return strings.TrimSpace(slot.URL)
}

func (c *Checker) persist(patch map[string]any) {
	if err := c.settings.Merge(map[string]any{"update_check": patch}); err != nil {
		if c.logf != nil {
			c.logf("updater: save check state: %v", err)
		}
	}
}

func (c *Checker) startupDueLocked(now float64) bool {
	if now-c.lastAttempt < checkIntervalSeconds {
		return false
	}
	cutoff := now - startupWindowSeconds
	count := 0
	for _, ts := range c.startupChecks {
		if ts > cutoff {
			count++
		}
	}
	return count < startupBudget
}

// Status returns a snapshot of the checker. It never performs network I/O.
func (c *Checker) Status() Status {
	enabled := c.enabled()
	c.mu.Lock()
	defer c.mu.Unlock()
	st := Status{
		CurrentVersion:  c.currentVersion,
		UpdateAvailable: c.latest.Version != "" && IsNewer(c.latest.Version, c.currentVersion),
		Enabled:         enabled,
		Checking:        c.checking,
		LastAttempt:     formatEpoch(c.lastAttempt),
		LastSuccess:     formatEpoch(c.lastSuccess),
		LastError:       c.lastError,
		ReleaseURL:      c.latest.URL,
		LatestTag:       c.latest.Tag,
		PublishedAt:     c.latest.PublishedAt,
	}
	if c.latest.Version != "" {
		v := c.latest.Version
		st.LatestVersion = &v
	}
	return st
}

// CurrentVersion returns the version this Service compares against.
func (c *Checker) CurrentVersion() string { return c.currentVersion }

// Check runs one discovery pass. manual reads skip the throttle and startup
// budget (the panel's "check now" button). Automatic checks return a Skipped
// reason without touching the network when disabled, throttled, out of
// startup budget, or when another check is already in flight.
func (c *Checker) Check(ctx context.Context, manual, startup bool) Status {
	if ctx == nil {
		ctx = context.Background()
	}
	if !manual {
		if !c.enabled() {
			st := c.Status()
			st.Skipped = "disabled"
			return st
		}
		nowF := epoch(c.now())
		if startup {
			c.mu.Lock()
			if !c.startupDueLocked(nowF) {
				c.mu.Unlock()
				st := c.Status()
				st.Skipped = "startup budget spent"
				return st
			}
			c.startupChecks = append(c.startupChecks, nowF)
			sort.Float64s(c.startupChecks)
			if len(c.startupChecks) > startupChecksKept {
				c.startupChecks = append([]float64(nil), c.startupChecks[len(c.startupChecks)-startupChecksKept:]...)
			}
			stamps := append([]float64(nil), c.startupChecks...)
			c.mu.Unlock()
			c.persist(map[string]any{"startup_checks": stamps})
		} else {
			c.mu.Lock()
			due := nowF-c.lastAttempt >= checkIntervalSeconds
			c.mu.Unlock()
			if !due {
				st := c.Status()
				st.Skipped = "not due yet"
				return st
			}
		}
	}
	if !c.checkMu.TryLock() {
		st := c.Status()
		st.Skipped = "already running"
		return st
	}
	defer c.checkMu.Unlock()

	c.mu.Lock()
	c.checking = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.checking = false
		c.mu.Unlock()
	}()

	attempt := epoch(c.now())
	c.mu.Lock()
	c.lastAttempt = attempt
	c.mu.Unlock()

	releases, err := c.fetchReleases(ctx)
	if err != nil {
		desc := truncateRunes(describeFailure(err), lastErrorMaxLen)
		c.mu.Lock()
		c.lastError = desc
		c.mu.Unlock()
		// A failed check remembers only last_attempt; latest and last_success
		// stay as they were.
		c.persist(map[string]any{"last_attempt": attempt})
		if c.logf != nil {
			c.logf("updater: check failed: %s", desc)
		}
		return c.Status()
	}

	version, tag, releaseURL, publishedAt, ok := PickLatest(releases)
	c.mu.Lock()
	if ok {
		c.latest = Latest{
			Version:     version,
			Tag:         tag,
			URL:         releaseURL,
			PublishedAt: publishedAt,
			Newer:       IsNewer(version, c.currentVersion),
		}
	} else {
		c.latest = Latest{}
	}
	c.lastError = ""
	c.lastSuccess = attempt
	c.mu.Unlock()

	patch := map[string]any{"last_attempt": attempt, "last_success": attempt}
	if ok && version != "" {
		patch["latest_version"] = version
	}
	c.persist(patch)
	return c.Status()
}

func (c *Checker) fetchReleases(ctx context.Context) ([]Release, error) {
	client, cleanup := clientFor(c.client, c.proxyURL())
	defer cleanup()
	return fetchReleases(ctx, client, c.apiURL, c.latestURL, c.timeout)
}
