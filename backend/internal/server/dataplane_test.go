package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// testAccount 生成一个可用的 intl 账号 JSON。
func testAccount(uid, token string) string {
	return fmt.Sprintf(`{"uid":%q,"nickname":%q,"realm":"intl","accessToken":%q,"enabled":true,"product":"workbuddy","refreshToken":""}`, uid, "nick-"+uid, token)
}

// newTestPlane 构造带 mock 上游的数据面。
func newTestPlane(t *testing.T, upstream string, accounts ...string) *DataPlane {
	t.Helper()
	dir := t.TempDir()
	for i, raw := range accounts {
		path := filepath.Join(dir, fmt.Sprintf("acc%d.json", i))
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatalf("写入账号失败: %v", err)
		}
	}
	cfg := &config.Config{AccountsDir: dir, UsageDir: t.TempDir()}
	pool := core.NewPool(dir)
	if err := pool.Load(); err != nil {
		t.Fatalf("加载账号池失败: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{}))
	dp := NewDataPlane(cfg, pool, core.NewGovernor(), core.OpenSettings(dir), core.NewSessions(time.Hour), netx.NewRegistry(), logger)
	dp.upstreamOverride = upstream
	t.Cleanup(dp.Close)
	return dp
}

// chatPayload 构造一次 chat 请求体。
func chatPayload(model string, stream bool) string {
	return fmt.Sprintf(`{"model":%q,"stream":%v,"messages":[{"role":"user","content":"hi"}]}`, model, stream)
}

// TestChatNonStream 验证非流式 chat 透传。
func TestChatNonStream(t *testing.T) {
	var gotPath string
	var gotBody atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		gotBody.Store(string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", false)))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管 chat 请求")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("响应未透传: %s", rec.Body.String())
	}
	if gotPath != "/chat" {
		t.Fatalf("上游路径 = %q", gotPath)
	}
	if body, _ := gotBody.Load().(string); !strings.Contains(body, `"hi"`) {
		t.Fatalf("上游请求体缺少消息: %s", body)
	}
}

// TestChatStreamZeroBuffer 验证流式逐帧转发。
func TestChatStreamZeroBuffer(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for i := 0; i < 3; i++ {
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"c%d\"}}]}\n\n", i)
			flusher.Flush()
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", true)))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Count(body, "data: ") < 4 {
		t.Fatalf("帧数不足: %q", body)
	}
	if !strings.Contains(body, "[DONE]") {
		t.Fatalf("缺少 [DONE]: %q", body)
	}
	if got := rec.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("缺少零缓冲头: %q", got)
	}
}

// TestForbiddenRestrictionNoSwitch 验证 403/11140 不换号并全池 hold。
func TestForbiddenRestrictionNoSwitch(t *testing.T) {
	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":11140,"message":"restricted"}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"), testAccount("u2", "tok2"))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", false)))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("风控应只打一次上游，实际 %d 次", got)
	}
	if !dp.gov.RestrictionHeld() {
		t.Fatalf("应触发全池 restriction_hold")
	}
}

// TestRateLimitSwitchesAccount 验证 429 触发换号。
func TestRateLimitSwitchesAccount(t *testing.T) {
	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&hits, 1)
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"fallback ok"}}]}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"), testAccount("u2", "tok2"))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", false)))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("应换号成功，状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := atomic.LoadInt32(&hits); got < 2 {
		t.Fatalf("应至少两次上游调用，实际 %d", got)
	}
}

