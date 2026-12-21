package quwork

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testAPIKey 拼出测试用假密钥，避免 G101 把字面量误报成真实凭证。
func testAPIKey(raw string) string { return "sk-" + raw }

// newQuworkTestService 构造一个启用 QuWork 出口、带一个账号的 Service。
func newQuworkTestService(t *testing.T, baseURL string) *Service {
	t.Helper()
	dir := t.TempDir()
	settings := map[string]any{
		"quwork": map[string]any{
			"enabled":                true,
			"max_concurrent":         2,
			"timeout_seconds":        10,
			"stream_timeout_seconds": 30,
			"models_ttl_seconds":     300,
			"balance_ttl_seconds":    60,
		},
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("序列化 settings 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), raw, 0o600); err != nil {
		t.Fatalf("写入 settings.json 失败: %v", err)
	}
	t.Setenv("MUXPOOL2API_QUWORK_LLM_BASE_URL", baseURL)
	svc := New(dir, nil)
	auth := AuthData{
		UID: "qw-1", Nickname: "QuWork One", APIKey: testAPIKey("qw-key-1"),
		Source: "manual", UpdatedAt: 1,
	}
	if _, _, err := svc.Upsert(auth, nil); err != nil {
		t.Fatalf("写入账号失败: %v", err)
	}
	return svc
}

// TestBuildChatBodyPassthrough 验证 build_chat_body 的透传、默认模型与强制流式。
func TestBuildChatBodyPassthrough(t *testing.T) {
	payload := map[string]any{
		"model":       "deepseek-flash",
		"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
		"temperature": 0.5,
		"max_tokens":  128,
		"unknown":     "drop me",
		"stream":      false,
	}
	body, err := BuildChatBody(payload)
	if err != nil {
		t.Fatalf("BuildChatBody 出错: %v", err)
	}
	if body["model"] != "deepseek-flash" {
		t.Fatalf("model = %v", body["model"])
	}
	if body["stream"] != true {
		t.Fatalf("stream 应被强制为 true，实际 %v", body["stream"])
	}
	opts, _ := body["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Fatalf("stream_options.include_usage 缺失: %v", body["stream_options"])
	}
	if _, ok := body["unknown"]; ok {
		t.Fatal("未知字段不应透传")
	}
	if _, ok := body["temperature"]; !ok {
		t.Fatal("temperature 应透传")
	}
	// 默认模型
	def, err := BuildChatBody(map[string]any{"messages": []any{}})
	if err != nil {
		t.Fatalf("默认模型构建失败: %v", err)
	}
	if def["model"] != SeedModels[0] {
		t.Fatalf("默认模型 = %v", def["model"])
	}
	// 非对象
	if _, err := BuildChatBody(nil); err == nil {
		t.Fatal("nil 请求体应报错")
	}
}

// TestBuildChatBodyThinking 验证可调模型的 thinking / reasoning_effort 规范化。
func TestBuildChatBodyThinking(t *testing.T) {
	body, err := BuildChatBody(map[string]any{
		"model":            "deepseek-chat",
		"messages":         []any{},
		"reasoning_effort": "xhigh",
	})
	if err != nil {
		t.Fatalf("BuildChatBody 出错: %v", err)
	}
	if body["reasoning_effort"] != "high" {
		t.Fatalf("xhigh 应折叠为 high，实际 %v", body["reasoning_effort"])
	}
	th, _ := body["thinking"].(map[string]any)
	if th["type"] != "enabled" {
		t.Fatalf("thinking 应为 enabled，实际 %v", body["thinking"])
	}

	off, err := BuildChatBody(map[string]any{
		"model":            "deepseek-chat",
		"messages":         []any{},
		"reasoning_effort": "off",
	})
	if err != nil {
		t.Fatalf("BuildChatBody 出错: %v", err)
	}
	th, _ = off["thinking"].(map[string]any)
	if th["type"] != "disabled" {
		t.Fatalf("off 应产生 thinking disabled，实际 %v", off["thinking"])
	}
	if _, ok := off["reasoning_effort"]; ok {
		t.Fatal("off 时不应带 reasoning_effort")
	}

	// 内置 deepseek-flash 不可调：相关字段被移除。
	seed, err := BuildChatBody(map[string]any{
		"model":            "deepseek-flash",
		"messages":         []any{},
		"reasoning_effort": "high",
	})
	if err != nil {
		t.Fatalf("BuildChatBody 出错: %v", err)
	}
	if _, ok := seed["reasoning_effort"]; ok {
		t.Fatal("不可调模型不应透传 reasoning_effort")
	}
	if _, ok := seed["thinking"]; ok {
		t.Fatal("不可调模型不应带 thinking")
	}
}

// TestFormatModelEntry 验证模型条目的契约字段。
func TestFormatModelEntry(t *testing.T) {
	entry := FormatModelEntry("deepseek-flash")
	if entry["id"] != "deepseek-flash" || entry["object"] != "model" || entry["owned_by"] != "quwork" {
		t.Fatalf("条目基础字段不符: %v", entry)
	}
	if entry["supports_tool_calls"] != true || entry["supports_reasoning"] != true {
		t.Fatalf("能力字段不符: %v", entry)
	}
	if entry["context_length"] != 1000000 {
		t.Fatalf("context_length = %v", entry["context_length"])
	}
	if entry["reasoning_can_disable"] != false {
		t.Fatalf("deepseek-flash 不应可关闭推理: %v", entry)
	}

	qwen := FormatModelEntry("qwen-max")
	if qwen["reasoning_can_disable"] != true {
		t.Fatalf("qwen 应可关闭推理: %v", qwen)
	}
	efforts, _ := qwen["reasoning_efforts"].([]string)
	if len(efforts) != 4 || efforts[0] != "low" {
		t.Fatalf("qwen reasoning_efforts = %v", qwen["reasoning_efforts"])
	}

	seed := FormatSeedModelEntries()
	if len(seed) == 0 || seed[0]["id"] != "deepseek-flash" {
		t.Fatalf("内置模型条目异常: %v", seed)
	}
}

// quworkSSEServer 构造返回 SSE 的假上游。
func quworkSSEServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sk-qw-key-1" {
			t.Errorf("上游 Authorization = %q", got)
		}
		if got := r.Header.Get("X-QurWork-Version"); got == "" {
			t.Errorf("缺少 X-QurWork-Version 头")
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["stream"] != true {
			t.Errorf("上游请求 stream 应为 true: %v", body["stream"])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"hi "},"finish_reason":null}]}`,
			`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"content":"there"},"finish_reason":null}]}`,
			`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`,
		}
		for _, c := range chunks {
			fmt.Fprintf(w, "data: %s\n\n", c)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"deepseek-flash"},{"id":"qwen-max"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestOpenChatAndAggregate 验证 OpenChat 预检 + AggregateStream 聚合。
func TestOpenChatAndAggregate(t *testing.T) {
	srv := quworkSSEServer(t)
	svc := newQuworkTestService(t, srv.URL+"/v1")

	reqBody := []byte(`{"model":"deepseek-flash","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`)
	res, err := svc.OpenChat(context.Background(), ChatRequest{Body: reqBody, SessionKey: "sess-1"})
	if err != nil {
		t.Fatalf("OpenChat 失败: %v", err)
	}
	if res.Account == nil || res.Account.UID != "qw-1" {
		t.Fatalf("选中的账号异常: %+v", res.Account)
	}
	agg, err := AggregateStream(context.Background(), res.Stream, "deepseek-flash")
	if err != nil {
		t.Fatalf("AggregateStream 失败: %v", err)
	}
	_ = res.Stream.Close()

	raw, _ := json.Marshal(agg)
	if !strings.Contains(string(raw), `"hi there"`) {
		t.Fatalf("聚合内容缺失: %s", raw)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("聚合结果不是合法 JSON: %v", err)
	}
	if len(parsed.Choices) != 1 || parsed.Choices[0].FinishReason != "stop" {
		t.Fatalf("聚合 choices 异常: %s", raw)
	}
	if parsed.Usage["total_tokens"] != float64(8) {
		t.Fatalf("聚合 usage 异常: %v", parsed.Usage)
	}
}

