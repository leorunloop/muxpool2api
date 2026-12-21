package updater

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

func TestIsStableTagAndIsNewer(t *testing.T) {
	for _, tag := range []string{"v1.0.0", "v1.2.3", "v0.0.1"} {
		if !IsStableTag(tag) {
			t.Errorf("IsStableTag(%q) = false, want true", tag)
		}
	}
	for _, tag := range []string{"1.2.3", "v1.2", "v1.2.3-rc1", "v1.2.3+build", "v01.2.3", "vv1.2.3", ""} {
		if IsStableTag(tag) {
			t.Errorf("IsStableTag(%q) = true, want false", tag)
		}
	}
	if !IsNewer("1.2.4", "1.2.3") {
		t.Error("1.2.4 should be newer than 1.2.3")
	}
	if !IsNewer("v2.0.0", "1.99.99") {
		t.Error("v2.0.0 should be newer than 1.99.99")
	}
	if IsNewer("1.2.3", "1.2.3") || IsNewer("1.2.3-rc1", "1.2.3") || IsNewer("dev", "1.2.3") {
		t.Error("equal, prerelease or dev must never compare as newer")
	}
}

func TestNormalizeTargetAndRepository(t *testing.T) {
	if got, ok := normalizeTarget(" v1.2.3 "); !ok || got != "1.2.3" {
		t.Errorf("normalizeTarget(v1.2.3) = %q,%v", got, ok)
	}
	if _, ok := normalizeTarget("1.2.3-rc1"); ok {
		t.Error("prerelease target must be rejected")
	}
	if _, ok := normalizeTarget("vv1.2.3"); ok {
		t.Error("double v target must be rejected")
	}
	if !ValidRepository("leorunloop/muxpool2api") || ValidRepository("bad repo") || ValidRepository("a/b/c") {
		t.Error("repository validation does not match the strict whitelist")
	}
}

func TestPickLatestIgnoresDraftsAndPrereleases(t *testing.T) {
	releases := []Release{
		{TagName: "v9.9.9", Draft: true, HTMLURL: "https://github.com/a/b/releases/tag/v9.9.9"},
		{TagName: "v9.8.0", Prerelease: true},
		{TagName: "v1.12.0", HTMLURL: "https://github.com/leorunloop/muxpool2api/releases/tag/v1.12.0", PublishedAt: "2026-12-01T00:00:00Z"},
		{TagName: "v1.11.1", HTMLURL: "https://github.com/leorunloop/muxpool2api/releases/tag/v1.11.1"},
		{TagName: "not-a-version"},
	}
	version, tag, url, published, ok := PickLatest(releases)
	if !ok || version != "1.12.0" || tag != "v1.12.0" || url == "" || published != "2026-12-01T00:00:00Z" {
		t.Fatalf("PickLatest = %q %q %q %q %v", version, tag, url, published, ok)
	}
	if _, _, _, _, ok := PickLatest([]Release{{TagName: "v1.0.0-rc1"}}); ok {
		t.Error("PickLatest must find nothing when only prereleases exist")
	}
}

