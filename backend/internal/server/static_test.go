package server

import (
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
)

// TestFrontendIndex 覆盖 /、/dashboard、/ui 三个入口。
func TestFrontendIndex(t *testing.T) {
	env := newTestEnv(t, testDist())
	for _, target := range []string{"/", "/dashboard", "/ui"} {
		rec := serve(env.gateway, http.MethodGet, target, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 应返回 200，实际 %d", target, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "text/html") {
			t.Fatalf("%s Content-Type 应含 text/html，实际 %q", target, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != CacheNoStore {
			t.Fatalf("%s Cache-Control 应为 %q，实际 %q", target, CacheNoStore, got)
		}
		if !strings.Contains(rec.Body.String(), indexMarker) {
			t.Fatalf("%s 应返回前端首页内容，实际 %s", target, rec.Body.String())
		}
	}
}

// TestFrontendAssets 覆盖 /assets/* 的 MIME 与 immutable 缓存。
func TestFrontendAssets(t *testing.T) {
	env := newTestEnv(t, testDist())
	cases := []struct {
		target          string
		wantContentType string
	}{
		{"/assets/app-abc123.js", "javascript"},
		{"/assets/app-abc123.css", "text/css"},
		{"/assets/app-abc123.map", "application/json"},
		{"/assets/app-abc123.woff2", "font/woff2"},
	}
	for _, tc := range cases {
		rec := serve(env.gateway, http.MethodGet, tc.target, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 应返回 200，实际 %d", tc.target, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); !strings.Contains(got, tc.wantContentType) {
			t.Fatalf("%s Content-Type 应含 %q，实际 %q", tc.target, tc.wantContentType, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != CacheImmutable {
			t.Fatalf("%s Cache-Control 应为 %q，实际 %q", tc.target, CacheImmutable, got)
		}
	}
}

// TestFavicon 覆盖 favicon 的 MIME 与 no-store。
func TestFavicon(t *testing.T) {
	env := newTestEnv(t, testDist())
	for target, wantType := range map[string]string{"/favicon.svg": "image/svg+xml", "/favicon.ico": "image/x-icon"} {
		rec := serve(env.gateway, http.MethodGet, target, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 应返回 200，实际 %d", target, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); !strings.Contains(got, wantType) {
			t.Fatalf("%s Content-Type 应含 %q，实际 %q", target, wantType, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != CacheNoStore {
			t.Fatalf("%s Cache-Control 应为 no-store，实际 %q", target, got)
		}
	}
}

// TestMissingAsset404 确认缺失资源是 404 JSON，且不回退 index.html。
func TestMissingAsset404(t *testing.T) {
	env := newTestEnv(t, testDist())
	rec := serve(env.gateway, http.MethodGet, "/assets/missing.js", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("缺失资源应 404，实际 %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), indexMarker) {
		t.Fatal("缺失资源绝不能回退成 index.html")
	}
	envelope := decodeError(t, rec)
	if envelope.Error.Code != http.StatusNotFound {
		t.Fatalf("error.code 应为 404，实际 %d", envelope.Error.Code)
	}
}

// TestTraversalAndHiddenRejected 覆盖越界、编码越界与隐藏文件。
func TestTraversalAndHiddenRejected(t *testing.T) {
	env := newTestEnv(t, testDist())
	targets := []string{
		"/assets/../secret.txt",
		"/assets/../../etc/passwd",
		"/assets/..%2fsecret.txt",
		"/assets/%2e%2e/secret.txt",
		"/assets/%2E%2E/secret.txt",
		"/assets/..%5Csecret.txt",
		"/assets/%00/evil.js",
		"/assets/.gitkeep",
		"/.gitkeep",
		"/assets/app-abc123.js%00.png",
	}
	for _, target := range targets {
		rec := serve(env.gateway, http.MethodGet, target, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s 应 404，实际 %d", target, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "class Handler") || strings.Contains(rec.Body.String(), indexMarker) {
			t.Fatalf("%s 泄漏了不该返回的内容: %s", target, rec.Body.String())
		}
	}
}

// TestMissingFrontendBuild 覆盖前端未构建时的 404 + 提示文案。
func TestMissingFrontendBuild(t *testing.T) {
	env := newTestEnv(t, fstest.MapFS{})
	for _, target := range []string{"/", "/dashboard", "/ui"} {
		rec := serve(env.gateway, http.MethodGet, target, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("缺少 index.html 时 %s 应 404，实际 %d", target, rec.Code)
		}
		envelope := decodeError(t, rec)
		if envelope.Error.Code != http.StatusNotFound {
			t.Fatalf("error.code 应为 404，实际 %d", envelope.Error.Code)
		}
		if !strings.Contains(envelope.Error.Message, "frontend build not found") {
			t.Fatalf("错误文案应提示构建前端，实际 %q", envelope.Error.Message)
		}
		if envelope.Error.Type != "not_found_error" {
			t.Fatalf("错误类型应为 not_found_error，实际 %q", envelope.Error.Type)
		}
	}
}

// TestNextRedirect 覆盖 /next 系列的 302。
func TestNextRedirect(t *testing.T) {
	env := newTestEnv(t, testDist())
	for _, target := range []string{"/next", "/next/", "/next/accounts"} {
		rec := serve(env.gateway, http.MethodGet, target, nil)
		if rec.Code != http.StatusFound {
			t.Fatalf("%s 应 302，实际 %d", target, rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "/" {
			t.Fatalf("%s Location 应为 /，实际 %q", target, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != CacheNoStore {
			t.Fatalf("%s Cache-Control 应为 no-store，实际 %q", target, got)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("%s 响应体应为空，实际 %q", target, rec.Body.String())
		}
	}
}

// TestLegacyPaths404 覆盖 /legacy 与 /static/*。
func TestLegacyPaths404(t *testing.T) {
	env := newTestEnv(t, testDist())
	for _, target := range []string{"/legacy", "/static/js/boot.js", "/static/../secret.txt", "/static"} {
		rec := serve(env.gateway, http.MethodGet, target, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s 应 404，实际 %d", target, rec.Code)
		}
	}
}

// TestPanelRouteRequiresToken 确认面板管理路由在未登录时 401。
func TestPanelRouteRequiresToken(t *testing.T) {
	env := newTestEnv(t, testDist())
	for _, target := range []string{"/accounts", "/usage/summary", "/console/foo", "/tasks", "/v1/usage"} {
		rec := serve(env.gateway, http.MethodGet, target, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s 应 401，实际 %d", target, rec.Code)
		}
		envelope := decodeError(t, rec)
		if envelope.Error.Message != "panel password required" {
			t.Fatalf("%s 错误文案不正确: %q", target, envelope.Error.Message)
		}
		if envelope.Error.Type != "invalid_request_error" {
			t.Fatalf("%s 错误类型不正确: %q", target, envelope.Error.Type)
		}
	}
}

// TestUnknownRoute404WithoutUpstream 覆盖未配置回退时的 404。
func TestUnknownRoute404WithoutUpstream(t *testing.T) {
	env := newTestEnv(t, testDist())
	rec := serve(env.gateway, http.MethodGet, "/not-implemented", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知路由应 404，实际 %d", rec.Code)
	}
}

// TestHealth 覆盖 /health 字段。
func TestHealth(t *testing.T) {
	env := newTestEnv(t, testDist())
	rec := serve(env.gateway, http.MethodGet, "/health", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/health 应 200，实际 %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`"ok":true`, `"status":"ok"`, `"service":"muxpool2api"`, `"backend":"go"`, `"crypto_ok":true`, `"realm":"intl"`, `"accounts":`, `"accounts_ready":`, `"restriction":{"held":false`} {
		if !strings.Contains(body, want) {
			t.Fatalf("/health 缺少字段 %s: %s", want, body)
		}
	}
	if got := rec.Header().Get("X-Request-Id"); got == "" {
		t.Fatal("响应应带 X-Request-Id")
	}
}
