package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestCompletionsNonStream 验证 /v1/completions 请求的 prompt 转成 messages，
// 响应再封回 legacy text_completion。
func TestCompletionsNonStream(t *testing.T) {
	var gotBody atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		gotBody.Store(string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-abc","object":"chat.completion","created":1700000000,"model":"hy4-preview","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"total_tokens":5}}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	req := httptest.NewRequest(http.MethodPost, "/v1/completions", strings.NewReader(`{"model":"hy4-preview","prompt":"say hi","max_tokens":16}`))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管 completions 请求")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Choices []struct {
			Text         string `json:"text"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v body=%s", err, rec.Body.String())
	}
	if out.Object != "text_completion" {
		t.Fatalf("object = %q", out.Object)
	}
	if out.ID != "cmpl-abc" {
		t.Fatalf("id = %q", out.ID)
	}
	if len(out.Choices) != 1 || out.Choices[0].Text != "hello" || out.Choices[0].FinishReason != "stop" {
		t.Fatalf("choices = %+v", out.Choices)
	}
	body, _ := gotBody.Load().(string)
	if !strings.Contains(body, `"messages"`) || !strings.Contains(body, "say hi") {
		t.Fatalf("上游请求体没有把 prompt 转成 messages: %s", body)
	}
	if strings.Contains(body, `"prompt"`) {
		t.Fatalf("上游请求体不应再带 prompt: %s", body)
	}
}

// TestCompletionsStream 验证 legacy 流式：chat chunk 转成 text_completion 帧并收口 [DONE]。
func TestCompletionsStream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		frames := []string{
			`{"id":"chatcmpl-xyz","created":1,"model":"hy4","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`,
			`{"id":"chatcmpl-xyz","created":1,"model":"hy4","choices":[{"index":0,"delta":{"content":"he"},"finish_reason":null}]}`,
			`{"id":"chatcmpl-xyz","created":1,"model":"hy4","choices":[{"index":0,"delta":{"content":"llo"},"finish_reason":null}]}`,
			`{"id":"chatcmpl-xyz","created":1,"model":"hy4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		}
		for _, f := range frames {
			_, _ = w.Write([]byte("data: " + f + "\n\n"))
			flusher.Flush()
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	req := httptest.NewRequest(http.MethodPost, "/v1/completions", strings.NewReader(`{"model":"hy4-preview","prompt":"hi","stream":true}`))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"object":"text_completion"`) {
		t.Fatalf("帧不是 text_completion: %s", body)
	}
	if strings.Contains(body, "chat.completion.chunk") {
		t.Fatalf("不应泄漏 chat.completion.chunk: %s", body)
	}
	if !strings.Contains(body, `"text":"he"`) || !strings.Contains(body, `"text":"llo"`) {
		t.Fatalf("内容帧缺失: %s", body)
	}
	if !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("结束帧缺失: %s", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("缺少 [DONE]: %s", body)
	}
}

// TestCompletionsPromptArray 验证 prompt 数组被合并成一条 user 消息，非法 prompt 给 400。
func TestCompletionsPromptArray(t *testing.T) {
	var gotBody atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		gotBody.Store(string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"index":0,"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	req := httptest.NewRequest(http.MethodPost, "/v1/completions", strings.NewReader(`{"model":"hy4","prompt":["a","b"]}`))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var probe struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	body, _ := gotBody.Load().(string)
	_ = json.Unmarshal([]byte(body), &probe)
	var userMsgs []string
	for _, m := range probe.Messages {
		if m.Role == "user" {
			userMsgs = append(userMsgs, m.Content)
		}
	}
	if len(userMsgs) != 1 || userMsgs[0] != "a\nb" {
		t.Fatalf("prompt 数组未按行合并: %s", body)
	}

	bad := httptest.NewRequest(http.MethodPost, "/v1/completions", strings.NewReader(`{"model":"hy4","prompt":123}`))
	badRec := httptest.NewRecorder()
	if !dp.Route(badRec, bad) {
		t.Fatalf("路由未接管非法 prompt 请求")
	}
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("非法 prompt 状态码 = %d, body=%s", badRec.Code, badRec.Body.String())
	}
}