// TestResponsesNonStream 验证 Responses 请求转换。
func TestResponsesNonStream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"cmpl-1","choices":[{"message":{"role":"assistant","content":"resp ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	payload := `{"model":"hy4-preview","input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管 responses")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if out["object"] != "response" {
		t.Fatalf("object = %v", out["object"])
	}
}

// TestMessagesStream 验证 Anthropic 流式事件。
func TestMessagesStream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	payload := `{"model":"hy4-preview","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管 messages")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "message_start") || !strings.Contains(body, "message_stop") {
		t.Fatalf("缺少 Anthropic 事件: %q", body)
	}
}

// TestRealmFallbackToPython 验证未知 realm 交回上一层（M4a 后五个已知 realm 都已由 Go 接管）。
func TestRealmFallbackToPython(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat", testAccount("u1", "tok1"))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?realm=legacy", strings.NewReader(chatPayload("hy4-preview", false)))
	rec := httptest.NewRecorder()
	if dp.Route(rec, req) {
		t.Fatalf("未知 realm 不应被 Go 接管")
	}
}

// TestPinnedChatRoute 验证 /u/<uid>/v1/chat/completions 定向账号。
func TestPinnedChatRoute(t *testing.T) {
	var hit int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hit, 1)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"pinned"}}]}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("pinned-uid", "tok1"), testAccount("other", "tok2"))
	req := httptest.NewRequest(http.MethodPost, "/u/pinned-uid/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", false)))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("pinned 路由未接管")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if atomic.LoadInt32(&hit) != 1 {
		t.Fatalf("应命中一次上游")
	}
}

// TestModelsEndpoint 验证模型目录（含 workbuddy-cn / workbuddy-intl 别名）。
func TestModelsEndpoint(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat", testAccount("u1", "tok1"))
	for _, target := range []string{"/v1/models", "/v1/models?realm=workbuddy-cn", "/v1/models?realm=workbuddy-intl"} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		if !dp.Route(rec, req) {
			t.Fatalf("%s 模型路由未接管", target)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 状态码 = %d", target, rec.Code)
		}
		var out struct {
			Object string           `json:"object"`
			Data   []map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s 响应不是 JSON: %v", target, err)
		}
		if out.Object != "list" || len(out.Data) == 0 {
			t.Fatalf("%s 模型目录结构异常: %s", target, rec.Body.String())
		}
	}
}

// TestAPIKeyModelGate 验证密钥级模型白名单。
func TestAPIKeyModelGate(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	settings := `{"api_keys":[{"key":"sk-test","realm":"cn","models":["allowed-model"]}]}`
	if err := os.WriteFile(filepath.Join(dp.cfg.AccountsDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatalf("写入设置失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("blocked-model", false)))
	req.Header.Set("Authorization", "Bearer sk-test")
	rec := httptest.NewRecorder()
	dp.Route(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("应拒绝未授权模型，状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?realm=intl", strings.NewReader(chatPayload("allowed-model", false)))
	req2.Header.Set("x-api-key", "sk-test")
	rec2 := httptest.NewRecorder()
	dp.Route(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("授权模型应放行，状态码 = %d, body=%s", rec2.Code, rec2.Body.String())
	}
}

// TestPayloadTooLarge 验证请求体上限。
func TestPayloadTooLarge(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat", testAccount("u1", "tok1"))
	dp.cfg.MaxPayloadBytes = 16
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", false)))
	rec := httptest.NewRecorder()
	dp.Route(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("应为 413，实际 %d", rec.Code)
	}
}

// TestResponsesStream 验证 /v1/responses 流式：上游拿到 stream:true，输出 Responses 事件。
func TestResponsesStream(t *testing.T) {
	var sawStream bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		sawStream, _ = req["stream"].(bool)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hel\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	payload := `{"model":"hy4-preview","stream":true,"input":"hi"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管 responses")
	}
	if !sawStream {
		t.Fatalf("流式开关未回传到上游 chat 请求体")
	}
	body := rec.Body.String()
	for _, want := range []string{"event: response.created", "response.output_text.delta", "event: response.completed"} {
		if !strings.Contains(body, want) {
			t.Fatalf("缺少事件 %q: %s", want, body)
		}
	}
	if !strings.Contains(body, `"model":"hy4-preview"`) {
		t.Fatalf("流式响应应回显请求模型: %s", body)
	}
}

