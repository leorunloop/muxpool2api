package quwork

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"muxpool2api/backend/internal/netx"
)

// poolTimeout 是连接池 client 的硬超时上限（实际超时由每次请求的 context 控制）。
const poolTimeout = 30 * time.Minute

func llmHeaders(apiKey string, stream bool) map[string]string {
	accept := "application/json"
	if stream {
		accept = "text/event-stream"
	}
	return map[string]string{
		"Authorization":     "Bearer " + apiKey,
		"X-QurWork-Env":     quworkEnv,
		"X-QurWork-Version": quworkVersion,
		"Content-Type":      "application/json",
		"Accept":            accept,
	}
}

func accountHeaders(token string) map[string]string {
	return map[string]string{
		"Authorization":     "Bearer " + token,
		"X-QurWork-Env":     quworkEnv,
		"X-QurWork-Version": quworkVersion,
		"Accept":            "application/json",
		"Cache-Control":     "no-cache",
		"Pragma":            "no-cache",
	}
}

// doHTTP 通过按 (proxy, credentialDigest) 隔离的 netx 连接池发送出站请求。
func (s *Service) doHTTP(ctx context.Context, acct *Account, credential, method, rawURL string, headers map[string]string, body []byte) (*http.Response, error) {
	pool, err := s.registry.Pool(netx.PoolConfig{
		AccountUID:       acct.UID,
		CredentialDigest: sha256Hex("quwork:" + credential),
		Proxy:            acct.Proxy,
		Timeout:          poolTimeout,
	})
	if err != nil {
		return nil, errUnavailable("获取 QuWork 账号连接池失败：%v", err)
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rdr)
	if err != nil {
		return nil, errBadRequest("构造 QuWork 请求失败：%v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := pool.HTTPClient().Do(req)
	if err != nil {
		return nil, errUnavailable("连不上 QuWork 接口：%v", err)
	}
	return resp, nil
}

// cancelReadCloser 在关闭响应体时取消本次请求的 context。
type cancelReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelReadCloser) Close() error {
	err := c.ReadCloser.Close()
	if c.cancel != nil {
		c.cancel()
	}
	return err
}

// errorText 从上游响应体提取人类可读错误文本（按当前规范error_text）。
func errorText(body []byte) string {
	text := strings.TrimSpace(string(body))
	if text == "" {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(body, &m) == nil {
		if e, ok := m["error"]; ok && e != nil {
			switch t := e.(type) {
			case map[string]any:
				if s := mapStr(t, "message", "msg"); s != "" {
					return truncateRunes(s, 400)
				}
			case string:
				if t != "" {
					return truncateRunes(t, 400)
				}
			}
		}
		if s := mapStr(m, "message", "msg"); s != "" {
			return truncateRunes(s, 400)
		}
	}
	return truncateRunes(text, 400)
}

// isModelUnavailableMessage 识别「上游无该模型通道 / 模型不存在」类错误，
// 这类错误与具体账号无关，不应把健康账号打进冷却。
func isModelUnavailableMessage(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	return strings.Contains(low, "no available channel for model") ||
		strings.Contains(low, "model not found") ||
		strings.Contains(low, "model does not exist") ||
		strings.Contains(low, "unsupported model") ||
		strings.Contains(low, "invalid model") ||
		strings.Contains(msg, "无权调用该模型")
}

// isQuotaExhaustedMessage 识别上游返回的积分/余额不足错误文案。
func isQuotaExhaustedMessage(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	return strings.Contains(msg, "积分已耗尽") ||
		strings.Contains(msg, "积分已用完") ||
		strings.Contains(msg, "积分已用尽") ||
		strings.Contains(msg, "积分用完") ||
		strings.Contains(msg, "积分不足") ||
		strings.Contains(msg, "点数不足") ||
		strings.Contains(msg, "额度已耗尽") ||
		strings.Contains(msg, "额度已用尽") ||
		strings.Contains(msg, "额度已用完") ||
		strings.Contains(msg, "额度不足") ||
		strings.Contains(msg, "余额不足") ||
		strings.Contains(low, "quota exhausted") ||
		strings.Contains(low, "quota exceeded") ||
		strings.Contains(low, "credit exhausted") ||
		strings.Contains(low, "credits exhausted") ||
		strings.Contains(low, "points exhausted") ||
		strings.Contains(low, "no remaining points") ||
		strings.Contains(low, "insufficient balance") ||
		strings.Contains(low, "insufficient credit") ||
		strings.Contains(low, "insufficient quota") ||
		strings.Contains(low, "out of credits")
}

// responseError 把非 2xx 响应映射为 QuWork 错误。
func responseError(resp *http.Response, body []byte) *Error {
	msg := errorText(body)
	if isModelUnavailableMessage(msg) {
		return errBadRequestMsg(msg)
	}
	if isQuotaExhaustedMessage(msg) {
		return errUpstream(msg, 429, "quota_exhausted")
	}
	switch resp.StatusCode {
	case 401, 403:
		return errAuth(msg, resp.StatusCode)
	case 400:
		return errBadRequestMsg(msg)
	case 404:
		return errNotFound(msg)
	case 429:
		return errUpstream(msg, 429, "429")
	default:
		return errUpstream(fmt.Sprintf("QuWork 返回 HTTP %d：%s", resp.StatusCode, msg), resp.StatusCode, "")
	}
}

// accountAPI 调用 QuWork 账户/积分接口（按 AccountHosts 顺序回退）。
func (s *Service) accountAPI(ctx context.Context, acct *Account, method, path string, payload any, timeout time.Duration) (map[string]any, error) {
	if strings.TrimSpace(acct.AccessToken) == "" {
		return nil, errAuth("该账号缺少 accessToken，无法访问账户/积分接口", 401)
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	var lastErr error
	for _, host := range AccountHosts() {
		ctx2, cancel := context.WithTimeout(ctx, timeout)
		data, err := s.accountAPIHost(ctx2, acct, host, method, path, payload)
		cancel()
		if err == nil {
			return data, nil
		}
		var qe *Error
		if errors.As(err, &qe) && qe.Kind == KindUnavailable {
			lastErr = err
			continue
		}
		return nil, err
	}
	if lastErr != nil {
		return nil, errUnavailable("无法连接 QuWork 账户服务")
	}
	return nil, errUnavailable("无法连接 QuWork 账户服务")
}

func (s *Service) accountAPIHost(ctx context.Context, acct *Account, host, method, path string, payload any) (map[string]any, error) {
	var body []byte
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, errBadRequest("请求体不是合法 JSON")
		}
		body = raw
	}
	resp, err := s.doHTTP(ctx, acct, acct.AccessToken, method, strings.TrimRight(host, "/")+path, accountHeaders(acct.AccessToken), body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, accountBodyMax))
	if err != nil {
		return nil, errUnavailable("读取 QuWork 账户响应失败：%v", err)
	}
	if resp.StatusCode >= 400 {
		return nil, responseError(resp, raw)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]any{}, nil
	}
	var parsed any
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, errUpstream(fmt.Sprintf("QuWork 返回了非 JSON 响应：%s", truncateRunes(string(trimmed), 200)), 0, "")
	}
	m, ok := parsed.(map[string]any)
	if !ok {
		return map[string]any{}, nil
	}
	if !truthy(m["success"]) {
		code := strings.TrimSpace(str(m["code"]))
		msg := mapStr(m, "message", "msg")
		if msg == "" {
			msg = "请求失败"
		}
		if code == "401" || strings.EqualFold(code, "UNAUTHORIZED") || strings.Contains(strings.ToLower(msg), "unauthorized") {
			e := errAuth(msg, 401)
			e.Code = code
			return nil, e
		}
		e := errUpstream(msg, 400, code)
		return nil, e
	}
	if data, ok := m["data"].(map[string]any); ok {
		return data, nil
	}
	return map[string]any{}, nil
}

// llmJSON 发送一次普通（非流式）LLM 请求并解析 JSON 响应。
func (s *Service) llmJSON(ctx context.Context, acct *Account, method, path string, payload any, timeout time.Duration) (map[string]any, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	var body []byte
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, errBadRequest("请求体不是合法 JSON")
		}
		body = raw
	}
	ctx2, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := s.doHTTP(ctx2, acct, acct.APIKey, method, LLMBaseURL()+path, llmHeaders(acct.APIKey, false), body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, accountBodyMax))
	if err != nil {
		return nil, errUnavailable("读取 QuWork 响应失败：%v", err)
	}
	if resp.StatusCode >= 400 {
		return nil, responseError(resp, raw)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]any{}, nil
	}
	var parsed any
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, errUpstream(fmt.Sprintf("QuWork 返回了非 JSON 响应：%s", truncateRunes(string(trimmed), 200)), 0, "")
	}
	if m, ok := parsed.(map[string]any); ok {
		return m, nil
	}
	return map[string]any{}, nil
}
