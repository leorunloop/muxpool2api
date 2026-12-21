package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"muxpool2api/backend/internal/core"
)

const (
	agentsSrvLocalAddr  = "127.0.0.1:43123"
	agentsSrvRemoteAddr = "10.1.2.3:43123"
)

// agentsSrvEnv installs the test hooks (temp home, non-container probe) and
// builds a DataPlane with its own accounts dir. Everything is restored on
// cleanup so no test touches the real HOME.
type agentsSrvEnv struct {
	dp    *DataPlane
	token string
	home  string
}

func newAgentsSrvEnv(t *testing.T) *agentsSrvEnv {
	t.Helper()
	prevHome, prevProbe := agentsHomeDir, agentsContainerProbe
	home := t.TempDir()
	agentsHomeDir = func() string { return home }
	agentsContainerProbe = func() bool { return false }
	t.Cleanup(func() {
		agentsHomeDir = prevHome
		agentsContainerProbe = prevProbe
	})
	dp := newTestPlane(t, "")
	token := dp.sessions.Create()
	if token == "" {
		t.Fatal("failed to create a panel session")
	}
	return &agentsSrvEnv{dp: dp, token: token, home: home}
}

func agentsSrvRequest(t *testing.T, dp *DataPlane, method, target, remote, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	req.Host = "127.0.0.1:5555"
	req.RemoteAddr = remote
	if token != "" {
		req.Header.Set(panelTokenHeader, token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	if !dp.agentsRoute(rec, req) {
		t.Fatalf("agentsRoute did not handle %s %s", method, target)
	}
	return rec
}

func agentsSrvJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("response is not a JSON object: %v: %s", err, rec.Body.String())
	}
	return out
}

func agentsSrvStringList(t *testing.T, value any) []string {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("expected a JSON array, got %T (%v)", value, value)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, isString := item.(string)
		if !isString {
			t.Fatalf("expected string array item, got %T", item)
		}
		out = append(out, s)
	}
	return out
}

// TestAgentsPanelAuthRequired checks the panel gate on every non-CLI route,
// including nonexistent /agents/* paths (Python requires the token first).
func TestAgentsPanelAuthRequired(t *testing.T) {
	env := newAgentsSrvEnv(t)
	paths := []string{"/agents", "/agents/available", "/agents/model-selection", "/agents/apply", "/agents/restore", "/agents/unknown"}
	for _, path := range paths {
		for _, token := range []string{"", "not-a-session-token"} {
			rec := agentsSrvRequest(t, env.dp, http.MethodGet, path, agentsSrvLocalAddr, token, "")
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("GET %s token=%q: status = %d, want 401 (body %s)", path, token, rec.Code, rec.Body.String())
			}
		}
	}
	// POST without a token is also 401, not 404 or a body error.
	for _, path := range []string{"/agents/apply", "/agents/restore", "/agents/model-selection"} {
		rec := agentsSrvRequest(t, env.dp, http.MethodPost, path, agentsSrvLocalAddr, "", "{}")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("POST %s without token: status = %d, want 401", path, rec.Code)
		}
	}
	// With a valid token the unknown path reaches the router's 404.
	rec := agentsSrvRequest(t, env.dp, http.MethodGet, "/agents/unknown", agentsSrvLocalAddr, env.token, "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("authenticated unknown path status = %d, want 404", rec.Code)
	}
}

// TestAgentsAvailableCheapCheck checks the cheap availability probe: source
// and deployment form only, no home resolution and no client probing.
func TestAgentsAvailableCheapCheck(t *testing.T) {
	env := newAgentsSrvEnv(t)

	prevHome := agentsHomeDir
	agentsHomeDir = func() string {
		t.Errorf("agentsHomeDir must not be called by /agents/available")
		return ""
	}
	rec := agentsSrvRequest(t, env.dp, http.MethodGet, "/agents/available", agentsSrvLocalAddr, env.token, "")
	agentsHomeDir = prevHome
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if out := agentsSrvJSON(t, rec); out["enabled"] != true {
		t.Errorf("loopback available = %v, want true", out["enabled"])
	}

	rec = agentsSrvRequest(t, env.dp, http.MethodGet, "/agents/available", agentsSrvRemoteAddr, env.token, "")
	if out := agentsSrvJSON(t, rec); out["enabled"] != false {
		t.Errorf("remote available = %v, want false", out["enabled"])
	}

	agentsContainerProbe = func() bool { return true }
	rec = agentsSrvRequest(t, env.dp, http.MethodGet, "/agents/available", agentsSrvLocalAddr, env.token, "")
	if out := agentsSrvJSON(t, rec); out["enabled"] != false {
		t.Errorf("container available = %v, want false", out["enabled"])
	}
	agentsContainerProbe = func() bool { return false }

	// Only GET/HEAD are routed for available.
	rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/available", agentsSrvLocalAddr, env.token, "{}")
	if rec.Code != http.StatusNotFound {
		t.Errorf("POST /agents/available status = %d, want 404", rec.Code)
	}
}

