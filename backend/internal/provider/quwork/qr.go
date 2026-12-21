package quwork

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// QuWork 微信扫码授权登录。
//
// 上游（new-api 形态）的网页登录流程：
//  1. GET  {api}/api/oauth/wechat/url            → data.url 为 open.weixin.qq.com 的 qrconnect 链接（带 state）；
//  2. GET  qrconnect 页面                        → 页面内嵌扫码会话 uuid；
//  3. GET  https://open.weixin.qq.com/connect/qrcode/<uuid> → 二维码图片；
//  4. 长轮询 https://lp.open.weixin.qq.com/connect/l/qrconnect?uuid=<uuid>
//     → wx_errcode: 408 等待扫码 / 404 已扫码待确认 / 405 确认成功（附带 wx_code）/ 403 取消或过期；
//  5. GET  {api}/api/oauth/web-wechat?code=<code>&state=<state> → data.user 与 data.token（登录态）。
//
// 因此无需浏览器也能在服务端完成整条链路：只要拿到 405 里的 wx_code 即可换取登录态，
// 再用登录态读取该用户的 API Key（sk-），以 source=qrcode 入池。
const (
	qrSessionTTL = 180 * time.Second
	qrBrowserUA  = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36" //nolint:gosec // 公开浏览器 UA，非凭据
	qrPollHold   = 25 * time.Second
)

// 端点与开关做成变量，便于单测指向 httptest 假上游。
var (
	epOAuthWechatURL  = "/api/oauth/wechat/url"
	epOAuthWebWechat  = "/api/oauth/web-wechat"
	epTokenList       = "/api/token/?p=0&size=100" //nolint:gosec // G101: 这是接口路径，不是凭据
	epTokenCreate     = "/api/token/"
	wxQrcodeBase      = "https://open.weixin.qq.com/connect/qrcode/"
	wxLongPollBase    = "https://lp.open.weixin.qq.com/connect/l/qrconnect"
	qrAllowLoopback   = false
	qrAPIHostOverride []string
)

var (
	uuidInQRCode  = regexp.MustCompile(`connect/qrcode/([A-Za-z0-9_-]{8,64})`)
	uuidAssignRe  = regexp.MustCompile(`uuid=([A-Za-z0-9_-]{8,64})`)
	wxErrCodeRe   = regexp.MustCompile(`wx_errcode\s*=\s*(\d+)`)
	wxCodePayload = regexp.MustCompile(`wx_code\s*=\s*'([^']*)'`)
)

// qrSession 是一次扫码授权会话（以微信 uuid 为 id）。
type qrSession struct {
	mu        sync.Mutex
	id        string
	state     string
	proxySlot string
	qrURL     string
	image     string
	status    string
	message   string
	nickname  string
	createdAt time.Time
	expireAt  time.Time
	polling   bool
}

// qrRandomHex 生成 n 字节随机十六进制串（用于连接池隔离名）。
func qrRandomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func (s *Service) qrHosts() []string {
	if len(qrAPIHostOverride) > 0 {
		return qrAPIHostOverride
	}
	return AccountHosts()
}

// qrTrustedURL 校验扫码相关外部链接：只允许 https，域名为微信官方站点或 QuWork 上游
// 接口域名（测试可放行 loopback）。
func (s *Service) qrTrustedURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if qrAllowLoopback && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
		return u.Scheme == "http" || u.Scheme == "https"
	}
	if u.Scheme != "https" {
		return false
	}
	if host == "open.weixin.qq.com" || host == "lp.open.weixin.qq.com" {
		return true
	}
	for _, apiHost := range s.qrHosts() {
		if h, err := url.Parse(apiHost); err == nil && strings.ToLower(h.Hostname()) == host {
			return true
		}
	}
	return false
}

// resolveQRProxy 将前端传入的代理槽 ID 解析为实际代理 URL（若已是 URL 则透传，未命中则走直连）。
func (s *Service) resolveQRProxy(proxySlot string) string {
	slot := strings.TrimSpace(proxySlot)
	if slot == "" {
		return ""
	}
	if strings.Contains(slot, "://") {
		return slot
	}
	for _, sl := range core.ProxySlots(s.accountsDir) {
		if sl.ID == slot && sl.Enabled {
			return strings.TrimSpace(sl.URL)
		}
	}
	return ""
}

