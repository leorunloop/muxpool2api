package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// consoleTestRequest 直接调用 console 相关 handler（路由由 lead 负责接线）。
func consoleTestRequest(t *testing.T, g *Gateway, method, path, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(panelTokenHeader, token)
	}
	rec := httptest.NewRecorder()
	switch path {
	case "/console/state":
		g.handleConsoleState(rec, req)
	case "/console/toggle":
		g.handleConsoleToggle(rec, req)
	case "/shutdown":
		g.handleShutdown(rec, req)
	default:
		t.Fatalf("consoleTestRequest: 未预期的路径 %q", path)
	}
	return rec
}

// TestConsoleEndpointsRequirePanelAuth 验证三个绕过默认闸门的路由各自做了
// 面板口令鉴权，并且未鉴权请求不会消费 /shutdown 的退出回调。
func TestConsoleEndpointsRequirePanelAuth(t *testing.T) {
	env := newTestEnv(t, testDist())
	var calls atomic.Int32
	env.gateway.SetShutdownFunc(func() { calls.Add(1) })

	cases := []struct {
		name   string
		method string
		path   string
	}{
		{"state 无令牌", http.MethodGet, "/console/state"},
		{"state 伪造令牌", http.MethodGet, "/console/state"},
		{"toggle 无令牌", http.MethodPost, "/console/toggle"},
		{"toggle 伪造令牌", http.MethodPost, "/console/toggle"},
		{"shutdown 无令牌", http.MethodPost, "/shutdown"},
		{"shutdown 伪造令牌", http.MethodPost, "/shutdown"},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token := ""
			if i%2 == 1 {
				token = "not-a-real-panel-session"
			}
			rec := consoleTestRequest(t, env.gateway, tc.method, tc.path, `{}`, token)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("应返回 401，实际 %d: %s", rec.Code, rec.Body.String())
			}
			envelope := decodeError(t, rec)
			if envelope.Error.Message != "panel password required" {
				t.Fatalf("message 应为 %q，实际 %q", "panel password required", envelope.Error.Message)
			}
			if envelope.Error.Type != "invalid_request_error" {
				t.Fatalf("type 应为 invalid_request_error，实际 %q", envelope.Error.Type)
			}
			if envelope.Error.Code != http.StatusUnauthorized {
				t.Fatalf("code 应为 401，实际 %d", envelope.Error.Code)
			}
		})
	}

	if calls.Load() != 0 {
		t.Fatalf("未鉴权请求不得触发退出回调，实际调用 %d 次", calls.Load())
	}
	if env.gateway.takeShutdownFunc() == nil {
		t.Fatal("未鉴权请求不得消费退出回调")
	}
}

