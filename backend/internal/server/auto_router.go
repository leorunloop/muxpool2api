package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
)

// 全局自动池（auto 虚拟出口）调度核心。
//
// 本文件只实现 Phase 2 的纯调度部分：配置读取 + 硬过滤 + 5 级临期分桶 +
// 同桶会话粘性 + 负载率排序 + 跨通道候选队列。它不读写网络、不落盘、
// 不触碰 DataPlane.Route / /realm 的分流逻辑（那是 Phase 3 的事），口径见
// docs/005-muxpool2api全局自动池与临期优先调度方案.md §4。
const (
	// autoPoolStickyTTLDefault 是会话粘性的默认 TTL（秒），见 §4.3。
	autoPoolStickyTTLDefault = 900
	// autoPoolStickyTTLMin 是 StickyTTLSeconds 的下限保护，避免配置成 0 或负数
	// 导致粘性永远失效（或负数被误当作「永不过期」）。
	autoPoolStickyTTLMin = 30
	// autoPoolStickyTTLMax 是 TTL 的合理上限：一天，避免配置笔误成天文数字。
	autoPoolStickyTTLMax = 86400
	// autoPoolMaxFailoversDefault 是默认的跨通道候选队列长度。
	autoPoolMaxFailoversDefault = 3
	// autoPoolMaxFailoversMin / autoPoolMaxFailoversMax 是 max_failovers 的夹取区间。
	autoPoolMaxFailoversMin = 1
	autoPoolMaxFailoversMax = 8
	// autoPoolStickyCapacity 是粘性表的有界容量（条），见 §8 风险表。
	autoPoolStickyCapacity = 4096
	// autoPoolModelFlash 是四通道统一兼容的默认入口模型，按忽略大小写比较。
	autoPoolModelFlash = "deepseek-v4.1-flash"
	// autoRouteBucketCount 是 5 级临期桶的数量（Bucket 0..4）。
	autoRouteBucketCount = 5
	// autoPoolStickyFallbackBytes 是粘性键缺失 session/conversation 时，截取首条
	// system/user 文本做摘要的字节上限。
	autoPoolStickyFallbackBytes = 256
)

// AutoPoolConfig 是 settings.json 的 `auto_pool` 段（§6.1）。
//
// 所有字段都有合理默认值：不写该段、写空对象、字段缺失或 JSON 类型异常时
// 都回落默认值，零配置可用。
type AutoPoolConfig struct {
	// Enabled 是否启用全局自动池，默认 true。
	Enabled bool `json:"enabled"`
	// StickyTTLSeconds 是同桶会话粘性的 TTL（秒），默认 900。
	StickyTTLSeconds int `json:"sticky_ttl_seconds"`
	// MaxFailovers 是跨通道候选队列长度，默认 3，夹到 [1, 8]。
	MaxFailovers int `json:"max_failovers"`
	// ExcludeRealms 是被排除出自动池的通道列表，归一化小写并去重。
	ExcludeRealms []string `json:"exclude_realms"`
}

// DefaultAutoPoolConfig 返回零配置时的默认自动池配置。
func DefaultAutoPoolConfig() AutoPoolConfig {
	return AutoPoolConfig{
		Enabled:          true,
		StickyTTLSeconds: autoPoolStickyTTLDefault,
		MaxFailovers:     autoPoolMaxFailoversDefault,
		ExcludeRealms:    []string{},
	}
}

// normalizeAutoPoolConfig 把未经过夹取的配置收敛到合法区间（缺省值补齐）。
func normalizeAutoPoolConfig(cfg AutoPoolConfig) AutoPoolConfig {
	if cfg.StickyTTLSeconds < autoPoolStickyTTLMin {
		cfg.StickyTTLSeconds = autoPoolStickyTTLDefault
	}
	if cfg.StickyTTLSeconds > autoPoolStickyTTLMax {
		cfg.StickyTTLSeconds = autoPoolStickyTTLMax
	}
	if cfg.MaxFailovers <= 0 {
		cfg.MaxFailovers = autoPoolMaxFailoversDefault
	}
	if cfg.MaxFailovers < autoPoolMaxFailoversMin {
		cfg.MaxFailovers = autoPoolMaxFailoversMin
	}
	if cfg.MaxFailovers > autoPoolMaxFailoversMax {
		cfg.MaxFailovers = autoPoolMaxFailoversMax
	}
	cfg.ExcludeRealms = normalizeAutoPoolRealms(cfg.ExcludeRealms)
	return cfg
}

