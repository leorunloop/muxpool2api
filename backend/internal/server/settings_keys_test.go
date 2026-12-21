package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"muxpool2api/backend/internal/core"
)

// seedKeys 写两份已存密钥，模拟面板里两条有效密钥。
func seedKeys(t *testing.T, env *testEnv) {
	t.Helper()
	seed := map[string]any{
		"api_keys": []map[string]any{
			{"id": "k1", "name": "test", "key": "sk-aaaaaaaaaaaa1cd3", "realm": "", "enabled": true, "created_at": "2026/12/14 14:31"},
			{"id": "k2", "name": "dsh", "key": "cb98bbbbbbbbbbbb4987", "realm": "intl", "enabled": true, "created_at": "2026/11/06 09:30"},
		},
		"deleted_api_keys": []map[string]any{},
	}
	if err := env.settings.Merge(seed); err != nil {
		t.Fatalf("写入测试密钥失败: %v", err)
	}
}

func readKeys(t *testing.T, env *testEnv) (live, archived []map[string]any) {
	t.Helper()
	data, err := env.settings.Load()
	if err != nil {
		t.Fatalf("读取设置失败: %v", err)
	}
	for _, raw := range core.RawArray(data, core.KeyAPIKeys) {
		obj := map[string]any{}
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("解析 api_keys 失败: %v", err)
		}
		live = append(live, obj)
	}
	for _, raw := range core.RawArray(data, core.KeyDeletedAPIKeys) {
		obj := map[string]any{}
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("解析 deleted_api_keys 失败: %v", err)
		}
		archived = append(archived, obj)
	}
	if _, ok := data[deletedAPIKeyIDsField]; ok {
		t.Fatalf("deleted_api_key_ids 是请求指令，不应落盘")
	}
	return live, archived
}

func idsOf(entries []map[string]any) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, asString(entry["id"]))
	}
	return out
}

// TestSettingsSaveDeleteOneRemovesOnlyThatKey 覆盖「删除一行」的核心回归：
// 只移除点名的 id，其余密钥必须原样保留，且不再写入归档列表。
func TestSettingsSaveDeleteOneRemovesOnlyThatKey(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)
	seedKeys(t, env)
	if err := env.settings.Merge(map[string]any{
		"deleted_api_keys": []map[string]any{{"id": "legacy", "name": "old"}},
	}); err != nil {
		t.Fatalf("写入历史归档测试数据失败: %v", err)
	}

	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"api_keys":[],"deleted_api_key_ids":["k2"]}`, authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/settings/save 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}

	live, archived := readKeys(t, env)
	if len(live) != 1 || asString(live[0]["id"]) != "k1" {
		t.Fatalf("只应保留 k1，实际 %v", idsOf(live))
	}
	if len(archived) != 0 {
		t.Fatalf("硬删除不应写入或保留归档记录，实际 %v", idsOf(archived))
	}
}

// TestSettingsSaveEditKeepsOtherKeysAndSecret 覆盖「改一行」：
// 不带 key 的编辑必须沿用已存密文，且不能把其它密钥一起丢掉。
func TestSettingsSaveEditKeepsOtherKeysAndSecret(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)
	seedKeys(t, env)

	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"api_keys":[{"id":"k1","name":"test-2","realm":"cn","enabled":false}],"deleted_api_key_ids":[]}`,
		authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/settings/save 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}

	live, archived := readKeys(t, env)
	if len(live) != 2 {
		t.Fatalf("编辑不应删除其它密钥，实际 %v", idsOf(live))
	}
	if len(archived) != 0 {
		t.Fatalf("编辑不应产生归档，实际 %v", idsOf(archived))
	}
	found := false
	for _, entry := range live {
		if asString(entry["id"]) != "k1" {
			continue
		}
		found = true
		if asString(entry["name"]) != "test-2" {
			t.Fatalf("name 应更新为 test-2，实际 %q", asString(entry["name"]))
		}
		if asString(entry["realm"]) != "cn" {
			t.Fatalf("realm 应更新为 cn，实际 %q", asString(entry["realm"]))
		}
		if asBool(entry["enabled"], true) {
			t.Fatalf("enabled 应更新为 false")
		}
		if asString(entry["key"]) != "sk-aaaaaaaaaaaa1cd3" {
			t.Fatalf("未提交的密文必须沿用，实际 %q", asString(entry["key"]))
		}
	}
	if !found {
		t.Fatalf("k1 丢失，实际 %v", idsOf(live))
	}
}

