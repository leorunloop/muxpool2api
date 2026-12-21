package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"muxpool2api/backend/internal/updater"
)

func newUpdatesTestService(t *testing.T, apiURL, latestURL string) *updater.Service {
	t.Helper()
	svc := updater.New(updater.Options{
		AccountsDir:      t.TempDir(),
		Version:          "1.0.0",
		ReleasesAPIURL:   apiURL,
		LatestReleaseURL: latestURL,
		Timeout:          2 * time.Second,
	})
	t.Cleanup(svc.Close)
	return svc
}

func TestUpdatesRoutesRequirePanelSession(t *testing.T) {
	env := newTestEnv(t, testDist())
	env.gateway.data.updates = newUpdatesTestService(t, "http://127.0.0.1:1/api", "http://127.0.0.1:1/latest")
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { env.gateway.data.updatesRoute(w, r) })

	rec := serve(h, http.MethodGet, "/updates", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /updates without panel token = %d, want 401", rec.Code)
	}
}

func TestUpdatesRoutesHappyPathAndRefusals(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v1.0.0"}]`))
	}))
	defer upstream.Close()

	env := newTestEnv(t, testDist())
	env.gateway.data.updates = newUpdatesTestService(t, upstream.URL+"/api", upstream.URL+"/latest")
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { env.gateway.data.updatesRoute(w, r) })
	auth := authHeaders(login(t, env.gateway))

	rec := serve(h, http.MethodGet, "/updates", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /updates = %d: %s", rec.Code, rec.Body.String())
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status["current_version"] != "1.0.0" {
		t.Fatalf("current_version = %v", status["current_version"])
	}
	for _, key := range []string{"update_available", "enabled", "checking", "install_enabled", "installation"} {
		if _, ok := status[key]; !ok {
			t.Fatalf("GET /updates missing %q", key)
		}
	}

	rec = serve(h, http.MethodGet, "/updates/backups", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /updates/backups = %d: %s", rec.Code, rec.Body.String())
	}

	rec = serve(h, http.MethodPost, "/updates/check", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /updates/check = %d: %s", rec.Code, rec.Body.String())
	}
	var check map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &check); err != nil {
		t.Fatal(err)
	}
	if check["ok"] != true {
		t.Fatalf("check ok = %v", check["ok"])
	}

	// No newer release is available: install must be refused with 409 and a msg.
	rec = serve(h, http.MethodPost, "/updates/install", auth)
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /updates/install = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"ok":false`) || !strings.Contains(rec.Body.String(), "没有可安装") {
		t.Fatalf("install refusal body = %s", rec.Body.String())
	}

	rec = serve(h, http.MethodPost, "/updates/rollback", auth)
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /updates/rollback without version = %d: %s", rec.Code, rec.Body.String())
	}

	rec = serve(h, http.MethodGet, "/updates/check", auth)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /updates/check = %d, want 404", rec.Code)
	}
	rec = serve(h, http.MethodGet, "/updates/nope", auth)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /updates/nope = %d, want 404", rec.Code)
	}
}
