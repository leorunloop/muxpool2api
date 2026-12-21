package core

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// PickOptions 描述一次账号选择的条件。
type PickOptions struct {
	// Realm 限定 realm；空表示不限。
	Realm string
	// Model 用于模型级可用性判断（禁用名单、模型冷却）。
	Model string
	// Exclude 是本次不参与调度（已尝试或会话要求排除）的账号 uid 集合。
	Exclude map[string]bool
	// Allowed 是 API Key 白名单限定的账号集合；nil 表示不限制。
	Allowed map[string]bool
	// PrefixKey 是系统提示词与工具定义的公共前缀指纹（L2 亲和键）。
	// 新会话首轮 L1 未命中时，优先路由到已预热相同前缀的账号，直接复用前缀缓存。
	PrefixKey string
	// PreferWarm 开启 L3 热号聚焦（Pack-First）：L1/L2 均未命中时优先复用
	// 当前 (Realm, Model) 最近活跃的热账号，避免把新会话分散到所有冷账号上。
	PreferWarm bool
}

// Pool 是账号池：负责扫描磁盘、原子落盘、会话亲和与调度。
//
// 调度优先级：临期积分优先（同临期梯队内按手动权重平滑加权）→ 剩余用量优先
// → 全池按手动权重平滑加权轮询。任何一层「此刻无人可用」都直接落到下一层，
// 权重只在同梯队内按比例分流，绝不抢占更早到期的账号。
type Pool struct {
	mu       sync.RWMutex
	dir      string
	accounts []*Account
	byUID    map[string]*Account

	affinity *SessionAffinity
	now      func() time.Time

	globalExpiringFirst bool
	// expiryWeightScale 是临期积分权重的放大系数（Python: EXPIRY_WEIGHT_SCALE）。
	expiryWeightScale float64

	// autoModelCatalog 是全局自动池读取 WorkBuddy 模型目录的只读回调（Phase 1）。
	autoModelCatalog func(realm string) []string

	inFlight map[string]int
	lastUsed map[string]float64

	manualState    map[string]float64
	expiryState    map[string]float64
	remainingState map[string]float64

	// remainingWeights 是「剩余用量优先」的权重表，键为 uid + "\x00" + model。
	remainingWeights map[string]int
}

// NewPool 构造账号池；dir 为 accounts 目录。
func NewPool(dir string) *Pool {
	return &Pool{
		dir:               dir,
		byUID:             make(map[string]*Account),
		affinity:          NewSessionAffinity(0, 0, 0),
		now:               time.Now,
		expiryWeightScale: 2.0,
		inFlight:          make(map[string]int),
		lastUsed:          make(map[string]float64),
		manualState:       make(map[string]float64),
		expiryState:       make(map[string]float64),
		remainingState:    make(map[string]float64),
		remainingWeights:  make(map[string]int),
	}
}

// BeginRequest 记录一次 WorkBuddy 账号的在途请求开始与最近使用时间戳。
func (p *Pool) BeginRequest(uid string) {
	if p == nil || uid == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inFlight[uid]++
	p.lastUsed[uid] = float64(p.now().UnixNano()) / 1e9
}

// EndRequest 记录一次 WorkBuddy 账号的在途请求结束。
func (p *Pool) EndRequest(uid string) {
	if p == nil || uid == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if cur := p.inFlight[uid]; cur > 1 {
		p.inFlight[uid] = cur - 1
	} else {
		delete(p.inFlight, uid)
	}
}

// Dir 返回账号目录。
func (p *Pool) Dir() string { return p.dir }

// SetClock 注入时钟，便于测试。
func (p *Pool) SetClock(now func() time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.now = now
}

// SetGlobalExpiringFirst 开启「全局临期分层」调度（对齐 global_expiring_first）。
func (p *Pool) SetGlobalExpiringFirst(enabled bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.globalExpiringFirst = enabled
}

// Affinity 暴露会话亲和表，供上层在失败路径上 Demote。
func (p *Pool) Affinity() *SessionAffinity { return p.affinity }

