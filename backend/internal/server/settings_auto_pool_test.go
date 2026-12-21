package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestSettingsAutoPoolRoundTrip 验证 settings.json 的 auto_pool 段：
//   - GET /settings 原样回显四个已知字段与该段内的未知字段；
//   - POST /settings/save 深度合并保存（只改提交的子字段，其余保留）；
//   - 顶层未知字段同样原样透传；
//   - 保存后 LoadAutoPoolConfig 立即读到新值（无需重启）。
func TestSettingsAutoPoolRoundTrip(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	seed := map[string]any{
		"custom_top_field": map[string]any{"keep": true},
		"auto_pool": map[string]any{
			"enabled":            true,
			"sticky_ttl_seconds": 900,
			"max_failovers":      3,
			"exclude_realms":     []any{"cn", "quwork"},
			"future_knob":        "keep-me",
		},
	}
	if err := env.settings.Merge(seed); err != nil {
		t.Fatalf("写入测试设置失败: %v", err)
	}

	rec := serve(env.gateway, http.MethodGet, "/settings", authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("响应不是 JSON 对象: %v", err)
	}
	pool, ok := view["auto_pool"].(map[string]any)
	if !ok {
		t.Fatalf("设置视图缺少 auto_pool 对象：%s", rec.Body.String())
	}
	if pool["enabled"] != true || pool["sticky_ttl_seconds"] != float64(900) ||
		pool["max_failovers"] != float64(3) || pool["future_knob"] != "keep-me" {
		t.Fatalf("auto_pool 回显不符合预期：%v", pool)
	}
	excluded, _ := pool["exclude_realms"].([]any)
	if len(excluded) != 2 || excluded[0] != "cn" || excluded[1] != "quwork" {
		t.Fatalf("exclude_realms 回显不符合预期：%v", pool["exclude_realms"])
	}
	if top, ok := view["custom_top_field"].(map[string]any); !ok || top["keep"] != true {
		t.Fatalf("顶层未知字段未原样透传：%v", view["custom_top_field"])
	}

	patch := `{"auto_pool":{"sticky_ttl_seconds":300,"max_failovers":5,"exclude_realms":["intl","trae"]}}`
	headers := authHeaders(token)
	headers["Content-Type"] = "application/json"
	saveRec := serveJSON(env.gateway, http.MethodPost, "/settings/save", patch, headers)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("POST /settings/save 应 200，实际 %d: %s", saveRec.Code, saveRec.Body.String())
	}

	data, err := env.settings.Load()
	if err != nil {
		t.Fatalf("读取落盘设置失败: %v", err)
	}
	cfg := AutoPoolConfigFromSettingsData(data)
	if !cfg.Enabled || cfg.StickyTTLSeconds != 300 || cfg.MaxFailovers != 5 {
		t.Fatalf("保存后自动池配置不符合预期：%+v", cfg)
	}
	if got := strings.Join(cfg.ExcludeRealms, ","); got != "intl,trae" {
		t.Fatalf("exclude_realms 保存后应为 intl,trae，实际 %q", got)
	}
	rawPool, ok := data["auto_pool"]
	if !ok {
		t.Fatalf("settings.json 缺少 auto_pool 段")
	}
	section := map[string]any{}
	if err := json.Unmarshal(rawPool, &section); err != nil {
		t.Fatalf("auto_pool 不是对象：%v", err)
	}
	if section["future_knob"] != "keep-me" {
		t.Fatalf("保存后 auto_pool 内未知字段丢失：%v", section)
	}
	if _, ok := data["custom_top_field"]; !ok {
		t.Fatalf("保存后顶层未知字段丢失")
	}
}
