package usage

import "time"

// AccountTodayUsage 描述某个账号在本地自然日（00:00 起）内的已完成调用汇总。
type AccountTodayUsage struct {
	Requests     int
	TotalTokens  int
	PromptTokens int
	CachedTokens int
}

// CacheHitPct 返回今日 prompt 缓存命中率（百分比 0–100）；无 prompt 采样时返回 false。
func (u AccountTodayUsage) CacheHitPct() (float64, bool) {
	if u.PromptTokens <= 0 {
		return 0, false
	}
	pct := float64(u.CachedTokens) * 100 / float64(u.PromptTokens)
	return roundTo(pct, 1), true
}

// TodayUsageByAccount 按本地自然日汇总指定 realm 下每个账号的 completed 调用量。
func TodayUsageByAccount(l *Ledger, realm string, now time.Time, opts PerfOptions) map[string]AccountTodayUsage {
	if l == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	t := now.In(time.Local)
	since := float64(time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local).Unix())
	filterAll := realmAllFilter(realm)

	out := map[string]AccountTodayUsage{}
	l.ViewRows(func(rows []Row) {
		for i := range rows {
			r := &rows[i]
			if r.At < since || r.Account == "" {
				continue
			}
			if r.rowOutcome() != "completed" {
				continue
			}
			if !filterAll && perfRowRealmStruct(r, opts) != realm {
				continue
			}
			cur := out[r.Account]
			cur.Requests++
			cur.TotalTokens += r.TotalTokens
			cur.PromptTokens += r.PromptTokens
			cur.CachedTokens += r.CachedTokens
			out[r.Account] = cur
		}
	})
	return out
}