// TestAgentsOverviewShape checks the overview payload: six clients, selection
// fields, key list and the gateway hint, plus the disabled-when-remote shape.
func TestAgentsOverviewShape(t *testing.T) {
	env := newAgentsSrvEnv(t)
	rec := agentsSrvRequest(t, env.dp, http.MethodGet, "/agents", agentsSrvLocalAddr, env.token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	out := agentsSrvJSON(t, rec)
	if out["enabled"] != true {
		t.Errorf("enabled = %v, want true", out["enabled"])
	}
	clients, ok := out["clients"].([]any)
	if !ok {
		t.Fatalf("clients missing or not an array: %v", out["clients"])
	}
	if len(clients) != 6 {
		t.Errorf("clients count = %d, want 6", len(clients))
	}
	gotIDs := map[string]bool{}
	for _, item := range clients {
		client, _ := item.(map[string]any)
		id, _ := client["id"].(string)
		gotIDs[id] = true
		for _, field := range []string{"label", "desc", "protocol", "installed", "configured", "config_paths"} {
			if _, present := client[field]; !present {
				t.Errorf("client %q missing field %q", id, field)
			}
		}
	}
	for _, want := range []string{"claude-code", "codex", "opencode", "dsh", "crush", "zcode"} {
		if !gotIDs[want] {
			t.Errorf("clients missing %q", want)
		}
	}
	if sel := agentsSrvStringList(t, out["selected_models"]); len(sel) != 0 {
		t.Errorf("selected_models = %v, want empty", sel)
	}
	if out["models_configured"] != false {
		t.Errorf("models_configured = %v, want false", out["models_configured"])
	}
	if emb := agentsSrvStringList(t, out["model_embedding_clients"]); strings.Join(emb, ",") != "crush,dsh,opencode,zcode" {
		t.Errorf("model_embedding_clients = %v", emb)
	}
	if _, present := out["keys"]; !present {
		t.Errorf("keys field missing")
	}
	if out["global_key_set"] != false || out["auth_required"] != false {
		t.Errorf("global_key_set=%v auth_required=%v, want false/false", out["global_key_set"], out["auth_required"])
	}
	gateway, _ := out["gateway"].(map[string]any)
	if gateway["base_url"] != "http://127.0.0.1:5555/v1" {
		t.Errorf("gateway.base_url = %v", gateway["base_url"])
	}

	// Remote (with a valid panel token) gets the Python-shaped denial object.
	rec = agentsSrvRequest(t, env.dp, http.MethodGet, "/agents", agentsSrvRemoteAddr, env.token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("remote overview status = %d", rec.Code)
	}
	out = agentsSrvJSON(t, rec)
	if out["enabled"] != false || out["reason"] != agentsDeniedMessage {
		t.Errorf("remote overview = %v", out)
	}
	if _, hasClients := out["clients"]; hasClients {
		t.Errorf("remote denial must not include clients")
	}

	// A container deployment is denied the same way.
	agentsContainerProbe = func() bool { return true }
	rec = agentsSrvRequest(t, env.dp, http.MethodGet, "/agents", agentsSrvLocalAddr, env.token, "")
	agentsContainerProbe = func() bool { return false }
	if out := agentsSrvJSON(t, rec); out["enabled"] != false {
		t.Errorf("container overview enabled = %v, want false", out["enabled"])
	}
}

// TestAgentsModelSelectionHTTP round-trips the selection through the real
// handlers: POST validates and cleans, GET reads it back.
func TestAgentsModelSelectionHTTP(t *testing.T) {
	env := newAgentsSrvEnv(t)

	rec := agentsSrvRequest(t, env.dp, http.MethodGet, "/agents/model-selection", agentsSrvLocalAddr, env.token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("fresh GET status = %d", rec.Code)
	}
	out := agentsSrvJSON(t, rec)
	if out["configured"] != false || len(agentsSrvStringList(t, out["selected_models"])) != 0 {
		t.Errorf("fresh selection = %v", out)
	}

	rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/model-selection", agentsSrvLocalAddr, env.token, `{"models":["a"," b ","a","",7]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST status = %d, body = %s", rec.Code, rec.Body.String())
	}
	out = agentsSrvJSON(t, rec)
	if out["ok"] != true || out["configured"] != true {
		t.Errorf("POST result = %v", out)
	}
	if got := agentsSrvStringList(t, out["selected_models"]); strings.Join(got, ",") != "a,b" {
		t.Errorf("cleaned selection = %v, want [a b]", got)
	}

	rec = agentsSrvRequest(t, env.dp, http.MethodGet, "/agents/model-selection", agentsSrvLocalAddr, env.token, "")
	out = agentsSrvJSON(t, rec)
	if out["configured"] != true || strings.Join(agentsSrvStringList(t, out["selected_models"]), ",") != "a,b" {
		t.Errorf("GET after POST = %v", out)
	}

	for _, body := range []string{"{}", `{"models":"nope"}`, "not json", `{"models":`} {
		rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/model-selection", agentsSrvLocalAddr, env.token, body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST %q status = %d, want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}

	// Like the Python handler, model-selection has no loopback guard.
	rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/model-selection", agentsSrvRemoteAddr, env.token, `{"models":["c"]}`)
	if rec.Code != http.StatusOK {
		t.Errorf("remote model-selection status = %d, want 200", rec.Code)
	}
}

