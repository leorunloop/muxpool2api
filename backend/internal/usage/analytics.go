package usage

import (
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
)

// 本文件是 /usage/analytics 的聚合运算，按当前规范现有实现 的
// compute_usage_analytics()。输入行来自 usage.jsonl，结构见 Row。
//
// 与 Python 的差别只在扫描方式：Python 有一条「日桶/小时桶逼近窗口」的
// 增量路径，这里始终按行折一次 all-time 半与（可选的）窗口半，结果在浮点
// 结合顺序上可能与日桶求和差最后几个 ulp，整数与字符串一致。

const (
	analyticsKeyBucketBefore  = "__before_keys__"
	analyticsKeyBucketAnon    = "__no_key__"
	analyticsKeyBucketUnknown = "__unknown_key__"
	analyticsKeyModelTopN     = 5
)

// AnalyticsOptions 是 ComputeAnalytics 的查询条件。
type AnalyticsOptions struct {
	Realm string   // 原始 realm 查询参数："" / "all" 表示全部
	Since *float64 // 已解析的窗口下界（含）
	Until *float64 // 已解析的窗口上界（含）
	Now   float64  // unix 秒；调用方解析 since/until 用，聚合本身不依赖时钟
}

// AnalyticsAccountInfo 是账号池提供的账号元数据。
type AnalyticsAccountInfo struct {
	UID      string
	Nickname string
	Realm    string
	Domain   string
}

// AnalyticsKeyInfo 是面板配置的 API key 元数据。
type AnalyticsKeyInfo struct {
	Key     string
	Name    string
	Realm   string
	Enabled bool
	Source  string
}

// analyticsStat 是一份原始统计累加器（实现_new_analytics_stat()）。
type analyticsStat struct {
	Requests         int
	Errors           int
	PromptTokens     int
	CompletionTokens int
	ReasoningTokens  int
	CachedTokens     int
	TotalTokens      int
	Credit           float64
	CostCNY          float64
	TTFTSum          float64
	TTFTN            int
	SpeedSum         float64
	SpeedN           int
	ElapsedSum       float64
	ElapsedN         int

	// finalize() 推导出的字段。
	CacheHitPct    float64
	ReasoningRatio float64
	TTFTMSAvg      int
	SpeedAvg       float64
	ElapsedMSAvg   int
}

type analyticsVals struct {
	prompt     int
	completion int
	reasoning  int
	cached     int
	total      int
	credit     float64
	ttft       float64
	speed      float64
	elapsed    float64
}

func analyticsNewStat() *analyticsStat { return &analyticsStat{} }

func (s *analyticsStat) feed(v analyticsVals, isErr bool, costCNY float64) {
	if isErr {
		s.Errors++
	} else {
		s.Requests++
	}
	s.PromptTokens += v.prompt
	s.CompletionTokens += v.completion
	s.ReasoningTokens += v.reasoning
	s.CachedTokens += v.cached
	s.TotalTokens += v.total
	s.Credit += v.credit
	s.CostCNY += costCNY
	if v.ttft != 0 {
		s.TTFTSum += v.ttft
		s.TTFTN++
	}
	if v.speed != 0 {
		s.SpeedSum += v.speed
		s.SpeedN++
	}
	if v.elapsed != 0 {
		s.ElapsedSum += v.elapsed
		s.ElapsedN++
	}
}

func (s *analyticsStat) add(o *analyticsStat) {
	s.Requests += o.Requests
	s.Errors += o.Errors
	s.PromptTokens += o.PromptTokens
	s.CompletionTokens += o.CompletionTokens
	s.ReasoningTokens += o.ReasoningTokens
	s.CachedTokens += o.CachedTokens
	s.TotalTokens += o.TotalTokens
	s.Credit += o.Credit
	s.CostCNY += o.CostCNY
	s.TTFTSum += o.TTFTSum
	s.TTFTN += o.TTFTN
	s.SpeedSum += o.SpeedSum
	s.SpeedN += o.SpeedN
	s.ElapsedSum += o.ElapsedSum
	s.ElapsedN += o.ElapsedN
}

func (s *analyticsStat) clone() *analyticsStat {
	c := *s
	return &c
}

