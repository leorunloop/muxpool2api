package server

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"muxpool2api/backend/internal/core"
)

// failoverResponseWriter 是自动池的首字节前屏障：下游 handler 写出 2xx 时
// 立即把状态与头透传给真实 ResponseWriter 并转入直通模式；在尚未提交时，
// 4xx/5xx 只被缓冲，调度器可以丢弃这次失败的尝试换下一个通道重放请求体。
//
// 一旦进入直通模式（committed），后续 Write/Flush 不再有任何缓冲，
// SSE 的事件时序与上游完全一致，绝不会把两次尝试的字节拼在一起。
type failoverResponseWriter struct {
	w      http.ResponseWriter
	header http.Header
	buf    bytes.Buffer
	status int
	sent   bool
}

// newFailoverResponseWriter 构造一个尚未提交的屏障写入器。
func newFailoverResponseWriter(w http.ResponseWriter) *failoverResponseWriter {
	return &failoverResponseWriter{w: w, header: make(http.Header)}
}

// Header 返回本次尝试私有的响应头，提交时才复制到真实 ResponseWriter。
func (f *failoverResponseWriter) Header() http.Header { return f.header }

// WriteHeader 处理状态行：2xx（及 3xx）立即提交，4xx/5xx 暂存等待调度判定。
func (f *failoverResponseWriter) WriteHeader(code int) {
	if f.sent {
		return
	}
	if f.status != 0 {
		// 已经缓冲了一个错误状态，再写状态行视为无效操作（与 net/http 一致）。
		return
	}
	if code < http.StatusBadRequest {
		f.commit(code)
		return
	}
	f.status = code
}

// Write 在提交前把响应体直通；缓冲错误体时只暂存字节。
func (f *failoverResponseWriter) Write(p []byte) (int, error) {
	if f.sent {
		return f.w.Write(p)
	}
	if f.status == 0 {
		f.commit(http.StatusOK)
		return f.w.Write(p)
	}
	return f.buf.Write(p)
}

// Flush 只在已提交时真正刷新真实 ResponseWriter（SSE 依赖它即写即发）。
func (f *failoverResponseWriter) Flush() {
	if !f.sent {
		return
	}
	if flusher, ok := f.w.(http.Flusher); ok {
		flusher.Flush()
		return
	}
	_ = http.NewResponseController(f.w).Flush()
}

// Unwrap 让 http.ResponseController 能穿透到真实 ResponseWriter 取用
// SetWriteDeadline / Flush 等能力。
func (f *failoverResponseWriter) Unwrap() http.ResponseWriter { return f.w }

// commit 把本次尝试的头与状态行定格到真实 ResponseWriter 并转入直通模式。
func (f *failoverResponseWriter) commit(code int) {
	dst := f.w.Header()
	clear(dst)
	for key, values := range f.header {
		dst[key] = append([]string(nil), values...)
	}
	f.w.WriteHeader(code)
	f.sent = true
	f.status = code
	f.buf.Reset()
}

// committed 报告本次尝试是否已经把首字节写给了客户端。
func (f *failoverResponseWriter) committed() bool { return f.sent }

// bufferedStatus 返回暂存的错误状态码；0 表示这次尝试什么都没写。
func (f *failoverResponseWriter) bufferedStatus() int { return f.status }

// reset 清空本次尝试的缓冲，供下一个候选复用同一个屏障。
func (f *failoverResponseWriter) reset() {
	f.buf.Reset()
	f.status = 0
	for key := range f.header {
		delete(f.header, key)
	}
}

// replay 把暂存的错误状态与响应体回放到真实 ResponseWriter。
func (f *failoverResponseWriter) replay() {
	if f.sent {
		return
	}
	code := f.status
	if code == 0 {
		code = http.StatusBadGateway
	}
	dst := f.w.Header()
	clear(dst)
	for key, values := range f.header {
		dst[key] = append([]string(nil), values...)
	}
	body := f.buf.Bytes()
	if len(body) > 0 {
		dst.Set("Content-Length", strconv.Itoa(len(body)))
	} else {
		dst.Del("Content-Length")
	}
	f.w.WriteHeader(code)
	if len(body) > 0 {
		_, _ = f.w.Write(body)
	}
	f.sent = true
}

// autoFailoverStatus 报告该状态码是否值得换下一个通道：
// 400 与其它 4xx 通常是客户端问题，但 WorkBuddy 专属的 11128 渠道 WAF 拦截除外；
// 401/403/404/409/429 与 5xx（含上游连接失败）代表通道或账号不可用，可以跨通道重试。
func autoFailoverStatus(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusConflict, http.StatusTooManyRequests:
		return true
	}
	return status >= http.StatusInternalServerError
}

