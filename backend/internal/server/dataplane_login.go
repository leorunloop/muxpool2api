package server

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
	"muxpool2api/backend/internal/provider/workbuddy"
)

// 登录契约常量按当前规范现有实现。
const (
	// LoginPending 是上游 auth/token 的「还在等浏览器登录」业务码（LOGIN_PENDING）。
	LoginPending = 11217
	// LoginTTLSeconds 是一次登录会话的最长等待时间（LOGIN_TTL_SECONDS）。
	LoginTTLSeconds = 600

	loginStartPath  = "/accounts/login/start"
	loginPollPath   = "/accounts/login/poll"
	loginCancelPath = "/accounts/login/cancel"

	loginAuthStatePath   = "/v2/plugin/auth/state"
	loginAuthTokenPath   = "/v2/plugin/auth/token" //nolint:gosec // G101: 路径常量，不是凭据
	loginAccountPath     = "/v2/plugin/login/account"
	loginSlotAuto        = "auto"
	loginStartTimeout    = 30 * time.Second
	loginPollTimeout     = 30 * time.Second
	loginProfileTimeout  = 15 * time.Second
	loginMaxResponseBody = 4 << 20
)

// loginSession 是一次进行中的登录上下文，语义按当前规范_LOGIN_CTX 的表项。
type loginSession struct {
	Created   time.Time
	Platform  string
	Realm     string
	ProxySlot string
	Proxy     string
	AutoSlot  bool
}

// loginStore 保存某个 DataPlane 的待完成登录；DataPlane 结构体不归本文件改，
// 因此状态放在按实例索引的注册表里。
type loginStore struct {
	mu       sync.Mutex
	sessions map[string]*loginSession
	reserved map[string]bool
}

var loginStores sync.Map // map[*DataPlane]*loginStore

func (d *DataPlane) loginStateStore() *loginStore {
	if existing, ok := loginStores.Load(d); ok {
		return existing.(*loginStore)
	}
	created := &loginStore{
		sessions: map[string]*loginSession{},
		reserved: map[string]bool{},
	}
	actual, _ := loginStores.LoadOrStore(d, created)
	return actual.(*loginStore)
}

func (d *DataPlane) loginNow() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (s *loginStore) put(state string, session *loginSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[state] = session
}

func (s *loginStore) get(state string) *loginSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[state]
}

func (s *loginStore) remove(state string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[state]; !ok {
		return false
	}
	delete(s.sessions, state)
	return true
}

func (s *loginStore) release(slotID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.reserved, slotID)
}

// routeLogin 是登录路由入口；路径不属于登录路由时返回 false。
func (d *DataPlane) routeLogin(w http.ResponseWriter, r *http.Request, path string) bool {
	switch path {
	case loginStartPath:
		d.handleLoginStart(w, r)
	case loginPollPath:
		d.handleLoginPoll(w, r)
	case loginCancelPath:
		d.handleLoginCancel(w, r)
	default:
		return false
	}
	return true
}

type loginProxyChoice struct {
	slotID   string
	proxyURL string
	auto     bool
}

// loginBaseURL 返回登录 API 的基址：优先 upstreamOverride（测试/本地覆盖），
// 否则按 Python get_realm_config(realm)["chat_upstream"] 的语义：
// intl 固定 workbuddy.ai，cn 取 netx 的 CN chat base（含 MUXPOOL2API_CN_CHAT_UPSTREAM 覆盖）。
func (d *DataPlane) loginBaseURL(realm string) string {
	if base := strings.TrimRight(strings.TrimSpace(d.upstreamOverride), "/"); base != "" {
		return base
	}
	// Python 的登录上游只看 realm 的 chat_upstream，不随平台变；用 CLI 产品
	// 取端点可保证 cn 走 CN_CHAT_BASE，而不会因 platform=vscode 偏到别的主机。
	if base, err := netx.Endpoint(realm, core.ProductCLI); err == nil && strings.TrimSpace(base) != "" {
		return strings.TrimRight(base, "/")
	}
	return strings.TrimRight(core.RealmConfig(realm).ChatUpstream, "/")
}

// loginProxyLabel 把代理 URL 归约成 host:port 形式，按当前规范egress_exit 的输出。
func loginProxyLabel(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	probe := raw
	if !strings.Contains(probe, "://") {
		probe = "http://" + probe
	}
	parsed, err := url.Parse(probe)
	if err != nil || parsed.Host == "" {
		return raw
	}
	return parsed.Host
}

