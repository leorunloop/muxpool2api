package usage

import (
	"encoding/json"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
)

// PerfOptions 是 /usage/perf 的输入选项。
//
// Realm 为空或 "all" 表示不过滤；否则按 row 的 realm 过滤（与 Python 的
// row_matches_realm 一致）。Since/Until 是 at 的闭区间边界，nil 或 0 表示
// 该侧不设限（Python 里 0 同样是 falsy，不设限）。
//
// Sample 是「文件末尾取多少行」的窗口大小，<=0 时取默认值 5000。取样发生在
// realm/window 过滤之前，与 Python perf_stats() 完全一致。
//
// AccountRealms / CurrentRealm 是注入 Python 全局 POOL / CURRENT_REALM 的
// 位置：老行没有 realm 字段时，row_realm 先查账号的 realm，再按模型猜，
// 最后落到 "intl"。CurrentRealm 为空时读 MUXPOOL2API_PROXY_DEFAULT_REALM（默认 "intl"）。
//
// Now 目前不参与计算，仅为与其它聚合选项对齐而保留。
type PerfOptions struct {
	Realm         string
	Since         *float64
	Until         *float64
	Sample        int
	Now           float64
	AccountRealms map[string]string
	CurrentRealm  string
}

// perfSample 是一行里延迟聚合真正用到的字段（带「字段是否出现过」的语义）。
//
// Python 用 `is not None` 区分「有值（哪怕是 0）」与「没有这个字段」；Row 是
// 强类型结构体，分不出这两者。原始 JSON 走 PerfStatsFromLines 时按真实存在性
// 填指针；行结构走 PerfStats 时按下面的推断填（见 perfSampleFromRow）。
type perfSample struct {
	at      float64
	model   string
	realm   string
	account string
	outcome string
	ttft    *float64
	gen     *float64
	wall    *float64
	tps     float64
	hit     *float64
}

// perfBucket 是一个 (model[, realm[, account]]) 桶的累计量。
type perfBucket struct {
	total, ok, err, aborted int
	ttft, gen, wall         []float64
	tps, hit                []float64
}

type perfAccumulator struct {
	total, ok, err, aborted int
	ttft, gen, wall         []float64
	tps, hit                []float64
	byModel                 map[string]*perfBucket
	byModelRealm            map[string]map[string]*perfBucket
	byModelAcct             map[string]map[string]map[string]*perfBucket
}

func newPerfAccumulator() *perfAccumulator {
	return &perfAccumulator{
		byModel:      map[string]*perfBucket{},
		byModelRealm: map[string]map[string]*perfBucket{},
		byModelAcct:  map[string]map[string]map[string]*perfBucket{},
	}
}

func (a *perfAccumulator) bucket(model, realm, account string) (mb, rb, ab *perfBucket) {
	mb = a.byModel[model]
	if mb == nil {
		mb = &perfBucket{}
		a.byModel[model] = mb
	}
	realms := a.byModelRealm[model]
	if realms == nil {
		realms = map[string]*perfBucket{}
		a.byModelRealm[model] = realms
	}
	rb = realms[realm]
	if rb == nil {
		rb = &perfBucket{}
		realms[realm] = rb
	}
	accts := a.byModelAcct[model]
	if accts == nil {
		accts = map[string]map[string]*perfBucket{}
		a.byModelAcct[model] = accts
	}
	byAcct := accts[realm]
	if byAcct == nil {
		byAcct = map[string]*perfBucket{}
		accts[realm] = byAcct
	}
	ab = byAcct[account]
	if ab == nil {
		ab = &perfBucket{}
		byAcct[account] = ab
	}
	return mb, rb, ab
}