// Load 重新扫描账号目录。单个坏文件不会让整池加载失败，其错误聚合返回。
func (p *Pool) Load() error {
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("读取账号目录 %s 失败: %w", p.dir, err)
	}
	accounts := make([]*Account, 0, len(entries))
	var problems []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || NonAccountFiles[name] {
			continue
		}
		data, err := os.ReadFile(filepath.Join(p.dir, name)) //nolint:gosec // 文件名来自受控目录扫描
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		acc, err := AccountFromJSON(data)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		acc.path = filepath.Join(p.dir, name)
		acc.HydrateExpiringFromCredits(p.clock())
		accounts = append(accounts, acc)
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].UID < accounts[j].UID })
	p.mu.Lock()
	p.accounts = accounts
	p.byUID = make(map[string]*Account, len(accounts))
	for _, acc := range accounts {
		p.byUID[acc.UID] = acc
	}
	p.mu.Unlock()
	if len(problems) > 0 {
		return fmt.Errorf("部分账号加载失败: %s", strings.Join(problems, "; "))
	}
	return nil
}

// Accounts 返回账号快照（顺序稳定）。
func (p *Pool) Accounts() []*Account {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*Account, len(p.accounts))
	copy(out, p.accounts)
	return out
}

// Len 返回账号总数。
func (p *Pool) Len() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.accounts)
}

// Get 按 uid 取账号。
func (p *Pool) Get(uid string) *Account {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.byUID[uid]
}

// Add 落盘并把账号加入池子。
func (p *Pool) Add(acc *Account) error {
	if acc == nil || acc.UID == "" {
		return errors.New("账号缺少 uid")
	}
	if err := acc.Save(p.dir); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if existing, ok := p.byUID[acc.UID]; ok {
		for i, item := range p.accounts {
			if item == existing {
				p.accounts[i] = acc
				break
			}
		}
	} else {
		p.accounts = append(p.accounts, acc)
		sort.Slice(p.accounts, func(i, j int) bool { return p.accounts[i].UID < p.accounts[j].UID })
	}
	p.byUID[acc.UID] = acc
	return nil
}