// TestOpenChatStreamFrames 验证 Stream.Next 的帧序列与合成结束帧。
func TestOpenChatStreamFrames(t *testing.T) {
	srv := quworkSSEServer(t)
	svc := newQuworkTestService(t, srv.URL+"/v1")
	res, err := svc.OpenChat(context.Background(), ChatRequest{Body: []byte(`{"model":"deepseek-flash","messages":[],"stream":true,"stream_options":{"include_usage":true}}`)})
	if err != nil {
		t.Fatalf("OpenChat 失败: %v", err)
	}
	defer func() { _ = res.Stream.Close() }()
	var frames []string
	for {
		data, err := res.Stream.Next()
		if err != nil {
			break
		}
		frames = append(frames, data)
		if data == "[DONE]" {
			break
		}
	}
	if len(frames) == 0 || frames[len(frames)-1] != "[DONE]" {
		t.Fatalf("流未以 [DONE] 结束: %v", frames)
	}
	joined := strings.Join(frames, "\n")
	if !strings.Contains(joined, "hi ") || !strings.Contains(joined, "there") {
		t.Fatalf("流内容缺失: %s", joined)
	}
}

// TestModelEntriesFallbackToSeed 验证远端模型目录不可用时回退到内置种子。
func TestModelEntriesFallbackToSeed(t *testing.T) {
	srv := quworkSSEServer(t)
	svc := newQuworkTestService(t, srv.URL+"/v1")
	entries := svc.ModelEntries(false)
	if len(entries) != 2 {
		t.Fatalf("应拉到 2 个远端模型，实际 %d: %v", len(entries), entries)
	}
	meta := svc.ModelsMeta()
	if meta["source"] != "quwork" {
		t.Fatalf("catalog 元信息异常: %v", meta)
	}
	// 强制刷新时远端返回 404 → 回退。
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer dead.Close()
	t.Setenv("MUXPOOL2API_QUWORK_LLM_BASE_URL", dead.URL+"/v1")
	svc.InvalidateModels()
	fallback := svc.ModelEntries(true)
	if len(fallback) != 1 || fallback[0]["id"] != "deepseek-flash" {
		t.Fatalf("远端失败应回退种子模型，实际 %v", fallback)
	}
}

