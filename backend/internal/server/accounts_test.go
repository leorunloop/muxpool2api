package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"muxpool2api/backend/internal/core"
)

// newAccountsPlane 构造带面板会话的账号控制面测试环境。
func newAccountsPlane(t *testing.T, docs ...string) (*DataPlane, string) {
	t.Helper()
	dp := newTestPlane(t, "", docs...)
	token := dp.sessions.Create()
	if token == "" {
		t.Fatal("创建面板会话失败")
	}
	return dp, token
}

// accountsCall 发出一次走完整 dispatch 的请求。
func accountsCall(t *testing.T, dp *DataPlane, token, method, path string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	switch v := payload.(type) {
	case nil:
	case string:
		body = strings.NewReader(v)
	case []byte:
		body = bytes.NewReader(v)
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("编码请求体失败: %v", err)
		}
		body = bytes.NewReader(encoded)
	}
	req := httptest.NewRequest(method, path, body)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(panelTokenHeader, token)
	}
	rr := httptest.NewRecorder()
	dp.dispatch(rr, req)
	return rr
}

// expectAccountsStatus 断言 HTTP 状态码并带出响应体便于排查。
func expectAccountsStatus(t *testing.T, rr *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rr.Code != want {
		t.Fatalf("状态码 = %d，期望 %d，响应体: %s", rr.Code, want, rr.Body.String())
	}
}

// decodeAccountsBody 解出 JSON 响应。
func decodeAccountsBody(t *testing.T, rr *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.Unmarshal(rr.Body.Bytes(), dst); err != nil {
		t.Fatalf("解析响应 JSON 失败: %v，响应体: %s", err, rr.Body.String())
	}
}

// accountsListBody 是 GET /accounts 的响应。
type accountsListBody struct {
	Accounts []map[string]any `json:"accounts"`
	Realm    string           `json:"realm"`
	Count    int              `json:"count"`
}

// TestAccountListMasksSecrets 验证 GET /accounts 的脱敏与派生字段。
func TestAccountListMasksSecrets(t *testing.T) {
	raw := `{"uid":"acc-secret","nickname":"被测试账号","realm":"intl","product":"workbuddy",` +
		`"accessToken":"abcdef1234567890","refreshToken":"ghijkl123456",` +
		`"proxy":"http://alice:pa55word@127.0.0.1:8080","enabled":true,"weight":77,"note":"hello"}`
	dp, token := newAccountsPlane(t, raw)

	rr := accountsCall(t, dp, token, http.MethodGet, "/accounts", nil)
	expectAccountsStatus(t, rr, http.StatusOK)
	var body accountsListBody
	decodeAccountsBody(t, rr, &body)
	if body.Count != 1 || len(body.Accounts) != 1 {
		t.Fatalf("count=%d len=%d，期望均为 1", body.Count, len(body.Accounts))
	}
	if body.Realm != dp.activeRealm() {
		t.Fatalf("realm=%q，期望 activeRealm=%q", body.Realm, dp.activeRealm())
	}
	account := body.Accounts[0]
	if account["uid"] != "acc-secret" || account["nickname"] != "被测试账号" {
		t.Fatalf("身份字段不正确: %#v", account)
	}
	// 面板只需知道「有没有 refresh token」与统一凭证掩码；明文 token 前缀字段已移除。
	for _, field := range []string{"accessToken", "refreshToken"} {
		if _, ok := account[field]; ok {
			t.Fatalf("GET /accounts 不应暴露 %s 字段: %#v", field, account)
		}
	}
	if _, ok := account["credentialMask"]; !ok || account["hasRefreshToken"] != true {
		t.Fatalf("凭证掩码/刷新标记不正确: mask=%v hasRefreshToken=%v", account["credentialMask"], account["hasRefreshToken"])
	}
	if account["proxy"] != "http://***:***@127.0.0.1:8080" {
		t.Fatalf("proxy=%v，userinfo 未按规则脱敏", account["proxy"])
	}
	for _, secret := range []string{"abcdef1234567890", "ghijkl123456", "alice:pa55word@"} {
		if strings.Contains(rr.Body.String(), secret) {
			t.Fatalf("响应泄漏了敏感值 %q: %s", secret, rr.Body.String())
		}
	}
	for _, field := range []string{"expiresIn", "expired", "cooling", "restricted"} {
		if _, ok := account[field]; !ok {
			t.Fatalf("缺少派生字段 %q: %#v", field, account)
		}
	}
	if account["expiresIn"] != nil || account["expired"] != false ||
		account["cooling"] != false || account["restricted"] != false {
		t.Fatalf("未过期账号的派生字段不正确: %#v", account)
	}
	if account["weight"] != float64(77) {
		t.Fatalf("weight=%v，期望 77", account["weight"])
	}
}

