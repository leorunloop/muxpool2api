package doubaowork

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// newTestService 在 t.TempDir() 里创建一个启用的 doubaowork 服务与一个账号。
func newTestService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	settings := `{"doubaowork":{"enabled":true,"max_concurrent":2,"timeout_seconds":10,"stream_timeout_seconds":30}}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatalf("写入 settings.json 失败: %v", err)
	}
	svc := New(dir, nil)
	if _, err := svc.Upsert("账号甲", "sessionid=sess-a; ttwid=tw-a; sid_tt=st-a", "", "", "", ""); err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	return svc
}

// sseUpstream 返回一个按固定 SSE 文本响应的假上游，并记录最近一次请求。
type sseUpstream struct {
	srv  *httptest.Server
	mu   sync.Mutex
	body string
	url  string
	hits int
}

func newSSEUpstream(t *testing.T, sse string, status int) *sseUpstream {
	t.Helper()
	u := &sseUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.body = string(raw)
		u.url = r.URL.String()
		u.hits++
		u.mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"message":"fake upstream error"}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	}))
	t.Cleanup(u.srv.Close)
	t.Setenv("MUXPOOL2API_DOUBAOWORK_CHAT_URL", u.srv.URL+"/chat/completion")
	return u
}

func (u *sseUpstream) lastBody() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.body
}

func (u *sseUpstream) lastURL() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.url
}

func (u *sseUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits
}

const sampleSSE = `event: SSE_ACK
data: {"ack_client_meta":{"conversation_id":"conv-1","section_id":"sec-1"}}

event: STREAM_CHUNK
data: {"patch_op":[{"patch_value":{"content_block":[{"block_type":10040,"content":{"thinking_block":{"streaming_title":"先想想"}}}]}}]}

event: CHUNK_DELTA
data: {"text":"你好"}

event: CHUNK_DELTA
data: {"text":"，世界"}

event: STREAM_CHUNK
data: {"patch_op":[{"patch_value":{"content_block":[{"block_type":10000,"content":{"text_block":{"text":"重复文本"}}}]}}]}

event: SSE_REPLY_END
data: {"end_type":1,"msg_finish_attr":{"brief":""}}

