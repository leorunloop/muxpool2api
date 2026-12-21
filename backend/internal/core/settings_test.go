package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSettingsUnknownFieldsPreserved 保证面板写回不会丢掉它不认识的键。
func TestSettingsUnknownFieldsPreserved(t *testing.T) {
	dir := t.TempDir()
	path := SettingsPath(dir)
	original := `{
  "unknown_key": {"nested": 1},
  "api_key_set": true,
  "limits": {"daily": 10}
}
`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatalf("写入初始设置失败: %v", err)
	}

	settings := OpenSettings(dir)
	if err := settings.Merge(map[string]any{"limits": map[string]any{"monthly": 20}}); err != nil {
		t.Fatalf("合并设置失败: %v", err)
	}

	data, err := settings.Load()
	if err != nil {
		t.Fatalf("读取设置失败: %v", err)
	}
	if _, ok := data["unknown_key"]; !ok {
		t.Fatal("未知键 unknown_key 在写回后丢失")
	}
	if !RawBool(data, "api_key_set") {
		t.Fatal("未提交的 api_key_set 应该原样保留")
	}
	limits := RawObject(data["limits"])
	if limits == nil {
		t.Fatal("limits 丢失或不是对象")
	}
	var daily, monthly float64
	if err := json.Unmarshal(limits["daily"], &daily); err != nil || daily != 10 {
		t.Fatalf("limits.daily 应保留 10，实际 %v (%v)", daily, err)
	}
	if err := json.Unmarshal(limits["monthly"], &monthly); err != nil || monthly != 20 {
		t.Fatalf("limits.monthly 应为 20，实际 %v (%v)", monthly, err)
	}
}

// TestDigestMatchesPython 用 Python 实算向量锁定 PBKDF2 参数。
func TestDigestMatchesPython(t *testing.T) {
	const want = "bfb27cf0687e20a2e18b1a5818c0f5653bca08d900039714dcc5a9f677b1fbd3"
	got, err := DigestPanelPassword("admin", "0123456789abcdef0123456789abcdef", 1000)
	if err != nil {
		t.Fatalf("计算摘要失败: %v", err)
	}
	if got != want {
		t.Fatalf("PBKDF2 与 Python 不一致\n got=%s\nwant=%s", got, want)
	}
}

// TestSetAndVerifyPassword 覆盖自定义口令的写入与校验。
func TestSetAndVerifyPassword(t *testing.T) {
	dir := t.TempDir()
	settings := OpenSettings(dir)
	if err := settings.SetPanelPassword("s3cret-pass"); err != nil {
		t.Fatalf("设置口令失败: %v", err)
	}

	data, err := settings.Load()
	if err != nil {
		t.Fatalf("读取设置失败: %v", err)
	}
	if hash := RawString(data, KeyPanelPasswordHash); len(hash) != 64 {
		t.Fatalf("摘要应为 64 个 hex 字符，实际 %d: %q", len(hash), hash)
	}
	if salt := RawString(data, KeyPanelPasswordSalt); len(salt) != 32 {
		t.Fatalf("盐应为 32 个 hex 字符，实际 %d", len(salt))
	}
	if rounds := RawInt(data, KeyPanelPasswordRounds, 0); rounds != PBKDF2Rounds {
		t.Fatalf("迭代轮数应为 %d，实际 %d", PBKDF2Rounds, rounds)
	}
	if RawBool(data, KeyPanelPasswordDefault) {
		t.Fatal("自定义口令不应标记为默认口令")
	}
	if settings.PanelPasswordIsDefault() {
		t.Fatal("设置自定义口令后 PanelPasswordIsDefault 应为 false")
	}

	if ok, err := settings.VerifyPanelPassword("s3cret-pass"); err != nil || !ok {
		t.Fatalf("正确口令应校验通过，ok=%v err=%v", ok, err)
	}
	if ok, err := settings.VerifyPanelPassword("wrong-pass"); err != nil || ok {
		t.Fatalf("错误口令应校验失败，ok=%v err=%v", ok, err)
	}
	if ok, err := settings.VerifyPanelPassword("admin"); ok || err != nil {
		t.Fatalf("默认口令不应再被接受，ok=%v err=%v", ok, err)
	}
}

