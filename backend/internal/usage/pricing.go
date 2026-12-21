package usage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PriceDoc 是 pricing.json 的运行时快照。
type PriceDoc struct {
	Meta   map[string]any         `json:"meta"`
	Models map[string]*PriceEntry `json:"models"`
}

// PriceEntry 是一个模型的价目（可带条件 bands）。
type PriceEntry struct {
	Display       string         `json:"display"`
	Source        string         `json:"source"`
	Currency      string         `json:"currency"`
	Unit          float64        `json:"unit"`
	ORID          string         `json:"or_id"`
	Flat          map[string]any `json:"flat"`
	Bands         []PriceBand    `json:"bands"`
	Via           string         `json:"via"`
	InheritedFrom string         `json:"inherited_from"`
	// OverrideFrom 是人工映射表的来源（Python entry_for 的 override_from）。
	OverrideFrom string `json:"override_from,omitempty"`
}

// PriceBand 是条件价：输入长度阈值或 UTC 时段。
type PriceBand struct {
	Flat            map[string]any `json:"flat"`
	MinPromptTokens *float64       `json:"min_prompt_tokens"`
	Days            []float64      `json:"days"`
	Start           *float64       `json:"start"`
	End             *float64       `json:"end"`
	Note            string         `json:"note"`
}

// Cost 是单行成本估算结果（按当前规范cost_for_row 的核心字段）。
type Cost struct {
	CNY        float64
	Known      bool
	Band       *int
	Rates      map[string]any
	Unit       float64
	Currency   string
	USDCNY     float64
	ORID       string
	Via        string
	Inherited  string
	BandNote   string
	Resources  bool
	Disabled   bool
	Source     string
	SourceAt   *float64
	Backfilled bool
}

// Pricing 是成本估算的入口，持有账本目录下的价目/覆盖/校准文件。
type Pricing struct {
	dataDir     string
	accountsDir string

	mu        sync.Mutex
	doc       *PriceDoc
	docKey    string
	overrides map[string]string
	markup    map[string]float64
	enabled   bool
	hasSwitch bool
}

// NewPricing 构造定价器。
func NewPricing(dataDir, accountsDir string) *Pricing {
	return &Pricing{dataDir: dataDir, accountsDir: accountsDir, enabled: true}
}

// DataDir 返回定价数据目录。
func (p *Pricing) DataDir() string { return p.dataDir }

