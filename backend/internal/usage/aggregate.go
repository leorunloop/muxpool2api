package usage

import (
	"sort"
	"time"
)

// usageFields 是 snapshot 折叠里逐字段累加的令牌/积分字段，口径同 Python
// 现有实现 的 USAGE_FIELDS。
var usageFields = []string{
	"prompt_tokens", "completion_tokens", "reasoning_tokens",
	"cached_tokens", "total_tokens", "credit",
}

// SnapshotOptions 是 /usage 快照的入参与装饰字段。
type SnapshotOptions struct {
	Realm   string
	Since   *float64
	Until   *float64
	Started float64
	LogFile string
	USDCNY  float64
	// AccountsMap / Account 由 server 层从账号池填充；可为 nil。
	AccountsMap map[string]any
	Account     map[string]any
}

// EmptyStats 新建一份空的用量快照，字段与 Python _empty_stats() 对齐。
func EmptyStats() map[string]any {
	return map[string]any{
		"requests":          0,
		"errors":            0,
		"prompt_tokens":     0,
		"completion_tokens": 0,
		"reasoning_tokens":  0,
		"cached_tokens":     0,
		"total_tokens":      0,
		"credit":            0.0,
		"cost_cny":          0.0,
		"cost_missing":      map[string]any{},
		"started":           0.0,
		"by_model":          map[string]any{},
		"by_model_realm":    map[string]any{},
		"by_model_acct":     map[string]any{},
		"ttft_ms_sum":       0, "ttft_samples": 0,
		"gen_ms_sum": 0, "gen_samples": 0,
		"wall_ms_sum": 0, "wall_samples": 0,
	}
}

// newUsageBucket 是一个 by_model* 桶。
func newUsageBucket() map[string]any {
	b := map[string]any{
		"requests": 0,
		"accounts": map[string]int{},
		"cost_cny": 0.0,
		"credit":   0.0,
	}
	for _, k := range usageFields[:5] {
		b[k] = 0
	}
	return b
}

func bumpInt(m map[string]any, key string, delta int) {
	m[key] = asFloat(m[key]) + float64(delta)
}

func bumpFlo(m map[string]any, key string, delta float64) {
	m[key] = asFloat(m[key]) + delta
}

// rowRealm 按当前规范row_realm：优先行内 realm；缺失时退回账号/默认。
func rowRealm(r *Row) string {
	if r.Realm != "" {
		return r.Realm
	}
	return "intl"
}

// realmAllFilter 表示「不按通道过滤」的查询口径：空、"all"，以及全局自动池
// 虚拟出口 "auto"（auto 真实调度到各通道，汇总口径与 all 一致）。
func realmAllFilter(realm string) bool {
	return realm == "" || realm == "all" || realm == "auto"
}

func rowMatchesRealm(r *Row, realm string) bool {
	if realmAllFilter(realm) {
		return true
	}
	return rowRealm(r) == realm
}

// foldCost 把一行估算成本折进桶（同 Python _fold_cost）。
func foldCost(bucket map[string]any, c Cost, model string) {
	if c.Known {
		bumpFlo(bucket, "cost_cny", c.CNY)
		return
	}
	if c.Disabled {
		return
	}
	missing, _ := bucket["cost_missing"].(map[string]any)
	if missing == nil {
		missing = map[string]any{}
		bucket["cost_missing"] = missing
	}
	mid := model
	if mid == "" {
		mid = "unknown"
	}
	missing[mid] = asFloat(missing[mid]) + 1
}

// FoldSnapshot 把一行折进一份快照（同 Python _fold_usage_snapshot）。
func FoldSnapshot(r *Row, snap map[string]any, realm string, since, until *float64, p *PricingSession) {
	if !rowMatchesRealm(r, realm) {
		return
	}
	at := r.At
	if since != nil && at < *since {
		return
	}
	if until != nil && at > *until {
		return
	}
	outcome := r.rowOutcome()
	var c Cost
	if p != nil {
		c = p.CostForRow(r, false)
	}
	// 上游没回 credit 的行：按定价表估算积分（只影响聚合，不改账本）。
	credit := RowCredit(r, p)
	model := r.Model
	if outcome != "completed" {
		bumpInt(snap, "errors", 1)
		if outcome != "client_aborted" {
			if credit != 0 {
				bumpFlo(snap, "credit", credit)
			}
			foldCost(snap, c, model)
		}
		return
	}
	m := model
	if m == "" {
		m = "unknown"
	}
	rr := rowRealm(r)
	acctID := r.Account
	acctKey := acctID
	if acctKey == "" {
		acctKey = "(unattributed)"
	}
	known := c.Known
	cny := 0.0
	if known {
		cny = c.CNY
	}
	bumpInt(snap, "requests", 1)
	values := map[string]float64{
		"prompt_tokens":     float64(r.PromptTokens),
		"completion_tokens": float64(r.CompTokens),
		"reasoning_tokens":  float64(r.ReasonTokens),
		"cached_tokens":     float64(r.CachedTokens),
		"total_tokens":      float64(r.TotalTokens),
		"credit":            credit,
	}
	for k, v := range values {
		bumpFlo(snap, k, v)
	}
	foldCost(snap, c, model)

	per := childBucket(childMap(snap, "by_model"), m)
	perRealm := childBucket(childMap(childMap(snap, "by_model_realm"), m), rr)
	perAcct := childBucket(childMap(childMap2(snap, "by_model_acct", m), rr), acctKey)

	bumpInt(per, "requests", 1)
	bumpInt(perRealm, "requests", 1)
	bumpInt(perAcct, "requests", 1)
	for k, v := range values {
		bumpFlo(per, k, v)
		bumpFlo(perRealm, k, v)
		bumpFlo(perAcct, k, v)
	}
	for _, b := range []map[string]any{per, perRealm, perAcct} {
		if known {
			bumpFlo(b, "cost_cny", cny)
		}
		if acctID != "" {
			accs, _ := b["accounts"].(map[string]int)
			accs[acctID]++
		}
	}
}