// add 折入一行。桶的创建发生在 outcome 分支之前：只见过取消的模型也要出现。
func (a *perfAccumulator) add(s perfSample) {
	a.total++
	mb, rb, ab := a.bucket(s.model, s.realm, s.account)
	buckets := [...]*perfBucket{mb, rb, ab}
	for _, b := range buckets {
		b.total++
	}

	if s.outcome == "client_aborted" {
		a.aborted++
		for _, b := range buckets {
			b.aborted++
		}
		if s.wall != nil {
			a.wall = append(a.wall, *s.wall)
			for _, b := range buckets {
				b.wall = append(b.wall, *s.wall)
			}
		}
		return
	}
	if s.outcome != "completed" {
		a.err++
		for _, b := range buckets {
			b.err++
		}
		if s.wall != nil {
			a.wall = append(a.wall, *s.wall)
			for _, b := range buckets {
				b.wall = append(b.wall, *s.wall)
			}
		}
		return
	}

	a.ok++
	for _, b := range buckets {
		b.ok++
	}
	if s.ttft != nil {
		a.ttft = append(a.ttft, *s.ttft)
		for _, b := range buckets {
			b.ttft = append(b.ttft, *s.ttft)
		}
	}
	if s.gen != nil {
		a.gen = append(a.gen, *s.gen)
		for _, b := range buckets {
			b.gen = append(b.gen, *s.gen)
		}
	}
	if s.wall != nil {
		a.wall = append(a.wall, *s.wall)
		for _, b := range buckets {
			b.wall = append(b.wall, *s.wall)
		}
	}
	if s.tps != 0 { // Python: if r.get("tokens_per_sec") —— 只收真值。
		a.tps = append(a.tps, s.tps)
		for _, b := range buckets {
			b.tps = append(b.tps, s.tps)
		}
	}
	if s.hit != nil {
		a.hit = append(a.hit, *s.hit)
		for _, b := range buckets {
			b.hit = append(b.hit, *s.hit)
		}
	}
}

// perfPyRound 按当前规范 round(x, digits)：二进制浮点上的银行家舍入。
// row.go 的 roundTo 用的是 math.Round（半入），在这里会在 .5 的边界上和
// Python 差一位。
func perfPyRound(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	// Go's FormatFloat does correctly-rounded decimal formatting (ties to even)
	// on the exact binary value. That matches CPython's round(): scaling by
	// math.Pow10 first would round a value like 1394.54999999999995 to the
	// wrong side because v*10 is exact 13945.5 in float64.
	s := strconv.FormatFloat(v, 'f', digits, 64)
	r, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return v
	}
	return r
}

// perfRank 为的 `_pct` 的排名下标：int(round((q/100)*(n-1))) 后夹紧。
func perfRank(count int, q float64) int {
	idx := int(math.RoundToEven((q / 100.0) * float64(count-1)))
	if idx < 0 {
		idx = 0
	}
	if idx > count-1 {
		idx = count - 1
	}
	return idx
}

// perfPySum 复刻 Python 3.12+ 的内置 sum()：对 float 序列使用 Neumaier
// 补偿求和（CPython 在 3.12 把 sum() 的浮点累加换成了这个算法）。普通
// 从左到右的 float 累加会和 Python 的 sum(vals) 差几个 ULP，在 round(avg,1)
// 的 .5 边界上就会差 0.1。
func perfPySum(vals []float64) float64 {
	s, c := 0.0, 0.0
	for _, x := range vals {
		t := s + x
		if math.Abs(s) >= math.Abs(x) {
			c += (s - t) + x
		} else {
			c += (x - t) + s
		}
		s = t
	}
	return s + c
}

// perfBlock 复刻 Python `_perf_block`：avg / p50 / p90 / p99 / max / samples。
// avg 的求和顺序必须是样本的原始顺序（与 Python sum(vals) 一致）；分位数从排序
// 后的副本取，max 读原序列。
func perfBlock(vals []float64) any {
	if len(vals) == 0 {
		return nil
	}
	ordered := append([]float64(nil), vals...)
	sort.Float64s(ordered)
	sum := perfPySum(vals)
	maxV := vals[0]
	for _, v := range vals[1:] {
		if v > maxV {
			maxV = v
		}
	}
	return map[string]any{
		"avg":     perfPyRound(sum/float64(len(vals)), 1),
		"p50":     ordered[perfRank(len(ordered), 50)],
		"p90":     ordered[perfRank(len(ordered), 90)],
		"p99":     ordered[perfRank(len(ordered), 99)],
		"max":     maxV,
		"samples": len(vals),
	}
}

func perfRateOK(ok, err int) any {
	if ok+err == 0 {
		return nil
	}
	return perfPyRound(float64(ok)*100.0/float64(ok+err), 1)
}