// TestAgentsApplyRestoreHTTP drives POST /agents/apply and POST /agents/restore
// end-to-end against a temp HOME and checks the HTTP response and the files.
func TestAgentsApplyRestoreHTTP(t *testing.T) {
	env := newAgentsSrvEnv(t)
	env.dp.cfg.APIKey = "sk-http-test" // the global gateway key; payload has no raw api_key field
	settingsPath := filepath.Join(env.home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o750); err != nil {
		t.Fatal(err)
	}
	original := "{\n  \"theme\": \"dark\",\n  \"env\": {\"KEEP_ME\": \"yes\"}\n}\n"
	if err := os.WriteFile(settingsPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	payload := `{"client":"claude-code","base_url":"http://127.0.0.1:9999/v1","model":"test-model","models":[{"id":"test-model","context_window":1000}]}`
	rec := agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/apply", agentsSrvLocalAddr, env.token, payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d, body = %s", rec.Code, rec.Body.String())
	}
	out := agentsSrvJSON(t, rec)
	if out["client"] != "claude-code" {
		t.Errorf("apply client = %v", out["client"])
	}
	if _, hasWarnings := out["warnings"]; !hasWarnings {
		t.Errorf("apply response is missing warnings")
	}
	files, _ := out["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("apply files = %v", out["files"])
	}
	file, _ := files[0].(map[string]any)
	if file["path"] != settingsPath {
		t.Errorf("apply file path = %v, want %s", file["path"], settingsPath)
	}

	data, err := os.ReadFile(settingsPath) //nolint:gosec // 测试读取临时 HOME 下的 fixture
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{`"ANTHROPIC_BASE_URL": "http://127.0.0.1:9999"`, `"ANTHROPIC_AUTH_TOKEN": "sk-http-test"`, `"ANTHROPIC_MODEL": "test-model"`, `"KEEP_ME": "yes"`} {
		if !strings.Contains(text, want) {
			t.Errorf("settings.json missing %q:\n%s", want, text)
		}
	}
	if info, statErr := os.Stat(settingsPath); statErr != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("settings.json mode = %v err=%v, want 0600", info.Mode().Perm(), statErr)
	}

	// Bad inputs surface as 400 with readable messages.
	bad := []string{
		`{"base_url":"http://127.0.0.1:9999","key_id":"__global"}`,
		`{"client":"claude-code","base_url":"ftp://x","key_id":"__global"}`,
		`{"client":"no-such-client","base_url":"http://127.0.0.1:9999","key_id":"__global"}`,
		`{"client":"opencode","base_url":"http://127.0.0.1:9999","key_id":"__global","models":[]}`,
		`{"client":"claude-code","base_url":"http://127.0.0.1:9999","key_id":"__global","models":"oops"}`,
	}
	for _, body := range bad {
		rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/apply", agentsSrvLocalAddr, env.token, body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("apply %s status = %d, want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}

	rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/restore", agentsSrvLocalAddr, env.token, `{"client":"claude-code"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if out := agentsSrvJSON(t, rec); out["client"] != "claude-code" {
		t.Errorf("restore client = %v", out["client"])
	}
	if got, readErr := os.ReadFile(settingsPath); readErr != nil || string(got) != original { //nolint:gosec // 同上
		t.Errorf("restore did not return the original bytes (err=%v): %s", readErr, got)
	}

	// Restoring again reports the Python-shaped 400 config error.
	rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/restore", agentsSrvLocalAddr, env.token, `{"client":"claude-code"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("second restore status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	// Missing client is a 400.
	rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/restore", agentsSrvLocalAddr, env.token, `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("restore without client status = %d, want 400", rec.Code)
	}
}

