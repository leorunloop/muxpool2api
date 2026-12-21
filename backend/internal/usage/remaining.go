package usage

import (
	"encoding/json"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	remainingWindowSeconds    = 86400
	remainingKeepSeconds      = 26 * 3600
	remainingMaxEvents        = 1000
	remainingEstimateKeepDays = 3
	remainingEstimateSchema   = 1
)

// RemainingCap 是凭证档 model_caps 里的一个撞线锚点（撞线 at 与恢复 reset）。
type RemainingCap struct {
	At    float64 `json:"at"`
	Reset float64 `json:"reset"`
}

// RemainingAccount 是 remaining_usage 需要的账号视图（实现Account 的
// uid / nickname / realm / enabled / model_caps）。Python 的 enabled 默认真，
// 这里用 Disabled 反着表示（零值是「启用」）。
type RemainingAccount struct {
	UID       string                  `json:"uid"`
	Nickname  string                  `json:"nickname"`
	Realm     string                  `json:"realm"`
	Disabled  bool                    `json:"disabled,omitempty"`
	ModelCaps map[string]RemainingCap `json:"model_caps,omitempty"`
}

// RemainingEvent 是一条撞线事件（usage 里 status==429 派生，或 limit-events.jsonl
// 的持久事件）。Sample 是撞线时该窗口的用量样本（<=0 不参与预算估计）。
type RemainingEvent struct {
	At      float64 `json:"at"`
	Reset   float64 `json:"reset"`
	Account string  `json:"account"`
	Model   string  `json:"model"`
	Realm   string  `json:"realm"`
	Sample  float64 `json:"sample"`
}

// RemainingBudgetStat 是 estimate-daily.json 里一天一个 (realm, model) 的归档
// 口径（avg/min/max 是「先账号内平均、再跨账号平均」的整数）。
type RemainingBudgetStat struct {
	Avg float64 `json:"avg"`
	Min float64 `json:"min"`
	Max float64 `json:"max"`
	N   float64 `json:"n"`
	// 归档文件里的其它字段（如果未来加）交给 encoding/json 丢弃。
}

// RemainingDay 是 estimate-daily.json 的一天。
type RemainingDay struct {
	Budgets  map[string]RemainingBudgetStat `json:"budgets"`
	Segments map[string]any                 `json:"segments,omitempty"`
}

// RemainingDailyFile 是 estimate-daily.json 的顶层结构。
type RemainingDailyFile struct {
	Schema int                     `json:"schema"`
	Days   map[string]RemainingDay `json:"days"`
}

// RemainingOptions 是 remaining_usage 的输入。
//
// Now 是「现在」的 unix 秒（<=0 取 time.Now）。Location 是判本地日/昨日的
// 时区（nil 取 time.Local，和 Python 的 time.localtime/mktime 一致）。
// Accounts 是要展开的 enabled 账号；Events 是 limit-events.jsonl 里读到的
// 持久事件（在 usage 行派生的事件之后合并，同 Key 先到先得）；Daily 是
// estimate-daily.json 的 days（没有传就相当于文件不存在）。
//
// Python 的 remaining_usage() 还做跨天归档写盘（estimate-daily.json）与 TTL
// 缓存：Go 侧不写文件、不缓存，由调用方喂给 Daily 与选择调用节奏。
type RemainingOptions struct {
	Now      float64
	Location *time.Location
	Accounts []RemainingAccount
	Events   []RemainingEvent
	Daily    map[string]RemainingDay
}

// LoadRemainingEvents 读 limit-events.jsonl（一行一条事件，坏行跳过）。
func LoadRemainingEvents(path string) ([]RemainingEvent, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // 路径来自数据目录配置
	if err != nil {
		return nil, err
	}
	var out []RemainingEvent
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var ev RemainingEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

// LoadRemainingDaily 读 estimate-daily.json；schema 不是 1 时返回空表。
func LoadRemainingDaily(path string) (map[string]RemainingDay, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // 路径来自数据目录配置
	if err != nil {
		return nil, err
	}
	var file RemainingDailyFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, err
	}
	if file.Schema != remainingEstimateSchema {
		return map[string]RemainingDay{}, nil
	}
	if file.Days == nil {
		return map[string]RemainingDay{}, nil
	}
	return file.Days, nil
}

// remainingBuf 为`_pair_buffer` 的 (at, cum) 双列表：at 升序、cum 是
// 从最早一行起算的累计 token；head 是活区首下标，base 是被裁前缀的绝对累计。
type remainingBuf struct {
	at   []float64
	cum  []float64
	head int
	base float64
}