// resolveLoginProxy 按 Python _login_proxy 规则解析 proxySlot：
// 空 → 直连；具体 id 必须存在且启用；"auto" 从未被占用的启用槽里随机挑一个。
func (d *DataPlane) resolveLoginProxy(wanted string) (loginProxyChoice, error) {
	wanted = strings.TrimSpace(wanted)
	if wanted == "" {
		return loginProxyChoice{}, nil
	}
	slots := core.ProxySlots(d.proxySlotsDir())
	if wanted != loginSlotAuto {
		for _, slot := range slots {
			if slot.Enabled && strings.TrimSpace(slot.ID) == wanted {
				return loginProxyChoice{slotID: strings.TrimSpace(slot.ID), proxyURL: slot.URL}, nil
			}
		}
		return loginProxyChoice{}, fmt.Errorf("proxy slot %s does not exist or is disabled", wanted)
	}

	store := d.loginStateStore()
	store.mu.Lock()
	defer store.mu.Unlock()

	taken := map[string]bool{}
	if d.pool != nil {
		for _, account := range d.pool.Accounts() {
			if id := strings.TrimSpace(account.ProxySlot); id != "" {
				taken[id] = true
			}
		}
	}
	now := d.loginNow()
	for _, session := range store.sessions {
		if now.Sub(session.Created) > time.Duration(LoginTTLSeconds)*time.Second {
			continue
		}
		if id := strings.TrimSpace(session.ProxySlot); id != "" {
			taken[id] = true
		}
	}
	for id := range store.reserved {
		taken[id] = true
	}
	candidates := make([]core.ProxySlot, 0, len(slots))
	for _, slot := range slots {
		id := strings.TrimSpace(slot.ID)
		if !slot.Enabled || id == "" || strings.TrimSpace(slot.URL) == "" || taken[id] {
			continue
		}
		candidates = append(candidates, slot)
	}
	if len(candidates) == 0 {
		return loginProxyChoice{auto: true}, nil
	}
	pick := candidates[0]
	if index, err := cryptorand.Int(cryptorand.Reader, big.NewInt(int64(len(candidates)))); err == nil {
		pick = candidates[index.Int64()]
	}
	store.reserved[strings.TrimSpace(pick.ID)] = true
	return loginProxyChoice{slotID: strings.TrimSpace(pick.ID), proxyURL: pick.URL, auto: true}, nil
}

// loginJSON 解析上游 JSON；payload 可能是 data 或错误体。
func loginJSON(raw []byte) (map[string]any, error) {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// loginUpstreamError 把非 2xx 的上游响应当成可读错误文本。
func loginUpstreamError(status int, raw []byte) string {
	if payload, err := loginJSON(raw); err == nil {
		for _, key := range []string{"msg", "message", "error"} {
			if text, ok := payload[key].(string); ok && strings.TrimSpace(text) != "" {
				return fmt.Sprintf("HTTP %d: %s", status, strings.TrimSpace(text))
			}
		}
	}
	text := strings.TrimSpace(string(raw))
	if len(text) > 300 {
		text = text[:300]
	}
	if text == "" {
		return fmt.Sprintf("HTTP %d", status)
	}
	return fmt.Sprintf("HTTP %d: %s", status, text)
}

// loginDo 发一次登录相关的上游请求。proxy 为空走直连；有 registry 时复用它
// 的隔离连接池（按凭证摘要分池，匿名登录用 state 的摘要）。
func (d *DataPlane) loginDo(ctx context.Context, realm, proxyURL, credential, method, target string, headers map[string]string, body []byte, timeout time.Duration) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader) //nolint:gosec // G704: target 由 realm 白名单端点加固定路径拼成，state 已转义为查询参数
	if err != nil {
		return 0, nil, err
	}
	cfg := core.RealmConfig(realm)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", cfg.BillingUA)
	req.Header.Set("Origin", cfg.Origin)
	req.Header.Set("Referer", cfg.Origin+"/")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	client := &http.Client{Timeout: timeout}
	if d.registry != nil {
		pool, err := d.registry.Pool(netx.PoolConfig{
			AccountUID:       "login",
			CredentialDigest: workbuddy.CredentialDigest(credential),
			Proxy:            proxyURL,
			Timeout:          timeout,
		})
		if err != nil {
			return 0, nil, err
		}
		client = pool.HTTPClient()
	}
	resp, err := client.Do(req) //nolint:gosec // G704: 同上，请求目标是内置登录端点
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, loginMaxResponseBody))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, raw, nil
}

// loginString 取字符串字段的文本形式，nil/缺省返回空串。
func loginString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		return fmt.Sprint(typed)
	}
}

