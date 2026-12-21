package server

import (
	"crypto/sha1" //nolint:gosec // ETag 只做 HTTP 缓存校验，不用于任何安全目的。
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/usage"
)

// usageStarted 是进程启动时刻，实现 _usage["started"]。
var usageStarted = float64(time.Now().Unix())

// isUsagePath 报告该路径是否属于 M3 接管的用量聚合路由。
func isUsagePath(path string) bool {
	switch path {
	case "/usage", "/v1/usage", "/usage/recent", "/usage/analytics",
		"/usage/by-account", "/usage/remaining", "/usage/perf",
		"/usage/timeseries", "/v1/balance-summary":
		return true
	}
	return false
}

// usageDir 返回用量目录。
func (d *DataPlane) usageDir() string {
	if d.cfg != nil && strings.TrimSpace(d.cfg.UsageDir) != "" {
		return d.cfg.UsageDir
	}
	return config.DefaultUsageDir
}

// usageLedgerPath 返回 usage.jsonl 的绝对路径。
func (d *DataPlane) usageLedgerPath() string {
	return filepath.Join(d.usageDir(), usage.LedgerFile)
}

// usagePricing 构造定价器（数据目录 = 用量目录，同 Python data_dir()）。
func (d *DataPlane) usagePricing() *usage.Pricing {
	accountsDir := ""
	if d.cfg != nil {
		accountsDir = d.cfg.AccountsDir
	}
	return usage.NewPricing(d.usageDir(), accountsDir)
}

// usageIndex 返回该 DataPlane 的账本增量索引（懒建一次后复用）。
func (d *DataPlane) usageIndex() *usage.Ledger {
	d.usageLedgerOnce.Do(func() {
		d.usageLedger = usage.NewLedger(d.usageLedgerPath())
	})
	return d.usageLedger
}

// usageRealm 解析 realm 参数：query 优先，其次 X-Realm，最后回退 fallback。
func usageRealm(r *http.Request, fallback string) string {
	if v := strings.TrimSpace(r.URL.Query().Get("realm")); v != "" {
		return strings.ToLower(v)
	}
	if v := strings.TrimSpace(r.Header.Get("X-Realm")); v != "" {
		return strings.ToLower(v)
	}
	return strings.ToLower(strings.TrimSpace(fallback))
}

// usageEpochOrNil 解析 since/until 的 epoch 秒；空值或非法值返 nil。
func usageEpochOrNil(v string) *float64 {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 {
		return nil
	}
	return &f
}

// usageLocalMidnight 返回 ts 所在本地日期的午夜 epoch。
func usageLocalMidnight(ts time.Time) float64 {
	midnight := time.Date(ts.Year(), ts.Month(), ts.Day(), 0, 0, 0, 0, time.Local)
	return float64(midnight.Unix())
}

// usageRangeWindow 按当前规范range_window()。
func usageRangeWindow(rangeVal, sinceS, untilS string) (*float64, *float64) {
	v := strings.ToLower(strings.TrimSpace(rangeVal))
	now := time.Now()
	switch v {
	case "today", "day", "1d":
		lo := usageLocalMidnight(now)
		return &lo, nil
	case "week", "w":
		// 周一为一周之始。
		wd := int(now.Weekday())
		if wd == 0 {
			wd = 7
		}
		back := time.Duration(wd-1) * 24 * time.Hour
		lo := usageLocalMidnight(now.Add(-back))
		return &lo, nil
	case "month", "m":
		lo := float64(time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local).Unix())
		return &lo, nil
	case "custom":
		lo, hi := usageEpochOrNil(sinceS), usageEpochOrNil(untilS)
		if lo != nil && hi != nil && *hi < *lo {
			lo, hi = hi, lo
		}
		return lo, hi
	}
	return nil, nil
}

// usageAccountsMap 构造快照里的 accounts_map。
func (d *DataPlane) usageAccountsMap() map[string]any {
	out := map[string]any{}
	if d.pool == nil {
		return out
	}
	for _, acc := range d.pool.Accounts() {
		if acc == nil {
			continue
		}
		out[acc.UID] = map[string]any{"nickname": acc.Nickname, "realm": acc.Realm}
	}
	return out
}

