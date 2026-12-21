package usage

import (
	"encoding/json"
	"strings"
)

// RecentOptions 是 /usage/recent 的输入选项。
//
// Limit / Page <=0 时分别取默认值 100 / 1。Realm 为空或 "all" 表示不按 realm
// 过滤（与 Python realm_scope(realm) 的 None 分支一致）；否则按 row 的 realm
// 过滤，并参与 total 计数。
//
// AccountRealms / CurrentRealm 用于老行没有 realm 字段时的 row_realm 回退
// （账号 → 模型 → CURRENT_REALM）。KeyNames 是 settings 里 id→显示名的映射；
// 没命中时 key_name 就是 key 本身，空 key 的 key_name 是 ""。
type RecentOptions struct {
	Limit         int
	Page          int
	Realm         string
	AccountRealms map[string]string
	CurrentRealm  string
	KeyNames      map[string]string
}

// perfRecentPageParams 按当前规范 limit/page 归一化。
func perfRecentPageParams(limit, page int) (int, int) {
	if limit <= 0 {
		limit = 100
	}
	if page <= 0 {
		page = 1
	}
	return limit, page
}

// perfRecentKeyName 按当前规范key_label：空 → ""；有显示名 → 显示名（去空白，
// 空则保留 id）；没登记的 id 原样返回。Go 侧没有 settings 时 KeyNames 为 nil，
// 结果就是 key 本身。
func perfRecentKeyName(key string, names map[string]string) string {
	if key == "" {
		return ""
	}
	if names != nil {
		if name, ok := names[key]; ok {
			if trimmed := strings.TrimSpace(name); trimmed != "" {
				return trimmed
			}
		}
	}
	return key
}

func perfRecentNumOrNil(v float64) any {
	if v == 0 {
		return nil
	}
	return v
}

// perfRecentViaDerived 复刻 Python pricing.match_source 里「老策略行没有 via
// 字段，只能拿当前映射表解释」的分支：模型没写 via、当前覆盖表把这个模型指到
// 同一条 or_id → via 记为 override、override_from 记模型名、via_derived=true。
// Go 的 Pricing.Cost 不保存 override_from / via_derived，只能在 recent 补齐。
func perfRecentViaDerived(p *Pricing, model, orID string) (derived bool, overrideFrom string) {
	doc := p.Load()
	if doc == nil {
		return false, ""
	}
	e := doc.Models[model]
	if e == nil {
		return false, ""
	}
	switch strings.TrimSpace(e.Via) {
	case "variant", "override", "direct":
		return false, ""
	}
	if orID == "" {
		return false, ""
	}
	if ov := p.Overrides()[model]; ov != "" && ov == orID {
		return true, model
	}
	return false, ""
}

// perfRecentSetCost 往一行输出里写 15 个 cost_* 字段。
//
// Python 在「未定价」时整组给 None（cost_backfilled=false、cost_via_derived
// 也是 None），而 Go 的 CostForJSON 会把零值 0.0 / "builtin" / false 写出去，
// 所以这里不用 CostForJSON 的默认值，而是自己按 Python recent_usage 的
// `if known else None` 语义落键。pricing 为 nil 时等同于「全部未定价」。
func perfRecentSetCost(out map[string]any, r *Row, pricing *Pricing) {
	out["cost_cny"] = nil
	out["cost_band"] = nil
	out["cost_source"] = nil
	out["cost_source_at"] = nil
	out["cost_backfilled"] = false
	out["cost_rates"] = nil
	out["cost_unit"] = nil
	out["cost_currency"] = nil
	out["cost_usd_cny"] = nil
	out["cost_or_id"] = nil
	out["cost_via"] = nil
	out["cost_inherited_from"] = nil
	out["cost_override_from"] = nil
	out["cost_band_note"] = nil
	out["cost_via_derived"] = nil

	if pricing == nil {
		return
	}
	cost := pricing.CostForRow(r, true)
	if !cost.Known {
		return
	}

	out["cost_cny"] = perfPyRound(cost.CNY, 6)
	if cost.Band != nil {
		out["cost_band"] = *cost.Band
	}
	out["cost_source"] = cost.Source
	if cost.SourceAt != nil {
		out["cost_source_at"] = *cost.SourceAt
	}
	out["cost_backfilled"] = cost.Backfilled
	out["cost_rates"] = cost.Rates
	out["cost_unit"] = cost.Unit
	out["cost_currency"] = cost.Currency
	out["cost_usd_cny"] = cost.USDCNY
	out["cost_or_id"] = cost.ORID
	out["cost_via"] = cost.Via
	if cost.Inherited != "" {
		out["cost_inherited_from"] = cost.Inherited
	}
	if cost.BandNote != "" {
		out["cost_band_note"] = cost.BandNote
	}

	derived, overrideFrom := perfRecentViaDerived(pricing, r.Model, cost.ORID)
	if derived {
		out["cost_via"] = "override"
		out["cost_override_from"] = overrideFrom
	}
	out["cost_via_derived"] = derived
}

