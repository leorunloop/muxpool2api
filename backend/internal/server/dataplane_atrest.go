package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
)

const atrestDesktopRoute = "/accounts/import/desktop"

// atrestRoute 是 DataPlane.Route 顶部在 handlesPath 之前调用的一站式入口。
// 只处理桌面客户端凭据的扫描/导入/回收密钥/导入密钥/忘记密钥；其余路径返回
// false 交给原有路由。与 Python 一样只支持 POST（扫描也是 POST {}）。
func (d *DataPlane) atrestRoute(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != atrestDesktopRoute {
		return false
	}
	d.handleAccountsImportDesktop(w, r)
	return true
}

func (d *DataPlane) handleAccountsImportDesktop(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	payload := map[string]any{}
	if !accountsDecodeJSON(w, r, &payload) {
		return
	}
	if payload == nil {
		payload = map[string]any{}
	}

	// 顺序与 Python 完全一致：recoverKey → keyText → forgetKey → path → all → scan。
	if atrestTruthy(payload["recoverKey"]) {
		key, err := core.RecoverKey(atrestTruthy(payload["force"]))
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "msg": err.Error(), "atrest": core.Status(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"keyId":  core.AtRestDeriveKeyID(key),
			"msg":    "已从桌面客户端进程回收密钥（只留在内存里）",
			"atrest": core.Status(),
		})
		return
	}
	if v, ok := payload["keyText"]; ok && v != nil {
		key, err := core.AdoptKey(atrestAnyString(v))
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "msg": err.Error(), "atrest": core.Status(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"keyId":  core.AtRestDeriveKeyID(key),
			"msg":    "已导入解码密钥（只留在内存里）",
			"atrest": core.Status(),
		})
		return
	}
	if atrestTruthy(payload["forgetKey"]) {
		core.ForgetKey()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "atrest": core.Status()})
		return
	}
	if atrestTruthy(payload["path"]) {
		acc, err := d.atrestImportDesktopCredential(
			atrestAnyString(payload["path"]), atrestAnyString(payload["realm"]), "desktop-app")
		if err != nil {
			writeError(w, http.StatusBadRequest, "import failed: "+err.Error(), "invalid_request_error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"imported": []map[string]any{d.accountPublicView(acc)},
			"accounts": d.atrestAccountViews(),
		})
		return
	}
	if atrestTruthy(payload["all"]) {
		realm := atrestAnyString(payload["realm"])
		imported := make([]*core.Account, 0)
		errs := make([]string, 0)
		matched := 0
		for _, cand := range atrestDesktopCredentialCandidates() {
			if realm != "" && cand.Realm != realm {
				continue
			}
			matched++
			acc, err := d.atrestImportDesktopCredential(cand.Path, cand.Realm, "desktop-app")
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			imported = append(imported, acc)
		}
		views := make([]map[string]any, 0, len(imported))
		for _, acc := range imported {
			views = append(views, d.accountPublicView(acc))
		}
		resp := map[string]any{
			"imported": views,
			"accounts": d.atrestAccountViews(),
		}
		if len(errs) > 0 {
			resp["errors"] = errs
		}
		if len(imported) == 0 {
			if matched == 0 {
				resp["message"] = "未在本机检测到 WorkBuddy 桌面端凭据文件，请先登录桌面端，或改用扫码 / API Key 导入。"
			} else if len(errs) > 0 {
				resp["message"] = "桌面端凭据无法直接导入：" + errs[0]
			}
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	uids := make([]string, 0)
	for _, acc := range d.pool.Accounts() {
		uids = append(uids, acc.UID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"detected":  atrestScanDesktopCredentials(),
		"accounts":  d.atrestAccountViews(),
		"pool_uids": uids,
		"atrest":    core.Status(),
	})
}

func (d *DataPlane) atrestAccountViews() []map[string]any {
	views := make([]map[string]any, 0)
	for _, acc := range d.pool.Accounts() {
		views = append(views, d.accountPublicView(acc))
	}
	return views
}

// atrestTruthy 复刻 Python 的真值判断（用于 payload 的布尔/空值语义）。
func atrestTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// atrestAnyString 实现 str(value or "")（足够用于路径与 realm 等
// 字符串输入；nil 给空串）。
func atrestAnyString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		return fmt.Sprintf("%v", x)
	default:
		return fmt.Sprint(x)
	}
}