// analyticsRound1 按当前规范round(x, 1)：按十进制一位小数的最近值舍入
// （半数取偶由 strconv 的十进制格式化完成）。
func analyticsRound1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	f, err := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 1, 64), 64)
	if err != nil {
		return v
	}
	return f
}

// analyticsRoundInt 按当前规范round(x)（无 ndigits）：返回 int，半数取偶。
func analyticsRoundInt(v float64) int {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return int(math.RoundToEven(v))
}

func (s *analyticsStat) finalize() *analyticsStat {
	s.CacheHitPct = 0
	s.ReasoningRatio = 0
	s.TTFTMSAvg = 0
	s.SpeedAvg = 0
	s.ElapsedMSAvg = 0
	if s.PromptTokens > 0 {
		s.CacheHitPct = analyticsRound1(float64(s.CachedTokens) / float64(s.PromptTokens) * 100)
	}
	if s.CompletionTokens > 0 {
		s.ReasoningRatio = analyticsRound1(float64(s.ReasoningTokens) / float64(s.CompletionTokens) * 100)
	}
	if s.TTFTN > 0 {
		s.TTFTMSAvg = analyticsRoundInt(s.TTFTSum / float64(s.TTFTN))
	}
	if s.SpeedN > 0 {
		s.SpeedAvg = analyticsRound1(s.SpeedSum / float64(s.SpeedN))
	}
	if s.ElapsedN > 0 {
		s.ElapsedMSAvg = analyticsRoundInt(s.ElapsedSum / float64(s.ElapsedN))
	}
	return s
}

func (s *analyticsStat) toMap() map[string]any {
	return map[string]any{
		"requests":          s.Requests,
		"errors":            s.Errors,
		"prompt_tokens":     s.PromptTokens,
		"completion_tokens": s.CompletionTokens,
		"reasoning_tokens":  s.ReasoningTokens,
		"cached_tokens":     s.CachedTokens,
		"total_tokens":      s.TotalTokens,
		"credit":            s.Credit,
		"cost_cny":          s.CostCNY,
		"ttft_sum":          s.TTFTSum,
		"ttft_n":            s.TTFTN,
		"speed_sum":         s.SpeedSum,
		"speed_n":           s.SpeedN,
		"elapsed_sum":       s.ElapsedSum,
		"elapsed_n":         s.ElapsedN,
		"cache_hit_pct":     s.CacheHitPct,
		"reasoning_ratio":   s.ReasoningRatio,
		"ttft_ms_avg":       s.TTFTMSAvg,
		"speed_avg":         s.SpeedAvg,
		"elapsed_ms_avg":    s.ElapsedMSAvg,
	}
}

// analyticsModelStat 是一个 {model: {requests, tokens, reasoning, cost_cny}} 桶。
type analyticsModelStat struct {
	Requests  int
	Tokens    int
	Reasoning int
	CostCNY   float64
}

func (m *analyticsModelStat) toMap(includeCost bool) map[string]any {
	out := map[string]any{
		"requests":  m.Requests,
		"tokens":    m.Tokens,
		"reasoning": m.Reasoning,
	}
	if includeCost {
		out["cost_cny"] = m.CostCNY
	}
	return out
}

type analyticsModelMap struct {
	Entries map[string]*analyticsModelStat
	Order   []string
}

func analyticsNewModelMap() *analyticsModelMap {
	return &analyticsModelMap{Entries: map[string]*analyticsModelStat{}}
}

func (m *analyticsModelMap) clone() *analyticsModelMap {
	out := analyticsNewModelMap()
	for _, k := range m.Order {
		c := *m.Entries[k]
		out.Entries[k] = &c
		out.Order = append(out.Order, k)
	}
	return out
}

func (m *analyticsModelMap) bump(mid string, v analyticsVals, isErr bool, costCNY float64) {
	if isErr {
		return
	}
	tm := m.Entries[mid]
	if tm == nil {
		tm = &analyticsModelStat{}
		m.Entries[mid] = tm
		m.Order = append(m.Order, mid)
	}
	tm.Requests++
	tm.Tokens += v.total
	tm.Reasoning += v.reasoning
	tm.CostCNY += costCNY
}

func (m *analyticsModelMap) toAny(includeCost bool) map[string]any {
	out := make(map[string]any, len(m.Entries))
	for _, k := range m.Order {
		out[k] = m.Entries[k].toMap(includeCost)
	}
	return out
}