func childMap(parent map[string]any, key string) map[string]any {
	m, ok := parent[key].(map[string]any)
	if !ok {
		m = map[string]any{}
		parent[key] = m
	}
	return m
}

func childMap2(parent map[string]any, k1, k2 string) map[string]any {
	return childMap(childMap(parent, k1), k2)
}

func childBucket(parent map[string]any, key string) map[string]any {
	m, ok := parent[key].(map[string]any)
	if !ok {
		m = newUsageBucket()
		parent[key] = m
	}
	return m
}

// BuildSnapshot 生成 /usage 的响应对象。
func BuildSnapshot(rows []Row, opts SnapshotOptions, p *Pricing) map[string]any {
	snap := EmptyStats()
	var session *PricingSession
	if p != nil {
		session = p.NewSession()
	}
	for i := range rows {
		FoldSnapshot(&rows[i], snap, opts.Realm, opts.Since, opts.Until, session)
	}
	snap["started"] = opts.Started
	snap["since"] = time.Unix(int64(opts.Started), 0).Format("2006-01-02 15:04:05")
	snap["log_file"] = opts.LogFile
	realm := opts.Realm
	if realm == "" {
		realm = "all"
	}
	snap["realm"] = realm
	snap["usd_cny"] = opts.USDCNY
	if opts.AccountsMap == nil {
		opts.AccountsMap = map[string]any{}
	}
	snap["accounts_map"] = opts.AccountsMap
	if opts.Account == nil {
		opts.Account = map[string]any{}
	}
	snap["account"] = opts.Account
	return snap
}

// TimeseriesOptions 是 /usage/timeseries 的入参（区间已由调用方解析）。
type TimeseriesOptions struct {
	Realm   string
	Lo      float64
	Hi      float64
	Step    float64
	Pricing *Pricing
}

// seriesBucket 是序列的一个时间桶。
type seriesBucket struct {
	At     float64 `json:"at"`
	Reqs   int     `json:"requests"`
	Errs   int     `json:"errors"`
	Prompt int     `json:"prompt_tokens"`
	Comp   int     `json:"completion_tokens"`
	Reason int     `json:"reasoning_tokens"`
	Cached int     `json:"cached_tokens"`
	Total  int     `json:"total_tokens"`
	Credit float64 `json:"credit"`
}

// seriesCredit 是 credits 数组里的一条最近计费记录。
type seriesCredit struct {
	At          float64 `json:"at"`
	ISO         string  `json:"iso"`
	Model       string  `json:"model"`
	Account     string  `json:"account"`
	Credit      float64 `json:"credit"`
	TotalTokens int     `json:"total_tokens"`
}

// seriesOrigin 返回给定步长对齐的网格原点（同 Python _usage_timeseries_scan）。
func seriesOrigin(lo, step float64) float64 {
	t := time.Unix(int64(lo), 0).In(time.Local)
	switch step {
	case 86400:
		midnight := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
		return float64(midnight.Unix())
	case 3600:
		hour := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, time.Local)
		return float64(hour.Unix())
	case 60:
		return float64((int64(lo) / 60) * 60)
	default:
		return lo
	}
}

// seriesCreditsKeep 是 timeseries 响应里 credits 数组最多保留的条数。
const seriesCreditsKeep = 50