// qrGet 用匿名连接池拉取扫码相关页面/长轮询结果。
func (s *Service) qrGet(ctx context.Context, proxySlot, rawURL string, timeout time.Duration) ([]byte, error) {
	if !s.qrTrustedURL(rawURL) {
		return nil, errBadRequest("拒绝访问不受信任的扫码地址：%s", rawURL)
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errBadRequest("构造扫码请求失败：%v", err)
	}
	req.Header.Set("User-Agent", qrBrowserUA)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")

	pool, perr := s.registry.Pool(netx.PoolConfig{
		AccountUID: "quwork-qr-" + qrRandomHex(6),
		Proxy:      s.resolveQRProxy(proxySlot),
		Timeout:    poolTimeout,
	})
	if perr != nil {
		return nil, errUnavailable("获取扫码连接池失败：%v", perr)
	}
	client := pool.HTTPClient()
	if client == nil {
		client = &http.Client{}
	}
	ctx2, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := client.Do(req.WithContext(ctx2))
	if err != nil {
		// 长轮询超时属于正常现象，交由调用方按「继续等待」处理。
		if ctx2.Err() == context.DeadlineExceeded {
			return nil, errUnavailable("扫码状态查询超时")
		}
		return nil, errUnavailable("连不上微信扫码服务：%v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, accountBodyMax))
	if err != nil {
		return nil, errUnavailable("读取扫码响应失败：%v", err)
	}
	if resp.StatusCode >= 400 {
		return nil, errUpstream(fmt.Sprintf("微信扫码服务返回 HTTP %d", resp.StatusCode), resp.StatusCode, "")
	}
	return raw, nil
}

// QRStart 申请一张微信登录二维码，返回可直接渲染的图片地址与轮询 id。
func (s *Service) QRStart(ctx context.Context, proxySlot string) (map[string]any, error) {
	proxySlot = strings.TrimSpace(proxySlot)
	now := time.Now()

	// 复用仍在有效期内、同代理槽且尚未完成的会话，避免频繁向上游申请二维码。
	s.qrMu.Lock()
	for _, sess := range s.qrSessions {
		sess.mu.Lock()
		reusable := sess.proxySlot == proxySlot &&
			(sess.status == "waiting" || sess.status == "scanned") &&
			sess.expireAt.After(now.Add(30*time.Second))
		if reusable {
			out := qrSessionResultLocked(sess)
			sess.mu.Unlock()
			s.qrMu.Unlock()
			return out, nil
		}
		sess.mu.Unlock()
	}
	s.qrMu.Unlock()

	qrURL, state, err := s.qrFetchLoginURL(ctx, proxySlot)
	if err != nil {
		return nil, err
	}
	uuid, err := s.qrFetchUUID(ctx, proxySlot, qrURL)
	if err != nil {
		return nil, err
	}

	sess := &qrSession{
		id:        uuid,
		state:     state,
		proxySlot: proxySlot,
		qrURL:     qrURL,
		image:     wxQrcodeBase + uuid,
		status:    "waiting",
		message:   "请使用微信扫描二维码",
		createdAt: now,
		expireAt:  now.Add(qrSessionTTL),
	}
	s.qrMu.Lock()
	if s.qrSessions == nil {
		s.qrSessions = map[string]*qrSession{}
	}
	for id, v := range s.qrSessions {
		v.mu.Lock()
		stale := v.expireAt.Before(now)
		v.mu.Unlock()
		if stale {
			delete(s.qrSessions, id)
		}
	}
	s.qrSessions[sess.id] = sess
	s.qrMu.Unlock()

	sess.mu.Lock()
	out := qrSessionResultLocked(sess)
	sess.mu.Unlock()
	return out, nil
}

// qrFetchLoginURL 向上游申请微信登录地址，返回 qrconnect 链接与其 state。
func (s *Service) qrFetchLoginURL(ctx context.Context, proxySlot string) (string, string, error) {
	var lastErr error
	for _, host := range s.qrHosts() {
		raw, err := s.qrGet(ctx, proxySlot, strings.TrimRight(host, "/")+epOAuthWechatURL, 15*time.Second)
		if err != nil {
			lastErr = err
			continue
		}
		var parsed map[string]any
		if jerr := json.Unmarshal(raw, &parsed); jerr != nil {
			lastErr = errUpstream("微信登录地址接口返回了非 JSON 响应", 0, "")
			continue
		}
		if !truthy(parsed["success"]) {
			msg := mapStr(parsed, "message", "msg")
			if msg == "" {
				msg = "获取微信登录地址失败"
			}
			lastErr = errUpstream(msg, 502, "")
			continue
		}
		data, _ := parsed["data"].(map[string]any)
		link := strings.TrimSpace(mapStr(data, "url", "qrcode_url"))
		if link == "" {
			lastErr = errUpstream("微信登录地址接口未返回 url", 502, "")
			continue
		}
		state := ""
		if u, uerr := url.Parse(link); uerr == nil {
			state = u.Query().Get("state")
		}
		return link, state, nil
	}
	if lastErr == nil {
		lastErr = errUnavailable("无法获取微信登录地址")
	}
	return "", "", lastErr
}

// qrFetchUUID 打开 qrconnect 页面并从页面里解析出扫码会话 uuid。
func (s *Service) qrFetchUUID(ctx context.Context, proxySlot, qrURL string) (string, error) {
	page, err := s.qrGet(ctx, proxySlot, qrURL, 20*time.Second)
	if err != nil {
		return "", err
	}
	html := string(page)
	if m := uuidInQRCode.FindStringSubmatch(html); len(m) == 2 {
		return m[1], nil
	}
	for _, m := range uuidAssignRe.FindAllStringSubmatch(html, -1) {
		if len(m) == 2 && strings.TrimSpace(m[1]) != "" {
			return m[1], nil
		}
	}
	return "", errUpstream("微信登录页未包含二维码会话标识", 502, "")
}

// QRPoll 查询一次扫码状态；命中 405 时完成换取登录态与入池。
func (s *Service) QRPoll(ctx context.Context, id string) (map[string]any, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errBadRequest("缺少扫码会话 id")
	}
	s.qrMu.Lock()
	sess := s.qrSessions[id]
	s.qrMu.Unlock()
	if sess == nil {
		return map[string]any{
			"status":  "expired",
			"message": "二维码已过期，请重新生成",
		}, nil
	}

	sess.mu.Lock()
	if sess.status == "confirmed" || sess.status == "expired" {
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	}
	if time.Now().After(sess.expireAt) {
		sess.status = "expired"
		sess.message = "二维码已过期，请重新生成"
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	}
	if sess.polling {
		// 已有一次长轮询在进行中，直接返回当前状态，避免重复占用上游连接。
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	}
	sess.polling = true
	proxySlot, state := sess.proxySlot, sess.state
	sess.mu.Unlock()

	defer func() {
		sess.mu.Lock()
		sess.polling = false
		sess.mu.Unlock()
	}()

	raw, err := s.qrGet(ctx, proxySlot,
		fmt.Sprintf("%s?uuid=%s&_=%d", wxLongPollBase, url.QueryEscape(id), time.Now().UnixMilli()),
		qrPollHold)
	if err != nil {
		// 长轮询超时/网络抖动不算错误，保持等待状态让前端继续轮询。
		sess.mu.Lock()
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	}

	body := string(raw)
	errcode := 0
	if m := wxErrCodeRe.FindStringSubmatch(body); len(m) == 2 {
		if v, convErr := strconv.Atoi(m[1]); convErr == nil {
			errcode = v
		}
	}
	switch errcode {
	case 408:
		sess.mu.Lock()
		sess.status = "waiting"
		sess.message = "请使用微信扫描二维码"
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	case 404:
		sess.mu.Lock()
		sess.status = "scanned"
		sess.message = "已扫码，请在手机上确认登录"
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	case 403:
		sess.mu.Lock()
		sess.status = "expired"
		sess.message = "二维码已取消或过期，请重新生成"
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	case 405:
		code := ""
		if m := wxCodePayload.FindStringSubmatch(body); len(m) == 2 {
			code = m[1]
		}
		if code == "" {
			sess.mu.Lock()
			out := qrSessionResultLocked(sess)
			sess.mu.Unlock()
			return out, nil
		}
		return s.qrComplete(ctx, sess, code, state)
	default:
		sess.mu.Lock()
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	}
}

// qrComplete 用微信回调 code 换取登录态，读取 API Key 后入池。
func (s *Service) qrComplete(ctx context.Context, sess *qrSession, code, state string) (map[string]any, error) {
	exchangePath := fmt.Sprintf("%s?code=%s&state=%s", epOAuthWebWechat,
		url.QueryEscape(code), url.QueryEscape(state))

	var data map[string]any
	var lastErr error
	for _, host := range s.qrHosts() {
		raw, err := s.qrGet(ctx, sess.proxySlot, strings.TrimRight(host, "/")+exchangePath, 20*time.Second)
		if err != nil {
			lastErr = err
			continue
		}
		var parsed map[string]any
		if jerr := json.Unmarshal(raw, &parsed); jerr != nil {
			lastErr = errUpstream("微信登录回调返回了非 JSON 响应", 0, "")
			continue
		}
		if !truthy(parsed["success"]) {
			msg := mapStr(parsed, "message", "msg")
			if msg == "" {
				msg = "微信登录失败"
			}
			lastErr = errUpstream(msg, 502, "")
			continue
		}
		data, _ = parsed["data"].(map[string]any)
		lastErr = nil
		break
	}
	if lastErr != nil {
		sess.mu.Lock()
		sess.status = "failed"
		sess.message = "微信登录换取登录态失败：" + lastErr.Error()
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	}
	if data == nil {
		data = map[string]any{}
	}
	if bind := strings.TrimSpace(str(data["bind_type"])); bind == "need_bind" {
		sess.mu.Lock()
		sess.status = "failed"
		sess.message = "该微信尚未绑定 QuWork 账号，请先在网页端完成绑定后再扫码"
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	}

	token := strings.TrimSpace(firstNonEmptyStr(str(data["token"]), str(data["access_token"])))
	user, _ := data["user"].(map[string]any)
	if user == nil {
		user = map[string]any{}
	}
	if token == "" {
		token = strings.TrimSpace(mapStr(user, "token", "accessToken", "access_token"))
	}
	if token == "" {
		sess.mu.Lock()
		sess.status = "failed"
		sess.message = "微信登录未返回登录态 token"
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	}

	apiKey, keyErr := s.qrEnsureAPIKey(ctx, sess.proxySlot, token)

	session := map[string]any{
		"accessToken": token,
		"user":        user,
	}
	auth := BuildAuthFromSession(apiKey, session, "qrcode", "", "")
	acct, created, uerr := s.Upsert(auth, nil)
	if uerr != nil {
		sess.mu.Lock()
		sess.status = "failed"
		sess.message = "账号入池失败：" + uerr.Error()
		out := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return out, nil
	}
	if sess.proxySlot != "" && !strings.Contains(sess.proxySlot, "://") {
		_, _ = s.SetProxySlot(acct.UID, sess.proxySlot)
	}
	if acct.AccessToken != "" {
		_, _ = s.fetchBalance(ctx, acct, 10*time.Second)
	}
	s.InvalidateOverview()
	s.InvalidateModels()

	verb := "已更新"
	if created {
		verb = "已新增"
	}
	msg := "扫码授权成功，" + verb + " QuWork 账号：" + acct.Nickname
	if keyErr != nil {
		msg += "（未能自动获取 API Key：" + keyErr.Error() + "，请手动补充）"
	}

	sess.mu.Lock()
	sess.status = "confirmed"
	sess.message = msg
	sess.nickname = acct.Nickname
	out := qrSessionResultLocked(sess)
	out["ok"] = true
	out["account"] = s.publicOf(acct)
	sess.mu.Unlock()
	return out, nil
}

// qrEnsureAPIKey 用登录态读取该用户可用的 sk- 令牌；没有则尝试创建一个。
func (s *Service) qrEnsureAPIKey(ctx context.Context, proxySlot, token string) (string, error) {
	if key := qrPickAPIKey(s.qrTokenJSON(ctx, proxySlot, token, http.MethodGet, epTokenList, nil, 15*time.Second)); key != "" {
		return key, nil
	}
	payload := map[string]any{
		"name":            "muxpool2api-" + time.Now().Format("20060102"),
		"remain_quota":    -1,
		"expired_time":    -1,
		"unlimited_quota": true,
	}
	if key := qrPickAPIKey(s.qrTokenJSON(ctx, proxySlot, token, http.MethodPost, epTokenCreate, payload, 15*time.Second)); key != "" {
		return key, nil
	}
	// 新建接口可能只返回成功而不回带 key，再列一次。
	if key := qrPickAPIKey(s.qrTokenJSON(ctx, proxySlot, token, http.MethodGet, epTokenList, nil, 15*time.Second)); key != "" {
		return key, nil
	}
	return "", errUpstream("未能读取到可用的 API Key", 0, "")
}

// qrTokenJSON 携带登录态访问账户接口，返回完整 JSON 对象（保留 data 为数组的情形）。
func (s *Service) qrTokenJSON(ctx context.Context, proxySlot, token, method, path string, payload any, timeout time.Duration) (map[string]any, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errAuth("缺少登录态 token", 401)
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	var body []byte
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, errBadRequest("请求体不是合法 JSON")
		}
		body = raw
	}
	acct := &Account{UID: "quwork-qr-key-" + qrRandomHex(4), AccessToken: token, Proxy: s.resolveQRProxy(proxySlot)}
	var lastErr error
	for _, host := range s.qrHosts() {
		ctx2, cancel := context.WithTimeout(ctx, timeout)
		resp, err := s.doHTTP(ctx2, acct, token, method, strings.TrimRight(host, "/")+path, accountHeaders(token), body)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, accountBodyMax))
		_ = resp.Body.Close()
		cancel()
		if rerr != nil {
			lastErr = errUnavailable("读取 QuWork 账户响应失败：%v", rerr)
			continue
		}
		if resp.StatusCode >= 400 {
			lastErr = responseError(resp, raw)
			continue
		}
		var parsed map[string]any
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 {
			if jerr := json.Unmarshal(trimmed, &parsed); jerr != nil {
				lastErr = errUpstream("QuWork 返回了非 JSON 响应", 0, "")
				continue
			}
		}
		if parsed == nil {
			parsed = map[string]any{}
		}
		if !truthy(parsed["success"]) {
			msg := mapStr(parsed, "message", "msg")
			if msg == "" {
				msg = "请求失败"
			}
			lastErr = errUpstream(msg, 400, "")
			continue
		}
		return parsed, nil
	}
	if lastErr == nil {
		lastErr = errUnavailable("无法连接 QuWork 账户服务")
	}
	return nil, lastErr
}