type remainingPair struct {
	uid   string
	model string
}

type remainingEventKey struct {
	account string
	model   string
	reset   float64
}

type remainingState struct {
	usage  map[remainingPair]*remainingBuf
	events []RemainingEvent
	keys   map[remainingEventKey]struct{}
}

type remainingAnchor struct {
	at    float64
	reset float64
}

type remainingBudgetKey struct {
	realm string
	model string
}

type remainingBudget struct {
	avg, min, max, n float64
	days             []any
}

type remainingTotal struct {
	realm, model   string
	hasRemaining   bool
	totalRemaining float64
	hasBudget      bool
	budget         float64
	pairs          int
	available      int
	cooling        int
	unknown        int
	estimated      int
}

func newRemainingState() *remainingState {
	return &remainingState{
		usage: map[remainingPair]*remainingBuf{},
		keys:  map[remainingEventKey]struct{}{},
	}
}

func (st *remainingState) buf(uid, model string) *remainingBuf {
	p := remainingPair{uid: uid, model: model}
	b := st.usage[p]
	if b == nil {
		b = &remainingBuf{}
		st.usage[p] = b
	}
	return b
}

// remainingLowerBound 是 bisect_left(at, x, lo)。
func remainingLowerBound(at []float64, x float64, lo int) int {
	i, j := lo, len(at)
	for i < j {
		h := int(uint(i+j) >> 1)
		if at[h] < x {
			i = h + 1
		} else {
			j = h
		}
	}
	return i
}

// remainingUpperBound 是 bisect_right(at, x, lo)。
func remainingUpperBound(at []float64, x float64, lo int) int {
	i, j := lo, len(at)
	for i < j {
		h := int(uint(i+j) >> 1)
		if at[h] <= x {
			i = h + 1
		} else {
			j = h
		}
	}
	return i
}

// remainingPairAppend 把 (at, tokens) 按 at 有序插入（乱序完成时刻的日志行
// 也必须保持有序，否则窗口求和的二分前提不成立）；同 at 的插在已有之后。
func remainingPairAppend(b *remainingBuf, at, tokens float64) {
	ats := b.at
	if len(ats) == 0 || at >= ats[len(ats)-1] {
		last := 0.0
		if len(b.cum) > 0 {
			last = b.cum[len(b.cum)-1]
		}
		b.at = append(ats, at)
		b.cum = append(b.cum, last+tokens)
		return
	}
	index := remainingUpperBound(ats, at, 0)
	if index < b.head {
		b.base = b.cum[b.head-1]
		b.at = append([]float64(nil), ats[b.head:]...)
		b.cum = append([]float64(nil), b.cum[b.head:]...)
		b.head = 0
		ats = b.at
		index = remainingUpperBound(ats, at, 0)
	}

	ats = append(ats, 0)
	copy(ats[index+1:], ats[index:])
	ats[index] = at
	b.at = ats

	cum := append(b.cum, 0)
	copy(cum[index+1:], cum[index:])
	prev := b.base
	if index > 0 {
		prev = cum[index-1]
	}
	cum[index] = prev + tokens
	for i := index + 1; i < len(cum); i++ {
		cum[i] += tokens
	}
	b.cum = cum
}

// remainingPairTrim 丢掉 at < cutoff 的前缀；死前缀够大时批量压缩（base 是
// 被裁前缀累计和的绝对值，不能 +=）。
func remainingPairTrim(b *remainingBuf, cutoff float64) {
	for b.head < len(b.at) && b.at[b.head] < cutoff {
		b.head++
	}
	if b.head > 512 && b.head*2 > len(b.at) {
		b.base = b.cum[b.head-1]
		b.at = append([]float64(nil), b.at[b.head:]...)
		b.cum = append([]float64(nil), b.cum[b.head:]...)
		b.head = 0
	}
}

// remainingRangeSum 是 lo <= at <= hi 的 token 合计（闭区间）。
func remainingRangeSum(b *remainingBuf, lo, hi float64) float64 {
	if b == nil || b.head >= len(b.at) {
		return 0
	}
	j := remainingLowerBound(b.at, lo, b.head)
	k := remainingUpperBound(b.at, hi, b.head)
	if k <= j {
		return 0
	}
	low := b.base
	if j > 0 {
		low = b.cum[j-1]
	}
	return b.cum[k-1] - low
}

// remainingCapAnchor 合并一个锚点：reset 相同取 at 较晚者。
func remainingCapAnchor(entries map[float64]remainingAnchor, at, reset float64) {
	if reset <= 0 {
		return
	}
	old, ok := entries[reset]
	if !ok || at > old.at {
		entries[reset] = remainingAnchor{at: at, reset: reset}
	}
}

