package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"muxpool2api/backend/internal/core"
)

const (
	atrestSrvKeyB64       = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	atrestSrvProtectorHex = "905f28def18eaac05ae6f12b2c3452744afaf626da1343d57b395b544e0519b6"
	atrestSrvProtectorID  = "ccb6721655dade3b"
	atrestSrvKeyblob      = `{"version":1,"keyId":"275b7c4a49d2cbbe","slots":[{"type":"static-v1","protectorKeyId":"ccb6721655dade3b","wrapped":{"$wbEncrypted":1,"envelope":"eyJzdWl0ZSI6MSwia2V5SWQiOiJjY2I2NzIxNjU1ZGFkZTNiIiwibm9uY2UiOiJBQUVDQXdRRkJnY0lDUW9MIiwiYXV0aFRhZyI6InlpSzBoUHdIVWVKUGRjY2NuMThlRWc9PSIsImNpcGhlcnRleHQiOiJudDJwWGo4NGdpWlIrTDNDaVh1L1ZJSUlKanZPM1JBREx3OGRtTnZNby84PSJ9"}}]}`
)

type atrestSrvEnv struct {
	dp        *DataPlane
	token     string
	home      string
	configDir string
}

func newAtrestSrvEnv(t *testing.T) *atrestSrvEnv {
	t.Helper()
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "keyblob"), []byte(atrestSrvKeyblob), 0o600); err != nil {
		t.Fatalf("写入 keyblob: %v", err)
	}
	home := t.TempDir()
	t.Setenv("WORKBUDDY_CONFIG_DIR", configDir)
	t.Setenv("CODEBUDDY_CONFIG_DIR", "")
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	}
	core.ForgetKey()
	t.Cleanup(func() { core.ForgetKey() })
	dp := newTestPlane(t, "")
	token := dp.sessions.Create()
	if token == "" {
		t.Fatal("创建面板会话失败")
	}
	return &atrestSrvEnv{dp: dp, token: token, home: home, configDir: configDir}
}

func atrestSrvCall(t *testing.T, env *atrestSrvEnv, token, method string, payload any) *httptest.ResponseRecorder {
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
			t.Fatalf("编码请求体: %v", err)
		}
		body = bytes.NewReader(encoded)
	}
	req := httptest.NewRequest(method, atrestDesktopRoute, body)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(panelTokenHeader, token)
	}
	rr := httptest.NewRecorder()
	if !env.dp.atrestRoute(rr, req) {
		t.Fatalf("atrestRoute 未认领 %s", atrestDesktopRoute)
	}
	return rr
}

func atrestSrvBody(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应 JSON: %v，响应体: %s", err, rr.Body.String())
	}
	return body
}

func atrestSrvOK(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200，响应体: %s", rr.Code, rr.Body.String())
	}
	return atrestSrvBody(t, rr)
}

func atrestSrvErrorMessage(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	body := atrestSrvBody(t, rr)
	errObj, ok := body["error"].(map[string]any)
	if !ok {
		t.Fatalf("响应里没有 error 对象: %s", rr.Body.String())
	}
	msg, _ := errObj["message"].(string)
	return msg
}

func atrestSrvList(t *testing.T, body map[string]any, key string) []any {
	t.Helper()
	list, ok := body[key].([]any)
	if !ok {
		t.Fatalf("字段 %s 不是数组: %#v", key, body[key])
	}
	return list
}

func atrestSrvMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("期望对象，得到 %T", v)
	}
	return m
}

// 未识别的字段在 core.Account 里以原始 JSON 保存，ToMap 会把它们原样带出来。
// 这里把 string 或原始 JSON 统一还原成字符串再比较。
func atrestSrvExtraString(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	switch v := m[key].(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("编码扩展字段 %s: %v", key, err)
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatalf("扩展字段 %s 不是字符串: %s", key, raw)
		}
		return s
	}
}

func atrestSrvAtrest(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	return atrestSrvMap(t, body["atrest"])
}

