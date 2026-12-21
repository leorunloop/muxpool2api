package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

// loginCall 走完整 Route 分发，覆盖 handlesPath/dispatch 对登录路由的注册。
func loginCall(t *testing.T, dp *DataPlane, token, method, path string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	switch v := payload.(type) {
	case nil:
	case string:
		body = strings.NewReader(v)
	case []byte:
		body = bytes.NewReader(v)
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("编码请求体失败: %v", err)
		}
		body = bytes.NewReader(encoded)
	}
	req := httptest.NewRequest(method, path, body)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(panelTokenHeader, token)
	}
	rr := httptest.NewRecorder()
	if !dp.Route(rr, req) {
		t.Fatalf("Route 未接管 %s", req.URL.Path)
	}
	return rr
}

func decodeLoginBody(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v (%s)", err, rr.Body.String())
	}
	return out
}

func loginErrorMessage(body map[string]any) string {
	if detail, ok := body["error"].(map[string]any); ok {
		if message, ok := detail["message"].(string); ok {
			return message
		}
	}
	if message, ok := body["message"].(string); ok {
		return message
	}
	return ""
}

func loginTestJWT(claims map[string]any) string {
	payload, _ := json.Marshal(claims)
	head := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	body := base64.RawURLEncoding.EncodeToString(payload)
	return head + "." + body + ".sig"
}

// loginUpstreamMock 模拟 plugin/auth API。
type loginUpstreamMock struct {
	mu      sync.Mutex
	mode    string // "pending" | "success" | "error"
	state   string
	token   string
	code    int
	expires any

	stateCalls   int
	tokenCalls   int
	profileCalls int

	lastPlatform  string
	lastStateBody string
	lastOrigin    string
	lastReferer   string
	lastUA        string
	lastProfile   string
	lastTokenPath string
}

func (m *loginUpstreamMock) setMode(mode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = mode
}

