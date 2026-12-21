package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestBalanceSummaryRequiresCredentials 验证 /v1/balance-summary 与其它 /v1/*
// 数据面路由同口径：配置了 API Key 后，未带凭证或凭证错误一律 401，
// 合法 API Key 或面板会话放行。
func TestBalanceSummaryRequiresCredentials(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/unused", testAccount("u1", "tok1"))
	settings := `{"api_keys":[{"key":"sk-test","realm":"cn"}]}`
	if err := os.WriteFile(filepath.Join(dp.cfg.AccountsDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatalf("写入设置失败: %v", err)
	}

	anonymous := usageHandlerCall(t, dp, http.MethodGet, "/v1/balance-summary", nil)
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("无凭证访问 /v1/balance-summary 应 401，实际 %d: %s", anonymous.Code, anonymous.Body.String())
	}
	if !strings.Contains(anonymous.Body.String(), "invalid api key") {
		t.Fatalf("应提示 invalid api key，实际: %s", anonymous.Body.String())
	}

	withKey := usageHandlerCall(t, dp, http.MethodGet, "/v1/balance-summary",
		map[string]string{"Authorization": "Bearer sk-test"})
	if withKey.Code != http.StatusOK {
		t.Fatalf("合法 API Key 应 200，实际 %d: %s", withKey.Code, withKey.Body.String())
	}

	withSession := usageHandlerCall(t, dp, http.MethodGet, "/v1/balance-summary",
		map[string]string{panelTokenHeader: dp.sessions.Create()})
	if withSession.Code != http.StatusOK {
		t.Fatalf("面板会话应 200，实际 %d: %s", withSession.Code, withSession.Body.String())
	}

	wrong := usageHandlerCall(t, dp, http.MethodGet, "/v1/balance-summary",
		map[string]string{"Authorization": "Bearer sk-wrong", panelTokenHeader: "bogus-token"})
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("错误凭证应 401，实际 %d: %s", wrong.Code, wrong.Body.String())
	}
}

// TestBalanceSummaryOpenWithoutKeyConfigured 说明未配置任何 API Key 时的放行
// 是与 Python _key_ok 一致的行为，而不是新的鉴权缺口。
func TestBalanceSummaryOpenWithoutKeyConfigured(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/unused", testAccount("u1", "tok1"))
	rec := usageHandlerCall(t, dp, http.MethodGet, "/v1/balance-summary", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("未配置任何 API Key 时应放行，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

// TestCatalogPricingRequirePanelSession 验证 /pricing*、/catalog/refresh 即使
// 绕过网关前缀也受面板会话保护。
func TestCatalogPricingRequirePanelSession(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/unused", testAccount("u1", "tok1"))
	cases := []struct{ method, path string }{
		{http.MethodGet, "/pricing"},
		{http.MethodPost, "/pricing/refresh"},
		{http.MethodPost, "/pricing/mapping"},
		{http.MethodPost, "/catalog/refresh"},
	}
	for _, c := range cases {
		rec := usageHandlerCall(t, dp, c.method, c.path, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 未登录应 401，实际 %d: %s", c.method, c.path, rec.Code, rec.Body.String())
		}
		bad := usageHandlerCall(t, dp, c.method, c.path, map[string]string{panelTokenHeader: "bogus-token"})
		if bad.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 无效会话应 401，实际 %d", c.method, c.path, bad.Code)
		}
	}
	token := dp.sessions.Create()
	for _, c := range cases {
		rec := usageHandlerCall(t, dp, c.method, c.path, map[string]string{panelTokenHeader: token})
		if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
			t.Fatalf("%s %s 已登录不应被拒，实际 %d: %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
}

// TestGatewayCatalogRefreshRequiresLogin 走完整网关：未登录 POST /catalog/refresh 401。
func TestGatewayCatalogRefreshRequiresLogin(t *testing.T) {
	env := newTestEnv(t, testDist())
	anonymous := serve(env.gateway, http.MethodPost, "/catalog/refresh", nil)
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("未登录 POST /catalog/refresh 应 401，实际 %d: %s", anonymous.Code, anonymous.Body.String())
	}
	token := login(t, env.gateway)
	authed := serve(env.gateway, http.MethodPost, "/catalog/refresh", authHeaders(token))
	if authed.Code == http.StatusUnauthorized || authed.Code == http.StatusForbidden {
		t.Fatalf("登录后 POST /catalog/refresh 不应被拒，实际 %d: %s", authed.Code, authed.Body.String())
	}
}

// TestUsageCacheShortCircuits304 验证 ETag 命中直接 304，不再执行 build 聚合。
func TestUsageCacheShortCircuits304(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/unused", testAccount("u1", "tok1"))
	var builds atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dp.serveUsageCached(w, r, func() any {
			builds.Add(1)
			return map[string]any{"ok": true, "n": builds.Load()}
		})
	})

	req := httptest.NewRequest(http.MethodGet, "/usage/probe?limit=1", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("首次请求应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("应返回 ETag")
	}
	if builds.Load() != 1 {
		t.Fatalf("首次请求应聚合 1 次，实际 %d", builds.Load())
	}

	req2 := httptest.NewRequest(http.MethodGet, "/usage/probe?limit=1", nil)
	req2.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("ETag 命中应 304，实际 %d: %s", rec2.Code, rec2.Body.String())
	}
	if builds.Load() != 1 {
		t.Fatalf("304 短路不应再聚合，实际聚合 %d 次", builds.Load())
	}

	req3 := httptest.NewRequest(http.MethodGet, "/usage/probe?limit=1", nil)
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || rec3.Body.String() != rec.Body.String() {
		t.Fatalf("缓存命中应直接回缓存字节，实际 %d: %s", rec3.Code, rec3.Body.String())
	}
	if builds.Load() != 1 {
		t.Fatalf("缓存命中不应再聚合，实际聚合 %d 次", builds.Load())
	}

	// 不同查询串是不同的缓存键。
	req4 := httptest.NewRequest(http.MethodGet, "/usage/probe?limit=2", nil)
	rec4 := httptest.NewRecorder()
	handler.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK || builds.Load() != 2 {
		t.Fatalf("不同查询参数应重新聚合，状态 %d，聚合 %d 次", rec4.Code, builds.Load())
	}
}

// TestUsageCacheSingleflightCoalesces 验证同一缓存键的并发请求只聚合一次。
func TestUsageCacheSingleflightCoalesces(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/unused", testAccount("u1", "tok1"))
	var builds atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dp.serveUsageCached(w, r, func() any {
			if builds.Add(1) == 1 {
				entered <- struct{}{}
			}
			<-release
			return map[string]any{"ok": true}
		})
	})

	const n = 8
	results := make(chan int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/usage/coalesce", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			results <- rec.Code
		}()
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("聚合函数一直未被调用")
	}
	// 给其余 goroutine 一点时间进入 singleflight 等待同一份结果。
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	close(results)
	for code := range results {
		if code != http.StatusOK {
			t.Fatalf("并发请求应全部 200，出现 %d", code)
		}
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("8 个并发同键请求应只聚合 1 次，实际 %d 次", got)
	}
}

// TestUsageResponseCacheBoundAndTTL 验证缓存容量上限与过期淘汰。
func TestUsageResponseCacheBoundAndTTL(t *testing.T) {
	c := newUsageResponseCache(2)
	entry := usageCacheEntry{etag: `"e"`, body: []byte("{}"), stored: time.Now()}
	c.put("a", entry)
	c.put("b", entry)
	c.put("c", entry)
	if _, ok := c.get("a"); ok {
		t.Fatal("超出上限后最旧条目应被淘汰")
	}
	if _, ok := c.get("b"); !ok {
		t.Fatal("b 应仍在缓存中")
	}
	if _, ok := c.get("c"); !ok {
		t.Fatal("c 应仍在缓存中")
	}
	stale := usageCacheEntry{etag: `"s"`, body: []byte("{}"), stored: time.Now().Add(-2 * usageCacheTTL)}
	c.put("stale", stale)
	if _, ok := c.get("stale"); ok {
		t.Fatal("过期条目不应命中")
	}
}