// remainingCapAnchors 从事件里收 (uid, model) 的锚点表。
func remainingCapAnchors(events []RemainingEvent, uid, model string) map[float64]remainingAnchor {
	entries := map[float64]remainingAnchor{}
	for _, ev := range events {
		if ev.Account == uid && ev.Model == model {
			remainingCapAnchor(entries, ev.At, ev.Reset)
		}
	}
	return entries
}

// remainingCapWindowStart：上一个重置时刻若在 24h 内就是本窗口起点，否则
// 重置时刻 − 24h（链式撞线时不把旧窗口的用量算进新窗口）。
func remainingCapWindowStart(entries map[float64]remainingAnchor, reset float64) float64 {
	prev := 0.0
	for other := range entries {
		if other < reset && other > prev {
			prev = other
		}
	}
	return math.Max(prev, reset-remainingWindowSeconds)
}

// remainingWindowSample 是 reset 前一个窗口（从 start 到 at）的用量。
func remainingWindowSample(st *remainingState, uid, model string, reset, at, start float64) float64 {
	b := st.usage[remainingPair{uid: uid, model: model}]
	_ = reset
	return remainingRangeSum(b, start, at)
}

// remainingMergeEvent 按 (account, model, reset) 去重，先到先得；超过 1000
// 条从头部丢弃并同步删去重键。
func remainingMergeEvent(st *remainingState, ev RemainingEvent) {
	if ev.Account == "" || ev.Model == "" || ev.Reset <= 0 {
		return
	}
	key := remainingEventKey{account: ev.Account, model: ev.Model, reset: ev.Reset}
	if _, ok := st.keys[key]; ok {
		return
	}
	st.keys[key] = struct{}{}
	ev.Sample = math.Trunc(ev.Sample)
	st.events = append(st.events, ev)
	if len(st.events) > remainingMaxEvents {
		drop := st.events[:len(st.events)-remainingMaxEvents]
		st.events = st.events[len(st.events)-remainingMaxEvents:]
		for _, old := range drop {
			delete(st.keys, remainingEventKey{account: old.Account, model: old.Model, reset: old.Reset})
		}
	}
}

// remainingFoldRow 折一行 usage.jsonl：429 行派生撞线事件（样本按链式窗口
// 起点截断）；error / client_aborted 行不进用量缓冲；其余把 total_tokens 记进
// (account, model) 的 at 有序缓冲区并裁掉 26h 前的旧行。
func remainingFoldRow(st *remainingState, r *Row) {
	uid, model := r.Account, r.Model
	if uid == "" || model == "" {
		return
	}
	at := r.At
	if at == 0 {
		return
	}
	if r.Status == 429 {
		reset, ok := remainingParseReset(r.Message)
		if !ok {
			return
		}
		anchors := remainingCapAnchors(st.events, uid, model)
		sample := remainingWindowSample(st, uid, model, reset, at, remainingCapWindowStart(anchors, reset))
		remainingMergeEvent(st, RemainingEvent{
			At: at, Reset: reset, Account: uid, Model: model, Realm: r.Realm, Sample: sample,
		})
		return
	}
	// Python 还有 row.get("usage_missing") 的判定；Row 结构体没有该字段，
	// 这里只能跳过 error / client_aborted 两个判定（见交付说明）。
	if r.Error {
		return
	}
	if r.rowOutcome() == "client_aborted" {
		return
	}
	b := st.buf(uid, model)
	remainingPairAppend(b, at, float64(r.TotalTokens))
	remainingPairTrim(b, at-remainingKeepSeconds)
}

var (
	remainingResetKeywordRe = regexp.MustCompile(`(reset at|将在)\s*(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2})`)
	remainingResetBareRe    = regexp.MustCompile(`(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2})\s*UTC[+-]\d{1,2}`)
	remainingResetTZRe      = regexp.MustCompile(`UTC([+-]\d{1,2})(?::?(\d{2}))?`)
)

