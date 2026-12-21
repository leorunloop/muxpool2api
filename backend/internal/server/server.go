// Package server 组装 muxpool2api Go 后端的 HTTP 处理器。
//
// M5 起 Go 单二进制承接全部路由：/health、前端静态托管（内嵌 Vue 3）、面板鉴权、
// 控制面、数据面与协议转换全在进程内完成，不再有回退上游；任何未命中路由
// 一律返回统一 404 JSON。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/rs/xid"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// 服务标识，出现在 /health 与启动日志中。
const (
	// ServiceName 是服务名。
	ServiceName = "muxpool2api"
	// BackendName 标识当前实现语言。
	BackendName = "go"
)

// requestIDKey 是请求追踪 ID 在 context 中的键。
type ctxKey string

const requestIDKey ctxKey = "request_id"

// RequestID 读取中间件注入的追踪 ID，缺失时返回空串。
func RequestID(ctx context.Context) string {
	if value, ok := ctx.Value(requestIDKey).(string); ok {
		return value
	}
	return ""
}

// Gateway 是整个后端的 HTTP 入口。
type Gateway struct {
	cfg      *config.Config
	assets   fs.FS
	settings *core.Settings
	sessions *core.Sessions
	logs     *core.LogStore
	logger   *slog.Logger
	data     *DataPlane
	limiter  *loginLimiter
	trusted  trustedProxies

	// shutdown 是 /shutdown 成功后异步触发的退出回调（main.go 注入）。
	shutdownMu sync.Mutex
	shutdown   func()
}

// SetShutdownFunc 注入 /shutdown 回调；nil 表示未启用（handler 返回 503）。
func (g *Gateway) SetShutdownFunc(fn func()) {
	g.shutdownMu.Lock()
	defer g.shutdownMu.Unlock()
	g.shutdown = fn
}

// takeShutdownFunc 取出并消费回调，保证一次进程只触发一次关闭。
func (g *Gateway) takeShutdownFunc() func() {
	g.shutdownMu.Lock()
	defer g.shutdownMu.Unlock()
	fn := g.shutdown
	g.shutdown = nil
	return fn
}

// New 组装网关；logger 为 nil 时使用 slog.Default()。
func New(
	cfg *config.Config,
	assets fs.FS,
	settings *core.Settings,
	sessions *core.Sessions,
	logs *core.LogStore,
	logger *slog.Logger,
) *Gateway {
	if logger == nil {
		logger = slog.Default()
	}
	gateway := &Gateway{
		cfg:      cfg,
		assets:   assets,
		settings: settings,
		sessions: sessions,
		logs:     logs,
		logger:   logger,
		limiter:  newLoginLimiter(),
		trusted:  parseTrustedProxies(cfg.TrustedProxies),
	}
	gateway.data = newDataPlane(cfg, settings, sessions, logger)
	return gateway
}

// Close 回收网关持有的后台资源：数据面的后台循环与连接池、任务调度器
// 与更新检查器。应在 http.Server.Shutdown 之后调用。
func (g *Gateway) Close() {
	if g.data != nil {
		g.data.Close()
	}
}

// ServeHTTP 为每个请求注入追踪 ID，并兜住 panic 避免整个进程退出。
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestID := xid.New().String()
	w.Header().Set("X-Request-Id", requestID)
	// 同一个 ID 也写进请求头，回退代理转发时上游 Python 能接到一致的追踪 ID。
	r.Header.Set("X-Request-Id", requestID)
	r = r.WithContext(context.WithValue(r.Context(), requestIDKey, requestID))

	// 数据面 /v1/*（含 pinned /u/<ref>/v1/*）统一允许跨域读取。
	if strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/u/") {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	// CORS 预检直接应答，不进入业务鉴权与路由。
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers",
			"Authorization, Content-Type, X-API-Key, X-Realm, X-Identity, X-Conversation-ID, X-Panel-Token, Anthropic-Version, Anthropic-Beta")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	defer func() {
		if recovered := recover(); recovered != nil {
			g.logger.Error("请求处理 panic", "request_id", requestID, "path", r.URL.Path, "panic", fmt.Sprint(recovered))
			writeError(w, http.StatusInternalServerError, "internal server error", "server_error")
		}
	}()

	g.route(w, r)
}

