package core

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 以下向量历史现有实现 直接生成（同一密钥、同一 nonce），用来
// 固定 AAD 字节、信封 JSON 字段顺序和 AES-256-GCM 输出。改动任一处都会让
// 桌面客户端写出的数据解不开。
const (
	atrestTestKeyHex         = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	atrestTestKeyID          = "630dcd2966c43366"
	atrestTestSecretB64      = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=" //nolint:gosec // 固定测试向量，不是真实凭据
	atrestTestProtectorHex   = "905f28def18eaac05ae6f12b2c3452744afaf626da1343d57b395b544e0519b6"
	atrestTestProtectorKeyID = "ccb6721655dade3b"
	atrestTestMasterKeyID    = "275b7c4a49d2cbbe"
	atrestTestMasterKeyHex   = "43bb0f8cc382af21655abcd3da103aeb11c774ae50d0605049f9c52c6a6fe56c"
	atrestTestKeyblobVector  = `{"version":1,"keyId":"275b7c4a49d2cbbe","slots":[{"type":"static-v1","protectorKeyId":"ccb6721655dade3b","wrapped":{"$wbEncrypted":1,"envelope":"eyJzdWl0ZSI6MSwia2V5SWQiOiJjY2I2NzIxNjU1ZGFkZTNiIiwibm9uY2UiOiJBQUVDQXdRRkJnY0lDUW9MIiwiYXV0aFRhZyI6InlpSzBoUHdIVWVKUGRjY2NuMThlRWc9PSIsImNpcGhlcnRleHQiOiJudDJwWGo4NGdpWlIrTDNDaVh1L1ZJSUlKanZPM1JBREx3OGRtTnZNby84PSJ9"}}]}`
	atrestTestEncryptedField = "eyJzdWl0ZSI6MSwia2V5SWQiOiIyNzViN2M0YTQ5ZDJjYmJlIiwibm9uY2UiOiJBUUVCQVFFQkFRRUJBUUVCIiwiYXV0aFRhZyI6IkE1MDU1NWZQZlA2L3JncFFOMGw1U0E9PSIsImNpcGhlcnRleHQiOiJkaEZ4eWVNRGpGeU04SU1PWVBEeSJ9"
)

type atrestTestVector struct {
	framing   AtRestFraming
	aadHex    string
	envelope  string
	plaintext string
}

var atrestTestVectors = []atrestTestVector{
	{
		framing:   AtRestFrameFile,
		aadHex:    "57422d41414400010000000557424546310000000673796d2d7631000000010000001036333064636432393636633433333636010000",
		envelope:  "eyJzdWl0ZSI6MSwia2V5SWQiOiI2MzBkY2QyOTY2YzQzMzY2Iiwibm9uY2UiOiJCd2NIQndjSEJ3Y0hCd2NIIiwiYXV0aFRhZyI6IjgvdkZ2RlRYMzFvSzhNRURtbWh4aGc9PSIsImNpcGhlcnRleHQiOiJZZ3ZWS0FwOStwK2o1RDcyNVRLQTlOTT0ifQ==",
		plaintext: "master-key-vector",
	},
	{
		framing:   AtRestFrameField,
		aadHex:    "57422d41414400010000000557424556310000000673796d2d7631000000010000001036333064636432393636633433333636020000",
		envelope:  "eyJzdWl0ZSI6MSwia2V5SWQiOiI2MzBkY2QyOTY2YzQzMzY2Iiwibm9uY2UiOiJCd2NIQndjSEJ3Y0hCd2NIIiwiYXV0aFRhZyI6IlFXWkkyOFphcFhxeU56d2tIUnlnVWc9PSIsImNpcGhlcnRleHQiOiJady9LTUFBdnRvRHI3M2J6OUhFUk5DZTFIOVk9In0=",
		plaintext: "hello at-rest 密钥",
	},
	{
		framing:   AtRestFrameRecord,
		aadHex:    "57422d41414400010000000557424552310000000673796d2d7631000000010000001036333064636432393636633433333636030000",
		envelope:  "eyJzdWl0ZSI6MSwia2V5SWQiOiI2MzBkY2QyOTY2YzQzMzY2Iiwibm9uY2UiOiJCd2NIQndjSEJ3Y0hCd2NIIiwiYXV0aFRhZyI6IlV3QnhtVTR3Wms4SWM3cmVibVJDWVE9PSIsImNpcGhlcnRleHQiOiJmUS9GTXgxciJ9",
		plaintext: "record",
	},
	{
		framing:   AtRestFrameStream,
		aadHex:    "57422d41414400010000000557424553310000000673796d2d7631000000010000001036333064636432393636633433333636040000",
		envelope:  "eyJzdWl0ZSI6MSwia2V5SWQiOiI2MzBkY2QyOTY2YzQzMzY2Iiwibm9uY2UiOiJCd2NIQndjSEJ3Y0hCd2NIIiwiYXV0aFRhZyI6Inc0NGtEdllabGMyQ1NrbFpvU2NSN2c9PSIsImNpcGhlcnRleHQiOiJmQjdVT1E1aSJ9",
		plaintext: "stream",
	},
}

