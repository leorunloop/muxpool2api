package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const doubaoworkTestSSE = `event: SSE_ACK
data: {"ack_client_meta":{"conversation_id":"conv-1"}}

event: STREAM_CHUNK
data: {"patch_op":[{"patch_value":{"content_block":[{"block_type":10040,"content":{"thinking_block":{"streaming_title":"思考中"}}}]}}]}

event: CHUNK_DELTA
data: {"text":"hi "}

event: CHUNK_DELTA
data: {"text":"there"}

event: SSE_REPLY_END
data: {"end_type":1,"msg_finish_attr":{"brief":""}}

`

func newDoubaoworkUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch {
		case strings.HasPrefix(r.URL.Path, "/passport/account/info/v2/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"user_id_str":"1234567890","name":"测试豆包"}}`)
		case strings.HasPrefix(r.URL.Path, "/chat/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"web_id":"7123456789012"}`)
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, doubaoworkTestSSE)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newDoubaoworkTestPlane(t *testing.T, upstream string) *DataPlane {
	t.Helper()
	dp := newTestPlane(t, "http://127.0.0.1:1/chat")
	dir := dp.cfg.AccountsDir
	settings := `{"doubaowork":{"enabled":true,"max_concurrent":2,"timeout_seconds":10,"stream_timeout_seconds":30}}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatalf("写入 settings.json 失败: %v", err)
	}
	if _, err := dp.doubaoworkService().Upsert("豆包账号", "sessionid=sess-a; ttwid=tw-a", "", "", "", ""); err != nil {
		t.Fatalf("创建 doubaowork 账号失败: %v", err)
	}
	t.Setenv("MUXPOOL2API_DOUBAOWORK_CHAT_URL", upstream)
	t.Setenv("MUXPOOL2API_DOUBAOWORK_ORIGIN", upstream)
	return dp
}

// TestDoubaoworkDataPlaneModels 验证 realm=doubaowork 的 /v1/models 目录。
func TestDoubaoworkDataPlaneModels(t *testing.T) {
	up := newDoubaoworkUpstream(t)
	dp := newDoubaoworkTestPlane(t, up.URL)

	req := httptest.NewRequest(http.MethodGet, "/v1/models?realm=doubaowork", nil)
	rec := httptest.NewRecorder()
	if !dp.doubaoworkDataPlane(rec, req, nil) {
		t.Fatal("doubaoworkDataPlane 未接管 /v1/models")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if payload["realm"] != "doubaowork" {
		t.Fatalf("realm = %v", payload["realm"])
	}
	data, _ := payload["data"].([]any)
	found := false
	for _, item := range data {
		if m, ok := item.(map[string]any); ok && m["id"] == "doubao-2.1-pro" {
			found = true
		}
	}
	if !found {
		t.Fatalf("模型目录缺少 doubao-2.1-pro: %s", rec.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec2 := httptest.NewRecorder()
	if dp.doubaoworkDataPlane(rec2, req2, nil) {
		t.Fatal("非 doubaowork realm 不应被接管")
	}
}

// TestDoubaoworkChatNonStreamAndStream 验证非流式聚合与流式 SSE 转发。
func TestDoubaoworkChatNonStreamAndStream(t *testing.T) {
	up := newDoubaoworkUpstream(t)
	dp := newDoubaoworkTestPlane(t, up.URL)

	payload := `{"model":"doubao-2.1-pro","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?realm=doubaowork", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	if !dp.doubaoworkDataPlane(rec, req, nil) {
		t.Fatal("doubaoworkDataPlane 未接管 chat")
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
	if out.Usage["total_tokens"] == nil {
		t.Fatalf("usage 异常: %v", out.Usage)
	}

	stream := `{"model":"doubao-2.1-pro","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?realm=doubaowork", strings.NewReader(stream))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	if !dp.doubaoworkDataPlane(rec2, req2, nil) {
		t.Fatal("doubaoworkDataPlane 未接管流式 chat")
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("流式状态码 = %d, body=%s", rec2.Code, rec2.Body.String())
	}
	if ct := rec2.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}
	body := rec2.Body.String()
	for _, want := range []string{`"content":"hi "`, "思考中", "[DONE]", "data: "} {
		if !strings.Contains(body, want) {
			t.Fatalf("SSE 响应缺少 %q: %s", want, body)
		}
	}

	row := waitUsageRow(t, dp, "chat")
	if row["realm"] != "doubaowork" {
		t.Fatalf("usage realm = %v", row["realm"])
	}
	if row["cost_policy"] != "doubaowork:unpriced" {
		t.Fatalf("cost_policy = %v", row["cost_policy"])
	}
}

// TestDoubaoworkMessagesNonStream 验证 realm=doubaowork 的 Anthropic messages 转换。
func TestDoubaoworkMessagesNonStream(t *testing.T) {
	up := newDoubaoworkUpstream(t)
	dp := newDoubaoworkTestPlane(t, up.URL)
	payload := `{"model":"doubao-2.1-pro","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages?realm=doubaowork", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	if !dp.doubaoworkDataPlane(rec, req, nil) {
		t.Fatal("doubaoworkDataPlane 未接管 messages")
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

// TestDoubaoworkAdminOverviewAndAccounts 验证 overview / accounts / add / cookie 管理路由。
func TestDoubaoworkAdminOverviewAndAccounts(t *testing.T) {
	up := newDoubaoworkUpstream(t)
	dp := newDoubaoworkTestPlane(t, up.URL)

	req := httptest.NewRequest(http.MethodGet, "/doubaowork/overview", nil)
	rec := httptest.NewRecorder()
	if !dp.doubaoworkAdminRoute(rec, req) {
		t.Fatal("doubaoworkAdminRoute 未接管 /doubaowork/overview")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("overview 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var overview map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatalf("overview 不是 JSON: %v", err)
	}
	if overview["service"] != "doubaowork" {
		t.Fatalf("service = %v", overview["service"])
	}
	accounts, _ := overview["accounts"].([]any)
	if len(accounts) != 1 {
		t.Fatalf("overview accounts = %v", overview["accounts"])
	}

	post := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		if !dp.doubaoworkAdminRoute(rr, r) {
			t.Fatalf("%s 未被接管", path)
		}
		return rr
	}

	rec2 := post("/doubaowork/accounts/add", `{"name":"新账号","cookie":"Cookie: sessionid=sess-new; ttwid=tw-new"}`)
	if rec2.Code != http.StatusOK {
		t.Fatalf("accounts/add 状态码 = %d, body=%s", rec2.Code, rec2.Body.String())
	}
	var added map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &added)
	uid, _ := added["uid"].(string)
	if uid == "" {
		t.Fatalf("accounts/add 未返回 uid: %s", rec2.Body.String())
	}

	rec3 := post("/doubaowork/accounts/cookie", `{"uid":"`+uid+`","cookie":"sessionid=sess-hot; ttwid=tw-hot"}`)
	if rec3.Code != http.StatusOK {
		t.Fatalf("accounts/cookie 状态码 = %d, body=%s", rec3.Code, rec3.Body.String())
	}

	req4 := httptest.NewRequest(http.MethodGet, "/doubaowork/accounts", nil)
	rec4 := httptest.NewRecorder()
	if !dp.doubaoworkAdminRoute(rec4, req4) {
		t.Fatal("doubaoworkAdminRoute 未接管 /doubaowork/accounts")
	}
	if rec4.Code != http.StatusOK {
		t.Fatalf("accounts 状态码 = %d, body=%s", rec4.Code, rec4.Body.String())
	}
	var list map[string]any
	_ = json.Unmarshal(rec4.Body.Bytes(), &list)
	if list["provider"] != "doubaowork" {
		t.Fatalf("provider = %v", list["provider"])
	}
	items, _ := list["accounts"].([]any)
	if len(items) != 2 {
		t.Fatalf("accounts 数量 = %d", len(items))
	}
}

// TestAutoFailoverToDoubaowork 验证全局自动池启用 doubaowork 通道后，
// WorkBuddy 候选失败时能跨通道 failover 到豆包工作。
func TestAutoFailoverToDoubaowork(t *testing.T) {
	up := newDoubaoworkUpstream(t)
	dp := newDoubaoworkTestPlane(t, up.URL)
	if err := dp.settings.Merge(map[string]any{
		"auto_pool": map[string]any{"enabled": true, "max_failovers": 4},
	}); err != nil {
		t.Fatalf("写设置失败: %v", err)
	}
	cfg := LoadAutoPoolConfig(dp.settings)
	realmSeen := false
	for _, c := range dp.autoCandidates(dp.clockNow(), cfg) {
		if c.Realm == "doubaowork" {
			realmSeen = true
		}
	}
	if !realmSeen {
		t.Fatal("autoCandidates 未包含 doubaowork")
	}
	payload := `{"model":"doubao-2.1-pro","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	rec := doAutoRequest(dp, http.MethodPost, "/v1/chat/completions?realm=auto", payload, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("auto failover 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "hi there") {
		t.Fatalf("auto failover 未落到 doubaowork: %s", rec.Body.String())
	}
}