// route 是全部路由的分派表，顺序刻意按当前规范 do_GET 保持一致：
// 前端托管与 /health 在面板口令闸门之前，面板管理路由在闸门之后。
func (g *Gateway) route(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	// 任何越界/隐藏文件名一律 404，绝不把仓库文件当静态资源吐出去。
	if isUnsafePath(path) {
		g.notFound(w, r)
		return
	}

	switch {
	case path == "/health":
		g.handleHealth(w, r)
	case isLegacyPath(path):
		g.notFound(w, r)
	case path == "/next" || strings.HasPrefix(path, "/next/"):
		g.redirectToRoot(w, r)
	case path == "/" || path == "/dashboard" || path == "/ui":
		g.serveIndex(w, r)
	case strings.HasPrefix(path, "/assets/") || path == "/favicon.ico" || path == "/favicon.svg":
		g.serveAsset(w, r)
	case path == "/panel/status":
		g.handlePanelStatus(w, r)
	case path == "/panel/login":
		g.requireMethod(w, r, http.MethodPost, g.handlePanelLogin)
	case path == "/panel/logout":
		g.requireMethod(w, r, http.MethodPost, g.handlePanelLogout)
	case path == "/panel/password":
		g.requireMethod(w, r, http.MethodPost, g.handlePanelPassword)
	case path == "/settings":
		g.requireMethod(w, r, http.MethodGet, g.handleSettings)
	case path == "/settings/save":
		g.requireMethod(w, r, http.MethodPost, g.handleSettingsSave)
	case path == "/settings/reveal":
		g.requireMethod(w, r, http.MethodGet, g.handleSettingsReveal)
	case path == "/settings/restriction/reset":
		g.requireMethod(w, r, http.MethodPost, g.handleRestrictionReset)
	case path == "/console/state":
		g.requireMethod(w, r, http.MethodGet, g.handleConsoleState)
	case path == "/console/toggle":
		g.requireMethod(w, r, http.MethodPost, g.handleConsoleToggle)
	case path == "/shutdown":
		g.requireMethod(w, r, http.MethodPost, g.handleShutdown)
	case path == "/logs":
		g.requireMethod(w, r, http.MethodGet, g.handleLogs)
	case path == "/logs/export":
		g.requireMethod(w, r, http.MethodGet, g.handleLogsExport)
	case path == "/logs/clear":
		g.requireMethod(w, r, http.MethodPost, g.handleLogsClear)
	default:
		// 面板闸门先过：未登录者拿不到 accounts/usage 等管理数据。
		if isPanelRoute(path) && !g.authorized(r) {
			writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
			return
		}
		// CodeArts 管理路由（面板闸门已过）与公开 OAuth 回调（非面板路由）。
		if g.data != nil && strings.HasPrefix(path, "/codearts") && g.data.codeartsAdminRoute(w, r) {
			return
		}
		if g.data != nil && path == "/oauth/callback" && g.data.codeartsOAuthCallback(w, r) {
			return
		}
		// Trae 管理路由（面板闸门已过）。
		if g.data != nil && strings.HasPrefix(path, "/trae") && g.data.traeAdminRoute(w, r) {
			return
		}
		// 账号池/派发/协议转换全部在 Go 侧完成；未命中路由统一 404。
		if g.data != nil && g.data.Route(w, r) {
			return
		}
		g.notFound(w, r)
	}
}

// syncPoolExpiringFirst 把 settings.json 的 global_expiring_first 同步到账号池。
// 未显式配置时默认开启（true），确保开箱即用按临期梯队消耗。
func syncPoolExpiringFirst(pool *core.Pool, settings *core.Settings) {
	if pool == nil {
		return
	}
	enabled := true
	if settings != nil {
		if data, err := settings.Load(); err == nil && data != nil {
			if _, exists := data["global_expiring_first"]; exists {
				enabled = core.RawBool(data, "global_expiring_first")
			}
		}
	}
	pool.SetGlobalExpiringFirst(enabled)
}

