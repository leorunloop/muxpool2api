package trae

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
	"testing"
	"time"
)

// traeSampleSSE 是一段最简 Trae 原生 SSE（output / token_usage / done）。
const traeSampleSSE = "event: metadata\n" +
	"data: {\"conversation_id\":\"c1\"}\n\n" +
	"event: output\n" +
	"data: {\"response\":\"你好\"}\n\n" +
	"event: output\n" +
	"data: {\"reasoning_content\":\"思考\",\"response\":\"，Trae\"}\n\n" +
	"event: token_usage\n" +
	"data: {\"prompt_tokens\":7,\"completion_tokens\":3,\"total_tokens\":10,\"cache_read_input_tokens\":1,\"reasoning_tokens\":2}\n\n" +
	"event: done\n" +
	"data: {\"finish_reason\":\"stop\"}\n\n"

func readAllStream(t *testing.T, s *Stream) []string {
	t.Helper()
	var out []string
	for {
		line, err := s.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("Next 出错: %v", err)
		}
		out = append(out, line)
	}
}

// TestBuildChatBodyContract 验证 OpenAI → Trae llm_raw_chat 请求体转换。
func TestBuildChatBodyContract(t *testing.T) {
	payload := map[string]any{
		"model":       "kimi-k3",
		"stream":      false,
		"temperature": 0.5,
		"max_tokens":  float64(100),
		"messages": []any{
			map[string]any{"role": "human", "content": "hi"},
			map[string]any{"role": "ai", "content": []any{
				map[string]any{"type": "input_text", "text": "yo"},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "u"}},
			}},
			"plain string",
		},
	}
	body, err := BuildChatBody(payload, "sess-1")
	if err != nil {
		t.Fatalf("BuildChatBody: %v", err)
	}
	if body["model_name"] != "kimi-k3" {
		t.Fatalf("model_name = %v", body["model_name"])
	}
	if body["stream"] != true {
		t.Fatalf("Trae 请求必须始终 stream=true，得到 %v", body["stream"])
	}
	if body["session_id"] != "sess-1" {
		t.Fatalf("session_id = %v", body["session_id"])
	}
	if body["temperature"] != 0.5 || body["max_tokens"] != float64(100) {
		t.Fatalf("透传选项丢失: %v", body)
	}
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) != 3 {
		t.Fatalf("messages = %#v", body["messages"])
	}
	first := messages[0].(map[string]any)
	if first["role"] != "user" {
		t.Fatalf("human 应映射为 user: %v", first["role"])
	}
	parts := first["content"].([]any)
	if len(parts) != 1 || parts[0].(map[string]any)["text"] != "hi" {
		t.Fatalf("content = %#v", first["content"])
	}
	second := messages[1].(map[string]any)
	if second["role"] != "assistant" {
		t.Fatalf("ai 应映射为 assistant: %v", second["role"])
	}
	sparts := second["content"].([]any)
	if len(sparts) != 2 {
		t.Fatalf("content parts = %#v", sparts)
	}
	if sparts[0].(map[string]any)["type"] != "text" || sparts[0].(map[string]any)["text"] != "yo" {
		t.Fatalf("input_text 应归一为 text: %#v", sparts[0])
	}
	if sparts[1].(map[string]any)["type"] != "image_url" {
		t.Fatalf("非文本块应原样透传: %#v", sparts[1])
	}
	third := messages[2].(map[string]any)
	if third["role"] != "user" {
		t.Fatalf("字符串消息 role = %v", third["role"])
	}

	// 缺少 model → 400
	if _, err := BuildChatBody(map[string]any{"messages": []any{"hi"}}, ""); err == nil {
		t.Fatal("缺少 model 应报错")
	} else if e := (*Error)(nil); !errors.As(err, &e) || e.Kind != KindBadRequest {
		t.Fatalf("错误类型不对: %v", err)
	}
	// messages 为空 → 400
	if _, err := BuildChatBody(map[string]any{"model": "m"}, ""); err == nil {
		t.Fatal("空 messages 应报错")
	}
}

