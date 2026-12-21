package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sampleAccountJSON 是一份包含扩展字段的账号文件，用来验证「未知字段无损保留」。
const sampleAccountJSON = `{
  "uid": "uid-1",
  "realm": "intl",
  "nickname": "主账号",
  "source": "oauth",
  "product": "workbuddy",
  "enabled": true,
  "tasksEnabled": false,
  "accessToken": "ck_live_token",
  "refreshToken": "refresh-1",
  "expiresAt": 1999999999,
  "weight": 250,
  "note": "手工备注",
  "group": "prod",
  "proxy": "socks5://127.0.0.1:1080",
  "proxySlot": "slot-a",
  "disabledModels": ["gpt-4o"],
  "credits": 12.5,
  "tier": "pro",
  "restrictedUntil": 0,
  "lastCheckin": "2026-12-01",
  "modelCaps": {"default": {"limit": 100}},
  "vendorExtension": {"keep": ["me", 1, true]},
  "lastError": "旧错误不应落盘",
  "cooldownUntil": 123
}`

func TestAccountFromJSONPreservesUnknownFields(t *testing.T) {
	acc, err := AccountFromJSON([]byte(sampleAccountJSON))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if acc.UID != "uid-1" || acc.Realm != "intl" || acc.Nickname != "主账号" {
		t.Fatalf("基础字段错误: %+v", acc)
	}
	if acc.Weight != 100 {
		t.Fatalf("weight 应被夹到 100，实际 %d", acc.Weight)
	}
	out := acc.ToMap()
	raw, ok := out["vendorExtension"]
	if !ok {
		t.Fatal("扩展字段 vendorExtension 丢失")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("扩展字段编码失败: %v", err)
	}
	if !strings.Contains(string(encoded), "keep") {
		t.Fatalf("扩展字段内容被改写: %s", encoded)
	}
	if _, ok := out["lastError"]; ok {
		t.Fatal("运行期字段 lastError 不应出现在落盘形态")
	}
}

func TestAccountFromJSONSupportsPythonFloatTimestamps(t *testing.T) {
	payload := `{
  "uid": "uid-py",
  "realm": "cn",
  "accessToken": "tok",
  "expiresAt": 1828442370.5,
  "restrictedUntil": 0.0
}`
	acc, err := AccountFromJSON([]byte(payload))
	if err != nil {
		t.Fatalf("兼容 Python 浮点时间戳失败: %v", err)
	}
	if acc.ExpiresAt != 1828442370 || acc.RestrictedUntil != 0 {
		t.Fatalf("解析结果错误: expiresAt=%d restrictedUntil=%d", acc.ExpiresAt, acc.RestrictedUntil)
	}

	payload2 := `{
  "uid": "uid-py2",
  "realm": "intl",
  "accessToken": "tok",
  "expiresAt": 1828442370,
  "restrictedUntil": 1797333091.759659
}`
	acc2, err := AccountFromJSON([]byte(payload2))
	if err != nil {
		t.Fatalf("兼容 Python 非零浮点 restrictedUntil 失败: %v", err)
	}
	if acc2.RestrictedUntil != 1797333091 {
		t.Fatalf("restrictedUntil=%d, 期望 1797333091", acc2.RestrictedUntil)
	}
}

func TestAccountSaveStripsRuntimeFieldsAndKeepsRestricted(t *testing.T) {
	dir := t.TempDir()
	acc, err := AccountFromJSON([]byte(sampleAccountJSON))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	acc.SetLastError("boom")
	acc.SetCooldown("gpt-4o", time.Now().Add(time.Minute))
	acc.SetRestricted(time.Unix(1800000000, 0))
	if err := acc.Save(dir); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录失败: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("保存后目录应只有一个文件，实际 %d 个（临时文件未清理）", len(entries))
	}
	payload, err := os.ReadFile(filepath.Join(dir, entries[0].Name())) //nolint:gosec // 测试临时目录
	if err != nil {
		t.Fatalf("读文件失败: %v", err)
	}
	text := string(payload)
	for _, banned := range []string{"lastError", "cooldownUntil"} {
		if strings.Contains(text, banned) {
			t.Fatalf("落盘内容不应包含运行期字段 %q: %s", banned, text)
		}
	}
	if !strings.Contains(text, `"restrictedUntil":1800000000`) {
		t.Fatalf("restrictedUntil 必须持久化: %s", text)
	}
	var round map[string]any
	if err := json.Unmarshal(payload, &round); err != nil {
		t.Fatalf("落盘内容不是合法 JSON: %v", err)
	}
	if round[FieldRestricted] == nil {
		t.Fatal("落盘内容缺少 restrictedUntil")
	}
}