// usageAccountSummary 构造快照里的 account 对象（representative 取池中首个账号）。
func (d *DataPlane) usageAccountSummary() map[string]any {
	out := map[string]any{
		"uid": "", "domain": "", "issuer": "", "credential_file": "",
		"expires_at": 0, "accounts": 0, "accounts_ready": 0,
	}
	if d.pool == nil {
		return out
	}
	accs := d.pool.Accounts()
	out["accounts"] = len(accs)
	if d.gov != nil {
		out["accounts_ready"] = d.pool.ReadyCount(core.PickOptions{})
	}
	if len(accs) > 0 && accs[0] != nil {
		acc := accs[0]
		out["uid"] = acc.UID
		out["expires_at"] = acc.ExpiresAt
		out["credential_file"] = filepath.Base(acc.UID) + ".json"
	}
	return out
}

// usageAnalyticsAccounts 构造账号元数据列表。
func (d *DataPlane) usageAnalyticsAccounts() []usage.AnalyticsAccountInfo {
	if d.pool == nil {
		return nil
	}
	accs := d.pool.Accounts()
	out := make([]usage.AnalyticsAccountInfo, 0, len(accs))
	for _, acc := range accs {
		if acc == nil {
			continue
		}
		out = append(out, usage.AnalyticsAccountInfo{
			UID: acc.UID, Nickname: acc.Nickname, Realm: acc.Realm,
		})
	}
	return out
}