// remainingUnescapeBody 为_unescape_body 的近似：只在出现 `\u` 时
// 还原 JSON 转义（含代理对），正常 UTF-8 中文原样保留。
func remainingUnescapeBody(detail string) string {
	if !strings.Contains(detail, "\\u") {
		return detail
	}
	var b strings.Builder
	for i := 0; i < len(detail); {
		if detail[i] == '\\' && i+1 < len(detail) {
			switch detail[i+1] {
			case 'u':
				if i+6 <= len(detail) {
					if v, err := strconv.ParseUint(detail[i+2:i+6], 16, 32); err == nil {
						r := rune(v & 0xFFFF)
						if utf16.IsSurrogate(r) && i+12 <= len(detail) && detail[i+6] == '\\' && detail[i+7] == 'u' {
							if v2, err2 := strconv.ParseUint(detail[i+8:i+12], 16, 32); err2 == nil {
								if dec := utf16.DecodeRune(r, rune(v2&0xFFFF)); dec != 0xFFFD {
									b.WriteRune(dec)
									i += 12
									continue
								}
							}
						}
						b.WriteRune(r)
						i += 6
						continue
					}
				}
			case 'n':
				b.WriteByte('\n')
				i += 2
				continue
			case 't':
				b.WriteByte('\t')
				i += 2
				continue
			case 'r':
				b.WriteByte('\r')
				i += 2
				continue
			case '\\':
				b.WriteByte('\\')
				i += 2
				continue
			case '"':
				b.WriteByte('"')
				i += 2
				continue
			}
		}
		b.WriteByte(detail[i])
		i++
	}
	return b.String()
}

// remainingParseReset 对齐 现有实现：从 429 正文里
// 抽「reset at / 将在」后的墙钟（UTC±N 偏移），转成 epoch 秒。
func remainingParseReset(detail string) (float64, bool) {
	if detail == "" {
		return 0, false
	}
	text := remainingUnescapeBody(detail)
	var stamp string
	if m := remainingResetKeywordRe.FindStringSubmatch(text); m != nil {
		stamp = m[2]
	} else if m := remainingResetBareRe.FindStringSubmatch(text); m != nil {
		stamp = m[1]
	} else {
		return 0, false
	}
	stamp = strings.Replace(stamp, "T", " ", 1)
	base, err := time.ParseInLocation("2006-01-02 15:04:05", stamp, time.UTC)
	if err != nil {
		return 0, false
	}
	offset := int64(0)
	if tz := remainingResetTZRe.FindStringSubmatch(text); tz != nil {
		hours, _ := strconv.Atoi(tz[1])
		minutes := 0
		if tz[2] != "" {
			minutes, _ = strconv.Atoi(tz[2])
		}
		offset = int64(hours) * 3600
		if hours >= 0 {
			offset += int64(minutes) * 60
		} else {
			offset -= int64(minutes) * 60
		}
	}
	return float64(base.Unix() - offset), true
}

// remainingLocalDayKey：ts 在 loc 下的本地日历日 "YYYY-MM-DD"。
func remainingLocalDayKey(ts float64, loc *time.Location) string {
	return time.Unix(int64(ts), 0).In(loc).Format("2006-01-02")
}

// remainingActivityFloor：「昨日 00:00」——now 本地所在日的前一天零点。
func remainingActivityFloor(now float64, loc *time.Location) float64 {
	t := time.Unix(int64(now), 0).In(loc)
	midnight := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	return float64(midnight.Unix()) - remainingWindowSeconds
}

// remainingDayKeys 返回 [今天, 昨天, 前天] 的本地日键。
func remainingDayKeys(now float64, loc *time.Location) [remainingEstimateKeepDays]string {
	t := time.Unix(int64(now), 0).In(loc)
	var keys [remainingEstimateKeepDays]string
	for i := 0; i < remainingEstimateKeepDays; i++ {
		keys[i] = t.AddDate(0, 0, -i).Format("2006-01-02")
	}
	return keys
}

// remainingBudgetMeans：{账号: [样本]} → 账号内均值 → 跨账号平均的整数口径。
func remainingBudgetMeans(perAccount map[string][]float64) RemainingBudgetStat {
	means := make([]float64, 0, len(perAccount))
	for _, vals := range perAccount {
		s := perfPySum(vals)
		means = append(means, math.RoundToEven(s/float64(len(vals))))
	}
	s := perfPySum(means)
	minV, maxV := means[0], means[0]
	for _, v := range means {
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
	}
	return RemainingBudgetStat{
		Avg: math.RoundToEven(s / float64(len(means))),
		Min: minV,
		Max: maxV,
		N:   float64(len(means)),
	}
}