// TestSettingsSaveCreateMintsIDAndKeepsOthers 覆盖「新建一行」。
func TestSettingsSaveCreateMintsIDAndKeepsOthers(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)
	seedKeys(t, env)

	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"api_keys":[{"id":"","name":"new","key":"sk-newkey-0001","realm":"","enabled":true}],"deleted_api_key_ids":[]}`,
		authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/settings/save 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}

	live, archived := readKeys(t, env)
	if len(live) != 3 {
		t.Fatalf("新建后应有 3 条有效密钥，实际 %v", idsOf(live))
	}
	if len(archived) != 0 {
		t.Fatalf("新建不应产生归档，实际 %v", idsOf(archived))
	}
	created := live[len(live)-1]
	if asString(created["id"]) == "" {
		t.Fatalf("新建行必须铸出 id")
	}
	if asString(created["key"]) != "sk-newkey-0001" {
		t.Fatalf("新建行密文丢失，实际 %q", asString(created["key"]))
	}
}

// TestSettingsSaveLegacyReplaceSemantics 覆盖旧面板的替换语义：
// 不带 deleted_api_key_ids 时，提交列表里没有的密钥直接删除。
func TestSettingsSaveLegacyReplaceSemantics(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)
	seedKeys(t, env)

	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"api_keys":[{"id":"k1","name":"test","realm":"","enabled":true}]}`, authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/settings/save 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}

	live, archived := readKeys(t, env)
	if len(live) != 1 || asString(live[0]["id"]) != "k1" {
		t.Fatalf("替换语义下只应保留 k1，实际 %v", idsOf(live))
	}
	if len(archived) != 0 {
		t.Fatalf("硬删除不应写入归档列表，实际 %v", idsOf(archived))
	}
}

// TestSettingsSaveRejectsEmptyNewKey 确认空密文的新建行回 400，而不是落盘一条坏密钥。
func TestSettingsSaveRejectsEmptyNewKey(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)
	seedKeys(t, env)

	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"api_keys":[{"id":"","name":"bad","key":"","realm":"","enabled":true}],"deleted_api_key_ids":[]}`,
		authHeaders(token))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空密文应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}

	live, _ := readKeys(t, env)
	if len(live) != 2 {
		t.Fatalf("校验失败不应改动已存密钥，实际 %v", idsOf(live))
	}
}

// TestSettingsSaveConcurrencyLimitAndRealmAlias 验证并发上限在保存与读取间的完整回环，
// 以及 workbuddy-cn 别名归一为 cn。
func TestSettingsSaveConcurrencyLimitAndRealmAlias(t *testing.T) {
	env := newTestEnv(t, testDist())
	token := login(t, env.gateway)
	seedKeys(t, env)

	rec := serveJSON(env.gateway, http.MethodPost, "/settings/save",
		`{"api_keys":[{"id":"k1","name":"test","realm":"workbuddy-cn","concurrency_limit":5,"enabled":true}],"deleted_api_key_ids":[]}`,
		authHeaders(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("/settings/save 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}

	live, _ := readKeys(t, env)
	var savedK1 map[string]any
	for _, entry := range live {
		if asString(entry["id"]) == "k1" {
			savedK1 = entry
		}
	}
	if savedK1 == nil {
		t.Fatalf("k1 丢失")
	}
	if asString(savedK1["realm"]) != "cn" {
		t.Fatalf("realm 应归一为 cn，实际 %q", asString(savedK1["realm"]))
	}
	if got := asInt(savedK1["concurrency_limit"]); got != 5 {
		t.Fatalf("concurrency_limit 应落盘为 5，实际 %d (%#v)", got, savedK1["concurrency_limit"])
	}

	// GET /settings 应回显非零 concurrency_limit，且不回显 0。
	getRec := serveJSON(env.gateway, http.MethodGet, "/settings", "", authHeaders(token))
	if getRec.Code != http.StatusOK {
		t.Fatalf("/settings 应 200，实际 %d: %s", getRec.Code, getRec.Body.String())
	}
	var payload struct {
		APIKeys []map[string]any `json:"api_keys"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析 /settings 失败: %v", err)
	}
	for _, entry := range payload.APIKeys {
		switch asString(entry["id"]) {
		case "k1":
			if got := asInt(entry["concurrency_limit"]); got != 5 {
				t.Fatalf("GET /settings k1 concurrency_limit 应为 5，实际 %#v", entry["concurrency_limit"])
			}
		case "k2":
			if _, exists := entry["concurrency_limit"]; exists {
				t.Fatalf("GET /settings 未设置并发上限的密钥不应输出 concurrency_limit: %#v", entry)
			}
		}
	}
}