// normalizeAutoPoolRealms 归一化通道别名：小写、去空白、去重并保持首次出现顺序。
// 兼容 workbuddy-cn → cn、workbuddy-intl → intl（与 normalizeRealmAlias 同口径）。
func normalizeAutoPoolRealms(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		v := normalizeRealmAlias(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// autoPoolBool 读取布尔键：仅严格 JSON true 生效，其余（缺失/类型错误）取 fallback。
func autoPoolBool(raw json.RawMessage) (bool, bool) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return false, false
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return false, false
	}
	return v, true
}

// autoPoolInt 读取整型键（接受整数字面量），失败返回 ok=false。
//
// 手写的设置面板可能把数字存成 600.0，这里用 float64 接收再判断是否为整数，
// 避免小数/科学计数法把整段配置打回默认。超大值（越界）也会被拒绝。
func autoPoolInt(raw json.RawMessage) (int, bool) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, false
	}
	if f > float64(math.MaxInt32) || f < float64(math.MinInt32) {
		return 0, false
	}
	return int(f), true
}

// AutoPoolConfigFromSettingsData 从已加载的 settings.json 顶层键值解析 auto_pool 段。
//
// 任何异常（键缺失、不是对象、字段类型不符、数组元素不是字符串）都只影响
// 出问题的那个字段，其余字段与其他顶层键保持原样不受影响。
func AutoPoolConfigFromSettingsData(data map[string]json.RawMessage) AutoPoolConfig {
	cfg := DefaultAutoPoolConfig()
	raw, ok := data["auto_pool"]
	if !ok {
		return cfg
	}
	section := core.RawObject(raw)
	if section == nil {
		return cfg
	}
	if v, ok := autoPoolBool(section["enabled"]); ok {
		cfg.Enabled = v
	}
	if v, ok := autoPoolInt(section["sticky_ttl_seconds"]); ok && v > 0 {
		cfg.StickyTTLSeconds = v
	}
	if v, ok := autoPoolInt(section["max_failovers"]); ok && v > 0 {
		cfg.MaxFailovers = v
	}
	if arr, ok := section["exclude_realms"]; ok {
		var list []string
		if err := json.Unmarshal(arr, &list); err == nil {
			cfg.ExcludeRealms = list
		}
	}
	return normalizeAutoPoolConfig(cfg)
}

// LoadAutoPoolConfig 从 settings 句柄读取 accounts/settings.json 的 auto_pool 段。
//
// settings 为 nil、文件缺失、内容损坏时都返回默认配置，绝不报错——
// 自动池必须做到零配置可用。
func LoadAutoPoolConfig(settings *core.Settings) AutoPoolConfig {
	if settings == nil {
		return DefaultAutoPoolConfig()
	}
	data, err := settings.Load()
	if err != nil || data == nil {
		return DefaultAutoPoolConfig()
	}
	return AutoPoolConfigFromSettingsData(data)
}

// AutoRouteRequest 是 autoRouter.Select 的输入（§4.1）。
type AutoRouteRequest struct {
	// Model 是客户端请求的模型名；空或 deepseek-v4.1-flash 时四通道全部放行。
	Model string
	// NeedsVision 表示请求含 image_url / 视觉块，仅保留 SupportsVision 的通道。
	NeedsVision bool
	// StickyKey 是会话粘性键（L1，见 extractSessionKey / BuildStickyKey）。
	StickyKey string
	// PrefixKey 是系统提示词与工具定义的公共前缀指纹（L2，见 extractPrefixKey）。
	// 新会话 L1 未命中时，用于在最高优先级桶内复用已预热相同前缀的账号。
	PrefixKey string
	// EnabledRealms 是当前已启用的通道集合；为空表示不做通道集合过滤。
	EnabledRealms map[string]bool
	// AllowedAccounts 是可选的 API Key 账号白名单（按 UID）；非空时严格要求 UID 在列。
	AllowedAccounts map[string]bool
	// AllowedModels 是可选的 API Key 模型白名单；非空时请求模型必须命中才继续。
	AllowedModels map[string]bool
}