// Remove 删除账号文件并从池子移除。
func (p *Pool) Remove(uid string) error {
	p.mu.Lock()
	acc := p.byUID[uid]
	if acc != nil {
		delete(p.byUID, uid)
		for i, item := range p.accounts {
			if item == acc {
				p.accounts = append(p.accounts[:i], p.accounts[i+1:]...)
				break
			}
		}
	}
	p.mu.Unlock()
	if acc == nil {
		return os.ErrNotExist
	}
	if acc.path != "" {
		if err := os.Remove(acc.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Save 落盘单个账号（调用方负责并发修改的语义）。
func (p *Pool) Save(acc *Account) error {
	if acc == nil {
		return errors.New("账号为空")
	}
	return acc.Save(p.dir)
}

// SetRemainingWeights 设置「剩余用量优先」权重表：键为 uid，值为权重；
// model 用于仅对某个模型生效。权重 <=1 不参与该层调度。
func (p *Pool) SetRemainingWeights(model string, weights map[string]int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for uid, weight := range weights {
		key := uid + "\x00" + model
		if weight > 1 {
			p.remainingWeights[key] = weight
		} else {
			delete(p.remainingWeights, key)
		}
	}
}

// warmAffinityKey 返回 L3 热号聚焦使用的内部亲和键（按 Realm + Model 隔离）。
func warmAffinityKey(realm, model string) string {
	return "__warm__:" + strings.TrimSpace(realm) + ":" + strings.ToLower(strings.TrimSpace(model))
}

// PickForSession 为会话的一轮选择账号，按三级缓存亲和顺序查找：
//   - L1 会话亲和（sessionKey）：同会话多轮死锁到同一账号，复用完整历史 KV Cache；
//   - L2 前缀亲和（opt.PrefixKey）：新会话首轮优先落到已预热相同 system+tools 前缀的账号；
//   - L3 热号聚焦（opt.PreferWarm）：无前两级命中时优先复用同 (Realm, Model) 的热账号，
//     避免轮询把流量打散到所有冷账号；
//   - 兜底：落到池子自身的优先级调度 Pick(opt)。
func (p *Pool) PickForSession(sessionKey string, opt PickOptions) *Account {
	now := p.clock()
	p.mu.RLock()
	globalExpiring := p.globalExpiringFirst
	p.mu.RUnlock()
	minDay, hasExpiringTier := 0, false
	if globalExpiring {
		minDay, hasExpiringTier = p.minExpiringDayBucket(opt, now)
	}
	tryAffinity := func(key string, enforceExpiringTier bool) *Account {
		if key == "" {
			return nil
		}
		for _, uid := range p.affinity.Recent(key) {
			if opt.Exclude[uid] {
				continue
			}
			if opt.Allowed != nil && !opt.Allowed[uid] {
				continue
			}
			acc := p.Get(uid)
			if acc == nil {
				continue
			}
			if opt.Realm != "" && acc.Realm != opt.Realm {
				continue
			}
			if !acc.Ready(opt.Model, now) {
				continue
			}
			if enforceExpiringTier && hasExpiringTier {
				days, ok := acc.SoonestExpiringDays()
				if !ok || int(math.Floor(days)) != minDay {
					continue
				}
			}
			return acc
		}
		return nil
	}
	bindAll := func(acc *Account) {
		if acc == nil {
			return
		}
		if sessionKey != "" {
			p.affinity.Bind(sessionKey, acc.UID)
		}
		if opt.PrefixKey != "" {
			p.affinity.Bind(opt.PrefixKey, acc.UID)
		}
		if opt.PreferWarm {
			p.affinity.Bind(warmAffinityKey(opt.Realm, opt.Model), acc.UID)
		}
	}

	// L1 活跃会话保持在原账号，优先保护正在进行中的多轮 KV Cache。
	if acc := tryAffinity(sessionKey, false); acc != nil {
		bindAll(acc)
		return acc
	}
	// L2/L3 用于新会话选号：开启全局临期分层时，旧梯队的热号不抢占更早到期的梯队。
	if acc := tryAffinity(opt.PrefixKey, true); acc != nil {
		bindAll(acc)
		return acc
	}
	if opt.PreferWarm {
		if acc := tryAffinity(warmAffinityKey(opt.Realm, opt.Model), true); acc != nil {
			bindAll(acc)
			return acc
		}
	}
	acc := p.Pick(opt)
	bindAll(acc)
	return acc
}

// minExpiringDayBucket 计算当前候选集里最小整数到期天数；无已知临期账号时返回 false。
func (p *Pool) minExpiringDayBucket(opt PickOptions, now time.Time) (int, bool) {
	snapshot := p.snapshot(opt)
	found := false
	minDay := 0
	for _, acc := range snapshot {
		if !acc.Ready(opt.Model, now) {
			continue
		}
		days, ok := acc.SoonestExpiringDays()
		if !ok || days < 0 {
			continue
		}
		b := int(math.Floor(days))
		if !found || b < minDay {
			minDay = b
			found = true
		}
	}
	return minDay, found
}

// DemoteSession 在上游失败/限流路径上同步降级 L1 会话、L2 前缀与 L3 热号槽位，
// 确保故障账号不会继续被后续轮次或新会话反复命中。
func (p *Pool) DemoteSession(sessionKey, prefixKey, realm, model, uid string) {
	if p == nil || p.affinity == nil || uid == "" {
		return
	}
	if sessionKey != "" {
		p.affinity.Demote(sessionKey, uid)
	}
	if prefixKey != "" {
		p.affinity.Demote(prefixKey, uid)
	}
	if realm != "" || model != "" {
		p.affinity.Demote(warmAffinityKey(realm, model), uid)
	}
}

// Pick 按优先级从池子里选一个账号：临期优先 → 剩余用量优先 → 全池平滑加权轮询。
func (p *Pool) Pick(opt PickOptions) *Account {
	snapshot := p.snapshot(opt)
	if len(snapshot) == 0 {
		return nil
	}
	now := p.clock()
	if acc := p.pickExpiringFirst(snapshot, opt, now); acc != nil {
		return acc
	}
	if acc := p.pickRemainingFirst(snapshot, opt, now); acc != nil {
		return acc
	}
	return p.pickWeighted(snapshot, opt, now)
}

// snapshot 返回满足 realm / allowed 条件的账号副本切片。
func (p *Pool) snapshot(opt PickOptions) []*Account {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*Account, 0, len(p.accounts))
	for _, acc := range p.accounts {
		if opt.Realm != "" && acc.Realm != opt.Realm {
			continue
		}
		if opt.Allowed != nil && !opt.Allowed[acc.UID] {
			continue
		}
		if opt.Exclude[acc.UID] {
			continue
		}
		out = append(out, acc)
	}
	return out
}

// pickWeighted 对全部可用账号做平滑加权轮询（含 Weight=1）：
// 全池均为 ×1 时退化为均匀轮询；存在 ×2 与 ×1 时按 2:1 交替分流，不饿死 ×1。
func (p *Pool) pickWeighted(snapshot []*Account, opt PickOptions, now time.Time) *Account {
	entries := make([]weightedEntry, 0, len(snapshot))
	for _, acc := range snapshot {
		if !acc.Ready(opt.Model, now) {
			continue
		}
		entries = append(entries, weightedEntry{
			account: acc,
			key:     acc.UID,
			weight:  float64(normalizeWeightValue(acc.Weight)),
		})
	}
	if len(entries) == 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return smoothWeighted(entries, p.manualState, snapshotKeys(snapshot))
}

// pickExpiringFirst 让积分即将过期的账号优先消耗。
func (p *Pool) pickExpiringFirst(snapshot []*Account, opt PickOptions, now time.Time) *Account {
	p.mu.RLock()
	global := p.globalExpiringFirst
	scale := p.expiryWeightScale
	p.mu.RUnlock()
	if global {
		return p.pickGlobalExpiringTier(snapshot, opt, now, scale)
	}
	urgent := make([]*Account, 0, len(snapshot))
	for _, acc := range snapshot {
		if !acc.InExpiringWindow() || !acc.Ready(opt.Model, now) {
			continue
		}
		urgent = append(urgent, acc)
	}
	if len(urgent) == 0 {
		return nil
	}
	entries := make([]weightedEntry, 0, len(urgent))
	for _, acc := range urgent {
		w := expiryWeight(acc, scale) * float64(normalizeWeightValue(acc.Weight))
		entries = append(entries, weightedEntry{account: acc, key: acc.UID, weight: w})
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return smoothWeighted(entries, p.expiryState, snapshotKeys(snapshot))
}

// pickGlobalExpiringTier 在全池可调度账号里按整数剩余天数选出最紧迫的临期梯队，
// 梯队内结合手动权重与剩余临期额度做平滑加权分流，做到「剩 5 天一定优先于剩 6 天」。
func (p *Pool) pickGlobalExpiringTier(snapshot []*Account, opt PickOptions, now time.Time, scale float64) *Account {
	type candidate struct {
		account   *Account
		dayBucket int
	}
	candidates := make([]candidate, 0, len(snapshot))
	for _, acc := range snapshot {
		if !acc.Ready(opt.Model, now) {
			continue
		}
		days, ok := acc.SoonestExpiringDays()
		if !ok || days < 0 {
			continue
		}
		candidates = append(candidates, candidate{account: acc, dayBucket: int(math.Floor(days))})
	}
	if len(candidates) == 0 {
		return nil
	}
	minDay := candidates[0].dayBucket
	for _, item := range candidates[1:] {
		if item.dayBucket < minDay {
			minDay = item.dayBucket
		}
	}
	entries := make([]weightedEntry, 0, len(candidates))
	for _, item := range candidates {
		if item.dayBucket != minDay {
			continue
		}
		manualWeight := float64(normalizeWeightValue(item.account.Weight))
		amountWeight := 1.0
		if remain, ok := item.account.SoonestExpiringRemain(); ok && remain > 0 {
			amountWeight = 1.0 + math.Log10(1.0+remain)
		}
		weight := math.Max(1, math.Round(manualWeight*amountWeight*scale))
		entries = append(entries, weightedEntry{account: item.account, key: item.account.UID, weight: weight})
	}
	if len(entries) == 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return smoothWeighted(entries, p.expiryState, snapshotKeys(snapshot))
}

// pickRemainingFirst 让「剩余估算接近耗尽」的 (账号,模型) 优先接单。
func (p *Pool) pickRemainingFirst(snapshot []*Account, opt PickOptions, now time.Time) *Account {
	if opt.Model == "" {
		return nil
	}
	p.mu.RLock()
	table := p.remainingWeights
	if len(table) == 0 {
		p.mu.RUnlock()
		return nil
	}
	entries := make([]weightedEntry, 0, len(snapshot))
	for _, acc := range snapshot {
		weight := table[acc.UID+"\x00"+opt.Model]
		if weight <= 1 || !acc.Ready(opt.Model, now) {
			continue
		}
		entries = append(entries, weightedEntry{account: acc, key: acc.UID + "\x00" + opt.Model, weight: float64(weight)})
	}
	p.mu.RUnlock()
	if len(entries) == 0 {
		return nil
	}
	keep := make(map[string]bool, len(entries))
	for _, entry := range entries {
		keep[entry.key] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return smoothWeighted(entries, p.remainingState, keep)
}

// clock 返回当前时间。
func (p *Pool) clock() time.Time {
	p.mu.RLock()
	now := p.now
	p.mu.RUnlock()
	return now()
}

// ReadyCount 返回指定条件下载可接单的账号数。
func (p *Pool) ReadyCount(opt PickOptions) int {
	now := p.clock()
	count := 0
	for _, acc := range p.snapshot(opt) {
		if acc.Ready(opt.Model, now) {
			count++
		}
	}
	return count
}

// weightedEntry 是平滑加权轮询的输入项。
type weightedEntry struct {
	account *Account
	key     string
	weight  float64
}

// smoothWeighted 实现 nginx 风格的平滑加权轮询：权重高的先被选中、占比更大，
// 但同层之内仍然轮转，谁也不独占。调用方需持锁（state 由调用方保护）。
func smoothWeighted(entries []weightedEntry, state map[string]float64, keep map[string]bool) *Account {
	if len(entries) == 0 {
		return nil
	}
	for key := range state {
		if !keep[key] {
			delete(state, key)
		}
	}
	total := 0.0
	var best *weightedEntry
	var bestScore float64
	for i := range entries {
		entry := &entries[i]
		state[entry.key] += entry.weight
		total += entry.weight
		score := state[entry.key]
		if best == nil || score > bestScore {
			best = entry
			bestScore = score
		}
	}
	state[best.key] -= total
	return best.account
}

// snapshotKeys 返回可保留的调度状态键集合。
func snapshotKeys(snapshot []*Account) map[string]bool {
	keep := make(map[string]bool, len(snapshot))
	for _, acc := range snapshot {
		keep[acc.UID] = true
	}
	return keep
}

// expiryWeight 计算临期积分的调度权重：紧迫度 × 剩余量（对数缩放），下限 1，
// 防止窗口边缘的账号被饿死。
func expiryWeight(acc *Account, scale float64) float64 {
	window := float64(acc.ExpiringWindowDays())
	if window <= 0 {
		return 1
	}
	days, ok := acc.SoonestExpiringDays()
	if !ok {
		return 1
	}
	fraction := math.Max(0.0, math.Min(1.0, 1.0-days/window))
	urgency := 1.0 + fraction
	amountWeight := 1.0
	if remain, ok := acc.SoonestExpiringRemain(); ok && remain > 0 {
		amountWeight = 1.0 + math.Log10(1.0+remain)
	}
	return math.Max(1, math.Round(urgency*amountWeight*scale))
}

// ConsumeCredit 把一次请求实际消耗的积分先从内存里的额度估算中扣掉，
// 按当前规范Account.consume_credit：后台刷新才是真源，但两次刷新之间
// 用上游回传的 credit 让余额估算保持大致正确。只改内存，不落盘。
func (p *Pool) ConsumeCredit(uid string, amount float64) {
	if uid == "" || amount <= 0 {
		return
	}
	p.mu.Lock()
	acc := p.byUID[uid]
	if acc == nil {
		p.mu.Unlock()
		return
	}
	needSave := false
	// Credits 是字典（remain 等）或旧式数字，只有能识别出数值时才扣。
	switch c := acc.Credits.(type) {
	case map[string]any:
		remain, ok := c["remain"].(float64)
		if !ok {
			p.mu.Unlock()
			return
		}
		remain -= amount
		if remain < 0 {
			remain = 0
		}
		c["remain"] = remain
		if used, ok := c["used"].(float64); ok {
			c["used"] = used + amount
		} else {
			c["used"] = amount
		}
		if remain <= 0 && acc.Enabled {
			acc.MarkQuotaExhausted("可用积分已归 0")
			needSave = true
		}
	case float64:
		remain := c - amount
		if remain < 0 {
			remain = 0
		}
		acc.Credits = remain
		if remain <= 0 && acc.Enabled {
			acc.MarkQuotaExhausted("可用积分已归 0")
			needSave = true
		}
	}
	p.mu.Unlock()
	if needSave {
		_ = p.Save(acc)
	}
}
