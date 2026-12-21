package trae

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"muxpool2api/backend/internal/netx"
)

// poolTransportTimeout 固定为较长值：netx 的隔离池按 (proxy, credentialDigest)
// 复用，首个池的超时设置会一直生效；真正的调用超时由每次请求的 context 控制。
const poolTransportTimeout = 30 * time.Minute

// CredentialDigest 参与连接池隔离键（与 WorkBuddy 通道一致）。
func CredentialDigest(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])[:16]
}

// Client 通过 netx.Registry 的按 (proxy, credentialDigest) 隔离池访问 Trae 上游。
type Client struct {
	registry *netx.Registry
}

// NewClient 构造 Trae 上游客户端。
func NewClient(registry *netx.Registry) *Client {
	if registry == nil {
		registry = netx.NewRegistry()
	}
	return &Client{registry: registry}
}

// do 发送请求。响应体由调用方关闭；ctx 决定超时与取消。
func (c *Client) do(ctx context.Context, uid, token, proxy, method, url string, headers map[string]string, payload any) (*http.Response, error) {
	pool, err := c.registry.Pool(netx.PoolConfig{
		AccountUID:       uid,
		CredentialDigest: CredentialDigest(token),
		Proxy:            proxy,
		Timeout:          poolTransportTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("trae transport: %w", err)
	}
	var body io.Reader
	if payload != nil {
		buf, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	hasCT := false
	for k, v := range headers {
		if strings.EqualFold(k, "Content-Type") {
			hasCT = true
		}
		req.Header.Set(k, v)
	}
	if payload != nil && !hasCT {
		req.Header.Set("Content-Type", "application/json")
	}
	return pool.HTTPClient().Do(req)
}

// requestJSON 发送请求并解析 JSON 响应，错误映射与 Python request_json 对齐。
func (c *Client) requestJSON(ctx context.Context, uid, token, proxy, method, url string, headers map[string]string, payload any, timeout time.Duration) (any, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	resp, err := c.do(ctx, uid, token, proxy, method, url, headers, payload)
	if err != nil {
		if ctx.Err() != nil {
			return nil, Unavailable("Trae 请求超时：%s", err.Error())
		}
		return nil, Unavailable("无法连接 Trae 上游：%s", err.Error())
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, errorBodyMax))
	if err != nil {
		return nil, Unavailable("读取 Trae 响应失败：%s", err.Error())
	}
	if resp.StatusCode >= 400 {
		return nil, mapHTTPError(resp.StatusCode, raw)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, UpstreamError(502, "Trae 返回了非 JSON 响应：%s", truncate(string(raw), 200))
	}
	return out, nil
}

// isQuotaExhaustedMessage 识别上游返回的额度/积分耗尽错误文案。
func isQuotaExhaustedMessage(msg string) bool {
	lowered := strings.ToLower(msg)
	return strings.Contains(msg, "积分已耗尽") ||
		strings.Contains(msg, "积分已用完") ||
		strings.Contains(msg, "积分已用尽") ||
		strings.Contains(msg, "积分用完") ||
		strings.Contains(msg, "积分不足") ||
		strings.Contains(msg, "额度已耗尽") ||
		strings.Contains(msg, "额度已用尽") ||
		strings.Contains(msg, "额度已用完") ||
		strings.Contains(msg, "额度不足") ||
		strings.Contains(msg, "免费额度") ||
		strings.Contains(msg, "套餐额度") ||
		strings.Contains(msg, "余额不足") ||
		strings.Contains(lowered, "quota exhausted") ||
		strings.Contains(lowered, "quota exceeded") ||
		strings.Contains(lowered, "credit exhausted") ||
		strings.Contains(lowered, "credits exhausted") ||
		strings.Contains(lowered, "credit is not enough") ||
		strings.Contains(lowered, "no remaining credit") ||
		strings.Contains(lowered, "insufficient credit") ||
		strings.Contains(lowered, "insufficient quota") ||
		strings.Contains(lowered, "out of credits")
}

// mapHTTPError 把上游非 2xx 响应映射为 TraeError 语义。
func mapHTTPError(status int, raw []byte) error {
	code, msg := parseErrorPayload(raw)
	if isQuotaExhaustedMessage(msg) {
		return newError(KindUpstream, 429, "quota_exhausted", msg)
	}
	if status == 401 || status == 403 || code == errAuth {
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", status)
		}
		return newError(KindAuth, 401, code, msg)
	}
	if status == 400 || code == errParam {
		if msg == "" {
			msg = "请求参数错误"
		}
		return newError(KindBadRequest, 400, code, msg)
	}
	if status == 429 {
		if msg == "" {
			msg = "上游限流"
		}
		return newError(KindUpstream, 429, code, msg)
	}
	if msg == "" {
		msg = fmt.Sprintf("HTTP %d", status)
	}
	return newError(KindUpstream, status, code, msg)
}

// parseErrorPayload 从上游错误体中取 code/message。
func parseErrorPayload(raw []byte) (code, msg string) {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil && obj != nil {
		code = str(firstNonNil(obj, "code", "Code"))
		msg = str(firstNonNil(obj, "message", "msg", "Message"))
		if msg == "" {
			switch e := obj["error"].(type) {
			case map[string]any:
				msg = str(firstNonNil(e, "message", "msg"))
				if code == "" {
					code = str(firstNonNil(e, "code", "type"))
				}
			case string:
				msg = e
			}
		}
	}
	if msg == "" {
		msg = strings.TrimSpace(string(raw))
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return code, msg
}

func firstNonNil(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil && str(v) != "" {
			return v
		}
	}
	return nil
}

func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}