// qrPickAPIKey 从 /api/token 响应里挑一个可用（启用优先）的 sk- 令牌。
func qrPickAPIKey(data map[string]any, err error) string {
	if err != nil || data == nil {
		return ""
	}
	var items []any
	if arr, ok := data["data"].([]any); ok {
		items = arr
	} else if obj, ok := data["data"].(map[string]any); ok {
		if arr, ok := obj["items"].([]any); ok {
			items = arr
		} else if arr, ok := obj["records"].([]any); ok {
			items = arr
		} else {
			items = []any{obj}
		}
	} else if key := strings.TrimSpace(mapStr(data, "key")); key != "" {
		return key
	}

	var fallback string
	if key := strings.TrimSpace(mapStr(data, "key")); key != "" {
		fallback = key
	}
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		key := strings.TrimSpace(mapStr(m, "key"))
		if key == "" {
			continue
		}
		if fallback == "" {
			fallback = key
		}
		st, has := m["status"]
		if !has {
			return key
		}
		if b, isBool := st.(bool); isBool {
			if b {
				return key
			}
			continue
		}
		if toFloat(st) == 1 {
			return key
		}
	}
	return fallback
}

// QRCancel 放弃一次扫码会话。
func (s *Service) QRCancel(id string) map[string]any {
	id = strings.TrimSpace(id)
	s.qrMu.Lock()
	sess, ok := s.qrSessions[id]
	if ok {
		delete(s.qrSessions, id)
	}
	s.qrMu.Unlock()
	if ok {
		sess.mu.Lock()
		sess.status = "cancelled"
		sess.mu.Unlock()
	}
	return map[string]any{"ok": true, "status": "cancelled"}
}

// qrSessionResultLocked 组装给前端的会话快照（调用方持有 sess.mu）。
func qrSessionResultLocked(sess *qrSession) map[string]any {
	return map[string]any{
		"ok":         true,
		"id":         sess.id,
		"status":     sess.status,
		"state":      sess.status,
		"message":    sess.message,
		"qrcode_url": sess.qrURL,
		"image":      sess.image,
		"expires_at": sess.expireAt.Unix(),
	}
}