func atrestTestWriteKeyblob(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "keyblob"), []byte(body), 0o600); err != nil {
		t.Fatalf("写入 keyblob 失败: %v", err)
	}
}

// atrestTestPrepareConfig 用 t.TempDir 搭一个只含测试 keyblob 的配置目录，并把
// 可能影响发现顺序的环境变量全部指向临时位置。
func atrestTestPrepareConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	atrestTestWriteKeyblob(t, dir, atrestTestKeyblobVector)
	t.Setenv("WORKBUDDY_CONFIG_DIR", dir)
	t.Setenv("CODEBUDDY_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())
	ForgetKey()
	t.Cleanup(func() { ForgetKey() })
	return dir
}

func atrestTestDecodeEnvelope(t *testing.T, value string) map[string]any {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		t.Fatalf("envelope 不是 base64: %v", err)
	}
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("envelope 不是 JSON: %v", err)
	}
	return env
}

func atrestTestWrapEnvelope(t *testing.T, env map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("编码 envelope 失败: %v", err)
	}
	return map[string]any{AtRestEnvelopeKey: 1, "envelope": base64.StdEncoding.EncodeToString(raw)}
}

// atrestTestMutate 翻转信封里某个 base64 字段的一字节，用于篡改测试。
func atrestTestMutate(t *testing.T, env map[string]any, field string, position int) map[string]any {
	t.Helper()
	value, _ := env["envelope"].(string)
	inner := atrestTestDecodeEnvelope(t, value)
	encoded, ok := inner[field].(string)
	if !ok {
		t.Fatalf("envelope 字段 %s 不是字符串", field)
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("解码 %s 失败: %v", field, err)
	}
	if position >= len(raw) {
		t.Fatalf("篡改位置 %d 超出 %s 长度 %d", position, field, len(raw))
	}
	raw[position] ^= 0x01
	inner[field] = base64.StdEncoding.EncodeToString(raw)
	return atrestTestWrapEnvelope(t, inner)
}

func TestAtRestAADKnownPythonVectors(t *testing.T) {
	for _, v := range atrestTestVectors {
		got, err := AtRestAAD(atrestTestKeyID, AtRestSuite, v.framing)
		if err != nil {
			t.Fatalf("AtRestAAD(%s): %v", v.framing, err)
		}
		if gotHex := hex.EncodeToString(got); gotHex != v.aadHex {
			t.Errorf("AAD(%s) = %s，期望 Python 的 %s", v.framing, gotHex, v.aadHex)
		}
	}
	if _, err := AtRestAAD(atrestTestKeyID, AtRestSuite, AtRestFraming("bogus")); err == nil {
		t.Error("未知用途应当报错")
	}
}