// isChannelBlockedFailoverBody 识别 WorkBuddy 渠道专属的 400 / 11128 WAF 拦截，
// 这类错误换到其它通道（doubaowork / trae / quwork / codearts）通常可直接成功。
func isChannelBlockedFailoverBody(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "11128") ||
		strings.Contains(lower, "unapproved channel") ||
		strings.Contains(lower, "first message is not system prompt")
}

func autoFailoverEligible(status int, body []byte) bool {
	if autoFailoverStatus(status) {
		return true
	}
	return status == http.StatusBadRequest && isChannelBlockedFailoverBody(body)
}

// handleAutoDataPlane 承接 realm=auto 的全部推理路径：鉴权、读体、
// 调度、按候选队列逐个尝试，并在首字节写出前完成跨通道 Failover。
func (d *DataPlane) handleAutoDataPlane(w http.ResponseWriter, r *http.Request, record *apiKeyRecord) {
	if record == nil {
		var ok bool
		record, ok = d.authorizeAPI(w, r)
		if !ok {
			return
		}
	}
	cfg := LoadAutoPoolConfig(d.settings)
	if !cfg.Enabled {
		writeError(w, http.StatusServiceUnavailable, "auto pool is disabled", "service_unavailable_error")
		return
	}
	body, ok := d.readBody(w, r)
	if !ok {
		return
	}
	d.ensureAutoModelCatalog()
	now := d.clockNow()
	router := d.autoRouterInstance()
	// 面板可能刚改过 auto_pool 配置：每次调度前用最新值覆盖。
	router.SetConfig(cfg)
	request := d.autoRouteRequestWithHTTP(r, record, body, cfg)
	queue := router.Select(now, request, d.autoCandidates(now, cfg))
	if len(queue) == 0 {
		writeError(w, http.StatusServiceUnavailable, "no available channel in auto pool", "service_unavailable_error")
		return
	}
	barrier := newFailoverResponseWriter(w)
	for index, cand := range queue {
		barrier.reset()
		d.attemptAutoCandidate(barrier, r, cand, body)
		if barrier.committed() {
			if request.StickyKey != "" {
				router.RecordSticky(now, request.StickyKey, cand.Realm, cand.UID)
			}
			if request.PrefixKey != "" {
				router.RecordSticky(now, request.PrefixKey, cand.Realm, cand.UID)
			}
			return
		}
		status := barrier.bufferedStatus()
		if status == 0 {
			// handler 没写出任何内容：按上游错误处理，可继续切换。
			status = http.StatusBadGateway
		}
		if !autoFailoverEligible(status, barrier.buf.Bytes()) || index == len(queue)-1 {
			barrier.replay()
			return
		}
	}
	writeError(w, http.StatusServiceUnavailable, "no available channel in auto pool", "service_unavailable_error")
}

// attemptAutoCandidate 把一个候选通道转成 pinned 请求并交给该通道的既有
// 执行入口（/u/<uid>/v1/...），因此四个通道共享同一套鉴权、账号锁、usage
// 记账与协议转换逻辑，不需要为自动池复制一份实现。
func (d *DataPlane) attemptAutoCandidate(w http.ResponseWriter, r *http.Request, cand core.AutoCandidate, body []byte) {
	rest := r.URL.Path
	if !strings.HasPrefix(rest, "/v1/") {
		rest = "/v1" + rest
	}
	clone := r.Clone(r.Context())
	clone.RequestURI = ""
	clone.Body = io.NopCloser(bytes.NewReader(body))
	clone.ContentLength = int64(len(body))
	clone.URL.Path = "/u/" + url.PathEscape(cand.UID) + rest
	clone.URL.RawPath = ""
	query := clone.URL.Query()
	query.Set("realm", cand.Realm)
	clone.URL.RawQuery = query.Encode()
	if !d.handlePinned(w, clone, cand.UID, rest) {
		writeError(w, http.StatusNotFound, "no such account", "invalid_request_error")
	}
}

// handleAutoModels 聚合自动池可见的模型目录（/v1/models 在 realm=auto 下
// 不再绑定单一通道）。
func (d *DataPlane) handleAutoModels(w http.ResponseWriter, r *http.Request) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		d.notFoundFor(w, "not found")
		return
	}
	cfg := LoadAutoPoolConfig(d.settings)
	d.ensureAutoModelCatalog()
	d.writeModelList(w, record, d.autoModelList(cfg), realmAuto, &catalogMeta{Source: realmAuto})
}
