package server

import (
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
)

// indexMarker 是测试用的前端标记串，用于确认返回的是 index.html 而不是别的东西。
const indexMarker = "muxpool2api-panel-marker"

// testEnv 打包测试用的网关与其依赖。
type testEnv struct {
	gateway  *Gateway
	settings *core.Settings
	logs     *core.LogStore
	dir      string
}

// testDist 构造一份最小前端产物，覆盖 index/assets/favicon 与隐藏文件。
func testDist() fstest.MapFS {
	return fstest.MapFS{
		"index.html": {Data: []byte(`<!doctype html><html><body>` + indexMarker +
			`<script src="./assets/app-abc123.js"></script></body></html>`)},
		"assets/app-abc123.js":    {Data: []byte("console.log('" + indexMarker + "');")},
		"assets/app-abc123.css":   {Data: []byte("body{color:#111}")},
		"assets/app-abc123.map":   {Data: []byte(`{"version":3}`)},
		"assets/app-abc123.woff2": {Data: []byte("wOF2")},
		"favicon.svg":             {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
		"favicon.ico":             {Data: []byte{0x00, 0x01}},
		"assets/.gitkeep":         {Data: []byte("")},
		".gitkeep":                {Data: []byte("")},
	}
}

// newTestEnv 构造一个隔离数据目录的测试网关。
func newTestEnv(t *testing.T, assets fs.FS) *testEnv {
	t.Helper()
	return newTestEnvWithConfig(t, assets, nil)
}

// newTestEnvWithConfig 允许测试在构造网关前改造配置（例如可信代理列表）。
func newTestEnvWithConfig(t *testing.T, assets fs.FS, mutate func(*config.Config)) *testEnv {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		Host:        config.DefaultHost,
		Port:        config.DefaultPort,
		AccountsDir: dir,
		UsageDir:    filepath.Join(dir, "usage"),
	}
	if mutate != nil {
		mutate(cfg)
	}
	logs := core.NewLogStore(core.DefaultLogCapacity)
	logger := slog.New(core.NewLogHandler(io.Discard, logs))
	settings := core.OpenSettings(dir)
	gateway := New(cfg, assets, settings, core.NewSessions(time.Minute), logs, logger)
	return &testEnv{gateway: gateway, settings: settings, logs: logs, dir: dir}
}

// serve 发送一次请求并返回响应记录器。
func serve(h http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// serveJSON 发送带 JSON 请求体的请求。
func serveJSON(
	h http.Handler,
	method, target, body string,
	headers map[string]string,
) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// errorEnvelope 对应统一错误结构。
type errorEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    int    `json:"code"`
	} `json:"error"`
}

// decodeError 解析错误体，失败即终止测试。
func decodeError(t *testing.T, rec *httptest.ResponseRecorder) errorEnvelope {
	t.Helper()
	var envelope errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("响应不是 JSON: %v，body=%s", err, rec.Body.String())
	}
	return envelope
}

// login 用默认口令登录并返回令牌。
func login(t *testing.T, g *Gateway) string {
	t.Helper()
	rec := serveJSON(g, http.MethodPost, "/panel/login", `{"password":"admin"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("登录应成功，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析登录响应失败: %v", err)
	}
	if payload.Token == "" {
		t.Fatal("登录响应缺少 token")
	}
	return payload.Token
}

// authHeaders 构造带面板令牌的请求头。
func authHeaders(token string) map[string]string {
	return map[string]string{panelTokenHeader: token}
}
