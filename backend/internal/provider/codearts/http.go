package codearts

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Credentials 是 STS 临时凭证。
type Credentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SecurityToken   string
	Expiration      string
}

// Token 是 oauth2/tokens 响应的归一结构。
type Token struct {
	UserID       string
	UserName     string
	DomainID     string
	RefreshToken string
	Credentials  Credentials
}

func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return toString(v)
}

func toString(v any) string {
	b, _ := json.Marshal(v)
	return strings.Trim(string(b), "\"")
}

// normalizeToken 把 oauth2/tokens 响应归一成统一结构（含 legacy credential 兼容）。
func normalizeToken(payload map[string]any) *Token {
	creds, _ := payload["credentials"].(map[string]any)
	legacy, _ := payload["credential"].(map[string]any)
	if str(creds["security_token"]) == "" && str(legacy["securitytoken"]) != "" {
		creds = map[string]any{
			"access_key_id":     legacy["access"],
			"secret_access_key": legacy["secret"],
			"security_token":    legacy["securitytoken"],
			"expiration":        legacy["expires_at"],
		}
	}
	if creds == nil {
		creds = map[string]any{}
	}
	return &Token{
		UserID:       str(payload["user_id"]),
		UserName:     str(payload["user_name"]),
		DomainID:     str(payload["domain_id"]),
		RefreshToken: str(payload["refresh_token"]),
		Credentials: Credentials{
			AccessKeyID:     str(creds["access_key_id"]),
			SecretAccessKey: str(creds["secret_access_key"]),
			SecurityToken:   str(creds["security_token"]),
			Expiration:      str(creds["expiration"]),
		},
	}
}

// requestToken 用 form + DPoP 换取 STS 凭证。
func (s *Service) requestToken(form url.Values, jwk map[string]any, timeout time.Duration, proxy string) (*Token, error) {
	rawURL := s.EP.STSHost + EPOAuthTokens
	proof, err := DPoPProof(jwk, rawURL)
	if err != nil {
		return nil, Errorf("生成 DPoP 证明失败：%v", err)
	}
	body := []byte(form.Encode())
	headers := map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"DPoP":         proof,
	}
	payload, err := s.jsonHTTP(http.MethodPost, rawURL, headers, body, timeout, "", proxy, "")
	if err != nil {
		return nil, err
	}
	token := normalizeToken(payload)
	if token.Credentials.SecurityToken == "" {
		raw, _ := json.Marshal(payload)
		return nil, Errorf("登录响应缺少 security_token：%s", truncate(string(raw), 300))
	}
	return token, nil
}

