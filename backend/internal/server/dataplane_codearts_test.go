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
	"testing"
	"time"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
	"muxpool2api/backend/internal/provider/codearts"
)

// codeartsSSE 是一段最简 CodeArts 上游 SSE（OpenAI chunk 形态）。
const codeartsSSE = "data: {\"id\":\"c1\",\"model\":\"GLM-5.2\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"你好\"}}]}\n\n" +
	"data: {\"id\":\"c1\",\"model\":\"GLM-5.2\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"，CodeArts\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3,\"total_tokens\":10}}\n\n" +
	"data: [DONE]\n\n"

// newCodeArtsTestPlane 构造一个已启用 codearts、带假上游的 DataPlane。
func newCodeArtsTestPlane(t *testing.T, upstreamURL string) (*DataPlane, *codearts.Service) {
	t.Helper()
	dir := t.TempDir()
	if _, err := codearts.SaveConfig(dir, map[string]any{
		"enabled":                true,
		"timeout_seconds":        5.0,
		"stream_timeout_seconds": 30.0,
		"max_concurrent":         2,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	folder := codearts.AccountsPath(dir)
	if err := os.MkdirAll(folder, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	doc := map[string]any{
		"user_id":            "ca-u1",
		"user_name":          "码道测试",
		"cloud_dragon_token": "ct",
		"access_key_id":      "AK",
		"secret_access_key":  "SK",
		"security_token":     "ST",
		"expiration":         time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		"refresh_token":      "rt",
		"client_id":          codearts.ClientID,
	}
	raw, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(filepath.Join(folder, "codearts-ca-u1.json"), raw, 0o600); err != nil {
		t.Fatalf("写账号: %v", err)
	}

	cfg := &config.Config{AccountsDir: dir, UsageDir: t.TempDir()}
	pool := core.NewPool(dir)
	if err := pool.Load(); err != nil {
		t.Fatalf("加载账号池: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dp := NewDataPlane(cfg, pool, core.NewGovernor(), core.OpenSettings(dir),
		core.NewSessions(time.Hour), netx.NewRegistry(), logger)
	t.Cleanup(dp.Close)

	svc := dp.codeartsService()
	svc.EP = codearts.Endpoints{
		SnapHost:    upstreamURL,
		SnapManager: upstreamURL,
		PortalHost:  upstreamURL,
		STSHost:     upstreamURL,
		BenefitHost: upstreamURL,
	}
	svc.ResetCaches()
	return dp, svc
}

// newCodeArtsUpstream 起一个假 CodeArts 上游：聊天路径回 SSE，其余 404。
func newCodeArtsUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == codearts.EPChat {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, codeartsSSE)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error_msg":"not found"}`)
	}))
}

func codeartsChatBody(stream bool) string {
	return fmt.Sprintf(`{"model":"GLM-5.2","stream":%v,"messages":[{"role":"user","content":"hi"}]}`, stream)
}

// TestCodeArtsDataPlaneChatNonStream 验证非流式 chat 转发与 usage 记账。
func TestCodeArtsDataPlaneChatNonStream(t *testing.T) {
	upstream := newCodeArtsUpstream(t)
	defer upstream.Close()
	dp, _ := newCodeArtsTestPlane(t, upstream.URL)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(codeartsChatBody(false)))
	rec := httptest.NewRecorder()
	if !dp.codeartsDataPlane(rec, req, nil) {
		t.Fatal("codeartsDataPlane 未接管 /v1/chat/completions")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v (%s)", err, rec.Body.String())
	}
	choices, _ := out["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("choices = %v", out["choices"])
	}
	msg, _ := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "你好，CodeArts" {
		t.Fatalf("content = %q", msg["content"])
	}
	usage, _ := out["usage"].(map[string]any)
	if usage["prompt_tokens"].(float64) != 7 || usage["completion_tokens"].(float64) != 3 {
		t.Fatalf("usage = %v", out["usage"])
	}

	rows := accountingRows(t, dp)
	if len(rows) != 1 {
		t.Fatalf("应有 1 行 usage 记账，实际 %d", len(rows))
	}
	row := rows[0]
	if row["realm"] != "codearts" {
		t.Fatalf("realm = %v", row["realm"])
	}
	if row["cost_policy"] != "codearts:unpriced" {
		t.Fatalf("cost_policy = %v", row["cost_policy"])
	}
	if row["account"] != "ca-u1" || row["outcome"] != "completed" || row["model"] != "GLM-5.2" {
		t.Fatalf("记账行 = %v", row)
	}
	if row["prompt_tokens"].(float64) != 7 || row["completion_tokens"].(float64) != 3 {
		t.Fatalf("记账 token = %v / %v", row["prompt_tokens"], row["completion_tokens"])
	}
	if row["stream"] != false {
		t.Fatalf("stream = %v", row["stream"])
	}
}