// perfBucketJSON 把一个桶变成响应里的条目（by_model / by_model_realm /
// by_model_acct 共用同一形状）。
func perfBucketJSON(b *perfBucket) map[string]any {
	return map[string]any{
		"requests":         b.total,
		"errors":           b.err,
		"client_aborted":   b.aborted,
		"success_rate_pct": perfRateOK(b.ok, b.err),
		"ttft_ms":          perfBlock(b.ttft),
		"generation_ms":    perfBlock(b.gen),
		"wall_ms":          perfBlock(b.wall),
		"tokens_per_sec":   perfBlock(b.tps),
		"cache_hit_pct":    perfBlock(b.hit),
	}
}

func (a *perfAccumulator) payload(sampleFrom *float64, sampleCapped bool) map[string]any {
	byModel := make(map[string]any, len(a.byModel))
	for model, b := range a.byModel {
		byModel[model] = perfBucketJSON(b)
	}
	byModelRealm := make(map[string]any, len(a.byModelRealm))
	for model, realms := range a.byModelRealm {
		out := make(map[string]any, len(realms))
		for realm, b := range realms {
			out[realm] = perfBucketJSON(b)
		}
		byModelRealm[model] = out
	}
	byModelAcct := make(map[string]any, len(a.byModelAcct))
	for model, realms := range a.byModelAcct {
		outRealms := make(map[string]any, len(realms))
		for realm, accts := range realms {
			outAccts := make(map[string]any, len(accts))
			for acct, b := range accts {
				outAccts[acct] = perfBucketJSON(b)
			}
			outRealms[realm] = outAccts
		}
		byModelAcct[model] = outRealms
	}
	var sampleFromVal any
	if sampleFrom != nil {
		sampleFromVal = *sampleFrom
	}
	return map[string]any{
		"sampled":          a.total,
		"sample_from":      sampleFromVal,
		"sample_capped":    sampleCapped,
		"success":          a.ok,
		"errors":           a.err,
		"client_aborted":   a.aborted,
		"success_rate_pct": perfRateOK(a.ok, a.err),
		"ttft_ms":          perfBlock(a.ttft),
		"generation_ms":    perfBlock(a.gen),
		"wall_ms":          perfBlock(a.wall),
		"tokens_per_sec":   perfBlock(a.tps),
		"cache_hit_pct":    perfBlock(a.hit),
		"by_model":         byModel,
		"by_model_realm":   byModelRealm,
		"by_model_acct":    byModelAcct,
	}
}

// perfCurrentRealm 对齐 现有实现：环境变量没设时是 "intl"。
func perfCurrentRealm(override string) string {
	if override != "" {
		return override
	}
	if v, ok := os.LookupEnv("MUXPOOL2API_PROXY_DEFAULT_REALM"); ok {
		return v
	}
	return "intl"
}

// perfDetectModelRealm 对齐 现有实现()（大小写不敏感）。
func perfDetectModelRealm(modelID, currentRealm string) string {
	if modelID == "" {
		return currentRealm
	}
	m := strings.ToLower(modelID)
	switch m {
	case "gpt-6-astra", "gpt-6.1-sol", "gpt-6-sol", "gpt-6-luna",
		"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna",
		"gemini-3.8-flash", "gemini-3.5-flash", "grok-4.7":
		return "intl"
	case "deepseek-v4-pro", "minimax-m3", "minimax-m2.7", "minimax-m2.5",
		"glm-5.1", "glm-5.0-turbo", "glm-4.6v",
		"kimi-k3-1", "kimi-k2.7", "kimi-k2-thinking",
		"hy3-x", "hy4-preview-dev", "hy4-preview-x":
		return "cn"
	}
	if strings.HasPrefix(m, "gpt-") || strings.HasPrefix(m, "gemini-") {
		return "intl"
	}
	if strings.HasPrefix(m, "minimax-") || strings.HasPrefix(m, "deepseek-v4-pro") {
		return "cn"
	}
	return currentRealm
}

// perfRowRealm 为row_realm(row) 对原始 map 的复刻。
func perfRowRealm(m map[string]any, opts PerfOptions) string {
	if v, ok := m["realm"].(string); ok && v != "" {
		return v
	}
	if acct, ok := m["account"].(string); ok && acct != "" {
		if v, ok := opts.AccountRealms[acct]; ok && v != "" {
			return v
		}
	}
	if model, ok := m["model"].(string); ok && model != "" {
		return perfDetectModelRealm(model, perfCurrentRealm(opts.CurrentRealm))
	}
	return "intl"
}