// newDataPlane 组装数据面：账号池、风控、身份注册表与协议转换。
func newDataPlane(cfg *config.Config, settings *core.Settings, sessions *core.Sessions, logger *slog.Logger) *DataPlane {
	pool := core.NewPool(cfg.AccountsDir)
	if err := pool.Load(); err != nil {
		logger.Warn("账号池加载存在错误", "err", err)
	}
	syncPoolExpiringFirst(pool, settings)
	dp := NewDataPlane(cfg, pool, core.NewGovernor(), settings, sessions, netx.NewRegistry(), logger)
	// 自建网关/联调时可把 WorkBuddy 聊天端点整体指向 mock 或中转。
	dp.upstreamOverride = strings.TrimSpace(os.Getenv("MUXPOOL2API_CHAT_UPSTREAM"))
	// 预热任务调度器：启动后即按持久化的开关跑 ticker，/tasks 等路由复用同一实例。
	tasksInit(dp)
	// 预热后台更新检查器：与 /updates 路由复用同一单例（默认关闭，
	// 开启后启动补检 + 24h 节流），避免首个面板轮询才发现服务未起。
	dp.updatesService()
	return dp
}

// handleRestrictionReset 解除 Go 侧全池风控 hold，并把池内所有受限账号的
// restrictedUntil 清零落盘（按当前规范/settings/restriction/reset）。
func (g *Gateway) handleRestrictionReset(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}
	d := g.data
	if d == nil {
		writeError(w, http.StatusInternalServerError, "data plane unavailable", "server_error")
		return
	}
	if d.gov != nil {
		d.gov.ResetRestriction()
	}
	cleared, saveFailed := 0, 0
	if d.pool != nil {
		for _, acc := range d.pool.Accounts() {
			if acc == nil || acc.RestrictedUntil <= 0 {
				continue
			}
			acc.ClearRestricted()
			cleared++
			if err := d.pool.Save(acc); err != nil {
				saveFailed++
				g.logger.Warn("重置受限账号落盘失败", "uid", acc.UID, "err", err)
			}
		}
	}
	payload := map[string]any{
		"ok":                true,
		"message":           "风控连坐暂停已立即解除 / Restriction hold cleared",
		"restriction_holds": map[string]any{},
		"cleared_accounts":  cleared,
		"save_failed":       saveFailed,
	}
	if d.gov != nil {
		payload["held"] = d.gov.RestrictionHeld()
		payload["hold_remaining_s"] = int(d.gov.RestrictionHoldRemaining().Seconds())
	}
	writeJSON(w, http.StatusOK, payload)
}

// notFound 输出按当前规范一致的 404 JSON。
func (g *Gateway) notFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "not found", "not_found_error")
}

// requireMethod 在方法不匹配时按当前契约返回 404（那些路径只在 do_POST 注册）。
func (g *Gateway) requireMethod(w http.ResponseWriter, r *http.Request, method string, handler http.HandlerFunc) {
	if r.Method != method {
		g.notFound(w, r)
		return
	}
	handler(w, r)
}

// authorized 报告请求是否携带有效面板会话；管理接口在调用前先过这一关。
func (g *Gateway) authorized(r *http.Request) bool {
	return g.sessions.Valid(panelToken(r))
}

// errorBody 是统一错误结构 {"error": {...}}。
type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    int    `json:"code"`
}

// writeError 输出统一 JSON 错误。
func writeError(w http.ResponseWriter, status int, message, errType string) {
	writeJSON(w, status, errorBody{Error: errorDetail{Message: message, Type: errType, Code: status}})
}

// writeJSON 输出 JSON 响应并显式设置长度，便于前端与测试断言。
func writeJSON(w http.ResponseWriter, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, `{"error":{"message":"internal server error","type":"server_error","code":500}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil && !errors.Is(err, http.ErrHandlerTimeout) {
		// 客户端提前断开时无需再补救，保持静默。
		return
	}
}