`

// collectStream 读完整个 Stream，返回解析后的 chunk 列表。
func collectStream(t *testing.T, st *Stream) []map[string]any {
	t.Helper()
	var out []map[string]any
	for {
		line, err := st.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("读流失败: %v", err)
		}
		if line == "[DONE]" {
			break
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("chunk 不是 JSON: %v: %s", err, line)
		}
		out = append(out, m)
	}
	return out
}

func TestParseModelSuffixes(t *testing.T) {
	cases := []struct {
		raw, display, effort string
		thinkTag             bool
	}{
		{"doubao-2.1-pro-think", "doubao-2.1-pro", "5", true},
		{"doubao-2.1-pro", "doubao-2.1-pro", "", false},
		{"kimi-k3-low", "kimi-k3", "3", false},
		{"glm-5.3-max", "glm-5.3", "7", false},
	}
	for _, c := range cases {
		p := ParseModel(c.raw, "")
		if p.DisplayModel != c.display || p.Effort != c.effort || p.ThinkTag != c.thinkTag {
			t.Errorf("ParseModel(%q) = display %q effort %q tag %v", c.raw, p.DisplayModel, p.Effort, p.ThinkTag)
		}
		if p.Spec == nil || p.UpstreamKey == "" {
			t.Errorf("ParseModel(%q) 未匹配到内置模型", c.raw)
		}
	}
	alias := ParseModel("deepseek", "")
	if alias.Spec == nil || alias.DisplayModel != "deepseek-v4-flash" {
		t.Fatalf("别名解析错误: %+v", alias)
	}
	unknown := ParseModel("custom-model", "")
	if unknown.Spec != nil || unknown.UpstreamKey != "custom-model" {
		t.Fatalf("未知模型应透传: %+v", unknown)
	}
	// 默认模型为空时兜底为默认模型。
	if p := ParseModel("", ""); p.DisplayModel != DefaultModelName {
		t.Fatalf("空模型应兜底默认: %+v", p)
	}
}

// TestStreamThinkingAndConversationReuse 验证流式思考块分离、正文去重、
// usage 尾包、模型映射以及会话 id 复用。
func TestStreamThinkingAndConversationReuse(t *testing.T) {
	up := newSSEUpstream(t, sampleSSE, http.StatusOK)
	svc := newTestService(t)
	payload := map[string]any{
		"model":          "doubao-2.1-pro-think",
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
		"messages":       []any{map[string]any{"role": "user", "content": "hi"}},
	}
	res, err := svc.OpenChat(context.Background(), ChatRequest{
		Payload:         payload,
		Prepared:        Prepare(payload, svc.Config()),
		SessionKey:      "sess-1",
		AllowedAccounts: []string{res0UID(svc)},
	})
	if err != nil {
		t.Fatalf("OpenChat 失败: %v", err)
	}
	chunks := collectStream(t, res.Stream)
	_ = res.Stream.Close()

	var content, reasoning strings.Builder
	var sawFinish bool
	var usage map[string]any
	for _, c := range chunks {
		chs, _ := c["choices"].([]any)
		for _, raw := range chs {
			ch, _ := raw.(map[string]any)
			delta, _ := ch["delta"].(map[string]any)
			if v, ok := delta["content"].(string); ok {
				content.WriteString(v)
			}
			if v, ok := delta["reasoning_content"].(string); ok {
				reasoning.WriteString(v)
			}
			if ch["finish_reason"] == "stop" {
				sawFinish = true
			}
		}
		if u, ok := c["usage"].(map[string]any); ok {
			usage = u
		}
	}
	if content.String() != "你好，世界" {
		t.Fatalf("正文聚合 = %q", content.String())
	}
	if !strings.Contains(reasoning.String(), "先想想") {
		t.Fatalf("思考块未分离: %q", reasoning.String())
	}
	if strings.Contains(content.String(), "重复文本") {
		t.Fatal("CHUNK_DELTA 之后不应再拼接 text block，避免正文重复")
	}
	if !sawFinish {
		t.Fatal("缺少 finish_reason=stop")
	}
	if usage == nil || usage["total_tokens"] == nil {
		t.Fatalf("缺少 usage 尾包: %v", usage)
	}

	body := up.lastBody()
	for _, want := range []string{`"model_item_key":"5"`, `"reasoning_effort":"5"`, `"conversation_id":""`} {
		if !strings.Contains(body, want) {
			t.Fatalf("上游请求体缺少 %s: %.500s", want, body)
		}
	}
	url := up.lastURL()
	if !strings.Contains(url, "device_id=") || !strings.Contains(url, "web_tab_id=") {
		t.Fatalf("上游 URL 缺少设备/查询参数: %s", url)
	}

	// 第二次同一会话应带上上一次的 conversation_id，且不再压平历史。
	payload2 := map[string]any{
		"model":    "doubao-2.1-pro-think",
		"stream":   true,
		"messages": []any{map[string]any{"role": "user", "content": "继续"}},
	}
	res2, err := svc.OpenChat(context.Background(), ChatRequest{
		Payload:    payload2,
		Prepared:   Prepare(payload2, svc.Config()),
		SessionKey: "sess-1",
	})
	if err != nil {
		t.Fatalf("第二次 OpenChat 失败: %v", err)
	}
	collectStream(t, res2.Stream)
	_ = res2.Stream.Close()
	if b := up.lastBody(); !strings.Contains(b, `"conversation_id":"conv-1"`) {
		t.Fatalf("第二次请求应复用 conversation_id: %.300s", b)
	}
}

// res0UID 返回服务里第一个账号的 uid（测试辅助）。
func res0UID(svc *Service) string {
	svc.ensureLoaded()
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	return svc.order[0]
}

// TestAggregateNonStream 验证非流式聚合结果。
func TestAggregateNonStream(t *testing.T) {
	sse := "event: CHUNK_DELTA\ndata: {\"text\":\"hello\"}\n\n" +
		"event: CHUNK_DELTA\ndata: {\"text\":\" world\"}\n\n" +
		"event: SSE_REPLY_END\ndata: {\"end_type\":1,\"msg_finish_attr\":{\"brief\":\"\"}}\n\n"
	newSSEUpstream(t, sse, http.StatusOK)
	svc := newTestService(t)
	payload := map[string]any{
		"model":    "doubao-2.1-pro",
		"stream":   false,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	res, err := svc.OpenChat(context.Background(), ChatRequest{Payload: payload, Prepared: Prepare(payload, svc.Config())})
	if err != nil {
		t.Fatalf("OpenChat 失败: %v", err)
	}
	out, err := AggregateStream(context.Background(), res.Stream, "doubao-2.1-pro")
	if err != nil {
		t.Fatalf("AggregateStream 失败: %v", err)
	}
	_ = res.Stream.Close()
	choices, _ := out["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("choices = %v", out["choices"])
	}
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "hello world" {
		t.Fatalf("正文 = %v", msg["content"])
	}
	if out["model"] != "doubao-2.1-pro" || out["object"] != "chat.completion" {
		t.Fatalf("聚合响应异常: %v", out)
	}
}

// TestAuthFailureDisablesAndFailsOver 验证 401 停用账号并自动换号重试成功。
func TestAuthFailureDisablesAndFailsOver(t *testing.T) {
	sse := "event: CHUNK_DELTA\ndata: {\"text\":\"ok\"}\n\n" +
		"event: SSE_REPLY_END\ndata: {\"end_type\":1,\"msg_finish_attr\":{\"brief\":\"\"}}\n\n"
	u := &sseUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		u.mu.Lock()
		u.hits++
		u.mu.Unlock()
		if strings.Contains(cookie, "sess-a") {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"cookie expired"}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	}))
	t.Cleanup(u.srv.Close)
	t.Setenv("MUXPOOL2API_DOUBAOWORK_CHAT_URL", u.srv.URL+"/chat/completion")

	svc := newTestService(t)
	first := svc.List()[0]["uid"].(string)
	if _, err := svc.Upsert("账号乙", "sessionid=sess-b; ttwid=tw-b", "", "", "", ""); err != nil {
		t.Fatalf("创建第二个账号失败: %v", err)
	}
	payload := map[string]any{
		"model":    "doubao-2.1-pro",
		"stream":   true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	res, err := svc.OpenChat(context.Background(), ChatRequest{Payload: payload, Prepared: Prepare(payload, svc.Config())})
	if err != nil {
		t.Fatalf("失败账号应自动换号成功: %v", err)
	}
	collectStream(t, res.Stream)
	_ = res.Stream.Close()
	if res.UID == first {
		t.Fatalf("应切换到第二个账号，实际 uid=%s", res.UID)
	}
	if a := svc.Get(first); a == nil || !a.Disabled {
		t.Fatalf("401 后首个账号应被停用: %+v", a)
	}
	if u.count() != 2 {
		t.Fatalf("上游命中次数 = %d, 期望 2", u.count())
	}
}

// TestRateLimitCooldown 验证 429 会写入冷却时间并返回 429 错误。
func TestRateLimitCooldown(t *testing.T) {
	newSSEUpstream(t, "", http.StatusTooManyRequests)
	svc := newTestService(t)
	payload := map[string]any{
		"model":    "doubao-2.1-pro",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	_, err := svc.OpenChat(context.Background(), ChatRequest{Payload: payload, Prepared: Prepare(payload, svc.Config())})
	if err == nil {
		t.Fatal("429 应返回错误")
	}
	var e *Error
	ok := errors.As(err, &e)
	if !ok || e.Status != http.StatusTooManyRequests {
		t.Fatalf("错误类型/状态异常: %#v", err)
	}
	a := svc.Get(res0UID(svc))
	if a == nil || a.CoolUntil <= nowFloat() {
		t.Fatalf("429 后应进入冷却: %+v", a)
	}
}

// TestQuotaParseThousands 验证额度接口返回的千分位字符串能被正确清洗累加。
func TestQuotaParseThousands(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"data":{"quota":{"feature_group_name":"豆包","window_limits":[{"total_amount":"1,000","used_amount":"250.5","used_percent":"25.5"},{"total_amount":"2,000","used_amount":"1,000","used_percent":"50"}]}}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MUXPOOL2API_DOUBAOWORK_QUOTA_URL", srv.URL+"/quota")

	svc := newTestService(t)
	out := svc.RefreshCredits(context.Background())
	if out["refreshed"] != 1 {
		t.Fatalf("RefreshCredits = %v", out)
	}
	acct := svc.List()[0]
	q, _ := acct["quota"].(map[string]any)
	if q == nil {
		t.Fatalf("账号缺少 quota: %v", acct)
	}
	if got := rawFloat(q["total"]); got != 3000 {
		t.Fatalf("total = %v, 期望 3000", q["total"])
	}
	if got := rawFloat(q["used"]); got != 1250.5 {
		t.Fatalf("used = %v, 期望 1250.5", q["used"])
	}
	if got := rawFloat(q["remaining"]); got != 1749.5 {
		t.Fatalf("remaining = %v, 期望 1749.5", q["remaining"])
	}
}

// TestCheckinIdempotent 验证签到幂等：同一自然日只打一次上游领奖，重复调用命中缓存。
func TestCheckinIdempotent(t *testing.T) {
	f := &fakeCampaign{
		launchStatus: 200,
		detailBodies: []string{detailBody(false, 0, 120)},
		claimStatus:  200,
		claimBody:    `{"code":0,"data":{"checked_in":true,"task_status":1}}`,
	}
	f.start(t)

	svc := newTestService(t)
	uid := res0UID(svc)
	first, err := svc.Checkin(context.Background(), uid)
	if err != nil {
		t.Fatalf("Checkin 失败: %v", err)
	}
	if first["status"] != "ok" {
		t.Fatalf("首次签到状态 = %v", first["status"])
	}
	second, err := svc.Checkin(context.Background(), uid)
	if err != nil {
		t.Fatalf("第二次 Checkin 失败: %v", err)
	}
	if second["status"] != "ok" || second["cached"] != true {
		t.Fatalf("同日重复签到应命中缓存: %v", second)
	}
	if f.claimCalls != 1 {
		t.Fatalf("同日领奖上游命中 = %d, 期望 1", f.claimCalls)
	}
}

// TestCheckinAlreadyToday 验证详情里已标记今日签到时直接返回 already，且不再请求领奖。
func TestCheckinAlreadyToday(t *testing.T) {
	f := &fakeCampaign{launchStatus: 200, detailBodies: []string{detailBody(true, 3, 50)}, claimStatus: 200}
	f.start(t)

	svc := newTestService(t)
	res, err := svc.Checkin(context.Background(), res0UID(svc))
	if err != nil {
		t.Fatalf("Checkin 失败: %v", err)
	}
	if res["status"] != "already" {
		t.Fatalf("已签到账号状态 = %v, 期望 already", res["status"])
	}
	if f.claimCalls != 0 {
		t.Fatalf("已签到时不应请求领奖, got %d", f.claimCalls)
	}
}

// TestUpdateCookieHotSwap 验证热更新 Cookie 保持 uid 不变并清掉停用/冷却状态。
func TestUpdateCookieHotSwap(t *testing.T) {
	svc := newTestService(t)
	uid := res0UID(svc)
	if err := svc.Disable(uid, "测试停用"); err != nil {
		t.Fatal(err)
	}
	if err := svc.UpdateCookie(uid, "Cookie: sessionid=sess-new; ttwid=tw-new\n"); err != nil {
		t.Fatalf("UpdateCookie 失败: %v", err)
	}
	a := svc.Get(uid)
	if a == nil || a.Disabled || a.Cookie != "sessionid=sess-new; ttwid=tw-new" {
		t.Fatalf("热更新结果异常: %+v", a)
	}
	if svc.List()[0]["uid"] != uid || len(svc.List()) != 1 {
		t.Fatal("热更新不应新增账号")
	}
	if err := svc.UpdateCookie(uid, "foo=bar"); err == nil {
		t.Fatal("缺少登录态字段的 Cookie 应被拒绝")
	}
	if svc.MaskedConfig()["enabled"] != true {
		t.Fatal("MaskedConfig 应显示 enabled=true")
	}
}
