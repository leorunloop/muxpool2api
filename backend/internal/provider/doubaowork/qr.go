package doubaowork

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/netx"
)

// 豆包工作桌面版扫码登录（Passport QR Login）。
//
// 协议参考 github.com/yyydsz/doubao2api 的 manager/app/qr_login.py 与
// internal/server/qr.go：先向 Passport 申请二维码，轮询扫码状态；确认后跟随
// redirect 拿到 sessionid 等登录态 Cookie，再校验身份、抓取 web_id，最后以
// 现有 Cookie 账号形态入池。仅访问 *.doubao.com，避免 SSRF。
const (
	qrSessionTTL    = 180 * time.Second
	qrMinPollGap    = 5 * time.Second
	qrPassportUA    = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/147.0.0.0 Safari/537.36 SamanthaDoubao/2.32.6" //nolint:gosec // 公开的浏览器 UA，非凭据
	qrDefaultNamePx = "db-"
)

// 端点与 Cookie 归属域做成变量，便于单测指向 httptest 假上游。
var (
	passportBase   = "https://accounts.doubao.com/passport/web/" //nolint:gosec // 公开的 Passport 端点，非凭据
	doubaoHome     = "https://www.doubao.com/"
	doubaoChat     = "https://www.doubao.com/chat/"
	accountInfoURL = "https://www.doubao.com/passport/account/info/v2/"
	qrCookieHosts  = []string{"www.doubao.com", "accounts.doubao.com", "sso.doubao.com", "doubao.com"}
	// qrAllowLoopback 仅供单测放行 127.0.0.1/localhost 跳转与 Cookie 域。
	qrAllowLoopback = false
)

// qrParams 是 Passport 二维码接口的固定参数（对齐 doubao2api 的 QR_PARAMS）。
// aid=582478 是豆包工作桌面版，aid=497858 是网页版。
var qrParams = map[string]string{
	"aid":                    "582478",
	"language":               "zh",
	"next":                   "https://www.doubao.com/",
	"is_from_ttaccountsdk":   "1",
	"passport_jssdk_version": "4.4.6",
	"passport_jssdk_type":    "normal",
	"sdk_version":            "2.2.11-doubao.0",
	"pkg_type":               "release_version",
	"version_code":           "20800",
	"device_platform":        "desktop",
}

var webIDRe = regexp.MustCompile(`"web_id"\s*:\s*"?(\d{10,})"?`)

// qrSession 是一次扫码登录会话。
type qrSession struct {
	mu        sync.Mutex
	id        string
	proxySlot string
	token     string
	image     string // data:image/png;base64,...
	qrURL     string // qrcode_index_url（可直接编码为二维码的链接）
	status    string // waiting | scanned | confirmed | expired | cancelled
	message   string
	account   string
	nickname  string
	createdAt time.Time
	expireAt  time.Time
	lastPoll  time.Time
	busyCount int
	client    *http.Client
}

// trustedDoubaoURL 校验跳转目标只允许 https 且域名为 *.doubao.com。
func trustedDoubaoURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if qrAllowLoopback && (host == "127.0.0.1" || host == "localhost" || host == "::1" || host == "[::1]") {
		return u.Scheme == "http" || u.Scheme == "https"
	}
	if u.Scheme != "https" {
		return false
	}
	if u.Port() != "" && u.Port() != "443" {
		return false
	}
	return host == "doubao.com" || strings.HasSuffix(host, ".doubao.com") ||
		host == "bytedance.com" || strings.HasSuffix(host, ".bytedance.com")
}

// qrClient 构造带 CookieJar 与域名白名单的重定向校验的 HTTP 客户端。
func (s *Service) qrClient(proxySlot string) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 25 * time.Second, Jar: jar}
	if proxyURL := s.proxyURLForSlot(proxySlot); proxyURL != "" && s.registry != nil {
		pool, perr := s.registry.Pool(netx.PoolConfig{
			AccountUID: "doubaowork-qr-" + randomHex(6),
			Proxy:      proxyURL,
			Timeout:    poolTimeout,
		})
		if perr != nil {
			return nil, errUnavailable("获取扫码登录连接池失败：%v", perr)
		}
		client.Transport = pool.HTTPClient().Transport
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("扫码登录重定向次数过多")
		}
		if !trustedDoubaoURL(req.URL.String()) {
			return fmt.Errorf("扫码登录跳转到非豆包域名，已拦截：%s", req.URL.Host)
		}
		return nil
	}
	return client, nil
}

