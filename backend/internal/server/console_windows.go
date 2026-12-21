//go:build windows

package server

// consoleStatePayload 返回 GET /console/state 的响应。
// 当前版本自 #427 起连 Windows 也统一走网页日志窗口（不再 AllocConsole /
// ShowWindow 原生控制台），所以 Windows 的响应与其它平台完全一致：
// supported=true、mode="web"、visible=false。
func consoleStatePayload() consoleState {
	return consoleState{Supported: true, Mode: "web", Visible: false}
}

// consoleTogglePayload 返回 POST /console/toggle 的兼容响应。
// Windows 上同样不调用任何 Win32 控制台 API：保留该端点只为兼容旧面板。
func consoleTogglePayload() consoleToggleResult {
	return consoleToggleResult{OK: true, Mode: "web", URL: "/", Visible: false}
}
