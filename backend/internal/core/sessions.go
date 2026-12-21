package core

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"sync"
	"time"
)

// SessionTTL 是面板会话有效期，按当前规范 SESSION_TTL 一致（7 天）。
const SessionTTL = 7 * 24 * time.Hour

// sessionTokenBytes 是 token 的随机字节数，base64 编码后约 32 个字符。
const sessionTokenBytes = 24

// Sessions 是纯内存的面板会话表：进程重启即全部失效，不落盘。
type Sessions struct {
	ttl    time.Duration
	mu     sync.Mutex
	tokens map[string]time.Time
}

// NewSessions 创建会话表；ttl <= 0 时使用 SessionTTL。
func NewSessions(ttl time.Duration) *Sessions {
	if ttl <= 0 {
		ttl = SessionTTL
	}
	return &Sessions{ttl: ttl, tokens: make(map[string]time.Time)}
}

// Create 生成并登记一个新 token。
func (s *Sessions) Create() string {
	token := newSessionToken()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(time.Now())
	s.tokens[token] = time.Now().Add(s.ttl)
	return token
}

// Valid 报告 token 是否存在且未过期。
func (s *Sessions) Valid(token string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.pruneLocked(now)
	expireAt, ok := s.tokens[token]
	return ok && now.Before(expireAt)
}

// Revoke 注销单个 token。
func (s *Sessions) Revoke(token string) {
	token = strings.TrimSpace(token)
	if token == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, token)
}

// RevokeAll 注销全部会话（改口令后强制所有浏览器重新登录）。
func (s *Sessions) RevokeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = make(map[string]time.Time)
}

// Count 返回当前有效会话数，供诊断与测试使用。
func (s *Sessions) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(time.Now())
	return len(s.tokens)
}

func (s *Sessions) pruneLocked(now time.Time) {
	for token, expireAt := range s.tokens {
		if !now.Before(expireAt) {
			delete(s.tokens, token)
		}
	}
}

// newSessionToken 生成 token_urlsafe(24) 等价的高熵字符串。
func newSessionToken() string {
	buf := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand 失败属于系统性故障，此时返回空串让调用方立刻失败关闭。
		return ""
	}
	return strings.TrimRight(base64.URLEncoding.EncodeToString(buf), "=")
}