// perfRecentRowMap 把 Row 还原成 recent 行的基本字段（cost_* 与 key_name 另外
// 补）。Row 的字段标签带 omitempty，直接 json.Marshal 会丢掉 stream:false / key:""，
// 而 Python recent 行里这些键总在（record_usage 总会写），所以这里显式重建
// record_usage 的固定字段集合。相对原始 JSON 丢掉的只有 Row 结构体里没有的字段
// （requested_model、usage_missing、reasoning_effort、media 字段、proxy_slot 等），
// 需要逐字段与 Python 对齐时请用 RecentUsageFromLines。
func perfRecentRowMap(r *Row) map[string]any {
	m := map[string]any{
		"at":                r.At,
		"iso":               r.ISO,
		"model":             r.Model,
		"stream":            r.Stream,
		"outcome":           r.rowOutcome(),
		"kind":              r.Kind,
		"elapsed_ms":        perfRecentNumOrNil(r.ElapsedMS),
		"ttft_ms":           perfRecentNumOrNil(r.TTFTMS),
		"gen_ms":            perfRecentNumOrNil(r.GenMS),
		"prompt_tokens":     r.PromptTokens,
		"completion_tokens": r.CompTokens,
		"reasoning_tokens":  r.ReasonTokens,
		"cached_tokens":     r.CachedTokens,
		"total_tokens":      r.TotalTokens,
		"credit":            r.Credit,
		"credit_source":     r.CreditSource,
		"realm":             r.Realm,
		"key":               r.Key,
		"cost_policy":       r.CostPolicy,
	}
	if r.Account != "" {
		m["account"] = r.Account
	}
	if r.TokensPerSec != 0 {
		m["tokens_per_sec"] = r.TokensPerSec
	}
	if r.CacheHitPct != 0 {
		m["cache_hit_pct"] = r.CacheHitPct
	}
	if r.Error {
		m["error"] = true
	}
	if r.Status != 0 {
		m["status"] = r.Status
	}
	if r.Message != "" {
		m["message"] = r.Message
	}
	return m
}

// perfRecentResult 组装 recent_usage 的响应外壳。
func perfRecentResult(total, page, limit, totalPages int, usdCNY float64, rows []map[string]any) map[string]any {
	out := make([]any, len(rows))
	for i := range rows {
		out[i] = rows[i]
	}
	return map[string]any{
		"total":       total,
		"page":        page,
		"limit":       limit,
		"total_pages": totalPages,
		"usd_cny":     usdCNY,
		"rows":        out,
	}
}

func perfRecentUSDRate(pricing *Pricing) float64 {
	if pricing == nil {
		return 1.0
	}
	return pricing.USDCNY()
}

// RecentUsage 是面向 []Row 的便捷入口（rows 应已按 realm 过滤好，total 取
// len(rows)，page 1 是最新的一行）。返回结构与 Python recent_usage 一致。
func RecentUsage(rows []Row, limit, page int, pricing *Pricing) map[string]any {
	limit, page = perfRecentPageParams(limit, page)
	total := len(rows)
	totalPages := 1
	if total > 0 {
		totalPages = (total + limit - 1) / limit
	}
	if page > totalPages {
		page = totalPages
	}

	start := (page - 1) * limit
	end := start + limit
	if start > total {
		start = total
	}
	if end > total {
		end = total
	}

	outRows := make([]map[string]any, 0, end-start)
	for i := total - 1 - start; i >= 0 && i > total-1-end; i-- {
		r := &rows[i]
		m := perfRecentRowMap(r)
		m["key_name"] = perfRecentKeyName(r.Key, nil)
		perfRecentSetCost(m, r, pricing)
		perfRecentApplyCreditEstimate(m, r, pricing)
		outRows = append(outRows, m)
	}
	return perfRecentResult(total, page, limit, totalPages, perfRecentUSDRate(pricing), outRows)
}

