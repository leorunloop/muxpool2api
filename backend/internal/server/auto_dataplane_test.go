package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"muxpool2api/backend/internal/core"
)

// autoTestUpstream 是 WorkBuddy 的假上游：记录调用次数，可配置返回状态码。
type autoTestUpstream struct {
	srv    *httptest.Server
	calls  int32
	mu     sync.Mutex
	status int
	body   string
	paths  []string
	// failFirst 是前 N 次调用返回 failStatus/failBody，之后返回正常 200。
	failFirst  int32
	failStatus int
	failBody   string
}

func newAutoTestUpstream(t *testing.T) *autoTestUpstream {
	t.Helper()
	u := &autoTestUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&u.calls, 1)
		_, _ = io.ReadAll(r.Body)
		u.mu.Lock()
		u.paths = append(u.paths, r.URL.Path)
		status, text := u.status, u.body
		if n := atomic.LoadInt32(&u.calls); u.failFirst > 0 && n <= u.failFirst {
			status, text = u.failStatus, u.failBody
		}
		u.mu.Unlock()
		if status == 0 {
			status = http.StatusOK
		}
		if text == "" {
			text = `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, text)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *autoTestUpstream) setStatus(status int, body string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.status = status
	u.body = body
}

// failFirstN 让前 n 次调用返回 status/body，之后的调用恢复正常的 200。
func (u *autoTestUpstream) failFirstN(n int32, status int, body string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.failFirst = n
	u.failStatus = status
	u.failBody = body
}

func (u *autoTestUpstream) callCount() int32 { return atomic.LoadInt32(&u.calls) }

// newAutoPlane 构造一个带 WorkBuddy 假上游的数据面，settings 中的 auto_pool
// 段由调用方通过 settingsJSON 传入。
func newAutoPlane(t *testing.T, settingsJSON string, accounts ...string) (*DataPlane, *autoTestUpstream) {
	t.Helper()
	upstream := newAutoTestUpstream(t)
	dp := newTestPlane(t, upstream.srv.URL, accounts...)
	if settingsJSON != "" {
		if err := os.WriteFile(filepath.Join(dp.cfg.AccountsDir, "settings.json"), []byte(settingsJSON), 0o600); err != nil {
			t.Fatalf("写 settings.json 失败: %v", err)
		}
		dp.settings = core.OpenSettings(dp.cfg.AccountsDir)
	}
	return dp, upstream
}

func doAutoRequest(dp *DataPlane, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	dp.Route(rec, req)
	return rec
}

// TestAutoChatRoutesToCandidate 验证 realm=auto 的 chat 请求能调度到 WorkBuddy 账号。
func TestAutoChatRoutesToCandidate(t *testing.T) {
	dp, upstream := newAutoPlane(t, `{"auto_pool":{"enabled":true}}`, testAccount("u-cn", "tok-cn"))
	rec := doAutoRequest(dp, http.MethodPost, "/v1/chat/completions?realm=auto", chatPayload("deepseek-v4.1-flash", false), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if upstream.callCount() != 1 {
		t.Fatalf("上游调用次数 = %d", upstream.callCount())
	}
}

// TestAutoDisabledReturns503 验证 auto_pool.enabled=false 时返回 503。
func TestAutoDisabledReturns503(t *testing.T) {
	dp, _ := newAutoPlane(t, `{"auto_pool":{"enabled":false}}`, testAccount("u-cn", "tok-cn"))
	rec := doAutoRequest(dp, http.MethodPost, "/v1/chat/completions?realm=auto", chatPayload("m", false), nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "auto pool is disabled") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

// TestAutoEmptyPoolReturns503 验证没有可用候选时返回 503。
func TestAutoEmptyPoolReturns503(t *testing.T) {
	dp, _ := newAutoPlane(t, `{"auto_pool":{"enabled":true,"exclude_realms":["intl"]}}`, testAccount("u-cn", "tok-cn"))
	rec := doAutoRequest(dp, http.MethodPost, "/v1/chat/completions?realm=auto", chatPayload("m", false), nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "no available channel in auto pool") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

// TestAutoFailoverOnBeforeFirstByte 验证首个候选返回 5xx 时切到下一个候选并成功，
// 且客户端只看到最终那次成功响应（不看到之前的 502 错误体）。
func TestAutoFailoverOnBeforeFirstByte(t *testing.T) {
	dp, upstream := newAutoPlane(t, `{"auto_pool":{"enabled":true,"max_failovers":4}}`,
		testAccount("u1", "tok1"), testAccount("u2", "tok2"))
	upstream.failFirstN(1, http.StatusBadGateway, `{"error":"boom"}`)
	rec := doAutoRequest(dp, http.MethodPost, "/v1/chat/completions?realm=auto", chatPayload("deepseek-v4.1-flash", false), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := upstream.callCount(); got != 2 {
		t.Fatalf("期望恰好 2 次上游调用（首次失败 + 换号成功），实际 %d", got)
	}
	if strings.Contains(rec.Body.String(), "boom") {
		t.Fatalf("客户端看到了被拦下的 502 错误体: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"chat.completion"`) {
		t.Fatalf("响应不像 chat completion: %s", rec.Body.String())
	}
}

