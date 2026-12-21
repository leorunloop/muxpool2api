package server

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"muxpool2api/backend/internal/core"
)

// TestPanelStatusDefault 覆盖未登录时的面板状态。
func TestPanelStatusDefault(t *testing.T) {
	env := newTestEnv(t, testDist())
	rec := serve(env.gateway, http.MethodGet, "/panel/status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/panel/status 应 200，实际 %d", rec.Code)
	}
	var payload panelStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !payload.PanelPasswordRequired {
		t.Fatal("panel_password_required 应为 true")
	}
	if !payload.PanelPasswordIsDefault {
		t.Fatal("初始状态应为默认口令")
	}
	if payload.Authenticated {
		t.Fatal("未带 token 不应显示已登录")
	}
	if !payload.CryptoOK {
		t.Fatal("crypto_ok 应为 true")
	}
}

// TestPanelLoginRejectsWrongPassword 覆盖口令错误与限流字段。
func TestPanelLoginRejectsWrongPassword(t *testing.T) {
	env := newTestEnv(t, testDist())
	rec := serveJSON(env.gateway, http.MethodPost, "/panel/login", `{"password":"nope"}`, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("错误口令应 401，实际 %d", rec.Code)
	}
	envelope := decodeError(t, rec)
	if envelope.Error.Message != "invalid panel password" {
		t.Fatalf("错误文案不正确: %q", envelope.Error.Message)
	}
}

// TestPanelLoginThenSettings 覆盖登录后访问 /settings 与掩码。
func TestPanelLoginThenSettings(t *testing.T) {
	env := newTestEnv(t, testDist())
	if err := env.settings.Merge(map[string]any{
		core.KeyAPIKey:    "sk-1234567890abcdef",
		core.KeyAPIKeySet: true,
	}); err != nil {
		t.Fatalf("预置设置失败: %v", err)
	}

	if rec := serve(env.gateway, http.MethodGet, "/settings", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录访问 /settings 应 401，实际 %d", rec.Code)
	}

	token := login(t, env.gateway)

	// 登录后 status 应显示已认证。
	statusRec := serve(env.gateway, http.MethodGet, "/panel/status", authHeaders(token))
	var status panelStatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &status); err != nil {
		t.Fatalf("解析 status 失败: %v", err)
	}
	if !status.Authenticated {
		t.Fatal("带 token 时 authenticated 应为 true")
	}
	if !status.APIKeySet {
		t.Fatal("已配置 API Key 时 api_key_set 应为 true")
	}

	rec := serve(env.gateway, http.MethodGet, "/settings", authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/settings 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("解析 /settings 失败: %v", err)
	}
	if got := view["api_key_masked"]; got != "sk-1******cdef" {
		t.Fatalf("api_key_masked 掩码不正确: %v", got)
	}
	if strings.Contains(rec.Body.String(), "sk-1234567890abcdef") {
		t.Fatal("/settings 不应返回明文密钥")
	}
	if view["panel_password_is_default"] != true {
		t.Fatalf("初始应为默认口令，实际 %v", view["panel_password_is_default"])
	}
}

// TestSettingsSaveMergesAndPreserves 覆盖 /settings/save 的深度合并与未知字段保留。
func TestSettingsSaveMergesAndPreserves(t *testing.T) {
	env := newTestEnv(t, testDist())
	path := core.SettingsPath(env.dir)
	seed := `{"unknown_key":{"nested":1},"limits":{"daily":10}}`
	if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
		t.Fatalf("预置设置失败: %v", err)
	}

	token := login(t, env.gateway)
	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"limits":{"monthly":20},"feature_flag":true}`, authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/settings/save 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}

	data, err := env.settings.Load()
	if err != nil {
		t.Fatalf("读取设置失败: %v", err)
	}
	if _, ok := data["unknown_key"]; !ok {
		t.Fatal("未知键在保存后丢失")
	}
	if !core.RawBool(data, "feature_flag") {
		t.Fatal("新增开关未写入")
	}
	limits := core.RawObject(data["limits"])
	var daily, monthly float64
	if err := json.Unmarshal(limits["daily"], &daily); err != nil || daily != 10 {
		t.Fatalf("limits.daily 应保留 10，实际 %v (%v)", daily, err)
	}
	if err := json.Unmarshal(limits["monthly"], &monthly); err != nil || monthly != 20 {
		t.Fatalf("limits.monthly 应为 20，实际 %v (%v)", monthly, err)
	}
}

// TestSettingsSaveRejectsPasswordKeys 确认不能借 /settings/save 改口令。
func TestSettingsSaveRejectsPasswordKeys(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)
	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"panel_password_hash":"deadbeef","panel_password_default":false}`, authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/settings/save 应 200，实际 %d", rec.Code)
	}
	if !env.settings.PanelPasswordIsDefault() {
		t.Fatal("口令相关键应被剥离，状态仍应是默认口令")
	}
}

// TestSettingsReveal 覆盖明文回读。
func TestSettingsReveal(t *testing.T) {
	env := newTestEnv(t, testDist())
	entries := []map[string]any{{
		"id": "k1", "name": "测试", "key": "sk-abcdefghijklmnop", "enabled": true,
	}}
	if err := env.settings.Merge(map[string]any{core.KeyAPIKeys: entries}); err != nil {
		t.Fatalf("预置 Key 失败: %v", err)
	}

	token := login(t, env.gateway)
	rec := serve(env.gateway, http.MethodGet, "/settings/reveal?id=k1", authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/settings/reveal 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if payload.ID != "k1" || payload.Key != "sk-abcdefghijklmnop" {
		t.Fatalf("reveal 返回不正确: %+v", payload)
	}

	missing := serve(env.gateway, http.MethodGet, "/settings/reveal?id=none", authHeaders(token))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("未知 id 应 404，实际 %d", missing.Code)
	}
}