// TestSetDefaultPasswordClearsSecrets 覆盖改回默认口令时的清理逻辑。
func TestSetDefaultPasswordClearsSecrets(t *testing.T) {
	dir := t.TempDir()
	settings := OpenSettings(dir)
	if err := settings.SetPanelPassword("temp-pass"); err != nil {
		t.Fatalf("设置口令失败: %v", err)
	}
	if err := settings.SetPanelPassword(DefaultPanelPassword); err != nil {
		t.Fatalf("改回默认口令失败: %v", err)
	}

	data, err := settings.Load()
	if err != nil {
		t.Fatalf("读取设置失败: %v", err)
	}
	if hash := RawString(data, KeyPanelPasswordHash); hash != "" {
		t.Fatalf("默认口令不应保留摘要，实际 %q", hash)
	}
	for _, key := range []string{KeyPanelPasswordSalt, KeyPanelPasswordRounds} {
		if _, ok := data[key]; ok {
			t.Fatalf("默认口令不应保留 %s", key)
		}
	}
	if !RawBool(data, KeyPanelPasswordDefault) {
		t.Fatal("默认口令应标记 panel_password_default=true")
	}
	if ok, err := settings.VerifyPanelPassword(DefaultPanelPassword); err != nil || !ok {
		t.Fatalf("默认口令应校验通过，ok=%v err=%v", ok, err)
	}
	if ok, _ := settings.VerifyPanelPassword("temp-pass"); ok {
		t.Fatal("旧口令在改回默认后不应再通过")
	}
}

// TestAtomicWriteLeavesNoTempFiles 确认原子替换后不留临时文件。
func TestAtomicWriteLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	settings := OpenSettings(dir)
	if err := settings.Merge(map[string]any{"flag": true}); err != nil {
		t.Fatalf("写入设置失败: %v", err)
	}
	if err := settings.SetPanelPassword("another-pass"); err != nil {
		t.Fatalf("写入口令失败: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("列目录失败: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "settings.json" {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("目录里应只剩 settings.json，实际 %v", names)
	}
	info, err := entries[0].Info()
	if err != nil {
		t.Fatalf("读取文件信息失败: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("设置文件权限应为 0600，实际 %o", perm)
	}
	if _, err := os.Stat(filepath.Join(dir, "settings.json")); err != nil {
		t.Fatalf("设置文件应可直接读取: %v", err)
	}
}

// TestCorruptSettingsFallsBackToEmpty 坏文件按空表处理，按当前规范一致。
func TestCorruptSettingsFallsBackToEmpty(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(SettingsPath(dir), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("写入坏文件失败: %v", err)
	}
	settings := OpenSettings(dir)
	data, err := settings.Load()
	if err != nil {
		t.Fatalf("坏文件不应返回错误: %v", err)
	}
	if len(data) != 0 {
		t.Fatalf("坏文件应解析为空表，实际 %v", data)
	}
	if !settings.PanelPasswordIsDefault() {
		t.Fatal("坏文件应视为默认口令状态")
	}
	if ok, _ := settings.VerifyPanelPassword(DefaultPanelPassword); !ok {
		t.Fatal("坏文件时默认口令 admin 应可用")
	}
}

// TestVerifyRejectsBrokenSalt 盐不是合法 hex 时按校验失败处理。
func TestVerifyRejectsBrokenSalt(t *testing.T) {
	dir := t.TempDir()
	body := map[string]json.RawMessage{}
	if err := setRaw(body, KeyPanelPasswordHash, "deadbeef"); err != nil {
		t.Fatal(err)
	}
	if err := setRaw(body, KeyPanelPasswordSalt, "zz"); err != nil {
		t.Fatal(err)
	}
	if err := setRaw(body, KeyPanelPasswordDefault, false); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SettingsPath(dir), encoded, 0o600); err != nil {
		t.Fatalf("写入设置失败: %v", err)
	}
	ok, err := OpenSettings(dir).VerifyPanelPassword("whatever")
	if err != nil {
		t.Fatalf("非法盐不应返回错误: %v", err)
	}
	if ok {
		t.Fatal("非法盐不应校验通过")
	}
}

// TestMaskSecret 覆盖面板掩码规则。
func TestMaskSecret(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"short", "*****"},
		{"12345678", "********"},
		{"sk-abcdefghijk", "sk-a******hijk"},
	}
	for _, tc := range cases {
		if got := MaskSecret(tc.in); got != tc.want {
			t.Fatalf("MaskSecret(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

// TestAPIKeySetFollowsSettings 确认 api_key_set 读取口径。
func TestAPIKeySetFollowsSettings(t *testing.T) {
	dir := t.TempDir()
	settings := OpenSettings(dir)
	if settings.APIKeySet() {
		t.Fatal("空设置不应报告已配置 API Key")
	}
	if err := settings.Merge(map[string]any{KeyAPIKey: "sk-test-123456789", KeyAPIKeySet: true}); err != nil {
		t.Fatalf("写入设置失败: %v", err)
	}
	if !settings.APIKeySet() {
		t.Fatal("写入后应报告 api_key_set=true")
	}
	if got := settings.APIKey(); !strings.Contains(got, "sk-test") {
		t.Fatalf("APIKey() 应返回明文，实际 %q", got)
	}
}