// stickyEntry 是粘性表中的一条绑定：会话 → (Realm, UID)。
type stickyEntry struct {
	Realm       string
	UID         string
	ExpiresAt   time.Time
	LastTouched time.Time
}

// autoRouter 是全局自动池的纯调度核心。
//
// 它只在内存里做决策：候选快照由调用方采集传入，粘性表用互斥锁保护，
// 容量有界（autoPoolStickyCapacity），过期条目按 TTL 惰性淘汰。
type autoRouter struct {
	mu     sync.Mutex
	cfg    AutoPoolConfig
	sticky map[string]stickyEntry
	swrr   map[string]float64
	// capacity 是粘性表容量上限；<=0 时取 autoPoolStickyCapacity。
	capacity int
}

// newAutoRouter 用给定配置构造调度器。
func newAutoRouter(cfg AutoPoolConfig) *autoRouter {
	return &autoRouter{
		cfg:      normalizeAutoPoolConfig(cfg),
		sticky:   map[string]stickyEntry{},
		swrr:     map[string]float64{},
		capacity: autoPoolStickyCapacity,
	}
}

// Config 返回当前生效的配置副本（含归一化结果），并拷贝排除列表防止外部修改。
func (r *autoRouter) Config() AutoPoolConfig {
	r.mu.Lock()
	defer r.mu.Unlock()
	cfg := r.cfg
	cfg.ExcludeRealms = append([]string(nil), r.cfg.ExcludeRealms...)
	return cfg
}

// SetConfig 更新配置并归一化；已存在的粘性条目保留（TTL 以新值为准在下一次校验时生效）。
func (r *autoRouter) SetConfig(cfg AutoPoolConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = normalizeAutoPoolConfig(cfg)
}

// autoRouteBucket 返回候选的临期紧迫度桶位 0..4（§4.2）。
//
//   - Bucket 0（紧急）：ExpiringDays != nil && <= 1
//   - Bucket 1（近期）：ExpiringDays != nil && 2..3
//   - Bucket 2（一周）：ExpiringDays != nil && 4..7，或仅 ExpiringHint == true
//   - Bucket 3（月内）：ExpiringDays != nil && 8..30
//   - Bucket 4（长效）：ExpiringDays == nil（或 > 30），含 QuWork
//
// 注意负数 ExpiringDays 也归 Bucket 0（「已过期/立即到期」是最紧迫的语义）；
// 有精确天数时以天数为准，ExpiringHint 只在没有精确天数时生效。
func autoRouteBucket(c core.AutoCandidate) int {
	if c.ExpiringDays != nil {
		d := *c.ExpiringDays
		switch {
		case d <= 1:
			return 0
		case d <= 3:
			return 1
		case d <= 7:
			return 2
		case d <= 30:
			return 3
		default:
			return 4
		}
	}
	if c.ExpiringHint {
		return 2
	}
	return 4
}

// autoRouteMaxConc 返回候选的有效最大并发（保底 1）。
func autoRouteMaxConc(c core.AutoCandidate) int {
	if c.MaxConcurrent < 1 {
		return 1
	}
	return c.MaxConcurrent
}

// autoRouteWeight 返回候选的归一化调度权重（1..100，默认 1）。
func autoRouteWeight(c core.AutoCandidate) int {
	if c.Weight < 1 {
		return 1
	}
	if c.Weight > 100 {
		return 100
	}
	return c.Weight
}

// autoRouteLoad 返回候选的有效负载率 InFlight / (max(1, MaxConcurrent) * Weight)。
// 权重默认 1 时与原有 InFlight / MaxConcurrent 完全等价。
func autoRouteLoad(c core.AutoCandidate) float64 {
	return float64(c.InFlight) / float64(autoRouteMaxConc(c)*autoRouteWeight(c))
}

