//go:build !windows

package server

// consoleStatePayload 返回 GET /console/state 的响应。
// 当前版本自 #427 起在所有平台（macOS / Linux / 容器）都把控制台做成浏览器
// 里的运行日志窗口（现有实现 `_get_console_state`），不再有
// 「本平台不支持」的分支：supported 恒为 true、mode 恒为 "web"、visible 恒 false。
func consoleStatePayload() consoleState {
	return consoleState{Supported: true, Mode: "web", Visible: false}
}

// consoleTogglePayload 返回 POST /console/toggle 的兼容响应，与平台无关。
func consoleTogglePayload() consoleToggleResult {
	return consoleToggleResult{OK: true, Mode: "web", URL: "/", Visible: false}
}
