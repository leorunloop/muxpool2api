// Package workbuddy 实现 WorkBuddy（intl/cn）主通道的上游调用。
package workbuddy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// CredentialDigest 是参与连接池隔离键的凭据摘要。
func CredentialDigest(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])[:16]
}

// Client 按账号隔离地向上游发送请求。
type Client struct {
	registry *netx.Registry
}

// NewClient 构造上游客户端。
func NewClient(registry *netx.Registry) *Client {
	if registry == nil {
		registry = netx.NewRegistry()
	}
	return &Client{registry: registry}
}

// ChatPath 是 WorkBuddy 主通道 chat 请求的上游路径。
//
// 按当前规范：上游 base（含 MUXPOOL2API_CN_CHAT_UPSTREAM 覆盖后的
// 国内版 base）只是主机/前缀，真正的对话接口固定挂在 /v2/chat/completions 下。
const ChatPath = "/v2/chat/completions"

// chatEndpoint 把上游 base 与 chat 路径拼成完整地址，容忍 base 末尾斜杠。
func chatEndpoint(base string) string {
	return strings.TrimRight(base, "/") + ChatPath
}

// Request 描述一次上游调用。
type Request struct {
	// Account 是命中的账号。
	Account *core.Account
	// Identity 是出站身份（含 token）。
	Identity netx.Identity
	// Turn 是本轮会话标识集合。
	Turn netx.Turn
	// Body 是已转换、已清洗的 chat 请求体。
	Body []byte
	// Timeout 是整次调用的超时；0 表示不额外限制。
	Timeout time.Duration
	// BaseURL 覆盖上游完整地址（测试与自建网关用）；为空时按身份解析。
	BaseURL string
}

// Do 发送请求；响应体由调用方负责关闭。
func (c *Client) Do(ctx context.Context, req Request) (*http.Response, error) {
	if req.Account == nil {
		return nil, errors.New("缺少账号")
	}
	endpoint := req.BaseURL
	if endpoint == "" {
		resolved, err := netx.Endpoint(req.Identity.Realm, req.Identity.Product)
		if err != nil {
			return nil, fmt.Errorf("解析上游端点失败: %w", err)
		}
		endpoint = chatEndpoint(resolved)
	}
	poolCfg := netx.PoolConfig{
		AccountUID:       req.Account.UID,
		CredentialDigest: CredentialDigest(req.Account.AccessToken),
		Proxy:            req.Account.Proxy,
	}
	if req.Timeout > 0 {
		poolCfg.Timeout = req.Timeout
	} else {
		poolCfg.DisableClientTimeout = true
	}
	pool, err := c.registry.Pool(poolCfg)
	if err != nil {
		return nil, fmt.Errorf("获取账号连接池失败: %w", err)
	}
	var cancel context.CancelFunc
	if req.Timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
	}
	payload, extra, err := req.Identity.PrepareBody(req.Body)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, fmt.Errorf("准备请求体失败: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, fmt.Errorf("构造上游请求失败: %w", err)
	}
	for name, values := range req.Identity.Headers(req.Turn) {
		for _, v := range values {
			httpReq.Header.Add(name, v)
		}
	}
	for name, values := range extra {
		for _, v := range values {
			httpReq.Header.Set(name, v)
		}
	}
	httpReq.Header.Set("Content-Length", "")
	httpReq.ContentLength = int64(len(payload))
	resp, err := pool.HTTPClient().Do(httpReq)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, fmt.Errorf("上游请求失败: %w", err)
	}
	if cancel != nil && resp.Body != nil {
		resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	}
	return resp, nil
}

// cancelBody 在调用方 Close 响应体时再取消超时上下文，避免 Do 返回时提前掐断 SSE 流。
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
	}
	return err
}

// CloseIdle 释放该账号的闲置连接（账号凭证或代理变更后调用）。
func (c *Client) CloseIdle(acc *core.Account) {
	if acc == nil {
		return
	}
	key := netx.EgressKey(acc.Proxy, CredentialDigest(acc.AccessToken))
	c.registry.Drop(key)
}

// ReadError 把上游错误体截断成可读字符串（不超过 512 字节）。
func ReadError(body io.Reader) string {
	if body == nil {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(body, 512))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}