// autoRouteSameTierGroup 判断同一桶内的两个候选是否处于完全相同的临期天数与有效负载层级。
func autoRouteSameTierGroup(a, b core.AutoCandidate) bool {
	ka, kb := autoRouteKeyOf(a), autoRouteKeyOf(b)
	if ka.hasExact != kb.hasExact {
		return false
	}
	if ka.hasExact && ka.days != kb.days {
		return false
	}
	return ka.load == kb.load
}

// pickWeightedTop 在同桶同临期天数同有效负载的候选组内执行平滑加权轮询（SWRR），
// 返回本轮胜出候选在 group 中的下标。绝不突破临期桶与天数顺序。
func (r *autoRouter) pickWeightedTop(group []core.AutoCandidate, activeKeys map[string]bool) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.swrr == nil {
		r.swrr = map[string]float64{}
	}
	for k := range r.swrr {
		if !activeKeys[k] {
			delete(r.swrr, k)
		}
	}
	total := 0.0
	bestIdx := 0
	bestScore := math.Inf(-1)
	for i, c := range group {
		key := c.Realm + "\x00" + c.UID
		w := float64(autoRouteWeight(c))
		r.swrr[key] += w
		total += w
		if score := r.swrr[key]; score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	winnerKey := group[bestIdx].Realm + "\x00" + group[bestIdx].UID
	r.swrr[winnerKey] -= total
	return bestIdx
}

// autoRoutePassFilter 判断候选是否通过硬过滤（§4.1）第一步里的账号级条件：
// 启用、Token 有效、未冷却、未耗尽、未满载。
func autoRoutePassFilter(c core.AutoCandidate) bool {
	if !c.Enabled || !c.TokenValid || c.Cooling || c.QuotaExhausted {
		return false
	}
	if c.InFlight < 0 {
		return false
	}
	return c.InFlight < autoRouteMaxConc(c)
}

// autoRouteModelMatches 判断请求模型是否在候选的可用模型目录内（忽略大小写）。
//
//   - 请求模型为空或 deepseek-v4.1-flash（统一默认入口）：四通道全部视为兼容，直接放行。
//   - 其他指定模型：在候选 Models 中做忽略大小写的精确匹配。
//   - Models 为空：Phase 1 里表示该通道没有可用的目录缓存（例如未注入 catalog 的
//     WorkBuddy），此时无法证明「不支持」，按不过滤兜底放行，避免把正常账号全部滤掉。
func autoRouteModelMatches(model string, c core.AutoCandidate) bool {
	want := strings.ToLower(strings.TrimSpace(model))
	if want == "" || want == autoPoolModelFlash {
		return true
	}
	if len(c.Models) == 0 {
		return true
	}
	for _, m := range c.Models {
		if strings.ToLower(strings.TrimSpace(m)) == want {
			return true
		}
	}
	return false
}

// autoRouteRealmAllowed 判断通道是否被请求的 EnabledRealms 与 exclude 列表允许。
// exclude 取自 Select 开头 Config() 的快照（副本），调用方无需持锁。
func autoRouteRealmAllowed(realm string, enabled map[string]bool, exclude []string) bool {
	if len(enabled) > 0 && !enabled[realm] {
		return false
	}
	for _, ex := range exclude {
		if ex == realm {
			return false
		}
	}
	return true
}

// autoRouteVisionMatches 判断候选是否支持本次请求的视觉输入：
//   - 通道本身不支持视觉（SupportsVision=false）时直接拒绝；
//   - 请求未指定模型、或使用跨通道默认入口 deepseek-v4.1-flash、或候选未提供模型级
//     VisionModels 清单时，退回通道级 SupportsVision 判定；
//   - 显式指定了具体模型且候选提供了 VisionModels 清单时，要求该模型在 VisionModels 中。
func autoRouteVisionMatches(model string, c core.AutoCandidate) bool {
	if !c.SupportsVision {
		return false
	}
	want := strings.ToLower(strings.TrimSpace(model))
	if want == "" || want == autoPoolModelFlash || len(c.VisionModels) == 0 {
		return true
	}
	for _, m := range c.VisionModels {
		if strings.ToLower(strings.TrimSpace(m)) == want {
			return true
		}
	}
	return false
}