// usageKeyNames 构造 settings.api_keys 的 id→显示名映射，供 /usage/recent
// 把每行的 key 还原成用户起的名称（没起名的 key 由 perfRecentKeyName 回退成 id）。
func (d *DataPlane) usageKeyNames() map[string]string {
	records := d.keyRecords()
	if len(records) == 0 {
		return nil
	}
	out := make(map[string]string, len(records))
	for _, rec := range records {
		if rec.ID == "" || rec.Name == "" {
			continue
		}
		out[rec.ID] = rec.Name
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// usageAnalyticsKeys 构造 API key 元数据列表。
func (d *DataPlane) usageAnalyticsKeys() []usage.AnalyticsKeyInfo {
	records := d.keyRecords()
	out := make([]usage.AnalyticsKeyInfo, 0, len(records))
	for _, rec := range records {
		name := rec.Name
		if name == "" {
			name = rec.ID
		}
		out = append(out, usage.AnalyticsKeyInfo{
			Key: rec.ID, Name: name, Realm: rec.Realm, Enabled: true, Source: "panel",
		})
	}
	return out
}

// etagForBody 计算响应体的强 ETag。
func etagForBody(body []byte) string {
	sum := sha1.Sum(body) //nolint:gosec // ETag 只做 HTTP 缓存校验，不用于任何安全目的。
	return "\"" + hex.EncodeToString(sum[:]) + "\""
}

// writeCachedBody 写出带 ETag 的 JSON 响应字节：If-None-Match 命中回 304，
// 否则 200 并带上 Content-Type / Content-Length。
func writeCachedBody(w http.ResponseWriter, r *http.Request, tag string, body []byte) {
	w.Header().Set("ETag", tag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" {
		for _, part := range strings.Split(inm, ",") {
			part = strings.TrimSpace(part)
			part = strings.TrimPrefix(part, "W/")
			if part == tag || part == "*" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// writeJSONCached 写出 JSON，并支持 ETag / If-None-Match → 304。
func writeJSONCached(w http.ResponseWriter, r *http.Request, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error", "server_error")
		return
	}
	writeCachedBody(w, r, etagForBody(body), body)
}

// usageCacheKey 由 (path, rawQuery, X-Realm, 账本 size/mtime, 定价戳) 拼成响应缓存键。
func (d *DataPlane) usageCacheKey(r *http.Request) string {
	size, mtime := d.usageIndex().Stamp()
	var b strings.Builder
	b.WriteString(r.URL.Path)
	b.WriteByte('?')
	b.WriteString(r.URL.RawQuery)
	b.WriteByte('|')
	b.WriteString(strings.ToLower(strings.TrimSpace(r.Header.Get("X-Realm"))))
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(size, 10))
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(mtime, 10))
	b.WriteByte('|')
	b.WriteString(d.usagePricing().Stamp())
	return b.String()
}

// serveUsageCached 是 /usage* 的统一出口：
//  1. 先查按账本状态拼键的有界响应缓存：命中且 If-None-Match 匹配 → 304（不聚合），
//     命中但未 304 → 直接写缓存的 JSON 字节；
//  2. 未命中时经 singleflight 合并同一键的并发聚合，只让一个请求真的 build；
//  3. 结果按 ETag / Content-Length 写出。
func (d *DataPlane) serveUsageCached(w http.ResponseWriter, r *http.Request, build func() any) {
	key := d.usageCacheKey(r)
	cache := d.usageResponseCache()
	if e, ok := cache.get(key); ok {
		writeCachedBody(w, r, e.etag, e.body)
		return
	}
	v, err, _ := d.usageFlight.Do(key, func() (any, error) {
		if e, ok := cache.get(key); ok {
			return e, nil
		}
		payload := build()
		body, merr := json.Marshal(payload)
		if merr != nil {
			return nil, merr
		}
		e := usageCacheEntry{etag: etagForBody(body), body: body, stored: time.Now()}
		cache.put(key, e)
		return e, nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error", "server_error")
		return
	}
	e, _ := v.(usageCacheEntry)
	writeCachedBody(w, r, e.etag, e.body)
}

// buildWithRows 在账本读锁内把解析行交给 fn 聚合（不复制切片）。
// fn 只能读 rows，且不得再调用会触发账本刷新的方法（同 goroutine 会自锁）。
func (d *DataPlane) buildWithRows(fn func(rows []usage.Row) any) any {
	var out any
	d.usageIndex().ViewRows(func(rows []usage.Row) { out = fn(rows) })
	return out
}

// handleUsage 分派 M3 的用量路由。
func (d *DataPlane) handleUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusNotFound, "not found", "not_found_error")
		return
	}
	switch r.URL.Path {
	case "/usage", "/v1/usage":
		d.handleUsageSnapshot(w, r)
	case "/usage/timeseries":
		d.handleUsageTimeseries(w, r)
	case "/usage/by-account":
		d.handleUsageByAccount(w, r)
	case "/usage/analytics":
		d.handleUsageAnalytics(w, r)
	case "/usage/recent":
		d.handleUsageRecent(w, r)
	case "/usage/perf":
		d.handleUsagePerf(w, r)
	case "/usage/remaining":
		d.handleUsageRemaining(w, r)
	case "/v1/balance-summary":
		d.handleBalanceSummary(w, r)
	default:
		writeError(w, http.StatusNotFound, "not found", "not_found_error")
	}
}

// handleUsageSnapshot 处理 GET /usage 与 /v1/usage。
func (d *DataPlane) handleUsageSnapshot(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	realm := usageRealm(r, d.activeRealm())
	lo, hi := usageRangeWindow(q.Get("range"), q.Get("since"), q.Get("until"))
	d.serveUsageCached(w, r, func() any {
		return d.buildWithRows(func(rows []usage.Row) any {
			pricing := d.usagePricing()
			return usage.BuildSnapshot(rows, usage.SnapshotOptions{
				Realm: realm, Since: lo, Until: hi, Started: usageStarted,
				LogFile: d.usageLedgerPath(), USDCNY: pricing.USDCNY(),
				AccountsMap: d.usageAccountsMap(), Account: d.usageAccountSummary(),
			}, pricing)
		})
	})
}

