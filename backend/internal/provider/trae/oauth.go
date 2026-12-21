package trae

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	oauthSessionTTL  = 600.0
	oauthTerminalTTL = 300.0
	oauthMaxPending  = 16
)

// OAuthSession 是一次本机 OAuth 授权会话（只存在于内存中）。
type OAuthSession struct {
	State            string
	RedirectURI      string
	AuthorizationURL string
	Verifier         string
	DeviceID         string
	MachineID        string
	PrivateKeyPEM    string
	DeviceInfo       map[string]any
	CreatedAt        float64
	ExpiresAt        float64
	Status           string
	Claimed          bool
	Error            string
	Account          map[string]any
	TerminalAt       float64
	server           *http.Server
	listener         net.Listener
}

// OAuthManager 实现 Trae 本机 OAuth 授权流（start/status/complete/cancel）。
type OAuthManager struct {
	client *Client
	// OnComplete 在换取到账号后调用：保存账号并刷新额度，返回 public_view。
	OnComplete func(acct *Account) (map[string]any, error)

	mu       sync.Mutex
	sessions map[string]*OAuthSession
}

// NewOAuthManager 构造 OAuth 管理器。
func NewOAuthManager(client *Client) *OAuthManager {
	return &OAuthManager{client: client, sessions: map[string]*OAuthSession{}}
}

func platformName() string {
	switch runtime.GOOS {
	case "darwin":
		return "macOS"
	case "windows":
		return "Windows"
	}
	return "Linux"
}

func parseOAuthParams(raw any) map[string]string {
	out := map[string]string{}
	switch v := raw.(type) {
	case map[string]string:
		for k, val := range v {
			out[k] = val
		}
		return out
	case map[string]any:
		for k, val := range v {
			if val != nil {
				out[k] = str(val)
			}
		}
		return out
	}
	text := strings.TrimSpace(str(raw))
	if text == "" {
		return out
	}
	query := ""
	if strings.Contains(text, "?") {
		if u, err := url.Parse(text); err == nil {
			query = u.RawQuery
		}
	} else if strings.Contains(text, "=") {
		query = strings.TrimLeft(text, "?")
	} else {
		return out
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return out
	}
	for k, list := range values {
		if len(list) > 0 {
			out[k] = list[len(list)-1]
		}
	}
	return out
}

func (m *OAuthManager) retire(s *OAuthSession) {
	if s.server != nil {
		_ = s.server.Close()
		s.server = nil
	}
	if s.listener != nil {
		_ = s.listener.Close()
		s.listener = nil
	}
}

func (m *OAuthManager) pruneLocked(now float64) {
	for sid, s := range m.sessions {
		if s.Status == "pending" && now >= s.ExpiresAt {
			s.Status = "expired"
			s.Error = "授权会话已过期"
			s.TerminalAt = now
			m.retire(s)
		} else if s.Status != "pending" && s.TerminalAt > 0 && now-s.TerminalAt > oauthTerminalTTL {
			delete(m.sessions, sid)
			m.retire(s)
		}
	}
}

func (m *OAuthManager) viewLocked(s *OAuthSession) map[string]any {
	expiresIn := int(s.ExpiresAt - float64(time.Now().Unix()))
	if expiresIn < 0 {
		expiresIn = 0
	}
	out := map[string]any{
		"state":             s.State,
		"status":            s.Status,
		"authorization_url": s.AuthorizationURL,
		"redirect_uri":      s.RedirectURI,
		"expires_in":        expiresIn,
	}
	if s.Error != "" {
		out["error"] = s.Error
	}
	if s.Account != nil {
		out["account"] = s.Account
	}
	return out
}