// TestAnthropicMessagesDisabled 验证 settings.enable_anthropic_messages=false 时
// /v1/messages 与 count_tokens 都返回 404。
func TestAnthropicMessagesDisabled(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat", testAccount("u1", "tok1"))
	if err := dp.settings.Merge(map[string]any{"enable_anthropic_messages": false}); err != nil {
		t.Fatalf("写 settings 失败: %v", err)
	}
	for _, target := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`))
		rec := httptest.NewRecorder()
		if !dp.Route(rec, req) {
			t.Fatalf("%s 路由未接管", target)
		}
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s 状态码 = %d, body=%s", target, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "disabled") {
			t.Fatalf("%s 响应文案 = %s", target, rec.Body.String())
		}
	}
}

// TestCORSPreflight 验证 /v1/* 的 CORS 预检与简单响应头。
func TestCORSPreflight(t *testing.T) {
	env := newTestEnv(t, testDist())
	g := env.gateway

	pre := serve(g, http.MethodOptions, "/v1/chat/completions", map[string]string{
		"Origin":                         "http://localhost:3000",
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "authorization,content-type",
	})
	if pre.Code != http.StatusNoContent {
		t.Fatalf("预检状态码 = %d", pre.Code)
	}
	if got := pre.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Allow-Origin = %q", got)
	}
	if got := pre.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "POST") {
		t.Fatalf("Allow-Methods = %q", got)
	}
	if got := pre.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(strings.ToLower(got), "authorization") {
		t.Fatalf("Allow-Headers = %q", got)
	}

	models := serve(g, http.MethodGet, "/v1/models", nil)
	if got := models.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("/v1/models Allow-Origin = %q", got)
	}
	health := serve(g, http.MethodGet, "/health", nil)
	if got := health.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("/health 不应带 Allow-Origin: %q", got)
	}
}

// TestRestrictionResetRoute 验证 /settings/restriction/reset 同时清掉内存 hold 与账号落盘受限状态。
func TestRestrictionResetRoute(t *testing.T) {
	env := newTestEnv(t, testDist())
	g := env.gateway
	dp := newTestPlane(t, "http://127.0.0.1:1/chat", testAccount("u1", "tok1"))
	g.data = dp

	acc := dp.pool.Accounts()[0]
	if acc == nil {
		t.Fatal("账号池为空")
	}
	dec := dp.gov.OnUpstreamStatus(acc, "hy4-preview", http.StatusForbidden, 11140)
	if !dec.Hold || !dp.gov.RestrictionHeld() || acc.RestrictedUntil == 0 {
		t.Fatalf("未进入连坐 hold: dec=%+v restricted=%d", dec, acc.RestrictedUntil)
	}

	unauth := serveJSON(g, http.MethodPost, "/settings/restriction/reset", "", nil)
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("未鉴权状态码 = %d", unauth.Code)
	}

	token := login(t, g)
	rec := serveJSON(g, http.MethodPost, "/settings/restriction/reset", "", authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("重置状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		OK              bool           `json:"ok"`
		RestrictionHold map[string]any `json:"restriction_holds"`
		ClearedAccounts int            `json:"cleared_accounts"`
		Held            bool           `json:"held"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("响应不是 JSON: %v, body=%s", err, rec.Body.String())
	}
	if !payload.OK || payload.ClearedAccounts != 1 || payload.Held {
		t.Fatalf("响应内容异常: %s", rec.Body.String())
	}
	if dp.gov.RestrictionHeld() {
		t.Fatal("内存 hold 未清除")
	}
	if acc.RestrictedUntil != 0 {
		t.Fatalf("账号 RestrictedUntil = %d, 期望 0", acc.RestrictedUntil)
	}
	// 重新从磁盘加载，确认清零已落盘。
	reloaded := dp.pool.Accounts()[0]
	if reloaded.RestrictedUntil != 0 {
		t.Fatalf("落盘后 RestrictedUntil = %d", reloaded.RestrictedUntil)
	}
}

// TestDeletedAPIKeyDoesNotGate 验证已删除/已停用的 api_keys 记录不参与鉴权门控。
func TestDeletedAPIKeyDoesNotGate(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"index":0,"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL+"/chat", testAccount("u1", "tok1"))
	if err := dp.settings.Merge(map[string]any{"api_keys": []map[string]any{
		{"id": "k-old", "key": "sk-old", "deleted_at": "2026-01-01T00:00:00Z"},
		{"id": "k-off", "key": "sk-off", "enabled": false},
	}}); err != nil {
		t.Fatalf("写 settings 失败: %v", err)
	}
	if dp.apiKeyRequired() {
		t.Fatal("已删除/停用的 key 不应要求鉴权")
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatPayload("hy4-preview", false)))
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		t.Fatalf("路由未接管")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
}

// TestIdentityProductOverride 验证 X-Identity 头 > 账号 product > 全局 identity_product。
func TestIdentityProductOverride(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat", testAccount("u1", "tok1"))
	acc := dp.pool.Accounts()[0]
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Identity", "vscode")
	if got := dp.identityProduct(acc, req); got != "vscode" {
		t.Fatalf("X-Identity 未生效: %q", got)
	}
	if got := dp.identityProduct(acc, nil); got != "workbuddy" {
		t.Fatalf("账号 product 应优先: %q", got)
	}
	if err := dp.settings.Merge(map[string]any{"identity_product": "cli"}); err != nil {
		t.Fatalf("写 settings 失败: %v", err)
	}
	if got := dp.identityProduct(nil, nil); got != "cli" {
		t.Fatalf("全局 identity_product 未生效: %q", got)
	}
}