// TestStreamNextChunks 验证 Trae SSE → OpenAI chunk 转换顺序。
func TestStreamNextChunks(t *testing.T) {
	s := NewStream(io.NopCloser(strings.NewReader(traeSampleSSE)), nil, nil, "kimi-k3", nil)
	if err := s.Preflight(); err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	lines := readAllStream(t, s)
	if len(lines) < 5 {
		t.Fatalf("chunk 数不足: %d", len(lines))
	}
	if lines[len(lines)-1] != "[DONE]" {
		t.Fatalf("最后一行应是 [DONE]: %q", lines[len(lines)-1])
	}
	first := lines[0]
	var chunk map[string]any
	if err := json.Unmarshal([]byte(first), &chunk); err != nil {
		t.Fatalf("chunk 不是 JSON: %v", err)
	}
	if chunk["object"] != "chat.completion.chunk" {
		t.Fatalf("object = %v", chunk["object"])
	}
	choices := chunk["choices"].([]any)
	delta := choices[0].(map[string]any)["delta"].(map[string]any)
	if delta["role"] != "assistant" || delta["content"] != "你好" {
		t.Fatalf("首个 delta = %v", delta)
	}
	second := map[string]any{}
	_ = json.Unmarshal([]byte(lines[1]), &second)
	delta2 := second["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
	if delta2["content"] != "，Trae" || delta2["reasoning_content"] != "思考" {
		t.Fatalf("第二个 delta = %v", delta2)
	}
	var usageChunk map[string]any
	for _, line := range lines {
		var obj map[string]any
		if json.Unmarshal([]byte(line), &obj) == nil && obj["usage"] != nil {
			usageChunk = obj
			break
		}
	}
	if usageChunk == nil {
		t.Fatal("缺少 usage chunk")
	}
	usage := usageChunk["usage"].(map[string]any)
	if usage["prompt_tokens"].(float64) != 7 || usage["completion_tokens"].(float64) != 3 || usage["total_tokens"].(float64) != 10 {
		t.Fatalf("usage = %v", usage)
	}
}

// TestAggregateNonStream 验证非流式聚合。
func TestAggregateNonStream(t *testing.T) {
	s := NewStream(io.NopCloser(strings.NewReader(traeSampleSSE)), nil, nil, "kimi-k3", nil)
	if err := s.Preflight(); err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	out, err := Aggregate(s, "kimi-k3")
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if out["object"] != "chat.completion" {
		t.Fatalf("object = %v", out["object"])
	}
	choices := out["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "你好，Trae" {
		t.Fatalf("content = %v", msg["content"])
	}
	if msg["reasoning_content"] != "思考" {
		t.Fatalf("reasoning_content = %v", msg["reasoning_content"])
	}
	usage := out["usage"].(map[string]any)
	if usage["total_tokens"].(float64) != 10 {
		t.Fatalf("usage = %v", usage)
	}
}

// TestStreamErrorEvent 验证 error 事件映射为 AuthError。
func TestStreamErrorEvent(t *testing.T) {
	sse := "event: error\ndata: {\"code\":\"1001\",\"message\":\"token expired\"}\n\n"
	s := NewStream(io.NopCloser(strings.NewReader(sse)), nil, nil, "m", nil)
	err := s.Preflight()
	var te *Error
	if !errors.As(err, &te) || te.Kind != KindAuth {
		t.Fatalf("应得到 AuthError，得到 %v", err)
	}
}

// TestNormalizeExpiresAt 验证 JWT exp 解析与毫秒归一。
func TestNormalizeExpiresAt(t *testing.T) {
	if got := normalizeExpiresAt(float64(1700000000000), ""); got != 1700000000 {
		t.Fatalf("毫秒时间戳归一 = %d", got)
	}
	if got := normalizeExpiresAt(nil, ""); got != 0 {
		t.Fatalf("空值 = %d", got)
	}
	// JWT: header.payload.signature，payload 为 {"exp": 1900000000}
	payload := "eyJleHAiOjE5MDAwMDAwMDB9"
	if got := normalizeExpiresAt(nil, "a."+payload+".c"); got != 1900000000 {
		t.Fatalf("JWT exp = %d", got)
	}
}

// TestMaskSecret 验证脱敏格式。
func TestMaskSecret(t *testing.T) {
	if got := maskSecret(""); got != "" {
		t.Fatalf("空 token mask = %q", got)
	}
	long := "abcdefghijklmnopqrstuvwxyz0123456789"
	got := maskSecret(long)
	if !strings.Contains(got, "…") || strings.HasPrefix(got, long) {
		t.Fatalf("mask = %q", got)
	}
}

// TestNormalizeConfigClamps 验证 settings 段默认值与边界。
func TestNormalizeConfigClamps(t *testing.T) {
	cfg := normalizeConfig(map[string]any{"enabled": true, "max_concurrent": float64(999), "timeout_seconds": float64(1)}, "/tmp/x")
	if !cfg.Enabled {
		t.Fatal("enabled 未生效")
	}
	if cfg.MaxConcurrent != 32 {
		t.Fatalf("max_concurrent 应夹到 32: %d", cfg.MaxConcurrent)
	}
	if cfg.TimeoutSeconds != 5 {
		t.Fatalf("timeout_seconds 应夹到 5: %v", cfg.TimeoutSeconds)
	}
	if cfg.StreamTimeoutSeconds != 600 || cfg.ModelsTTLSeconds != 300 || cfg.BalanceTTLSeconds != 60 {
		t.Fatalf("默认值不符: %+v", cfg)
	}
}

// TestPoolPersistenceRoundTrip 验证账号文件 + state.json 的双向兼容格式。
func TestPoolPersistenceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	pool, err := NewPool(dir)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	acct := &Account{
		UID: "u-1", Nickname: "测试号", AccessToken: "tok-1", RefreshToken: "rt-1",
		ExpiresAt: 1900000000, DeviceID: "d1", MachineID: "m1", Source: "manual", UpdatedAt: 123,
	}
	saved, err := pool.Upsert(acct)
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if !saved.Enabled || !saved.TasksEnabled {
		t.Fatalf("新账号应默认启用: %+v", saved)
	}
	if _, err := pool.SetNote("u-1", "hello"); err != nil {
		t.Fatalf("SetNote: %v", err)
	}
	if _, err := pool.SetProxySlot("u-1", "slot-1"); err != nil {
		t.Fatalf("SetProxySlot: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "trae-u-1.json")) //nolint:gosec // 测试用固定文件名
	if err != nil {
		t.Fatalf("账号文件未写入: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("账号文件不是 JSON: %v", err)
	}
	for _, key := range []string{"uid", "nickname", "access_token", "refresh_token", "expires_at", "device_id", "machine_id", "source", "updated_at"} {
		if _, ok := doc[key]; !ok {
			t.Fatalf("账号文件缺字段 %s: %s", key, raw)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json")); err != nil {
		t.Fatalf("state.json 未写入: %v", err)
	}

	reloaded, err := NewPool(dir)
	if err != nil {
		t.Fatalf("重新加载: %v", err)
	}
	got := reloaded.Get("u-1")
	if got == nil || got.Note != "hello" || got.ProxySlot != "slot-1" || !got.Enabled {
		t.Fatalf("状态未还原: %+v", got)
	}
	if total, ready := reloaded.Counts(); total != 1 || ready != 1 {
		t.Fatalf("Counts = %d/%d", total, ready)
	}
}

// TestParseEntitlementQuota 验证额度解析（limit/used/remain/packs）。
func TestParseEntitlementQuota(t *testing.T) {
	ent := map[string]any{
		"ent_usage": map[string]any{
			"usage_summary": map[string]any{"total_amount": float64(100), "consumed_amount": float64(30)},
			"user_entitlement_pack_list": []any{
				map[string]any{
					"display_desc": "月卡",
					"quota":        map[string]any{"credits_limit": float64(100)},
					"usage":        map[string]any{"credits_amount": float64(30)},
					"expire_time":  float64(time.Now().Add(24 * time.Hour).UnixMilli()),
				},
			},
		},
	}
	out := ParseEntitlementQuota(ent)
	if out == nil {
		t.Fatal("ParseEntitlementQuota 返回 nil")
	}
	if f, _ := out["remain"].(float64); f != 70 {
		t.Fatalf("remain = %v", out["remain"])
	}
	if f, _ := out["limit"].(float64); f != 100 {
		t.Fatalf("limit = %v", out["limit"])
	}
	if packs, _ := out["packs"].([]map[string]any); len(packs) != 1 {
		t.Fatalf("packs = %v", out["packs"])
	}
}

// TestOAuthStartPollCancel 验证 OAuth 会话状态机（无外部网络）。
func TestOAuthStartPollCancel(t *testing.T) {
	m := NewOAuthManager(nil)
	view, err := m.Start("http://127.0.0.1:9/authorize")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	state, _ := view["state"].(string)
	if len(state) != 32 {
		t.Fatalf("state = %q", state)
	}
	if view["status"] != "pending" {
		t.Fatalf("status = %v", view["status"])
	}
	authURL, _ := view["authorization_url"].(string)
	for _, part := range []string{"code_challenge=", "code_challenge_method=S256", "login_trace_id=" + state, "redirect=", "client_id="} {
		if !strings.Contains(authURL, part) {
			t.Fatalf("authorization_url 缺少 %q: %s", part, authURL)
		}
	}
	polled, err := m.Poll(state)
	if err != nil || polled["status"] != "pending" {
		t.Fatalf("Poll: %v %v", polled, err)
	}
	if _, err := m.Cancel(state); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	after, err := m.Poll(state)
	if err != nil || after["status"] != "cancelled" {
		t.Fatalf("取消后状态: %v %v", after, err)
	}
	if _, err := m.Poll("nope"); err == nil {
		t.Fatal("未知 state 应报错")
	}
}

// TestResolveModelInEntries 验证 Trae 模型名映射规则与 seed 占位项跳过。
func TestResolveModelInEntries(t *testing.T) {
	upstreamExact := []map[string]any{
		{"id": "DeepSeek-V4.1-Flash", "display_name": "DeepSeek-V4.1-Flash"},
		{"id": "Doubao-Seed-Code", "display_name": "Seed-Code"},
	}
	if got, ok := resolveModelInEntries("deepseek-v4.1-flash", upstreamExact, "upstream"); !ok || got != "DeepSeek-V4.1-Flash" {
		t.Fatalf("忽略大小写精确匹配失败: got=%q ok=%v", got, ok)
	}

	upstreamFallback := []map[string]any{
		{"id": "Doubao-Seed-Code", "display_name": "Seed-Code"},
		{"id": "DeepSeek-V4-Flash-Official", "display_name": "DeepSeek-V4-Flash"},
	}
	if got, ok := resolveModelInEntries("deepseek-v4.1-flash", upstreamFallback, "upstream"); !ok || got != "DeepSeek-V4-Flash-Official" {
		t.Fatalf("V4-Flash 同系列回退失败: got=%q ok=%v", got, ok)
	}

	if got, ok := resolveModelInEntries("deepseek-v4.1-flash", seedEntries(), "seed"); !ok || got != "DeepSeek-V4-Flash-Official" {
		t.Fatalf("seed 占位项应跳过并回退到 DeepSeek-V4-Flash-Official: got=%q ok=%v", got, ok)
	}

	if got, ok := resolveModelInEntries("unknown-custom-model", upstreamFallback, "upstream"); ok || got != "unknown-custom-model" {
		t.Fatalf("非别名未知模型不应错误改写: got=%q ok=%v", got, ok)
	}
}

// TestOpenChatResolvesDeepSeekV41FlashFromUpstreamCatalog 验证 OpenChat 自动把 deepseek-v4.1-flash 映射到上游真实模型。
func TestOpenChatResolvesDeepSeekV41FlashFromUpstreamCatalog(t *testing.T) {
	var gotChatModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case PATH_MODEL_LIST:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model_configs":[{"name":"Doubao-Seed-Code","display_name":"Seed-Code"},{"name":"DeepSeek-V4-Flash-Official","display_name":"DeepSeek-V4-Flash"}]}`))
		case PATH_CHAT:
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			gotChatModel = str(req["model_name"])
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(traeSampleSSE))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("MUXPOOL2API_TRAE_CORE_URL", srv.URL)

	m, err := NewManager(nil, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if _, err := m.Pool().Upsert(&Account{
		UID: "u-trae-1", Nickname: "测试号", AccessToken: "tok-valid",
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	body, err := BuildChatBody(map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, "")
	if err != nil {
		t.Fatalf("BuildChatBody: %v", err)
	}
	stream, acct, err := m.OpenChat(context.Background(), body, nil)
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()
	if acct == nil || acct.UID != "u-trae-1" {
		t.Fatalf("acct = %+v", acct)
	}
	if gotChatModel != "DeepSeek-V4-Flash-Official" {
		t.Fatalf("上游收到的 model_name = %q，期望 DeepSeek-V4-Flash-Official", gotChatModel)
	}
	lines := readAllStream(t, stream)
	if len(lines) == 0 || lines[len(lines)-1] != "[DONE]" {
		t.Fatalf("流输出异常: %v", lines)
	}
}

// TestOpenChatModelUnknownDoesNotCooldownAccount 验证 Trae 返回 4023 模型未知时不会冷却健康账号。
func TestOpenChatModelUnknownDoesNotCooldownAccount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case PATH_MODEL_LIST:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model_configs":[{"name":"DeepSeek-V4-Flash-Official","display_name":"DeepSeek-V4-Flash"}]}`))
		case PATH_CHAT:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: error\ndata: {\"code\":\"4023\",\"message\":\"We're sorry, the model is unknown.\"}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("MUXPOOL2API_TRAE_CORE_URL", srv.URL)

	m, err := NewManager(nil, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if _, err := m.Pool().Upsert(&Account{
		UID: "u-trae-2", Nickname: "测试号2", AccessToken: "tok-valid",
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	body, err := BuildChatBody(map[string]any{
		"model":    "nonexistent-model",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, "")
	if err != nil {
		t.Fatalf("BuildChatBody: %v", err)
	}
	_, _, err = m.OpenChat(context.Background(), body, nil)
	var te *Error
	if !errors.As(err, &te) || te.Kind != KindNotFound {
		t.Fatalf("期望 KindNotFound，得到 %v", err)
	}
	acct := m.Pool().Get("u-trae-2")
	if acct == nil {
		t.Fatal("账号丢失")
	}
	if acct.CooldownUntil != 0 || acct.LastError != "" {
		t.Fatalf("4023 模型未知不应冷却账号: CooldownUntil=%v LastError=%q", acct.CooldownUntil, acct.LastError)
	}
}

// TestTruncateUTF8AndTestAccountEmptyReply 验证 Trae 按 rune 截断中文不乱码，
// 且 Test 探活对空回复返回失败而非假成功。
func TestTruncateUTF8AndTestAccountEmptyReply(t *testing.T) {
	if got := truncate("中文错误信息截断", 4); got != "中文错误" {
		t.Fatalf("按 rune 截断失败: got=%q", got)
	}

	emptyMode := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case PATH_MODEL_LIST:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model_configs":[{"name":"DeepSeek-V4-Flash-Official","display_name":"DeepSeek-V4-Flash"}]}`))
		case PATH_CHAT:
			w.Header().Set("Content-Type", "text/event-stream")
			if emptyMode {
				_, _ = w.Write([]byte("event: done\ndata: {\"finish_reason\":\"stop\"}\n\n"))
				return
			}
			_, _ = w.Write([]byte("event: output\ndata: {\"response\":\"OK\"}\n\nevent: done\ndata: {\"finish_reason\":\"stop\"}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("MUXPOOL2API_TRAE_CORE_URL", srv.URL)
	t.Setenv("MUXPOOL2API_TRAE_PAY_URL", srv.URL)

	m, err := NewManager(nil, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if _, err := m.Pool().Upsert(&Account{
		UID: "u-trae-probe", Nickname: "探活号", AccessToken: "tok-probe-secret",
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	res, err := m.Test(context.Background(), "u-trae-probe", "")
	if err != nil || res["ok"] != true || res["reply"] != "OK" {
		t.Fatalf("成功探活结果不符: err=%v res=%#v", err, res)
	}

	emptyMode = true
	resEmpty, err := m.Test(context.Background(), "u-trae-probe", "")
	if err != nil || resEmpty["ok"] != false || !strings.Contains(str(resEmpty["error"]), "空回复") {
		t.Fatalf("空回复应判定为失败: err=%v res=%#v", err, resEmpty)
	}
}