func TestFetchReleasesFallsBackToLatestRedirect(t *testing.T) {
	var latestHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "/latest":
			latestHits.Add(1)
			w.Header().Set("Location", "/leorunloop/muxpool2api/releases/tag/v1.11.0")
			w.WriteHeader(http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	releases, err := fetchReleases(context.Background(), srv.Client(), srv.URL+"/api", srv.URL+"/latest", 2*time.Second)
	if err != nil {
		t.Fatalf("fetchReleases: %v", err)
	}
	if len(releases) != 1 || releases[0].TagName != "v1.11.0" {
		t.Fatalf("fallback release = %+v", releases)
	}
	if latestHits.Load() != 1 {
		t.Errorf("latest fallback hits = %d, want 1", latestHits.Load())
	}
}

func TestFetchReleasesMalformedAPIWithholdsFallback(t *testing.T) {
	var latestHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			_, _ = w.Write([]byte(`{"not":"an array"}`))
		case "/latest":
			latestHits.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if _, err := fetchReleases(context.Background(), srv.Client(), srv.URL+"/api", srv.URL+"/latest", 2*time.Second); err == nil {
		t.Fatal("malformed API document must not fall back or succeed")
	}
	if latestHits.Load() != 0 {
		t.Errorf("latest fallback hits = %d, want 0", latestHits.Load())
	}
}

func newTestChecker(t *testing.T, srv *httptest.Server, now func() time.Time) *Checker {
	t.Helper()
	dir := t.TempDir()
	settings := core.OpenSettings(dir)
	if err := settings.Merge(map[string]any{"update_check_enabled": true}); err != nil {
		t.Fatalf("settings merge: %v", err)
	}
	c := newChecker(settings, dir, "1.0.0", "leorunloop/muxpool2api", srv.URL+"/api", srv.URL+"/latest",
		srv.Client(), now, 2*time.Second, nil)
	return c
}

func TestCheckerStartupBudgetBlocksAfterSixAttempts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v1.11.0"}]`))
	}))
	defer srv.Close()
	now := time.Unix(1_800_000_000, 0)
	c := newTestChecker(t, srv, func() time.Time { return now })

	c.mu.Lock()
	c.lastAttempt = 0
	c.startupChecks = nil
	for i := 0; i < startupBudget; i++ {
		c.startupChecks = append(c.startupChecks, epoch(now)-float64(i+1))
	}
	c.mu.Unlock()
	if c.startupDueLocked(epoch(now)) {
		t.Fatal("startupDueLocked = true when the 1h budget is full")
	}
	st := c.Check(context.Background(), false, true)
	if st.Skipped != "startup budget spent" {
		t.Fatalf("startup check skipped = %q, want startup budget spent", st.Skipped)
	}
	// Manual checks are never throttled by the startup budget.
	if st := c.Check(context.Background(), true, true); st.Skipped != "" {
		t.Fatalf("manual check skipped = %q", st.Skipped)
	}

	// Old attempts drop out of the window, and an old last attempt frees the throttle.
	c.mu.Lock()
	c.startupChecks = []float64{epoch(now) - startupWindowSeconds - 1}
	c.lastAttempt = epoch(now) - checkIntervalSeconds - 1
	c.mu.Unlock()
	if !c.startupDueLocked(epoch(now)) {
		t.Fatal("startupDueLocked = false after the window and 24h interval passed")
	}
}

func TestCheckerDisabledAndSuccessfulManualCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v1.11.0","html_url":"https://github.com/leorunloop/muxpool2api/releases/tag/v1.11.0"}]`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	settings := core.OpenSettings(dir)
	c := newChecker(settings, dir, "1.0.0", "leorunloop/muxpool2api", srv.URL+"/api", srv.URL+"/latest", srv.Client(), time.Now, 2*time.Second, nil)
	if st := c.Check(context.Background(), false, false); st.Skipped != "disabled" {
		t.Fatalf("disabled check skipped = %q", st.Skipped)
	}
	st := c.Check(context.Background(), true, false)
	if st.LatestVersion == nil || *st.LatestVersion != "1.11.0" || !st.UpdateAvailable || st.LastError != "" {
		t.Fatalf("manual check status = %+v", st)
	}
}

func TestServiceStatusCheckAndInstallRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v1.0.0"}]`))
	}))
	defer srv.Close()

	svc := New(Options{
		AccountsDir:      t.TempDir(),
		Version:          "1.0.0",
		ReleasesAPIURL:   srv.URL + "/api",
		LatestReleaseURL: srv.URL + "/latest",
		Client:           srv.Client(),
		Timeout:          2 * time.Second,
	})
	t.Cleanup(svc.Close)

	st := svc.Status()
	if st.CurrentVersion != "1.0.0" || st.LatestVersion != nil || st.UpdateAvailable {
		t.Fatalf("initial Status = %+v", st)
	}
	chk := svc.CheckNow(context.Background())
	if !chk.OK || chk.LatestVersion == nil || *chk.LatestVersion != "1.0.0" {
		t.Fatalf("CheckNow = %+v", chk)
	}
	if _, err := svc.Install(context.Background()); err == nil {
		t.Fatal("Install without an available update should be refused")
	} else {
		var reqErr *RequestError
		if !errors.As(err, &reqErr) || !strings.Contains(reqErr.Message, "没有可安装") {
			t.Fatalf("Install error = %v", err)
		}
	}
	if _, err := svc.Rollback(context.Background(), ""); err == nil {
		t.Fatal("Rollback with an empty version should be refused")
	}
	b := svc.Backups()
	if b.CurrentVersion != "1.0.0" || b.KeepBackupsMax <= 0 {
		t.Fatalf("Backups = %+v", b)
	}
	svc.Close()
}

func TestServiceCheckFailureKeepsLastSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusBadGateway)
	}))
	defer srv.Close()
	svc := New(Options{AccountsDir: t.TempDir(), Version: "1.0.0", ReleasesAPIURL: srv.URL + "/api", LatestReleaseURL: srv.URL + "/latest", Client: srv.Client(), Timeout: time.Second})
	t.Cleanup(svc.Close)
	chk := svc.CheckNow(context.Background())
	if chk.LastError == "" || chk.LastSuccess != "" || chk.UpdateAvailable {
		t.Fatalf("failed check status = %+v", chk.Status)
	}
}