// qrGet 发起一次带豆包指纹头的 GET，返回状态码与响应体。
func (s *Service) qrGet(ctx context.Context, client *http.Client, rawurl string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", qrPassportUA)
	req.Header.Set("Referer", doubaoHome)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Encoding", "identity")
	if csrf := qrCSRFToken(client); csrf != "" {
		req.Header.Set("X-Tt-Passport-Csrf-Token", csrf)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, body, nil
}

// qrGetJSON 解析 JSON 对象响应。
func (s *Service) qrGetJSON(ctx context.Context, client *http.Client, rawurl string) (map[string]any, error) {
	status, body, err := s.qrGet(ctx, client, rawurl)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("豆包 Passport 返回 HTTP %d", status)
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, errors.New("豆包 Passport 返回非 JSON 数据")
	}
	return obj, nil
}

// qrCookieNames 返回 CookieJar 中已捕获的 Cookie 名（仅用于错误提示，不含值）。
func qrCookieNames(client *http.Client) []string {
	names := []string{}
	if client == nil || client.Jar == nil {
		return names
	}
	seen := map[string]bool{}
	for _, host := range qrCookieHosts {
		for _, c := range client.Jar.Cookies(&url.URL{Scheme: "https", Host: host}) {
			if c.Name != "" && !seen[c.Name] {
				seen[c.Name] = true
				names = append(names, c.Name)
			}
		}
	}
	return names
}

// qrCSRFToken 从 CookieJar 读取 passports 的 CSRF Token（如已下发）。
func qrCSRFToken(client *http.Client) string {
	if client == nil || client.Jar == nil {
		return ""
	}
	for _, host := range []string{"accounts.doubao.com", "www.doubao.com", "doubao.com"} {
		for _, c := range client.Jar.Cookies(&url.URL{Scheme: "https", Host: host}) {
			if c.Name == "passport_csrf_token" || c.Name == "passport_csrf_token_default" {
				if c.Value != "" {
					return c.Value
				}
			}
		}
	}
	return ""
}

func qrWithParams(base string, extra map[string]string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	q := u.Query()
	for k, v := range qrParams {
		q.Set(k, v)
	}
	for k, v := range extra {
		q.Set(k, v)
	}
	// Passport 要求每次请求带秒级时间戳，缺失会以 2035「非法请求」拒绝。
	q.Set("ts", strconv.FormatInt(time.Now().Unix(), 10))
	u.RawQuery = q.Encode()
	return u.String()
}

