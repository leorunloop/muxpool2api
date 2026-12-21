package codearts

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	PortalHost       = "https://codearts.huaweicloud.com/portal"
	oauthTTL         = 600 * time.Second
	callbackBindHost = "127.0.0.1"
)

// OAuthSession 是一次浏览器授权会话。
type OAuthSession struct {
	ID             string
	TicketID       string
	Secret         string
	Verifier       string
	DPoPJWK        map[string]any
	Port           int
	CreatedAt      time.Time
	Status         string
	Message        string
	Account        map[string]any
	AuthURL        string
	TicketFallback bool

	mu     sync.Mutex
	server *http.Server
	ln     net.Listener
	timer  *time.Timer
}

// Public 返回给前端的会话状态。
func (o *OAuthSession) Public() map[string]any {
	out := map[string]any{
		"ok":            o.Status != "error",
		"status":        o.Status,
		"message":       o.Message,
		"session_id":    o.ID,
		"auth_url":      o.AuthURL,
		"callback_port": o.Port,
	}
	if o.Account != nil {
		out["account"] = o.Account
	}
	return out
}

func (o *OAuthSession) closeListener() {
	o.mu.Lock()
	if o.timer != nil {
		o.timer.Stop()
		o.timer = nil
	}
	srv := o.server
	ln := o.ln
	o.server = nil
	o.ln = nil
	o.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

// closeListenerLater 延迟关闭临时回调监听，避免在返回成功页前或浏览器重定向到达前
// 过早断开连接导致浏览器出现 ERR_CONNECTION_REFUSED。
func (o *OAuthSession) closeListenerLater(delay time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.server == nil && o.ln == nil {
		return
	}
	if o.timer != nil {
		return
	}
	o.timer = time.AfterFunc(delay, o.closeListener)
}

func randHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	return hex.EncodeToString(buf)
}

func randHighPort() int {
	var buf [2]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0
	}
	return 10000 + int(uint16(buf[0])<<8|uint16(buf[1]))%50000
}

func pkcePair() (verifier, challenge string) {
	verifier = randHex(32)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

// OAuthStart 发起一次授权，返回会话与 auth_url。
func (s *Service) OAuthStart(port int) (map[string]any, error) {
	if port == 0 {
		port = 8790
	}
	verifier, challenge := pkcePair()
	d, x, y, err := GenerateKeypair()
	if err != nil {
		return nil, err
	}
	jwk := JWKFromKeypair(d, x, y)
	sess := &OAuthSession{
		ID:        randHex(8),
		TicketID:  randHex(32),
		Secret:    randHex(16),
		Verifier:  verifier,
		DPoPJWK:   jwk,
		Port:      port,
		CreatedAt: s.now(),
		Status:    "pending",
		Message:   "等待浏览器完成授权…",
	}

	// 主网关端口 < 10000（如默认 8790）时，按 CodeArts IDE 策略在 127.0.0.1 临时起
	// 一个 >= 10000 的独立回调端口，再把实际监听端口写入 auth_url；>= 10000 复用主网关。
	if port < 10000 {
		if err := s.startOAuthListener(sess); err != nil {
			return nil, err
		}
	}

	portalHost := strings.TrimRight(strings.TrimSpace(s.EP.PortalHost), "/")
	if portalHost == "" {
		portalHost = PortalHost
	}
	q := url.Values{}
	q.Set("theme", "2")
	q.Set("locale", "zh-cn")
	q.Set("uri_scheme", ClientID)
	q.Set("client_id", ClientID)
	q.Set("port", itoa(sess.Port))
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "SHA-256")
	q.Set("ticket_id", sess.TicketID)
	q.Set("plugin-name", PluginName)
	q.Set("plugin-version", PluginVersion)
	sess.AuthURL = portalHost + "/authorize?" + q.Encode()

	s.oauthMu.Lock()
	if s.oauth == nil {
		s.oauth = map[string]*OAuthSession{}
	}
	s.gcOAuthLocked()
	s.oauth[sess.ID] = sess
	s.oauthMu.Unlock()

	return map[string]any{
		"ok":            true,
		"session_id":    sess.ID,
		"auth_url":      sess.AuthURL,
		"callback_port": sess.Port,
		"expires_in":    600,
		"message":       "请在浏览器打开授权链接，完成后等待自动检测",
	}, nil
}

