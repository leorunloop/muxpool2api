package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"muxpool2api/backend/internal/updater"
)

// updatesRoute 处理 /updates 与 /updates/* 五个路由。
// 面板会话闸门已在 Gateway 层做过；这里再复核一次，测试直接调 Route 时也安全。
func (d *DataPlane) updatesRoute(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if path != "/updates" && !strings.HasPrefix(path, "/updates/") {
		return false
	}
	if d.sessions == nil || !d.sessions.Valid(panelToken(r)) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return true
	}

	svc := d.updatesService()
	switch path {
	case "/updates":
		if r.Method != http.MethodGet {
			writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
			return true
		}
		writeJSON(w, http.StatusOK, svc.Status())
	case "/updates/backups":
		if r.Method != http.MethodGet {
			writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
			return true
		}
		writeJSON(w, http.StatusOK, svc.Backups())
	case "/updates/check":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
			return true
		}
		writeJSON(w, http.StatusOK, svc.CheckNow(r.Context()))
	case "/updates/install":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
			return true
		}
		resp, err := svc.Install(r.Context())
		if err != nil {
			d.writeUpdatesError(w, err)
			return true
		}
		writeJSON(w, http.StatusAccepted, resp)
	case "/updates/rollback":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
			return true
		}
		payload, ok := readTasksPayload(w, r)
		if !ok {
			return true
		}
		resp, err := svc.Rollback(r.Context(), payloadString(payload, "version"))
		if err != nil {
			d.writeUpdatesError(w, err)
			return true
		}
		writeJSON(w, http.StatusAccepted, resp)
	default:
		writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
	}
	return true
}

// writeUpdatesError 输出更新接口的错误体：用户可见拒绝 409，其余 500。
func (d *DataPlane) writeUpdatesError(w http.ResponseWriter, err error) {
	var reqErr *updater.RequestError
	if errors.As(err, &reqErr) {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "msg": reqErr.Message})
		return
	}
	d.logger.Warn("更新接口失败", "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "msg": "更新操作失败"})
}

// updatesService 返回进程内单例更新服务（懒建并启动后台检查器）。
// 测试可在调用前直接把 d.updates 设为注入实例（此时不再覆盖、也不启动）。
func (d *DataPlane) updatesService() *updater.Service {
	d.updatesOnce.Do(func() {
		if d.updates == nil {
			d.updates = updater.New(updater.Options{
				AccountsDir: d.cfg.AccountsDir,
				Logf: func(format string, args ...any) {
					d.logger.Info("更新检查", "message", fmt.Sprintf(format, args...))
				},
			})
			d.updates.Start(context.Background())
		}
	})
	return d.updates
}

// updatesClose 停止后台检查器并等待其退出。
func (d *DataPlane) updatesClose() {
	if d.updates != nil {
		d.updates.Close()
	}
}
