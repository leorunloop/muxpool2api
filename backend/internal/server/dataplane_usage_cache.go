package server

import (
	"sync"
	"time"
)

// usageCacheMaxEntries 是 /usage* 响应缓存的最大条目数（有界，避免无限增长）。
const usageCacheMaxEntries = 64

// usageCacheTTL 是缓存条目的存活时间：账本是 append-only 的账，键里已经带了
// size/mtime 与定价戳；再加 30s TTL 兜住 remaining 这类还看「现在」的路由。
const usageCacheTTL = 30 * time.Second

// usageCacheEntry 是一条已序列化的 /usage* 响应。
type usageCacheEntry struct {
	etag   string
	body   []byte
	stored time.Time
}

// usageResponseCache 是带容量上限与 TTL 的响应字节缓存。
type usageResponseCache struct {
	mu      sync.Mutex
	entries map[string]usageCacheEntry
	order   []string
	max     int
	ttl     time.Duration
}

func newUsageResponseCache(max int) *usageResponseCache {
	if max <= 0 {
		max = usageCacheMaxEntries
	}
	return &usageResponseCache{
		entries: make(map[string]usageCacheEntry, max),
		order:   make([]string, 0, max),
		max:     max,
		ttl:     usageCacheTTL,
	}
}

func (c *usageResponseCache) get(key string) (usageCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return usageCacheEntry{}, false
	}
	if c.ttl > 0 && time.Since(e.stored) > c.ttl {
		delete(c.entries, key)
		return usageCacheEntry{}, false
	}
	return e, true
}

// put 写入一条缓存；超出容量时按插入顺序淘汰最旧的一条（顺带清掉已过期的键）。
func (c *usageResponseCache) put(key string, e usageCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; ok {
		c.entries[key] = e
		return
	}
	for len(c.entries) >= c.max && len(c.order) > 0 {
		victim := c.order[0]
		c.order = c.order[1:]
		if _, ok := c.entries[victim]; !ok {
			continue
		}
		delete(c.entries, victim)
		break
	}
	c.entries[key] = e
	c.order = append(c.order, key)
}

// usageResponseCache 返回该 DataPlane 的响应缓存（懒建一次后复用）。
func (d *DataPlane) usageResponseCache() *usageResponseCache {
	d.usageCacheOnce.Do(func() {
		d.usageCache = newUsageResponseCache(usageCacheMaxEntries)
	})
	return d.usageCache
}