// autoRoutePassCapabilities 是请求级的硬过滤：通道集合、排除列表、API Key 白名单
// （账号 / 模型）、视觉能力、模型目录匹配。
func autoRoutePassCapabilities(req AutoRouteRequest, c core.AutoCandidate, exclude []string) bool {
	if !autoRouteRealmAllowed(c.Realm, req.EnabledRealms, exclude) {
		return false
	}
	if len(req.AllowedAccounts) > 0 && !req.AllowedAccounts[c.UID] {
		return false
	}
	if req.NeedsVision && !autoRouteVisionMatches(req.Model, c) {
		return false
	}
	if len(req.AllowedModels) > 0 && !autoRouteAllowedModel(req.AllowedModels, req.Model) {
		return false
	}
	return autoRouteModelMatches(req.Model, c)
}

// autoRouteAllowedModel 判断请求的模型是否在 API Key 的模型白名单内（忽略大小写）。
// 白名单非空但请求模型为空时：空模型按默认入口处理，需白名单里含默认模型才放行。
// 这保证了「API Key 有模型白名单」时不会因为客户端省略 model 字段就旁路白名单。
func autoRouteAllowedModel(allowed map[string]bool, model string) bool {
	want := strings.ToLower(strings.TrimSpace(model))
	if want == "" {
		want = autoPoolModelFlash
	}
	for m := range allowed {
		if strings.ToLower(strings.TrimSpace(m)) == want {
			return true
		}
	}
	return false
}

// autoRouteSortKey 是桶内常规排序键（§4.3）：精确天数升序（有精确天数优先于仅 Hint）→
// 负载率升序 → LastUsed 升序 → 稳定兜底键 (Realm, UID)。
type autoRouteSortKey struct {
	hasExact bool
	days     int
	load     float64
	lastUsed float64
	realm    string
	uid      string
}

func autoRouteKeyOf(c core.AutoCandidate) autoRouteSortKey {
	k := autoRouteSortKey{
		load:     autoRouteLoad(c),
		lastUsed: c.LastUsed,
		realm:    c.Realm,
		uid:      c.UID,
	}
	if c.ExpiringDays != nil {
		k.hasExact = true
		k.days = *c.ExpiringDays
	}
	return k
}

// autoRouteLess 比较两个桶内排序键。
func autoRouteLess(a, b autoRouteSortKey) bool {
	if a.hasExact != b.hasExact {
		return a.hasExact // 有精确天数者优先于仅 ExpiringHint
	}
	if a.hasExact && a.days != b.days {
		return a.days < b.days
	}
	if a.load != b.load {
		return a.load < b.load
	}
	if a.lastUsed != b.lastUsed {
		return a.lastUsed < b.lastUsed
	}
	if a.realm != b.realm {
		return a.realm < b.realm
	}
	return a.uid < b.uid
}

// sortAutoCandidates 按桶内排序键对候选做稳定排序。
func sortAutoCandidates(list []core.AutoCandidate) {
	sort.SliceStable(list, func(i, j int) bool {
		return autoRouteLess(autoRouteKeyOf(list[i]), autoRouteKeyOf(list[j]))
	})
}

// autoRouteStickyKey 规范化粘性键；空键（无会话上下文）不参与粘性。
func normalizeStickyKey(key string) string {
	return strings.TrimSpace(key)
}

// RecordSticky 记录一次调度结果：会话粘性绑定到 (realm, uid)。
//
// 空 stickyKey 或空 realm/uid 时忽略。写入时先清理过期条目；若清理后仍超过
// 容量上限，则淘汰 LastTouched 最旧的条目（有界 LRU，§4.3 / §8）。
func (r *autoRouter) RecordSticky(now time.Time, stickyKey, realm, uid string) {
	key := normalizeStickyKey(stickyKey)
	if key == "" || realm == "" || uid == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evictExpiredLocked(now)
	ttl := time.Duration(r.cfg.StickyTTLSeconds) * time.Second
	r.sticky[key] = stickyEntry{
		Realm:       realm,
		UID:         uid,
		ExpiresAt:   now.Add(ttl),
		LastTouched: now,
	}
	r.enforceCapacityLocked()
}

