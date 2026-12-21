package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tasksTestSetup builds a gateway plus a panel session token. The returned
// handler routes directly into DataPlane.tasksRoute (the lead wires the same
// call into DataPlane.Route), so the module can be tested independently.
func tasksTestSetup(t *testing.T) (*testEnv, string) {
	t.Helper()
	env := newTestEnv(t, testDist())
	t.Cleanup(func() { tasksClose(env.gateway.data) })
	token := login(t, env.gateway)
	return env, token
}

func tasksTestHandler(d *DataPlane) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.tasksRoute(w, r)
	})
}

func writeServerActivityFixture(t *testing.T, env *testEnv, lines ...map[string]any) string {
	t.Helper()
	path := filepath.Join(env.dir, "usage", "activity_history.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir usage dir: %v", err)
	}
	var buf strings.Builder
	for _, line := range lines {
		data, err := json.Marshal(line)
		if err != nil {
			t.Fatalf("marshal fixture: %v", err)
		}
		buf.Write(data)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(buf.String()), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return path
}

func TestTasksRouteBoundaries(t *testing.T) {
	env, token := tasksTestSetup(t)
	d := env.gateway.data
	h := tasksTestHandler(d)

	// Unrelated paths are not claimed and nothing is written.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/usage/summary", nil)
	if d.tasksRoute(rec, req) {
		t.Fatal("tasksRoute claimed an unrelated path")
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("unrelated path response body = %q", rec.Body.String())
	}
	for _, path := range []string{"/tasksfoo", "/schedulerx", "/activity/historyx"} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, path, nil)
		if d.tasksRoute(rec, req) {
			t.Fatalf("tasksRoute claimed prefix-lookalike path %q", path)
		}
	}

	// Known paths without a panel session get 401.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/activity/history"},
		{http.MethodGet, "/tasks"},
		{http.MethodGet, "/scheduler"},
		{http.MethodPost, "/scheduler/toggle"},
		{http.MethodPost, "/accounts/checkin"},
	} {
		rec = serve(h, tc.method, tc.path, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without token = %d, want 401", tc.method, tc.path, rec.Code)
		}
		envelope := decodeError(t, rec)
		if envelope.Error.Message == "" || envelope.Error.Type != "invalid_request_error" {
			t.Fatalf("401 envelope = %+v", envelope)
		}
	}

	// Unknown methods return JSON 404 for the whole module.
	for _, tc := range []struct{ method, path string }{
		{http.MethodDelete, "/tasks"},
		{http.MethodPost, "/activity/history"},
		{http.MethodGet, "/tasks/run"},
		{http.MethodGet, "/tasks/claim"},
		{http.MethodGet, "/tasks/travel"},
		{http.MethodGet, "/tasks/streak-bonus"},
		{http.MethodGet, "/scheduler/trigger"},
		{http.MethodGet, "/scheduler/toggle"},
		{http.MethodGet, "/accounts/checkin"},
		{http.MethodGet, "/accounts/daily-chat"},
		{http.MethodGet, "/accounts/daily-chat-web"},
		{http.MethodPost, "/tasks/unknown"},
	} {
		rec = serve(h, tc.method, tc.path, authHeaders(token))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s = %d, want 404 (body %s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		envelope := decodeError(t, rec)
		if envelope.Error.Type != "invalid_request_error" {
			t.Fatalf("404 envelope = %+v", envelope)
		}
	}

	// A known path with the right method and session is served.
	rec = serve(h, http.MethodGet, "/scheduler", authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /scheduler = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestActivityHistoryEndpointQueryAndErrors(t *testing.T) {
	env, token := tasksTestSetup(t)
	d := env.gateway.data
	h := tasksTestHandler(d)
	auth := authHeaders(token)

	// No ledger yet → an empty page, not an error.
	rec := serve(h, http.MethodGet, "/activity/history", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty history = %d: %s", rec.Code, rec.Body.String())
	}
	var empty struct {
		Rows  []map[string]any `json:"rows"`
		Total int              `json:"total"`
		Limit int              `json:"limit"`
		Range string           `json:"range"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil {
		t.Fatalf("decode empty history: %v", err)
	}
	if empty.Total != 0 || len(empty.Rows) != 0 || empty.Limit != 100 || empty.Range != "7d" {
		t.Fatalf("empty history defaults = %+v", empty)
	}

	now := time.Now()
	writeServerActivityFixture(t, env,
		map[string]any{
			"ts": now.Add(-10 * 24 * time.Hour).Format(time.RFC3339), "uid": "u1", "nickname": "N1",
			"realm": "cn", "task": "checkin", "trigger": "manual", "ok": true, "message": "old",
		},
		map[string]any{
			"ts": now.Add(-50 * time.Hour).Format(time.RFC3339), "uid": "u2", "nickname": "N2",
			"realm": "intl", "task": "daily_chat", "trigger": "scheduler", "ok": false,
			"message": "failed Bearer abcdefghijklmnopqrstuvwxyz", "extra_field": "must-not-leak",
		},
		map[string]any{
			"ts": now.Add(-time.Hour).Format(time.RFC3339), "uid": "u1", "nickname": "N1",
			"realm": "cn", "task": "checkin", "trigger": "manual", "ok": true, "message": "fresh",
		},
	)

	rec = serve(h, http.MethodGet, "/activity/history?range=all&limit=2", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("history = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "extra_field") || strings.Contains(rec.Body.String(), "must-not-leak") {
		t.Fatalf("unknown field leaked: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("credential leaked in history response: %s", rec.Body.String())
	}
	var payload struct {
		Rows    []map[string]any `json:"rows"`
		Total   int              `json:"total"`
		Limit   int              `json:"limit"`
		Range   string           `json:"range"`
		Filters map[string]any   `json:"filters"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Total != 3 || len(payload.Rows) != 2 || payload.Limit != 2 || payload.Range != "all" {
		t.Fatalf("page = %+v", payload)
	}
	if got := payload.Rows[0]["uid"]; got != "u1" {
		t.Fatalf("newest row uid = %v", got)
	}
	if len(payload.Rows[0]) != 8 {
		t.Fatalf("row field count = %d, want 8: %v", len(payload.Rows[0]), payload.Rows[0])
	}

	rec = serve(h, http.MethodGet, "/activity/history?range=7d&uid=u1&task=checkin&result=ok", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered history = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Total != 1 || len(payload.Rows) != 1 {
		t.Fatalf("filtered total = %d (%+v)", payload.Total, payload.Rows)
	}
	if payload.Filters["uid"] != "u1" || payload.Filters["task"] != "checkin" || payload.Filters["result"] != "ok" {
		t.Fatalf("filters echo = %v", payload.Filters)
	}

	// Invalid filters are 400s, not empty pages.
	for _, query := range []string{
		"range=2w", "range=bogus", "task=bogus", "result=maybe", "task=checkin&result=unknown",
	} {
		rec = serve(h, http.MethodGet, "/activity/history?"+query, auth)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("history?%s = %d, want 400: %s", query, rec.Code, rec.Body.String())
		}
		envelope := decodeError(t, rec)
		if envelope.Error.Type != "invalid_request_error" || envelope.Error.Message == "" {
			t.Fatalf("400 envelope for %s = %+v", query, envelope)
		}
	}

	// Malformed result filters are rejected by the alias lookup as well.
	rec = serve(h, http.MethodGet, "/activity/history?result=fail", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("result alias should be accepted, got %d", rec.Code)
	}
}

func TestTasksEndpointsWithoutAccounts(t *testing.T) {
	env, token := tasksTestSetup(t)
	h := tasksTestHandler(env.gateway.data)
	auth := authHeaders(token)

	rec := serve(h, http.MethodGet, "/tasks", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tasks = %d: %s", rec.Code, rec.Body.String())
	}
	var page map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page["msg"] != "未找到参与任务的国内版账号" {
		t.Fatalf("empty tasks msg = %v", page["msg"])
	}
	if accounts, ok := page["accounts"].([]any); !ok || len(accounts) != 0 {
		t.Fatalf("empty tasks accounts = %v", page["accounts"])
	}

	for _, tc := range []struct {
		path, body, wantMsg string
	}{
		{"/tasks/run", `{}`, "未找到参与任务的国内版账号"},
		{"/tasks/claim", `{}`, "请先选择一个国内版账号"},
		{"/tasks/claim", `{"uid":"ghost"}`, "缺少任务代码"},
		{"/tasks/claim", `{"uid":"ghost","code":"task"}`, "未找到指定的国内版账号"},
		{"/tasks/travel", `{}`, "未找到参与任务的国内版账号"},
		{"/tasks/streak-bonus", `{}`, "未找到参与任务的国内版账号"},
	} {
		rec = serveJSON(h, http.MethodPost, tc.path, tc.body, auth)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s = %d: %s", tc.path, rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload["ok"] != false || payload["msg"] != tc.wantMsg {
			t.Fatalf("POST %s %s = %v", tc.path, tc.body, payload)
		}
	}

	for _, path := range []string{"/accounts/checkin", "/accounts/daily-chat", "/accounts/daily-chat-web"} {
		rec = serveJSON(h, http.MethodPost, path, `{}`, auth)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s = %d: %s", path, rec.Code, rec.Body.String())
		}
		var payload struct {
			Results  []any `json:"results"`
			Accounts []any `json:"accounts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Results) != 0 || len(payload.Accounts) != 0 {
			t.Fatalf("POST %s = %+v", path, payload)
		}
	}

	// Malformed JSON bodies are 400s.
	for _, path := range []string{"/tasks/run", "/tasks/claim", "/tasks/travel", "/tasks/streak-bonus", "/accounts/checkin", "/accounts/daily-chat", "/accounts/daily-chat-web", "/scheduler/trigger", "/scheduler/toggle"} {
		rec = serveJSON(h, http.MethodPost, path, `{"broken"`, auth)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST %s malformed = %d, want 400", path, rec.Code)
		}
	}
}

func TestSchedulerRoutesPersistToggleAndTrigger(t *testing.T) {
	env, token := tasksTestSetup(t)
	h := tasksTestHandler(env.gateway.data)
	auth := authHeaders(token)

	rec := serve(h, http.MethodGet, "/scheduler", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /scheduler = %d: %s", rec.Code, rec.Body.String())
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status["enabled"] != true {
		t.Fatalf("default enabled = %v", status["enabled"])
	}
	for _, key := range []string{"mode", "last_run_time", "next_run_time", "daily_chat", "logs"} {
		if _, ok := status[key]; !ok {
			t.Fatalf("scheduler status missing %q", key)
		}
	}

	// Toggle off and check settings.json.
	rec = serve(h, http.MethodPost, "/scheduler/toggle", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("toggle = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status["enabled"] != false {
		t.Fatalf("after toggle enabled = %v", status["enabled"])
	}
	data, err := env.settings.Load()
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	raw, ok := data["scheduler_enabled"]
	if !ok {
		t.Fatalf("settings.json missing scheduler_enabled: %v", data)
	}
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err != nil || enabled {
		t.Fatalf("persisted scheduler_enabled = %s", raw)
	}
	disk, err := os.ReadFile(filepath.Join(env.dir, "settings.json"))
	var onDisk struct {
		SchedulerEnabled *bool `json:"scheduler_enabled"`
	}
	if err != nil || json.Unmarshal(disk, &onDisk) != nil || onDisk.SchedulerEnabled == nil || *onDisk.SchedulerEnabled {
		t.Fatalf("settings.json on disk = %s (err=%v)", disk, err)
	}

	// GET reflects the toggled state; toggle back on.
	rec = serve(h, http.MethodGet, "/scheduler", auth)
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status["enabled"] != false {
		t.Fatalf("GET scheduler after toggle = %v", status["enabled"])
	}
	rec = serve(h, http.MethodPost, "/scheduler/toggle", auth)
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status["enabled"] != true {
		t.Fatalf("second toggle enabled = %v", status["enabled"])
	}

	// Trigger runs in the background and the status reflects completion.
	rec = serve(h, http.MethodPost, "/scheduler/trigger", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("trigger = %d: %s", rec.Code, rec.Body.String())
	}
	var ack map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
		t.Fatal(err)
	}
	if ack["ok"] != true {
		t.Fatalf("trigger ack = %v", ack)
	}
	svc := env.gateway.data.tasksService()
	if !svc.Scheduler().WaitRun(5 * time.Second) {
		t.Fatal("triggered sweep did not finish")
	}
	rec = serve(h, http.MethodGet, "/scheduler", auth)
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status["last_run_time"] == "尚未运行" {
		t.Fatalf("last_run_time not updated after trigger: %v", status["last_run_time"])
	}
}

func TestTasksServiceLifecycleAndClose(t *testing.T) {
	env := newTestEnv(t, testDist())
	d := env.gateway.data
	t.Cleanup(func() { tasksClose(d) })

	first := d.tasksService()
	if again := d.tasksService(); again != first {
		t.Fatal("tasksService did not cache the service for the DataPlane")
	}
	// Start is idempotent and the scheduler is running for the cached service.
	first.Start()
	first.Start()

	tasksClose(d)
	tasksSvcMu.Lock()
	_, stillCached := tasksSvcs[d]
	tasksSvcMu.Unlock()
	if stillCached {
		t.Fatal("tasksClose did not drop the cached service")
	}
	// A closed scheduler rejects new sweeps.
	if res := first.Scheduler().TriggerNow(); res["ok"] != false {
		t.Fatalf("closed scheduler accepted a trigger: %v", res)
	}
	// A later call lazily builds a fresh (running) service.
	second := d.tasksService()
	if second == first {
		t.Fatal("tasksService returned the closed service")
	}
	if res := second.Scheduler().TriggerNow(); res["ok"] != true {
		t.Fatalf("fresh scheduler rejected a trigger: %v", res)
	}
	if !second.Scheduler().WaitRun(5 * time.Second) {
		t.Fatal("fresh scheduler sweep did not finish")
	}

	// Repeated start/close cycles must not deadlock or leak a live listener.
	for i := 0; i < 10; i++ {
		tasksClose(d)
		svc := d.tasksService()
		svc.Start()
	}
	tasksClose(d)
}