// TestAgentsLoopbackGuard covers the source / deployment gate on the guarded
// routes: apply and restore are 403 from remote or container sources.
func TestAgentsLoopbackGuard(t *testing.T) {
	env := newAgentsSrvEnv(t)
	applyBody := `{"client":"claude-code","base_url":"http://127.0.0.1:9999","api_key":"k"}`
	restoreBody := `{"client":"claude-code"}`

	for _, tc := range []struct {
		name string
		addr string
	}{
		{"remote", agentsSrvRemoteAddr},
		{"ipv4-mapped-remote", "192.168.0.5:1234"},
	} {
		rec := agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/apply", tc.addr, env.token, applyBody)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s apply status = %d, want 403", tc.name, rec.Code)
		}
		rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/restore", tc.addr, env.token, restoreBody)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s restore status = %d, want 403", tc.name, rec.Code)
		}
		// Remote without a valid token is still 401: auth comes first.
		rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/apply", tc.addr, "", applyBody)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s unauthenticated apply status = %d, want 401", tc.name, rec.Code)
		}
	}

	agentsContainerProbe = func() bool { return true }
	rec := agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/apply", agentsSrvLocalAddr, env.token, applyBody)
	if rec.Code != http.StatusForbidden {
		t.Errorf("container apply status = %d, want 403", rec.Code)
	}
	rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/restore", agentsSrvLocalAddr, env.token, restoreBody)
	if rec.Code != http.StatusForbidden {
		t.Errorf("container restore status = %d, want 403", rec.Code)
	}
	agentsContainerProbe = func() bool { return false }

	// Non-/agents paths are not claimed by agentsRoute.
	req := httptest.NewRequest(http.MethodGet, "/agentsx", nil)
	req.RemoteAddr = agentsSrvLocalAddr
	recorder := httptest.NewRecorder()
	if env.dp.agentsRoute(recorder, req) {
		t.Errorf("agentsRoute claimed /agentsx")
	}
}

// TestAgentsKeySelectionErrorPaths exercises key_id resolution through HTTP:
// unknown key ids are 400 and a missing key with auth required is 400.
func TestAgentsKeySelectionErrorPaths(t *testing.T) {
	env := newAgentsSrvEnv(t)
	path := filepath.Join(env.home, ".claude", "settings.json")
	base := `{"client":"claude-code","base_url":"http://127.0.0.1:9999","models":[{"id":"m"}],"key_id":%q}`

	rec := agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/apply", agentsSrvLocalAddr, env.token, fmt.Sprintf(base, "nope"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no configured key with id") {
		t.Errorf("unknown key id: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(path); err == nil {
		t.Errorf("failed apply should not have written %s", path)
	}
	if _, err := os.Stat(filepath.Join(env.dp.cfg.AccountsDir, core.AgentStateFilename)); err == nil {
		t.Errorf("failed apply should not have written integration state")
	}
	// Without a key and with auth off, apply falls back to the muxpool2api-local
	// placeholder and reports a warning.
	rec = agentsSrvRequest(t, env.dp, http.MethodPost, "/agents/apply", agentsSrvLocalAddr, env.token, `{"client":"claude-code","base_url":"http://127.0.0.1:9999","models":[{"id":"m"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("keyless apply status = %d, body = %s", rec.Code, rec.Body.String())
	}
	out := agentsSrvJSON(t, rec)
	warnings, _ := out["warnings"].([]any)
	if len(warnings) == 0 {
		t.Errorf("keyless apply should return a warning")
	}
}