// TestAutoAllCandidatesFailReplaysLastError 验证所有候选都失败时把最后一次错误回放给客户端。
func TestAutoAllCandidatesFailReplaysLastError(t *testing.T) {
	dp, upstream := newAutoPlane(t, `{"auto_pool":{"enabled":true,"max_failovers":4}}`,
		testAccount("u1", "tok1"), testAccount("u2", "tok2"))
	upstream.setStatus(http.StatusBadGateway, `{"error":"all down"}`)
	rec := doAutoRequest(dp, http.MethodPost, "/v1/chat/completions?realm=auto", chatPayload("deepseek-v4.1-flash", false), nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := upstream.callCount(); got < 2 {
		t.Fatalf("期望两个候选都被尝试，实际 %d 次", got)
	}
	if !strings.Contains(rec.Body.String(), "upstream status 502") {
		t.Fatalf("未回放最后一次错误: %s", rec.Body.String())
	}
}

// TestAutoStreamsToClient 验证 realm=auto 的流式响应直通。
func TestAutoStreamsToClient(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	dp := newTestPlane(t, upstream.URL, testAccount("u-cn", "tok-cn"))
	rec := doAutoRequest(dp, http.MethodPost, "/v1/chat/completions?realm=auto", chatPayload("deepseek-v4.1-flash", true), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("流式响应缺失结束标记: %s", rec.Body.String())
	}
}

// TestAutoModelsAggregatesRealms 验证 realm=auto 的 /v1/models 聚合多通道目录。
func TestAutoModelsAggregatesRealms(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"deepseek-flash"},{"id":"qwen-max"}]}`)
	}))
	defer upstream.Close()
	dp := newQuworkTestPlane(t, upstream.URL)
	// newQuworkTestPlane 覆写了 settings.json，补回 auto_pool 段。
	if err := dp.settings.Merge(map[string]any{"auto_pool": map[string]any{"enabled": true}}); err != nil {
		t.Fatalf("merge auto_pool: %v", err)
	}
	rec := doAutoRequest(dp, http.MethodGet, "/v1/models?realm=auto", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Object string `json:"object"`
		Realm  string `json:"realm"`
		Data   []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if out.Object != "list" || out.Realm != "auto" {
		t.Fatalf("object/realm = %v/%v", out.Object, out.Realm)
	}
	ids := map[string]bool{}
	for _, m := range out.Data {
		ids[m.ID] = true
	}
	if !ids["deepseek-v4.1-flash"] {
		t.Fatalf("缺少默认入口模型: %v", ids)
	}
	if !ids["deepseek-flash"] && !ids["qwen-max"] {
		t.Fatalf("未聚合 quwork 模型目录: %v", ids)
	}
}

// TestAutoRealmOptionsAndSwitch 验证 auto 在自动池就绪时可选，并可被设为默认出口。
func TestAutoRealmOptionsAndSwitch(t *testing.T) {
	dp, _ := newAutoPlane(t, `{"auto_pool":{"enabled":true}}`, testAccount("u-cn", "tok-cn"))

	rec := doAutoRequest(dp, http.MethodGet, "/realm", "", nil)
	var got struct {
		Current string   `json:"current"`
		Options []string `json:"options"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是 JSON: %v (%s)", err, rec.Body.String())
	}
	found := false
	for _, o := range got.Options {
		if o == "auto" {
			found = true
		}
	}
	if !found {
		t.Fatalf("options 缺少 auto: %v", got.Options)
	}

	// 无面板会话的 POST 必须被拒。
	rec = doAutoRequest(dp, http.MethodPost, "/realm", `{"realm":"auto"}`, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("无面板会话 POST /realm 状态码 = %d", rec.Code)
	}

	token := dp.sessions.Create()
	rec = doAutoRequest(dp, http.MethodPost, "/realm", `{"realm":"auto"}`, map[string]string{panelTokenHeader: token})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /realm 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if dp.activeRealm() != realmAuto {
		t.Fatalf("activeRealm = %q", dp.activeRealm())
	}
}