func newLoginUpstream(t *testing.T) (*httptest.Server, *loginUpstreamMock) {
	t.Helper()
	m := &loginUpstreamMock{
		mode:    "pending",
		state:   "state-abc",
		token:   loginTestJWT(map[string]any{"sub": "uid-login-1", "exp": 1800000000}),
		code:    11217,
		expires: 1800000000000, // 毫秒；应被归一化成 1800000000 秒
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/plugin/auth/state", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.stateCalls++
		m.lastPlatform = r.URL.Query().Get("platform")
		m.lastStateBody = string(raw)
		m.lastOrigin = r.Header.Get("Origin")
		m.lastReferer = r.Header.Get("Referer")
		m.lastUA = r.Header.Get("User-Agent")
		state := m.state
		m.mu.Unlock()
		if r.Method != http.MethodPost {
			t.Errorf("auth/state 应为 POST，实际 %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"code":0,"data":{"state":%q,"authUrl":"https://login.example/auth?state=%s"}}`, state, state)
	})
	mux.HandleFunc("/v2/plugin/auth/token", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.tokenCalls++
		m.lastTokenPath = r.URL.RequestURI()
		mode := m.mode
		code := m.code
		token := m.token
		expires := m.expires
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "pending":
			_, _ = fmt.Fprintf(w, `{"code":%d,"msg":""}`, code)
		case "error":
			_, _ = fmt.Fprintf(w, `{"code":%d,"msg":"upstream says no"}`, code)
		default:
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"accessToken":%q,"refreshToken":"rt-login-1","expiresAt":%v}}`, token, expires)
		}
	})
	mux.HandleFunc("/v2/plugin/login/account", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.profileCalls++
		m.lastProfile = r.Header.Get("Authorization")
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"nickname":"登录昵称"}}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, m
}

func TestLoginStartPollSuccessPersistsAndPoolsAccount(t *testing.T) {
	upstream, mock := newLoginUpstream(t)
	dp := newTestPlane(t, upstream.URL)
	token := dp.sessions.Create()
	fixed := time.Unix(1700000000, 0)
	dp.now = func() time.Time { return fixed }

	// 空对象使用 Python 默认值：platform=CLI、realm=intl、直连。
	rr := loginCall(t, dp, token, http.MethodPost, "/accounts/login/start", `{}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("start 状态=%d body=%s", rr.Code, rr.Body.String())
	}
	started := decodeLoginBody(t, rr)
	if started["state"] != "state-abc" {
		t.Fatalf("state=%v", started["state"])
	}
	if started["authUrl"] != "https://login.example/auth?state=state-abc" {
		t.Fatalf("authUrl=%v", started["authUrl"])
	}
	if started["realm"] != "intl" || started["platform"] != "CLI" || started["proxySlot"] != "" || started["proxy"] != "" {
		t.Fatalf("start 响应字段不正确: %#v", started)
	}
	mock.mu.Lock()
	if mock.stateCalls != 1 || mock.lastPlatform != "CLI" || strings.TrimSpace(mock.lastStateBody) != "{}" {
		t.Fatalf("auth/state 调用不正确: calls=%d platform=%q body=%q", mock.stateCalls, mock.lastPlatform, mock.lastStateBody)
	}
	if mock.lastOrigin != "https://www.workbuddy.ai" || mock.lastReferer != "https://www.workbuddy.ai/" || mock.lastUA == "" {
		t.Fatalf("auth/state 浏览器请求头不正确: origin=%q referer=%q ua=%q", mock.lastOrigin, mock.lastReferer, mock.lastUA)
	}
	mock.mu.Unlock()

	// GET 查询串与 POST JSON 两种 poll 形态都支持；pending=11217。
	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/poll?state=state-abc", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("poll GET 状态=%d", rr.Code)
	}
	pending := decodeLoginBody(t, rr)
	if pending["status"] != "pending" || pending["message"] != "waiting for browser login" {
		t.Fatalf("pending 响应不正确: %#v", pending)
	}
	rr = loginCall(t, dp, token, http.MethodPost, "/accounts/login/poll", map[string]any{"state": "state-abc"})
	pending = decodeLoginBody(t, rr)
	if pending["status"] != "pending" {
		t.Fatalf("POST pending 响应不正确: %#v", pending)
	}

	mock.setMode("success")
	rr = loginCall(t, dp, token, http.MethodPost, "/accounts/login/poll", map[string]any{"state": "state-abc"})
	if rr.Code != http.StatusOK {
		t.Fatalf("poll success 状态=%d body=%s", rr.Code, rr.Body.String())
	}
	done := decodeLoginBody(t, rr)
	if done["status"] != "ok" || done["ok"] != true {
		t.Fatalf("success 响应不正确: %#v", done)
	}
	account, _ := done["account"].(map[string]any)
	if account == nil {
		t.Fatalf("success 缺少 account: %#v", done)
	}
	if account["uid"] != "uid-login-1" || account["nickname"] != "登录昵称" || account["realm"] != "intl" ||
		account["source"] != "oauth" || account["product"] != "workbuddy" ||
		account["enabled"] != true || account["tasksEnabled"] != true {
		t.Fatalf("account 视图不正确: %#v", account)
	}
	if account["hasRefreshToken"] != true {
		t.Fatalf("hasRefreshToken 应为 true: %#v", account)
	}
	for _, hidden := range []string{"accessToken", "refreshToken"} {
		if _, ok := account[hidden]; ok {
			t.Fatalf("account 视图不应暴露 %s: %#v", hidden, account)
		}
	}
	if account["expiresAt"] != float64(1800000000) {
		t.Fatalf("expiresAt 应从毫秒归一化为秒: %v", account["expiresAt"])
	}
	if account["expiresIn"] != float64(100000000) {
		t.Fatalf("expiresIn 应为整数秒 100000000: %v", account["expiresIn"])
	}

	stored := dp.pool.Get("uid-login-1")
	if stored == nil {
		t.Fatal("登录成功后账号未进入内存池")
	}
	if stored.AccessToken != mock.token || stored.RefreshToken != "rt-login-1" ||
		stored.ExpiresAt != 1800000000 || stored.Source != core.SourceOAuth || !stored.Enabled || !stored.TasksEnabled {
		t.Fatalf("内存池账号字段不正确: %+v", stored)
	}
	if stored.Weight != 1 {
		t.Fatalf("新登录账号 weight=%d，期望 1", stored.Weight)
	}

	raw, err := os.ReadFile(filepath.Join(dp.pool.Dir(), "uid-login-1.json"))
	if err != nil {
		t.Fatalf("登录成功后未落盘: %v", err)
	}
	var persisted map[string]any
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("落盘文件不是 JSON: %v", err)
	}
	if persisted["accessToken"] != mock.token || persisted["refreshToken"] != "rt-login-1" {
		t.Fatalf("落盘凭证不正确: %s", raw)
	}
	if persisted["source"] != "oauth" || persisted["expiresAt"] != float64(1800000000) {
		t.Fatalf("落盘字段不正确: %s", raw)
	}

	mock.mu.Lock()
	if mock.lastProfile != "Bearer "+mock.token || mock.profileCalls != 1 {
		t.Fatalf("profile 读取不正确: calls=%d auth=%q", mock.profileCalls, mock.lastProfile)
	}
	if mock.lastTokenPath != "/v2/plugin/auth/token?state=state-abc" {
		t.Fatalf("auth/token 请求路径不正确: %q", mock.lastTokenPath)
	}
	mock.mu.Unlock()

	// 成功后再 poll：state 已被消费。
	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/poll?state=state-abc", nil)
	if body := decodeLoginBody(t, rr); body["status"] != "unknown" {
		t.Fatalf("成功后再次 poll 应为 unknown: %#v", body)
	}
}