// perfRowRealmStruct 为row_realm(row) 对 Row 的复刻。
func perfRowRealmStruct(r *Row, opts PerfOptions) string {
	if r.Realm != "" {
		return r.Realm
	}
	if r.Account != "" {
		if v, ok := opts.AccountRealms[r.Account]; ok && v != "" {
			return v
		}
	}
	if r.Model != "" {
		return perfDetectModelRealm(r.Model, perfCurrentRealm(opts.CurrentRealm))
	}
	return "intl"
}

func perfMatchRealm(realm, want string) bool {
	return realmAllFilter(want) || realm == want
}

// perfInWindow 复刻 Python 的 `if since and at < since` / `if until and at > until`。
func perfInWindow(at float64, opts PerfOptions) bool {
	if opts.Since != nil && *opts.Since != 0 && at < *opts.Since {
		return false
	}
	if opts.Until != nil && *opts.Until != 0 && at > *opts.Until {
		return false
	}
	return true
}

func perfF64(v float64) *float64 { return &v }

// perfSampleFromMap 把一行原始 JSON 变成聚合样本。presence 完全按 JSON 的
// 真实内容判定：null / 缺字段 → nil；存在的 0 → 指向 0 的指针。
func perfSampleFromMap(m map[string]any, opts PerfOptions) perfSample {
	outcome := perfOutcomeFromMap(m)
	s := perfSample{
		at:      asFloat(m["at"]),
		outcome: outcome,
		model:   "unknown",
		account: "(unattributed)",
		realm:   perfRowRealm(m, opts),
	}
	if v, ok := m["model"].(string); ok && v != "" {
		s.model = v
	}
	if v, ok := m["account"].(string); ok && v != "" {
		s.account = v
	}
	if v, ok := m["ttft_ms"]; ok && v != nil {
		s.ttft = perfF64(asFloat(v))
	}
	if v, ok := m["gen_ms"]; ok && v != nil {
		s.gen = perfF64(asFloat(v))
	}
	if v, ok := m["elapsed_ms"]; ok && v != nil {
		f := asFloat(v)
		// Python: completed 分支用 is not None（有 0 也收），
		// client_aborted / failed 分支用 truthy（0 不收）。
		if outcome == "completed" || f != 0 {
			s.wall = perfF64(f)
		}
	}
	if v, ok := m["tokens_per_sec"]; ok && v != nil {
		s.tps = asFloat(v)
	}
	if v, ok := m["cache_hit_pct"]; ok && v != nil {
		s.hit = perfF64(asFloat(v))
	}
	return s
}

// perfOutcomeFromMap 对齐 row_outcome：outcome 非空优先，否则 error → failed，
// 再否则 completed。
func perfOutcomeFromMap(m map[string]any) string {
	if v, ok := m["outcome"].(string); ok && v != "" {
		return v
	}
	if boolOf(m["error"]) {
		return "failed"
	}
	return "completed"
}

// perfSampleFromRow 把已解析的 Row 变成聚合样本。
//
// Row 没有「字段缺席」的三态，只能推断：record_usage 只在流式完成里同时写
// ttft_ms / gen_ms（非流式整对为 null），因此「二者有任一个 > 0」即视为这对
// 指标存在；prompt_tokens > 0 当且仅当 cache_hit_pct 存在（record_usage 的
// 写入门槛）；tokens_per_sec 本来就只按真值入样。elapsed_ms 为 0 当作缺席
// （老行缺字段），这与 Python 对「显式 0」的 completed 行会有差别，精确
// 对拍请用 PerfStatsFromLines。
func perfSampleFromRow(r *Row, opts PerfOptions) perfSample {
	outcome := r.rowOutcome()
	s := perfSample{
		at:      r.At,
		outcome: outcome,
		model:   r.Model,
		account: r.Account,
		realm:   perfRowRealmStruct(r, opts),
		tps:     r.TokensPerSec,
	}
	if s.model == "" {
		s.model = "unknown"
	}
	if s.account == "" {
		s.account = "(unattributed)"
	}
	if outcome == "completed" {
		if r.TTFTMS > 0 || r.GenMS > 0 {
			s.ttft = perfF64(r.TTFTMS)
			s.gen = perfF64(r.GenMS)
		}
		if r.ElapsedMS > 0 {
			s.wall = perfF64(r.ElapsedMS)
		}
		if r.PromptTokens > 0 || r.CacheHitPct != 0 {
			s.hit = perfF64(r.CacheHitPct)
		}
	} else if r.ElapsedMS > 0 {
		s.wall = perfF64(r.ElapsedMS)
	}
	return s
}