// TestAccountSetWeightNoteBoundaries 验证 set 的边界值校验和落盘。
func TestAccountSetWeightNoteBoundaries(t *testing.T) {
	dp, token := newAccountsPlane(t, testAccount("u1", "tok-secret-1"))
	original := dp.pool.Get("u1")
	if original == nil {
		t.Fatal("测试账号未加载")
	}
	originalWeight := original.Weight
	originalNote := original.Note

	invalid := []struct {
		name string
		body map[string]any
	}{
		{"weight zero", map[string]any{"uid": "u1", "weight": 0}},
		{"weight above max", map[string]any{"uid": "u1", "weight": 101}},
		{"weight fractional", map[string]any{"uid": "u1", "weight": 50.5}},
		{"note 201 ascii", map[string]any{"uid": "u1", "note": strings.Repeat("a", 201)}},
		{"note 201 unicode", map[string]any{"uid": "u1", "note": strings.Repeat("界", 201)}},
		{"group 65", map[string]any{"uid": "u1", "group": strings.Repeat("组", 65)}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/set", tc.body)
			expectAccountsStatus(t, rr, http.StatusBadRequest)
			got := dp.pool.Get("u1")
			if got.Weight != originalWeight || got.Note != originalNote {
				t.Fatalf("400 响应后账号被修改: weight=%d note=%q", got.Weight, got.Note)
			}
		})
	}

	// 两个上边界正好合法。
	note200 := strings.Repeat("界", 200)
	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/set", map[string]any{
		"uid": "u1", "weight": 100, "note": note200, "group": strings.Repeat("组", 64),
	})
	expectAccountsStatus(t, rr, http.StatusOK)
	acc := dp.pool.Get("u1")
	if acc.Weight != 100 || acc.Note != note200 {
		t.Fatalf("合法边界未生效: weight=%d noteRunes=%d", acc.Weight, utf8.RuneCountInString(acc.Note))
	}
	var okBody struct {
		Account map[string]any `json:"account"`
	}
	decodeAccountsBody(t, rr, &okBody)
	if okBody.Account["weight"] != float64(100) || okBody.Account["note"] != note200 {
		t.Fatalf("set 响应不是更新后的公共视图: %#v", okBody.Account)
	}

	// 下边界 1 也合法，并清空备注。
	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/set", map[string]any{
		"uid": "u1", "weight": 1, "note": "",
	})
	expectAccountsStatus(t, rr, http.StatusOK)
	if got := dp.pool.Get("u1"); got.Weight != 1 || got.Note != "" {
		t.Fatalf("下边界未生效: weight=%d note=%q", got.Weight, got.Note)
	}

	reloaded := core.NewPool(dp.cfg.AccountsDir)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("重新加载账号池失败: %v", err)
	}
	if got := reloaded.Get("u1"); got == nil || got.Weight != 1 || got.Note != "" {
		t.Fatalf("修改未持久化: %#v", got)
	}
}

// TestAccountSetByNicknameAndUnknownFieldsIgnored 验证昵称定位、归一化与未知字段。
func TestAccountSetByNicknameAndUnknownFieldsIgnored(t *testing.T) {
	raw := `{"uid":"u1","nickname":"nick-u1","realm":"intl","accessToken":"tok-secret-123",` +
		`"refreshToken":"rt-secret-456","enabled":false,"tasksEnabled":false,"weight":7,"note":"old","group":"old"}`
	dp, token := newAccountsPlane(t, raw)
	dp.pool.Get("u1").SetLastError("旧错误")

	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/set", map[string]any{
		"nickname":       "nick-u1",
		"enabled":        true,
		"note":           "按昵称更新",
		"group":          "ops",
		"disabledModels": []string{" GPT-5 ", "gpt-5", "DeepSeek-V4"},
		"accessToken":    "injected-token",
		"refreshToken":   "injected-refresh",
		"unknownField":   map[string]any{"x": 1},
	})
	expectAccountsStatus(t, rr, http.StatusOK)
	acc := dp.pool.Get("u1")
	if acc.Note != "按昵称更新" || acc.Group != "ops" {
		t.Fatalf("昵称定位或字段更新失败: note=%q group=%q", acc.Note, acc.Group)
	}
	if !acc.Enabled || !acc.TasksEnabled {
		t.Fatalf("enabled=true 应同步启用 tasksEnabled: enabled=%v tasks=%v", acc.Enabled, acc.TasksEnabled)
	}
	if acc.LastError() != "" {
		t.Fatalf("启用账号应清除旧错误，实际为 %q", acc.LastError())
	}
	wantModels := []string{"gpt-5", "deepseek-v4"}
	if !reflect.DeepEqual(acc.DisabledModels, wantModels) {
		t.Fatalf("disabledModels=%#v，期望归一为 %#v", acc.DisabledModels, wantModels)
	}
	if acc.AccessToken != "tok-secret-123" || acc.RefreshToken != "rt-secret-456" {
		t.Fatalf("未知字段不应改写凭证: access=%q refresh=%q", acc.AccessToken, acc.RefreshToken)
	}
	for _, leaked := range []string{"injected-token", "injected-refresh", "tok-secret-123"} {
		if strings.Contains(rr.Body.String(), leaked) {
			t.Fatalf("响应泄漏了凭据/注入值 %q", leaked)
		}
	}
	if strings.Contains(rr.Body.String(), `"unknownField"`) {
		t.Fatalf("未知字段不应进入响应: %s", rr.Body.String())
	}
}

