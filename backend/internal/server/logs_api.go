package server

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"muxpool2api/backend/internal/core"
)

// 日志接口默认值。
const (
	// defaultLogsLimit 是 /logs 不带 limit 时返回的条数。
	defaultLogsLimit = 200
	// maxLogsLimit 是 /logs 允许的最大条数。
	maxLogsLimit = core.DefaultLogCapacity
	// exportLogsLimit 是导出时最多导出的条数。
	exportLogsLimit = 5000
)

// handleLogs 返回内存日志（需已登录）。
func (g *Gateway) handleLogs(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}

	query := r.URL.Query()
	limit := positiveInt(query.Get("limit"), defaultLogsLimit)
	if limit > maxLogsLimit {
		limit = maxLogsLimit
	}
	sinceID, _ := strconv.ParseInt(query.Get("since_id"), 10, 64)

	page := g.logs.Query(core.LogQuery{
		Limit:   limit,
		Level:   query.Get("level"),
		Tag:     query.Get("tag"),
		Search:  query.Get("search"),
		SinceID: sinceID,
	})
	writeJSON(w, http.StatusOK, page)
}

// handleLogsExport 以附件形式导出脱敏日志（需已登录）。
func (g *Gateway) handleLogsExport(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}

	body := g.logs.ExportText()
	filename := fmt.Sprintf("muxpool2api-%s.log", time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", CacheNoStore)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}

// handleLogsClear 清空内存日志（需已登录）。
func (g *Gateway) handleLogsClear(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}
	g.logs.Clear()
	g.logger.Info("面板清空日志", "tag", "panel")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// positiveInt 解析正整数，非法或非正时返回 fallback。
func positiveInt(raw string, fallback int) int {
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}