// TestConfigRoundTrip 验证 settings.json 的 quwork 段读写与默认值。
func TestConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := LoadConfig(dir)
	if cfg.Enabled || cfg.MaxConcurrent != 2 || cfg.TimeoutSeconds != 30 {
		t.Fatalf("默认配置异常: %+v", cfg)
	}
	cfg.Enabled = true
	cfg.MaxConcurrent = 5
	cfg.StreamTimeoutSeconds = 900
	cfg.AccountsDir = dir
	if err := SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig 失败: %v", err)
	}
	got := LoadConfig(dir)
	if !got.Enabled || got.MaxConcurrent != 5 || got.StreamTimeoutSeconds != 900 {
		t.Fatalf("配置往返异常: %+v", got)
	}
}

// TestOpenChatResolvesDeepSeekV41FlashToDeepSeekFlash 验证客户端统一传 deepseek-v4.1-flash 时，
// QuWork 出口会自动映射为上游可调用的 deepseek-flash。
func TestOpenChatResolvesDeepSeekV41FlashToDeepSeekFlash(t *testing.T) {
	var gotModel string
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"deepseek-flash"},{"id":"qwen3.8-max"}]}`))
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotModel = str(req["model"])
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	svc := newQuworkTestService(t, srv.URL+"/v1")
	reqBody := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	res, err := svc.OpenChat(context.Background(), ChatRequest{Body: reqBody})
	if err != nil {
		t.Fatalf("OpenChat 失败: %v", err)
	}
	defer func() { _ = res.Stream.Close() }()
	if gotModel != "deepseek-flash" || res.Model != "deepseek-flash" {
		t.Fatalf("上游模型 = %q (res.Model=%q)，期望 deepseek-flash", gotModel, res.Model)
	}
}

// TestOpenChatNoAvailableChannelDoesNotCooldownAccount 验证上游返回 503 No available channel for model 时，
// 返回 400 且绝不把健康账号打进冷却。
func TestOpenChatNoAvailableChannelDoesNotCooldownAccount(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"deepseek-flash"}]}`))
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"No available channel for model foo-unknown under group  (distributor)"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	svc := newQuworkTestService(t, srv.URL+"/v1")
	_, err := svc.OpenChat(context.Background(), ChatRequest{
		Body: []byte(`{"model":"foo-unknown","messages":[{"role":"user","content":"hi"}],"stream":true}`),
	})
	if err == nil {
		t.Fatal("期望返回错误")
	}
	var qe *Error
	if !errors.As(err, &qe) || qe.Kind != KindBadRequest {
		t.Fatalf("期望 KindBadRequest，实际 %v", err)
	}
	acct := svc.Get("qw-1")
	if acct == nil || acct.Disabled || acct.CoolUntil > 0 || acct.ErrorCount != 0 {
		t.Fatalf("模型通道不可用不应惩罚账号: %+v", acct)
	}
}

