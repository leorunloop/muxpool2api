package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"muxpool2api/backend/internal/core"
)

// TestSettingsViewShowsQuworkAndTraeMaskedViews 验证设置页对 quwork / trae
// 也回传与 Python masked_config 同形的派生视图（configured/base_url/stats）。
func TestSettingsViewShowsQuworkAndTraeMaskedViews(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	rec := serve(env.gateway, http.MethodGet, "/settings", authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("响应不是 JSON 对象: %v", err)
	}
	quworkView, ok := view["quwork"].(map[string]any)
	if !ok {
		t.Fatalf("设置视图缺少 quwork 对象: %s", rec.Body.String())
	}
	if _, ok := quworkView["base_url"].(string); !ok {
		t.Fatalf("quwork 视图缺少 base_url: %v", quworkView)
	}
	if _, ok := quworkView["configured"].(bool); !ok {
		t.Fatalf("quwork 视图缺少 configured: %v", quworkView)
	}
	traeView, ok := view["trae"].(map[string]any)
	if !ok {
		t.Fatalf("设置视图缺少 trae 对象: %s", rec.Body.String())
	}
	if _, ok := traeView["core_url"].(string); !ok {
		t.Fatalf("trae 视图缺少 core_url: %v", traeView)
	}
	if _, ok := traeView["stats"].(map[string]any); !ok {
		t.Fatalf("trae 视图缺少 stats: %v", traeView)
	}
}

// TestSettingsSaveQuworkAndTraeSections 验证两段补丁经 provider 规范化后落盘，
// 并且未提交的键沿用当前值（与 Python save_config 的 DEFAULTS 合并一致）。
func TestSettingsSaveQuworkAndTraeSections(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"quwork":{"enabled":true,"max_concurrent":3},"trae":{"enabled":true}}`,
		authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/settings/save 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}

	data, err := env.settings.Load()
	if err != nil {
		t.Fatalf("读取设置失败: %v", err)
	}
	quworkSection := core.RawObject(data["quwork"])
	if quworkSection == nil || !core.RawBool(quworkSection, "enabled") {
		t.Fatalf("quwork.enabled 应写入 true: %s", rec.Body.String())
	}
	var maxConcurrent float64
	if err := json.Unmarshal(quworkSection["max_concurrent"], &maxConcurrent); err != nil || maxConcurrent != 3 {
		t.Fatalf("quwork.max_concurrent 应为 3，实际 %v (%v)", maxConcurrent, err)
	}
	if _, ok := quworkSection["timeout_seconds"]; !ok {
		t.Fatal("quwork 未提交的 DEFAULTS 键应保留")
	}
	traeSection := core.RawObject(data["trae"])
	if traeSection == nil || !core.RawBool(traeSection, "enabled") {
		t.Fatalf("trae.enabled 应写入 true: %s", rec.Body.String())
	}
	if _, ok := traeSection["stream_timeout_seconds"]; !ok {
		t.Fatal("trae 未提交的 DEFAULTS 键应保留")
	}
}

// TestSettingsSaveRejectsNonObjectChannelSection 确认非对象段直接 400，不会污染设置。
func TestSettingsSaveRejectsNonObjectChannelSection(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)

	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"quwork":"oops"}`, authHeaders(token))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非对象 quwork 段应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	data, _ := env.settings.Load()
	if _, ok := data["quwork"]; ok {
		t.Fatal("被拒绝的 quwork 段不应落盘")
	}
}