// TestAutoRealmNotSelectableWhenPoolDisabled 验证自动池关闭时 auto 不出现在选项里。
func TestAutoRealmNotSelectableWhenPoolDisabled(t *testing.T) {
	dp, _ := newAutoPlane(t, `{"auto_pool":{"enabled":false}}`, testAccount("u-cn", "tok-cn"))
	for _, o := range dp.realmOptions() {
		if o == realmAuto {
			t.Fatalf("自动池关闭时 options 不应包含 auto: %v", dp.realmOptions())
		}
	}
}

// TestAutoCrossRealmFailover 验证 WorkBuddy 上游全部失败后可以跨通道切换到 QuWork。
func TestAutoCrossRealmFailover(t *testing.T) {
	wbUpstream := newAutoTestUpstream(t)
	wbUpstream.setStatus(http.StatusBadGateway, `{"error":"boom"}`)

	dp := newTestPlane(t, wbUpstream.srv.URL, testAccount("u-cn", "tok-cn"))
	qwUpstream := newQuworkUpstream(t, nil, nil)
	t.Setenv("MUXPOOL2API_QUWORK_LLM_BASE_URL", qwUpstream.URL+"/v1")
	qdir := filepath.Join(dp.cfg.AccountsDir, "quwork")
	if err := os.MkdirAll(qdir, 0o700); err != nil {
		t.Fatal(err)
	}
	acct := `{"uid":"qw-1","nickname":"QuWork One","api_key":"qw-key-1","access_token":"qw-token-1","expires_at":4102444800,"source":"manual","updated_at":1}`
	if err := os.WriteFile(filepath.Join(qdir, "quwork-qw-1.json"), []byte(acct), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dp.settings.Merge(map[string]any{
		"quwork":    map[string]any{"enabled": true, "max_concurrent": 2, "timeout_seconds": 10, "stream_timeout_seconds": 30, "models_ttl_seconds": 300, "balance_ttl_seconds": 60},
		"auto_pool": map[string]any{"enabled": true, "max_failovers": 4},
	}); err != nil {
		t.Fatal(err)
	}
	dp.quworkService().Reload()

	cfg := LoadAutoPoolConfig(dp.settings)
	for _, c := range dp.autoCandidates(dp.clockNow(), cfg) {
		t.Logf("cand %s/%s enabled=%v token=%v cooling=%v exhausted=%v", c.Realm, c.UID, c.Enabled, c.TokenValid, c.Cooling, c.QuotaExhausted)
	}
	t.Logf("enabled realms: %v", dp.autoEnabledRealms(cfg))

	rec := doAutoRequest(dp, http.MethodPost, "/v1/chat/completions?realm=auto", chatPayload("deepseek-v4.1-flash", false), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if wbUpstream.callCount() < 1 {
		t.Fatalf("应先尝试 WorkBuddy 上游")
	}
	if !strings.Contains(rec.Body.String(), "hi") {
		t.Fatalf("响应不像 QuWork 输出: %s", rec.Body.String())
	}
}

// TestAutoSkipsExcludedRealm 验证 exclude_realms 生效：排除 quwork 后请求回落到 WorkBuddy。
func TestAutoSkipsExcludedRealm(t *testing.T) {
	dp, upstream := newAutoPlane(t, `{"auto_pool":{"enabled":true,"exclude_realms":["quwork"]}}`, testAccount("u-cn", "tok-cn"))
	rec := doAutoRequest(dp, http.MethodPost, "/v1/chat/completions?realm=auto", chatPayload("deepseek-v4.1-flash", false), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if upstream.callCount() != 1 {
		t.Fatalf("上游调用次数 = %d", upstream.callCount())
	}
}

// TestAutoNonStreamRecordUsage 验证 auto 请求会计入用量记录（realm 为实际通道）。
func TestAutoNonStreamRecordUsage(t *testing.T) {
	dp, _ := newAutoPlane(t, `{"auto_pool":{"enabled":true}}`, testAccount("u-cn", "tok-cn"))
	rec := doAutoRequest(dp, http.MethodPost, "/v1/chat/completions?realm=auto", chatPayload("deepseek-v4.1-flash", false), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	entries, err := os.ReadDir(dp.cfg.UsageDir)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jsonl") {
			total++
		}
	}
	if total == 0 {
		t.Fatalf("usage 目录下没有用量记录: %v", entries)
	}
}

// TestAutoRouteRequestStickyKeyWithoutRecord 验证未识别到密钥记录（record == nil）时，
// autoRouteRequest 依然依据请求自身的会话/对话/首条消息计算 StickyKey，
// 而不是提前返回导致无密钥路径的会话粘性失效。
func TestAutoRouteRequestStickyKeyWithoutRecord(t *testing.T) {
	dp, _ := newAutoPlane(t, `{"auto_pool":{"enabled":true}}`, testAccount("u-cn", "tok-cn"))
	cfg := LoadAutoPoolConfig(dp.settings)
	body := []byte(`{"model":"deepseek-v4.1-flash","session_id":"sess-1","messages":[{"role":"user","content":"hello 粘性"}]}`)

	got := dp.autoRouteRequest(nil, body, cfg)
	if got.StickyKey == "" {
		t.Fatalf("record == nil 时 StickyKey 不应为空")
	}
	if want := BuildStickyKey("sess-1", "", "", "hello 粘性"); got.StickyKey != want {
		t.Fatalf("StickyKey = %q, want %q", got.StickyKey, want)
	}
	if got.Model != "deepseek-v4.1-flash" {
		t.Fatalf("Model = %q", got.Model)
	}
	// 同一会话两次组装得到同一粘性键；换会话则不同。
	if again := dp.autoRouteRequest(nil, body, cfg); again.StickyKey != got.StickyKey {
		t.Fatalf("同一请求两次组装 StickyKey 应一致")
	}
	other := dp.autoRouteRequest(nil, []byte(`{"model":"deepseek-v4.1-flash","session_id":"sess-2","messages":[{"role":"user","content":"hello"}]}`), cfg)
	if other.StickyKey == got.StickyKey {
		t.Fatalf("不同会话的 StickyKey 不应相同")
	}
	// 带密钥记录时行为不变。
	withRecord := dp.autoRouteRequest(&apiKeyRecord{ID: "key-1"}, body, cfg)
	if want := BuildStickyKey("sess-1", "", "key-1", "hello 粘性"); withRecord.StickyKey != want {
		t.Fatalf("带 record 时 StickyKey = %q, want %q", withRecord.StickyKey, want)
	}
}
