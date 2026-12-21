package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func realmTestRequest(dp *DataPlane, method, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/realm", strings.NewReader(body))
	if token != "" {
		req.Header.Set(panelTokenHeader, token)
	}
	rec := httptest.NewRecorder()
	if !dp.Route(rec, req) {
		panic("DataPlane.Route 未接管 /realm")
	}
	return rec
}

func realmTestDecode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v (%s)", err, rec.Body.String())
	}
	return out
}

func realmTestOptions(t *testing.T, out map[string]any) []string {
	t.Helper()
	raw, ok := out["options"].([]any)
	if !ok {
		t.Fatalf("options 缺失或类型错误: %v", out["options"])
	}
	list := make([]string, 0, len(raw))
	for _, item := range raw {
		list = append(list, item.(string))
	}
	return list
}

// TestRealmGetOpenAndOptions 验证 GET /realm 与 Python 一致：无需面板令牌，
// 返回 {current, options}，未启用扩展通道时只有 intl/cn。
func TestRealmGetOpenAndOptions(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat")
	rec := realmTestRequest(dp, http.MethodGet, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", rec.Code)
	}
	out := realmTestDecode(t, rec)
	if out["current"] != "intl" {
		t.Fatalf("current = %v", out["current"])
	}
	if got := realmTestOptions(t, out); !reflect.DeepEqual(got, []string{"intl", "cn"}) {
		t.Fatalf("options = %v", got)
	}
}

// TestRealmPostRequiresPanel 验证 POST /realm 必须持面板会话（403）。
func TestRealmPostRequiresPanel(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat")
	rec := realmTestRequest(dp, http.MethodPost, `{"realm":"cn"}`, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "changing the upstream exit requires the panel session, not an API key") {
		t.Fatalf("错误消息不符: %s", rec.Body.String())
	}
}

// TestRealmPostPersistsAndMirrors 验证空账号池也能切换，落盘 active_realm.json
// 并镜像到 settings.json。
func TestRealmPostPersistsAndMirrors(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat")
	token := dp.sessions.Create()
	rec := realmTestRequest(dp, http.MethodPost, `{"realm":"cn"}`, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, body=%s", rec.Code, rec.Body.String())
	}
	out := realmTestDecode(t, rec)
	if out["ok"] != true || out["current"] != "cn" || out["persisted"] != true {
		t.Fatalf("响应不符: %v", out)
	}
	raw, err := os.ReadFile(filepath.Join(dp.cfg.AccountsDir, "active_realm.json"))
	if err != nil {
		t.Fatalf("active_realm.json 未落盘: %v", err)
	}
	var file map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("active_realm.json 不是 JSON: %v", err)
	}
	if file["realm"] != "cn" {
		t.Fatalf("active_realm.json realm = %v", file["realm"])
	}
	if _, ok := file["updated_at"]; !ok {
		t.Fatalf("active_realm.json 缺 updated_at: %s", raw)
	}
	if _, ok := file["updated_iso"]; !ok {
		t.Fatalf("active_realm.json 缺 updated_iso: %s", raw)
	}
	sraw, err := os.ReadFile(filepath.Join(dp.cfg.AccountsDir, "settings.json"))
	if err != nil {
		t.Fatalf("settings.json 未写入镜像: %v", err)
	}
	var settings map[string]any
	if err := json.Unmarshal(sraw, &settings); err != nil {
		t.Fatalf("settings.json 不是 JSON: %v", err)
	}
	if settings["active_realm"] != "cn" {
		t.Fatalf("settings.json active_realm = %v", settings["active_realm"])
	}
	got := realmTestDecode(t, realmTestRequest(dp, http.MethodGet, "", ""))
	if got["current"] != "cn" {
		t.Fatalf("读回 current = %v", got["current"])
	}
}

// TestRealmPostValidation 验证非法 realm 的 400 错误文案（与 Python 一致）。
func TestRealmPostValidation(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat")
	token := dp.sessions.Create()
	for _, body := range []string{`{"realm":"bogus"}`, `{"realm":"CN"}`, `{}`} {
		rec := realmTestRequest(dp, http.MethodPost, body, token)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s 状态码 = %d", body, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "realm must be intl, cn, codearts, quwork, doubaowork, trae or auto") {
			t.Fatalf("%s 错误消息不符: %s", body, rec.Body.String())
		}
	}
}

// TestRealmSelectableFollowsChannelEnabled 验证扩展通道仅在启用后出现在
// options 里，未启用时 POST 返回 400。
func TestRealmSelectableFollowsChannelEnabled(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat")
	token := dp.sessions.Create()
	rec := realmTestRequest(dp, http.MethodPost, `{"realm":"codearts"}`, token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未启用 codearts 应 400，得到 %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "codearts realm is not configured; enable it in settings first") {
		t.Fatalf("错误消息不符: %s", rec.Body.String())
	}

	settingsPath := filepath.Join(dp.cfg.AccountsDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"codearts":{"enabled":true},"quwork":{"enabled":true},"trae":{"enabled":true}}`), 0o600); err != nil {
		t.Fatalf("写 settings.json 失败: %v", err)
	}
	out := realmTestDecode(t, realmTestRequest(dp, http.MethodGet, "", ""))
	if got := realmTestOptions(t, out); !reflect.DeepEqual(got, []string{"intl", "cn", "codearts", "quwork", "trae"}) {
		t.Fatalf("启用后 options = %v", got)
	}
	rec = realmTestRequest(dp, http.MethodPost, `{"realm":"trae"}`, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("已启用 trae 应 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
}

// TestRealmStaleRealmConvergesToIntl 验证持久化的出口已经不可用时 GET 收敛回 intl。
func TestRealmStaleRealmConvergesToIntl(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat")
	path := filepath.Join(dp.cfg.AccountsDir, "active_realm.json")
	if err := os.WriteFile(path, []byte(`{"realm":"trae"}`), 0o600); err != nil {
		t.Fatalf("写 active_realm.json 失败: %v", err)
	}
	out := realmTestDecode(t, realmTestRequest(dp, http.MethodGet, "", ""))
	if out["current"] != "intl" {
		t.Fatalf("current = %v", out["current"])
	}
	raw, err := os.ReadFile(path) //nolint:gosec // 测试读取自己刚写入的临时文件
	if err != nil {
		t.Fatalf("读回 active_realm.json 失败: %v", err)
	}
	var file map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("active_realm.json 不是 JSON: %v", err)
	}
	if file["realm"] != "intl" {
		t.Fatalf("收敛未落盘: %s", raw)
	}
}

// TestRealmSettingsMirrorFallback 验证 active_realm.json 缺失时能读 settings.json 镜像。
func TestRealmSettingsMirrorFallback(t *testing.T) {
	dp := newTestPlane(t, "http://127.0.0.1:1/chat")
	settingsPath := filepath.Join(dp.cfg.AccountsDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"active_realm":"cn"}`), 0o600); err != nil {
		t.Fatalf("写 settings.json 失败: %v", err)
	}
	out := realmTestDecode(t, realmTestRequest(dp, http.MethodGet, "", ""))
	if out["current"] != "cn" {
		t.Fatalf("镜像兜底 current = %v", out["current"])
	}
}