func TestLoginPollPendingAndBusinessError(t *testing.T) {
	upstream, mock := newLoginUpstream(t)
	dp := newTestPlane(t, upstream.URL)
	token := dp.sessions.Create()

	rr := loginCall(t, dp, token, http.MethodPost, "/accounts/login/start", map[string]any{"platform": "vscode"})
	if rr.Code != http.StatusOK {
		t.Fatalf("start 状态=%d body=%s", rr.Code, rr.Body.String())
	}
	// 非空 msg 应原样透传；state 未知返回 unknown。
	mock.mu.Lock()
	mock.mode = "pending"
	mock.mu.Unlock()
	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/poll?state=state-abc", nil)
	body := decodeLoginBody(t, rr)
	if body["status"] != "pending" || body["message"] != "waiting for browser login" {
		t.Fatalf("pending=11217 应返回 pending: %#v", body)
	}

	mock.mu.Lock()
	mock.mode = "error"
	mock.code = 12345
	mock.mu.Unlock()
	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/poll?state=state-abc", nil)
	body = decodeLoginBody(t, rr)
	if body["status"] != "error" || body["message"] != "code=12345 msg=upstream says no" {
		t.Fatalf("业务错误响应不正确: %#v", body)
	}

	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/poll?state=not-there", nil)
	body = decodeLoginBody(t, rr)
	if body["status"] != "unknown" || body["message"] != "state not recognised - start the login again" {
		t.Fatalf("unknown 响应不正确: %#v", body)
	}
}

