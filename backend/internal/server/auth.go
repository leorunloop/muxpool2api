package server

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
)

// 面板会话相关常量。
const (
	// panelTokenHeader 是面板令牌请求头；当前版本刻意不支持把 token 放 query。
	panelTokenHeader = "X-Panel-Token" //nolint:gosec // G101: 这是请求头名称，不是凭据本身。
	// loginWindow 是登录限流窗口。
	loginWindow = time.Minute
	// loginMaxAttempts 是窗口内允许的失败次数。
	loginMaxAttempts = 5
	// maxBodyBytes 限制请求体大小，避免超大 JSON 拖垮内存。
	maxBodyBytes = 1 << 20
)

// panelStatusResponse 按当前规范 /panel/status。
type panelStatusResponse struct {
	PanelPasswordRequired  bool `json:"panel_password_required"`
	PanelPasswordIsDefault bool `json:"panel_password_is_default"`
	Authenticated          bool `json:"authenticated"`
	CryptoOK               bool `json:"crypto_ok"`
	APIKeySet              bool `json:"api_key_set"`
}

// panelToken 从请求头读取面板令牌。
func panelToken(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get(panelTokenHeader))
}

// handlePanelStatus 返回面板登录状态（免鉴权）。
func (g *Gateway) handlePanelStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		g.notFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, panelStatusResponse{
		PanelPasswordRequired:  true,
		PanelPasswordIsDefault: g.settings.PanelPasswordIsDefault(),
		Authenticated:          g.authorized(r),
		CryptoOK:               true,
		APIKeySet:              g.apiKeyRequired(),
	})
}

// handlePanelLogin 校验口令并签发新令牌（免鉴权）。
func (g *Gateway) handlePanelLogin(w http.ResponseWriter, r *http.Request) {
	ip := g.clientIP(r)
	if !g.limiter.allow(ip) {
		retryAfter := g.limiter.retryAfter(ip)
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeError(
			w,
			http.StatusTooManyRequests,
			"too many login attempts, please wait "+strconv.Itoa(retryAfter)+"s",
			"rate_limit_error",
		)
		return
	}

	payload := struct {
		Password string `json:"password"`
	}{}
	if err := decodeJSON(r, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body", "invalid_request_error")
		return
	}

	ok, err := g.settings.VerifyPanelPassword(payload.Password)
	if err != nil {
		g.logger.Error("校验面板口令失败", "tag", "panel", "error", err)
		writeError(w, http.StatusInternalServerError, "panel password check failed", "server_error")
		return
	}
	if !ok {
		g.limiter.record(ip)
		g.logger.Warn("面板登录失败", "tag", "panel", "ip", ip)
		writeError(w, http.StatusUnauthorized, "invalid panel password", "invalid_request_error")
		return
	}

	g.limiter.reset(ip)
	token := g.sessions.Create()
	g.logger.Info("面板登录成功", "tag", "panel", "ip", ip)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                     true,
		"token":                  token,
		"using_default_password": g.settings.PanelPasswordIsDefault(),
	})
}

// handlePanelLogout 注销当前令牌。
func (g *Gateway) handlePanelLogout(w http.ResponseWriter, r *http.Request) {
	g.sessions.Revoke(panelToken(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePanelPassword 修改面板口令并落盘。
func (g *Gateway) handlePanelPassword(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}

	payload := struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}{}
	if err := decodeJSON(r, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body", "invalid_request_error")
		return
	}

	ok, err := g.settings.VerifyPanelPassword(payload.Current)
	if err != nil {
		g.logger.Error("校验当前口令失败", "tag", "panel", "error", err)
		writeError(w, http.StatusInternalServerError, "panel password check failed", "server_error")
		return
	}
	if !ok {
		writeError(w, http.StatusUnauthorized, "current password is wrong", "invalid_request_error")
		return
	}
	if len([]rune(payload.New)) < core.MinPanelPasswordLen {
		writeError(w, http.StatusBadRequest, "new password must be at least 4 characters", "invalid_request_error")
		return
	}
	if err := g.settings.SetPanelPassword(payload.New); err != nil {
		g.logger.Error("写入面板口令失败", "tag", "panel", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to save panel password", "server_error")
		return
	}
	// 改成非默认口令后强制所有浏览器重新登录，避免旧会话继续可用。
	if payload.New != core.DefaultPanelPassword {
		g.sessions.RevokeAll()
	}
	token := g.sessions.Create()
	g.logger.Info("面板口令已更新", "tag", "panel", "using_default", payload.New == core.DefaultPanelPassword)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                     true,
		"token":                  token,
		"using_default_password": payload.New == core.DefaultPanelPassword,
	})
}

// decodeJSON 解析受限长度的 JSON 请求体。
func decodeJSON(r *http.Request, target any) error {
	if r.Body == nil {
		return io.EOF
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.UseNumber()
	return dec.Decode(target)
}

// clientIP 取客户端地址：默认只信 TCP 直连来源；
// 仅当直连方命中 MUXPOOL2API_TRUSTED_PROXIES 时才采信 X-Forwarded-For 的第一段，
// 否则 --lan 模式下任何人伪造该头就能给每个请求换一个"新 IP"绕过登录限流。
func (g *Gateway) clientIP(r *http.Request) string {
	remote := hostOnly(r.RemoteAddr)
	if g.trusted.empty() || !g.trusted.contains(remote) {
		return remote
	}
	forwarded := r.Header.Get("X-Forwarded-For")
	if forwarded == "" {
		return remote
	}
	first, _, _ := strings.Cut(forwarded, ",")
	if candidate := strings.TrimSpace(first); candidate != "" {
		return candidate
	}
	return remote
}

// hostOnly 去掉 host:port 里的端口部分。
func hostOnly(address string) string {
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	return address
}

// loginLimiter 是内存登录限流器：每个 IP 每分钟最多 5 次失败。
type loginLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
}

// newLoginLimiter 创建限流器。
func newLoginLimiter() *loginLimiter {
	return &loginLimiter{attempts: make(map[string][]time.Time)}
}

// allow 报告该 IP 当前是否还被允许尝试登录。
func (l *loginLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.pruneLocked(key)) < loginMaxAttempts
}

// record 记录一次失败尝试。
func (l *loginLimiter) record(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts[key] = append(l.pruneLocked(key), time.Now())
}

// reset 在登录成功后清空该 IP 的失败计数。
func (l *loginLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, key)
}

// retryAfter 返回距离窗口释放还需等待的秒数（至少 1 秒）。
func (l *loginLimiter) retryAfter(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	remaining := l.pruneLocked(key)
	if len(remaining) == 0 {
		return 1
	}
	wait := time.Until(remaining[0].Add(loginWindow))
	if wait < time.Second {
		return 1
	}
	return int(wait.Seconds()) + 1
}

// pruneLocked 丢弃窗口外的记录并返回窗口内记录。
func (l *loginLimiter) pruneLocked(key string) []time.Time {
	cutoff := time.Now().Add(-loginWindow)
	kept := l.attempts[key][:0]
	for _, at := range l.attempts[key] {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(l.attempts, key)
		return nil
	}
	l.attempts[key] = kept
	return kept
}