type analyticsAcctEntry struct {
	UID      string
	Nickname string
	Realm    string
	Domain   string
	Stat     *analyticsStat
	Models   *analyticsModelMap
}

type analyticsModelEntry struct {
	Model string
	Stat  *analyticsStat
}

type analyticsKeyEntry struct {
	Key    string
	Stat   *analyticsStat
	Models *analyticsModelMap
	Realms map[string]int
	LastAt float64
}

type analyticsMaps struct {
	Summary    *analyticsStat
	Accts      map[string]*analyticsAcctEntry
	AcctOrder  []string
	Models     map[string]*analyticsModelEntry
	ModelOrder []string
	Keys       map[string]*analyticsKeyEntry
	KeyOrder   []string
}

func analyticsNewMaps() *analyticsMaps {
	return &analyticsMaps{
		Summary: analyticsNewStat(),
		Accts:   map[string]*analyticsAcctEntry{},
		Models:  map[string]*analyticsModelEntry{},
		Keys:    map[string]*analyticsKeyEntry{},
	}
}

// analyticsRowRealm 按当前规范row_realm()：行内 realm → 账号 → 模型推断
// → CURRENT_REALM。
func analyticsRowRealm(r *Row, acctRealms map[string]string, currentRealm string) string {
	if r.Realm != "" {
		return r.Realm
	}
	if r.Account != "" && acctRealms != nil {
		if realm, ok := acctRealms[r.Account]; ok {
			return realm
		}
	}
	if r.Model != "" {
		return analyticsDetectModelRealm(r.Model, currentRealm)
	}
	// 与 现有实现 一致：既无 account 也无 model 的老行归 intl，
	// 不跟随 MUXPOOL2API_PROXY_DEFAULT_REALM。
	return "intl"
}

func analyticsCurrentRealm() string {
	if v, ok := os.LookupEnv("MUXPOOL2API_PROXY_DEFAULT_REALM"); ok {
		return v
	}
	return "intl"
}

// analyticsDetectModelRealm 对齐 现有实现()。
func analyticsDetectModelRealm(modelID, currentRealm string) string {
	if modelID == "" {
		return currentRealm
	}
	m := strings.ToLower(modelID)
	intlOnly := map[string]struct{}{
		"gpt-6-astra": {}, "gpt-6.1-sol": {}, "gpt-6-sol": {}, "gpt-6-luna": {},
		"gpt-5.6-sol": {}, "gpt-5.6-terra": {}, "gpt-5.6-luna": {},
		"gemini-3.8-flash": {}, "gemini-3.5-flash": {}, "grok-4.7": {},
	}
	if _, ok := intlOnly[m]; ok || strings.HasPrefix(m, "gpt-") || strings.HasPrefix(m, "gemini-") {
		return "intl"
	}
	cnOnly := map[string]struct{}{
		"deepseek-v4-pro": {}, "minimax-m3": {}, "minimax-m2.7": {}, "minimax-m2.5": {},
		"glm-5.1": {}, "glm-5.0-turbo": {}, "glm-4.6v": {},
		"kimi-k3-1": {}, "kimi-k2.7": {}, "kimi-k2-thinking": {},
		"hy3-x": {}, "hy4-preview-dev": {}, "hy4-preview-x": {},
	}
	if _, ok := cnOnly[m]; ok || strings.HasPrefix(m, "minimax-") || strings.HasPrefix(m, "deepseek-v4-pro") {
		return "cn"
	}
	return currentRealm
}

// analyticsRowCost 按当前规范_row_cost / 现有实现(details=False)。
func analyticsRowCost(r *Row, pricing *PricingSession) float64 {
	if pricing == nil {
		return 0
	}
	c := pricing.CostForRow(r, false)
	if !c.Known {
		return 0
	}
	return c.CNY
}

func analyticsRowVals(r *Row) analyticsVals {
	return analyticsVals{
		prompt:     r.PromptTokens,
		completion: r.CompTokens,
		reasoning:  r.ReasonTokens,
		cached:     r.CachedTokens,
		total:      r.TotalTokens,
		credit:     r.Credit,
		ttft:       r.TTFTMS,
		speed:      r.TokensPerSec,
		elapsed:    r.ElapsedMS,
	}
}