// loginPyText 按当前规范%s：缺省显示 None。
func loginPyText(value any) string {
	if value == nil {
		return "None"
	}
	return fmt.Sprint(value)
}

// loginCode 读取业务码；接受 JSON 数字或数字字符串。
func loginCode(value any) (int64, bool) {
	switch typed := value.(type) {
	case float64:
		return int64(typed), true
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case json.Number:
		parsed, err := typed.Int64()
		return parsed, err == nil
	case string:
		var parsed int64
		if _, err := fmt.Sscan(strings.TrimSpace(typed), &parsed); err == nil {
			return parsed, true
		}
		return 0, false
	default:
		return 0, false
	}
}

func (d *DataPlane) handleLoginStart(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}

	var payload struct {
		Platform  any             `json:"platform"`
		Realm     string          `json:"realm"`
		ProxySlot json.RawMessage `json:"proxySlot"`
	}
	if !accountsDecodeJSON(w, r, &payload) {
		return
	}

	slotID := ""
	if raw := bytes.TrimSpace(payload.ProxySlot); len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &slotID); err != nil {
			writeError(w, http.StatusBadRequest, "proxySlot must be a string", "invalid_request_error")
			return
		}
	}

	platform := "CLI"
	switch typed := payload.Platform.(type) {
	case nil:
	case string:
		if typed != "" {
			platform = typed
		}
	case bool:
		if typed {
			platform = "True"
		}
	default:
		platform = fmt.Sprint(typed)
	}

	realm := normalizeRealmAlias(payload.Realm)
	if realm == "" {
		realm = normalizeRealmAlias(d.activeRealm())
	}
	if realm != core.RealmCN && realm != core.RealmIntl {
		realm = core.RealmIntl
	}

	store := d.loginStateStore()
	choice, err := d.resolveLoginProxy(slotID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
		return
	}
	if choice.auto && choice.slotID != "" {
		defer store.release(choice.slotID)
	}

	base := d.loginBaseURL(realm)
	target := base + loginAuthStatePath + "?platform=" + url.QueryEscape(platform)
	status, raw, err := d.loginDo(r.Context(), realm, choice.proxyURL, "login-start", http.MethodPost, target, nil, []byte("{}"), loginStartTimeout)
	if err != nil {
		writeError(w, http.StatusBadGateway, "could not start login: "+err.Error(), "api_error")
		return
	}
	if status < 200 || status >= 300 {
		writeError(w, http.StatusBadGateway, "could not start login: "+loginUpstreamError(status, raw), "api_error")
		return
	}
	upstream, err := loginJSON(raw)
	if err != nil {
		writeError(w, http.StatusBadGateway, "could not start login: invalid upstream response", "api_error")
		return
	}
	data, _ := upstream["data"].(map[string]any)
	state, _ := data["state"].(string)
	authURL, _ := data["authUrl"].(string)
	if state == "" || authURL == "" {
		writeError(w, http.StatusBadGateway, "could not start login: auth/state returned no state/authUrl", "api_error")
		return
	}

	store.put(state, &loginSession{
		Created:   d.loginNow(),
		Platform:  platform,
		Realm:     realm,
		ProxySlot: choice.slotID,
		Proxy:     choice.proxyURL,
		AutoSlot:  choice.auto,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"state":     state,
		"authUrl":   authURL,
		"auth_url":  authURL,
		"realm":     realm,
		"platform":  platform,
		"proxySlot": choice.slotID,
		"proxy":     loginProxyLabel(choice.proxyURL),
	})
}