// exchangeCode 用授权码换 token。
func (s *Service) exchangeCode(code, verifier string, port int, jwk map[string]any) (*Token, error) {
	form := url.Values{}
	form.Set("client_id", ClientID)
	form.Set("code", code)
	form.Set("code_verifier", verifier)
	form.Set("grant_type", "authorization_code")
	form.Set("redirect_uri", "http://127.0.0.1:"+itoa(port)+RedirectPath)
	return s.requestToken(form, jwk, 30*time.Second, "")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// refreshTokenFor 用 refresh_token 续期。
func (s *Service) refreshTokenFor(auth authDoc, timeout time.Duration, proxy string) (*Token, error) {
	jwk, _ := auth["dpop_private_key"].(map[string]any)
	if jwk == nil || str(jwk["d"]) == "" {
		d, x, y, err := GenerateKeypair()
		if err != nil {
			return nil, err
		}
		jwk = JWKFromKeypair(d, x, y)
	}
	clientID := auth.str("client_id")
	if clientID == "" {
		clientID = ClientID
	}
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("code_verifier", auth.str("code_verifier"))
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", auth.str("refresh_token"))
	token, err := s.requestToken(form, jwk, timeout, proxy)
	if err != nil {
		var ce *Error
		if asError(err, &ce) && ce.Kind == KindBadRequest {
			lowered := strings.ToLower(ce.Message)
			if strings.Contains(lowered, "invalid_grant") ||
				strings.Contains(lowered, "expiredrefreshtoken") ||
				strings.Contains(lowered, "invaliddpopheader") ||
				strings.Contains(lowered, "invalid client id") ||
				strings.Contains(lowered, "has been used") {
				return nil, newError(KindAuth, ce.Status, ce.Code,
					"refresh_token 已失效或被拒，需要重新登录：%s", ce.Message)
			}
		}
		return nil, err
	}
	return token, nil
}

// pollTicket 用 ticket_id + secret 轮询登录票据。
func (s *Service) pollTicket(ticketID, secret string, timeout time.Duration) (*Token, error) {
	q := url.Values{}
	q.Set("ticket_id", ticketID)
	q.Set("secret", secret)
	rawURL := s.EP.SnapManager + EPLoginTicket + "?" + q.Encode()
	headers := map[string]string{
		"plugin-name":    PluginName,
		"plugin-version": PluginVersion,
	}
	payload, err := s.jsonHTTP(http.MethodGet, rawURL, headers, nil, timeout, "", "", "")
	if err != nil {
		return nil, err
	}
	return normalizeToken(payload), nil
}

// signedHeaders 给请求头加华为云签名。
func (s *Service) signedHeaders(acct *Account, method, rawURL string, headers map[string]string, body []byte) (map[string]string, error) {
	ak, sk, st := acct.Credential()
	return SignRequest(method, rawURL, headers, body, ak, sk, st, "")
}

// SignedGet 发送带签名的 GET 请求。
func (s *Service) SignedGet(acct *Account, rawURL string, headers map[string]string, timeout time.Duration, agentType string) (map[string]any, error) {
	base := map[string]string{"Content-Type": "application/json", "X-Language": "zh-cn"}
	if agentType != "" {
		base["Agent-Type"] = agentType
	}
	for k, v := range headers {
		base[k] = v
	}
	signed, err := s.signedHeaders(acct, http.MethodGet, rawURL, base, nil)
	if err != nil {
		return nil, err
	}
	return s.jsonHTTP(http.MethodGet, rawURL, signed, nil, timeout, acct.UID, acct.Proxy, acct.Auth.str("cloud_dragon_token"))
}

// SignedPost 发送带签名的 JSON POST 请求。
func (s *Service) SignedPost(acct *Account, rawURL string, payload map[string]any, headers map[string]string, timeout time.Duration, agentType string) (map[string]any, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	base := map[string]string{"Content-Type": "application/json", "X-Language": "zh-cn"}
	if agentType != "" {
		base["Agent-Type"] = agentType
	}
	for k, v := range headers {
		base[k] = v
	}
	signed, err := s.signedHeaders(acct, http.MethodPost, rawURL, base, raw)
	if err != nil {
		return nil, err
	}
	return s.jsonHTTP(http.MethodPost, rawURL, signed, raw, timeout, acct.UID, acct.Proxy, acct.Auth.str("cloud_dragon_token"))
}

// ensureToken 在 token 即将过期或已过期时刷新（同账号串行）。
func (s *Service) ensureToken(acct *Account) error {
	now := s.now()
	if !acct.ExpiringSoon(now, RefreshSkew) && !acct.Expired(now) {
		return nil
	}
	acct.tokenMu.Lock()
	defer acct.tokenMu.Unlock()
	now = s.now()
	if !acct.ExpiringSoon(now, RefreshSkew) && !acct.Expired(now) {
		return nil
	}
	cfg := LoadConfig(s.AccountsDir)
	timeout := time.Duration(cfg.TimeoutSeconds * float64(time.Second))
	s.mu.Lock()
	authCopy := authDoc{}
	for k, v := range acct.Auth {
		authCopy[k] = v
	}
	proxy := acct.Proxy
	s.mu.Unlock()
	token, err := s.refreshTokenFor(authCopy, timeout, proxy)
	if err != nil {
		if IsAuthError(err) {
			s.noteError(acct, err.Error(), true, false)
			return err
		}
		if acct.Expired(s.now()) {
			return err
		}
		return nil
	}
	return s.updateAuth(acct, token)
}

// forceRefreshToken 强制用 refresh_token 换新凭证（不修改账号冷却/停用状态，供诊断测试 401 重试使用）。
func (s *Service) forceRefreshToken(acct *Account) error {
	acct.tokenMu.Lock()
	defer acct.tokenMu.Unlock()
	cfg := LoadConfig(s.AccountsDir)
	timeout := time.Duration(cfg.TimeoutSeconds * float64(time.Second))
	s.mu.Lock()
	authCopy := authDoc{}
	for k, v := range acct.Auth {
		authCopy[k] = v
	}
	proxy := acct.Proxy
	s.mu.Unlock()
	if strings.TrimSpace(authCopy.str("refresh_token")) == "" {
		return newError(KindAuth, 401, "", "缺少 refresh_token，无法刷新")
	}
	token, err := s.refreshTokenFor(authCopy, timeout, proxy)
	if err != nil {
		return err
	}
	return s.updateAuth(acct, token)
}

// ensureTokenReadOnly 仅在临期或过期时刷新凭证；失败时不写账号冷却/停用状态，供诊断测试使用。
func (s *Service) ensureTokenReadOnly(acct *Account) error {
	now := s.now()
	if !acct.ExpiringSoon(now, RefreshSkew) && !acct.Expired(now) {
		return nil
	}
	err := s.forceRefreshToken(acct)
	if err != nil {
		if IsAuthError(err) || acct.Expired(s.now()) {
			return err
		}
		return nil
	}
	return nil
}

// readAllLimit 读取最多 limit 字节。
func readAllLimit(r io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = 1 << 20
	}
	return io.ReadAll(io.LimitReader(r, limit))
}

func asError(err error, target **Error) bool {
	return errors.As(err, target)
}