func (m *OAuthManager) startListenerLocked(s *OAuthSession) (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", Unavailable("无法启动本机 OAuth 回调监听：%s", err.Error())
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimRight(r.URL.Path, "/")
		if path != "" && path != "/authorize" {
			http.NotFound(w, r)
			return
		}
		params := map[string]string{}
		for k, list := range r.URL.Query() {
			if len(list) > 0 {
				params[k] = list[len(list)-1]
			}
		}
		result := m.completeFromListener(params, s.State)
		status := http.StatusBadRequest
		body := ""
		if str(result["status"]) == "complete" {
			status = http.StatusOK
			body = "<h2>Trae 国内版授权成功</h2><p>账号已保存，可以关闭此页面并返回控制台。</p>"
		} else {
			msg := str(result["error"])
			if msg == "" {
				msg = "授权未完成"
			}
			body = "<h2>Trae 授权未完成</h2><p>" + html.EscapeString(msg) + "</p>"
		}
		doc := "<!doctype html><meta charset='utf-8'><body style='font-family:system-ui,sans-serif;padding:36px;text-align:center'>" + body + "</body>"
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(doc))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	s.server = srv
	s.listener = ln
	go func() { _ = srv.Serve(ln) }()
	port := ln.Addr().(*net.TCPAddr).Port
	return fmt.Sprintf("http://127.0.0.1:%d/authorize", port), nil
}

// Start 创建一个 OAuth 会话并返回授权地址。
func (m *OAuthManager) Start(redirectURI string) (map[string]any, error) {
	now := float64(time.Now().Unix())
	platform := platformName()
	state := newRandomState()
	verifierBytes := make([]byte, 32)
	if _, err := rand.Read(verifierBytes); err != nil {
		return nil, Unavailable("生成 OAuth 校验码失败：%s", err.Error())
	}
	verifier := b64url(verifierBytes)
	sum := sha256.Sum256([]byte(verifier))
	challenge := b64url(sum[:])

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, Unavailable("生成设备密钥失败：%s", err.Error())
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, Unavailable("编码设备私钥失败：%s", err.Error())
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, Unavailable("编码设备公钥失败：%s", err.Error())
	}
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}))
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))

	machineID := randomHex(16)
	deviceID := fmt.Sprintf("%d%015d", 1+int(time.Now().UnixNano()%9), time.Now().UnixNano()%1_000_000_000_000_000)

	m.mu.Lock()
	m.pruneLocked(now)
	pending := 0
	for _, s := range m.sessions {
		if s.Status == "pending" {
			pending++
		}
	}
	if pending >= oauthMaxPending {
		m.mu.Unlock()
		return nil, Conflict("同时进行的 Trae 授权会话过多，请稍后再试")
	}
	sess := &OAuthSession{
		State: state, Verifier: verifier, DeviceID: deviceID, MachineID: machineID,
		PrivateKeyPEM: privPEM, CreatedAt: now, ExpiresAt: now + oauthSessionTTL,
		Status: "pending",
	}
	sess.DeviceInfo = map[string]any{
		"DeviceID": deviceID, "MachineID": machineID,
		"PlatformCode": "IDE_PC", "DeviceType": "PC", "ClientVersion": APP_VERSION,
		"DeviceName": "", "DeviceModel": "", "DeviceCPU": "",
		"OSInfo": platform, "DevicePublicKey": pubPEM, "DeviceBrand": "PC",
		"OSVersion": platform, "AppType": "stable", "ChannelName": "common",
	}
	redirect := strings.TrimSpace(redirectURI)
	if redirect == "" {
		uri, err := m.startListenerLocked(sess)
		if err != nil {
			m.mu.Unlock()
			return nil, err
		}
		redirect = uri
	}
	sess.RedirectURI = redirect

	q := url.Values{}
	q.Set("client_id", CLIENT_ID)
	q.Set("login_version", "1")
	q.Set("auth_from", "trae")
	q.Set("login_channel", "native_ide")
	q.Set("plugin_version", PLUGIN_VERSION)
	q.Set("auth_type", "local")
	q.Set("hide_saas_login", "true")
	q.Set("redirect", "0")
	q.Set("login_trace_id", state)
	q.Set("auth_callback_url", redirect)
	q.Set("machine_id", machineID)
	q.Set("device_id", deviceID)
	q.Set("x_device_id", deviceID)
	q.Set("x_machine_id", machineID)
	q.Set("x_device_type", platform)
	q.Set("x_device_brand", "PC")
	q.Set("x_os_version", platform)
	q.Set("x_env", "")
	q.Set("x_app_version", APP_VERSION)
	q.Set("x_app_type", "stable")
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("channel_name", "common")
	sess.AuthorizationURL = oauthAuthURL + "?" + q.Encode()
	m.sessions[state] = sess
	view := m.viewLocked(sess)
	m.mu.Unlock()
	return view, nil
}