func (d *DataPlane) handleLoginPoll(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		accountsRequireMethod(w, r, http.MethodGet)
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}

	state := ""
	if r.Method == http.MethodGet {
		state = r.URL.Query().Get("state")
	} else {
		var payload struct {
			State any `json:"state"`
		}
		if !accountsDecodeJSON(w, r, &payload) {
			return
		}
		state = loginString(payload.State)
	}
	state = strings.TrimSpace(state)

	store := d.loginStateStore()
	session := store.get(state)
	if session == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "unknown",
			"message": "state not recognised - start the login again",
		})
		return
	}
	if d.loginNow().Sub(session.Created) > time.Duration(LoginTTLSeconds)*time.Second {
		store.remove(state)
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "expired",
			"message": "login window expired - start again",
		})
		return
	}

	base := d.loginBaseURL(session.Realm)
	target := base + loginAuthTokenPath + "?state=" + url.QueryEscape(state)
	status, raw, err := d.loginDo(r.Context(), session.Realm, session.Proxy, "login-poll:"+state, http.MethodGet, target, nil, nil, loginPollTimeout)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending", "message": "poll error: " + err.Error()})
		return
	}
	if status < 200 || status >= 300 {
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending", "message": "poll error: " + loginUpstreamError(status, raw)})
		return
	}
	upstream, err := loginJSON(raw)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending", "message": "poll error: invalid upstream response"})
		return
	}

	code, codeOK := loginCode(upstream["code"])
	if codeOK && code == LoginPending {
		message, _ := upstream["msg"].(string)
		if message == "" {
			message = "waiting for browser login"
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending", "message": message})
		return
	}
	if !codeOK || code != 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "code=" + loginPyText(upstream["code"]) + " msg=" + loginPyText(upstream["msg"]),
		})
		return
	}

	data, _ := upstream["data"].(map[string]any)
	token, _ := data["accessToken"].(string)
	if token == "" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending", "message": "waiting for token"})
		return
	}

	// 昵称是展示字段；profile 调用失败不影响登录结果（Python 同样吞掉异常）。
	nickname := ""
	profileURL := base + loginAccountPath + "?state=" + url.QueryEscape(state)
	if status, raw, err := d.loginDo(r.Context(), session.Realm, session.Proxy, "login-profile:"+token, http.MethodGet, profileURL, map[string]string{"Authorization": "Bearer " + token}, nil, loginProfileTimeout); err == nil && status >= 200 && status < 300 {
		if profile, err := loginJSON(raw); err == nil {
			if profileData, ok := profile["data"].(map[string]any); ok {
				nickname = loginString(profileData["nickname"])
			}
		}
	}

	uid := strings.TrimSpace(core.JWTUID(token))
	if uid == "" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "error", "message": "token has no subject claim"})
		return
	}
	nickname = strings.TrimSpace(nickname)
	if nickname == "" {
		nickname = accountsFirstRunes(uid, 8)
	}
	refreshToken, _ := data["refreshToken"].(string)
	expiresAt := core.NormalizeEpoch(data["expiresAt"])
	if expiresAt == 0 {
		expiresAt = core.JWTExp(token)
	}

	var existing *core.Account
	if d.pool != nil {
		existing = d.pool.Get(uid)
	}
	slotID := session.ProxySlot
	if session.AutoSlot && existing != nil && strings.TrimSpace(existing.ProxySlot) != "" {
		// 自动挑槽不该把已经绑定的账号改到别的出口。
		slotID = ""
	}
	account := &core.Account{
		UID:          uid,
		Realm:        session.Realm,
		Nickname:     nickname,
		Source:       core.SourceOAuth,
		Product:      core.ProductDesktop,
		Enabled:      true,
		TasksEnabled: true,
		AccessToken:  token,
		RefreshToken: refreshToken,
		ExpiresAt:    expiresAt,
		Weight:       1,
		ProxySlot:    slotID,
	}
	if existing != nil {
		// 按当前规范AccountPool.add：重新登录不该丢掉读到的额度/档位/签到与代理解绑信息。
		if isEmptyCredits(account.Credits) {
			account.Credits = existing.Credits
		}
		if isEmptyTier(account.Tier) {
			account.Tier = existing.Tier
		}
		if account.LastCheckin == "" {
			account.LastCheckin = existing.LastCheckin
		}
		if account.LastDailyChat == "" {
			account.LastDailyChat = existing.LastDailyChat
		}
		if account.ProxySlot == "" {
			account.ProxySlot = existing.ProxySlot
		}
		if account.Proxy == "" {
			account.Proxy = existing.Proxy
		}
	}
	if err := d.pool.Add(account); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save account: "+err.Error(), "api_error")
		return
	}
	if dir := d.proxySlotsDir(); dir != "" {
		core.ApplyProxySlots(d.pool, core.ProxySlots(dir))
	}
	store.remove(state)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"ok":      true,
		"account": d.accountPublicView(account),
	})
}

func (d *DataPlane) handleLoginCancel(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	var payload struct {
		State any `json:"state"`
	}
	if !accountsDecodeJSON(w, r, &payload) {
		return
	}
	state := strings.TrimSpace(loginString(payload.State))
	cancelled := d.loginStateStore().remove(state)
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": cancelled})
}

// isEmptyCredits 报告 credits 是否为空：nil、数字 0 或空串都算空。
func isEmptyCredits(v any) bool {
	switch c := v.(type) {
	case nil:
		return true
	case float64:
		return c == 0
	case int:
		return c == 0
	case string:
		return c == ""
	}
	return false
}

// isEmptyTier 报告 tier 是否为空。
func isEmptyTier(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	}
	return false
}