// handleUsageTimeseries 处理 GET /usage/timeseries。
func (d *DataPlane) handleUsageTimeseries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	realm := usageRealm(r, d.activeRealm())
	lo, hi := usageRangeWindow(q.Get("range"), q.Get("since"), q.Get("until"))
	now := float64(time.Now().UnixNano()) / 1e9
	hiV := now
	if hi != nil {
		hiV = *hi
	}
	loV := hiV - 86400
	if lo != nil {
		loV = *lo
	}
	span := hiV - loV
	if span < 1 {
		span = 1
	}
	var step float64
	if raw := strings.TrimSpace(q.Get("bucket")); raw != "" {
		if n, err := strconv.ParseFloat(raw, 64); err == nil {
			if n < 60 {
				n = 60
			}
			step = n
		}
	}
	if step == 0 {
		switch {
		case span <= 6*3600:
			step = 60
		case span <= 14*86400:
			step = 3600
		default:
			step = 86400
		}
	}
	d.serveUsageCached(w, r, func() any {
		return d.buildWithRows(func(rows []usage.Row) any {
			return usage.BuildTimeseries(rows, usage.TimeseriesOptions{
				Realm: realm, Lo: loV, Hi: hiV, Step: step, Pricing: d.usagePricing(),
			})
		})
	})
}

// handleUsageByAccount 处理 GET /usage/by-account。
func (d *DataPlane) handleUsageByAccount(w http.ResponseWriter, r *http.Request) {
	d.serveUsageCached(w, r, func() any {
		return d.buildWithRows(func(rows []usage.Row) any {
			list := usage.BuildByAccount(rows)
			if d.pool != nil {
				names := make(map[string]string)
				for _, acc := range d.pool.Accounts() {
					if acc != nil && acc.UID != "" && strings.TrimSpace(acc.Nickname) != "" {
						names[acc.UID] = strings.TrimSpace(acc.Nickname)
					}
				}
				for _, item := range list {
					if uid, ok := item["account"].(string); ok {
						if nick, hit := names[uid]; hit {
							item["nickname"] = nick
						}
					}
				}
			}
			return list
		})
	})
}

// handleUsageAnalytics 处理 GET /usage/analytics。
func (d *DataPlane) handleUsageAnalytics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	realm := strings.ToLower(strings.TrimSpace(q.Get("realm")))
	lo, hi := usageRangeWindow(q.Get("range"), q.Get("since"), q.Get("until"))
	d.serveUsageCached(w, r, func() any {
		return d.buildWithRows(func(rows []usage.Row) any {
			return usage.ComputeAnalytics(rows, usage.AnalyticsOptions{
				Realm: realm, Since: lo, Until: hi, Now: float64(time.Now().Unix()),
			}, d.usagePricing(), d.usageAnalyticsAccounts(), d.usageAnalyticsKeys())
		})
	})
}

// usageAccountRealms 构造 uid → realm 映射（行里缺 realm 时按账号回填）。
func (d *DataPlane) usageAccountRealms() map[string]string {
	out := map[string]string{}
	if d.pool == nil {
		return out
	}
	for _, acc := range d.pool.Accounts() {
		if acc == nil || acc.UID == "" {
			continue
		}
		out[acc.UID] = acc.Realm
	}
	return out
}

// handleUsageRecent 处理 GET /usage/recent。
func (d *DataPlane) handleUsageRecent(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 100
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
			if limit < 1 {
				limit = 1
			}
			if limit > 1000 {
				limit = 1000
			}
		}
	}
	page := 1
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			page = n
			if page < 1 {
				page = 1
			}
		}
	}
	realm := usageRealm(r, d.activeRealm())
	d.serveUsageCached(w, r, func() any {
		return usage.RecentUsageFromLedger(d.usageIndex(), usage.RecentOptions{
			Limit: limit, Page: page, Realm: realm,
			AccountRealms: d.usageAccountRealms(), CurrentRealm: d.activeRealm(),
			KeyNames: d.usageKeyNames(),
		}, d.usagePricing())
	})
}