// TestAccountSetAllBulk 验证 set-all 的 uids 与 all 两种批量方式。
func TestAccountSetAllBulk(t *testing.T) {
	dp, token := newAccountsPlane(t,
		testAccount("u1", "tok-1"),
		testAccount("u2", "tok-2"),
		testAccount("u3", "tok-3"),
	)
	for i, uid := range []string{"u1", "u2", "u3"} {
		acc := dp.pool.Get(uid)
		if acc == nil {
			t.Fatalf("测试账号 %s 未加载", uid)
		}
		acc.Weight = (i + 1) * 10
		// 走池的保存入口，保证后续重载读到的也是这个值。
		if err := dp.pool.Save(acc); err != nil {
			t.Fatalf("准备权重失败: %v", err)
		}
	}

	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/set-all", map[string]any{
		"uids":  []string{"u1", "u2", "u1"},
		"patch": map[string]any{"weight": 55, "note": "批量", "group": "team-a", "disabledModels": []string{"M1"}},
	})
	expectAccountsStatus(t, rr, http.StatusOK)
	var bulk struct {
		OK       bool             `json:"ok"`
		Count    int              `json:"count"`
		Updated  []string         `json:"updated"`
		Accounts []map[string]any `json:"accounts"`
	}
	decodeAccountsBody(t, rr, &bulk)
	if !bulk.OK || bulk.Count != 2 || len(bulk.Accounts) != 2 || !reflect.DeepEqual(bulk.Updated, []string{"u1", "u2"}) {
		t.Fatalf("批量更新的响应不正确: %+v", bulk)
	}
	if got := dp.pool.Get("u1"); got.Weight != 55 || got.Note != "批量" || got.Group != "team-a" ||
		!reflect.DeepEqual(got.DisabledModels, []string{"m1"}) {
		t.Fatalf("u1 未应用补丁: %+v", got)
	}
	if got := dp.pool.Get("u2"); got.Weight != 55 || got.Note != "批量" {
		t.Fatalf("u2 未应用补丁: %+v", got)
	}
	if got := dp.pool.Get("u3"); got.Weight != 30 || got.Note != "" {
		t.Fatalf("未选中的 u3 被误改: weight=%d note=%q", got.Weight, got.Note)
	}

	reloaded := core.NewPool(dp.cfg.AccountsDir)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("重新加载账号池失败: %v", err)
	}
	if got := reloaded.Get("u2"); got == nil || got.Weight != 55 || got.Note != "批量" {
		t.Fatalf("批量修改未持久化: %#v", got)
	}

	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/set-all", map[string]any{
		"all":   true,
		"patch": map[string]any{"enabled": false},
	})
	expectAccountsStatus(t, rr, http.StatusOK)
	decodeAccountsBody(t, rr, &bulk)
	if bulk.Count != 3 || len(bulk.Accounts) != 3 {
		t.Fatalf("all=true 应更新 3 个账号，实际 count=%d", bulk.Count)
	}
	for _, uid := range []string{"u1", "u2", "u3"} {
		if got := dp.pool.Get(uid); got.Enabled || got.TasksEnabled {
			t.Fatalf("%s 未停用: enabled=%v tasks=%v", uid, got.Enabled, got.TasksEnabled)
		}
	}
}

// TestAccountDeleteMissing 验证删除成功和不存在时的 404。
func TestAccountDeleteMissing(t *testing.T) {
	dp, token := newAccountsPlane(t, testAccount("u1", "tok-1"), testAccount("u2", "tok-2"))

	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/delete", map[string]any{"uid": "missing"})
	expectAccountsStatus(t, rr, http.StatusNotFound)

	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/delete", map[string]any{"uid": "u1"})
	expectAccountsStatus(t, rr, http.StatusOK)
	var deleted struct {
		OK      bool   `json:"ok"`
		Removed string `json:"removed"`
	}
	decodeAccountsBody(t, rr, &deleted)
	if !deleted.OK || deleted.Removed != "u1" {
		t.Fatalf("删除响应=%+v，期望 ok=true removed=u1", deleted)
	}
	if dp.pool.Get("u1") != nil {
		t.Fatal("删除后账号仍在池中")
	}

	// 也支持按昵称删除。
	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/delete", map[string]any{"nickname": "nick-u2"})
	expectAccountsStatus(t, rr, http.StatusOK)
	decodeAccountsBody(t, rr, &deleted)
	if deleted.Removed != "u2" || dp.pool.Len() != 0 {
		t.Fatalf("按昵称删除失败: %+v len=%d", deleted, dp.pool.Len())
	}
	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/delete", map[string]any{"uid": "u1"})
	expectAccountsStatus(t, rr, http.StatusNotFound)
}