func atrestSrvProtector() []byte {
	sum := sha256.Sum256([]byte(atrestSrvKeyB64))
	return sum[:]
}

func atrestSrvSeal(t *testing.T, text string) map[string]any {
	t.Helper()
	env, err := core.AtRestSeal(atrestSrvProtector(), []byte(text), core.AtRestFrameField)
	if err != nil {
		t.Fatalf("加密字段 %q: %v", text, err)
	}
	return env
}

func atrestSrvAuthDir(home string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(home, "AppData", "Local", "CodeBuddyExtension", "Data", "Public", "auth")
	}
	base := filepath.Join(home, ".local", "share")
	if runtime.GOOS == "darwin" {
		base = filepath.Join(home, "Library", "Application Support")
	}
	return filepath.Join(base, "CodeBuddyExtension", "Data", "Public", "auth")
}

func atrestSrvWriteCredential(t *testing.T, path string, auth, account map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("创建凭据目录: %v", err)
	}
	raw, err := json.Marshal(map[string]any{"auth": auth, "account": account})
	if err != nil {
		t.Fatalf("编码凭据文件: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("写入凭据文件: %v", err)
	}
}

func atrestSrvJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return header + "." + payload + ".signature"
}

func atrestSrvDetectedByFile(t *testing.T, detected []any, file string) map[string]any {
	t.Helper()
	for _, raw := range detected {
		item := atrestSrvMap(t, raw)
		if item["file"] == file {
			return item
		}
	}
	t.Fatalf("扫描结果里没有 %s: %#v", file, detected)
	return nil
}

func TestAtrestRouteAuthMethodAndScanShape(t *testing.T) {
	env := newAtrestSrvEnv(t)

	// 非目标路径不能由这个入口认领。
	other := httptest.NewRequest(http.MethodPost, "/accounts", nil)
	otherRR := httptest.NewRecorder()
	if env.dp.atrestRoute(otherRR, other) {
		t.Fatal("atrestRoute 不应处理 /accounts")
	}

	rr := atrestSrvCall(t, env, "", http.MethodPost, map[string]any{})
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("未带面板令牌 = %d，期望 401: %s", rr.Code, rr.Body.String())
	}
	if msg := atrestSrvErrorMessage(t, rr); msg != "panel password required" {
		t.Errorf("未授权消息 = %q", msg)
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodGet, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("GET = %d，期望 404: %s", rr.Code, rr.Body.String())
	}
	if msg := atrestSrvErrorMessage(t, rr); msg != "not found" {
		t.Errorf("方法不符消息 = %q", msg)
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, "{not-json")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON = %d，期望 400: %s", rr.Code, rr.Body.String())
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{})
	body := atrestSrvOK(t, rr)
	if got := atrestSrvList(t, body, "detected"); len(got) != 0 {
		t.Errorf("临时 HOME 下不应扫到凭据: %#v", got)
	}
	if got := atrestSrvList(t, body, "accounts"); len(got) != 0 {
		t.Errorf("初始 accounts 应为空: %#v", got)
	}
	if got := atrestSrvList(t, body, "pool_uids"); len(got) != 0 {
		t.Errorf("初始 pool_uids 应为空: %#v", got)
	}
	atrest := atrestSrvAtrest(t, body)
	if atrest["keyblobFound"] != true {
		t.Errorf("keyblobFound 应为 true: %#v", atrest)
	}
	if atrest["keyId"] != atrestSrvProtectorID {
		t.Errorf("atrest.keyId = %v，期望 %s", atrest["keyId"], atrestSrvProtectorID)
	}
	if atrest["keyCached"] != false {
		t.Errorf("初始 keyCached 应为 false: %#v", atrest)
	}
	if atrest["huntSupported"] != (runtime.GOOS == "windows") {
		t.Errorf("huntSupported 与平台不符: %#v", atrest)
	}
}