// TestConsoleStatePythonParity 验证 GET /console/state 的载荷与当前 Python
// 源（#427 之后全平台统一 web 模式）逐字段一致。
func TestConsoleStatePythonParity(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	rec := consoleTestRequest(t, env.gateway, http.MethodGet, "/console/state", "", token)
	if rec.Code != http.StatusOK {
		t.Fatalf("应返回 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	const want = `{"supported":true,"mode":"web","visible":false}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("响应体应为 %s，实际 %s", want, got)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type 应为 application/json; charset=utf-8，实际 %q", ct)
	}

	var decoded struct {
		Supported bool   `json:"supported"`
		Mode      string `json:"mode"`
		Visible   bool   `json:"visible"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if !decoded.Supported || decoded.Mode != "web" || decoded.Visible {
		t.Fatalf("字段不符: %+v", decoded)
	}
}

// TestConsoleTogglePythonParity 验证 POST /console/toggle 的兼容载荷，以及
// Python 对 body 的态度（不解析：`{}`、空 body、非法 JSON 都返回 200）。
func TestConsoleTogglePythonParity(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	const want = `{"ok":true,"mode":"web","url":"/","visible":false}`
	for _, tc := range []struct {
		name string
		body string
	}{
		{"面板发来的空对象", `{}`},
		{"空 body", ""},
		{"不解析 body", `not json`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := consoleTestRequest(t, env.gateway, http.MethodPost, "/console/toggle", tc.body, token)
			if rec.Code != http.StatusOK {
				t.Fatalf("应返回 200，实际 %d: %s", rec.Code, rec.Body.String())
			}
			if got := strings.TrimSpace(rec.Body.String()); got != want {
				t.Fatalf("响应体应为 %s，实际 %s", want, got)
			}
		})
	}
}

// TestConsoleRoutesUsePythonNotFoundForWrongMethod 模拟 lead 在 Gateway.route
// 里用 g.requireMethod 接线的写法：方法不对时按当前契约返回 404（不是 405）。
func TestConsoleRoutesUsePythonNotFoundForWrongMethod(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)
	// 让 shutdown 的「正确方法」分支也返回 200；回调本身不做任何事。
	env.gateway.SetShutdownFunc(func() {})

	cases := []struct {
		name           string
		path           string
		method         string
		wrongMethod    string
		requiredMethod string
		handler        func(*Gateway) http.HandlerFunc
	}{
		{"state 只接受 GET", "/console/state", http.MethodGet, http.MethodPost, http.MethodGet, func(g *Gateway) http.HandlerFunc { return g.handleConsoleState }},
		{"toggle 只接受 POST", "/console/toggle", http.MethodPost, http.MethodGet, http.MethodPost, func(g *Gateway) http.HandlerFunc { return g.handleConsoleToggle }},
		{"shutdown 只接受 POST", "/shutdown", http.MethodPost, http.MethodGet, http.MethodPost, func(g *Gateway) http.HandlerFunc { return g.handleShutdown }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.wrongMethod, tc.path, nil)
			req.Header.Set(panelTokenHeader, token)
			rec := httptest.NewRecorder()
			env.gateway.requireMethod(rec, req, tc.requiredMethod, tc.handler(env.gateway))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("错误方法应返回 404，实际 %d: %s", rec.Code, rec.Body.String())
			}
			envelope := decodeError(t, rec)
			if envelope.Error.Message != "not found" || envelope.Error.Type != "not_found_error" {
				t.Fatalf("404 错误体不符: %+v", envelope.Error)
			}

			// 正确方法经同一个 requireMethod 包装后可达 handler。
			req = httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set(panelTokenHeader, token)
			rec = httptest.NewRecorder()
			env.gateway.requireMethod(rec, req, tc.requiredMethod, tc.handler(env.gateway))
			if rec.Code != http.StatusOK {
				t.Fatalf("正确方法应返回 200，实际 %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// TestShutdownWithoutCallbackReturns503 验证未注入退出回调（或回调已被消费）
// 时返回 503 JSON 错误，且该路径不触发任何关闭动作。
func TestShutdownWithoutCallbackReturns503(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	for i := 0; i < 2; i++ {
		rec := consoleTestRequest(t, env.gateway, http.MethodPost, "/shutdown", `{}`, token)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("第 %d 次应返回 503，实际 %d: %s", i+1, rec.Code, rec.Body.String())
		}
		envelope := decodeError(t, rec)
		if envelope.Error.Message != "shutdown not available" {
			t.Fatalf("message 应为 %q，实际 %q", "shutdown not available", envelope.Error.Message)
		}
		if envelope.Error.Type != "server_error" {
			t.Fatalf("type 应为 server_error，实际 %q", envelope.Error.Type)
		}
		if envelope.Error.Code != http.StatusServiceUnavailable {
			t.Fatalf("code 应为 503，实际 %d", envelope.Error.Code)
		}
	}
}

// TestShutdownRespondsThenInvokesCallbackAsyncOnce 验证 /shutdown 成功后：
// 先写 200 {"ok":true,"shutting_down":true} 并 Flush，再异步调用回调；
// 回调在 handler 返回时还没跑完（证明没有同步阻塞）；第二次请求得到 503，
// 且回调只被调用一次。
func TestShutdownRespondsThenInvokesCallbackAsyncOnce(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFn()

	var calls atomic.Int32
	env.gateway.SetShutdownFunc(func() {
		calls.Add(1)
		close(started)
		<-release
		close(finished)
	})

	rec := consoleTestRequest(t, env.gateway, http.MethodPost, "/shutdown", `{}`, token)
	// 回调此刻还阻塞在 <-release：handler 必须已经返回，否则这里会死锁。
	if rec.Code != http.StatusOK {
		t.Fatalf("应返回 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	const want = `{"ok":true,"shutting_down":true}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("响应体应为 %s，实际 %s", want, got)
	}
	if !rec.Flushed {
		t.Fatal("200 响应必须在调用退出回调前 Flush")
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("退出回调没有被异步调用")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("回调应被调用 1 次，实际 %d", got)
	}

	releaseFn()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("退出回调没有在放行后结束")
	}

	// 回调已被 takeShutdownFunc 消费：第二次请求必须是 503 且不再触发回调。
	rec2 := consoleTestRequest(t, env.gateway, http.MethodPost, "/shutdown", `{}`, token)
	if rec2.Code != http.StatusServiceUnavailable {
		t.Fatalf("第二次 /shutdown 应返回 503，实际 %d: %s", rec2.Code, rec2.Body.String())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("第二次请求不得再次触发回调，实际调用 %d 次", got)
	}
}

// TestShutdownConcurrentRequestsTriggerCallbackOnce 验证并发 /shutdown 时
// takeShutdownFunc 的互斥语义：恰好一个请求得到 200，其余得到 503，回调只跑一次。
func TestShutdownConcurrentRequestsTriggerCallbackOnce(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	fired := make(chan struct{}, 1)
	var calls atomic.Int32
	env.gateway.SetShutdownFunc(func() {
		calls.Add(1)
		fired <- struct{}{}
	})

	const n = 8
	recs := make([]*httptest.ResponseRecorder, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/shutdown", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(panelTokenHeader, token)
			rec := httptest.NewRecorder()
			env.gateway.handleShutdown(rec, req)
			recs[i] = rec
		}(i)
	}
	close(start)
	wg.Wait()

	okCount, unavailableCount := 0, 0
	for _, rec := range recs {
		switch rec.Code {
		case http.StatusOK:
			okCount++
		case http.StatusServiceUnavailable:
			unavailableCount++
		default:
			t.Fatalf("并发 /shutdown 只应产生 200 或 503，实际 %d: %s", rec.Code, rec.Body.String())
		}
	}
	if okCount != 1 || unavailableCount != n-1 {
		t.Fatalf("应恰好 1 个 200、%d 个 503，实际 200=%d 503=%d", n-1, okCount, unavailableCount)
	}

	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("并发 /shutdown 没有触发退出回调")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("并发 /shutdown 回调应只运行 1 次，实际 %d", got)
	}
}