func TestLoginCancel(t *testing.T) {
	upstream, _ := newLoginUpstream(t)
	dp := newTestPlane(t, upstream.URL)
	token := dp.sessions.Create()

	rr := loginCall(t, dp, token, http.MethodPost, "/accounts/login/start", `{}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("start 状态=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = loginCall(t, dp, token, http.MethodPost, "/accounts/login/cancel", map[string]any{"state": "state-abc"})
	if rr.Code != http.StatusOK {
		t.Fatalf("cancel 状态=%d", rr.Code)
	}
	if body := decodeLoginBody(t, rr); body["cancelled"] != true {
		t.Fatalf("首次 cancel 应为 cancelled=true: %#v", body)
	}
	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/poll?state=state-abc", nil)
	if body := decodeLoginBody(t, rr); body["status"] != "unknown" {
		t.Fatalf("cancel 后 poll 应为 unknown: %#v", body)
	}
	rr = loginCall(t, dp, token, http.MethodPost, "/accounts/login/cancel", map[string]any{"state": "state-abc"})
	if body := decodeLoginBody(t, rr); body["cancelled"] != false {
		t.Fatalf("重复 cancel 应为 cancelled=false: %#v", body)
	}
	rr = loginCall(t, dp, token, http.MethodPost, "/accounts/login/cancel", map[string]any{"state": "never-existed"})
	if body := decodeLoginBody(t, rr); body["cancelled"] != false {
		t.Fatalf("未知 state cancel 应为 cancelled=false: %#v", body)
	}
}

func TestLoginExpiresAfterTTL(t *testing.T) {
	upstream, _ := newLoginUpstream(t)
	dp := newTestPlane(t, upstream.URL)
	token := dp.sessions.Create()
	now := time.Unix(1700000000, 0)
	dp.now = func() time.Time { return now }

	rr := loginCall(t, dp, token, http.MethodPost, "/accounts/login/start", `{}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("start 状态=%d body=%s", rr.Code, rr.Body.String())
	}
	// 恰好 600 秒仍有效（Python 是 age > LOGIN_TTL_SECONDS 才过期）。
	now = now.Add(600 * time.Second)
	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/poll?state=state-abc", nil)
	if body := decodeLoginBody(t, rr); body["status"] != "pending" {
		t.Fatalf("TTL 边界（600s）不应过期: %#v", body)
	}
	now = now.Add(1 * time.Second)
	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/poll?state=state-abc", nil)
	body := decodeLoginBody(t, rr)
	if body["status"] != "expired" || body["message"] != "login window expired - start again" {
		t.Fatalf("超过 TTL 应返回 expired: %#v", body)
	}
	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/poll?state=state-abc", nil)
	if body := decodeLoginBody(t, rr); body["status"] != "unknown" {
		t.Fatalf("过期 state 清理后应为 unknown: %#v", body)
	}
}

func TestLoginRequiresPanelAuth(t *testing.T) {
	upstream, _ := newLoginUpstream(t)
	dp := newTestPlane(t, upstream.URL)

	cases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/accounts/login/start", `{}`},
		{http.MethodGet, "/accounts/login/poll?state=state-abc", nil},
		{http.MethodPost, "/accounts/login/poll", map[string]any{"state": "state-abc"}},
		{http.MethodPost, "/accounts/login/cancel", map[string]any{"state": "state-abc"}},
	}
	for _, tc := range cases {
		for _, token := range []string{"", "not-a-valid-session"} {
			rr := loginCall(t, dp, token, tc.method, tc.path, tc.body)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s token=%q 状态=%d body=%s，期望 401", tc.method, tc.path, token, rr.Code, rr.Body.String())
			}
			body := decodeLoginBody(t, rr)
			if loginErrorMessage(body) != "panel password required" {
				t.Fatalf("401 信封不正确: %#v", body)
			}
		}
	}
}