func TestAtrestKeyRoutes(t *testing.T) {
	env := newAtrestSrvEnv(t)

	rr := atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"keyText": "not a key"})
	body := atrestSrvOK(t, rr)
	if body["ok"] != false {
		t.Fatalf("垃圾文本应 ok=false: %s", rr.Body.String())
	}
	if msg, _ := body["msg"].(string); !strings.Contains(msg, "认不出密钥格式") {
		t.Errorf("错误信息 = %q", msg)
	}
	if atrestSrvAtrest(t, body)["keyCached"] != false {
		t.Error("垃圾文本不应进入缓存")
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"keyText": strings.Repeat("0", 64)})
	body = atrestSrvOK(t, rr)
	if body["ok"] != false {
		t.Fatalf("错密钥应 ok=false: %s", rr.Body.String())
	}
	if msg, _ := body["msg"].(string); !strings.Contains(msg, "protectorKeyId 不匹配") {
		t.Errorf("错密钥错误信息 = %q", msg)
	}
	if atrestSrvAtrest(t, body)["keyCached"] != false {
		t.Error("未通过 keyblob 自检的密钥不应进入缓存")
	}

	// 有效 64 位 hex。
	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"keyText": "0x" + strings.ToUpper(atrestSrvProtectorHex)})
	body = atrestSrvOK(t, rr)
	if body["ok"] != true {
		t.Fatalf("hex 导入失败: %s", rr.Body.String())
	}
	if body["keyId"] != atrestSrvProtectorID {
		t.Errorf("keyId = %v", body["keyId"])
	}
	if body["msg"] != "已导入解码密钥（只留在内存里）" {
		t.Errorf("msg = %v", body["msg"])
	}
	atrest := atrestSrvAtrest(t, body)
	if atrest["keyCached"] != true || atrest["keySource"] != "manual" {
		t.Errorf("导入后的 atrest 状态不对: %#v", atrest)
	}
	if strings.Contains(rr.Body.String(), atrestSrvProtectorHex) || strings.Contains(rr.Body.String(), atrestSrvKeyB64) {
		t.Error("响应体泄漏了密钥原文")
	}

	// 失败的手工导入不能顶掉内存里已有的好密钥。
	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"keyText": "garbage again"})
	body = atrestSrvOK(t, rr)
	if body["ok"] != false || atrestSrvAtrest(t, body)["keyCached"] != true {
		t.Errorf("失败的导入不应清掉已有好密钥: %s", rr.Body.String())
	}
	if core.CachedKey() == nil {
		t.Error("失败导入后 CachedKey 仍应可用")
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"forgetKey": true})
	body = atrestSrvOK(t, rr)
	if body["ok"] != true {
		t.Errorf("forgetKey 应 ok=true: %s", rr.Body.String())
	}
	if atrestSrvAtrest(t, body)["keyCached"] != false || core.CachedKey() != nil {
		t.Error("forgetKey 后缓存应为空")
	}

	// 44 字符 canonical base64。
	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"keyText": "  " + atrestSrvKeyB64 + " "})
	body = atrestSrvOK(t, rr)
	if body["ok"] != true || atrestSrvAtrest(t, body)["keyCached"] != true {
		t.Fatalf("base64 导入失败: %s", rr.Body.String())
	}

	// keyText:null 视为未提供，落到 scan 分支；keyText:"" 则要按手工导入处理并报错。
	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"keyText": nil})
	body = atrestSrvOK(t, rr)
	if _, ok := body["detected"]; !ok {
		t.Errorf("keyText:null 应走 scan: %s", rr.Body.String())
	}
	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"keyText": ""})
	body = atrestSrvOK(t, rr)
	if body["ok"] != false {
		t.Errorf("空字符串 keyText 应报错: %s", rr.Body.String())
	}

	if runtime.GOOS != "windows" {
		core.ForgetKey()
		// recoverKey 分支先于 keyText：即使 keyText 合法也不应被手工导入。
		rr = atrestSrvCall(t, env, env.token, http.MethodPost,
			map[string]any{"recoverKey": true, "keyText": atrestSrvKeyB64})
		body = atrestSrvOK(t, rr)
		if body["ok"] != false {
			t.Errorf("非 Windows 的 recoverKey 应失败: %s", rr.Body.String())
		}
		if msg, _ := body["msg"].(string); !strings.Contains(msg, "只支持 Windows") && !strings.Contains(msg, "手动导入密钥") {
			t.Errorf("recoverKey 错误信息应说明平台限制: %q", msg)
		}
		if core.CachedKey() != nil {
			t.Error("recoverKey 分支优先，不应改走 keyText 导入")
		}
		// force 为真时即使有缓存也必须重新回收（这里非 Windows 仍会失败）。
		if _, err := core.AdoptKey(atrestSrvKeyB64); err != nil {
			t.Fatal(err)
		}
		rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"recoverKey": true, "force": true})
		body = atrestSrvOK(t, rr)
		if body["ok"] != false {
			t.Errorf("force recoverKey 在非 Windows 应失败: %s", rr.Body.String())
		}
		if core.CachedKey() == nil {
			t.Error("失败的 force recoverKey 不应清掉原有的好密钥")
		}
	}
}