func TestAtRestDeriveKeyID(t *testing.T) {
	key, err := hex.DecodeString(atrestTestKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	if got := AtRestDeriveKeyID(key); got != atrestTestKeyID {
		t.Errorf("derive_key_id = %s，期望 %s", got, atrestTestKeyID)
	}
	master, err := hex.DecodeString(atrestTestMasterKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	if got := AtRestDeriveKeyID(master); got != atrestTestMasterKeyID {
		t.Errorf("主密钥 keyId = %s，期望 %s", got, atrestTestMasterKeyID)
	}
}

func TestAtRestDecryptPythonVectors(t *testing.T) {
	key, err := hex.DecodeString(atrestTestKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range atrestTestVectors {
		envelope := map[string]any{AtRestEnvelopeKey: 1, "envelope": v.envelope}
		got, err := AtRestOpenEnvelope(key, envelope, v.framing)
		if err != nil {
			t.Errorf("解密 %s 向量失败: %v", v.framing, err)
			continue
		}
		if string(got) != v.plaintext {
			t.Errorf("解密 %s = %q，期望 %q", v.framing, got, v.plaintext)
		}
		// 裸信封字符串同样应能解。
		got2, err := AtRestOpenEnvelope(key, v.envelope, v.framing)
		if err != nil || string(got2) != v.plaintext {
			t.Errorf("字符串信封解密 %s 失败: %v %q", v.framing, err, got2)
		}
		// 换用途必须通过认证失败来拒绝（AAD 绑定）。
		wrongFraming := AtRestFrameStream
		if v.framing == wrongFraming {
			wrongFraming = AtRestFrameFile
		}
		if _, err := AtRestOpenEnvelope(key, envelope, wrongFraming); err == nil {
			t.Errorf("%s 的信封换用途 %s 竟然解开了", v.framing, wrongFraming)
		}
		// 错密钥必须拒绝。
		wrongKey := bytes.Repeat([]byte{0x42}, 32)
		if _, err := AtRestOpenEnvelope(wrongKey, envelope, v.framing); err == nil {
			t.Errorf("%s 的信封用错密钥竟然解开了", v.framing)
		}
		// 篡改密文/标签/不得解开。
		for _, field := range []string{"ciphertext", "authTag"} {
			tampered := atrestTestMutate(t, envelope, field, 0)
			if _, err := AtRestOpenEnvelope(key, tampered, v.framing); err == nil {
				t.Errorf("%s 的信封篡改 %s 后仍能解开", v.framing, field)
			}
		}
		// 篡改 nonce 也不得解开。
		tamperedNonce := atrestTestMutate(t, envelope, "nonce", 0)
		if _, err := AtRestOpenEnvelope(key, tamperedNonce, v.framing); err == nil {
			t.Errorf("%s 的信封篡改 nonce 后仍能解开", v.framing)
		}
	}
}

func TestAtRestSealMatchesPythonAndRoundTrips(t *testing.T) {
	key, err := hex.DecodeString(atrestTestKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	nonce := bytes.Repeat([]byte{7}, 12)
	for _, v := range atrestTestVectors {
		env, err := AtRestSealWithNonce(key, []byte(v.plaintext), v.framing, "", nonce)
		if err != nil {
			t.Fatalf("SealWithNonce(%s): %v", v.framing, err)
		}
		if got, _ := env["envelope"].(string); got != v.envelope {
			t.Errorf("SealWithNonce(%s) 与 Python 不一致:\n got %s\nwant %s", v.framing, got, v.envelope)
		}
		got, err := AtRestOpenEnvelope(key, env, v.framing)
		if err != nil || string(got) != v.plaintext {
			t.Errorf("随机往返（%s）失败: %v %q", v.framing, err, got)
		}
		randomEnv, err := AtRestSeal(key, []byte(v.plaintext), v.framing)
		if err != nil {
			t.Fatalf("Seal(%s): %v", v.framing, err)
		}
		got, err = AtRestOpenEnvelope(key, randomEnv, v.framing)
		if err != nil || string(got) != v.plaintext {
			t.Errorf("随机 nonce 往返（%s）失败: %v %q", v.framing, err, got)
		}
		if _, err := AtRestOpenEnvelope(key, randomEnv, AtRestFrameRecord); v.framing != AtRestFrameRecord && err == nil {
			t.Errorf("随机信封 %s 被当成 record 解开了", v.framing)
		}
	}
	// 这个 Python 向量使用主密钥派生出的 keyId（275b...），对应 keyblob 解封。
	master, _ := hex.DecodeString(atrestTestMasterKeyHex)
	env := map[string]any{AtRestEnvelopeKey: 1, "envelope": atrestTestEncryptedField}
	got, err := AtRestOpenEnvelope(master, env, AtRestFrameField)
	if err != nil || string(got) != "encrypted昵称" {
		t.Errorf("Python field 向量解密失败: %v %q", err, got)
	}
	if _, err := AtRestOpenEnvelope(master, env, AtRestFrameFile); err == nil {
		t.Error("field 向量应当不能按 file 用途解开")
	}
	badNonce := make([]byte, 3)
	if _, err := AtRestSealWithNonce(key, []byte("x"), AtRestFrameField, "", badNonce); err == nil { //nolint:gosec // 负例：3 字节 nonce 必须被拒绝
		t.Error("长度不是 12 的 nonce 应当被拒绝")
	}
	if _, err := AtRestOpenEnvelope(key[:31], env, AtRestFrameField); err == nil {
		t.Error("长度不是 32 的密钥应当被拒绝")
	}
}

func TestAtRestIsEnvelopeValue(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  bool
	}{
		{"map", map[string]any{AtRestEnvelopeKey: 1, "envelope": "AA=="}, true},
		{"map missing envelope", map[string]any{AtRestEnvelopeKey: 1}, false},
		{"map non-string envelope", map[string]any{AtRestEnvelopeKey: 1, "envelope": []any{}}, false},
		{"closed json string", `{"$wbEncrypted":1,"envelope":"AA=="}`, true},
		{"leading spaces", `   {"$wbEncrypted":1,"envelope":"AA=="}`, true},
		{"plain text", `hello`, false},
		{"nil", nil, false},
		{"number", 3.0, false},
	}
	for _, tc := range cases {
		if got := AtRestIsEnvelopeValue(tc.value); got != tc.want {
			t.Errorf("%s: IsEnvelopeValue = %v，期望 %v", tc.name, got, tc.want)
		}
	}
	// JSON 字符串里 $wbEncrypted 出现在 64 字符之后时不应误报。
	long := `{"padding":"` + strings.Repeat("x", 70) + `","$wbEncrypted":1}`
	if AtRestIsEnvelopeValue(long) {
		t.Error("$wbEncrypted 在头部 64 字符之外不应被当成信封")
	}
}

func TestAtRestDecryptFieldSemantics(t *testing.T) {
	key := bytes.Repeat([]byte{0x5a}, 32)
	if s, ok, err := AtRestDecryptField(key, nil); err != nil || !ok || s != "" {
		t.Errorf("nil → %q %v %v", s, ok, err)
	}
	if s, ok, err := AtRestDecryptField(key, "plain text"); err != nil || !ok || s != "plain text" {
		t.Errorf("普通字符串应原样返回: %q %v %v", s, ok, err)
	}
	if _, ok, err := AtRestDecryptField(key, 42.0); err != nil || ok {
		t.Errorf("非信封非字符串应返回 ok=false: %v %v", ok, err)
	}
	if _, ok, err := AtRestDecryptField(key, map[string]any{"x": 1}); err != nil || ok {
		t.Errorf("非信封 map 应返回 ok=false: %v %v", ok, err)
	}
	env, err := AtRestSeal(key, []byte("解密字段"), AtRestFrameField)
	if err != nil {
		t.Fatal(err)
	}
	if s, ok, err := AtRestDecryptField(key, env); err != nil || !ok || s != "解密字段" {
		t.Errorf("信封字段解密失败: %q %v %v", s, ok, err)
	}
	if _, ok, err := AtRestDecryptField(key, "{\"$wbEncrypted\":1,\"envelope\":\"notbase64!!\"}"); err == nil || ok {
		t.Error("损坏的信封应当返回错误")
	}
}

func TestAtRestParseEnvelopeErrors(t *testing.T) {
	valid := atrestTestVectors[1].envelope
	if _, err := AtRestParseEnvelope(map[string]any{"$wbEncrypted": 1, "envelope": "!!!"}); err == nil || !strings.Contains(err.Error(), "envelope 不是 base64(JSON)") {
		t.Errorf("非法 base64 错误信息不对: %v", err)
	}
	inner := atrestTestDecodeEnvelope(t, valid)
	delete(inner, "nonce")
	wrap := atrestTestWrapEnvelope(t, inner)
	if _, err := AtRestParseEnvelope(wrap); err == nil || !strings.Contains(err.Error(), "envelope 缺字段：nonce") {
		t.Errorf("缺字段错误信息不对: %v", err)
	}
	inner = atrestTestDecodeEnvelope(t, valid)
	inner["suite"] = 9
	if _, err := AtRestParseEnvelope(atrestTestWrapEnvelope(t, inner)); err == nil || !strings.Contains(err.Error(), "不支持的加密套件") {
		t.Errorf("不支持的 suite 错误信息不对: %v", err)
	}
}

func TestAtRestAdoptKeyAndForget(t *testing.T) {
	dir := atrestTestPrepareConfig(t)
	st := Status()
	if !st.KeyblobFound {
		t.Fatal("测试 keyblob 应被找到")
	}
	if st.KeyID != atrestTestProtectorKeyID {
		t.Errorf("status.keyId = %q，期望 protector keyId %q", st.KeyID, atrestTestProtectorKeyID)
	}
	if st.KeyCached {
		t.Fatal("初始不应有缓存密钥")
	}
	if !strings.HasPrefix(st.Keyblob, dir) && !strings.HasPrefix(st.Keyblob, atRestRealPath(dir)) {
		// Keyblob 可能经过 realpath（macOS 的 /var → /private/var），不要求字面相等。
		t.Logf("keyblob 路径已解析: %s", st.Keyblob)
	}

	if _, err := AdoptKey("not a key"); err == nil || !strings.Contains(err.Error(), "认不出密钥格式") {
		t.Errorf("垃圾文本应被拒绝: %v", err)
	}
	if _, err := AdoptKey(strings.Repeat("!", 43) + "="); err == nil || !strings.Contains(err.Error(), "base64 解码失败") {
		t.Errorf("非法 44 字符 base64 应被拒绝: %v", err)
	}
	// 格式合法但和 keyblob 的 protectorKeyId 不匹配：绝不能进入缓存。
	if _, err := AdoptKey(strings.Repeat("00", 32)); err == nil || !strings.Contains(err.Error(), "protectorKeyId 不匹配") {
		t.Errorf("错密钥应被 keyblob 拒绝: %v", err)
	}
	if CachedKey() != nil {
		t.Fatal("被拒绝的密钥不应进入缓存")
	}

	key, err := AdoptKey(atrestTestProtectorHex)
	if err != nil {
		t.Fatalf("导入 hex 密钥失败: %v", err)
	}
	if len(key) != 32 || AtRestDeriveKeyID(key) != atrestTestProtectorKeyID {
		t.Fatalf("导入的密钥不正确: %x", key)
	}
	cached := CachedKey()
	if !bytes.Equal(cached, key) {
		t.Fatal("AdoptKey 后 CachedKey 应返回同一密钥")
	}
	st = Status()
	if !st.KeyCached || st.KeySource != "manual" {
		t.Errorf("导入后状态不对: %+v", st)
	}
	statusJSON, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{atrestTestKeyHex, atrestTestProtectorHex, atrestTestSecretB64, hex.EncodeToString(key)} {
		if strings.Contains(string(statusJSON), secret) {
			t.Errorf("status JSON 泄漏了密钥: %s", statusJSON)
		}
	}

	if !ForgetKey() {
		t.Error("ForgetKey 应返回此前有缓存")
	}
	if CachedKey() != nil || Status().KeyCached {
		t.Fatal("ForgetKey 后缓存应为空")
	}
	if ForgetKey() {
		t.Error("空缓存时 ForgetKey 应返回 false")
	}

	// 44 字符 canonical base64：Python 的规则是对 base64 字符串本身做 sha256。
	b64key, err := AdoptKey("  " + atrestTestSecretB64 + "\n")
	if err != nil {
		t.Fatalf("导入 base64 密钥失败: %v", err)
	}
	if !bytes.Equal(b64key, key) {
		t.Error("base64 密钥解出的应与 hex 导入一致")
	}
	if CachedKey() == nil || Status().KeySource != "manual" {
		t.Error("base64 导入后应有缓存")
	}
	// 0x 前缀与大小写 hex 也应接受。
	ForgetKey()
	if _, err := AdoptKey("0x" + strings.ToUpper(atrestTestProtectorHex)); err != nil {
		t.Errorf("带 0x 前缀的大写 hex 应被接受: %v", err)
	}
	ForgetKey()

	_ = dir
}

func TestAtRestCachedKeyInvalidatedByRotation(t *testing.T) {
	dir := atrestTestPrepareConfig(t)
	if _, err := AdoptKey(atrestTestProtectorHex); err != nil {
		t.Fatalf("导入失败: %v", err)
	}
	if CachedKey() == nil {
		t.Fatal("导入后应有缓存")
	}
	// 模拟桌面客户端换钥：keyblob 被重写，protectorKeyId 不再匹配。
	rotated := strings.Replace(atrestTestKeyblobVector, atrestTestProtectorKeyID, "1111111111111111", 1)
	if rotated == atrestTestKeyblobVector {
		t.Fatal("测试向量里没找到 protectorKeyId")
	}
	atrestTestWriteKeyblob(t, dir, rotated)
	if CachedKey() != nil {
		t.Error("keyblob 换钥后 CachedKey 应自动失效（每次取用都重新自检）")
	}
	if Status().KeyCached {
		t.Error("换钥后 status.keyCached 应为 false")
	}
	// 恢复原 keyblob 后，再导入应能重新成功。
	atrestTestWriteKeyblob(t, dir, atrestTestKeyblobVector)
	ForgetKey()
	if _, err := AdoptKey(atrestTestProtectorHex); err != nil {
		t.Fatalf("恢复 keyblob 后应可重新导入: %v", err)
	}
}

func TestAtRestConfigDirDiscovery(t *testing.T) {
	t.Run("env precedence", func(t *testing.T) {
		dirW := t.TempDir()
		dirC := t.TempDir()
		atrestTestWriteKeyblob(t, dirW, atrestTestKeyblobVector)
		atrestTestWriteKeyblob(t, dirC, atrestTestKeyblobVector)
		t.Setenv("WORKBUDDY_CONFIG_DIR", dirW)
		t.Setenv("CODEBUDDY_CONFIG_DIR", dirC)
		t.Setenv("HOME", t.TempDir())
		path, err := KeyblobPath()
		if err != nil {
			t.Fatal(err)
		}
		if path != atRestRealPath(dirW)+string(filepath.Separator)+"keyblob" {
			t.Errorf("WORKBUDDY_CONFIG_DIR 应优先: %s", path)
		}
		t.Setenv("WORKBUDDY_CONFIG_DIR", "")
		path, err = KeyblobPath()
		if err != nil {
			t.Fatal(err)
		}
		if path != atRestRealPath(dirC)+string(filepath.Separator)+"keyblob" {
			t.Errorf("空 WORKBUDDY_CONFIG_DIR 时应回退 CODEBUDDY_CONFIG_DIR: %s", path)
		}
	})
	t.Run("home fallback order", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("WORKBUDDY_CONFIG_DIR", "")
		t.Setenv("CODEBUDDY_CONFIG_DIR", "")
		t.Setenv("HOME", home)
		dirAI := filepath.Join(home, ".workbuddy-ai")
		dirOld := filepath.Join(home, ".workbuddy")
		if err := os.MkdirAll(dirAI, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dirOld, 0o700); err != nil {
			t.Fatal(err)
		}
		atrestTestWriteKeyblob(t, dirAI, atrestTestKeyblobVector)
		atrestTestWriteKeyblob(t, dirOld, atrestTestKeyblobVector)
		path, err := KeyblobPath()
		if err != nil {
			t.Fatal(err)
		}
		if path != atRestRealPath(dirAI)+string(filepath.Separator)+"keyblob" {
			t.Errorf("应优先 ~/.workbuddy-ai: %s", path)
		}
		if err := os.Remove(filepath.Join(dirAI, "keyblob")); err != nil {
			t.Fatal(err)
		}
		path, err = KeyblobPath()
		if err != nil {
			t.Fatal(err)
		}
		if path != atRestRealPath(dirOld)+string(filepath.Separator)+"keyblob" {
			t.Errorf("~/.workbuddy-ai 没有 keyblob 时应回退 ~/.workbuddy: %s", path)
		}
		if err := os.Remove(filepath.Join(dirOld, "keyblob")); err != nil {
			t.Fatal(err)
		}
		path, err = KeyblobPath()
		if err != nil {
			t.Fatal(err)
		}
		if path != atRestRealPath(dirAI)+string(filepath.Separator)+"keyblob" {
			t.Errorf("两处都没有 keyblob 时应默认 ~/.workbuddy-ai: %s", path)
		}
	})
	t.Run("tilde expansion", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("CODEBUDDY_CONFIG_DIR", "")
		t.Setenv("WORKBUDDY_CONFIG_DIR", "~/atrest-config")
		path, err := KeyblobPath()
		if err != nil {
			t.Fatal(err)
		}
		if path != atRestRealPath(filepath.Join(home, "atrest-config"))+string(filepath.Separator)+"keyblob" {
			t.Errorf("~ 应展开到 HOME: %s", path)
		}
	})
}

func TestAtRestPathRefusal(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"../keyblob", "a/../../keyblob", `..\keyblob`, "", ".", ".."} {
		if _, err := atRestSafePath(root, name); err == nil {
			t.Errorf("atRestSafePath(%q) 应被拒绝", name)
		}
	}
	if _, err := atRestSafePath(root, "keyblob"); err != nil {
		t.Errorf("正常的 keyblob 不应被拒绝: %v", err)
	}

	// keyblob 名为符号链接、指向配置目录之外：必须拒绝。
	configDir := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "stolen")
	if err := os.WriteFile(outsideFile, []byte(atrestTestKeyblobVector), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(configDir, "keyblob")); err != nil {
		t.Skipf("创建符号链接失败: %v", err)
	}
	if _, err := atRestSafePath(configDir, "keyblob"); err == nil || !strings.Contains(err.Error(), "路径越界") {
		t.Errorf("符号链接逃逸应被拒绝: %v", err)
	}
	t.Setenv("WORKBUDDY_CONFIG_DIR", configDir)
	t.Setenv("CODEBUDDY_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())
	if _, err := KeyblobPath(); err == nil {
		t.Error("KeyblobPath 应拒绝对外符号链接")
	}
	if st := Status(); !strings.Contains(st.Error, "路径越界") {
		t.Errorf("status.error 应说明路径越界: %+v", st)
	}
}

func TestAtRestDesktopMainPIDs(t *testing.T) {
	procs := []atRestProcess{
		{PID: 100, ParentPID: 1, Name: "workbuddy.exe"},
		{PID: 101, ParentPID: 100, Name: "workbuddy.exe"}, // 渲染子进程，应排除
		{PID: 200, ParentPID: 1, Name: "WorkBuddyAI.exe"},
		{PID: 201, ParentPID: 200, Name: "workbuddyai.exe"}, // 子进程，应排除
		{PID: 300, ParentPID: 1, Name: "unrelated.exe"},
	}
	got := atRestDesktopMainPIDs(procs, atRestDesktopExeNames)
	want := []uint32{100, 200}
	if len(got) != len(want) {
		t.Fatalf("主进程 = %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("主进程[%d] = %d，期望 %d", i, got[i], want[i])
		}
	}
}
