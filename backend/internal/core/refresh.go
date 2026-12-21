package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	// RefreshPath 是 OAuth 刷新端点（相对 realm 的 chat_upstream）。
	RefreshPath = "/v2/plugin/auth/token/refresh"
	// RealmIntl 是国际版标识。
	RealmIntl = "intl"
	// RealmCN 是国内版标识。
	RealmCN = "cn"
)

// RealmEndpoints 是单个 realm 的端点与身份默认值，实现REALM_CONFIGS。
type RealmEndpoints struct {
	// ChatUpstream 是聊天与控制面的基址。
	ChatUpstream string
	// BillingUpstream 是用量/计费基址。
	BillingUpstream string
	// Origin 是浏览器 Origin/Referer 头取值。
	Origin string
	// Domain 是 X-Domain 的兜底值。
	Domain string
	// BillingUA 是计费面 User-Agent。
	BillingUA string
	// CN 表示国内版。
	CN bool
}

// RealmConfig 返回 realm 对应端点；未知 realm 回退 intl。
func RealmConfig(realm string) RealmEndpoints {
	switch strings.ToLower(strings.TrimSpace(realm)) {
	case RealmCN:
		return RealmEndpoints{
			ChatUpstream:    CNChatBaseDefault,
			BillingUpstream: "https://www.codebuddy.cn",
			Origin:          "https://www.codebuddy.cn",
			Domain:          "copilot.tencent.com",
			BillingUA:       "WorkBuddy/5.8.3",
			CN:              true,
		}
	default:
		return RealmEndpoints{
			ChatUpstream:    "https://www.workbuddy.ai",
			BillingUpstream: "https://www.workbuddy.ai",
			Origin:          "https://www.workbuddy.ai",
			Domain:          "www.workbuddy.ai",
			BillingUA:       "WorkBuddy/5.8.4",
		}
	}
}

// CNChatBaseDefault 是国内版聊天基址默认值；netx 侧同样有该常量，这里保留一份
// 供 core 单独使用，避免 core 反向依赖 netx 的构建体。
const CNChatBaseDefault = "https://copilot.tencent.com"

// JWTExp 解析 JWT 的 exp 声明；解析失败返回 0（按当前规范jwt_exp）。
func JWTExp(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return 0
	}
	seg := parts[1]
	if pad := len(seg) % 4; pad != 0 {
		seg += strings.Repeat("=", 4-pad)
	}
	raw, err := base64.URLEncoding.DecodeString(seg)
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return 0
	}
	return claims.Exp
}

var defaultRefreshHTTPClient = &http.Client{Timeout: 30 * time.Second}

// Refresher 负责按账号去重的 OAuth 刷新，避免并发刷新风暴。
type Refresher struct {
	// Client 是刷新请求使用的 HTTP 客户端；为空时使用带 30s 超时的默认客户端。
	Client *http.Client
	// ClientFor 按账号解析隔离代理客户端；非空时优先于 Client。
	ClientFor func(acc *Account) (*http.Client, error)
	// Now 是可注入时钟，测试用。
	Now func() time.Time

	group singleflight.Group
	mu    sync.Mutex
}

// NewRefresher 构造刷新器。
func NewRefresher(client *http.Client) *Refresher {
	return &Refresher{Client: client}
}

func (r *Refresher) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Refresh 刷新账号 token 并回写磁盘。同一 uid 的并发调用只会真正刷新一次。
// 返回 true 表示 token 已被更新。静态 API Key 无法刷新，直接返回 false。
func (r *Refresher) Refresh(ctx context.Context, pool *Pool, acc *Account) (bool, error) {
	if acc == nil {
		return false, fmt.Errorf("账号为空")
	}
	if acc.IsAPIKey() {
		return false, nil
	}
	key := acc.UID + "|" + acc.Realm + "|" + acc.AccessToken
	v, err, _ := r.group.Do(key, func() (any, error) {
		return r.refreshOnce(ctx, pool, acc)
	})
	if err != nil {
		return false, err
	}
	ok, _ := v.(bool)
	return ok, nil
}