// analyticsFoldRow 把一行折进一份 maps（对齐 _fold_usage_analytics）。
func analyticsFoldRow(r *Row, maps *analyticsMaps, vals analyticsVals,
	isErr bool, costCNY float64, rowRealm string) {
	maps.Summary.feed(vals, isErr, costCNY)

	acctUID := r.Account
	if acctUID == "" {
		acctUID = "(unattributed)"
	}
	entry := maps.Accts[acctUID]
	if entry == nil {
		entry = &analyticsAcctEntry{
			UID: acctUID, Nickname: acctUID, Realm: r.Realm, Domain: "",
			Stat: analyticsNewStat(), Models: analyticsNewModelMap(),
		}
		maps.Accts[acctUID] = entry
		maps.AcctOrder = append(maps.AcctOrder, acctUID)
	}
	entry.Stat.feed(vals, isErr, costCNY)

	modelID := r.Model
	if modelID == "" {
		modelID = "(unknown)"
	}
	entry.Models.bump(modelID, vals, isErr, costCNY)

	model := maps.Models[modelID]
	if model == nil {
		model = &analyticsModelEntry{Model: modelID, Stat: analyticsNewStat()}
		maps.Models[modelID] = model
		maps.ModelOrder = append(maps.ModelOrder, modelID)
	}
	model.Stat.feed(vals, isErr, costCNY)

	var keyID string
	if r.KeyPresent {
		if r.Key != "" {
			keyID = r.Key
		} else {
			keyID = analyticsKeyBucketAnon
		}
	} else {
		keyID = analyticsKeyBucketBefore
	}
	km := maps.Keys[keyID]
	if km == nil {
		km = &analyticsKeyEntry{
			Key: keyID, Stat: analyticsNewStat(), Models: analyticsNewModelMap(),
			Realms: map[string]int{},
		}
		maps.Keys[keyID] = km
		maps.KeyOrder = append(maps.KeyOrder, keyID)
	}
	kRealm := rowRealm
	if kRealm == "" {
		kRealm = ""
	}
	km.Realms[kRealm] = km.Realms[kRealm] + 1
	if r.At != 0 && r.At > km.LastAt {
		km.LastAt = r.At
	}
	km.Stat.feed(vals, isErr, costCNY)
	km.Models.bump(modelID, vals, isErr, costCNY)
}

