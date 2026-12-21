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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// traeUpstreamSSE 是一段 Trae 原生 SSE（output / token_usage / done）。
const traeUpstreamSSE = "event: metadata\n" +
	"data: {\"conversation_id\":\"c1\"}\n\n" +
	"event: output\n" +
	"data: {\"response\":\"你好\"}\n\n" +
	"event: output\n" +
	"data: {\"response\":\"，Trae\"}\n\n" +
	"event: token_usage\n" +
	"data: {\"prompt_tokens\":7,\"completion_tokens\":3,\"total_tokens\":10}\n\n" +
	"event: done\n" +
	"data: {\"finish_reason\":\"stop\"}\n\n"

type traeSpy struct {
	mu         sync.Mutex
	chatBodies []map[string]any
	chatTokens []string
	chatCalls  int32
}

func (s *traeSpy) record(body map[string]any, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chatBodies = append(s.chatBodies, body)
	s.chatTokens = append(s.chatTokens, token)
	atomic.AddInt32(&s.chatCalls, 1)
}

// newTraeUpstream 起一个假 Trae 上游：llm_raw_chat 回原生 SSE，model_list 回目录。
func newTraeUpstream(t *testing.T) (*httptest.Server, *traeSpy) {
	t.Helper()
	spy := &traeSpy{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ide/v1/llm_raw_chat":
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			spy.record(body, r.Header.Get("x-ide-token"))
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, traeUpstreamSSE)
		case "/api/ide/v1/model_list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model_configs":[{"name":"kimi-k3","display_name":"Kimi K3","context_length":256000,"max_output_tokens":32000,"supports_vision":true}]}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"not found"}`)
		}
	}))
	t.Cleanup(server.Close)
	return server, spy
}

func writeTraeAccount(t *testing.T, folder, uid, token string) {
	t.Helper()
	doc := map[string]any{
		"uid": uid, "nickname": "Trae 测试 " + uid,
		"access_token": token, "refresh_token": "",
		"device_id": "dev-" + uid, "machine_id": "mac-" + uid,
		"source": "manual", "updated_at": 1,
	}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(filepath.Join(folder, "trae-"+uid+".json"), raw, 0o600); err != nil {
		t.Fatalf("写 Trae 账号失败: %v", err)
	}
}

// newTraeTestPlane 构造一个已启用 trae、带假上游的 DataPlane（一个账号 tu1）。
func newTraeTestPlane(t *testing.T, upstreamURL string) *DataPlane {
	t.Helper()
	dir := t.TempDir()
	settings := core.OpenSettings(dir)
	if err := settings.Merge(map[string]any{"trae": map[string]any{
		"enabled": true, "max_concurrent": 4,
		"timeout_seconds": 5.0, "stream_timeout_seconds": 30.0,
	}}); err != nil {
		t.Fatalf("写 trae 设置失败: %v", err)
	}
	folder := filepath.Join(dir, "trae")
	if err := os.MkdirAll(folder, 0o750); err != nil {
		t.Fatalf("mkdir trae: %v", err)
	}
	writeTraeAccount(t, folder, "tu1", "tok-1")

	cfg := &config.Config{AccountsDir: dir, UsageDir: t.TempDir()}
	pool := core.NewPool(dir)
	if err := pool.Load(); err != nil {
		t.Fatalf("加载账号池失败: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dp := NewDataPlane(cfg, pool, core.NewGovernor(), settings, core.NewSessions(time.Hour), netx.NewRegistry(), logger)
	t.Setenv("MUXPOOL2API_TRAE_CORE_URL", upstreamURL)
	t.Cleanup(dp.Close)
	return dp
}

func traeChatRequest(model string, stream bool) string {
	return fmt.Sprintf(`{"model":%q,"stream":%v,"messages":[{"role":"user","content":"hi"}]}`, model, stream)
}

// TestTraeChatNonStream 验证非流式 chat 转换、聚合与 usage 记账（realm=trae / trae:unpriced）。
func TestTraeChatNonStream(t *testing.T) {
	upstream, spy := newTraeUpstream(t)
	dp := newTraeTestPlane(t, upstream.URL)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(traeChatRequest("kimi-k3", false)))
	rec := httptest.NewRecorder()
	if !dp.traeDataPlane(rec, req, nil) {
		t.Fatal("traeDataPlane 未接管 /v1/chat/completions")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if out["object"] != "chat.completion" {
		t.Fatalf("object = %v", out["object"])
	}
	choices, _ := out["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("choices = %v", out["choices"])
	}
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "你好，Trae" {
		t.Fatalf("content = %v", msg["content"])
	}
	usage, _ := out["usage"].(map[string]any)
	if usage["prompt_tokens"].(float64) != 7 || usage["completion_tokens"].(float64) != 3 || usage["total_tokens"].(float64) != 10 {
		t.Fatalf("usage = %v", out["usage"])
	}

	spy.mu.Lock()
	if len(spy.chatBodies) != 1 {
		spy.mu.Unlock()
		t.Fatalf("上游调用次数 = %d", len(spy.chatBodies))
	}
	sent := spy.chatBodies[0]
	token := spy.chatTokens[0]
	spy.mu.Unlock()
	if sent["model_name"] != "kimi-k3" || sent["stream"] != true {
		t.Fatalf("上游请求体 = %v", sent)
	}
	if token != "tok-1" {
		t.Fatalf("x-ide-token = %q", token)
	}
	msgs, _ := sent["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["role"] != "user" {
		t.Fatalf("上游 messages = %v", sent["messages"])
	}

	rows := accountingRows(t, dp)
	if len(rows) != 1 {
		t.Fatalf("应有 1 行 usage 记账，实际 %d", len(rows))
	}
	row := rows[0]
	if row["realm"] != "trae" {
		t.Fatalf("realm = %v", row["realm"])
	}
	if row["cost_policy"] != "trae:unpriced" {
		t.Fatalf("cost_policy = %v", row["cost_policy"])
	}
	if row["account"] != "tu1" || row["outcome"] != "completed" || row["model"] != "kimi-k3" || row["stream"] != false {
		t.Fatalf("记账行 = %v", row)
	}
	if row["prompt_tokens"].(float64) != 7 || row["completion_tokens"].(float64) != 3 {
		t.Fatalf("记账 token = %v / %v", row["prompt_tokens"], row["completion_tokens"])
	}
}

// TestTraeChatStream 验证 SSE 逐帧转发与完成记账。
func TestTraeChatStream(t *testing.T) {
	upstream, _ := newTraeUpstream(t)
	dp := newTraeTestPlane(t, upstream.URL)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(traeChatRequest("kimi-k3", true)))
	rec := httptest.NewRecorder()
	if !dp.traeDataPlane(rec, req, nil) {
		t.Fatal("traeDataPlane 未接管流式 chat")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "你好") || !strings.Contains(body, "，Trae") {
		t.Fatalf("SSE 未包含增量内容: %s", body)
	}
	if !strings.Contains(body, `"chat.completion.chunk"`) {
		t.Fatalf("SSE 不是 OpenAI chunk 形态: %s", body)
	}
	if !strings.HasSuffix(strings.TrimSpace(body), "[DONE]") {
		t.Fatalf("SSE 未以 [DONE] 结束: %q", body)
	}
	rows := accountingRows(t, dp)
	if len(rows) != 1 {
		t.Fatalf("记账行数 = %d", len(rows))
	}
	row := rows[0]
	if row["outcome"] != "completed" || row["stream"] != true || row["realm"] != "trae" {
		t.Fatalf("记账行 = %v", row)
	}
	if row["cost_policy"] != "trae:unpriced" {
		t.Fatalf("cost_policy = %v", row["cost_policy"])
	}
	if row["completion_tokens"].(float64) != 3 {
		t.Fatalf("completion_tokens = %v", row["completion_tokens"])
	}
}

// flushSpy 记录 Flush 次数，用来验证首帧在上游结束前就送达客户端（零缓冲）。
type flushSpy struct {
	*httptest.ResponseRecorder
	mu      sync.Mutex
	flushes int
	first   chan struct{}
}

func (f *flushSpy) Flush() {
	f.mu.Lock()
	f.flushes++
	// 第一次 Flush 可能只是响应头（写头后立即刷出），只看已写入正文的 Flush。
	if f.flushes > 0 && f.Body.Len() > 0 {
		select {
		case <-f.first:
		default:
			close(f.first)
		}
	}
	f.mu.Unlock()
	f.ResponseRecorder.Flush()
}

// TestTraeStreamZeroBuffer 验证上游首帧到达后立即 Flush，而不是攒到流结束。
func TestTraeStreamZeroBuffer(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ide/v1/llm_raw_chat" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "event: output\ndata: {\"response\":\"首帧\"}\n\n")
		flusher.Flush()
		<-release
		_, _ = io.WriteString(w, "event: token_usage\ndata: {\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}\n\n")
		_, _ = io.WriteString(w, "event: done\ndata: {\"finish_reason\":\"stop\"}\n\n")
		flusher.Flush()
	}))
	t.Cleanup(func() {
		once.Do(func() { close(release) })
		upstream.Close()
	})
	dp := newTraeTestPlane(t, upstream.URL)

	spy := &flushSpy{ResponseRecorder: httptest.NewRecorder(), first: make(chan struct{})}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(traeChatRequest("kimi-k3", true)))
	done := make(chan struct{})
	go func() {
		defer close(done)
		dp.traeDataPlane(spy, req, nil)
	}()

	select {
	case <-spy.first:
	case <-time.After(3 * time.Second):
		once.Do(func() { close(release) })
		t.Fatal("上游首帧后客户端没有收到 Flush（存在缓冲）")
	}
	spy.mu.Lock()
	got := spy.Body.String()
	spy.mu.Unlock()
	if !strings.Contains(got, "首帧") {
		t.Fatalf("首次 Flush 前没有写入首帧内容: %q", got)
	}
	once.Do(func() { close(release) })
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("流式处理未在释放上游后结束")
	}
	if !strings.HasSuffix(strings.TrimSpace(spy.Body.String()), "[DONE]") {
		t.Fatalf("流未以 [DONE] 结束: %q", spy.Body.String())
	}
}

// TestTraeModels 验证 /v1/models 的 Trae 目录输出。
func TestTraeModels(t *testing.T) {
	upstream, _ := newTraeUpstream(t)
	dp := newTraeTestPlane(t, upstream.URL)

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec := httptest.NewRecorder()
	if !dp.traeDataPlane(rec, req, nil) {
		t.Fatal("traeDataPlane 未接管 /v1/models")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if out["object"] != "list" || out["realm"] != "trae" {
		t.Fatalf("响应 = %v", out)
	}
	data, _ := out["data"].([]any)
	if len(data) == 0 {
		t.Fatalf("模型目录为空: %s", rec.Body.String())
	}
	found := false
	for _, raw := range data {
		entry, _ := raw.(map[string]any)
		if entry["id"] == "kimi-k3" {
			found = true
			if entry["object"] != "model" {
				t.Fatalf("模型条目 = %v", entry)
			}
		}
	}
	if !found {
		t.Fatalf("目录中缺少 kimi-k3: %s", rec.Body.String())
	}
	catalog, _ := out["catalog"].(map[string]any)
	if catalog["source"] != "upstream" {
		t.Fatalf("catalog = %v", catalog)
	}
}

// TestTraeResponsesAndMessages 验证 /v1/responses 与 /v1/messages 的协议转换。
func TestTraeResponsesAndMessages(t *testing.T) {
	upstream, _ := newTraeUpstream(t)
	dp := newTraeTestPlane(t, upstream.URL)

	t.Run("responses non-stream", func(t *testing.T) {
		body := `{"model":"kimi-k3","input":"hi","stream":false}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		rec := httptest.NewRecorder()
		if !dp.traeDataPlane(rec, req, nil) {
			t.Fatal("未接管 /v1/responses")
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
		if !strings.Contains(rec.Body.String(), "你好，Trae") {
			t.Fatalf("responses 响应缺少文本: %s", rec.Body.String())
		}
	})

	t.Run("responses stream", func(t *testing.T) {
		body := `{"model":"kimi-k3","input":"hi","stream":true}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		rec := httptest.NewRecorder()
		if !dp.traeDataPlane(rec, req, nil) {
			t.Fatal("未接管流式 /v1/responses")
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
		}
		text := rec.Body.String()
		if !strings.Contains(text, "response.output_text.delta") || !strings.Contains(text, "response.completed") {
			t.Fatalf("responses SSE 事件不完整: %s", text)
		}
	})

	t.Run("messages non-stream", func(t *testing.T) {
		body := `{"model":"kimi-k3","max_tokens":100,"messages":[{"role":"user","content":"hi"}],"stream":false}`
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		rec := httptest.NewRecorder()
		if !dp.traeDataPlane(rec, req, nil) {
			t.Fatal("未接管 /v1/messages")
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("响应不是 JSON: %v", err)
		}
		if out["type"] != "message" {
			t.Fatalf("type = %v", out["type"])
		}
		if !strings.Contains(rec.Body.String(), "你好，Trae") {
			t.Fatalf("messages 响应缺少文本: %s", rec.Body.String())
		}
	})

	t.Run("messages count_tokens", func(t *testing.T) {
		body := `{"model":"kimi-k3","messages":[{"role":"user","content":"hi"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(body))
		rec := httptest.NewRecorder()
		if !dp.traeDataPlane(rec, req, nil) {
			t.Fatal("未接管 /v1/messages/count_tokens")
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "input_tokens") {
			t.Fatalf("count_tokens 响应 = %d %s", rec.Code, rec.Body.String())
		}
	})
}

// TestTraeAdminRoutes 覆盖 overview / accounts 及常见账号操作。
func TestTraeAdminRoutes(t *testing.T) {
	upstream, _ := newTraeUpstream(t)
	dp := newTraeTestPlane(t, upstream.URL)

	call := func(method, path, body string) *httptest.ResponseRecorder {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rd)
		rec := httptest.NewRecorder()
		if !dp.traeAdminRoute(rec, req) {
			t.Fatalf("traeAdminRoute 未接管 %s %s", method, path)
		}
		return rec
	}

	rec := call(http.MethodGet, "/trae/overview", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("overview 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var overview map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatalf("overview 不是 JSON: %v", err)
	}
	if overview["provider"] != "trae" || overview["realm"] != "trae" {
		t.Fatalf("overview 标识 = %v / %v", overview["provider"], overview["realm"])
	}
	if _, ok := overview["online"].(bool); !ok {
		t.Fatalf("overview 缺少 online: %v", overview)
	}
	if _, ok := overview["health"].(map[string]any); !ok {
		t.Fatalf("overview 缺少 health: %v", overview)
	}
	if overview["base_url"] == "" {
		t.Fatalf("overview 缺少 base_url")
	}
	accounts, _ := overview["accounts"].([]any)
	if len(accounts) != 1 {
		t.Fatalf("overview accounts = %v", overview["accounts"])
	}
	acct := accounts[0].(map[string]any)
	if acct["uid"] != "tu1" || acct["status"] != "ready" {
		t.Fatalf("账号视图 = %v", acct)
	}
	if acct["token_mask"] == "tok-1" || acct["token_mask"] == "" {
		t.Fatalf("token_mask 应脱敏: %v", acct["token_mask"])
	}

	rec = call(http.MethodGet, "/trae/accounts", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("accounts 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var list map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("accounts 不是 JSON: %v", err)
	}
	if list["provider"] != "trae" {
		t.Fatalf("accounts.provider = %v", list["provider"])
	}
	if _, ok := list["models"].([]any); !ok {
		t.Fatalf("accounts.models 缺失: %v", list["models"])
	}
	if _, ok := list["stats"].(map[string]any); !ok {
		t.Fatalf("accounts.stats 缺失")
	}

	rec = call(http.MethodPost, "/trae/accounts/note", `{"uid":"tu1","note":"hello"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("note 响应 = %d %s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodPost, "/trae/accounts/disable", `{"uid":"tu1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable 响应 = %d %s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodPost, "/trae/accounts/enable", `{"uid":"tu1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable 响应 = %d %s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodPost, "/trae/accounts/clear-cooldown", `{"uid":"tu1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear-cooldown 响应 = %d %s", rec.Code, rec.Body.String())
	}

	rec = call(http.MethodPost, "/trae/accounts/note", `{"note":"x"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "missing uid") {
		t.Fatalf("缺 uid 响应 = %d %s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodPost, "/trae/accounts/nope", `{"uid":"tu1"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知路由响应 = %d %s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodPost, "/trae/accounts/note", `not-json`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "expected a JSON object") {
		t.Fatalf("非 JSON 响应 = %d %s", rec.Code, rec.Body.String())
	}
}

// TestTraeGateDisabled 验证未启用时 admin=503、chat=400。
func TestTraeGateDisabled(t *testing.T) {
	upstream, _ := newTraeUpstream(t)
	dp := newTraeTestPlane(t, upstream.URL)
	if err := core.OpenSettings(dp.cfg.AccountsDir).Merge(map[string]any{"trae": map[string]any{"enabled": false}}); err != nil {
		t.Fatalf("关闭 trae: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/trae/overview", nil)
	rec := httptest.NewRecorder()
	if !dp.traeAdminRoute(rec, req) || rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("禁用时 overview = %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(traeChatRequest("kimi-k3", false)))
	rec = httptest.NewRecorder()
	if !dp.traeDataPlane(rec, req, nil) || rec.Code != http.StatusBadRequest {
		t.Fatalf("禁用时 chat = %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec = httptest.NewRecorder()
	if !dp.traeDataPlane(rec, req, nil) || rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("禁用时 models = %d %s", rec.Code, rec.Body.String())
	}
}

// TestTraePinned 验证 pinned 账号只能使用对应 uid 的 Trae 账号。
func TestTraePinned(t *testing.T) {
	upstream, spy := newTraeUpstream(t)
	dp := newTraeTestPlane(t, upstream.URL)
	folder := filepath.Join(dp.cfg.AccountsDir, "trae")
	writeTraeAccount(t, folder, "tu2", "tok-2")
	m, err := dp.traeManager()
	if err != nil {
		t.Fatalf("traeManager: %v", err)
	}
	if err := m.Pool().Load(); err != nil {
		t.Fatalf("reload pool: %v", err)
	}

	pinned := &core.Account{UID: "tu2"}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(traeChatRequest("kimi-k3", false)))
	rec := httptest.NewRecorder()
	if !dp.traeDataPlane(rec, req, pinned) || rec.Code != http.StatusOK {
		t.Fatalf("pinned chat = %d %s", rec.Code, rec.Body.String())
	}
	spy.mu.Lock()
	last := spy.chatTokens[len(spy.chatTokens)-1]
	spy.mu.Unlock()
	if last != "tok-2" {
		t.Fatalf("pinned 应使用 tu2 的 token，实际 %q", last)
	}

	missing := &core.Account{UID: "not-exist"}
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(traeChatRequest("kimi-k3", false)))
	rec = httptest.NewRecorder()
	if !dp.traeDataPlane(rec, req, missing) || rec.Code != http.StatusNotFound {
		t.Fatalf("缺失 pinned 账号 = %d %s", rec.Code, rec.Body.String())
	}
}

// TestTraeRealmStats 验证给 /health 汇聚的账号统计。
func TestTraeRealmStats(t *testing.T) {
	upstream, _ := newTraeUpstream(t)
	dp := newTraeTestPlane(t, upstream.URL)
	accounts, ready := dp.traeRealmStats()
	if accounts != 1 || ready != 1 {
		t.Fatalf("traeRealmStats = %d/%d", accounts, ready)
	}
}

// TestTraePinnedAccountResolution 验证 /u/<ref>/ 的 Trae 账号引用解析。
func TestTraePinnedAccountResolution(t *testing.T) {
	upstream, _ := newTraeUpstream(t)
	dp := newTraeTestPlane(t, upstream.URL)
	acc, status, err := dp.traePinnedAccount("tu1")
	if err != nil || status != 0 || acc == nil || acc.UID != "tu1" || acc.Realm != realmTrae {
		t.Fatalf("按 uid 解析失败: %v %d %v", acc, status, err)
	}
	if _, status, _ := dp.traePinnedAccount("不存在"); status != http.StatusNotFound {
		t.Fatalf("未知引用 status = %d", status)
	}
}