func TestAtrestScanPlaintextAndImport(t *testing.T) {
	env := newAtrestSrvEnv(t)
	authDir := atrestSrvAuthDir(env.home)
	credPath := filepath.Join(authDir, "workbuddy-desktop-ai.info")
	atrestSrvWriteCredential(t, credPath,
		map[string]any{
			"accessToken":  "plain-access-token",
			"refreshToken": "plain-refresh-token",
			"expiresAt":    int64(4102444800),
			"domain":       "www.workbuddy.ai",
		},
		map[string]any{"uid": "uid-plain", "nickname": "Plain Nick", "enterpriseId": "ent-plain"},
	)

	rr := atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{})
	body := atrestSrvOK(t, rr)
	detected := atrestSrvList(t, body, "detected")
	if len(detected) != 1 {
		t.Fatalf("应扫到 1 个凭据，得到 %d: %s", len(detected), rr.Body.String())
	}
	item := atrestSrvDetectedByFile(t, detected, "workbuddy-desktop-ai.info")
	for key, want := range map[string]any{
		"path": credPath, "realm": "intl", "realmName": "国际版 (Global)",
		"domain": "www.workbuddy.ai", "readable": true, "valid": true,
		"encrypted": false, "needsKey": false, "uid": "uid-plain",
		"nickname": "Plain Nick", "expiresAt": float64(4102444800), "error": "",
		"realmHint": "",
	} {
		if item[key] != want {
			t.Errorf("扫描项 %s = %#v，期望 %#v", key, item[key], want)
		}
	}
	if s, ok := item["expiresIn"].(string); !ok || s == "" || !strings.HasSuffix(s, "days") {
		t.Errorf("expiresIn = %#v，期望类似 \"... days\"", item["expiresIn"])
	}
	for _, leaked := range []string{"accessToken", "refreshToken", "plain-access-token", "plain-refresh-token"} {
		if strings.Contains(rr.Body.String(), leaked) {
			t.Errorf("扫描响应泄漏了 %q: %s", leaked, rr.Body.String())
		}
	}
	if got := atrestSrvList(t, body, "pool_uids"); len(got) != 0 {
		t.Errorf("导入前 pool_uids 应为空: %#v", got)
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"path": credPath, "realm": "intl"})
	body = atrestSrvOK(t, rr)
	imported := atrestSrvList(t, body, "imported")
	if len(imported) != 1 {
		t.Fatalf("imported 长度 = %d: %s", len(imported), rr.Body.String())
	}
	view := atrestSrvMap(t, imported[0])
	if view["uid"] != "uid-plain" || view["source"] != "desktop-app" {
		t.Errorf("导入后的 public view 不对: %#v", view)
	}
	if got := atrestSrvList(t, body, "accounts"); len(got) != 1 {
		t.Errorf("accounts 长度 = %d，期望 1", len(got))
	}

	acc := env.dp.pool.Get("uid-plain")
	if acc == nil {
		t.Fatal("账号未被写入账号池")
	}
	if acc.AccessToken != "plain-access-token" || acc.RefreshToken != "plain-refresh-token" {
		t.Errorf("token 不对: %q %q", acc.AccessToken, acc.RefreshToken)
	}
	if acc.Source != "desktop-app" || !acc.TasksEnabled || !acc.Enabled || acc.Weight != 1 {
		t.Errorf("导入账号标记不对: %+v", acc)
	}
	if acc.ExpiresAt != 4102444800 || acc.Nickname != "Plain Nick" {
		t.Errorf("expiresAt/nickname 不对: %d %q", acc.ExpiresAt, acc.Nickname)
	}
	m := acc.ToMap()
	if atrestSrvExtraString(t, m, "platform") != "CLI" || atrestSrvExtraString(t, m, "domain") != "www.workbuddy.ai" ||
		atrestSrvExtraString(t, m, "enterpriseId") != "ent-plain" {
		t.Errorf("扩展字段未保留: %#v", m)
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"path": filepath.Join(env.home, "missing.info")})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("缺失文件导入 = %d，期望 400: %s", rr.Code, rr.Body.String())
	}
	if msg := atrestSrvErrorMessage(t, rr); !strings.HasPrefix(msg, "import failed: ") {
		t.Errorf("导入失败信息应以 import failed: 开头: %q", msg)
	}
}