func perfSampleSize(opts PerfOptions) int {
	if opts.Sample <= 0 {
		return 5000
	}
	return opts.Sample
}

// PerfStatsFromLines 为`_perf_stats_uncached` 的逐字移植：从 lines 的
// 末尾 sample 行取样，再按 realm / [since, until] 过滤，按 outcome 分桶，算
// 原始样本的分位数与均值。lines 的语义是 usage.jsonl 按行切开的结果（行里不带
// 换行符，末尾不要多带一个空串）；空行会被跳过，坏 JSON 会被跳过。
func PerfStatsFromLines(lines [][]byte, opts PerfOptions) map[string]any {
	sample := perfSampleSize(opts)
	sampleCapped := len(lines) >= sample
	if len(lines) > sample {
		lines = lines[len(lines)-sample:]
	}

	acc := newPerfAccumulator()
	var sampleFrom *float64
	for _, line := range lines {
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(trimmed), &m); err != nil || m == nil {
			continue
		}
		if sampleFrom == nil {
			if v, ok := m["at"]; ok && v != nil {
				sampleFrom = perfF64(asFloat(v))
			}
		}
		s := perfSampleFromMap(m, opts)
		if !perfMatchRealm(s.realm, opts.Realm) {
			continue
		}
		if !perfInWindow(s.at, opts) {
			continue
		}
		acc.add(s)
	}
	return acc.payload(sampleFrom, sampleCapped)
}

// PerfStats 是面向 []Row 的便捷入口，聚合规则与 PerfStatsFromLines 相同。
//
// rows 应按日志顺序给出「取样前的全集」：与 Python 一样，末尾 sample 行先取
// 出来，再按 Realm / Since / Until 过滤。如果调用方已经在别处按 realm 过滤过
// 传入的是子集，请把 Realm 留空（或 "all"），这样只做样本窗口与窗口边界过滤。
//
// 由于 Row 分不出「字段缺席」与 0，本入口的 ttft/gen/hit/elapsed 存在性按
// perfSampleFromRow 的说明推断；对 65000 行的真实 usage.jsonl 该推断与 Python
// 的输出一致，但边界情况（例如 completed 行显式 elapsed_ms=0）请用
// PerfStatsFromLines 得到严格答案。
func PerfStats(rows []Row, opts PerfOptions) map[string]any {
	sample := perfSampleSize(opts)
	sampleCapped := len(rows) >= sample
	if len(rows) > sample {
		rows = rows[len(rows)-sample:]
	}

	// 先定 sample_from（Python 在过滤前就看取样窗口内第一行的 at；缺 at
	// 的行不会把它定下来，继续看下一行）。必须在截取末尾 sample 行之后。
	var sampleFrom *float64
	for i := range rows {
		if rows[i].At != 0 {
			sampleFrom = perfF64(rows[i].At)
			break
		}
	}

	acc := newPerfAccumulator()
	for i := range rows {
		s := perfSampleFromRow(&rows[i], opts)
		if !perfMatchRealm(s.realm, opts.Realm) {
			continue
		}
		if !perfInWindow(s.at, opts) {
			continue
		}
		acc.add(s)
	}
	return acc.payload(sampleFrom, sampleCapped)
}

// PerfStatsFromLedger 是 /usage/perf 的账本入口：只从文件尾部取最后 sample
// 条原始行，再交给 PerfStatsFromLines 的同一套聚合，语义与全量读取一致。
func PerfStatsFromLedger(l *Ledger, opts PerfOptions) map[string]any {
	sample := perfSampleSize(opts)
	lines := l.TailLines(sample)
	return PerfStatsFromLines(lines, opts)
}