// atrestJWTClaims 解码 JWT 的 payload（不验签；这里只读 iss/sub/exp）。
func atrestJWTClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	seg := parts[1]
	if pad := len(seg) % 4; pad != 0 {
		seg += strings.Repeat("=", 4-pad)
	}
	raw, err := base64.URLEncoding.DecodeString(seg)
	if err != nil {
		return nil
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil
	}
	return claims
}

func atrestJWTIssuer(token string) string {
	claims := atrestJWTClaims(token)
	if claims == nil {
		return ""
	}
	if s, ok := claims["iss"].(string); ok {
		return s
	}
	return ""
}

var (
	atrestCNRealmMarkers   = []string{"copilot.tencent.com", "codebuddy.cn", "workbuddy.cn"}
	atrestIntlRealmMarkers = []string{"workbuddy.ai", "codebuddy.ai"}
)

func atrestRealmEvidence(token, domain string) string {
	iss := strings.ToLower(atrestJWTIssuer(token))
	for _, mark := range atrestCNRealmMarkers {
		if strings.Contains(iss, mark) {
			return core.RealmCN
		}
	}
	for _, mark := range atrestIntlRealmMarkers {
		if strings.Contains(iss, mark) {
			return core.RealmIntl
		}
	}
	dom := strings.ToLower(domain)
	for _, mark := range atrestCNRealmMarkers {
		if strings.Contains(dom, mark) {
			return core.RealmCN
		}
	}
	for _, mark := range atrestIntlRealmMarkers {
		if strings.Contains(dom, mark) {
			return core.RealmIntl
		}
	}
	return ""
}

func atrestEffectiveRealm(hint, token, domain string) string {
	if evidence := atrestRealmEvidence(token, domain); evidence != "" {
		return evidence
	}
	if hint == core.RealmCN || hint == core.RealmIntl {
		return hint
	}
	return core.RealmIntl
}

func atrestDomainForRealm(realm, domain string) string {
	dom := strings.TrimSpace(domain)
	other := core.RealmIntl
	if realm == core.RealmCN {
		other = core.RealmCN
	}
	if dom != "" {
		lower := strings.ToLower(dom)
		hit := false
		markers := atrestIntlRealmMarkers
		if other == core.RealmCN {
			markers = atrestCNRealmMarkers
		}
		for _, mark := range markers {
			if strings.Contains(lower, mark) {
				hit = true
				break
			}
		}
		if !hit {
			return dom
		}
	}
	return core.RealmConfig(realm).Domain
}

func atrestRealmDisplayName(realm string) string {
	if realm == core.RealmCN {
		return "国内版 (China)"
	}
	return "国际版 (Global)"
}

// atrestHumanDelta 实现 _human_delta，用于扫描结果里的过期倒计时。
func atrestHumanDelta(seconds float64) string {
	if seconds <= 0 {
		return "expired"
	}
	if days := seconds / 86400; days >= 1 {
		return fmt.Sprintf("%.0f days", days)
	}
	if hours := seconds / 3600; hours >= 1 {
		return fmt.Sprintf("%.1f hours", hours)
	}
	return fmt.Sprintf("%d min", int(seconds/60))
}

// atrestDesktopAuthDirs 按与桌面客户端一致的顺序给出可能的 auth 目录，只保留
// 实际存在的目录。
func atrestDesktopAuthDirs() []string {
	home, _ := os.UserHomeDir()
	var bases []string
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" && home != "" {
			base = filepath.Join(home, "AppData", "Local")
		}
		if base != "" {
			bases = append(bases, filepath.Join(base, "CodeBuddyExtension", "Data", "Public", "auth"))
		}
	} else if home != "" {
		base := filepath.Join(home, ".local", "share")
		if runtime.GOOS == "darwin" {
			base = filepath.Join(home, "Library", "Application Support")
		}
		for _, app := range []string{"CodeBuddyExtension", "WorkBuddy", "CodeBuddy"} {
			bases = append(bases,
				filepath.Join(base, app, "Data", "Public", "auth"),
				filepath.Join(base, app, "auth"))
		}
	}
	out := make([]string, 0, len(bases))
	for _, dir := range bases {
		// dir 仅由本机 home/环境变量与固定的应用目录名拼接，不接收 HTTP 输入。
		if st, err := os.Stat(dir); err == nil && st.IsDir() { //nolint:gosec // 仅检查本机已知桌面客户端目录是否存在
			out = append(out, dir)
		}
	}
	return out
}