// evictExpiredLocked 删除所有过期条目（调用方需持锁）。
func (r *autoRouter) evictExpiredLocked(now time.Time) {
	for k, e := range r.sticky {
		if !now.Before(e.ExpiresAt) {
			delete(r.sticky, k)
		}
	}
}

// enforceCapacityLocked 在超容量时淘汰最久未触碰（LastTouched 最小）的条目。
func (r *autoRouter) enforceCapacityLocked() {
	cap := r.capacity
	if cap <= 0 {
		cap = autoPoolStickyCapacity
	}
	for len(r.sticky) > cap {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, e := range r.sticky {
			if first || e.LastTouched.Before(oldest) {
				oldestKey, oldest, first = k, e.LastTouched, false
			}
		}
		if oldestKey == "" {
			break
		}
		delete(r.sticky, oldestKey)
	}
}

// lookupSticky 查询会话粘性绑定；未命中或已过期返回 false。
func (r *autoRouter) lookupSticky(now time.Time, stickyKey string) (stickyEntry, bool) {
	key := normalizeStickyKey(stickyKey)
	if key == "" {
		return stickyEntry{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.sticky[key]
	if !ok {
		return stickyEntry{}, false
	}
	if !now.Before(e.ExpiresAt) {
		delete(r.sticky, key)
		return stickyEntry{}, false
	}
	return e, true
}

// StickyLen 返回当前粘性表中的条目数（测试与可观测性用）。
func (r *autoRouter) StickyLen() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sticky)
}