// TestCodeArtsDataPlaneChatStream 验证 SSE 逐帧转发与完成记账。
func TestCodeArtsDataPlaneChatStream(t *testing.T) {
	upstream := newCodeArtsUpstream(t)
	defer upstream.Close()
	dp, _ := newCodeArtsTestPlane(t, upstream.URL)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(codeartsChatBody(true)))
	rec := httptest.NewRecorder()
	if !dp.codeartsDataPlane(rec, req, nil) {
		t.Fatal("codeartsDataPlane 未接管流式 chat")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "你好") || !strings.Contains(body, "，CodeArts") {
		t.Fatalf("SSE 未包含增量内容: %s", body)
	}
	if !strings.HasSuffix(strings.TrimSpace(body), "[DONE]") {
		t.Fatalf("SSE 未以 [DONE] 结束: %q", body)
	}
	rows := accountingRows(t, dp)
	if len(rows) != 1 {
		t.Fatalf("记账行数 = %d", len(rows))
	}
	row := rows[0]
	if row["outcome"] != "completed" || row["stream"] != true || row["realm"] != "codearts" {
		t.Fatalf("记账行 = %v", row)
	}
	if row["cost_policy"] != "codearts:unpriced" {
		t.Fatalf("cost_policy = %v", row["cost_policy"])
	}
	if row["completion_tokens"].(float64) != 3 {
		t.Fatalf("completion_tokens = %v", row["completion_tokens"])
	}
}