func (p *Pricing) pricingFile() string {
	if v := strings.TrimSpace(os.Getenv("MUXPOOL2API_PRICING_FILE")); v != "" {
		if _, err := os.Stat(v); err == nil { //nolint:gosec // MUXPOOL2API_PRICING_FILE 是运维显式指定的价目文件
			return v
		}
	}
	// 刷新路由写入运行期快照；它的优先级高于随仓库分发的静态基线。
	snapshot := filepath.Join(p.dataDir, "pricing-snapshot.json")
	if _, err := os.Stat(snapshot); err == nil {
		return snapshot
	}
	candidates := []string{
		filepath.Join("pricing", "pricing.json"),
		filepath.Join(p.dataDir, "..", "pricing", "pricing.json"),
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// Stamp 返回定价相关文件的签名（路径 + size + mtime），供 /usage* 响应缓存拼键。
// 覆盖运行期快照 / 静态价目表、覆盖表、校准表与 accounts/settings.json（USDCNY 等）。
func (p *Pricing) Stamp() string {
	files := []string{
		p.pricingFile(),
		filepath.Join(p.dataDir, "pricing-overrides.json"),
		filepath.Join(p.dataDir, "pricing-markup.json"),
	}
	if p.accountsDir != "" {
		files = append(files, filepath.Join(p.accountsDir, "settings.json"))
	}
	var b strings.Builder
	for _, f := range files {
		b.WriteString(f)
		b.WriteByte('=')
		if f == "" {
			b.WriteString("missing")
		} else if info, err := os.Stat(f); err == nil { //nolint:gosec // 路径由配置决定
			b.WriteString(strconv.FormatInt(info.Size(), 10))
			b.WriteByte(':')
			b.WriteString(strconv.FormatInt(info.ModTime().UnixNano(), 10))
		} else {
			b.WriteString("missing")
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// Load 读取（按 mtime+size 缓存的）价目表。
func (p *Pricing) Load() *PriceDoc {
	path := p.pricingFile()
	if path == "" {
		return &PriceDoc{Models: map[string]*PriceEntry{}}
	}
	info, err := os.Stat(path)
	if err != nil {
		return &PriceDoc{Models: map[string]*PriceEntry{}}
	}
	key := path + "|" + strconv.FormatInt(info.ModTime().UnixNano(), 10) + "|" + strconv.FormatInt(info.Size(), 10)
	p.mu.Lock()
	if p.doc != nil && p.docKey == key {
		d := p.doc
		p.mu.Unlock()
		return d
	}
	p.mu.Unlock()

	raw, err := os.ReadFile(path) //nolint:gosec // 价目表路径来自运维配置
	if err != nil {
		return &PriceDoc{Models: map[string]*PriceEntry{}}
	}
	var rawDoc struct {
		Meta   map[string]any             `json:"meta"`
		Models map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(raw, &rawDoc); err != nil {
		return &PriceDoc{Models: map[string]*PriceEntry{}}
	}
	doc := &PriceDoc{Meta: rawDoc.Meta, Models: make(map[string]*PriceEntry, len(rawDoc.Models))}
	for name, body := range rawDoc.Models {
		var e PriceEntry
		if err := json.Unmarshal(body, &e); err != nil {
			continue
		}
		doc.Models[name] = &e
	}
	p.mu.Lock()
	p.doc = doc
	p.docKey = key
	p.mu.Unlock()
	return doc
}

// Enabled 读 settings.pricing_enabled（默认 true）。
func (p *Pricing) Enabled() bool {
	if p.accountsDir == "" {
		return true
	}
	raw, err := os.ReadFile(filepath.Join(p.accountsDir, "settings.json")) //nolint:gosec // 设置文件路径由配置决定
	if err != nil {
		return true
	}
	var settings map[string]json.RawMessage
	if json.Unmarshal(raw, &settings) != nil {
		return true
	}
	v, ok := settings["pricing_enabled"]
	if !ok {
		return true
	}
	var on bool
	if json.Unmarshal(v, &on) != nil {
		return true
	}
	return on
}

// USDCNY 是快照的 CNY-per-USD 汇率。
func (p *Pricing) USDCNY() float64 {
	doc := p.Load()
	if doc.Meta != nil {
		if v, ok := doc.Meta["usd_cny"]; ok {
			if f := asFloat(v); f > 0 {
				return f
			}
		}
	}
	return 1.0
}

// Overrides 读 usage/pricing-overrides.json（模型 → OpenRouter id）。
func (p *Pricing) Overrides() map[string]string {
	out := map[string]string{}
	raw, err := os.ReadFile(filepath.Join(p.dataDir, "pricing-overrides.json")) //nolint:gosec // 数据目录由配置决定
	if err != nil {
		return out
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil {
		return out
	}
	for k, v := range m {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

// Markup 读 pricing-markup.json（模型 → 校准系数）。
func (p *Pricing) Markup(model string) float64 {
	raw, err := os.ReadFile(filepath.Join(p.dataDir, "pricing-markup.json")) //nolint:gosec // 数据目录由配置决定
	if err != nil {
		return 1.0
	}
	var m map[string]float64
	if json.Unmarshal(raw, &m) != nil {
		return 1.0
	}
	if f, ok := m[model]; ok && f > 0 {
		return f
	}
	return 1.0
}

// rate 从 flat 表里取一个费率，缺失时回退到 fallback。
func rate(flat map[string]any, key, fallback string) float64 {
	if flat == nil {
		return 0
	}
	if v, ok := flat[key]; ok && v != nil {
		return asFloat(v)
	}
	if fallback != "" {
		if v, ok := flat[fallback]; ok && v != nil {
			return asFloat(v)
		}
	}
	return 0
}

var weekdays = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

// bandApplies 判断一个条件档位是否命中（见 Python _band_applies）。
func bandApplies(b *PriceBand, promptTokens float64, day string, hhmm float64) bool {
	if b.MinPromptTokens != nil {
		return promptTokens >= *b.MinPromptTokens
	}
	if len(b.Days) > 0 {
		found := false
		for _, d := range b.Days {
			if int(d) == weekdayIndex(day) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	start := 0.0
	if b.Start != nil {
		start = *b.Start
	}
	end := 2400.0
	if b.End != nil && *b.End != 0 {
		end = *b.End
	}
	if end <= start {
		return hhmm >= start || hhmm < end
	}
	return start <= hhmm && hhmm < end
}

func weekdayIndex(day string) int {
	for i, d := range weekdays {
		if d == day {
			return i
		}
	}
	return 0
}

// bandFor 找到命中的条件档位（最后一个命中的赢），否则 flat。
func bandFor(e *PriceEntry, at float64, promptTokens float64) (map[string]any, *int) {
	if len(e.Bands) > 0 {
		t := time.Unix(int64(at), 0).UTC()
		day := weekdays[(int(t.Weekday())+6)%7]
		hhmm := float64(t.Hour()*100 + t.Minute())
		hit := -1
		var hitFlat map[string]any
		for i := range e.Bands {
			b := &e.Bands[i]
			if !bandApplies(b, promptTokens, day, hhmm) {
				continue
			}
			if b.Flat != nil {
				hit = i
				hitFlat = b.Flat
			}
		}
		if hit >= 0 {
			return hitFlat, &hit
		}
	}
	return e.Flat, nil
}

// PricingSession 是一次批量计算用的定价快照。
//
// 逐行调用 Pricing.CostForRow 会为每行重读 settings/价目/覆盖/校准文件，
// 10 万行下光系统调用就要 400ms。批量入口（BuildSnapshot / ComputeAnalytics）
// 每请求只建一次 Session，把这些文件读进内存后按行复用。
type PricingSession struct {
	doc       *PriceDoc
	enabled   bool
	usdCNY    float64
	markup    map[string]float64
	overrides map[string]string
}

// NewSession 读入一份定价状态快照。
func (p *Pricing) NewSession() *PricingSession {
	s := &PricingSession{
		doc:       p.Load(),
		enabled:   p.Enabled(),
		overrides: p.Overrides(),
		markup:    p.loadMarkup(),
		usdCNY:    1.0,
	}
	if s.doc != nil && s.doc.Meta != nil {
		if v, ok := s.doc.Meta["usd_cny"]; ok {
			if f := asFloat(v); f > 0 {
				s.usdCNY = f
			}
		}
	}
	return s
}

// loadMarkup 一次性读 pricing-markup.json（模型 → 校准系数）。
func (p *Pricing) loadMarkup() map[string]float64 {
	out := map[string]float64{}
	raw, err := os.ReadFile(filepath.Join(p.dataDir, "pricing-markup.json")) //nolint:gosec // 数据目录由配置决定
	if err != nil {
		return out
	}
	if json.Unmarshal(raw, &out) != nil {
		return map[string]float64{}
	}
	return out
}

// CostForRow 估算一行的成本（CNY），复用一个定价快照。
func (s *PricingSession) CostForRow(r *Row, details bool) Cost {
	cost := Cost{Source: "builtin"}
	if r == nil || s == nil {
		return cost
	}
	if !s.enabled {
		cost.Disabled = true
		return cost
	}
	if r.CostPolicy == "codearts:unpriced" {
		cost.Source = r.CostPolicy
		return cost
	}
	doc := s.doc
	if doc == nil {
		return cost
	}
	e := doc.Models[r.Model]
	if e == nil {
		return cost
	}
	unit := e.Unit
	if unit == 0 {
		unit = 1000000
	}
	prompt := float64(r.PromptTokens)
	cached := float64(r.CachedTokens)
	if cached > prompt {
		cached = prompt
	}
	uncached := prompt - cached
	out := float64(r.CompTokens)
	flat, band := bandFor(e, r.At, prompt)
	factor := 1.0
	if strings.EqualFold(e.Currency, "USD") {
		factor = s.usdCNY
	}
	miss := rate(flat, "input_cache_miss", "")
	hit := rate(flat, "input_cache_hit", "input_cache_miss")
	outRate := rate(flat, "output", "")
	cny := (uncached*miss + cached*hit + out*outRate) / unit * factor
	if mk := s.markup[r.Model]; mk > 0 && mk != 1.0 {
		cny *= mk
	}
	cost.CNY = cny
	cost.Known = true
	cost.Band = band
	cost.Rates = flat
	cost.Unit = unit
	cost.Currency = e.Currency
	if cost.Currency == "" {
		cost.Currency = "USD"
	}
	cost.USDCNY = s.usdCNY
	cost.ORID = e.ORID
	cost.Via = e.Via
	cost.Inherited = e.InheritedFrom
	if cost.Via == "" {
		if ov := s.overrides[r.Model]; ov == e.ORID && e.ORID != "" {
			cost.Via = "override"
		} else {
			cost.Via = "direct"
		}
	}
	if band != nil && *band < len(e.Bands) {
		cost.BandNote = e.Bands[*band].Note
	}
	if !details {
		cost.Rates = nil
	}
	return cost
}

// CostForRow 估算一行的成本（CNY）。单行调用走一次性 Session。
func (p *Pricing) CostForRow(r *Row, details bool) Cost {
	return p.NewSession().CostForRow(r, details)
}

// CostForJSON 把 Cost 转成 recent 行里的 cost_* 字段（供 /usage/recent 用）。
func (c Cost) CostForJSON() map[string]any {
	out := map[string]any{
		"cost_cny":            c.CNY,
		"cost_band":           nil,
		"cost_source":         c.Source,
		"cost_source_at":      nil,
		"cost_backfilled":     c.Backfilled,
		"cost_rates":          nil,
		"cost_unit":           nil,
		"cost_currency":       nil,
		"cost_usd_cny":        nil,
		"cost_or_id":          nil,
		"cost_via":            nil,
		"cost_inherited_from": nil,
		"cost_override_from":  nil,
		"cost_band_note":      nil,
		"cost_via_derived":    false,
	}
	if c.Band != nil {
		out["cost_band"] = *c.Band
	}
	if c.Known {
		out["cost_rates"] = c.Rates
		out["cost_unit"] = c.Unit
		out["cost_currency"] = c.Currency
		out["cost_usd_cny"] = c.USDCNY
		out["cost_or_id"] = c.ORID
		out["cost_via"] = c.Via
		if c.Inherited != "" {
			out["cost_inherited_from"] = c.Inherited
		}
		if c.BandNote != "" {
			out["cost_band_note"] = c.BandNote
		}
	}
	return out
}

// CreditsPerCNY 返回各渠道「1 元人民币折合多少积分」的换算系数。
// 口径依据各平台公开计费标准：
//   - quwork：官方价目页明文 1 元 = 100 积分（0.01 元/积分）
//   - trae：Trae CN 积分制 1 积分 = 0.025 元（1 元 = 40 积分）
//   - codearts：华为云码道个人订阅基准约 0.05 元/积分（1 元 = 20 积分）
//   - doubaowork 及其他无上游积分渠道：对齐 WorkBuddy/CodeBuddy 国内版基准
//     0.05 元/积分（1 元 = 20 积分），让各渠道每日用量保持直观可读。
func CreditsPerCNY(realm string) float64 {
	switch strings.ToLower(strings.TrimSpace(realm)) {
	case "quwork":
		return 100.0
	case "trae":
		return 40.0
	case "codearts", "doubaowork":
		return 20.0
	default:
		return 20.0
	}
}

// fallbackTokenCostCNY 在模型未收录进 pricing.json、但存在真实 Token 用量时，
// 按主流国产轻量/主力模型参考价（输入 ¥1/1M、缓存命中 ¥0.2/1M、输出 ¥4/1M；
// 仅有总 Token 时按 ¥1.5/1M）估算等值人民币成本，确保有 Token 的请求都能算出
// 与 Token 严格成比例的积分。
func fallbackTokenCostCNY(r *Row) float64 {
	if r == nil {
		return 0
	}
	prompt := float64(r.PromptTokens)
	cached := float64(r.CachedTokens)
	if cached > prompt {
		cached = prompt
	}
	uncached := prompt - cached
	out := float64(r.CompTokens)
	if prompt > 0 || out > 0 {
		return (uncached*1.0 + cached*0.2 + out*4.0) / 1_000_000.0
	}
	if r.TotalTokens > 0 {
		return float64(r.TotalTokens) * 1.5 / 1_000_000.0
	}
	return 0
}

// EstimateCredit 在「上游没有返回真实 credit」时，按定价表与渠道换算率把本行
// Token 消耗折算成积分。
//
// 规则：
//  1. 上游已回报真实积分（r.Credit > 0 且 credit_source != "estimated"）时一律以
//     上游为准，不估算。
//  2. 忽略 r.CostPolicy：codearts/quwork/doubaowork/trae 的 ":unpriced" 只表示
//     上游不按积分直返，估算时清空 CostPolicy 查价目表算成本，再乘 CreditsPerCNY。
//  3. 若模型暂未收录进 pricing.json 但有 Token 用量，按 fallbackTokenCostCNY
//     折算后乘 CreditsPerCNY，保证单条积分与 Token 严格对应、不漏算。
//  4. 不在这里做小数位四舍五入，避免小额行被抹零；格式化由展示层处理。
func (s *PricingSession) EstimateCredit(r *Row) (credit float64, ok bool) {
	if r == nil || s == nil || !s.enabled {
		return 0, false
	}
	if r.Credit > 0 && r.CreditSource != "estimated" {
		return r.Credit, true
	}
	probe := *r
	probe.CostPolicy = ""
	cost := s.CostForRow(&probe, false)
	cny := 0.0
	if cost.Known && cost.CNY > 0 {
		cny = cost.CNY
	} else {
		cny = fallbackTokenCostCNY(r)
	}
	if cny <= 0 {
		return 0, false
	}
	return cny * CreditsPerCNY(r.Realm), true
}

// EstimateCredit 单行估算入口（一次性快照）。
func (p *Pricing) EstimateCredit(r *Row) (float64, bool) {
	return p.NewSession().EstimateCredit(r)
}