// TestWorkBuddyV3ConfigCatalog 验证 /v3/config 拉取、元数据投影与磁盘缓存回退。
func TestWorkBuddyV3ConfigCatalog(t *testing.T) {
	v3Payload := `{
		"code": 0,
		"msg": "OK",
		"data": {
			"agents": [{"name": "cli", "tags": ["cli"], "models": ["minimax-m4", "glm-5.4"]}],
			"models": [
				{
					"id": "minimax-m4",
					"name": "MiniMax-M4",
					"descriptionZh": "MiniMax 旗舰模型",
					"vendor": "f",
					"credits": "x0.35",
					"maxInputTokens": 1000000,
					"maxOutputTokens": 128000,
					"supportsImages": true,
					"supportsToolCall": true,
					"supportsReasoning": true,
					"reasoning": {"supportedEfforts": ["low", "medium", "high"]},
					"temperature": 1
				},
				{
					"id": "glm-5.4",
					"name": "GLM-5.4",
					"credits": "x0.69",
					"maxInputTokens": 300000,
					"maxOutputTokens": 32768,
					"supportsImages": true,
					"disabledMultimodal": true,
					"supportsToolCall": true,
					"supportsReasoning": false
				},
				{"id": "hunyuan-image-alpha", "name": "Hunyuan Image", "tags": ["text-to-image"]},
				{"id": "wb-lite", "name": "wb-lite", "disabled": true}
			]
		}
	}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v3/config" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(v3Payload))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	cnAcc := `{"uid":"cn1","nickname":"cn-1","realm":"cn","accessToken":"tok-cn","enabled":true,"product":"workbuddy","refreshToken":""}`
	dp := newTestPlane(t, upstream.URL+"/chat", cnAcc)
	req := httptest.NewRequest(http.MethodGet, "/v1/models?realm=workbuddy-cn", nil)
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("/v1/models?realm=workbuddy-cn 未被接管")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Object  string           `json:"object"`
		Realm   string           `json:"realm"`
		Catalog map[string]any   `json:"catalog"`
		Data    []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应非 JSON: %v", err)
	}
	if out.Realm != "cn" || out.Catalog["source"] != "remote" {
		t.Fatalf("realm/catalog = %q / %v", out.Realm, out.Catalog)
	}
	if len(out.Data) != 2 || out.Data[0]["id"] != "minimax-m4" || out.Data[1]["id"] != "glm-5.4" {
		t.Fatalf("模型列表 = %v", out.Data)
	}
	m0 := out.Data[0]
	if m0["owned_by"] != "workbuddy" || m0["credits"] != "x0.35" || m0["supports_vision"] != true || m0["supports_reasoning"] != true {
		t.Fatalf("minimax-m4 元数据异常: %v", m0)
	}
	if out.Data[1]["supports_vision"] != false {
		t.Fatalf("disabledMultimodal=true 时 supports_vision 应为 false: %v", out.Data[1])
	}

	// 验证已落盘 catalog/product-config-cn.json，且新数据面在上游不可达时能从磁盘缓存恢复。
	dumpPath := dp.catalogDumpPath("cn")
	if _, err := os.Stat(dumpPath); err != nil {
		t.Fatalf("未写出磁盘缓存 %s: %v", dumpPath, err)
	}
	dpOffline := newTestPlane(t, "http://127.0.0.1:1/chat", cnAcc)
	dpOffline.cfg.AccountsDir = dp.cfg.AccountsDir
	req2 := httptest.NewRequest(http.MethodGet, "/v1/models?realm=workbuddy-cn", nil)
	rec2 := httptest.NewRecorder()
	if !dpOffline.Route(rec2, req2) {
		t.Fatalf("离线回退路由未接管")
	}
	var out2 struct {
		Catalog map[string]any   `json:"catalog"`
		Data    []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &out2); err != nil {
		t.Fatalf("离线响应非 JSON: %v", err)
	}
	if out2.Catalog["source"] != "cache" || len(out2.Data) != 2 {
		t.Fatalf("期望命中磁盘缓存 source=cache, got %v (len=%d)", out2.Catalog, len(out2.Data))
	}
}