// TestAccountProductInvalid 验证产品切换的合法与非法值。
func TestAccountProductInvalid(t *testing.T) {
	dp, token := newAccountsPlane(t, testAccount("u1", "tok-1"))

	for _, product := range []string{"gemini", "", "WORKBUDDY-PRO"} {
		rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/product", map[string]any{"uid": "u1", "product": product})
		expectAccountsStatus(t, rr, http.StatusBadRequest)
		if got := dp.pool.Get("u1"); got.Product != "workbuddy" {
			t.Fatalf("非法 product=%q 改动了账号: %q", product, got.Product)
		}
	}

	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/product", map[string]any{"uid": "u1", "product": "vscode"})
	expectAccountsStatus(t, rr, http.StatusOK)
	var out struct {
		OK      bool           `json:"ok"`
		Product string         `json:"product"`
		Account map[string]any `json:"account"`
		UID     string         `json:"uid"`
	}
	decodeAccountsBody(t, rr, &out)
	if !out.OK || out.UID != "u1" || out.Product != "vscode" || out.Account["product"] != "vscode" {
		t.Fatalf("product=vscode 响应不正确: %+v", out)
	}
	if got := dp.pool.Get("u1"); got.Product != "vscode" {
		t.Fatalf("vscode 未生效: %q", got.Product)
	}

	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/product", map[string]any{"nickname": "nick-u1", "product": "cli"})
	expectAccountsStatus(t, rr, http.StatusOK)
	if got := dp.pool.Get("u1"); got.Product != "cli" {
		t.Fatalf("cli 未生效: %q", got.Product)
	}
	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/product", map[string]any{"uid": "u1", "product": "workbuddy"})
	expectAccountsStatus(t, rr, http.StatusOK)
	if got := dp.pool.Get("u1"); got.Product != "workbuddy" {
		t.Fatalf("workbuddy 未生效: %q", got.Product)
	}
}

// TestAccountRefreshStaticKeyNotRefreshed 验证静态 Key 不会被刷新。
func TestAccountRefreshStaticKeyNotRefreshed(t *testing.T) {
	dp, token := newAccountsPlane(t)
	acc := core.NewAPIKeyAccount("apikey-static", "ck_refresh.secret", "静态 Key 账号")
	acc.Realm = core.RealmCN
	if err := dp.pool.Add(acc); err != nil {
		t.Fatalf("添加静态 Key 账号失败: %v", err)
	}

	var out struct {
		OK        bool                `json:"ok"`
		Refreshed []string            `json:"refreshed"`
		Failed    []map[string]string `json:"failed"`
		Skipped   []map[string]string `json:"skipped"`
	}
	for _, payload := range []map[string]any{{"uid": "apikey-static"}, {"all": true}} {
		rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/refresh", payload)
		expectAccountsStatus(t, rr, http.StatusOK)
		decodeAccountsBody(t, rr, &out)
		if !out.OK {
			t.Fatalf("refresh ok=false: %s", rr.Body.String())
		}
		if len(out.Refreshed) != 0 || len(out.Failed) != 0 {
			t.Fatalf("静态 Key 不应进入 refreshed/failed: %s", rr.Body.String())
		}
		if len(out.Skipped) != 1 || out.Skipped[0]["uid"] != "apikey-static" {
			t.Fatalf("静态 Key 应列入 skipped: %s", rr.Body.String())
		}
	}
	if got := dp.pool.Get("apikey-static"); got == nil || got.AccessToken != "ck_refresh.secret" || got.ExpiresAt != 0 {
		t.Fatalf("刷新改动了静态 Key 账号: %#v", got)
	}

	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/refresh", map[string]any{"uid": "missing"})
	expectAccountsStatus(t, rr, http.StatusNotFound)
}

// TestAccountImportSkipsDuplicates 验证 accounts 数组和 json 字符串两种导入方式。
func TestAccountImportSkipsDuplicates(t *testing.T) {
	dp, token := newAccountsPlane(t, testAccount("u1", "token-original"))
	payload := map[string]any{"accounts": []map[string]any{
		{"uid": "u1", "nickname": "重复账号", "realm": "intl", "accessToken": "token-replacement", "enabled": true},
		{"uid": "u2", "nickname": "导入账号", "realm": "intl", "accessToken": "token-u2", "enabled": true, "weight": 50},
	}}
	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/import", payload)
	expectAccountsStatus(t, rr, http.StatusOK)
	var out struct {
		OK      bool             `json:"ok"`
		Added   int              `json:"added"`
		Skipped []map[string]any `json:"skipped"`
		Invalid []map[string]any `json:"invalid"`
	}
	decodeAccountsBody(t, rr, &out)
	if !out.OK || out.Added != 1 || len(out.Skipped) != 1 || len(out.Invalid) != 0 {
		t.Fatalf("导入结果不正确: %s", rr.Body.String())
	}
	if out.Skipped[0]["uid"] != "u1" || out.Skipped[0]["reason"] != "already exists" {
		t.Fatalf("重复 uid 的 skipped 条目不正确: %#v", out.Skipped[0])
	}
	if got := dp.pool.Get("u1"); got == nil || got.AccessToken != "token-original" {
		t.Fatalf("重复 uid 不应覆盖原账号: %#v", got)
	}
	if got := dp.pool.Get("u2"); got == nil || got.Weight != 50 || got.Nickname != "导入账号" {
		t.Fatalf("新账号导入失败: %#v", got)
	}

	doc := `{"format":"workbuddy-accounts","version":1,"accounts":[` +
		`{"uid":"u2","accessToken":"again"},` +
		`{"uid":"u3","nickname":"json 导入","realm":"cn","accessToken":"token-u3","enabled":true}]}`
	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/import", map[string]any{"json": doc})
	expectAccountsStatus(t, rr, http.StatusOK)
	decodeAccountsBody(t, rr, &out)
	if out.Added != 1 || len(out.Skipped) != 1 || out.Skipped[0]["uid"] != "u2" {
		t.Fatalf("json 字符串导入结果不正确: %s", rr.Body.String())
	}
	if dp.pool.Len() != 3 {
		t.Fatalf("导入后 pool.Len()=%d，期望 3", dp.pool.Len())
	}

	reloaded := core.NewPool(dp.cfg.AccountsDir)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("重新加载账号池失败: %v", err)
	}
	if got := reloaded.Get("u3"); got == nil || got.AccessToken != "token-u3" || got.Realm != "cn" {
		t.Fatalf("导入账号未落盘: %#v", got)
	}
}