func TestLoginStartValidatesProxySlotValue(t *testing.T) {
	upstream, _ := newLoginUpstream(t)
	dp := newTestPlane(t, upstream.URL)
	token := dp.sessions.Create()

	for _, body := range []string{`{"proxySlot":123}`, `{"proxySlot":true}`} {
		rr := loginCall(t, dp, token, http.MethodPost, "/accounts/login/start", body)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("proxySlot 非字符串应 400: code=%d body=%s", rr.Code, rr.Body.String())
		}
		if msg := loginErrorMessage(decodeLoginBody(t, rr)); msg != "proxySlot must be a string" {
			t.Fatalf("proxySlot 类型错误文案=%q", msg)
		}
	}
	rr := loginCall(t, dp, token, http.MethodPost, "/accounts/login/start", `{"proxySlot":"does-not-exist"}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("未知代理槽应 400: code=%d body=%s", rr.Code, rr.Body.String())
	}
	if msg := loginErrorMessage(decodeLoginBody(t, rr)); msg != "proxy slot does-not-exist does not exist or is disabled" {
		t.Fatalf("未知代理槽文案=%q", msg)
	}
	// 方法错误沿用面板的 404 约定。
	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/start", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("GET start 应 404: code=%d", rr.Code)
	}
}

func TestLoginCoreHelpers(t *testing.T) {
	token := loginTestJWT(map[string]any{"sub": "uid-1", "exp": 1800000000})
	if got := core.JWTUID(token); got != "uid-1" {
		t.Fatalf("JWTUID=%q，期望 uid-1", got)
	}
	if got := core.JWTUID("not-a-jwt"); got != "" {
		t.Fatalf("非法 JWT 应返回空: %q", got)
	}
	cases := []struct {
		in   any
		want int64
	}{
		{float64(1800000000), 1800000000},
		{float64(1800000000000), 1800000000},
		{"1800000000000", 1800000000},
		{json.Number("1800000000"), 1800000000},
		{nil, 0},
		{"oops", 0},
	}
	for _, tc := range cases {
		if got := core.NormalizeEpoch(tc.in); got != tc.want {
			t.Fatalf("NormalizeEpoch(%v)=%d，期望 %d", tc.in, got, tc.want)
		}
	}
}

func TestLoginViaProxySlot(t *testing.T) {
	upstream, mock := newLoginUpstream(t)

	// 一个最小的转发代理：netx 走 HTTP 代理时请求行是绝对 URL。
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() {
			http.Error(w, "not a proxy request", http.StatusBadRequest)
			return
		}
		out := r.Clone(r.Context())
		out.RequestURI = ""
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for key, values := range resp.Header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer proxy.Close()

	dp := newTestPlane(t, upstream.URL)
	token := dp.sessions.Create()
	if _, err := core.SetProxySlots(dp.pool.Dir(), []core.ProxySlot{{
		ID: "slot-1", Name: "test", URL: proxy.URL, Enabled: true,
	}}); err != nil {
		t.Fatalf("写入代理槽失败: %v", err)
	}

	rr := loginCall(t, dp, token, http.MethodPost, "/accounts/login/start", map[string]any{"proxySlot": "slot-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("start 状态=%d body=%s", rr.Code, rr.Body.String())
	}
	started := decodeLoginBody(t, rr)
	if started["proxySlot"] != "slot-1" || started["proxy"] != strings.TrimPrefix(proxy.URL, "http://") {
		t.Fatalf("start 应回显槽与 host:port 出口: %#v", started)
	}

	mock.setMode("success")
	rr = loginCall(t, dp, token, http.MethodGet, "/accounts/login/poll?state=state-abc", nil)
	body := decodeLoginBody(t, rr)
	if body["status"] != "ok" {
		t.Fatalf("代理登录应成功: %#v", body)
	}
	stored := dp.pool.Get("uid-login-1")
	if stored == nil || stored.ProxySlot != "slot-1" || stored.Proxy != proxy.URL {
		t.Fatalf("账号应绑定并解析代理槽: %+v", stored)
	}

	// 自动选槽不能抢走已绑定账号的槽；无空闲槽时回落直连。
	rr = loginCall(t, dp, token, http.MethodPost, "/accounts/login/start", map[string]any{"proxySlot": "auto"})
	if rr.Code != http.StatusOK {
		t.Fatalf("auto start 状态=%d body=%s", rr.Code, rr.Body.String())
	}
	auto := decodeLoginBody(t, rr)
	if auto["proxySlot"] != "" || auto["proxy"] != "" {
		t.Fatalf("唯一槽已被占用时 auto 应直连: %#v", auto)
	}
}