// remainingBudgets 是近 3 天加权的窗口预算估计：(realm, model) → {avg,min,max,n,days}。
func remainingBudgets(events []RemainingEvent, realmOf map[string]string, now float64,
	daily map[string]RemainingDay, loc *time.Location) map[remainingBudgetKey]*remainingBudget {

	keys := remainingDayKeys(now, loc)
	weights := [remainingEstimateKeepDays]float64{6, 3, 1}

	samples := map[remainingBudgetKey]map[string][]float64{}
	for _, ev := range events {
		if ev.Sample <= 0 || remainingLocalDayKey(ev.At, loc) != keys[0] {
			continue
		}
		realm := ev.Realm
		if realm == "" {
			realm = realmOf[ev.Account]
		}
		key := remainingBudgetKey{realm: realm, model: ev.Model}
		if samples[key] == nil {
			samples[key] = map[string][]float64{}
		}
		samples[key][ev.Account] = append(samples[key][ev.Account], ev.Sample)
	}

	perDay := map[remainingBudgetKey]map[string]RemainingBudgetStat{}
	for key, perAccount := range samples {
		if perDay[key] == nil {
			perDay[key] = map[string]RemainingBudgetStat{}
		}
		perDay[key][keys[0]] = remainingBudgetMeans(perAccount)
	}
	for _, day := range keys[1:] {
		rec := daily[day]
		for pairKey, entry := range rec.Budgets {
			if entry.N <= 0 {
				continue
			}
			realm, model, found := strings.Cut(pairKey, "\x1f")
			if !found || model == "" {
				continue
			}
			key := remainingBudgetKey{realm: realm, model: model}
			if perDay[key] == nil {
				perDay[key] = map[string]RemainingBudgetStat{}
			}
			perDay[key][day] = entry
		}
	}

	out := map[remainingBudgetKey]*remainingBudget{}
	for key, days := range perDay {
		rows := make([]any, 0, remainingEstimateKeepDays)
		var weight, nSum float64
		avgTerms := make([]float64, 0, remainingEstimateKeepDays)
		minV, maxV := 0.0, 0.0
		have := false
		for i, day := range keys {
			entry, ok := days[day]
			if !ok || entry.N <= 0 {
				continue
			}
			avg := math.RoundToEven(entry.Avg)
			rows = append(rows, map[string]any{
				"day": day,
				"w":   weights[i],
				"avg": avg,
				"n":   entry.N,
			})
			weight += weights[i]
			avgTerms = append(avgTerms, weights[i]*avg)
			nSum += entry.N
			lo := math.RoundToEven(entry.Min)
			hi := math.RoundToEven(entry.Max)
			if !have || lo < minV {
				minV = lo
			}
			if !have || hi > maxV {
				maxV = hi
			}
			have = true
		}
		if !have || weight == 0 {
			continue
		}
		out[key] = &remainingBudget{
			avg:  math.RoundToEven(perfPySum(avgTerms) / weight),
			min:  minV,
			max:  maxV,
			n:    nSum,
			days: rows,
		}
	}
	return out
}

// remainingSampleRows 是某个 (realm, model) 的全部原始样本（按 at, account 排）。
func remainingSampleRows(events []RemainingEvent, realm, model string, loc *time.Location) []any {
	type sampleRow struct {
		account           string
		at, reset, sample float64
		atISO, resetISO   string
	}
	list := make([]sampleRow, 0)
	for _, ev := range events {
		if ev.Realm != realm || ev.Model != model {
			continue
		}
		r := sampleRow{account: ev.Account, at: ev.At, reset: ev.Reset, sample: math.Trunc(ev.Sample)}
		if r.at != 0 {
			r.atISO = time.Unix(int64(r.at), 0).In(loc).Format("2006-01-02 15:04:05")
		}
		if r.reset != 0 {
			r.resetISO = time.Unix(int64(r.reset), 0).In(loc).Format("2006-01-02 15:04:05")
		}
		list = append(list, r)
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].at != list[j].at {
			return list[i].at < list[j].at
		}
		return list[i].account < list[j].account
	})
	out := make([]any, 0, len(list))
	for _, r := range list {
		out = append(out, map[string]any{
			"account":   r.account,
			"at":        r.at,
			"at_iso":    r.atISO,
			"reset":     r.reset,
			"reset_iso": r.resetISO,
			"sample":    r.sample,
		})
	}
	return out
}

// RemainingUsage 为`_remaining_payload`（含 fold）的 Go 版：把 rows
// 折进用量缓冲（429 行派生撞线事件），再合并 opts.Events（limit-events.jsonl
// 的持久事件），按近 3 天加权预算给出每个 (账号, 模型) 的已用/剩余/冷却。
//
// 与 Python remaining_usage() 的已知差别：不读写 estimate-daily.json 的跨天
// 归档（调用方可通过 opts.Daily 提供文件内容；刚过去那天的内存归档不会产出），
// 不做 TTL 缓存，也不带 Python Account 的其它字段。
func RemainingUsage(rows []Row, opts RemainingOptions) map[string]any {
	now := opts.Now
	if now <= 0 {
		now = float64(time.Now().UnixNano()) / 1e9
	}
	loc := opts.Location
	if loc == nil {
		loc = time.Local
	}

	st := newRemainingState()
	for i := range rows {
		remainingFoldRow(st, &rows[i])
	}
	for _, ev := range opts.Events {
		remainingMergeEvent(st, ev)
	}

	accounts := make([]RemainingAccount, 0, len(opts.Accounts))
	realmOf := map[string]string{}
	for _, a := range opts.Accounts {
		if a.Disabled || a.UID == "" {
			continue
		}
		accounts = append(accounts, a)
		realmOf[a.UID] = a.Realm
	}

	return remainingPayloadLocked(st, now, accounts, realmOf, opts.Daily, loc)
}