// Poll 查询授权会话状态。
func (m *OAuthManager) Poll(state string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(float64(time.Now().Unix()))
	s := m.sessions[strings.TrimSpace(state)]
	if s == nil {
		return nil, NotFound("授权会话不存在或已过期")
	}
	return m.viewLocked(s), nil
}

// Cancel 取消授权会话。
func (m *OAuthManager) Cancel(state string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := float64(time.Now().Unix())
	m.pruneLocked(now)
	s := m.sessions[strings.TrimSpace(state)]
	if s == nil {
		return map[string]any{"ok": false}, nil
	}
	s.Status = "cancelled"
	s.Error = "授权已取消"
	s.TerminalAt = now
	m.retire(s)
	return map[string]any{"ok": true}, nil
}

func (m *OAuthManager) completeFromListener(params map[string]string, fallback string) map[string]any {
	trace := params["login_trace_id"]
	if trace == "" {
		trace = params["state"]
	}
	if trace == "" {
		trace = fallback
	}
	view, err := m.CompleteCallback(params, trace)
	if err != nil {
		return map[string]any{"status": "failed", "error": err.Error()}
	}
	return view
}

// CompleteCallback 处理 OAuth 回调（原始回调 URL 或参数 map）。
func (m *OAuthManager) CompleteCallback(raw any, state string) (map[string]any, error) {
	params := parseOAuthParams(raw)
	trace := params["login_trace_id"]
	if trace == "" {
		trace = params["state"]
	}
	if trace == "" {
		trace = strings.TrimSpace(state)
	}
	now := float64(time.Now().Unix())

	m.mu.Lock()
	m.pruneLocked(now)
	if trace == "" {
		pending := []string{}
		for sid, s := range m.sessions {
			if s.Status == "pending" {
				pending = append(pending, sid)
			}
		}
		if len(pending) == 1 {
			trace = pending[0]
		}
	}
	if trace == "" {
		m.mu.Unlock()
		return nil, BadRequest("回调链接中缺少 login_trace_id / state")
	}
	s := m.sessions[trace]
	if s == nil {
		m.mu.Unlock()
		return nil, NotFound("授权会话不存在或已过期")
	}
	if s.Status != "pending" || s.Claimed {
		view := m.viewLocked(s)
		m.mu.Unlock()
		return view, nil
	}
	s.Claimed = true
	m.mu.Unlock()

	acct, err := m.exchange(s, params)
	var view map[string]any
	if err != nil {
		m.mu.Lock()
		s.Status = "failed"
		s.Error = err.Error()
		s.TerminalAt = float64(time.Now().Unix())
		m.retire(s)
		view = m.viewLocked(s)
		m.mu.Unlock()
		return view, nil
	}

	var saved map[string]any
	if m.OnComplete != nil {
		saved, err = m.OnComplete(acct)
	}
	m.mu.Lock()
	if err != nil {
		s.Status = "failed"
		s.Error = err.Error()
	} else {
		s.Status = "complete"
		s.Account = saved
	}
	s.TerminalAt = float64(time.Now().Unix())
	m.retire(s)
	view = m.viewLocked(s)
	m.mu.Unlock()
	return view, nil
}

func pickString(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(m[k]); s != "" {
			return s
		}
	}
	return ""
}

