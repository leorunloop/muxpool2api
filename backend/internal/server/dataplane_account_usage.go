package server

import (
	"time"

	"muxpool2api/backend/internal/usage"
)

// attachTodayUsage 把本地账本中当天（自然日 00:00 起）各账号的已完成用量
// 注入账号列表的副本（不原地修改上游缓存 map，避免并发读写竞态）。
// 键名对齐前端 usageMeta：today_requests / tokens_today / cache_hit_pct。
func (d *DataPlane) attachTodayUsage(raw any, realm string) []map[string]any {
	items := cloneAccountMaps(raw)
	if len(items) == 0 || d == nil {
		return items
	}
	now := time.Now()
	if d.now != nil {
		now = d.now()
	}
	stats := usage.TodayUsageByAccount(d.usageIndex(), realm, now, usage.PerfOptions{
		AccountRealms: d.usageAccountRealms(),
		CurrentRealm:  d.activeRealm(),
	})
	if len(stats) == 0 {
		return items
	}
	for _, item := range items {
		uid := stringField(item, "uid")
		if uid == "" {
			continue
		}
		stat, ok := stats[uid]
		if !ok {
			continue
		}
		item["today_requests"] = stat.Requests
		item["tokens_today"] = stat.TotalTokens
		if pct, hasPct := stat.CacheHitPct(); hasPct {
			item["cache_hit_pct"] = pct
		}
	}
	return items
}

// cloneAccountMaps 把 []map[string]any 或 []any 浅拷贝成新的 []map[string]any。
func cloneAccountMaps(raw any) []map[string]any {
	switch src := raw.(type) {
	case []map[string]any:
		out := make([]map[string]any, 0, len(src))
		for _, m := range src {
			out = append(out, cloneShallowMap(m))
		}
		return out
	case []any:
		out := make([]map[string]any, 0, len(src))
		for _, item := range src {
			if m, ok := item.(map[string]any); ok {
				out = append(out, cloneShallowMap(m))
			}
		}
		return out
	default:
		return []map[string]any{}
	}
}

func cloneShallowMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src)+3)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