func TestAtrestScanEncryptedAdoptImportAndRotation(t *testing.T) {
	env := newAtrestSrvEnv(t)
	authDir := atrestSrvAuthDir(env.home)
	credPath := filepath.Join(authDir, "workbuddy-desktop-ai.info")
	atrestSrvWriteCredential(t, credPath,
		map[string]any{
			"accessToken":  atrestSrvSeal(t, "enc-access-token"),
			"refreshToken": atrestSrvSeal(t, "enc-refresh-token"),
			"expiresAt":    int64(4102444800),
			"domain":       "www.workbuddy.ai",
		},
		map[string]any{"uid": "uid-enc", "nickname": atrestSrvSeal(t, "加密昵称"), "enterpriseId": "ent-enc"},
	)

	// 没有缓存密钥时：只指出需要密钥，不报解密错误、不泄露任何明文。
	rr := atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{})
	body := atrestSrvOK(t, rr)
	item := atrestSrvDetectedByFile(t, atrestSrvList(t, body, "detected"), "workbuddy-desktop-ai.info")
	if item["encrypted"] != true || item["needsKey"] != true || item["valid"] != false || item["readable"] != true {
		t.Errorf("缺密钥扫描标志不对: %#v", item)
	}
	if msg, _ := item["error"].(string); !strings.HasPrefix(msg, "凭据已加密：") {
		t.Errorf("缺密钥错误信息 = %q", msg)
	}
	if got, _ := item["nickname"].(string); got != "" {
		t.Errorf("缺密钥时不应解出昵称: %q", got)
	}
	if strings.Contains(rr.Body.String(), "enc-access-token") || strings.Contains(rr.Body.String(), "加密昵称") {
		t.Error("扫描响应不应出现明文 token/昵称")
	}

	if runtime.GOOS != "windows" {
		rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"path": credPath})
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("缺密钥导入 = %d，期望 400: %s", rr.Code, rr.Body.String())
		}
		if env.dp.pool.Get("uid-enc") != nil {
			t.Error("缺密钥时不应导入账号")
		}
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"keyText": atrestSrvKeyB64})
	body = atrestSrvOK(t, rr)
	if body["ok"] != true {
		t.Fatalf("base64 导入密钥失败: %s", rr.Body.String())
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{})
	body = atrestSrvOK(t, rr)
	item = atrestSrvDetectedByFile(t, atrestSrvList(t, body, "detected"), "workbuddy-desktop-ai.info")
	if item["valid"] != true || item["needsKey"] != false || item["encrypted"] != true {
		t.Errorf("有密钥后扫描标志不对: %#v", item)
	}
	if item["uid"] != "uid-enc" || item["nickname"] != "加密昵称" || item["error"] != "" {
		t.Errorf("有密钥后扫描内容不对: %#v", item)
	}
	if strings.Contains(rr.Body.String(), "enc-access-token") || strings.Contains(rr.Body.String(), "enc-refresh-token") {
		t.Error("扫描响应泄漏了明文 token")
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"path": credPath})
	body = atrestSrvOK(t, rr)
	imported := atrestSrvList(t, body, "imported")
	if len(imported) != 1 {
		t.Fatalf("imported 长度 = %d: %s", len(imported), rr.Body.String())
	}
	acc := env.dp.pool.Get("uid-enc")
	if acc == nil {
		t.Fatal("加密账号未被导入")
	}
	if acc.AccessToken != "enc-access-token" || acc.RefreshToken != "enc-refresh-token" || acc.Nickname != "加密昵称" {
		t.Errorf("解密字段不对: %q %q %q", acc.AccessToken, acc.RefreshToken, acc.Nickname)
	}
	if !acc.TasksEnabled || acc.Source != "desktop-app" {
		t.Errorf("导入账号标记不对: %+v", acc)
	}
	if atrestSrvExtraString(t, acc.ToMap(), "enterpriseId") != "ent-enc" ||
		atrestSrvExtraString(t, acc.ToMap(), "platform") != "CLI" {
		t.Errorf("扩展字段未保留: %#v", acc.ToMap())
	}

	// 模拟客户端换钥：重写 keyblob 的 protectorKeyId，缓存必须在下次使用时自动失效。
	rotated := strings.Replace(atrestSrvKeyblob, atrestSrvProtectorID, "1111111111111111", 1)
	if rotated == atrestSrvKeyblob {
		t.Fatal("测试 keyblob 里没有 protectorKeyId")
	}
	if err := os.WriteFile(filepath.Join(env.configDir, "keyblob"), []byte(rotated), 0o600); err != nil {
		t.Fatal(err)
	}
	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{})
	body = atrestSrvOK(t, rr)
	if atrestSrvAtrest(t, body)["keyCached"] != false {
		t.Error("换钥后 keyCached 应自动变为 false")
	}
	item = atrestSrvDetectedByFile(t, atrestSrvList(t, body, "detected"), "workbuddy-desktop-ai.info")
	if item["needsKey"] != true || item["valid"] != false {
		t.Errorf("换钥后扫描应重新要求密钥: %#v", item)
	}
}