type atrestDesktopCandidate struct {
	Path  string
	Realm string
}

func atrestDesktopCredentialCandidates() []atrestDesktopCandidate {
	out := make([]atrestDesktopCandidate, 0)
	seen := make(map[string]struct{})
	for _, dir := range atrestDesktopAuthDirs() {
		for _, item := range []atrestDesktopCandidate{
			{Path: filepath.Join(dir, "workbuddy-desktop-ai.info"), Realm: core.RealmIntl},
			{Path: filepath.Join(dir, "workbuddy-desktop.info"), Realm: core.RealmCN},
		} {
			key := item.Path + "\x00" + item.Realm
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			if st, err := os.Stat(item.Path); err == nil && st.Mode().IsRegular() {
				out = append(out, item)
			}
		}
	}
	return out
}

func atrestReadDesktopBlob(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // 路径来自固定候选清单或用户显式指定的凭据文件
	if err != nil {
		return nil, err
	}
	var blob map[string]any
	if err := json.Unmarshal(raw, &blob); err != nil {
		return nil, err
	}
	if blob == nil {
		return nil, fmt.Errorf("credential file is not a JSON object")
	}
	return blob, nil
}

func atrestBlobObject(blob map[string]any, key string) map[string]any {
	if m, ok := blob[key].(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// atrestScanDesktopCredentials 是只读扫描，与 Python scan_desktop_credentials
// 的字段集合和状态含义一致；绝不返回密钥或明文 token。
func atrestScanDesktopCredentials() []map[string]any {
	found := make([]map[string]any, 0)
	var key []byte
	for _, cand := range atrestDesktopCredentialCandidates() {
		item := map[string]any{
			"path":      cand.Path,
			"file":      filepath.Base(cand.Path),
			"realm":     cand.Realm,
			"realmName": atrestRealmDisplayName(cand.Realm),
			"domain":    core.RealmConfig(cand.Realm).Domain,
			"readable":  false,
			"valid":     false,
			"encrypted": false,
			"needsKey":  false,
			"uid":       "",
			"nickname":  "",
			"expiresAt": int64(0),
			"error":     "",
		}
		blob, err := atrestReadDesktopBlob(cand.Path)
		if err != nil {
			item["error"] = err.Error()
			found = append(found, item)
			continue
		}
		auth := atrestBlobObject(blob, "auth")
		profile := atrestBlobObject(blob, "account")
		raw := auth["accessToken"]
		item["readable"] = true
		var token string
		if core.AtRestIsEnvelopeValue(raw) {
			item["encrypted"] = true
			if key == nil {
				key = core.CachedKey()
			}
			if key == nil {
				item["needsKey"] = true
				if core.HuntSupported() {
					item["error"] = "凭据已加密：先点「回收密钥」，再回来导入"
				} else {
					item["error"] = "凭据已加密：" + core.HuntHint()
				}
				found = append(found, item)
				continue
			}
			s, ok, derr := core.AtRestDecryptField(key, raw)
			if derr != nil {
				item["error"] = derr.Error()
				found = append(found, item)
				continue
			}
			if ok {
				token = s
			}
		} else {
			token = atrestAnyString(raw)
		}
		if token == "" {
			item["error"] = "no accessToken inside the file"
			found = append(found, item)
			continue
		}
		nickname := profile["nickname"]
		if key != nil && core.AtRestIsEnvelopeValue(nickname) {
			s, ok, derr := core.AtRestDecryptField(key, nickname)
			if derr != nil {
				item["error"] = derr.Error()
				found = append(found, item)
				continue
			}
			if ok {
				nickname = s
			} else {
				nickname = ""
			}
		}
		exp := core.NormalizeEpoch(auth["expiresAt"])
		if exp == 0 {
			exp = core.JWTExp(token)
		}
		detected := atrestEffectiveRealm(cand.Realm, token, atrestAnyString(auth["domain"]))
		var uid any = ""
		if v, ok := profile["uid"]; ok && atrestTruthy(v) {
			uid = atrestAnyString(v)
		} else {
			uid = core.JWTUID(token)
		}
		var nick string
		if s, ok := nickname.(string); ok {
			nick = s
		}
		item["valid"] = true
		item["uid"] = uid
		item["nickname"] = nick
		item["realm"] = detected
		item["realmName"] = atrestRealmDisplayName(detected)
		if detected != cand.Realm {
			item["realmHint"] = cand.Realm
		} else {
			item["realmHint"] = ""
		}
		item["domain"] = atrestDomainForRealm(detected, atrestAnyString(auth["domain"]))
		item["expiresAt"] = exp
		if exp != 0 {
			now := float64(time.Now().UnixNano()) / 1e9
			item["expiresIn"] = atrestHumanDelta(float64(exp) - now)
		} else {
			item["expiresIn"] = nil
		}
		found = append(found, item)
	}
	return found
}

// atrestImportDesktopCredential 实现Pool.import_desktop_credential。
// 加密信封不会在没有已回收/已导入密钥时尝试猜测；直接走 RecoverKey(false)。
func (d *DataPlane) atrestImportDesktopCredential(path, realmHint, source string) (*core.Account, error) {
	blob, err := atrestReadDesktopBlob(path)
	if err != nil {
		return nil, err
	}
	auth := atrestBlobObject(blob, "auth")
	profile := atrestBlobObject(blob, "account")
	raw := auth["accessToken"]
	var token string
	var key []byte
	if core.AtRestIsEnvelopeValue(raw) {
		key, err = core.RecoverKey(false)
		if err != nil {
			return nil, err
		}
		token, _, err = core.AtRestDecryptField(key, raw)
		if err != nil {
			return nil, err
		}
	} else {
		token = atrestAnyString(raw)
	}
	if token == "" {
		return nil, fmt.Errorf("no accessToken in %s", path)
	}
	domain := atrestAnyString(auth["domain"])
	detected := atrestEffectiveRealm(realmHint, token, domain)

	nickname := ""
	if v, ok := profile["nickname"]; ok {
		if key != nil && core.AtRestIsEnvelopeValue(v) {
			s, _, derr := core.AtRestDecryptField(key, v)
			if derr != nil {
				return nil, derr
			}
			nickname = s
		} else if s, ok := v.(string); ok {
			nickname = s
		}
	}

	refresh := ""
	if v, ok := auth["refreshToken"]; ok {
		if core.AtRestIsEnvelopeValue(v) {
			if key != nil {
				if s, _, derr := core.AtRestDecryptField(key, v); derr == nil {
					refresh = s
				}
			}
		} else if s, ok := v.(string); ok {
			refresh = s
		}
	}

	exp := core.NormalizeEpoch(auth["expiresAt"])
	if exp == 0 {
		exp = core.JWTExp(token)
	}
	uid := ""
	if v, ok := profile["uid"]; ok && atrestTruthy(v) {
		uid = atrestAnyString(v)
	} else {
		uid = core.JWTUID(token)
	}
	enterprise := atrestAnyString(profile["enterpriseId"])

	row := map[string]any{
		"uid":          uid,
		"nickname":     nickname,
		"domain":       atrestDomainForRealm(detected, domain),
		"realm":        detected,
		"platform":     "CLI",
		"enterpriseId": enterprise,
		"accessToken":  token,
		"refreshToken": refresh,
		"expiresAt":    exp,
		"source":       source,
		"enabled":      true,
		"tasksEnabled": true,
		"weight":       1,
		"product":      core.ProductDesktop,
	}
	data, err := json.Marshal(row)
	if err != nil {
		return nil, err
	}
	acc, err := core.AccountFromJSON(data)
	if err != nil {
		return nil, err
	}
	if err := d.pool.Add(acc); err != nil {
		return nil, err
	}
	return acc, nil
}
