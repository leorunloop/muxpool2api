package server

import (
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// 缓存策略常量，按当前规范 完全一致。
const (
	// CacheImmutable 用于带内容哈希的构建产物。
	CacheImmutable = "public, max-age=31536000, immutable"
	// CacheNoStore 用于 HTML、favicon 与重定向。
	CacheNoStore = "no-store"
)

// ContentTypeHTML 是首页的 MIME。
const ContentTypeHTML = "text/html; charset=utf-8"

// ErrFrontendBuildMissing 的提示文案，前端缺失时原样返回给调用方。
const frontendBuildMissingMessage = "frontend build not found: run pnpm --dir frontend build"

// staticMIME 复刻 当前版本 _STATIC_MIME 表。
var staticMIME = map[string]string{
	".html":  ContentTypeHTML,
	".css":   "text/css; charset=utf-8",
	".js":    "application/javascript; charset=utf-8",
	".mjs":   "application/javascript; charset=utf-8",
	".json":  "application/json; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".woff2": "font/woff2",
	".map":   "application/json; charset=utf-8",
}

// panelRoutePrefixes 按当前规范 _PANEL_ROUTE_PREFIXES 对齐。
var panelRoutePrefixes = []string{
	"/accounts", "/usage", "/v1/usage", "/activity", "/tasks", "/scheduler",
	"/settings", "/updates", "/logs", "/console", "/pricing", "/agents",
	"/codearts", "/quwork", "/doubaowork", "/trae", "/catalog", "/quota-scan",
}

// redirectToRoot 处理 /next 系列的兼容跳转。
func (g *Gateway) redirectToRoot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Location", "/")
	w.Header().Set("Cache-Control", CacheNoStore)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusFound)
	g.logger.Debug("前端路由重定向", "from", r.URL.Path, "request_id", RequestID(r.Context()))
}

// serveIndex 返回前端首页；构建产物缺失时给 404 JSON，绝不 500。
func (g *Gateway) serveIndex(w http.ResponseWriter, _ *http.Request) {
	body, err := g.readAsset("index.html")
	if err != nil {
		writeError(w, http.StatusNotFound, frontendBuildMissingMessage, "not_found_error")
		return
	}
	w.Header().Set("Content-Type", ContentTypeHTML)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", CacheNoStore)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body) //nolint:gosec // G705: 输出本地构建的 index.html，路径已过越界与隐藏文件校验。
}

// serveAsset 返回 /assets/* 与 favicon；缺失一律 404 JSON，不回退 index.html。
func (g *Gateway) serveAsset(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/")
	if rel == "" || strings.HasSuffix(rel, "/") {
		writeError(w, http.StatusNotFound, "frontend asset not found", "not_found_error")
		return
	}
	body, err := g.readAsset(rel)
	if err != nil {
		writeError(w, http.StatusNotFound, "frontend asset not found", "not_found_error")
		return
	}

	ext := strings.ToLower(path.Ext(rel))
	contentType := staticMIME[ext]
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	cacheControl := CacheNoStore
	if strings.HasPrefix(r.URL.Path, "/assets/") {
		cacheControl = CacheImmutable
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body) //nolint:gosec // G705: 输出本地构建的静态资源，路径已过越界与隐藏文件校验。
}

// readAsset 读取前端资源；前端未构建时返回 fs.ErrNotExist 语义的错误。
func (g *Gateway) readAsset(name string) ([]byte, error) {
	if g.assets == nil {
		return nil, fs.ErrNotExist
	}
	if err := checkAssetName(name); err != nil {
		return nil, err
	}
	return fs.ReadFile(g.assets, name)
}

// checkAssetName 是 Go 侧的第二道越界防线（webui 包内还有一道）。
func checkAssetName(name string) error {
	if name == "" || strings.ContainsRune(name, '\x00') || strings.Contains(name, "\\") {
		return fs.ErrNotExist
	}
	if path.IsAbs(name) {
		return fs.ErrNotExist
	}
	if path.Clean(name) != name {
		return fs.ErrNotExist
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.HasPrefix(segment, ".") {
			return fs.ErrNotExist
		}
	}
	return nil
}

// isUnsafePath 拦截字面/编码后的越界路径与隐藏文件。
//
// Go 在解析 URL 时已经把 %2e%2e、%2E%2E、%5C 解码进 r.URL.Path，
// 因此这里只需要检查解码后的结果；未解码的原文另行检查。
func isUnsafePath(rawPath string) bool {
	lowered := strings.ToLower(rawPath)
	for _, marker := range []string{"%2e", "%5c", "%00"} {
		if strings.Contains(lowered, marker) {
			return true
		}
	}
	if strings.ContainsRune(rawPath, '\x00') || strings.Contains(rawPath, "\\") {
		return true
	}
	for _, segment := range strings.Split(rawPath, "/") {
		switch segment {
		case "", ".":
			continue
		case "..":
			return true
		}
		if strings.HasPrefix(segment, ".") {
			return true
		}
	}
	return false
}

// isLegacyPath 判定历史遗留路径，当前版本在这里一律 404。
func isLegacyPath(rawPath string) bool {
	return rawPath == "/legacy" || rawPath == "/static" || strings.HasPrefix(rawPath, "/static/")
}

// isPanelRoute 判定是否需要面板口令的管理路由。
func isPanelRoute(rawPath string) bool {
	for _, prefix := range panelRoutePrefixes {
		if rawPath == prefix || strings.HasPrefix(rawPath, prefix+"/") {
			return true
		}
	}
	return false
}