// Select 是全局自动池的纯调度入口：按 §4 的四步算法返回最多 MaxFailovers 个候选。
//
// 不修改传入的 candidates 切片；输出按队列顺序排列，第 1 位是本次首选。
// 无可用候选时返回 nil。
func (r *autoRouter) Select(now time.Time, req AutoRouteRequest, candidates []core.AutoCandidate) []core.AutoCandidate {
	cfg := r.Config()

	// 第一步：硬过滤，并按桶位归入一个 []buckets（长度固定 5，用普通 slice 迭代避免定长数组下标告警）。
	buckets := make([][]core.AutoCandidate, autoRouteBucketCount)
	for _, cand := range candidates {
		if !autoRoutePassFilter(cand) {
			continue
		}
		if !autoRoutePassCapabilities(req, cand, cfg.ExcludeRealms) {
			continue
		}
		b := autoRouteBucket(cand)
		buckets[b] = append(buckets[b], cand)
	}
	// 桶内常规排序。
	for _, list := range buckets {
		sortAutoCandidates(list)
	}

	// 第二步：找到最高优先级非空桶 topBucket。
	topBucket := -1
	for b, list := range buckets {
		if len(list) > 0 {
			topBucket = b
			break
		}
	}
	if topBucket < 0 {
		return nil
	}

	// 第三步：L1 活跃会话粘性（含非紧急跨桶保护）+ L2 同桶前缀粘性。
	//   - L1（StickyKey）：优先在 topBucket 中匹配；若 topBucket > 0（非 ≤1 天紧急到期桶），
	//     允许活跃会话在非紧急桶之间保持粘性，避免长对话中途因临期边界跳桶或他号恢复而
	//     被踢到冷账号重建 KV Cache；若 topBucket == 0（紧急临期），仍让紧急桶优先接管。
	//   - L2（PrefixKey）：L1 未命中（新会话）时，在 topBucket 内优先复用已预热相同
	//     system+tools 前缀的账号。
	extractFromBucket := func(bk int, realm, uid string) *core.AutoCandidate {
		if bk < 0 || bk >= len(buckets) {
			return nil
		}
		list := buckets[bk]
		for i := range list {
			if list[i].Realm == realm && list[i].UID == uid {
				c := list[i]
				buckets[bk] = append(append([]core.AutoCandidate{}, list[:i]...), list[i+1:]...)
				return &c
			}
		}
		return nil
	}
	var stickyCand *core.AutoCandidate
	if e, ok := r.lookupSticky(now, req.StickyKey); ok {
		stickyCand = extractFromBucket(topBucket, e.Realm, e.UID)
		if stickyCand == nil && topBucket > 0 {
			for b := topBucket + 1; b < len(buckets); b++ {
				if c := extractFromBucket(b, e.Realm, e.UID); c != nil {
					stickyCand = c
					break
				}
			}
		}
	}
	if stickyCand == nil {
		if e, ok := r.lookupSticky(now, req.PrefixKey); ok {
			stickyCand = extractFromBucket(topBucket, e.Realm, e.UID)
		}
	}

	// 同桶同临期天数同有效负载层级内，若存在手动权重 > 1 的账号，
	// 用平滑加权轮询（SWRR）选出首位候选，保证 ×2 与 ×1 按比例交替分流而不饿死 ×1。
	if stickyCand == nil && len(buckets[topBucket]) >= 2 {
		topList := buckets[topBucket]
		groupLen := 1
		hasWeighted := autoRouteWeight(topList[0]) > 1
		for groupLen < len(topList) && autoRouteSameTierGroup(topList[0], topList[groupLen]) {
			if autoRouteWeight(topList[groupLen]) > 1 {
				hasWeighted = true
			}
			groupLen++
		}
		if groupLen >= 2 && hasWeighted {
			activeKeys := make(map[string]bool, len(candidates))
			for _, c := range candidates {
				activeKeys[c.Realm+"\x00"+c.UID] = true
			}
			win := r.pickWeightedTop(topList[:groupLen], activeKeys)
			if win > 0 {
				winner := topList[win]
				copy(topList[1:win+1], topList[0:win])
				topList[0] = winner
			}
		}
	}

	// 平面队列：所有剩余可用桶按桶位升序、桶内按排序键排列。
	type item struct {
		c  core.AutoCandidate
		bk int
	}
	var queue []item
	for b, list := range buckets {
		for _, c := range list {
			queue = append(queue, item{c: c, bk: b})
		}
	}

	// 第四步：跨通道候选队列构造（最多 MaxFailovers 个）。
	totalAvailable := len(queue)
	if stickyCand != nil {
		totalAvailable++
	}
	limit := cfg.MaxFailovers
	if limit < 1 {
		limit = autoPoolMaxFailoversDefault
	}
	if limit > totalAvailable {
		limit = totalAvailable
	}

	// 选择顺序（每一步都在「未入选」的候选里找）：
	//  0. 若有 L1/L2 粘性命中者，直接置首并记入 usedRealm；
	//  1. 当前最高非空桶里、Realm 尚未入选过的第一个候选（跨通道优先，且不突破桶）；
	//  2. 若同桶已无新通道：按桶位升序找第一个 Realm 未入选过的候选（下一桶的新通道）；
	//  3. 若所有桶都只剩已入选过的 Realm：按桶位升序 + 桶内排序顺延其余账号。
	result := make([]core.AutoCandidate, 0, limit)
	usedRealm := map[string]bool{}
	if stickyCand != nil && len(result) < limit {
		result = append(result, *stickyCand)
		usedRealm[stickyCand.Realm] = true
	}
	used := make([]bool, len(queue))
	bestNewRealm := func(bk int) int {
		for i := range queue {
			if used[i] || queue[i].bk != bk || usedRealm[queue[i].c.Realm] {
				continue
			}
			return i
		}
		return -1
	}
	for len(result) < limit {
		pick := bestNewRealm(topBucket)
		if pick < 0 {
			for b := topBucket; b < len(buckets) && pick < 0; b++ {
				pick = bestNewRealm(b)
			}
		}
		if pick < 0 {
			for i := range queue {
				if !used[i] {
					pick = i
					break
				}
			}
		}
		if pick < 0 {
			break
		}
		used[pick] = true
		result = append(result, queue[pick].c)
		usedRealm[queue[pick].c.Realm] = true
	}
	return result
}