// QRStart 申请一张登录二维码，返回会话 id、二维码图片与可编码链接。
func (s *Service) QRStart(ctx context.Context, proxySlot string) (map[string]any, error) {
	proxySlot = strings.TrimSpace(proxySlot)
	now := time.Now()
	// 复用仍在有效期且同代理槽的二维码，避免重复打开弹窗时频繁请求 Passport 触发 2156 频控。
	s.qrMu.Lock()
	for _, v := range s.qrSessions {
		v.mu.Lock()
		reusable := v.proxySlot == proxySlot &&
			(v.status == "waiting" || v.status == "scanned") &&
			v.expireAt.After(now.Add(30*time.Second))
		if reusable {
			reused := qrSessionResultLocked(v)
			v.mu.Unlock()
			s.qrMu.Unlock()
			return reused, nil
		}
		v.mu.Unlock()
	}
	s.qrMu.Unlock()

	client, err := s.qrClient(proxySlot)
	if err != nil {
		return nil, err
	}
	// 预热首页，尽量先拿到 passport_csrf_token 等基础 Cookie（失败不阻断）。
	_, _, _ = s.qrGet(ctx, client, doubaoHome)

	// aid=582478 为豆包工作桌面版；命中 2156 时换网页版 aid=497858 再试一次。
	var data map[string]any
	var lastErr error
	var lastEC int
	var lastDesc string
	for _, aid := range []string{"582478", "497858"} {
		obj, err := s.qrGetJSON(ctx, client, qrWithParams(passportBase+"get_qrcode/", map[string]string{"aid": aid}))
		if err != nil {
			lastErr = err
			continue
		}
		d, _ := obj["data"].(map[string]any)
		if d == nil {
			lastErr = fmt.Errorf("响应缺少 data")
			continue
		}
		if ec := intOrZero(d["error_code"]); ec != 0 {
			desc := str(d["description"])
			if desc == "" {
				desc = str(obj["message"])
			}
			lastEC, lastDesc = ec, desc
			slog.Warn("doubaowork get_qrcode 失败", "aid", aid, "ec", ec, "desc", desc)
			if ec == 2156 {
				continue
			}
			return nil, errUpstream(fmt.Sprintf("豆包拒绝生成二维码：%s", desc), 502, "")
		}
		slog.Info("doubaowork get_qrcode 成功", "aid", aid)
		data = d
		break
	}
	if data == nil {
		if lastEC != 0 {
			return nil, errUpstream(fmt.Sprintf("豆包拒绝生成二维码：%s", lastDesc), 502, "")
		}
		return nil, errUnavailable("申请豆包二维码失败：%v", lastErr)
	}
	token := str(data["token"])
	image := str(data["qrcode"])
	if image == "" {
		image = str(data["base64_image"])
	}
	qrURL := str(data["qrcode_index_url"])
	if token == "" || (image == "" && qrURL == "") {
		return nil, errUpstream("豆包二维码响应缺少 token 或图片", 502, "")
	}

	expireAt := now.Add(qrSessionTTL)
	if exp := intOrZero(data["expire_time"]); exp > 0 {
		if t := time.Unix(int64(exp), 0); t.After(now) && t.Before(now.Add(10*time.Minute)) {
			expireAt = t
		}
	}
	sess := &qrSession{
		id:        randomHex(16),
		proxySlot: proxySlot,
		token:     token,
		image:     image,
		qrURL:     qrURL,
		status:    "waiting",
		createdAt: now,
		expireAt:  expireAt,
		client:    client,
	}
	s.qrMu.Lock()
	if s.qrSessions == nil {
		s.qrSessions = map[string]*qrSession{}
	}
	for id, v := range s.qrSessions {
		v.mu.Lock()
		stale := now.Sub(v.createdAt) > 10*time.Minute || now.After(v.expireAt.Add(2*time.Minute))
		v.mu.Unlock()
		if stale {
			delete(s.qrSessions, id)
		}
	}
	s.qrSessions[sess.id] = sess
	s.qrMu.Unlock()

	return map[string]any{
		"id":         sess.id,
		"status":     "waiting",
		"image":      image,
		"qrcode_url": qrURL,
		"expires_at": expireAt.Unix(),
	}, nil
}

