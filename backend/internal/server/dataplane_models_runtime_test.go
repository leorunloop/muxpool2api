package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/provider/workbuddy"
)

func autoTestWorkbuddyModel(t *testing.T, id string, extra map[string]any) workbuddy.Model {
	t.Helper()
	rawExtra := make(map[string]json.RawMessage, len(extra))
	for key, value := range extra {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal extra %s: %v", key, err)
		}
		rawExtra[key] = raw
	}
	return workbuddy.Model{ID: id, Object: "model", OwnedBy: ServiceName, Extra: rawExtra}
}

func decodeModelListResponse(t *testing.T, rec *httptest.ResponseRecorder) ([]map[string]any, *modelListRuntime) {
	t.Helper()
	var payload struct {
		Object  string            `json:"object"`
		Data    []map[string]any  `json:"data"`
		Runtime *modelListRuntime `json:"runtime"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("响应不是 JSON: %v body=%s", err, rec.Body.String())
	}
	if payload.Object != "list" {
		t.Fatalf("object = %q", payload.Object)
	}
	return payload.Data, payload.Runtime
}

func findModelEntry(t *testing.T, data []map[string]any, id string) map[string]any {
	t.Helper()
	for _, entry := range data {
		if entry["id"] == id {
			return entry
		}
	}
	t.Fatalf("缺少模型 %s: %v", id, data)
	return nil
}

func channelsOf(t *testing.T, entry map[string]any) []string {
	t.Helper()
	raw, ok := entry["channels"].([]any)
	if !ok {
		t.Fatalf("channels 不是数组: %v", entry["channels"])
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("channels 包含非字符串: %v", item)
		}
		out = append(out, text)
	}
	return out
}

func sameStrings(left, right []string) bool {
	return slices.Equal(left, right)
}

// TestAutoModelsPreservesMetadataAndChannels 验证 auto 聚合保留完整模型元数据，
// 合并配套能力/容量并附带按 autoRealRealms 排序的 channels。
func TestAutoModelsPreservesMetadataAndChannels(t *testing.T) {
	dp, upstream := newAutoPlane(t, `{"auto_pool":{"enabled":true}}`, testAccount("u-cn", "tok-cn"))
	now := dp.models.currentTime()
	dp.models.setCachedConfig(core.RealmIntl, configCatalogEntry{
		at:        now,
		fetchedAt: now.Unix(),
		source:    "remote",
		models: []workbuddy.Model{
			autoTestWorkbuddyModel(t, "shared-model", map[string]any{
				"name":                "Shared Model",
				"vendor":              "Vendor A",
				"credits":             "x0.8",
				"context_length":      100000,
				"max_output_tokens":   8000,
				"supports_vision":     true,
				"supports_tool_calls": true,
				"capabilities":        map[string]any{"vision": true, "tool_calls": true},
				"reasoning_efforts":   []any{"low"},
			}),
			autoTestWorkbuddyModel(t, "intl-only", map[string]any{
				"name":              "Intl Only",
				"context_length":    128000,
				"max_output_tokens": 16000,
			}),
		},
	})
	dp.models.setCachedConfig(core.RealmCN, configCatalogEntry{
		at:        now,
		fetchedAt: now.Unix(),
		source:    "remote",
		models: []workbuddy.Model{
			autoTestWorkbuddyModel(t, "shared-model", map[string]any{
				"name":               "Shared Model CN",
				"vendor":             "Vendor B",
				"description":        "来自国内渠道的描述",
				"context_length":     200000,
				"max_output_tokens":  16000,
				"supports_reasoning": true,
				"capabilities":       map[string]any{"reasoning": true},
				"reasoning_efforts":  []any{"high"},
			}),
			autoTestWorkbuddyModel(t, "cn-only", map[string]any{"name": "CN Only"}),
		},
	})
	if err := dp.settings.Merge(map[string]any{"quwork": map[string]any{"enabled": true}}); err != nil {
		t.Fatalf("enable quwork: %v", err)
	}

	rec := doAutoRequest(dp, http.MethodGet, "/v1/models?realm=auto", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	data, runtime := decodeModelListResponse(t, rec)
	if runtime == nil {
		t.Fatal("auto 响应缺少 runtime")
	}
	if upstream.callCount() != 0 {
		t.Fatalf("auto 目录不应触发上游，调用次数 = %d", upstream.callCount())
	}

	shared := findModelEntry(t, data, "shared-model")
	if shared["object"] != "model" || shared["owned_by"] != ServiceName {
		t.Fatalf("OpenAI 基础字段被破坏: object=%v owned_by=%v", shared["object"], shared["owned_by"])
	}
	if shared["name"] != "Shared Model" || shared["vendor"] != "Vendor A" {
		t.Fatalf("首个非空名称/厂商未保留: name=%v vendor=%v", shared["name"], shared["vendor"])
	}
	if shared["description"] != "来自国内渠道的描述" || shared["credits"] != "x0.8" {
		t.Fatalf("缺失元数据未补齐: description=%v credits=%v", shared["description"], shared["credits"])
	}
	if shared["context_length"] != float64(200000) || shared["max_output_tokens"] != float64(16000) {
		t.Fatalf("容量未取最大: context=%v output=%v", shared["context_length"], shared["max_output_tokens"])
	}
	if shared["supports_vision"] != true || shared["supports_tool_calls"] != true || shared["supports_reasoning"] != true {
		t.Fatalf("能力并集不完整: %v", shared)
	}
	efforts, ok := shared["reasoning_efforts"].([]any)
	if !ok || len(efforts) != 2 || efforts[0] != "low" || efforts[1] != "high" {
		t.Fatalf("reasoning_efforts 未并集: %v", shared["reasoning_efforts"])
	}
	if got := channelsOf(t, shared); !sameStrings(got, []string{"intl", "cn"}) {
		t.Fatalf("channels 顺序/成员 = %v", got)
	}

	quworkEntry := findModelEntry(t, data, "deepseek-flash")
	if quworkEntry["name"] != "DeepSeek-V4.1-Flash" || quworkEntry["context_length"] != float64(1000000) {
		t.Fatalf("QuWork 种子元数据未保留: %v", quworkEntry)
	}
	if got := channelsOf(t, quworkEntry); !sameStrings(got, []string{"quwork"}) {
		t.Fatalf("QuWork 模型 channels = %v", got)
	}
	flash := findModelEntry(t, data, autoPoolModelFlash)
	if got := channelsOf(t, flash); !sameStrings(got, []string{"intl", "cn", "quwork"}) {
		t.Fatalf("默认入口 channels = %v", got)
	}
}

func runtimeTestAccountJSON(t *testing.T, uid string, enabled bool, disabledModels ...string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"uid":            uid,
		"nickname":       uid,
		"realm":          "intl",
		"accessToken":    "tok-" + uid,
		"enabled":        enabled,
		"product":        "workbuddy",
		"disabledModels": disabledModels,
	})
	if err != nil {
		t.Fatalf("marshal account: %v", err)
	}
	return string(raw)
}

// TestModelsRuntimeAndDisabledAccounts 验证 /v1/models 的运行态摘要和健康账号禁用模型计数。
func TestModelsRuntimeAndDisabledAccounts(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat",
		runtimeTestAccountJSON(t, "ok-one", true, "model-blocked"),
		runtimeTestAccountJSON(t, "ok-two", true),
		runtimeTestAccountJSON(t, "off", false, "model-blocked"),
		runtimeTestAccountJSON(t, "cool", true, "model-blocked"),
		runtimeTestAccountJSON(t, "no-token", true, "model-blocked"),
	)
	if acc := dp.pool.Get("cool"); acc != nil {
		acc.SetCooldown("", time.Now().Add(time.Hour))
	}
	for _, uid := range []string{"no-token"} {
		if acc := dp.pool.Get(uid); acc != nil {
			acc.AccessToken = ""
		}
	}
	now := dp.models.currentTime()
	dp.models.setCachedConfig(core.RealmIntl, configCatalogEntry{
		at:        now,
		fetchedAt: now.Unix(),
		source:    "remote",
		models: []workbuddy.Model{
			autoTestWorkbuddyModel(t, "model-ok", map[string]any{"name": "Model OK"}),
			autoTestWorkbuddyModel(t, "model-blocked", map[string]any{"name": "Model Blocked"}),
		},
	})

	rec := doAutoRequest(dp, http.MethodGet, "/v1/models?realm=intl", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	data, runtime := decodeModelListResponse(t, rec)
	if runtime == nil {
		t.Fatal("单渠道响应缺少 runtime")
	}
	if !runtime.ChannelEnabled || runtime.TotalAccounts != 5 || runtime.HealthyAccounts != 2 {
		t.Fatalf("runtime = %+v", runtime)
	}
	blocked := findModelEntry(t, data, "model-blocked")
	if blocked["disabled_accounts"] != float64(1) {
		t.Fatalf("disabled_accounts 只应统计健康账号一次: %v", blocked["disabled_accounts"])
	}
	if blocked["object"] != "model" || blocked["owned_by"] != ServiceName || blocked["name"] != "Model Blocked" {
		t.Fatalf("OpenAI 基础字段/元数据被破坏: %v", blocked)
	}
	okEntry := findModelEntry(t, data, "model-ok")
	if _, exists := okEntry["disabled_accounts"]; exists {
		t.Fatalf("0 个账号禁用时不应输出 disabled_accounts: %v", okEntry)
	}

	autoRec := doAutoRequest(dp, http.MethodGet, "/v1/models?realm=auto", "", nil)
	if autoRec.Code != http.StatusOK {
		t.Fatalf("auto 状态码 = %d, body=%s", autoRec.Code, autoRec.Body.String())
	}
	_, autoRuntime := decodeModelListResponse(t, autoRec)
	if autoRuntime == nil || !autoRuntime.ChannelEnabled || autoRuntime.TotalAccounts != 5 || autoRuntime.HealthyAccounts != 2 {
		t.Fatalf("auto runtime = %+v", autoRuntime)
	}

	disabledAuto, _ := newAutoPlane(t, `{"auto_pool":{"enabled":false}}`, testAccount("u-a", "tok-a"))
	disabledRec := doAutoRequest(disabledAuto, http.MethodGet, "/v1/models?realm=auto", "", nil)
	_, disabledRuntime := decodeModelListResponse(t, disabledRec)
	if disabledRuntime == nil || disabledRuntime.ChannelEnabled {
		t.Fatalf("关闭 auto 时 channel_enabled 应为 false: %+v", disabledRuntime)
	}
}

// TestQuworkModelsRuntimeAndDisabledHint 验证扩展渠道的 /v1/models 响应同样附带
// runtime，并把健康账号的禁用模型数写进对应条目的 disabled_accounts。
func TestQuworkModelsRuntimeAndDisabledHint(t *testing.T) {
	up := newQuworkUpstream(t, nil, nil)
	dp := newQuworkTestPlane(t, up.URL+"/v1")
	rec := doAutoRequest(dp, http.MethodGet, "/v1/models?realm=quwork", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	data, runtime := decodeModelListResponse(t, rec)
	if runtime == nil || !runtime.ChannelEnabled || runtime.TotalAccounts != 1 || runtime.HealthyAccounts != 1 {
		t.Fatalf("QuWork runtime = %+v", runtime)
	}
	entry := findModelEntry(t, data, "deepseek-flash")
	if _, exists := entry["disabled_accounts"]; exists {
		t.Fatalf("未禁用时不应输出 disabled_accounts: %v", entry)
	}

	if _, err := dp.quworkService().SetDisabledModels("qw-1", []string{"deepseek-flash"}); err != nil {
		t.Fatalf("SetDisabledModels: %v", err)
	}
	rec = doAutoRequest(dp, http.MethodGet, "/v1/models?realm=quwork", "", nil)
	data, runtime = decodeModelListResponse(t, rec)
	if runtime == nil || runtime.TotalAccounts != 1 || runtime.HealthyAccounts != 1 {
		t.Fatalf("QuWork runtime after disable = %+v", runtime)
	}
	entry = findModelEntry(t, data, "deepseek-flash")
	if entry["disabled_accounts"] != float64(1) {
		t.Fatalf("QuWork disabled_accounts = %v", entry["disabled_accounts"])
	}
}

// TestAutoModelsSkipsEmptyWorkbuddyRealm 验证无账号且无目录缓存的 WorkBuddy 渠道
// 不会在 auto 聚合结果中给模型误打渠道标签。
func TestAutoModelsSkipsEmptyWorkbuddyRealm(t *testing.T) {
	dp, _ := newAutoPlane(t, `{"auto_pool":{"enabled":true}}`, testAccount("u-intl", "tok-intl"))
	now := dp.models.currentTime()
	dp.models.setCachedConfig(core.RealmIntl, configCatalogEntry{
		at:        now,
		fetchedAt: now.Unix(),
		source:    "remote",
		models: []workbuddy.Model{
			autoTestWorkbuddyModel(t, "intl-only", map[string]any{"name": "Intl Only"}),
		},
	})

	rec := doAutoRequest(dp, http.MethodGet, "/v1/models?realm=auto", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	data, _ := decodeModelListResponse(t, rec)
	flash := findModelEntry(t, data, autoPoolModelFlash)
	if got := channelsOf(t, flash); !sameStrings(got, []string{"intl"}) {
		t.Fatalf("无账号且无缓存的 cn 不应出现在 flash channels 中: %v", got)
	}
}