// BuildStickyKey 生成会话粘性键（§4.3 的纯函数）。
//
// 优先级：
//  1. 请求里的 session_id；
//  2. 其次 conversation_id；
//  3. 都缺失时：apiKeyID + 首条 system/user 文本前 256 字节，做 SHA-256 摘要。
//
// 摘要带前缀 "digest:"，与字符串型 session_id/conversation_id 天然不冲突。
// API Key 或文本都为空时返回尚未摘要的兜底键（仅按 apiKeyID）；全空返回 ""。
func BuildStickyKey(sessionID, conversationID, apiKeyID string, firstMessage string) string {
	if v := strings.TrimSpace(sessionID); v != "" {
		return v
	}
	if v := strings.TrimSpace(conversationID); v != "" {
		return v
	}
	text := firstMessage
	if len(text) > autoPoolStickyFallbackBytes {
		text = text[:autoPoolStickyFallbackBytes]
	}
	h := sha256.New()
	h.Write([]byte(apiKeyID))
	h.Write([]byte{0})
	h.Write([]byte(text))
	if apiKeyID == "" && text == "" {
		return ""
	}
	return "digest:" + hex.EncodeToString(h.Sum(nil))
}

// normalizeAutoPoolPatch 把面板提交的 auto_pool 补丁段归一化为合法取值。
//
// 只处理本次提交的字段（深度合并语义：未提交字段保持原值）：
//   - enabled 必须是布尔；
//   - sticky_ttl_seconds 必须是数字，并夹到 [autoPoolStickyTTLMin, autoPoolStickyTTLMax]；
//   - max_failovers 必须是数字，并夹到 [autoPoolMaxFailoversMin, autoPoolMaxFailoversMax]；
//   - exclude_realms 必须是字符串数组，元素按通道别名归一化（小写、去重、保留顺序）。
//
// 未知字段原样透传，保证向前兼容。
func normalizeAutoPoolPatch(section map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(section))
	for key, value := range section {
		out[key] = value
	}
	if raw, ok := out["enabled"]; ok {
		v, isBool := raw.(bool)
		if !isBool {
			return nil, errors.New("auto_pool.enabled must be a boolean")
		}
		out["enabled"] = v
	}
	if raw, ok := out["sticky_ttl_seconds"]; ok {
		v, isNumber := autoPoolPatchInt(raw)
		if !isNumber {
			return nil, errors.New("auto_pool.sticky_ttl_seconds must be a number")
		}
		if v < autoPoolStickyTTLMin {
			v = autoPoolStickyTTLMin
		}
		if v > autoPoolStickyTTLMax {
			v = autoPoolStickyTTLMax
		}
		out["sticky_ttl_seconds"] = v
	}
	if raw, ok := out["max_failovers"]; ok {
		v, isNumber := autoPoolPatchInt(raw)
		if !isNumber {
			return nil, errors.New("auto_pool.max_failovers must be a number")
		}
		if v < autoPoolMaxFailoversMin {
			v = autoPoolMaxFailoversMin
		}
		if v > autoPoolMaxFailoversMax {
			v = autoPoolMaxFailoversMax
		}
		out["max_failovers"] = v
	}
	if raw, ok := out["exclude_realms"]; ok {
		list := make([]string, 0)
		switch items := raw.(type) {
		case []any:
			for _, item := range items {
				s, isString := item.(string)
				if !isString {
					return nil, errors.New("auto_pool.exclude_realms must be an array of strings")
				}
				list = append(list, s)
			}
		case []string:
			list = append(list, items...)
		default:
			return nil, errors.New("auto_pool.exclude_realms must be an array of strings")
		}
		out["exclude_realms"] = normalizeAutoPoolRealms(list)
	}
	return out, nil
}

// autoPoolPatchInt 把 JSON 解码出的数字（float64 或整型）收敛成 int。
func autoPoolPatchInt(raw any) (int, bool) {
	switch v := raw.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return int(math.Round(v)), true
	case int:
		return v, true
	case int64:
		return int(v), true
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}