// TestAccountAddAPIKeyPrefixValidation 验证 add-api-key 的前缀校验和默认值。
func TestAccountAddAPIKeyPrefixValidation(t *testing.T) {
	dp, token := newAccountsPlane(t)

	for _, badKey := range []string{"", "sk_live_abc.def", "a-normal-token", "ck-123.abc"} {
		rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/add-api-key",
			map[string]any{"key": badKey, "nickname": "不应创建"})
		expectAccountsStatus(t, rr, http.StatusBadRequest)
	}
	if dp.pool.Len() != 0 {
		t.Fatalf("非法 key 不应创建账号，pool.Len()=%d", dp.pool.Len())
	}

	key := "ck_keyabc123.secretpayload"
	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/add-api-key",
		map[string]any{"key": key, "realm": "", "nickname": "静态账号"})
	expectAccountsStatus(t, rr, http.StatusOK)
	var out struct {
		OK       bool           `json:"ok"`
		UID      string         `json:"uid"`
		Nickname string         `json:"nickname"`
		Updated  bool           `json:"updated"`
		Account  map[string]any `json:"account"`
	}
	decodeAccountsBody(t, rr, &out)
	if !out.OK || out.UID != "apikey-keyabc123" || out.Updated {
		t.Fatalf("add-api-key 响应不正确: %s", rr.Body.String())
	}
	if out.Nickname != "静态账号" || out.Account["uid"] != out.UID {
		t.Fatalf("昵称或 uid 返回不正确: %+v", out)
	}
	if out.Account["source"] != "api-key" || out.Account["realm"] != "cn" ||
		out.Account["enabled"] != true || out.Account["expiresAt"] != float64(0) {
		t.Fatalf("静态 Key 默认字段不正确: %#v", out.Account)
	}
	if _, ok := out.Account["accessToken"]; ok {
		t.Fatalf("add-api-key 响应不应暴露 accessToken 字段: %#v", out.Account)
	}
	if out.Account["credentialMask"] != "ck_keyabc123.***" {
		t.Fatalf("静态 Key 脱敏不正确: mask=%v", out.Account["credentialMask"])
	}
	if strings.Contains(rr.Body.String(), "secretpayload") {
		t.Fatalf("响应泄漏了完整 key: %s", rr.Body.String())
	}
	acc := dp.pool.Get(out.UID)
	if acc == nil {
		t.Fatal("add-api-key 后账号不在池中")
	}
	if acc.AccessToken != key || acc.Source != core.SourceAPIKey || acc.Realm != core.RealmCN ||
		!acc.Enabled || acc.ExpiresAt != 0 || acc.TasksEnabled {
		t.Fatalf("静态 Key 账号字段不正确: source=%q realm=%q enabled=%v tasks=%v expires=%d token=%q",
			acc.Source, acc.Realm, acc.Enabled, acc.TasksEnabled, acc.ExpiresAt, acc.AccessToken)
	}

	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/add-api-key",
		map[string]any{"key": "pt_keyxyz.secret", "realm": "intl", "nickname": "pt 静态账号"})
	expectAccountsStatus(t, rr, http.StatusOK)
	decodeAccountsBody(t, rr, &out)
	if out.UID != "apikey-keyxyz" {
		t.Fatalf("pt_ key 的 uid=%q，期望 apikey-keyxyz", out.UID)
	}
	if got := dp.pool.Get(out.UID); got == nil || got.Realm != core.RealmIntl || got.AccessToken != "pt_keyxyz.secret" {
		t.Fatalf("pt_ key 账号字段不正确: %#v", got)
	}
}