// BuildTimeseries 生成 /usage/timeseries 的响应对象。
func BuildTimeseries(rows []Row, opts TimeseriesOptions) map[string]any {
	step := opts.Step
	origin := seriesOrigin(opts.Lo, step)
	buckets := map[int64]*seriesBucket{}
	var session *PricingSession
	if opts.Pricing != nil {
		session = opts.Pricing.NewSession()
	}
	var credits []seriesCredit
	creditSeq := 0
	for i := range rows {
		r := &rows[i]
		if !rowMatchesRealm(r, opts.Realm) {
			continue
		}
		if r.At < opts.Lo || r.At > opts.Hi {
			continue
		}
		key := int64((r.At - origin) / step)
		b, ok := buckets[key]
		if !ok {
			b = &seriesBucket{At: origin + float64(key)*step}
			buckets[key] = b
		}
		switch r.rowOutcome() {
		case "completed":
			b.Reqs++
			b.Prompt += r.PromptTokens
			b.Comp += r.CompTokens
			b.Reason += r.ReasonTokens
			b.Cached += r.CachedTokens
			b.Total += r.TotalTokens
		default:
			b.Errs++
		}
		credit := RowCredit(r, session)
		if r.rowOutcome() != "client_aborted" {
			b.Credit += credit
		}
		if credit > 0 {
			creditSeq++
			credits = append(credits, seriesCredit{
				At: r.At, ISO: r.ISO, Model: r.Model, Account: r.Account,
				Credit: credit, TotalTokens: r.TotalTokens,
			})
		}
	}
	keys := make([]int64, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	series := make([]*seriesBucket, 0, len(keys))
	for _, k := range keys {
		series = append(series, buckets[k])
	}
	// at 倒序；同 at 保持日志顺序（稳定排序）。
	sort.SliceStable(credits, func(i, j int) bool { return credits[i].At > credits[j].At })
	if len(credits) > seriesCreditsKeep {
		credits = credits[:seriesCreditsKeep]
	}
	if credits == nil {
		credits = []seriesCredit{}
	}
	realm := opts.Realm
	if realm == "" {
		realm = "all"
	}
	return map[string]any{
		"ok":             true,
		"realm":          realm,
		"bucket_seconds": step,
		"since":          opts.Lo,
		"until":          opts.Hi,
		"series":         series,
		"credits":        credits,
	}
}

// byAccountBucket 是 /usage/by-account 的一行。
type byAccountBucket struct {
	Account          string
	Requests         int
	PromptTokens     int
	CompletionTokens int
	ReasoningTokens  int
	CachedTokens     int
	TotalTokens      int
	Models           map[string]int

	// order / modelOrder 记录首次出现的次序，给并列的桶与模型做稳定的
	// tie-break（Python 的 dict 保持插入序，sorted 是稳定排序）。
	order      int
	modelOrder map[string]int
}

// BuildByAccount 生成 /usage/by-account 的响应（list）。
func BuildByAccount(rows []Row) []map[string]any {
	buckets := map[string]*byAccountBucket{}
	for i := range rows {
		r := &rows[i]
		if r.Error {
			continue
		}
		key := r.Account
		if key == "" {
			key = "(unattributed)"
		}
		b, ok := buckets[key]
		if !ok {
			b = &byAccountBucket{Account: key, Models: map[string]int{}, modelOrder: map[string]int{}, order: len(buckets)}
			buckets[key] = b
		}
		b.Requests++
		b.PromptTokens += r.PromptTokens
		b.CompletionTokens += r.CompTokens
		b.ReasoningTokens += r.ReasonTokens
		b.CachedTokens += r.CachedTokens
		b.TotalTokens += r.TotalTokens
		model := r.Model
		if model == "" {
			model = "?"
		}
		if _, seen := b.modelOrder[model]; !seen {
			b.modelOrder[model] = len(b.modelOrder)
		}
		b.Models[model]++
	}
	out := make([]*byAccountBucket, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].TotalTokens != out[j].TotalTokens {
			return out[i].TotalTokens > out[j].TotalTokens
		}
		return out[i].order < out[j].order
	})
	res := make([]map[string]any, 0, len(out))
	for _, b := range out {
		models := make([][2]any, 0, len(b.Models))
		for m, n := range b.Models {
			models = append(models, [2]any{m, n})
		}
		sort.SliceStable(models, func(i, j int) bool {
			ci, cj := models[i][1].(int), models[j][1].(int)
			if ci != cj {
				return ci > cj
			}
			return b.modelOrder[models[i][0].(string)] < b.modelOrder[models[j][0].(string)]
		})
		if len(models) > 5 {
			models = models[:5]
		}
		res = append(res, map[string]any{
			"account":           b.Account,
			"requests":          b.Requests,
			"prompt_tokens":     b.PromptTokens,
			"completion_tokens": b.CompletionTokens,
			"reasoning_tokens":  b.ReasoningTokens,
			"cached_tokens":     b.CachedTokens,
			"total_tokens":      b.TotalTokens,
			"models":            models,
		})
	}
	return res
}

// RowCredit 返回一行应计入统计的积分：上游回报过（>0）以上游为准；上游
// 没回时用本地估算值。只用于聚合/展示，不写回账本，也不扣减内存余额。
func RowCredit(r *Row, s *PricingSession) float64 {
	if r == nil {
		return 0
	}
	// 上游真实回报过的 credit（非 estimated）一律原样采用；
	// 历史 estimated 行与无 credit 行统一走当前渠道公式重算，保证明细与总和一致。
	if r.Credit > 0 && r.CreditSource != "estimated" {
		return r.Credit
	}
	if r.Kind != "" && r.Kind != "chat" {
		return r.Credit
	}
	if r.rowOutcome() != "completed" {
		return r.Credit
	}
	if credit, ok := s.EstimateCredit(r); ok {
		return credit
	}
	return r.Credit
}