// QRPoll 查询扫码状态；确认后自动抓取登录态并入池。
func (s *Service) QRPoll(ctx context.Context, id string) (map[string]any, error) {
	id = strings.TrimSpace(id)
	s.qrMu.Lock()
	sess := s.qrSessions[id]
	s.qrMu.Unlock()
	if sess == nil {
		return nil, errBadRequestMsg("扫码会话不存在或已过期，请刷新二维码")
	}

	now := time.Now()
	sess.mu.Lock()
	if sess.status == "confirmed" || sess.status == "expired" || sess.status == "cancelled" {
		res := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return res, nil
	}
	// 官方 expire_time 常仅 60s；留 15s 宽限，避免刚扫码确认就被本地判过期。
	if now.After(sess.expireAt.Add(15 * time.Second)) {
		sess.status = "expired"
		sess.token = ""
		sess.image = ""
		res := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return res, nil
	}
	if !sess.lastPoll.IsZero() && now.Sub(sess.lastPoll) < qrMinPollGap {
		res := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return res, nil
	}
	sess.lastPoll = now
	token := sess.token
	client := sess.client
	sessID := sess.id
	busyCount := sess.busyCount
	sess.mu.Unlock()

	obj, err := s.qrGetJSON(ctx, client, qrWithParams(passportBase+"check_qrconnect/", map[string]string{"token": token}))
	if err != nil {
		sess.mu.Lock()
		// 上游瞬时失败不结束会话，返回当前状态让前端继续轮询。
		sess.message = "轮询扫码状态失败：" + err.Error()
		res := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return res, nil
	}
	data, _ := obj["data"].(map[string]any)
	if data == nil {
		sess.mu.Lock()
		sess.message = "豆包扫码状态返回异常"
		res := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return res, nil
	}
	slog.Info("doubaowork qr-poll", "session", sessID, "status", str(data["status"]), "ec", intOrZero(data["error_code"]), "busy", busyCount)
	if ec := intOrZero(data["error_code"]); ec != 0 {
		sess.mu.Lock()
		if sess.status == "cancelled" || sess.status == "confirmed" {
			res := qrSessionResultLocked(sess)
			sess.mu.Unlock()
			return res, nil
		}
		if ec == 2156 {
			sess.busyCount++
			slog.Warn("doubaowork check_qrconnect 触发 2156 频控", "busy", sess.busyCount, "session", sessID)
			// Passport 同 IP 频控：指数退避并保持 waiting，不把临时限流当成可见错误。
			wait := time.Duration(3+sess.busyCount*2) * time.Second
			if wait > 12*time.Second {
				wait = 12 * time.Second
			}
			sess.lastPoll = now.Add(wait)
			if sess.busyCount >= 5 {
				sess.message = "豆包风控限流，正在自动重试…"
			} else {
				sess.message = ""
			}
			res := qrSessionResultLocked(sess)
			sess.mu.Unlock()
			return res, nil
		}
		sess.message = fmt.Sprintf("豆包状态查询失败（%d）：%s", ec, str(data["description"]))
		res := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return res, nil
	}

	mapped := mapQRStatus(str(data["status"]))
	if mapped == "confirmed" {
		accountName, nickname, ferr := s.qrFinalize(ctx, client, data)
		sess.mu.Lock()
		if sess.status == "cancelled" {
			res := qrSessionResultLocked(sess)
			sess.mu.Unlock()
			return res, nil
		}
		sess.busyCount = 0
		if ferr != nil {
			slog.Warn("doubaowork 扫码入池失败", "session", sessID, "err", ferr)
			sess.message = ferr.Error()
		} else {
			sess.status = "confirmed"
			sess.account = accountName
			sess.nickname = nickname
			sess.token = ""
			sess.message = ""
		}
		res := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return res, nil
	}

	sess.mu.Lock()
	if sess.status == "cancelled" || sess.status == "confirmed" {
		res := qrSessionResultLocked(sess)
		sess.mu.Unlock()
		return res, nil
	}
	sess.busyCount = 0
	sess.message = ""
	switch mapped {
	case "scanned":
		sess.status = "scanned"
	case "expired":
		sess.status = "expired"
		sess.token = ""
	case "cancelled":
		sess.status = "cancelled"
		sess.token = ""
	default:
		sess.status = "waiting"
	}
	res := qrSessionResultLocked(sess)
	sess.mu.Unlock()
	return res, nil
}