func remainingIsoAt(ts float64, loc *time.Location) string {
	return time.Unix(int64(ts), 0).In(loc).Format("2006-01-02 15:04:05")
}

func remainingPayloadLocked(st *remainingState, now float64, accounts []RemainingAccount,
	realmOf map[string]string, daily map[string]RemainingDay, loc *time.Location) map[string]any {

	budgets := remainingBudgets(st.events, realmOf, now, daily, loc)

	anchors := map[remainingPair]map[float64]remainingAnchor{}
	for _, ev := range st.events {
		p := remainingPair{uid: ev.Account, model: ev.Model}
		if anchors[p] == nil {
			anchors[p] = map[float64]remainingAnchor{}
		}
		remainingCapAnchor(anchors[p], ev.At, ev.Reset)
	}
	for _, a := range accounts {
		for model, entry := range a.ModelCaps {
			p := remainingPair{uid: a.UID, model: model}
			if anchors[p] == nil {
				anchors[p] = map[float64]remainingAnchor{}
			}
			remainingCapAnchor(anchors[p], entry.At, entry.Reset)
		}
	}

	floor := remainingActivityFloor(now, loc)
	active := map[remainingBudgetKey]bool{}
	for p, b := range st.usage {
		realm, ok := realmOf[p.uid]
		if !ok || len(b.at) == 0 {
			continue
		}
		if b.at[len(b.at)-1] >= floor {
			active[remainingBudgetKey{realm: realm, model: p.model}] = true
		}
	}
	for p, entries := range anchors {
		realm, ok := realmOf[p.uid]
		if !ok {
			continue
		}
		for _, e := range entries {
			if math.Max(e.at, e.reset) >= floor {
				active[remainingBudgetKey{realm: realm, model: p.model}] = true
				break
			}
		}
	}

	rowsOut := make([]map[string]any, 0)
	totals := map[remainingBudgetKey]*remainingTotal{}

	for _, a := range accounts {
		uid := a.UID
		realm := realmOf[uid]

		modelSet := map[string]bool{}
		for k := range budgets {
			if k.realm == realm && active[k] {
				modelSet[k.model] = true
			}
		}
		for p := range st.usage {
			if p.uid == uid && active[remainingBudgetKey{realm: realm, model: p.model}] {
				modelSet[p.model] = true
			}
		}
		models := make([]string, 0, len(modelSet))
		for m := range modelSet {
			models = append(models, m)
		}
		sort.Strings(models)

		for _, model := range models {
			p := remainingPair{uid: uid, model: model}
			entries := anchors[p]
			buf := st.usage[p]

			var last, upcoming *remainingAnchor
			for _, e := range entries {
				if e.reset <= now {
					if last == nil || e.reset > last.reset {
						last = &e
					}
				} else if upcoming == nil || e.reset < upcoming.reset {
					upcoming = &e
				}
			}

			segments := make([]any, 0)
			var resetAt *float64
			var windowStart, used float64
			cooling := false
			estimated := false

			switch {
			case upcoming != nil:
				r := upcoming.reset
				resetAt = &r
				windowStart = remainingCapWindowStart(entries, r)
				aa := upcoming.at
				if aa == 0 {
					aa = r
				}
				end := math.Min(now, aa)
				used = remainingRangeSum(buf, windowStart, end)
				segments = append(segments, map[string]any{
					"start": windowStart, "end": end, "used": used,
					"capped": true, "current": true,
					"start_iso": remainingIsoAt(windowStart, loc),
					"end_iso":   remainingIsoAt(end, loc),
				})
				cooling = true
				estimated = false
			case last != nil:
				r := last.reset
				resetAt = &r
				windowStart = math.Max(r, now-remainingWindowSeconds)
				used = remainingRangeSum(buf, windowStart, now)
				cooling = false
				estimated = r < now-remainingWindowSeconds
				if !estimated {
					if last.at > 0 {
						prevEnd := math.Min(last.at, r)
						prevStart := remainingCapWindowStart(entries, r)
						segments = append(segments, map[string]any{
							"start": prevStart, "end": prevEnd,
							"used":   remainingRangeSum(buf, prevStart, prevEnd),
							"capped": true, "current": false,
							"start_iso": remainingIsoAt(prevStart, loc),
							"end_iso":   remainingIsoAt(prevEnd, loc),
						})
					}
					segments = append(segments, map[string]any{
						"start": r, "end": now, "used": used,
						"capped": false, "current": true,
						"start_iso": remainingIsoAt(r, loc),
						"end_iso":   remainingIsoAt(now, loc),
					})
				}
			default:
				windowStart = now - remainingWindowSeconds
				used = remainingRangeSum(buf, windowStart, now)
				resetAt = nil
				cooling = false
				estimated = true
			}

			bkey := remainingBudgetKey{realm: realm, model: model}
			budget := budgets[bkey]
			hasRemaining := false
			remainingVal := 0.0
			var pct any
			if cooling {
				hasRemaining = true
				remainingVal = 0
				if budget != nil && budget.avg != 0 {
					pct = perfPyRound(used*100.0/budget.avg, 1)
				}
			} else if budget != nil {
				remainingVal = math.Max(0, budget.avg-used)
				hasRemaining = true
				if budget.avg != 0 {
					pct = perfPyRound(used*100.0/budget.avg, 1)
				}
			}

			row := map[string]any{
				"uid":          uid,
				"nickname":     a.Nickname,
				"realm":        realm,
				"model":        model,
				"used":         used,
				"budget":       nil,
				"budget_min":   nil,
				"budget_max":   nil,
				"samples":      0,
				"remaining":    nil,
				"used_pct":     pct,
				"window_start": windowStart,
				"window_iso":   remainingIsoAt(windowStart, loc),
				"reset_at":     nil,
				"reset_iso":    nil,
				"cooling":      cooling,
				"estimated":    estimated,
				"segments":     segments,
			}
			if budget != nil {
				row["budget"] = budget.avg
				row["budget_min"] = budget.min
				row["budget_max"] = budget.max
				row["samples"] = budget.n
			}
			if hasRemaining {
				row["remaining"] = remainingVal
			}
			if resetAt != nil {
				row["reset_at"] = *resetAt
				row["reset_iso"] = remainingIsoAt(*resetAt, loc)
			}
			rowsOut = append(rowsOut, row)

			total := totals[bkey]
			if total == nil {
				total = &remainingTotal{realm: realm, model: model}
				if budget != nil {
					total.hasBudget = true
					total.budget = budget.avg
				}
				totals[bkey] = total
			}
			total.pairs++
			if cooling {
				total.cooling++
			}
			if estimated {
				total.estimated++
			}
			if !hasRemaining {
				total.unknown++
			} else {
				total.totalRemaining += remainingVal
				total.hasRemaining = true
				if !cooling {
					total.available++
				}
			}
		}
	}

	sort.SliceStable(rowsOut, func(i, j int) bool {
		ri, rj := rowsOut[i], rowsOut[j]
		vi, iok := ri["remaining"].(float64)
		vj, jok := rj["remaining"].(float64)
		if iok != jok {
			return !iok
		}
		if iok && vi != vj {
			return vi < vj
		}
		if ri["realm"] != rj["realm"] {
			return fmtStr(ri["realm"]) < fmtStr(rj["realm"])
		}
		if ri["nickname"] != rj["nickname"] {
			return fmtStr(ri["nickname"]) < fmtStr(rj["nickname"])
		}
		return fmtStr(ri["model"]) < fmtStr(rj["model"])
	})

	rowsAny := make([]any, len(rowsOut))
	for i := range rowsOut {
		rowsAny[i] = rowsOut[i]
	}

	budgetKeys := make([]remainingBudgetKey, 0, len(budgets))
	for k := range budgets {
		budgetKeys = append(budgetKeys, k)
	}
	sort.Slice(budgetKeys, func(i, j int) bool {
		if budgetKeys[i].realm != budgetKeys[j].realm {
			return budgetKeys[i].realm < budgetKeys[j].realm
		}
		return budgetKeys[i].model < budgetKeys[j].model
	})
	budgetsOut := make([]any, 0, len(budgetKeys))
	for _, k := range budgetKeys {
		b := budgets[k]
		budgetsOut = append(budgetsOut, map[string]any{
			"avg":          b.avg,
			"min":          b.min,
			"max":          b.max,
			"n":            b.n,
			"days":         b.days,
			"realm":        k.realm,
			"model":        k.model,
			"active":       active[k],
			"samples_list": remainingSampleRows(st.events, k.realm, k.model, loc),
		})
	}

	totalList := make([]*remainingTotal, 0, len(totals))
	for _, t := range totals {
		totalList = append(totalList, t)
	}
	sort.SliceStable(totalList, func(i, j int) bool {
		a, b := totalList[i], totalList[j]
		if a.hasRemaining != b.hasRemaining {
			return !a.hasRemaining
		}
		if a.hasRemaining && a.totalRemaining != b.totalRemaining {
			return a.totalRemaining > b.totalRemaining
		}
		if a.realm != b.realm {
			return a.realm < b.realm
		}
		return a.model < b.model
	})
	modelsOut := make([]any, 0, len(totalList))
	for _, t := range totalList {
		m := map[string]any{
			"realm": t.realm, "model": t.model,
			"total_remaining": nil, "budget": nil,
			"pairs": t.pairs, "available": t.available, "cooling": t.cooling,
			"unknown": t.unknown, "estimated": t.estimated,
		}
		if t.hasRemaining {
			m["total_remaining"] = t.totalRemaining
		}
		if t.hasBudget {
			m["budget"] = t.budget
		}
		modelsOut = append(modelsOut, m)
	}

	return map[string]any{
		"window_seconds":     remainingWindowSeconds,
		"generated_at":       now,
		"generated_iso":      remainingIsoAt(now, loc),
		"activity_floor":     floor,
		"activity_floor_iso": remainingIsoAt(floor, loc),
		"budgets":            budgetsOut,
		"models":             modelsOut,
		"rows":               rowsAny,
	}
}

func fmtStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// CreditSnapshot 是一条账号的已缓存积分快照，实现account.credits 里的
// remain / updated_at 两个字段，以及筛选需要的 enabled / realm。
// Remain / UpdatedAt 保留 any 是因为缓存下来的 JSON 里它们可能是数字、数字字符串或坏值。
type CreditSnapshot struct {
	Enabled   bool
	Realm     string
	Remain    any
	UpdatedAt any
}

// CreditBalanceSummary 对齐 现有实现:4911 的 credit_balance_summary(realm=None)。
// 它只读传入的已缓存快照，绝不发上游请求。accounts 为空时输出与 Python 无数据时
// 完全一致：balance/updated_at 为 nil，accounts_enabled/accounts_with_credit_data 为 0。
//
// realm 为空串等价于 Python 的 realm=None（不按 realm 过滤，并在返回里回填
// CURRENT_REALM，可用 MUXPOOL2API_PROXY_DEFAULT_REALM 覆盖）；realm=="all" 不按 realm 过滤，
// 返回的 realm 仍是 "all"。筛选、remain 合法性（有限且 >= 0）、updated_at 取最大、
// balance 两位小数都按 Python 的实现来（同样的浮点累加顺序与 perfPyRound）。
func CreditBalanceSummary(accounts []CreditSnapshot, realm string) map[string]any {
	current := perfCurrentRealm("")
	filtered := make([]CreditSnapshot, 0, len(accounts))
	for _, account := range accounts {
		if !account.Enabled {
			continue
		}
		if !realmAllFilter(realm) && account.Realm != realm {
			continue
		}
		filtered = append(filtered, account)
	}
	total := 0.0
	known := 0
	updated := make([]float64, 0, len(filtered))
	for _, account := range filtered {
		remain, ok := remainingCreditFloat(account.Remain)
		if !ok || math.IsNaN(remain) || math.IsInf(remain, 0) || remain < 0 {
			continue
		}
		total += remain
		known++
		if stamp, ok := remainingCreditFloat(account.UpdatedAt); ok && !math.IsNaN(stamp) && !math.IsInf(stamp, 0) {
			updated = append(updated, stamp)
		}
	}
	var balance any
	if known > 0 {
		balance = perfPyRound(total, 2)
	}
	var updatedAt any
	if len(updated) > 0 {
		updatedAt = updated[0]
		for _, stamp := range updated[1:] {
			if stamp > updatedAt.(float64) {
				updatedAt = stamp
			}
		}
	}
	outRealm := realm
	if outRealm == "" {
		outRealm = current
	}
	return map[string]any{
		"balance":                   balance,
		"unit":                      "credit",
		"realm":                     outRealm,
		"accounts_enabled":          len(filtered),
		"accounts_with_credit_data": known,
		"updated_at":                updatedAt,
	}
}

// remainingCreditFloat 复刻 Python float(v) 对 JSON 值的主要分支；失败时返回 false。
func remainingCreditFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}