func TestAtrestScanAllRealmFilterAndJWT(t *testing.T) {
	env := newAtrestSrvEnv(t)
	authDir := atrestSrvAuthDir(env.home)
	atrestSrvWriteCredential(t, filepath.Join(authDir, "workbuddy-desktop-ai.info"),
		map[string]any{
			"accessToken": "intl-token", "refreshToken": "intl-refresh",
			"expiresAt": int64(4102444800), "domain": "www.workbuddy.ai",
		},
		map[string]any{"uid": "uid-intl", "nickname": "Intl User"},
	)
	cnJWT := atrestSrvJWT(t, map[string]any{
		"iss": "https://copilot.tencent.com",
		"sub": "uid-cn-jwt",
		"exp": 4102444800,
	})
	atrestSrvWriteCredential(t, filepath.Join(authDir, "workbuddy-desktop.info"),
		map[string]any{"accessToken": cnJWT, "refreshToken": "cn-refresh", "domain": "copilot.tencent.com"},
		map[string]any{"nickname": "国内用户"},
	)

	rr := atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{})
	body := atrestSrvOK(t, rr)
	detected := atrestSrvList(t, body, "detected")
	if len(detected) != 2 {
		t.Fatalf("应扫到 2 个凭据，得到 %d: %s", len(detected), rr.Body.String())
	}
	cn := atrestSrvDetectedByFile(t, detected, "workbuddy-desktop.info")
	for key, want := range map[string]any{
		"uid": "uid-cn-jwt", "realm": "cn", "realmName": "国内版 (China)",
		"realmHint": "", "domain": "copilot.tencent.com", "nickname": "国内用户",
		"valid": true, "expiresAt": float64(4102444800), "readable": true,
	} {
		if cn[key] != want {
			t.Errorf("CN 扫描项 %s = %#v，期望 %#v", key, cn[key], want)
		}
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"all": true, "realm": "intl"})
	body = atrestSrvOK(t, rr)
	imported := atrestSrvList(t, body, "imported")
	if len(imported) != 1 || atrestSrvMap(t, imported[0])["uid"] != "uid-intl" {
		t.Fatalf("realm 过滤导入不对: %s", rr.Body.String())
	}
	if len(env.dp.pool.Accounts()) != 1 || env.dp.pool.Get("uid-cn-jwt") != nil {
		t.Error("realm 过滤应只导入国际版凭据")
	}

	rr = atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{"all": true})
	body = atrestSrvOK(t, rr)
	imported = atrestSrvList(t, body, "imported")
	if len(imported) != 2 {
		t.Fatalf("all 应导入两个候选，得到 %d: %s", len(imported), rr.Body.String())
	}
	if got := atrestSrvList(t, body, "accounts"); len(got) != 2 {
		t.Errorf("accounts 长度 = %d，期望 2", len(got))
	}
	cnAcc := env.dp.pool.Get("uid-cn-jwt")
	if cnAcc == nil {
		t.Fatal("CN 账号未导入")
	}
	if cnAcc.AccessToken != cnJWT || cnAcc.RefreshToken != "cn-refresh" || cnAcc.Realm != "cn" ||
		atrestSrvExtraString(t, cnAcc.ToMap(), "domain") != "copilot.tencent.com" || cnAcc.Nickname != "国内用户" {
		t.Errorf("CN 账号字段不对: %+v map=%#v", cnAcc, cnAcc.ToMap())
	}
	if !cnAcc.TasksEnabled || cnAcc.Source != "desktop-app" {
		t.Errorf("CN 账号标记不对: %+v", cnAcc)
	}
}