func (r *Refresher) refreshOnce(ctx context.Context, pool *Pool, acc *Account) (bool, error) {
	if acc.RefreshToken == "" {
		acc.lastError = "no refresh token; sign in again"
		return false, fmt.Errorf("账号 %s 缺少 refreshToken，需要重新登录", acc.UID)
	}
	cfg := RealmConfig(acc.Realm)
	url := strings.TrimRight(cfg.ChatUpstream, "/") + RefreshPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte("{}")))
	if err != nil {
		return false, fmt.Errorf("构造刷新请求失败: %w", err)
	}
	header := req.Header
	header.Set("Content-Type", "application/json")
	header.Set("Accept", "application/json, text/plain, */*")
	header.Set("X-Requested-With", "XMLHttpRequest")
	header.Set("User-Agent", cfg.BillingUA)
	header.Set("Origin", cfg.Origin)
	header.Set("Referer", cfg.Origin+"/")
	header.Set("X-Refresh-Token", acc.RefreshToken)
	if acc.Realm == RealmCN {
		header.Set("X-Auth-Refresh-Source", "workbuddy")
		header.Set("Accept-Language", "zh-CN")
	} else {
		header.Set("X-Auth-Refresh-Source", "plugin")
		header.Set("Accept-Language", "en-US")
	}
	header.Set("X-User-Id", acc.UID)
	domain := acc.extraString("domain")
	if domain == "" {
		domain = cfg.Domain
	}
	header.Set("X-Domain", domain)
	header.Set("X-CodeBuddy-Request", "1")

	client := r.Client
	if r.ClientFor != nil {
		c, clientErr := r.ClientFor(acc)
		if clientErr != nil {
			acc.lastError = "refresh failed: " + clientErr.Error()
			return false, fmt.Errorf("获取刷新客户端失败: %w", clientErr)
		}
		if c != nil {
			client = c
		}
	}
	if client == nil {
		client = defaultRefreshHTTPClient
	}
	resp, err := client.Do(req)
	if err != nil {
		acc.lastError = "refresh failed: " + err.Error()
		return false, fmt.Errorf("刷新请求失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		acc.lastError = "refresh failed: " + err.Error()
		return false, fmt.Errorf("读取刷新响应失败: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		acc.lastError = "登录已过期，请重新登录"
		return false, fmt.Errorf("刷新被拒绝: HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		acc.lastError = fmt.Sprintf("refresh failed: HTTP %d", resp.StatusCode)
		return false, fmt.Errorf("刷新失败: HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Msg  string `json:"msg"`
		Data struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		acc.lastError = "refresh failed: 响应不是合法 JSON"
		return false, fmt.Errorf("刷新响应非法: %w", err)
	}
	if payload.Data.AccessToken == "" {
		acc.lastError = "refresh returned no token"
		return false, fmt.Errorf("刷新未返回 token（msg=%s）", payload.Msg)
	}

	r.mu.Lock()
	acc.AccessToken = payload.Data.AccessToken
	if payload.Data.RefreshToken != "" {
		acc.RefreshToken = payload.Data.RefreshToken
	}
	if exp := JWTExp(acc.AccessToken); exp > 0 {
		acc.ExpiresAt = exp
	}
	acc.lastError = ""
	acc.cooldowns = nil
	r.mu.Unlock()

	if pool != nil {
		if err := pool.Save(acc); err != nil {
			return true, fmt.Errorf("token 已更新但落盘失败: %w", err)
		}
	}
	return true, nil
}

// extraString 读取账号扩展字段中的字符串值。
func (a *Account) extraString(key string) string {
	if a.extra == nil {
		return ""
	}
	raw, ok := a.extra[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

// Expired 判断 token 是否已过期（留 60 秒余量）。
func (a *Account) Expired(now time.Time) bool {
	if a.ExpiresAt == 0 {
		return false
	}
	return now.Unix() >= a.ExpiresAt-60
}