// ComputeAnalytics 计算 /usage/analytics 载荷。
//
// rows 按账本顺序传入；窗口上/下界均含（at < since / at > until 的行不进窗口）。
// 返回的 map 可直接 json.Marshal。
func ComputeAnalytics(rows []Row, opts AnalyticsOptions, pricing *Pricing,
	accounts []AnalyticsAccountInfo, keys []AnalyticsKeyInfo) map[string]any {
	realmFilter := opts.Realm
	if realmAllFilter(realmFilter) {
		realmFilter = ""
	}
	var pricingSession *PricingSession
	if pricing != nil {
		pricingSession = pricing.NewSession()
	}

	acctRealms := map[string]string{}
	for _, a := range accounts {
		if _, ok := acctRealms[a.UID]; !ok {
			acctRealms[a.UID] = a.Realm
		}
	}
	currentRealm := analyticsCurrentRealm()

	shared := opts.Since == nil && opts.Until == nil
	all := analyticsNewMaps()
	var win *analyticsMaps
	if shared {
		win = all
	} else {
		win = analyticsNewMaps()
	}

	for i := range rows {
		r := &rows[i]
		if realmFilter != "" && analyticsRowRealm(r, acctRealms, currentRealm) != realmFilter {
			continue
		}
		outcome := r.rowOutcome()
		if outcome == "client_aborted" {
			continue
		}
		isErr := outcome != "completed"
		vals := analyticsRowVals(r)
		costCNY := analyticsRowCost(r, pricingSession)
		vals.credit = analyticsRowCredit(r, vals.credit, pricingSession)
		rowRealm := analyticsRowRealm(r, acctRealms, currentRealm)
		analyticsFoldRow(r, all, vals, isErr, costCNY, rowRealm)
		if !shared {
			if opts.Since != nil && r.At < *opts.Since {
				continue
			}
			if opts.Until != nil && r.At > *opts.Until {
				continue
			}
			analyticsFoldRow(r, win, vals, isErr, costCNY, rowRealm)
		}
	}

	merged := analyticsMergeHalves(all, win, shared)

	// _enrich_accounts_from_pool：账号池里的账号即使没流量也要有一行。
	if len(accounts) > 0 {
		byUID := map[string]*analyticsMergedAcct{}
		for _, a := range merged.accts {
			byUID[a.uid] = a
		}
		for _, a := range accounts {
			if realmFilter != "" && a.Realm != realmFilter {
				continue
			}
			m := byUID[a.UID]
			if m == nil {
				m = &analyticsMergedAcct{
					uid: a.UID, nickname: a.UID, realm: "", domain: "",
					window: analyticsNewStat(), allTime: analyticsNewStat(),
					windowModels: analyticsNewModelMap(), allModels: analyticsNewModelMap(),
				}
				merged.accts = append(merged.accts, m)
				byUID[a.UID] = m
			}
			m.nickname = a.Nickname
			m.realm = a.Realm
			m.domain = a.Domain
			m.fromPool = true
		}
	}

	sort.SliceStable(merged.accts, func(i, j int) bool {
		a, b := merged.accts[i], merged.accts[j]
		if a.window.TotalTokens != b.window.TotalTokens {
			return a.window.TotalTokens > b.window.TotalTokens
		}
		return a.allTime.TotalTokens > b.allTime.TotalTokens
	})
	sort.SliceStable(merged.models, func(i, j int) bool {
		a, b := merged.models[i], merged.models[j]
		if a.window.TotalTokens != b.window.TotalTokens {
			return a.window.TotalTokens > b.window.TotalTokens
		}
		return a.allTime.TotalTokens > b.allTime.TotalTokens
	})

	windowSummary := merged.windowSummary.finalize()
	allSummary := merged.allSummary.finalize()

	acctsOut := make([]map[string]any, 0, len(merged.accts))
	for _, a := range merged.accts {
		a.window.finalize()
		a.allTime.finalize()
		m := map[string]any{
			"uid":           a.uid,
			"nickname":      a.nickname,
			"realm":         a.realm,
			"domain":        a.domain,
			"window":        a.window.toMap(),
			"all_time":      a.allTime.toMap(),
			"window_models": a.windowModels.toAny(true),
			"all_models":    a.allModels.toAny(true),
		}
		if a.fromPool {
			// Python 把账号池的 credits 快照一并带出；Go 侧账号信息不含
			// credits，这里给空对象以保持形状。
			m["credits"] = map[string]any{}
		}
		acctsOut = append(acctsOut, m)
	}

	modelsOut := make([]map[string]any, 0, len(merged.models))
	for _, m := range merged.models {
		m.window.finalize()
		m.allTime.finalize()
		modelsOut = append(modelsOut, map[string]any{
			"model":    m.model,
			"window":   m.window.toMap(),
			"all_time": m.allTime.toMap(),
		})
	}

	keysOut := analyticsBuildKeyRows(merged.keys, merged.keyOrder, realmFilter, keys)

	var sinceAny any
	if opts.Since != nil {
		sinceAny = *opts.Since
	}
	var untilAny any
	if opts.Until != nil {
		untilAny = *opts.Until
	}
	realmOut := realmFilter
	if realmOut == "" {
		realmOut = "all"
	}
	usdCNY := 1.0
	if pricing != nil {
		usdCNY = pricing.USDCNY()
	}
	return map[string]any{
		"window":   map[string]any{"since": sinceAny, "until": untilAny},
		"realm":    realmOut,
		"usd_cny":  usdCNY,
		"summary":  map[string]any{"window": windowSummary.toMap(), "all_time": allSummary.toMap()},
		"accounts": acctsOut,
		"models":   modelsOut,
		"keys":     keysOut,
	}
}

// analyticsRowCredit 与聚合口径一致：上游真实 credit>0 以上游为准，其余聊天行
// 统一走 RowCredit 按渠道公式计算，确保趋势、总览与明细之和严格一致。
func analyticsRowCredit(r *Row, credit float64, pricing *PricingSession) float64 {
	if r == nil {
		return credit
	}
	if credit > 0 && r.CreditSource != "estimated" {
		return credit
	}
	return RowCredit(r, pricing)
}
