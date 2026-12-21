package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"muxpool2api/backend/internal/core"
)

// newQuworkTestPlane 在 newTestPlane 基础上写入 quwork 配置与一个 quwork 账号。
func newQuworkTestPlane(t *testing.T, upstream string) *DataPlane {
	t.Helper()
	dp := newTestPlane(t, upstream)
	dir := dp.cfg.AccountsDir
	settings := `{"quwork":{"enabled":true,"max_concurrent":2,"timeout_seconds":10,"stream_timeout_seconds":30,"models_ttl_seconds":300,"balance_ttl_seconds":60}}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatalf("写入 settings.json 失败: %v", err)
	}
	qdir := filepath.Join(dir, "quwork")
	if err := os.MkdirAll(qdir, 0o700); err != nil {
		t.Fatalf("创建 quwork 目录失败: %v", err)
	}
	acct := `{"uid":"qw-1","nickname":"QuWork One","api_key":"qw-key-1","access_token":"","expires_at":0,"source":"manual","updated_at":1}`
	if err := os.WriteFile(filepath.Join(qdir, "quwork-qw-1.json"), []byte(acct), 0o600); err != nil {
		t.Fatalf("写入 quwork 账号失败: %v", err)
	}
	dp.quworkService().Reload()
	t.Setenv("MUXPOOL2API_QUWORK_LLM_BASE_URL", upstream)
	return dp
}

// newQuworkUpstream 构造返回 SSE 与模型目录的假 QuWork 上游。
func newQuworkUpstream(t *testing.T, gotBody *atomic.Value, gotAuth *atomic.Value) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if gotAuth != nil {
			gotAuth.Store(r.Header.Get("Authorization"))
		}
		if gotBody != nil {
			raw, _ := io.ReadAll(r.Body)
			gotBody.Store(string(raw))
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

// TestQuworkDataPlaneModels 验证 realm=quwork 的 /v1/models 以及 realm 门禁。
func TestQuworkDataPlaneModels(t *testing.T) {
	up := newQuworkUpstream(t, nil, nil)
	dp := newQuworkTestPlane(t, up.URL+"/v1")

	req := httptest.NewRequest(http.MethodGet, "/v1/models?realm=quwork", nil)
	rec := httptest.NewRecorder()
	if !dp.quworkDataPlane(rec, req, nil) {
		t.Fatal("quworkDataPlane 未接管 /v1/models")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if payload["realm"] != "quwork" {
		t.Fatalf("realm = %v", payload["realm"])
	}
	data, _ := payload["data"].([]any)
	if len(data) == 0 {
		t.Fatalf("模型列表为空: %s", rec.Body.String())
	}
	found := false
	for _, item := range data {
		if m, ok := item.(map[string]any); ok && m["id"] == "deepseek-flash" {
			found = true
		}
	}
	if !found {
		t.Fatalf("模型列表缺少 deepseek-flash: %s", rec.Body.String())
	}

	// 没有 realm=quwork 时不应接管。
	req2 := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec2 := httptest.NewRecorder()
	if dp.quworkDataPlane(rec2, req2, nil) {
		t.Fatal("非 quwork realm 不应被 quworkDataPlane 接管")
	}
}

// TestQuworkChatNonStreamUsage 验证非流式 chat 聚合与 usage 记账。
func TestQuworkChatNonStreamUsage(t *testing.T) {
	var gotBody atomic.Value
	var gotAuth atomic.Value
	up := newQuworkUpstream(t, &gotBody, &gotAuth)
	dp := newQuworkTestPlane(t, up.URL+"/v1")

	payload := `{"model":"deepseek-flash","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?realm=quwork", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	if !dp.quworkDataPlane(rec, req, nil) {
		t.Fatal("quworkDataPlane 未接管 chat")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if len(out.Choices) != 1 || out.Choices[0].Message.Content != "hi there" {
		t.Fatalf("聚合内容异常: %s", rec.Body.String())
	}
	if out.Usage["total_tokens"] != float64(8) {
		t.Fatalf("usage 异常: %v", out.Usage)
	}
	if got := gotAuth.Load(); got != "Bearer qw-key-1" {
		t.Fatalf("上游 Authorization = %v", got)
	}
	if body, _ := gotBody.Load().(string); !strings.Contains(body, `"stream":true`) {
		t.Fatalf("上游请求应强制 stream=true: %s", body)
	}

	row := waitUsageRow(t, dp, "chat")
	if row["realm"] != "quwork" {
		t.Fatalf("usage realm = %v", row["realm"])
	}
	if row["cost_policy"] != "quwork:unpriced" {
		t.Fatalf("cost_policy = %v", row["cost_policy"])
	}
	if row["account"] != "qw-1" {
		t.Fatalf("account = %v", row["account"])
	}
	if row["model"] != "deepseek-flash" {
		t.Fatalf("model = %v", row["model"])
	}
	if row["outcome"] != "completed" {
		t.Fatalf("outcome = %v", row["outcome"])
	}
}

// TestQuworkChatStreamSSE 验证 SSE 流式转发（假上游）。
func TestQuworkChatStreamSSE(t *testing.T) {
	up := newQuworkUpstream(t, nil, nil)
	dp := newQuworkTestPlane(t, up.URL+"/v1")

	payload := `{"model":"deepseek-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?realm=quwork", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	if !dp.quworkDataPlane(rec, req, nil) {
		t.Fatal("quworkDataPlane 未接管 chat")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{"hi ", "there", "[DONE]"} {
		if !strings.Contains(body, want) {
			t.Fatalf("SSE 响应缺少 %q: %s", want, body)
		}
	}
	if !strings.Contains(body, "data: ") {
		t.Fatalf("SSE 帧格式异常: %s", body)
	}

	row := waitUsageRow(t, dp, "chat")
	if row["realm"] != "quwork" || row["cost_policy"] != "quwork:unpriced" {
		t.Fatalf("流式 usage 记账异常: %v", row)
	}
	if row["stream"] != true {
		t.Fatalf("stream 应为 true: %v", row["stream"])
	}
	if row["completion_tokens"] != float64(3) || row["prompt_tokens"] != float64(5) {
		t.Fatalf("流式 token 记账异常: %v", row)
	}
}

// TestQuworkResponsesNonStream 验证 realm=quwork 的 Responses 协议转换。
func TestQuworkResponsesNonStream(t *testing.T) {
	up := newQuworkUpstream(t, nil, nil)
	dp := newQuworkTestPlane(t, up.URL+"/v1")

	payload := `{"model":"deepseek-flash","input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses?realm=quwork", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	if !dp.quworkDataPlane(rec, req, nil) {
		t.Fatal("quworkDataPlane 未接管 responses")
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

// TestQuworkAdminOverviewAndAccounts 验证 overview / accounts 管理路由。
func TestQuworkAdminOverviewAndAccounts(t *testing.T) {
	up := newQuworkUpstream(t, nil, nil)
	dp := newQuworkTestPlane(t, up.URL+"/v1")

	req := httptest.NewRequest(http.MethodGet, "/quwork/overview", nil)
	rec := httptest.NewRecorder()
	if !dp.quworkAdminRoute(rec, req) {
		t.Fatal("quworkAdminRoute 未接管 /quwork/overview")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("overview 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var overview map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatalf("overview 不是 JSON: %v", err)
	}
	if overview["service"] != "quwork" {
		t.Fatalf("service = %v", overview["service"])
	}
	if overview["online"] != true {
		t.Fatalf("online = %v", overview["online"])
	}
	accounts, _ := overview["accounts"].([]any)
	if len(accounts) != 1 {
		t.Fatalf("overview accounts = %v", overview["accounts"])
	}

	req2 := httptest.NewRequest(http.MethodGet, "/quwork/accounts", nil)
	rec2 := httptest.NewRecorder()
	if !dp.quworkAdminRoute(rec2, req2) {
		t.Fatal("quworkAdminRoute 未接管 /quwork/accounts")
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("accounts 状态码 = %d, body=%s", rec2.Code, rec2.Body.String())
	}
	var list map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &list); err != nil {
		t.Fatalf("accounts 不是 JSON: %v", err)
	}
	if list["provider"] != "quwork" {
		t.Fatalf("provider = %v", list["provider"])
	}
	items, _ := list["accounts"].([]any)
	if len(items) != 1 {
		t.Fatalf("accounts = %v", list["accounts"])
	}
	first, _ := items[0].(map[string]any)
	if first["uid"] != "qw-1" || first["api_key_masked"] == "" {
		t.Fatalf("账号公开字段异常: %v", first)
	}
}

// TestQuworkAdminAccountMutations 验证账号备注/启停与错误分支。
func TestQuworkAdminAccountMutations(t *testing.T) {
	up := newQuworkUpstream(t, nil, nil)
	dp := newQuworkTestPlane(t, up.URL+"/v1")

	post := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		if !dp.quworkAdminRoute(rec, req) {
			t.Fatalf("quworkAdminRoute 未接管 %s", path)
		}
		return rec
	}

	if rec := post("/quwork/accounts/note", `{"uid":"qw-1","note":"hello note"}`); rec.Code != http.StatusOK {
		t.Fatalf("note 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if acct := dp.quworkService().Get("qw-1"); acct == nil || acct.Note != "hello note" {
		t.Fatalf("备注未保存: %+v", acct)
	}
	if rec := post("/quwork/accounts/disable", `{"uid":"qw-1","reason":"test"}`); rec.Code != http.StatusOK {
		t.Fatalf("disable 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if acct := dp.quworkService().Get("qw-1"); acct == nil || !acct.Disabled {
		t.Fatalf("账号应已停用: %+v", acct)
	}
	if rec := post("/quwork/accounts/enable", `{"uid":"qw-1"}`); rec.Code != http.StatusOK {
		t.Fatalf("enable 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if acct := dp.quworkService().Get("qw-1"); acct == nil || acct.Disabled {
		t.Fatalf("账号应已启用: %+v", acct)
	}

	// 缺 uid
	if rec := post("/quwork/accounts/note", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 uid 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	// 未知端点
	if rec := post("/quwork/definitely-not-a-route", `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("未知端点状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	// 非对象 JSON
	if rec := post("/quwork/accounts/note", `[1,2]`); rec.Code != http.StatusBadRequest {
		t.Fatalf("非对象 JSON 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	// 删除账号
	if rec := post("/quwork/accounts/delete", `{"uid":"qw-1"}`); rec.Code != http.StatusOK {
		t.Fatalf("delete 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if acct := dp.quworkService().Get("qw-1"); acct != nil {
		t.Fatalf("账号应已删除: %+v", acct)
	}
}

// TestQuworkRealmStats 验证 /health 汇聚接口。
func TestQuworkRealmStats(t *testing.T) {
	up := newQuworkUpstream(t, nil, nil)
	dp := newQuworkTestPlane(t, up.URL+"/v1")
	accounts, ready := dp.quworkRealmStats()
	if accounts != 1 || ready != 1 {
		t.Fatalf("quworkRealmStats = (%d, %d)", accounts, ready)
	}
}

// TestQuworkPinnedChat 验证 pinned != nil 时钉在 acc.UID 对应的 quwork 账号。
func TestQuworkPinnedChat(t *testing.T) {
	up := newQuworkUpstream(t, nil, nil)
	dp := newQuworkTestPlane(t, up.URL+"/v1")

	payload := `{"model":"deepseek-flash","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	if !dp.quworkDataPlane(rec, req, &core.Account{UID: "qw-1"}) {
		t.Fatal("pinned quworkDataPlane 未接管 chat")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("pinned 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}

	// 钉在不存在的账号上：不能回落到其它账号。
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(payload))
	rec2 := httptest.NewRecorder()
	if !dp.quworkDataPlane(rec2, req2, &core.Account{UID: "not-there"}) {
		t.Fatal("pinned quworkDataPlane 未接管 chat")
	}
	if rec2.Code == http.StatusOK {
		t.Fatalf("钉在不存在账号时不应成功: %s", rec2.Body.String())
	}
}

// TestQuworkMessagesNonStream 验证 realm=quwork 的 Anthropic messages 转换。
func TestQuworkMessagesNonStream(t *testing.T) {
	up := newQuworkUpstream(t, nil, nil)
	dp := newQuworkTestPlane(t, up.URL+"/v1")
	payload := `{"model":"deepseek-flash","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages?realm=quwork", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	if !dp.quworkDataPlane(rec, req, nil) {
		t.Fatal("quworkDataPlane 未接管 messages")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("messages 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("messages 响应不是 JSON: %v", err)
	}
	if out["type"] != "message" {
		t.Fatalf("messages type = %v", out["type"])
	}
}

// TestQuworkPinnedAccount 验证 /u/<ref>/ 的 quwork 账号解析。
func TestQuworkPinnedAccount(t *testing.T) {
	up := newQuworkUpstream(t, nil, nil)
	dp := newQuworkTestPlane(t, up.URL+"/v1")
	acc, _, err := dp.quworkPinnedAccount("qw-1")
	if err != nil || acc == nil || acc.UID != "qw-1" || acc.Realm != realmQuWork {
		t.Fatalf("quworkPinnedAccount(qw-1) = %+v, %v", acc, err)
	}
	if acc, _, err := dp.quworkPinnedAccount("QuWork One"); err != nil || acc == nil || acc.UID != "qw-1" {
		t.Fatalf("按昵称解析失败: %+v, %v", acc, err)
	}
	if _, _, err := dp.quworkPinnedAccount("no-such-ref"); err == nil {
		t.Fatal("不存在的引用应报错")
	}
}