// TestAccountRoutesRequirePanelSession 验证 10 个入口都先做面板会话校验。
func TestAccountRoutesRequirePanelSession(t *testing.T) {
	dp, token := newAccountsPlane(t, testAccount("u1", "tok-1"))
	routes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/accounts"},
		{http.MethodGet, "/accounts/export"},
		{http.MethodPost, "/accounts/set"},
		{http.MethodPost, "/accounts/set-all"},
		{http.MethodPost, "/accounts/product"},
		{http.MethodPost, "/accounts/delete"},
		{http.MethodPost, "/accounts/refresh"},
		{http.MethodPost, "/accounts/test"},
		{http.MethodPost, "/accounts/import"},
		{http.MethodPost, "/accounts/add-api-key"},
	}
	for _, route := range routes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			rr := accountsCall(t, dp, "", route.method, route.path, map[string]any{})
			expectAccountsStatus(t, rr, http.StatusUnauthorized)
		})
	}

	rr := accountsCall(t, dp, "definitely-not-a-session", http.MethodGet, "/accounts", nil)
	expectAccountsStatus(t, rr, http.StatusUnauthorized)

	// 同一环境下带有效会话应能通过，证明 401 不是其他错误造成的。
	rr = accountsCall(t, dp, token, http.MethodGet, "/accounts", nil)
	expectAccountsStatus(t, rr, http.StatusOK)
}

// TestAccountTestProbeRedactsSecrets 验证最小流式会话探测的请求、SSE 解析、错误透出与脱敏。
func TestAccountTestProbeRedactsSecrets(t *testing.T) {
	const secret = "tok-secret-probe-123456"
	var mu sync.Mutex
	var gotModel string
	var gotMaxTokens float64
	var gotStream bool
	var gotFirstRole string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		model, _ := payload["model"].(string)
		switch model {
		case "bad":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprintf(w, "upstream rejected %s", secret)
			return
		case "empty":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\ndata: [DONE]\n\n"))
			return
		case "embedded-err":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"code\":11128,\"msg\":\"first message is not system prompt\"}\n\n"))
			return
		}
		mu.Lock()
		gotModel = model
		if value, ok := payload["max_tokens"].(float64); ok {
			gotMaxTokens = value
		}
		gotStream, _ = payload["stream"].(bool)
		if msgs, ok := payload["messages"].([]any); ok && len(msgs) > 0 {
			if first, ok := msgs[0].(map[string]any); ok {
				gotFirstRole, _ = first["role"].(string)
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	dp := newTestPlane(t, srv.URL+"/chat", testAccount("u1", secret))
	token := dp.sessions.Create()
	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/test",
		map[string]any{"uid": "u1", "model": "probe-model"})
	expectAccountsStatus(t, rr, http.StatusOK)
	var result accountProbeResult
	decodeAccountsBody(t, rr, &result)
	if !result.OK || result.Status != http.StatusOK || result.Error != "" || result.LatencyMs < 0 || result.Reply != "OK" {
		t.Fatalf("成功探测的结果不正确: %+v body=%s", result, rr.Body.String())
	}
	if !strings.Contains(result.Message, "对话测试通过") || !strings.Contains(result.Message, "OK") {
		t.Fatalf("成功探测 message 缺少关键信息: %q", result.Message)
	}
	if strings.Contains(rr.Body.String(), secret) {
		t.Fatalf("探测响应泄漏了 token: %s", rr.Body.String())
	}
	mu.Lock()
	seenModel, seenMax, seenStream, seenFirstRole := gotModel, gotMaxTokens, gotStream, gotFirstRole
	mu.Unlock()
	if seenModel != "probe-model" || seenMax != 16 || !seenStream || seenFirstRole != "system" {
		t.Fatalf("上游收到的最小会话请求不正确: model=%q max_tokens=%v stream=%v firstRole=%q",
			seenModel, seenMax, seenStream, seenFirstRole)
	}

	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/test",
		map[string]any{"uid": "u1", "model": "bad"})
	expectAccountsStatus(t, rr, http.StatusOK)
	result = accountProbeResult{}
	decodeAccountsBody(t, rr, &result)
	if result.OK || result.Status != http.StatusInternalServerError {
		t.Fatalf("上游 500 应返回 ok=false status=500: %+v", result)
	}
	if !strings.Contains(result.Error, "upstream rejected ***") || strings.Contains(result.Error, secret) {
		t.Fatalf("错误信息未正确脱敏: %q", result.Error)
	}
	if strings.Contains(rr.Body.String(), secret) {
		t.Fatalf("失败探测响应泄漏了 token: %s", rr.Body.String())
	}

	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/test",
		map[string]any{"uid": "u1", "model": "empty"})
	expectAccountsStatus(t, rr, http.StatusOK)
	result = accountProbeResult{}
	decodeAccountsBody(t, rr, &result)
	if result.OK || !strings.Contains(result.Error, "空回复") {
		t.Fatalf("空流应返回 ok=false 并提示空回复: %+v", result)
	}

	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/test",
		map[string]any{"uid": "u1", "model": "embedded-err"})
	expectAccountsStatus(t, rr, http.StatusOK)
	result = accountProbeResult{}
	decodeAccountsBody(t, rr, &result)
	if result.OK || !strings.Contains(result.Error, "11128") {
		t.Fatalf("SSE 内嵌业务错误应返回 ok=false 并透出错误码: %+v", result)
	}
}