// handleUsagePerf 处理 GET /usage/perf。
func (d *DataPlane) handleUsagePerf(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sample := 5000
	if raw := strings.TrimSpace(q.Get("sample")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			sample = n
			if sample < 10 {
				sample = 10
			}
			if sample > 20000 {
				sample = 20000
			}
		}
	}
	realm := usageRealm(r, d.activeRealm())
	lo, hi := usageRangeWindow(q.Get("range"), q.Get("since"), q.Get("until"))
	d.serveUsageCached(w, r, func() any {
		return usage.PerfStatsFromLedger(d.usageIndex(), usage.PerfOptions{
			Realm: realm, Since: lo, Until: hi, Sample: sample,
			AccountRealms: d.usageAccountRealms(), CurrentRealm: d.activeRealm(),
		})
	})
}

// usageRemainingAccounts 把账号池转成 remaining 聚合需要的账号视图。
func (d *DataPlane) usageRemainingAccounts() []usage.RemainingAccount {
	if d.pool == nil {
		return nil
	}
	accs := d.pool.Accounts()
	out := make([]usage.RemainingAccount, 0, len(accs))
	for _, acc := range accs {
		if acc == nil || !acc.Enabled || acc.UID == "" {
			continue
		}
		ra := usage.RemainingAccount{UID: acc.UID, Nickname: acc.Nickname, Realm: acc.Realm}
		if len(acc.ModelCaps) > 0 {
			caps := make(map[string]usage.RemainingCap, len(acc.ModelCaps))
			for model, raw := range acc.ModelCaps {
				var c usage.RemainingCap
				if json.Unmarshal(raw, &c) == nil {
					caps[model] = c
				}
			}
			if len(caps) > 0 {
				ra.ModelCaps = caps
			}
		}
		out = append(out, ra)
	}
	return out
}

// handleUsageRemaining 处理 GET /usage/remaining。
func (d *DataPlane) handleUsageRemaining(w http.ResponseWriter, r *http.Request) {
	dir := d.usageDir()
	d.serveUsageCached(w, r, func() any {
		return d.buildWithRows(func(rows []usage.Row) any {
			events, _ := usage.LoadRemainingEvents(filepath.Join(dir, "limit-events.jsonl"))
			daily, _ := usage.LoadRemainingDaily(filepath.Join(dir, "estimate-daily.json"))
			return usage.RemainingUsage(rows, usage.RemainingOptions{
				Now:      float64(time.Now().UnixNano()) / 1e9,
				Location: time.Local,
				Accounts: d.usageRemainingAccounts(),
				Events:   events,
				Daily:    daily,
			})
		})
	})
}

// handleBalanceSummary 处理 GET /v1/balance-summary。
//
// 与 /usage* 一样先过 API Key / 面板会话鉴权（无凭证 401）；合法的 API Key、
// 面板 Session 或已配置的账号密钥都能通过 authorizeAPI。
func (d *DataPlane) handleBalanceSummary(w http.ResponseWriter, r *http.Request) {
	if _, ok := d.authorizeAPI(w, r); !ok {
		return
	}
	realm := usageRealm(r, d.activeRealm())
	var snaps []usage.CreditSnapshot
	if d.pool != nil {
		for _, acc := range d.pool.Accounts() {
			if acc == nil {
				continue
			}
			snap := usage.CreditSnapshot{Enabled: acc.Enabled, Realm: acc.Realm}
			if credits, ok := acc.Credits.(map[string]any); ok {
				snap.Remain = credits["remain"]
				snap.UpdatedAt = credits["updated_at"]
			} else if f, ok := acc.Credits.(float64); ok {
				snap.Remain = f
			}
			snaps = append(snaps, snap)
		}
	}
	// 直接 writeJSONCached（ETag/304 仍生效）：不能走 serveUsageCached，后者的缓存键
	// 只含账本 size/mtime 与定价戳，手动 POST /accounts/credits 刷新积分后不会失效，
	// 会导致 /v1/balance-summary 继续返回旧余额。
	writeJSONCached(w, r, usage.CreditBalanceSummary(snaps, realm))
}