func (s *Service) gcOAuthLocked() {
	cutoff := s.now().Add(-oauthTTL)
	for id, sess := range s.oauth {
		if sess.CreatedAt.Before(cutoff) && sess.Status != "pending" {
			sess.closeListener()
			delete(s.oauth, id)
		}
	}
}

// startOAuthListener 在 127.0.0.1 上启动 >= 10000 的独立回调监听（失败时回落到 :0）。
func (s *Service) startOAuthListener(sess *OAuthSession) error {
	var ln net.Listener
	var err error
	for i := 0; i < 12; i++ {
		cand := randHighPort()
		if cand < 10000 {
			continue
		}
		ln, err = net.Listen("tcp", callbackBindHost+":"+itoa(cand))
		if err == nil {
			break
		}
	}
	if ln == nil {
		ln, err = net.Listen("tcp", callbackBindHost+":0")
	}
	if err != nil {
		return err
	}
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		sess.Port = addr.Port
	}
	mux := http.NewServeMux()
	mux.HandleFunc(RedirectPath, func(w http.ResponseWriter, r *http.Request) {
		status, htmlBody, location := s.oauthCallbackHandle(r.URL.Query(), sess.ID)
		if location != "" {
			w.Header().Set("Location", location)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte("<!doctype html><meta charset=\"utf-8\"><body style=\"font-family:sans-serif;padding:32px;line-height:1.7\">" + htmlBody + "</body>")) //nolint:gosec // 仅本机 OAuth 回调页，htmlBody 为内部生成的固定文案/转义后的参数
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	sess.server = srv
	sess.ln = ln
	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

func (s *Service) findSession(id string) *OAuthSession {
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	if s.oauth == nil {
		return nil
	}
	return s.oauth[id]
}

// OAuthPoll 轮询授权会话；pending 时尝试 ticket 换 token。
func (s *Service) OAuthPoll(sessionID string) (map[string]any, error) {
	sess := s.findSession(sessionID)
	if sess == nil {
		return nil, newError(KindNotFound, 0, "", "会话不存在或已过期，请重新发起授权")
	}
	if sess.Status == "done" || sess.Status == "error" {
		return sess.Public(), nil
	}
	if sess.TicketFallback {
		token, err := s.pollTicket(sess.TicketID, sess.Secret, 15*time.Second)
		if err != nil {
			sess.Message = "回调已接收，等待浏览器完成授权跳转…"
			return sess.Public(), nil
		}
		if token.Credentials.SecurityToken != "" {
			account, err := s.saveLogin(sess, token)
			if err != nil {
				return nil, err
			}
			sess.Status = "done"
			sess.Account = account
			sess.Message = "登录成功：" + str(account["nickname"])
			sess.closeListenerLater(15 * time.Second)
		}
		return sess.Public(), nil
	}
	token, err := s.pollTicket(sess.TicketID, sess.Secret, 15*time.Second)
	if err == nil && token.Credentials.SecurityToken != "" {
		account, err := s.saveLogin(sess, token)
		if err != nil {
			return nil, err
		}
		sess.Status = "done"
		sess.Account = account
		sess.Message = "登录成功：" + str(account["nickname"])
		sess.closeListenerLater(15 * time.Second)
		return sess.Public(), nil
	}
	sess.Message = "等待浏览器完成登录…"
	return sess.Public(), nil
}

// oauthIdentityFromToken 从 JWT refresh_token 的 payload.sub 里取身份（离线解析）。
func oauthIdentityFromToken(refreshToken string) string {
	parts := strings.Split(refreshToken, ".")
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return str(claims["sub"])
}

func (s *Service) lookupIdentity(acct *Account) (string, string, string) {
	if payload, err := s.SignedGet(acct, s.EP.STSHost+"/v5/caller-identity", nil, 10*time.Second, ""); err == nil {
		uid := str(payload["principal_id"])
		if uid == "" {
			if urn := str(payload["principal_urn"]); urn != "" {
				parts := strings.Split(urn, "/")
				uid = parts[len(parts)-1]
			}
		}
		domain := str(payload["account_id"])
		if uid != "" {
			return uid, uid, domain
		}
	}
	if payload, err := s.SignedGet(acct, s.EP.SnapManager+"/v1/current/user", nil, 10*time.Second, ""); err == nil {
		return str(payload["user_id"]), str(payload["user_name"]), str(payload["domain_id"])
	}
	return "", "", ""
}

// saveLogin 把 token 落成账号文件并加入内存池。
func (s *Service) saveLogin(sess *OAuthSession, token *Token) (map[string]any, error) {
	now := s.now()
	if token.RefreshToken == "" {
		return nil, newError(KindAuth, 0, "", "登录响应缺少 refresh_token")
	}
	doc := authDoc{
		"refresh_token":      token.RefreshToken,
		"code_verifier":      sess.Verifier,
		"client_id":          ClientID,
		"dpop_private_key":   sess.DPoPJWK,
		"cloud_dragon_token": token.Credentials.SecurityToken,
		"access_key_id":      token.Credentials.AccessKeyID,
		"secret_access_key":  token.Credentials.SecretAccessKey,
		"expiration":         token.Credentials.Expiration,
		"updated_at":         now.UTC().Format(time.RFC3339),
	}
	uid, name, domain := token.UserID, token.UserName, token.DomainID
	if uid == "" {
		tmp := &Account{Auth: doc}
		uid, name, domain = s.lookupIdentity(tmp)
	}
	if uid == "" {
		uid = oauthIdentityFromToken(token.RefreshToken)
	}
	if uid == "" {
		sum := sha256.Sum256([]byte(token.RefreshToken))
		uid = "codearts-" + hex.EncodeToString(sum[:])[:12]
	}
	if name == "" {
		name = uid
	}
	doc["user_id"] = uid
	doc["user_name"] = name
	doc["domain_id"] = domain
	saved, err := s.SaveAuth(doc)
	if err != nil {
		return nil, err
	}
	acct := s.AddAccount(saved)
	s.SaveState()
	return map[string]any{"uid": acct.UID, "nickname": acct.Nickname}, nil
}

// ---------------------------------------------------------------------------
// 回调
// ---------------------------------------------------------------------------

func (s *Service) stateCandidates(state string) []string {
	out := []string{}
	if i := strings.Index(state, "."); i > 0 {
		out = append(out, state[:i])
	}
	out = append(out, state)
	return out
}

func (s *Service) findSessionByState(state string) *OAuthSession {
	for _, cand := range s.stateCandidates(state) {
		if sess := s.findSession(cand); sess != nil {
			return sess
		}
	}
	return nil
}

// safeOAuthRedirect 校验跳转地址是否属于 CodeArts 门户。
func safeOAuthRedirect(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return false
	}
	portal, _ := url.Parse(PortalHost)
	if u.Scheme == portal.Scheme && u.Host == portal.Host {
		return true
	}
	if u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "huaweicloud.com" ||
		strings.HasSuffix(host, ".huaweicloud.com") ||
		strings.HasSuffix(host, ".myhuaweicloud.com") ||
		strings.HasSuffix(host, ".myhuaweicloud.cn")
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(host)
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

// oauthExchange 用 code 换 token 并落盘。
func (s *Service) oauthExchange(sess *OAuthSession, code string) (map[string]any, error) {
	token, err := s.exchangeCode(code, sess.Verifier, sess.Port, sess.DPoPJWK)
	if err != nil {
		return nil, err
	}
	account, err := s.saveLogin(sess, token)
	if err != nil {
		return nil, err
	}
	sess.Status = "done"
	sess.Account = account
	sess.Message = "登录成功：" + str(account["nickname"])
	sess.closeListenerLater(15 * time.Second)
	return sess.Public(), nil
}

// OAuthCallback 处理面板粘贴回调地址的 POST 入口。
func (s *Service) OAuthCallback(sessionID, callbackURL string) (map[string]any, error) {
	sess := s.findSession(sessionID)
	if sess == nil {
		return nil, newError(KindNotFound, 0, "", "会话不存在或已过期，请重新发起授权")
	}
	u, err := url.Parse(strings.TrimSpace(callbackURL))
	if err != nil {
		return nil, newError(KindBadRequest, 400, "", "只接受华为返回的 127.0.0.1 OAuth 回调地址")
	}
	if u.Scheme != "http" || u.User != nil || u.Path != RedirectPath || !isLoopbackHost(u.Hostname()) {
		return nil, newError(KindBadRequest, 400, "", "只接受华为返回的 127.0.0.1 OAuth 回调地址")
	}
	if u.Port() != "" && u.Port() != itoa(sess.Port) {
		return nil, newError(KindBadRequest, 400, "", "回调端口与当前授权会话不匹配")
	}
	q := u.Query()
	if code := q.Get("code"); code != "" {
		return s.oauthExchange(sess, code)
	}
	secret := q.Get("secret")
	redirect := q.Get("redirect_url")
	if redirect == "" {
		redirect = q.Get("redirect")
	}
	if secret != "" && redirect != "" {
		if !safeOAuthRedirect(redirect) {
			return nil, newError(KindBadRequest, 400, "", "授权跳转地址不属于 CodeArts 门户")
		}
		sess.Secret = secret
		sess.TicketFallback = true
		sess.Message = "回调已接收，继续等待授权结果…"
		return map[string]any{
			"ok":       true,
			"status":   "continue",
			"next_url": redirect,
			"message":  sess.Message,
		}, nil
	}
	return nil, newError(KindBadRequest, 400, "", "回调地址缺少 code 或 secret")
}

// oauthCallbackHandle 处理浏览器回调，返回 (status, html, location)。
func (s *Service) oauthCallbackHandle(query url.Values, sessionID string) (int, string, string) {
	var sess *OAuthSession
	if sessionID != "" {
		sess = s.findSession(sessionID)
		if sess == nil {
			return 400, "<h3>登录会话不存在或已过期，请回到看板重新发起。</h3>", ""
		}
		if sess.Status == "done" {
			return 200, "<h3>CodeArts 登录成功，可以关闭此页面。</h3>", ""
		}
		if sess.Status != "pending" {
			return 400, "<h3>登录会话已结束，请回到看板重新发起。</h3>", ""
		}
	} else {
		ticket := query.Get("ticket_id")
		state := query.Get("state")
		secret := query.Get("secret")
		if ticket != "" {
			sess = s.findSession(ticket)
		}
		if sess == nil && state != "" {
			sess = s.findSessionByState(state)
		}
		if sess == nil && secret != "" {
			s.oauthMu.Lock()
			for _, candidate := range s.oauth {
				if candidate.Secret == secret && candidate.Status == "pending" {
					sess = candidate
					break
				}
			}
			s.oauthMu.Unlock()
		}
		if sess == nil {
			return 400, "<h3>回调缺少会话标识，请回到看板粘贴完整回调地址。</h3>", ""
		}
		if sess.Status == "done" {
			return 200, "<h3>CodeArts 登录成功，可以关闭此页面。</h3>", ""
		}
	}
	code := query.Get("code")
	if code != "" {
		if _, err := s.oauthExchange(sess, code); err != nil {
			sess.Status = "error"
			sess.Message = err.Error()
			sess.closeListenerLater(15 * time.Second)
			return 400, "<h3>登录失败：" + html.EscapeString(err.Error()) + "</h3>", ""
		}
		return 200, "<h3>CodeArts 登录成功，可以关闭此页面。</h3>", ""
	}
	secret := query.Get("secret")
	redirect := query.Get("redirect_url")
	if redirect == "" {
		redirect = query.Get("redirect")
	}
	if secret != "" && redirect != "" {
		if !safeOAuthRedirect(redirect) {
			return 400, "<h3>登录失败：授权跳转地址不属于 CodeArts 门户</h3>", ""
		}
		sess.Secret = secret
		sess.TicketFallback = true
		sess.Message = "回调已接收，继续等待授权结果…"
		page := fmt.Sprintf("<meta http-equiv=\"refresh\" content=\"0;url=%s\"><h3>正在继续华为云授权…</h3>", html.EscapeString(redirect))
		status := 200
		location := ""
		if sessionID != "" {
			status = 307
			location = redirect
		}
		return status, page, location
	}
	return 400, "<h3>回调地址缺少 code 或 secret。</h3>", ""
}

// OAuthCallbackGet 处理公开的 GET /oauth/callback。
func (s *Service) OAuthCallbackGet(query url.Values) (int, string) {
	status, body, _ := s.oauthCallbackHandle(query, "")
	return status, "<!doctype html><meta charset=\"utf-8\"><body style=\"font-family:sans-serif;padding:32px;line-height:1.7\">" + body + "</body>"
}

var _ = sync.Mutex{}
