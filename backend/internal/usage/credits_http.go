package usage

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // md5 仅用于与 Python 相同的上游设备指纹，不作安全用途。
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
)

// creditHTTPError 保留状态码与响应原文，供认证失效判断使用。
type creditHTTPError struct {
	Status    int
	Body      string
	Challenge string
}

func (e *creditHTTPError) Error() string {
	body := strings.TrimSpace(e.Body)
	if len(body) > 512 {
		body = body[:512]
	}
	if e.Challenge != "" {
		return fmt.Sprintf("HTTP %d (%s): %s", e.Status, e.Challenge, body)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, body)
}

func creditIs401(err error) bool {
	if err == nil {
		return false
	}
	var he *creditHTTPError
	if errors.As(err, &he) {
		return he.Status == http.StatusUnauthorized
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "401") || strings.Contains(text, "unauthorized") || strings.Contains(text, "authorization")
}

// creditAuthFailureText 近似 Python _auth_failure_text：凭据失效型 401 才置
// token 过期，纯 nginx HTML 401 不误杀。
func creditAuthFailureText(text string) bool {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "invalid_token") || strings.Contains(lower, "invalid-token") {
		return true
	}
	if strings.Contains(lower, "<html") {
		return false
	}
	return strings.Contains(lower, "401") || strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "authorization") || strings.Contains(lower, "token expired")
}

// creditRetryAfterRefresh 按当前规范「401 时 refresh 一次再试」逻辑。
func creditRetryAfterRefresh(ctx context.Context, acc *core.Account, opts CreditFetchOptions, _ time.Time, retry func() (map[string]any, error)) (map[string]any, bool) {
	if acc == nil || acc.RefreshToken == "" || opts.Refresh == nil {
		return nil, false
	}
	ok, err := opts.Refresh(ctx)
	if err != nil || !ok {
		return nil, false
	}
	res, err := retry()
	if err != nil {
		return nil, false
	}
	return res, true
}

// creditPostJSON 发一次 JSON POST。HTTP 非 2xx 返回带状态码的错误。
func creditPostJSON(ctx context.Context, client creditHTTPDoer, url string, body any, headers http.Header, timeout time.Duration) (map[string]any, error) {
	if client == nil {
		return nil, errors.New("额度请求缺少 HTTP 客户端")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	for key, values := range headers {
		for _, v := range values {
			req.Header.Add(key, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &creditHTTPError{Status: resp.StatusCode, Body: string(data), Challenge: resp.Header.Get("WWW-Authenticate")}
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("解析额度响应失败: %w", err)
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// creditBillingHeaders 对齐 Account.headers(purpose="billing")。
// X-Machine-ID / X-Session-ID 都按账号派生，绝不使用进程级随机值。
func creditBillingHeaders(acc *core.Account, cfg core.RealmEndpoints, opts CreditFetchOptions, now time.Time, addPlatform bool) http.Header {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("X-Requested-With", "XMLHttpRequest")
	h.Set("User-Agent", cfg.BillingUA)
	h.Set("Origin", cfg.Origin)
	h.Set("Referer", cfg.Origin+"/")
	h.Set("Authorization", "Bearer "+acc.AccessToken)
	h.Set("X-User-Id", acc.UID)
	domain := creditExtraString(acc, "domain")
	if domain == "" {
		domain = cfg.Domain
	}
	h.Set("X-Domain", domain)
	h.Set("X-CodeBuddy-Request", "1")
	if acc.Realm == "intl" {
		h.Set("Accept-Language", "en-US")
	} else {
		h.Set("Accept-Language", "zh-CN")
	}
	h.Set("X-Request-ID", creditGenerateRequestID())
	h.Set("X-Machine-ID", creditDeriveID(acc.UID, "machine"))
	h.Set("X-Session-ID", creditDeriveID(acc.UID, "session"))
	if acc.IsAPIKey() {
		h.Set("X-API-Key", acc.AccessToken)
	}
	enterpriseID := creditEnterpriseID(acc)
	if enterpriseID != "" {
		h.Set("X-Enterprise-Id", enterpriseID)
		h.Set("X-Tenant-Id", enterpriseID)
	} else {
		h.Set("X-No-Enterprise-Id", "1")
	}
	if acc.Realm == "cn" {
		h.Set("X-Product", "SaaS")
	}
	if addPlatform {
		h.Set("X-Client-Platform", "web")
	}
	if token := creditDeviceToken(opts.AccountsDir); token != "" {
		h.Set("X-Device-Token", token)
	}
	return h
}

func creditExtraString(acc *core.Account, key string) string {
	if acc == nil {
		return ""
	}
	v := acc.ToMap()[key]
	switch x := v.(type) {
	case json.RawMessage:
		var decoded any
		if json.Unmarshal(x, &decoded) == nil {
			return strValue(decoded)
		}
		return strings.TrimSpace(string(x))
	case string:
		return x
	default:
		return strValue(v)
	}
}

// creditEnterpriseID 取账号的 enterpriseId（Python enterprise_id 属性），
// 其次从 JWT 的 enterprise_id 声明兜底。
func creditEnterpriseID(acc *core.Account) string {
	if acc == nil {
		return ""
	}
	for _, key := range []string{"enterpriseId", "enterprise_id"} {
		if v := creditExtraString(acc, key); v != "" {
			return v
		}
	}
	return creditJWTClaimString(acc.AccessToken, "enterprise_id")
}

func creditJWTClaimString(token, claim string) string {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return ""
	}
	seg := parts[1]
	if pad := len(seg) % 4; pad != 0 {
		seg += strings.Repeat("=", 4-pad)
	}
	raw, err := base64.URLEncoding.DecodeString(seg)
	if err != nil {
		return ""
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return ""
	}
	if v, ok := claims[claim]; ok && v != nil {
		return strValue(v)
	}
	return ""
}

// creditDeriveID 对齐 现有实现：md5(salt + ":" + uid) 的
// 版本位替换后格式化成 UUID。
func creditDeriveID(uid, salt string) string {
	if uid == "" {
		uid = "anonymous"
	}
	sum := md5.Sum([]byte(salt + ":" + uid)) //nolint:gosec // 同上：只生成上游兼容的设备/会话 ID。
	h := hex.EncodeToString(sum[:])
	if len(h) >= 17 {
		h = h[:12] + "4" + h[13:16] + "a" + h[17:]
	}
	if len(h) < 32 {
		return h
	}
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func creditGenerateRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	// crypto/rand 不可用时退到时间派生（只影响请求关联 ID，不是安全凭证）。
	return creditDeriveID(fmt.Sprintf("%d", time.Now().UnixNano()), "request")
}

// creditDeviceToken 读 settings.json 的 device_token / device_token_file。
// 读不到时返回空串（和 Python 一样，失败不阻断额度刷新）。
func creditDeviceToken(accountsDir string) string {
	if accountsDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(accountsDir, "settings.json")) //nolint:gosec // 路径来自 accounts 数据目录配置
	if err != nil {
		return ""
	}
	var settings map[string]any
	if json.Unmarshal(raw, &settings) != nil {
		return ""
	}
	if token := strValue(settings["device_token"]); token != "" {
		return token
	}
	file := strValue(settings["device_token_file"])
	if file == "" {
		return ""
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(accountsDir, file)
	}
	data, err := os.ReadFile(file) //nolint:gosec // device_token_file 由运维在 accounts 配置中显式指定
	if err != nil {
		return ""
	}
	if len(data) > 1024 {
		data = data[:1024]
	}
	return strings.TrimSpace(string(data))
}
