package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestSettingsViewPassesThroughNonSensitiveFields 验证 /settings 会把
// settings.json 里的非敏感顶层字段原样透出，同时绝不泄露口令摘要与明文 Key。
func TestSettingsViewPassesThroughNonSensitiveFields(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	seed := map[string]any{
		"ui_language":              "zh-CN",
		"restriction_hold_seconds": 42,
		"realm_fallback_enabled":   true,
		"page_visibility":          map[string]any{"accounts": false, "usage": true},
		// 以下四个字段必须被剔除或掩码，绝不能原样回显。
		"panel_password_hash":   "deadbeefhash",
		"panel_password_salt":   "cafebabesalt",
		"panel_password_rounds": 120000,
		"api_key":               "sk-live-should-never-leak",
	}
	if err := env.settings.Merge(seed); err != nil {
		t.Fatalf("写入测试设置失败: %v", err)
	}

	rec := serve(env.gateway, http.MethodGet, "/settings", authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	for _, want := range []string{
		`"ui_language":"zh-CN"`,
		`"restriction_hold_seconds":42`,
		`"realm_fallback_enabled":true`,
		`"accounts":false`,
		`"usage":true`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("设置视图缺少透传字段 %s：%s", want, body)
		}
	}

	for _, banned := range []string{
		"deadbeefhash",
		"cafebabesalt",
		"panel_password_hash",
		"panel_password_salt",
		"panel_password_rounds",
		"sk-live-should-never-leak",
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("设置视图泄露了 %q：%s", banned, body)
		}
	}

	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("响应不是 JSON 对象: %v，body=%s", err, body)
	}
	if _, ok := view["api_key_masked"]; !ok {
		t.Fatalf("设置视图缺少 api_key_masked：%s", body)
	}
	if got, ok := view["panel_password_is_default"]; !ok || got != false {
		t.Fatalf("写入摘要后 panel_password_is_default 应为 false，实际 %v（存在=%v）", got, ok)
	}
}

