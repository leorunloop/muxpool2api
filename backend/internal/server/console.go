package server

import "net/http"

// consoleState 是 GET /console/state 的 JSON 响应体，字段与 Python
// `_get_console_state`（现有实现）一致。
type consoleState struct {
	Supported bool   `json:"supported"`
	Mode      string `json:"mode"`
	Visible   bool   `json:"visible"`
}

// consoleToggleResult 是 POST /console/toggle 的 JSON 响应体。
// `/console/toggle` 是 #427 之后保留的兼容端点：控制台改成了浏览器里的
// 运行日志窗口，服务端不再显隐原生控制台窗口。
type consoleToggleResult struct {
	OK      bool   `json:"ok"`
	Mode    string `json:"mode"`
	URL     string `json:"url"`
	Visible bool   `json:"visible"`
}

// shutdownResult 是 POST /shutdown 成功后返回的 JSON，按当前规范`_route_shutdown`。
type shutdownResult struct {
	OK           bool `json:"ok"`
	ShuttingDown bool `json:"shutting_down"`
}

// handleConsoleState 返回控制台能力状态，实现`_get_console_state`。
// 该路由绕过 Gateway 的默认面板闸门，所以这里必须自己过面板口令鉴权
// （与 handleSettings / handleRestrictionReset 相同）。
func (g *Gateway) handleConsoleState(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}
	writeJSON(w, http.StatusOK, consoleStatePayload())
}

// handleConsoleToggle 返回 `/console/toggle` 的兼容响应，实现// `_route_console_toggle`。路由同样绕过默认闸门，需自行鉴权。
func (g *Gateway) handleConsoleToggle(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}
	// Python 把 /console/toggle 列在 BODYLESS_PANEL_POSTS 里：不解析请求体，
	// 面板照旧发来的 `{}` 直接丢弃即可，不能因为 body 不是合法 JSON 而报错。
	writeJSON(w, http.StatusOK, consoleTogglePayload())
}

// handleShutdown 响应面板顶栏的「关闭服务」，实现`_route_shutdown`。
//
// 当前版本先回 200 {"ok":true,"shutting_down":true}，再由后台线程延迟退出。
// Go 版同样先写响应并 Flush，然后才在独立 goroutine 里调用注入的退出回调，
// 绝不在 handler 内直接 os.Exit。
//
// 退出回调由 takeShutdownFunc 消费，只能成功一次：回调未注入（nil）或已被
// 前一次请求取走时，返回 503，错误体为
// {"error":{"message":"shutdown not available","type":"server_error","code":503}}。
func (g *Gateway) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}
	fn := g.takeShutdownFunc()
	if fn == nil {
		writeError(w, http.StatusServiceUnavailable, "shutdown not available", "server_error")
		return
	}
	writeJSON(w, http.StatusOK, shutdownResult{OK: true, ShuttingDown: true})
	// 尽最大努力把响应推给客户端，免得进程退出时连接里还压着未发出的 body。
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	go fn()
}