func TestAccountWeightNoteGroupNormalization(t *testing.T) {
	cases := []struct {
		name   string
		weight any
		want   int
	}{
		{"零值", 0, 1},
		{"负数", -5, 1},
		{"字符串", "abc", 1},
		{"浮点", 3.7, 3},
		{"超上限", 999, 100},
		{"正常", 7, 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]any{"uid": "u", "weight": tc.weight})
			if err != nil {
				t.Fatalf("构造失败: %v", err)
			}
			acc, err := AccountFromJSON(payload)
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if acc.Weight != tc.want {
				t.Fatalf("weight=%v 期望 %d，实际 %d", tc.weight, tc.want, acc.Weight)
			}
		})
	}

	payload, _ := json.Marshal(map[string]any{
		"uid":   "u2",
		"note":  strings.Repeat("注", 300),
		"group": strings.Repeat("g", 100),
	})
	acc, err := AccountFromJSON(payload)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len([]rune(acc.Note)) != 200 {
		t.Fatalf("note 应截断到 200 字符，实际 %d", len([]rune(acc.Note)))
	}
	if len(acc.Group) != 64 {
		t.Fatalf("group 应截断到 64 字符，实际 %d", len(acc.Group))
	}
}

func TestNewAPIKeyAccount(t *testing.T) {
	acc := NewAPIKeyAccount("uid-key", "ck_abc", "静态号")
	if acc.Realm != "cn" || acc.Source != SourceAPIKey || acc.ExpiresAt != 0 {
		t.Fatalf("静态 API Key 账号字段错误: %+v", acc)
	}
	if !acc.HasStaticKey() || !acc.IsAPIKey() {
		t.Fatal("静态 API Key 账号应识别为 API Key 账号")
	}
	if acc.Enabled != true || acc.Weight != 1 {
		t.Fatalf("默认值错误: enabled=%v weight=%d", acc.Enabled, acc.Weight)
	}
	if !strings.HasPrefix(acc.AccessToken, "ck_") {
		t.Fatalf("accessToken 未设置: %q", acc.AccessToken)
	}
}

func TestAccountReadyRules(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	base := func() *Account {
		return &Account{
			UID:         "u",
			Realm:       "intl",
			Enabled:     true,
			AccessToken: "token",
			Source:      "oauth",
			ExpiresAt:   now.Add(24 * time.Hour).Unix(),
		}
	}

	if !base().Ready("m", now) {
		t.Fatal("正常账号应 ready")
	}

	disabled := base()
	disabled.Enabled = false
	if disabled.Ready("m", now) {
		t.Fatal("禁用账号不应 ready")
	}

	noToken := base()
	noToken.AccessToken = ""
	if noToken.Ready("m", now) {
		t.Fatal("无 token 账号不应 ready")
	}

	expired := base()
	expired.ExpiresAt = now.Add(-time.Minute).Unix()
	if expired.Ready("m", now) {
		t.Fatal("过期账号不应 ready")
	}

	expiring := base()
	expiring.ExpiresAt = now.Add(60 * time.Second).Unix()
	if expiring.Ready("m", now) {
		t.Fatal("即将过期（120 秒内）应交给刷新而非接单")
	}

	restricted := base()
	restricted.SetRestricted(now.Add(time.Hour))
	if restricted.Ready("m", now) {
		t.Fatal("风控封禁期内不应 ready")
	}

	modelDisabled := base()
	modelDisabled.DisabledModels = []string{"gpt-4o"}
	if modelDisabled.Ready("gpt-4o", now) {
		t.Fatal("模型禁用后对该模型不 ready")
	}
	if !modelDisabled.Ready("gpt-4o-mini", now) {
		t.Fatal("禁用名单只影响精确匹配的模型")
	}

	key := NewAPIKeyAccount("k", "ck_x", "")
	if !key.Ready("m", now) {
		t.Fatal("静态 API Key 账号不校验 expiresAt，应 ready")
	}
}

func TestAccountCooldownPerModel(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	acc := &Account{UID: "u", Enabled: true, AccessToken: "t", Source: "oauth"}
	acc.SetCooldown("gpt-4o", now.Add(5*time.Minute))
	if acc.CooldownRemaining("gpt-4o", now) <= 0 {
		t.Fatal("该模型应处于冷却")
	}
	if acc.CooldownRemaining("other-model", now) != 0 {
		t.Fatal("其它模型不应被连带冷却")
	}
	acc.SetCooldown("", now.Add(2*time.Minute))
	if acc.CooldownRemaining("whatever", now) <= 0 {
		t.Fatal("全局冷却应对所有模型生效")
	}
	acc.ClearCooldowns()
	if acc.CooldownRemaining("gpt-4o", now) != 0 {
		t.Fatal("清空后不应再有冷却")
	}
}