// TestSettingsRevealRequiresExactID 验证 /settings/reveal 只在没有 id 或
// id 精确匹配时才回退单 Key，明确传了不存在的 id 必须 404。
func TestSettingsRevealRequiresExactID(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	seed := map[string]any{
		"api_key":    "sk-single-key",
		"api_key_id": "single-1",
		"api_keys": []map[string]any{
			{"id": "k1", "name": "main", "key": "sk-list-key", "enabled": true},
		},
	}
	if err := env.settings.Merge(seed); err != nil {
		t.Fatalf("写入测试 Key 失败: %v", err)
	}

	cases := []struct {
		name     string
		target   string
		wantCode int
		wantKey  string
	}{
		{"不带 id 走单 Key 回退", "/settings/reveal", http.StatusOK, "sk-single-key"},
		{"id 命中单 Key ID", "/settings/reveal?id=single-1", http.StatusOK, "sk-single-key"},
		{"id 命中列表 Key", "/settings/reveal?id=k1", http.StatusOK, "sk-list-key"},
		{"id 不存在必须 404", "/settings/reveal?id=no-such-id", http.StatusNotFound, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(env.gateway, http.MethodGet, tc.target, authHeaders(token))
			if rec.Code != tc.wantCode {
				t.Fatalf("%s 应返回 %d，实际 %d: %s", tc.target, tc.wantCode, rec.Code, rec.Body.String())
			}
			if tc.wantKey == "" {
				envelope := decodeError(t, rec)
				if envelope.Error.Message != "no such key" {
					t.Fatalf("错误信息应为 no such key，实际 %q", envelope.Error.Message)
				}
				return
			}
			var payload struct {
				ID  string `json:"id"`
				Key string `json:"key"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("解析响应失败: %v，body=%s", err, rec.Body.String())
			}
			if payload.Key != tc.wantKey {
				t.Fatalf("应返回 %q，实际 %q", tc.wantKey, payload.Key)
			}
		})
	}
}

// TestAuthDisabledBypassesAPIKeyRequirement 验证开启 settings.auth_disabled 后，
// Gateway 与 DataPlane 均不再要求 API Key（/health、/settings 与数据面口径一致）。
func TestAuthDisabledBypassesAPIKeyRequirement(t *testing.T) {
	env := newTestEnv(t, testDist())
	if err := env.settings.Merge(map[string]any{
		"api_key": "sk-configured-key",
	}); err != nil {
		t.Fatalf("写入测试 Key 失败: %v", err)
	}
	if !env.gateway.apiKeyRequired() || !env.gateway.data.apiKeyRequired() {
		t.Fatalf("未开启 auth_disabled 时应要求 API Key")
	}

	if err := env.settings.Merge(map[string]any{
		"auth_disabled": true,
	}); err != nil {
		t.Fatalf("写入 auth_disabled 失败: %v", err)
	}
	if env.gateway.apiKeyRequired() || env.gateway.data.apiKeyRequired() {
		t.Fatalf("开启 auth_disabled 后 Gateway 与 DataPlane 均应免 Key 放行")
	}

	rec := serve(env.gateway, http.MethodGet, "/health", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health 应 200，实际 %d", rec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("解析 /health 失败: %v", err)
	}
	if got, _ := health["api_key_required"].(bool); got {
		t.Fatalf("开启 auth_disabled 后 /health api_key_required 应为 false")
	}
}

// TestIdentityVersionsBridgesPrivateData 验证 settings.identity.private_data
// 会桥接到 identityVersions()["private_data"]，且 auto 模式不写入。
func TestIdentityVersionsBridgesPrivateData(t *testing.T) {
	env := newTestEnv(t, testDist())
	if err := env.settings.Merge(map[string]any{
		"identity": map[string]any{"private_data": "false"},
	}); err != nil {
		t.Fatalf("写入 identity.private_data 失败: %v", err)
	}
	got := env.gateway.data.identityVersions()
	if got["private_data"] != "false" {
		t.Fatalf("identity.private_data=false 应桥接到 identityVersions，实际 %v", got)
	}

	if err := env.settings.Merge(map[string]any{
		"identity": map[string]any{"private_data": "auto"},
	}); err != nil {
		t.Fatalf("写入 identity.private_data=auto 失败: %v", err)
	}
	if gotAuto := env.gateway.data.identityVersions(); gotAuto["private_data"] != "" {
		t.Fatalf("auto 模式不应写入 private_data，实际 %v", gotAuto)
	}
}

// TestSettingsSaveVerifiesPanelPasswordForIdentityVersionsAndNeverPersistsIt
// 验证修改 identity_versions 必须校验面板密码，且 panel_password 明文绝不落盘也不回显。
func TestSettingsSaveVerifiesPanelPasswordForIdentityVersionsAndNeverPersistsIt(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	// 1. 缺少密码应 400
	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"identity_versions":{"cli":"9.9.9"}}`, authHeaders(token))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺少 panel_password 应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}

	// 2. 错误密码应 403
	rec = serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"identity_versions":{"cli":"9.9.9"},"panel_password":"wrong-password"}`, authHeaders(token))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("错误 panel_password 应 403，实际 %d: %s", rec.Code, rec.Body.String())
	}

	// 3. 正确默认密码应 200，且 settings.json 与 GET /settings 中均不得出现明文 panel_password
	rec = serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"identity_versions":{"cli":"9.9.9"},"panel_password":"admin"}`, authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("正确 panel_password 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"panel_password"`) {
		t.Fatalf("保存响应不得包含 panel_password 字段：%s", rec.Body.String())
	}
	raw, err := env.settings.Load()
	if err != nil {
		t.Fatalf("读取 settings 失败: %v", err)
	}
	if _, leaked := raw["panel_password"]; leaked {
		t.Fatalf("settings.json 泄露了明文 panel_password")
	}
}

// TestSettingsViewIncludesContractFields 验证 GET /settings 返回前端依赖的派生契约字段。
func TestSettingsViewIncludesContractFields(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	rec := serve(env.gateway, http.MethodGet, "/settings", authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("解析 /settings 失败: %v", err)
	}
	defaults, ok := view["identity_version_defaults"].(map[string]any)
	if !ok || defaults["cli"] == "" || defaults["desktop_intl"] == "" {
		t.Fatalf("缺少 identity_version_defaults：%v", view["identity_version_defaults"])
	}
	if maxKeep, ok := view["keep_backups_max"].(float64); !ok || maxKeep < 1 {
		t.Fatalf("缺少 keep_backups_max：%v", view["keep_backups_max"])
	}
	for _, key := range []string{"update_check_proxy_slots", "restriction_holds", "quota_scans"} {
		if _, exists := view[key]; !exists {
			t.Fatalf("设置视图缺少契约字段 %q", key)
		}
	}
}

// TestSettingsSaveValidatesKeepBackups 验证 keep_backups 超出范围时返回 400。
func TestSettingsSaveValidatesKeepBackups(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"keep_backups":99}`, authHeaders(token))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("keep_backups 超出上限应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}

	rec = serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"keep_backups":2}`, authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("合法 keep_backups 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
}