// TestBuildAuthFromSessionReadsJWTUserID 验证登录态 JWT 里的 user_id 会被当作 uid，
// 与旧账号（数字 uid）对齐，而不是退化成 qw- 哈希。
func TestBuildAuthFromSessionReadsJWTUserID(t *testing.T) {
	payload := `{"user_id":10001,"username":"13800000001","exp":1800105265}`
	token := "h." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".s"
	auth := BuildAuthFromSession("bare-key", map[string]any{"accessToken": token}, "qrcode", "", "")
	if auth.UID != "10001" {
		t.Fatalf("uid 应取 JWT user_id，实际 %q", auth.UID)
	}
	if auth.APIKey != "sk-bare-key" {
		t.Fatalf("裸 key 应补 sk- 前缀，实际 %q", auth.APIKey)
	}
}

// TestUpsertDedupesSameUser 验证同一用户从不同入口（桌面抓取 / 扫码）入池时不会重复。
func TestUpsertDedupesSameUser(t *testing.T) {
	svc := newQuworkTestService(t, "http://127.0.0.1:0/v1")
	legacy := AuthData{
		UID: "10001", Nickname: "测试用户", Username: "13800000001", Phone: "13800000001",
		APIKey: testAPIKey("same-key"), Source: "dsh", UpdatedAt: 1,
	}
	if _, _, err := svc.Upsert(legacy, nil); err != nil {
		t.Fatalf("写入旧账号失败: %v", err)
	}
	// 扫码入口：uid 是哈希、key 是裸串、phone 为空，但身份相同。
	scan := AuthData{
		UID: "qw-abc123def456", Nickname: "13800000001", Username: "13800000001",
		APIKey: "same-key", Source: "qrcode", UpdatedAt: 2,
	}
	acct, created, err := svc.Upsert(scan, nil)
	if err != nil {
		t.Fatalf("扫码入池失败: %v", err)
	}
	if created {
		t.Fatal("同一用户不应新建账号")
	}
	if acct.UID != "10001" {
		t.Fatalf("应复用旧 uid，实际 %q", acct.UID)
	}
	if svc.Get("qw-abc123def456") != nil {
		t.Fatal("临时 uid 账号应被清理")
	}
	list := svc.List()
	if len(list) != 2 { // qw-1（脚手架）+ 10001
		t.Fatalf("账号数应为 2，实际 %d", len(list))
	}
}

// TestTestAccountProbeReadOnlyAndBalancedConcurrency 验证 QuWork 最小流式探活：
// Preflight 失败不双释放并发槽，错误信息脱敏且不修改账号冷却状态。
func TestTestAccountProbeReadOnlyAndBalancedConcurrency(t *testing.T) {
	mode := "ok"
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"deepseek-flash"}]}`))
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch mode {
		case "preflight-err":
			fmt.Fprintf(w, "data: {\"error\":{\"message\":\"rejected %s\"}}\n\n", testAPIKey("qw-key-1"))
		default:
			fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	svc := newQuworkTestService(t, srv.URL+"/v1")
	acct := svc.Get("qw-1")

	res := svc.TestAccount(context.Background(), "qw-1")
	if res["ok"] != true || res["reply"] != "OK" {
		t.Fatalf("成功探活结果不符: %#v", res)
	}
	if acct.ActiveConcurrent != 0 {
		t.Fatalf("成功探活后 ActiveConcurrent 应归 0，实际 %d", acct.ActiveConcurrent)
	}

	// 模拟已有 1 个在线并发，Preflight 失败时不应双释放，且错误应脱敏且不冷却账号。
	mode = "preflight-err"
	acct.ActiveConcurrent = 1
	resFail := svc.TestAccount(context.Background(), "qw-1")
	if resFail["ok"] != false {
		t.Fatalf("期望失败结果: %#v", resFail)
	}
	if strings.Contains(str(resFail["error"]), testAPIKey("qw-key-1")) {
		t.Fatalf("错误信息泄漏了 API Key: %q", str(resFail["error"]))
	}
	if acct.ActiveConcurrent != 1 {
		t.Fatalf("Preflight 失败存在并发双释放：期望 ActiveConcurrent=1，实际 %d", acct.ActiveConcurrent)
	}
	if acct.Disabled || acct.CoolUntil > 0 || acct.ErrorCount != 0 {
		t.Fatalf("探活失败不应修改账号状态: disabled=%v cool=%v errCount=%d", acct.Disabled, acct.CoolUntil, acct.ErrorCount)
	}
}