func pickText(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s := strings.TrimSpace(str(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

func (m *OAuthManager) exchange(s *OAuthSession, params map[string]string) (*Account, error) {
	if params["error"] != "" {
		return nil, AuthError("授权被拒绝或取消")
	}
	if code := params["error_code"]; code != "" && code != "0" {
		return nil, AuthError("授权被拒绝或取消")
	}
	screenName := ""
	if raw := params["userInfo"]; raw != "" {
		var info map[string]any
		if json.Unmarshal([]byte(raw), &info) == nil {
			screenName = pickText(info, "ScreenName", "screenName", "UserName", "userName")
		}
	}
	host := oauthDefaultAPI
	if rawHost := strings.TrimSpace(params["host"]); rawHost != "" {
		if !strings.Contains(rawHost, "://") {
			rawHost = "https://" + rawHost
		}
		if u, err := url.Parse(rawHost); err == nil {
			hn := strings.ToLower(u.Hostname())
			if hn == "api.trae.cn" || hn == "api.trae.com.cn" {
				host = "https://" + hn
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var token, refresh, uid, name string
	if infoRaw := strings.TrimSpace(params["authCodeInfo"]); infoRaw != "" {
		var info map[string]any
		if err := json.Unmarshal([]byte(infoRaw), &info); err != nil {
			return nil, BadRequest("authCodeInfo JSON 无效")
		}
		authCode := pickText(info, "AuthCode", "authCode", "code")
		if authCode == "" {
			return nil, BadRequest("回调中缺少 AuthCode")
		}
		payload := map[string]any{
			"ClientID": CLIENT_ID, "AuthCode": authCode,
			"CodeVerifier": s.Verifier, "DeviceInfo": s.DeviceInfo,
			"IDEVersion": APP_VERSION,
		}
		headers := map[string]string{
			"Content-Type": "application/json", "Accept": "application/json",
			"x-cloudide-token": "", "User-Agent": USER_AGENT,
		}
		parsed, err := m.client.requestJSON(ctx, "", "", "", http.MethodPost, host+PATH_OAUTH_EXCHANGE, headers, payload, 30*time.Second)
		if err != nil {
			return nil, err
		}
		root := mapFrom(parsed)
		if root == nil {
			root = map[string]any{}
		}
		token = pickText(root, "Token", "token", "AccessToken", "accessToken", "access_token")
		refresh = pickText(root, "RefreshToken", "refreshToken", "refresh_token")
		uid = pickText(root, "UserID", "userId", "user_id", "uid")
		name = pickText(root, "ScreenName", "screenName", "UserName", "userName", "name")
		if token == "" {
			return nil, AuthError("ExchangeToken 未返回 access_token")
		}
		if uid == "" {
			if u, n, err := m.client.FetchUserInfo(ctx, token, 15*time.Second); err == nil {
				uid = u
				if name == "" {
					name = n
				}
			}
		}
		expiresAt := msToEpoch(firstNonNil(root, "TokenExpireAt", "tokenExpireAt", "ExpiredAt", "expiredAt"))
		if expiresAt == 0 {
			expiresAt = normalizeExpiresAt(nil, token)
		}
		refreshExpires := msToEpoch(firstNonNil(root, "RefreshExpireAt", "refreshExpireAt", "RefreshExpiredAt"))
		return buildOAuthAccount(s, uid, name, token, refresh, expiresAt, refreshExpires, screenName), nil
	}

	token = pickString(params, "accessToken", "access_token", "userJwt", "user_jwt")
	refresh = pickString(params, "refreshToken", "refresh_token")
	if token == "" {
		return nil, BadRequest("回调中缺少 authCodeInfo 或 accessToken")
	}
	uid, fetched := "", ""
	if u, n, err := m.client.FetchUserInfo(ctx, token, 15*time.Second); err == nil {
		uid, fetched = u, n
	}
	name = fetched
	if name == "" {
		name = screenName
	}
	if name == "" {
		name = uid
	}
	return buildOAuthAccount(s, uid, name, token, refresh, normalizeExpiresAt(nil, token), 0, screenName), nil
}

func buildOAuthAccount(s *OAuthSession, uid, name, token, refresh string, expiresAt, refreshExpires int64, _ string) *Account {
	if uid == "" {
		sum := sha256.Sum256([]byte(token))
		uid = "trae-" + fmt.Sprintf("%x", sum[:6])
	}
	if strings.TrimSpace(name) == "" {
		name = uid
	}
	if name == "" {
		name = "Trae 账号"
	}
	return &Account{
		UID: uid, Nickname: name, AccessToken: token, RefreshToken: refresh,
		ExpiresAt: expiresAt, RefreshExpiresAt: refreshExpires,
		DeviceID: s.DeviceID, MachineID: s.MachineID, Source: "oauth",
		UpdatedAt: time.Now().Unix(),
	}
}

var _ = errors.New