// qrFinalize 在扫码确认后抓取 Cookie、校验身份并写入账号池。
func (s *Service) qrFinalize(ctx context.Context, client *http.Client, data map[string]any) (string, string, error) {
	if redirect := str(data["redirect_url"]); redirect != "" {
		target := redirect
		if u, err := url.Parse(redirect); err == nil && !u.IsAbs() {
			if base, perr := url.Parse(passportBase); perr == nil {
				target = base.ResolveReference(u).String()
			}
		}
		if trustedDoubaoURL(target) {
			_, _, _ = s.qrGet(ctx, client, target)
		}
	}

	uid, nickname, matchedAID := "", "", "582478"
	for _, aid := range []string{"582478", "497858"} {
		obj, err := s.qrGetJSON(ctx, client, accountInfoURL+"?aid="+aid+"&real_aid="+aid+"&account_sdk_source=web&sdk_version=2.2.5")
		if err != nil {
			continue
		}
		user, _ := obj["data"].(map[string]any)
		if user == nil {
			continue
		}
		cand := str(user["user_id_str"])
		if cand == "" {
			cand = str(user["user_id"])
		}
		if isDigits(cand) && cand != "" && cand != "0" {
			uid = cand
			nickname = firstNonEmpty(str(user["name"]), str(user["screen_name"]))
			matchedAID = aid
			break
		}
	}

	deviceID, webID := "", ""
	if _, body, err := s.qrGet(ctx, client, doubaoChat); err == nil {
		if m := webIDRe.FindStringSubmatch(string(body)); len(m) == 2 {
			deviceID, webID = m[1], m[1]
		}
	}

	cookie := s.qrCookieString(client)
	if !hasLoginCookie(cookie) {
		names := qrCookieNames(client)
		slog.Warn("doubaowork 扫码确认但缺少 sessionid", "cookie_names", names)
		return "", "", fmt.Errorf("扫码已确认，但未获取到 sessionid 登录态（已捕获：%s），请刷新二维码重试", strings.Join(names, ","))
	}

	name := strings.TrimSpace(nickname)
	if name == "" {
		name = qrDefaultNamePx
		if len(uid) >= 6 {
			name += uid[len(uid)-6:]
		} else {
			name += randomHex(3)
		}
	}

	a, err := s.Upsert(name, cookie, deviceID, webID, matchedAID, "")
	if err != nil {
		return "", "", fmt.Errorf("扫码成功但账号入池失败：%w", err)
	}
	return a.Name, nickname, nil
}

// qrCookieString 从 CookieJar 汇总豆包相关域名的 Cookie。
func (s *Service) qrCookieString(client *http.Client) string {
	if client.Jar == nil {
		return ""
	}
	seen := map[string]bool{}
	parts := []string{}
	for _, host := range qrCookieHosts {
		u := &url.URL{Scheme: "https", Host: host}
		for _, c := range client.Jar.Cookies(u) {
			if c.Name == "" || seen[c.Name] {
				continue
			}
			seen[c.Name] = true
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	return strings.Join(parts, "; ")
}

// QRCancel 取消一次扫码会话。
func (s *Service) QRCancel(id string) map[string]any {
	id = strings.TrimSpace(id)
	s.qrMu.Lock()
	if sess, ok := s.qrSessions[id]; ok {
		sess.mu.Lock()
		sess.status = "cancelled"
		sess.token = ""
		sess.mu.Unlock()
		delete(s.qrSessions, id)
	}
	s.qrMu.Unlock()
	return map[string]any{"ok": true, "id": id, "status": "cancelled"}
}

func qrSessionResultLocked(sess *qrSession) map[string]any {
	out := map[string]any{
		"id":         sess.id,
		"status":     sess.status,
		"message":    sess.message,
		"account":    sess.account,
		"nickname":   sess.nickname,
		"expires_at": sess.expireAt.Unix(),
	}
	if sess.image != "" {
		out["image"] = sess.image
	}
	if sess.qrURL != "" {
		out["qrcode_url"] = sess.qrURL
	}
	return out
}

// mapQRStatus 把 Passport 状态归一化为内部状态。
func mapQRStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "new", "0", "1", "waiting":
		return "waiting"
	case "scanning", "scanned", "2", "5":
		return "scanned"
	case "confirmed", "success", "3", "6":
		return "confirmed"
	case "expired", "4", "7":
		return "expired"
	case "canceled", "cancelled", "8":
		return "cancelled"
	default:
		return "waiting"
	}
}

func intOrZero(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		var i int
		_, _ = fmt.Sscanf(strings.TrimSpace(n), "%d", &i)
		return i
	default:
		return 0
	}
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