// RecentUsageFromLines 为recent_usage 的完整对拍入口：直接吃 usage.jsonl
// 的原始行，保留行里的全部字段（requested_model、usage_missing、reasoning_effort、
// proxy_slot、media 字段……），并在其上叠加 key_name 与 15 个 cost_* 字段。
//
// total 的计数语义与 Python count_usage_rows 相同：不按 realm 过滤时数所有非空行
// （包括解析不了的坏行）；按 realm 过滤时数能解析且 row_realm 命中的行。
func RecentUsageFromLines(lines [][]byte, opts RecentOptions, pricing *Pricing) map[string]any {
	limit, page := perfRecentPageParams(opts.Limit, opts.Page)
	realm := opts.Realm
	if realmAllFilter(realm) {
		realm = ""
	}
	realmOpts := PerfOptions{AccountRealms: opts.AccountRealms, CurrentRealm: opts.CurrentRealm}

	total := 0
	if realm == "" {
		for _, line := range lines {
			if strings.TrimSpace(string(line)) != "" {
				total++
			}
		}
	} else {
		for _, line := range lines {
			if strings.TrimSpace(string(line)) == "" {
				continue
			}
			m := rawMap(line)
			if m == nil {
				continue
			}
			if perfRowRealm(m, realmOpts) == realm {
				total++
			}
		}
	}

	totalPages := 1
	if total > 0 {
		totalPages = (total + limit - 1) / limit
	}
	if page > totalPages {
		page = totalPages
	}

	need := page * limit
	from := (page - 1) * limit
	matched := make([]map[string]any, 0, need)
	parsedLines := make([][]byte, 0, need)
	for i := len(lines) - 1; i >= 0 && len(matched) < need; i-- {
		line := lines[i]
		if strings.TrimSpace(string(line)) == "" {
			continue
		}
		m := rawMap(line)
		if m == nil {
			continue
		}
		if realm != "" && perfRowRealm(m, realmOpts) != realm {
			continue
		}
		matched = append(matched, m)
		parsedLines = append(parsedLines, line)
	}

	outRows := make([]map[string]any, 0, limit)
	for i := from; i < len(matched) && i < from+limit; i++ {
		m := matched[i]
		row := &Row{}
		if err := json.Unmarshal(parsedLines[i], row); err != nil {
			continue
		}
		m["key_name"] = perfRecentKeyName(perfRecentStrField(m, "key"), opts.KeyNames)
		perfRecentSetCost(m, row, pricing)
		perfRecentApplyCreditEstimate(m, row, pricing)
		outRows = append(outRows, m)
	}
	return perfRecentResult(total, page, limit, totalPages, perfRecentUSDRate(pricing), outRows)
}

func perfRecentStrField(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// RecentUsageFromLedger 是 /usage/recent 的账本入口：total 用常驻索引计数，
// 明细只从账本尾部流式取（最多 need 条命中 realm 的行），不再复制全量行。
func RecentUsageFromLedger(l *Ledger, opts RecentOptions, pricing *Pricing) map[string]any {
	limit, page := perfRecentPageParams(opts.Limit, opts.Page)
	realm := opts.Realm
	if realmAllFilter(realm) {
		realm = ""
	}
	realmOpts := PerfOptions{AccountRealms: opts.AccountRealms, CurrentRealm: opts.CurrentRealm}

	total := 0
	if realm == "" {
		total = l.NonEmptyLines()
	} else {
		l.ViewRows(func(rows []Row) {
			for i := range rows {
				if perfRowRealmStruct(&rows[i], realmOpts) == realm {
					total++
				}
			}
		})
	}

	totalPages := 1
	if total > 0 {
		totalPages = (total + limit - 1) / limit
	}
	if page > totalPages {
		page = totalPages
	}
	need := page * limit
	from := (page - 1) * limit

	matched := make([]map[string]any, 0, need)
	parsedLines := make([][]byte, 0, need)
	if need > 0 {
		l.ScanTail(func(line []byte) bool {
			if strings.TrimSpace(string(line)) == "" {
				return true
			}
			m := rawMap(line)
			if m == nil {
				return true
			}
			if realm != "" && perfRowRealm(m, realmOpts) != realm {
				return true
			}
			matched = append(matched, m)
			parsedLines = append(parsedLines, append([]byte{}, line...))
			return len(matched) < need
		})
	}

	outRows := make([]map[string]any, 0, limit)
	for i := from; i < len(matched) && i < from+limit; i++ {
		m := matched[i]
		row := &Row{}
		if err := json.Unmarshal(parsedLines[i], row); err != nil {
			continue
		}
		m["key_name"] = perfRecentKeyName(perfRecentStrField(m, "key"), opts.KeyNames)
		perfRecentSetCost(m, row, pricing)
		perfRecentApplyCreditEstimate(m, row, pricing)
		outRows = append(outRows, m)
	}
	return perfRecentResult(total, page, limit, totalPages, perfRecentUSDRate(pricing), outRows)
}

// perfRecentApplyCreditEstimate 为没有上游真实 credit 的行补算本地积分。
// 上游真实回报过 credit（>0 且非 estimated）的行一律以上游为准；历史已标
// estimated 的行也会按当前分渠道公式重算，确保明细逐条加总与顶部总积分一致。
func perfRecentApplyCreditEstimate(out map[string]any, r *Row, pricing *Pricing) {
	if out == nil || r == nil || pricing == nil {
		return
	}
	if r.Credit > 0 && r.CreditSource != "estimated" {
		return
	}
	if r.Kind != "" && r.Kind != "chat" {
		return
	}
	if r.rowOutcome() != "completed" {
		return
	}
	credit, ok := pricing.EstimateCredit(r)
	if !ok || credit <= 0 {
		return
	}
	out["credit"] = perfPyRound(credit, 6)
	out["credit_source"] = "estimated"
}
