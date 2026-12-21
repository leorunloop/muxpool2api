package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"muxpool2api/backend/internal/config"
)

// TestClientIPIgnoresForwardedHeaderWithoutTrustedProxies 验证默认配置下
// 伪造的 X-Forwarded-For 完全不被采信。
func TestClientIPIgnoresForwardedHeaderWithoutTrustedProxies(t *testing.T) {
	env := newTestEnv(t, testDist())
	req := httptest.NewRequest(http.MethodPost, "/panel/login", nil)
	req.RemoteAddr = "192.0.2.7:5555"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")

	if got := env.gateway.clientIP(req); got != "192.0.2.7" {
		t.Fatalf("未配置可信代理时应使用 RemoteAddr，实际 %q", got)
	}
}

// TestClientIPTrustsForwardedHeaderFromTrustedProxy 验证只有直连方命中
// 可信代理列表时才采信 X-Forwarded-For 的第一段。
func TestClientIPTrustsForwardedHeaderFromTrustedProxy(t *testing.T) {
	env := newTestEnvWithConfig(t, testDist(), func(cfg *config.Config) {
		cfg.TrustedProxies = []string{"127.0.0.1", "10.0.0.0/8"}
	})

	cases := []struct {
		name       string
		remoteAddr string
		forwarded  string
		want       string
	}{
		{"可信单 IP", "127.0.0.1:5555", "203.0.113.9, 10.1.2.3", "203.0.113.9"},
		{"可信 CIDR", "10.5.6.7:443", "198.51.100.1", "198.51.100.1"},
		{"不可信来源", "192.0.2.7:5555", "203.0.113.9", "192.0.2.7"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/panel/login", nil)
			req.RemoteAddr = tc.remoteAddr
			req.Header.Set("X-Forwarded-For", tc.forwarded)
			if got := env.gateway.clientIP(req); got != tc.want {
				t.Fatalf("clientIP 应为 %q，实际 %q", tc.want, got)
			}
		})
	}
}

// TestLoginRateLimitNotBypassedBySpoofedHeader 验证没有可信代理时，
// 每次换一个伪造的 X-Forwarded-For 也绕不过按 IP 的登录限流。
func TestLoginRateLimitNotBypassedBySpoofedHeader(t *testing.T) {
	env := newTestEnv(t, testDist())

	for i := 0; i < loginMaxAttempts; i++ {
		rec := serveJSON(env.gateway, http.MethodPost, "/panel/login", `{"password":"wrong"}`, map[string]string{
			"X-Forwarded-For": fmt.Sprintf("203.0.113.%d", i+1),
		})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次错误口令应 401，实际 %d: %s", i+1, rec.Code, rec.Body.String())
		}
	}

	rec := serveJSON(env.gateway, http.MethodPost, "/panel/login", `{"password":"wrong"}`, map[string]string{
		"X-Forwarded-For": "198.51.100.200",
	})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("伪造新 IP 后仍应 429，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

// TestTrustedProxySplitsRateLimitPerClient 验证配置可信代理后，
// 不同真实客户端（由 X-Forwarded-For 区分）各占一个限流桶。
func TestTrustedProxySplitsRateLimitPerClient(t *testing.T) {
	env := newTestEnvWithConfig(t, testDist(), func(cfg *config.Config) {
		cfg.TrustedProxies = []string{"127.0.0.1"}
	})

	for i := 0; i < loginMaxAttempts+2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/panel/login", strings.NewReader(`{"password":"wrong"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:5555"
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i+1))
		rec := httptest.NewRecorder()
		env.gateway.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("每个真实客户端只失败一次，应始终 401，第 %d 次实际 %d: %s", i+1, rec.Code, rec.Body.String())
		}
	}
}