// TestCodeArtsDataPlaneModels 验证 /v1/models?realm=codearts 的目录输出。
func TestCodeArtsDataPlaneModels(t *testing.T) {
	upstream := newCodeArtsUpstream(t)
	defer upstream.Close()
	dp, _ := newCodeArtsTestPlane(t, upstream.URL)

	req := httptest.NewRequest(http.MethodGet, "/v1/models?realm=codearts", nil)
	rec := httptest.NewRecorder()
	if !dp.codeartsDataPlane(rec, req, nil) {
		t.Fatal("codeartsDataPlane 未接管 /v1/models")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if out["realm"] != "codearts" {
		t.Fatalf("realm = %v", out["realm"])
	}
	data, _ := out["data"].([]any)
	if len(data) == 0 {
		t.Fatalf("模型目录为空: %s", rec.Body.String())
	}
	found := false
	for _, raw := range data {
		entry, _ := raw.(map[string]any)
		if entry["id"] == "GLM-5.2" {
			found = true
			if entry["provider"] != "codearts" || entry["object"] != "model" {
				t.Fatalf("模型条目 = %v", entry)
			}
		}
	}
	if !found {
		t.Fatalf("目录中缺少 GLM-5.2: %s", rec.Body.String())
	}
	catalog, _ := out["catalog"].(map[string]any)
	if catalog["source"] != "codearts" {
		t.Fatalf("catalog = %v", catalog)
	}
}

// TestCodeArtsAdminRoutes 覆盖 overview / accounts / models refresh / credits refresh 等管理路由。
func TestCodeArtsAdminRoutes(t *testing.T) {
	upstream := newCodeArtsUpstream(t)
	defer upstream.Close()
	dp, _ := newCodeArtsTestPlane(t, upstream.URL)

	call := func(method, path, body string) *httptest.ResponseRecorder {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rd)
		rec := httptest.NewRecorder()
		if !dp.codeartsAdminRoute(rec, req) {
			t.Fatalf("codeartsAdminRoute 未接管 %s %s", method, path)
		}
		return rec
	}

	rec := call(http.MethodGet, "/codearts/overview", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("overview 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var overview map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &overview)
	if overview["service"] != "codearts" {
		t.Fatalf("overview.service = %v", overview["service"])
	}
	if accounts, _ := overview["accounts"].([]any); len(accounts) != 1 {
		t.Fatalf("overview.accounts = %v", overview["accounts"])
	}

	rec = call(http.MethodGet, "/codearts/accounts", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("accounts 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var accountsOut map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &accountsOut)
	if accountsOut["provider"] != "codearts" {
		t.Fatalf("accounts.provider = %v", accountsOut["provider"])
	}
	if list, _ := accountsOut["accounts"].([]any); len(list) != 1 {
		t.Fatalf("accounts = %v", accountsOut["accounts"])
	}

	rec = call(http.MethodPost, "/codearts/models/refresh", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("models/refresh 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var refresh map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &refresh)
	if refresh["ok"] != true {
		t.Fatalf("models/refresh = %v", refresh)
	}
	if n, _ := refresh["models"].(float64); n <= 0 {
		t.Fatalf("models/refresh models = %v", refresh["models"])
	}

	rec = call(http.MethodPost, "/codearts/credits/refresh", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("credits/refresh 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}

	rec = call(http.MethodPost, "/codearts/accounts/note", `{"uid":"ca-u1","note":"测试备注"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("note 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodPost, "/codearts/accounts/note", `{"uid":"missing","note":"x"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("note(missing) 状态码 = %d", rec.Code)
	}

	rec = call(http.MethodPost, "/codearts/accounts/disable", `{"uid":"ca-u1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodPost, "/codearts/accounts/enable", `{"uid":"ca-u1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodPost, "/codearts/accounts/clear-cooldown", `{"uid":"ca-u1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear-cooldown 状态码 = %d", rec.Code)
	}

	rec = call(http.MethodPost, "/codearts/test", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("test 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	var testOut map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &testOut)
	if testOut["ok"] != true {
		t.Fatalf("test = %v", testOut)
	}

	rec = call(http.MethodPost, "/codearts/nope", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知路由状态码 = %d", rec.Code)
	}
}

// TestCodeArtsAdminDisabled 验证未启用时 overview 返回 503。
func TestCodeArtsAdminDisabled(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{AccountsDir: dir, UsageDir: t.TempDir()}
	pool := core.NewPool(dir)
	_ = pool.Load()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dp := NewDataPlane(cfg, pool, core.NewGovernor(), core.OpenSettings(dir),
		core.NewSessions(time.Hour), netx.NewRegistry(), logger)
	t.Cleanup(dp.Close)

	req := httptest.NewRequest(http.MethodGet, "/codearts/overview", nil)
	rec := httptest.NewRecorder()
	if !dp.codeartsAdminRoute(rec, req) {
		t.Fatal("未接管 overview")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("未启用时 overview 状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
}

// TestCodeArtsOAuthCallbackGet 验证公开 /oauth/callback 的 HTML 响应。
func TestCodeArtsOAuthCallbackGet(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{AccountsDir: dir, UsageDir: t.TempDir()}
	pool := core.NewPool(dir)
	_ = pool.Load()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dp := NewDataPlane(cfg, pool, core.NewGovernor(), core.OpenSettings(dir),
		core.NewSessions(time.Hour), netx.NewRegistry(), logger)
	t.Cleanup(dp.Close)

	req := httptest.NewRequest(http.MethodGet, "/oauth/callback", nil)
	rec := httptest.NewRecorder()
	if !dp.codeartsOAuthCallback(rec, req) {
		t.Fatal("codeartsOAuthCallback 未接管 /oauth/callback")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空回调状态码 = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "回调缺少会话标识") {
		t.Fatalf("回调页面 = %s", rec.Body.String())
	}
}

// TestCodeArtsRealmStats 验证 /health 汇聚入口。
func TestCodeArtsRealmStats(t *testing.T) {
	upstream := newCodeArtsUpstream(t)
	defer upstream.Close()
	dp, _ := newCodeArtsTestPlane(t, upstream.URL)
	accounts, ready := dp.codeartsRealmStats()
	if accounts != 1 || ready != 1 {
		t.Fatalf("codeartsRealmStats = (%d,%d)", accounts, ready)
	}
	pinned, status, err := dp.codeartsPinnedAccount("ca-u1")
	if err != nil || status != 0 || pinned == nil || pinned.UID != "ca-u1" || pinned.Realm != realmCodeArts {
		t.Fatalf("codeartsPinnedAccount = %v, %d, %v", pinned, status, err)
	}
	if _, status, _ := dp.codeartsPinnedAccount("missing"); status != http.StatusNotFound {
		t.Fatalf("未知 pinned 引用状态码 = %d", status)
	}
}