func TestAtrestScanMalformedAndMissingToken(t *testing.T) {
	env := newAtrestSrvEnv(t)
	authDir := atrestSrvAuthDir(env.home)
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "workbuddy-desktop-ai.info"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	atrestSrvWriteCredential(t, filepath.Join(authDir, "workbuddy-desktop.info"),
		map[string]any{"refreshToken": "only-refresh"}, map[string]any{"nickname": "No Token"})

	rr := atrestSrvCall(t, env, env.token, http.MethodPost, map[string]any{})
	body := atrestSrvOK(t, rr)
	detected := atrestSrvList(t, body, "detected")
	if len(detected) != 2 {
		t.Fatalf("应扫到 2 个候选文件，得到 %d: %s", len(detected), rr.Body.String())
	}
	bad := atrestSrvDetectedByFile(t, detected, "workbuddy-desktop-ai.info")
	if bad["readable"] != false || bad["valid"] != false {
		t.Errorf("非法 JSON 的扫描标志不对: %#v", bad)
	}
	if msg, _ := bad["error"].(string); msg == "" {
		t.Error("非法 JSON 应有 error")
	}
	missing := atrestSrvDetectedByFile(t, detected, "workbuddy-desktop.info")
	if missing["readable"] != true || missing["valid"] != false {
		t.Errorf("缺 token 的扫描标志不对: %#v", missing)
	}
	if missing["error"] != "no accessToken inside the file" {
		t.Errorf("缺 token 的错误信息 = %#v", missing["error"])
	}
}