// TestAccountTestDoesNotFallbackToModels 验证 chat 探测 404 时不再静默回退到 GET /v1/models。
func TestAccountTestDoesNotFallbackToModels(t *testing.T) {
	const secret = "tok-secret-fallback-987654"
	var modelsHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			modelsHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[]}`))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`chat probe is not available`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dp := newTestPlane(t, srv.URL, testAccount("u1", secret))
	token := dp.sessions.Create()
	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/test",
		map[string]any{"uid": "u1", "model": "any-model"})
	expectAccountsStatus(t, rr, http.StatusOK)
	var result accountProbeResult
	decodeAccountsBody(t, rr, &result)
	if result.OK || result.Status != http.StatusNotFound || !strings.Contains(result.Error, "404") {
		t.Fatalf("对话接口 404 应直接返回失败错误: %+v body=%s", result, rr.Body.String())
	}
	if modelsHits.Load() != 0 {
		t.Fatalf("GET /v1/models 命中 %d 次，期望 0 次（禁止假阳性回退）", modelsHits.Load())
	}
	if strings.Contains(rr.Body.String(), secret) {
		t.Fatalf("探测响应泄漏了 token: %s", rr.Body.String())
	}
}

// TestAccountsExportSecretsFilter 验证导出文档形状、realm 过滤和密钥开关。
func TestAccountsExportSecretsFilter(t *testing.T) {
	u1 := `{"uid":"u1","nickname":"导出账号 1","realm":"intl","accessToken":"token-u1-full",` +
		`"refreshToken":"refresh-u1-full","enabled":true,"product":"workbuddy"}`
	u2 := `{"uid":"u2","nickname":"导出账号 2","realm":"cn","accessToken":"token-u2-full",` +
		`"refreshToken":"refresh-u2-full","enabled":true,"product":"workbuddy"}`
	dp, token := newAccountsPlane(t, u1, u2)

	var doc struct {
		Format     string           `json:"format"`
		Version    int              `json:"version"`
		ExportedAt string           `json:"exportedAt"`
		Count      int              `json:"count"`
		Accounts   []map[string]any `json:"accounts"`
	}
	rr := accountsCall(t, dp, token, http.MethodGet, "/accounts/export", nil)
	expectAccountsStatus(t, rr, http.StatusOK)
	decodeAccountsBody(t, rr, &doc)
	if doc.Format != "workbuddy-accounts" || doc.Version != 1 || doc.ExportedAt == "" ||
		doc.Count != 2 || len(doc.Accounts) != 2 {
		t.Fatalf("导出文档头字段不正确: %+v", doc)
	}
	var exportedU1 map[string]any
	for _, row := range doc.Accounts {
		if row["uid"] == "u1" {
			exportedU1 = row
		}
	}
	if exportedU1 == nil || exportedU1["accessToken"] != "token-u1-full" ||
		exportedU1["refreshToken"] != "refresh-u1-full" {
		t.Fatalf("默认导出应包含两份完整凭证供再导入: %#v", exportedU1)
	}

	rr = accountsCall(t, dp, token, http.MethodGet, "/accounts/export?realm=intl", nil)
	expectAccountsStatus(t, rr, http.StatusOK)
	doc = struct {
		Format     string           `json:"format"`
		Version    int              `json:"version"`
		ExportedAt string           `json:"exportedAt"`
		Count      int              `json:"count"`
		Accounts   []map[string]any `json:"accounts"`
	}{}
	decodeAccountsBody(t, rr, &doc)
	if doc.Count != 1 || len(doc.Accounts) != 1 || doc.Accounts[0]["uid"] != "u1" {
		t.Fatalf("realm=intl 导出过滤不正确: %s", rr.Body.String())
	}

	rr = accountsCall(t, dp, token, http.MethodGet, "/accounts/export?secrets=0", nil)
	expectAccountsStatus(t, rr, http.StatusOK)
	var withoutSecrets struct {
		Accounts []map[string]json.RawMessage `json:"accounts"`
	}
	decodeAccountsBody(t, rr, &withoutSecrets)
	if len(withoutSecrets.Accounts) != 2 {
		t.Fatalf("secrets=0 导出账号数=%d，期望 2", len(withoutSecrets.Accounts))
	}
	for _, row := range withoutSecrets.Accounts {
		if _, ok := row["accessToken"]; ok {
			t.Fatalf("secrets=0 仍包含 accessToken: %s", rr.Body.String())
		}
		if _, ok := row["refreshToken"]; ok {
			t.Fatalf("secrets=0 仍包含 refreshToken: %s", rr.Body.String())
		}
	}

	rr = accountsCall(t, dp, token, http.MethodGet, "/accounts/export?uid=missing", nil)
	expectAccountsStatus(t, rr, http.StatusNotFound)

	rr = accountsCall(t, dp, token, http.MethodGet, "/accounts/export?download=1&uid=u1", nil)
	expectAccountsStatus(t, rr, http.StatusOK)
	disposition := rr.Header().Get("Content-Disposition")
	if !strings.HasPrefix(disposition, "attachment;") || !strings.Contains(disposition, "workbuddy-accounts-u1") {
		t.Fatalf("download=1 的 Content-Disposition 不正确: %q", disposition)
	}
}

// TestAccountSetPriorityPersistsExtra 验证 priority 作为扩展字段落盘并回显。
func TestAccountSetPriorityPersistsExtra(t *testing.T) {
	dp, token := newAccountsPlane(t, testAccount("u1", "tok-1"))

	rr := accountsCall(t, dp, token, http.MethodPost, "/accounts/set", map[string]any{
		"uid":      "u1",
		"priority": 7,
	})
	expectAccountsStatus(t, rr, http.StatusOK)
	var got struct {
		Account map[string]any `json:"account"`
	}
	decodeAccountsBody(t, rr, &got)
	if priority, ok := got.Account["priority"].(float64); !ok || priority != 7 {
		t.Fatalf("priority 未在公共视图回显: %s", rr.Body.String())
	}

	acc := dp.pool.Get("u1")
	if acc == nil {
		t.Fatal("priority 更新后账号消失")
	}
	raw, err := json.Marshal(acc.ToMap()["priority"])
	if err != nil || string(raw) != "7" {
		t.Fatalf("priority 未写入扩展字段: err=%v raw=%q", err, raw)
	}
	// 从磁盘重载后扩展字段仍应保留。
	reloaded := core.NewPool(dp.cfg.AccountsDir)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("重载账号池失败: %v", err)
	}
	if reloaded.Get("u1") == nil {
		t.Fatal("重载后缺少 u1")
	}
	raw, err = json.Marshal(reloaded.Get("u1").ToMap()["priority"])
	if err != nil || string(raw) != "7" {
		t.Fatalf("priority 未持久化: err=%v raw=%q", err, raw)
	}
}

// TestAccountFrontendContracts 验证前端面板发出的扁平/别名请求体能与后端正确对齐。
func TestAccountFrontendContracts(t *testing.T) {
	cnRaw := `{"uid":"u-cn","nickname":"cn-user","realm":"cn","accessToken":"tok-cn","enabled":true,"product":"workbuddy"}`
	intlRaw := `{"uid":"u-intl","nickname":"intl-user","realm":"intl","accessToken":"tok-intl","enabled":true,"product":"workbuddy"}`
	dp, token := newAccountsPlane(t, cnRaw, intlRaw)

	// 1. GET /accounts?realm=workbuddy-cn 应归一化为 cn
	rr := accountsCall(t, dp, token, http.MethodGet, "/accounts?realm=workbuddy-cn", nil)
	expectAccountsStatus(t, rr, http.StatusOK)
	var list accountsListBody
	decodeAccountsBody(t, rr, &list)
	if list.Count != 1 || len(list.Accounts) != 1 || list.Accounts[0]["uid"] != "u-cn" {
		t.Fatalf("workbuddy-cn 过滤失败: %s", rr.Body.String())
	}

	// 2. POST /accounts/set-all 扁平请求体 + realm 作用域过滤
	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/set-all", map[string]any{
		"enabled": false,
		"realm":   "workbuddy-cn",
	})
	expectAccountsStatus(t, rr, http.StatusOK)
	if dp.pool.Get("u-cn").Enabled {
		t.Fatal("u-cn 应被停用")
	}
	if !dp.pool.Get("u-intl").Enabled {
		t.Fatal("u-intl 不应受 workbuddy-cn 作用域影响")
	}

	// 3. POST /accounts/refresh 仅带 realm 应走全量刷新而非 400
	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/refresh", map[string]any{"realm": "workbuddy-cn"})
	expectAccountsStatus(t, rr, http.StatusOK)

	// 4. POST /accounts/import 支持 data 包装字段
	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/import", map[string]any{
		"data": []map[string]any{
			{"uid": "u-imp", "nickname": "imp", "realm": "cn", "accessToken": "tok-imp", "enabled": true},
		},
	})
	expectAccountsStatus(t, rr, http.StatusOK)
	if dp.pool.Get("u-imp") == nil {
		t.Fatal("通过 data 字段导入账号失败")
	}

	// 5. POST /accounts/add-api-key 支持 note 并归一化 realm 别名
	rr = accountsCall(t, dp, token, http.MethodPost, "/accounts/add-api-key", map[string]any{
		"key":   "ck_notekey1.secret",
		"realm": "workbuddy-intl",
		"note":  "测试静态备注",
	})
	expectAccountsStatus(t, rr, http.StatusOK)
	added := dp.pool.Get("apikey-notekey1")
	if added == nil || added.Realm != core.RealmIntl || added.Note != "测试静态备注" {
		t.Fatalf("add-api-key 未保存 note 或未归一化 realm: %#v", added)
	}
}