// TestPasswordChange 覆盖改口令后的会话失效与新令牌签发。
func TestPasswordChange(t *testing.T) {
	env := newTestEnv(t, testDist())
	oldToken := login(t, env.gateway)

	rec := serveJSON(env.gateway, http.MethodPost, "/panel/password",
		`{"current":"admin","new":"s3cret-pass"}`, authHeaders(oldToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("改口令应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Token        string `json:"token"`
		UsingDefault bool   `json:"using_default_password"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if payload.Token == "" {
		t.Fatal("改口令后应返回新 token")
	}
	if payload.UsingDefault {
		t.Fatal("自定义口令不应标记为默认")
	}
	if env.settings.PanelPasswordIsDefault() {
		t.Fatal("落盘后不应再是默认口令")
	}
	if rec := serve(env.gateway, http.MethodGet, "/settings", authHeaders(oldToken)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("旧 token 应失效，实际 %d", rec.Code)
	}
	if rec := serve(env.gateway, http.MethodGet, "/settings", authHeaders(payload.Token)); rec.Code != http.StatusOK {
		t.Fatalf("新 token 应可用，实际 %d", rec.Code)
	}
}

// TestPasswordChangeValidation 覆盖当前口令错误与长度限制。
func TestPasswordChangeValidation(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	wrong := serveJSON(env.gateway, http.MethodPost, "/panel/password",
		`{"current":"nope","new":"s3cret-pass"}`, authHeaders(token))
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("当前口令错误应 401，实际 %d", wrong.Code)
	}
	if envelope := decodeError(t, wrong); envelope.Error.Message != "current password is wrong" {
		t.Fatalf("错误文案不正确: %q", envelope.Error.Message)
	}

	short := serveJSON(env.gateway, http.MethodPost, "/panel/password",
		`{"current":"admin","new":"abc"}`, authHeaders(token))
	if short.Code != http.StatusBadRequest {
		t.Fatalf("过短口令应 400，实际 %d", short.Code)
	}
}

// TestLogoutRevokesToken 覆盖登出。
func TestLogoutRevokesToken(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)
	rec := serveJSON(env.gateway, http.MethodPost, "/panel/logout", `{}`, authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("登出应 200，实际 %d", rec.Code)
	}
	if rec := serve(env.gateway, http.MethodGet, "/settings", authHeaders(token)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("登出后 token 应失效，实际 %d", rec.Code)
	}
}

// TestLogsEndpoints 覆盖 /logs、/logs/export、/logs/clear。
func TestLogsEndpoints(t *testing.T) {
	env := newTestEnv(t, testDist())
	env.logs.Append("账号池刷新完成", "INFO", "accounts")
	env.logs.Append("请求失败 error", "ERROR", "proxy")
	env.logs.Append("apiKey=sk-1234567890abcdef", "WARN", "settings")

	if rec := serve(env.gateway, http.MethodGet, "/logs", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录访问 /logs 应 401，实际 %d", rec.Code)
	}

	token := login(t, env.gateway)
	rec := serve(env.gateway, http.MethodGet, "/logs?limit=2&level=ERROR", authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/logs 应 200，实际 %d", rec.Code)
	}
	var page core.LogPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("解析 /logs 失败: %v", err)
	}
	if page.Mode != "memory" {
		t.Fatalf("mode 应为 memory，实际 %q", page.Mode)
	}
	if page.Total != 1 || page.Logs[0].Level != "ERROR" {
		t.Fatalf("level 过滤不正确: %+v", page.Logs)
	}

	export := serve(env.gateway, http.MethodGet, "/logs/export", authHeaders(token))
	if export.Code != http.StatusOK {
		t.Fatalf("/logs/export 应 200，实际 %d", export.Code)
	}
	if got := export.Header().Get("Content-Type"); !strings.Contains(got, "text/plain") {
		t.Fatalf("导出 Content-Type 不正确: %q", got)
	}
	if got := export.Header().Get("Content-Disposition"); !strings.Contains(got, "attachment") {
		t.Fatalf("导出应带 attachment 头: %q", got)
	}
	if strings.Contains(export.Body.String(), "sk-1234567890abcdef") {
		t.Fatal("导出内容未脱敏")
	}
	if !strings.Contains(export.Body.String(), "[ERROR] [proxy]") {
		t.Fatalf("导出格式不正确: %s", export.Body.String())
	}

	clear := serveJSON(env.gateway, http.MethodPost, "/logs/clear", `{}`, authHeaders(token))
	if clear.Code != http.StatusOK {
		t.Fatalf("/logs/clear 应 200，实际 %d", clear.Code)
	}
	// 清空动作本身会留一条审计记录，除此之外应为空。
	if env.logs.Len() != 1 {
		t.Fatalf("清空后应只剩 1 条审计日志，实际 %d", env.logs.Len())
	}
	if msg := env.logs.Entries()[0].Msg; !strings.Contains(msg, "清空日志") {
		t.Fatalf("剩余的应是清空审计记录，实际 %q", msg)
	}
}

// TestPanelMethodMismatch404 确认 GET 打 POST 接口时按当前契约 404。
func TestPanelMethodMismatch404(t *testing.T) {
	env := newTestEnv(t, testDist())
	if rec := serve(env.gateway, http.MethodGet, "/panel/login", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /panel/login 应 404，实际 %d", rec.Code)
	}
}
