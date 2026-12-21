package core

import (
	"sync"
	"time"
)

// 会话亲和默认参数，按当前规范 SessionAffinity 一致。
const (
	AffinityDefaultTTL        = 7200 // 秒
	AffinityDefaultMaxEntries = 5000
	AffinityDefaultHistory    = 3
)

type affinityEntry struct {
	uid     string
	expires time.Time
}

// SessionAffinity 记录「某个会话上一轮由哪个账号服务」，让下一轮能回到同一个
// 上游账号，从而复用 prompt cache。
//
// 每个会话保留一个很短的 MRU 历史（默认 3 条）：队首是上一轮的账号，后面的
// 是更早服务过该会话的账号。队首不可用时，调度优先挑本会话已经预热过的账号，
// 而不是冷账号——这样缓存能跟着搬迁而不是重建。每条记录各自计时过期。
type SessionAffinity struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	history    int
	bindings   map[string][]affinityEntry
	now        func() time.Time
}

// NewSessionAffinity 构造会话亲和表；ttl<=0、maxEntries<=0、history<=0 时用默认值。
func NewSessionAffinity(ttl time.Duration, maxEntries, history int) *SessionAffinity {
	if ttl <= 0 {
		ttl = AffinityDefaultTTL * time.Second
	}
	if maxEntries <= 0 {
		maxEntries = AffinityDefaultMaxEntries
	}
	if history <= 0 {
		history = AffinityDefaultHistory
	}
	return &SessionAffinity{
		ttl:        ttl,
		maxEntries: maxEntries,
		history:    history,
		bindings:   make(map[string][]affinityEntry),
		now:        time.Now,
	}
}

// SetClock 注入时钟，便于测试。
func (s *SessionAffinity) SetClock(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// live 返回会话中未过期的条目，并就地清理过期项。调用方需持锁。
func (s *SessionAffinity) live(key string) []affinityEntry {
	entries := s.bindings[key]
	now := s.now()
	live := entries[:0]
	for _, entry := range entries {
		if entry.expires.After(now) {
			live = append(live, entry)
		}
	}
	if len(live) == 0 {
		delete(s.bindings, key)
		return nil
	}
	s.bindings[key] = live
	return live
}

// Get 返回会话上一轮使用的账号（顺延其过期时间），没有则返回空串。
func (s *SessionAffinity) Get(key string) string {
	if key == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	live := s.live(key)
	if len(live) == 0 {
		return ""
	}
	live[0].expires = s.now().Add(s.ttl)
	return live[0].uid
}

// Recent 返回该会话所有未过期账号，按最近使用排序。
func (s *SessionAffinity) Recent(key string) []string {
	if key == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	live := s.live(key)
	out := make([]string, 0, len(live))
	for _, entry := range live {
		out = append(out, entry.uid)
	}
	return out
}

// Bind 把 uid 设为队首，去重并按 history 截断。
func (s *SessionAffinity) Bind(key, uid string) {
	if key == "" || uid == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if len(s.bindings) >= s.maxEntries {
		// 表满时先淘汰已过期会话，再按需丢弃最久未更新的条目。
		for k := range s.bindings {
			s.live(k)
		}
		if len(s.bindings) >= s.maxEntries {
			s.evictOldestLocked()
		}
	}
	entries := make([]affinityEntry, 0, s.history)
	entries = append(entries, affinityEntry{uid: uid, expires: now.Add(s.ttl)})
	for _, entry := range s.bindings[key] {
		if entry.uid == uid {
			continue
		}
		entries = append(entries, affinityEntry{uid: entry.uid, expires: entry.expires})
		if len(entries) >= s.history {
			break
		}
	}
	s.bindings[key] = entries
}

// evictOldestLocked 丢弃队首过期时间最早的会话。调用方需持锁。
func (s *SessionAffinity) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	for key, entries := range s.bindings {
		if len(entries) == 0 {
			oldestKey = key
			break
		}
		if oldestKey == "" || entries[0].expires.Before(oldest) {
			oldestKey = key
			oldest = entries[0].expires
		}
	}
	if oldestKey != "" {
		delete(s.bindings, oldestKey)
	}
}

// Demote 从会话里去掉一个账号但保留其余：失败路径用它，避免刚失败的账号被
// 立刻重试，同时让更早的账号（可能仍持有该会话缓存）优先接替。
func (s *SessionAffinity) Demote(key, uid string) {
	if key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := s.bindings[key]
	if len(entries) == 0 {
		return
	}
	filtered := make([]affinityEntry, 0, len(entries))
	for i, entry := range entries {
		if uid == "" && i == 0 {
			continue
		}
		if uid != "" && entry.uid == uid {
			continue
		}
		filtered = append(filtered, entry)
	}
	if len(filtered) == 0 {
		delete(s.bindings, key)
		return
	}
	s.bindings[key] = filtered
}

// Unbind 彻底解绑一个会话。
func (s *SessionAffinity) Unbind(key string) {
	if key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.bindings, key)
}

// Len 返回当前绑定数。
func (s *SessionAffinity) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bindings)
}
