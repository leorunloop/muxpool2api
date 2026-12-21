package trae

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
)

// Account 是 Trae 账号的持久化凭据 + 运行时状态（与 Python TraeAccount 对齐）。
// QuotaExhaustedReasonPrefix 标识因可用额度归 0 自动停用的 Trae 账号。
// 这类账号不参与推理调度，但仍允许参与签到与额度刷新，额度恢复后自动重新启用。
const QuotaExhaustedReasonPrefix = "quota_exhausted:"

type Account struct {
	UID              string `json:"uid"`
	Nickname         string `json:"nickname"`
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	ExpiresAt        int64  `json:"expires_at"`
	RefreshExpiresAt int64  `json:"refresh_expires_at"`
	DeviceID         string `json:"device_id"`
	MachineID        string `json:"machine_id"`
	Source           string `json:"source"`
	UpdatedAt        int64  `json:"updated_at"`

	Enabled          bool
	DisabledReason   string
	TasksEnabled     bool
	ProxySlot        string
	Note             string
	Weight           int
	DisabledModels   []string
	Plan             string
	QuotaRemain      *float64
	QuotaLimit       *float64
	QuotaUsed        *float64
	QuotaExpireAt    int64
	QuotaEarliest    any
	QuotaPacks       []any
	QuotaCheckedAt   float64
	CheckinCredits   int
	CheckedInToday   bool
	CheckinCheckedAt float64

	InFlight      int
	DispatchCount int64
	LastUsed      float64
	CooldownUntil float64
	LastError     string
	LastErrorAt   float64
}

func normalizeWeight(w int) int {
	if w < 1 {
		return 1
	}
	if w > 100 {
		return 100
	}
	return w
}

func normalizeDisabledModels(items []string) []string {
	if len(items) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		m := strings.ToLower(strings.TrimSpace(raw))
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

func parseDisabledModelsAny(v any) []string {
	switch list := v.(type) {
	case []string:
		return normalizeDisabledModels(list)
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s := strings.TrimSpace(str(item)); s != "" {
				out = append(out, s)
			}
		}
		return normalizeDisabledModels(out)
	default:
		return []string{}
	}
}

func (a *Account) effectiveWeight() int {
	return normalizeWeight(a.Weight)
}

func (a *Account) isModelDisabled(models ...string) bool {
	if len(a.DisabledModels) == 0 {
		return false
	}
	for _, raw := range models {
		m := strings.ToLower(strings.TrimSpace(raw))
		if m == "" {
			continue
		}
		for _, item := range a.DisabledModels {
			if item == m {
				return true
			}
		}
	}
	return false
}

// accountFromAuth 从账号 JSON 构造 Account（状态字段使用默认值）。
func accountFromAuth(auth map[string]any) *Account {
	uid := strings.TrimSpace(str(auth["uid"]))
	if uid == "" {
		return nil
	}
	acct := &Account{
		UID:            uid,
		Nickname:       strings.TrimSpace(str(auth["nickname"])),
		AccessToken:    strings.TrimSpace(str(firstNonNil(auth, "access_token", "token"))),
		RefreshToken:   strings.TrimSpace(str(firstNonNil(auth, "refresh_token", "refreshToken"))),
		DeviceID:       strings.TrimSpace(str(auth["device_id"])),
		MachineID:      strings.TrimSpace(str(auth["machine_id"])),
		Source:         strings.TrimSpace(str(auth["source"])),
		UpdatedAt:      int64(floatOr(auth["updated_at"], 0)),
		Enabled:        true,
		TasksEnabled:   true,
		Weight:         1,
		DisabledModels: []string{},
		QuotaPacks:     []any{},
	}
	if acct.Nickname == "" {
		acct.Nickname = uid
	}
	acct.ExpiresAt = normalizeExpiresAt(firstNonNil(auth, "expires_at", "expired_at"), acct.AccessToken)
	acct.RefreshExpiresAt = normalizeExpiresAt(firstNonNil(auth, "refresh_expires_at", "refresh_expired_at"), "")
	if acct.DeviceID == "" {
		acct.DeviceID = deriveDeviceID(uid)
	}
	if acct.MachineID == "" {
		acct.MachineID = deriveMachineID(uid)
	}
	if acct.Source == "" {
		acct.Source = "manual"
	}
	return acct
}

func (a *Account) asDict() map[string]any {
	return map[string]any{
		"uid":                a.UID,
		"nickname":           a.Nickname,
		"access_token":       a.AccessToken,
		"refresh_token":      a.RefreshToken,
		"expires_at":         a.ExpiresAt,
		"refresh_expires_at": a.RefreshExpiresAt,
		"device_id":          a.DeviceID,
		"machine_id":         a.MachineID,
		"source":             a.Source,
		"updated_at":         a.UpdatedAt,
	}
}

func (a *Account) isExpired(skew float64) bool {
	if a.ExpiresAt == 0 {
		return false
	}
	return float64(time.Now().Unix())+skew >= float64(a.ExpiresAt)
}

func (a *Account) needsRefresh() bool {
	if a.RefreshToken == "" || a.ExpiresAt == 0 {
		return false
	}
	return float64(time.Now().Unix())+24*3600 >= float64(a.ExpiresAt)
}

func isQuotaExhaustedDisabled(a *Account) bool {
	return a != nil && !a.Enabled && strings.HasPrefix(a.DisabledReason, QuotaExhaustedReasonPrefix)
}

func isQuotaExhausted(a *Account) bool {
	return a != nil && a.QuotaRemain != nil && *a.QuotaRemain <= 0
}

func (a *Account) statusLabel(now float64) string {
	if !a.Enabled {
		return "disabled"
	}
	if strings.TrimSpace(a.AccessToken) == "" {
		return "no_token"
	}
	if a.ExpiresAt != 0 && now >= float64(a.ExpiresAt) {
		return "expired"
	}
	if a.CooldownUntil > now {
		return "cooldown"
	}
	if isQuotaExhausted(a) {
		return "exhausted"
	}
	return "ready"
}

func (a *Account) isUsable(now float64, maxConcurrent int) bool {
	if !a.Enabled || strings.TrimSpace(a.AccessToken) == "" || a.CooldownUntil > now || isQuotaExhausted(a) {
		return false
	}
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	return a.InFlight < maxConcurrent
}

func quotaValue(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

// publicView 是对面板展示的账号视图（不泄露 token 明文）。
func (a *Account) publicView(now float64) map[string]any {
	cooldownLeft := int(a.CooldownUntil - now)
	if cooldownLeft < 0 {
		cooldownLeft = 0
	}
	packs := a.QuotaPacks
	if packs == nil {
		packs = []any{}
	}
	return map[string]any{
		"uid":                a.UID,
		"nickname":           a.Nickname,
		"source":             a.Source,
		"enabled":            a.Enabled,
		"disabled_reason":    a.DisabledReason,
		"tasks_enabled":      a.TasksEnabled,
		"proxy_slot":         a.ProxySlot,
		"note":               a.Note,
		"weight":             a.effectiveWeight(),
		"disabled_models":    normalizeDisabledModels(a.DisabledModels),
		"status":             a.statusLabel(now),
		"in_flight":          a.InFlight,
		"cooldown_left":      cooldownLeft,
		"last_error":         a.LastError,
		"has_refresh_token":  a.RefreshToken != "",
		"token_mask":         maskSecret(a.AccessToken),
		"expires_at":         a.ExpiresAt,
		"plan":               a.Plan,
		"quota_remain":       quotaValue(a.QuotaRemain),
		"quota_limit":        quotaValue(a.QuotaLimit),
		"quota_used":         quotaValue(a.QuotaUsed),
		"quota_expire_at":    a.QuotaExpireAt,
		"quota_earliest":     a.QuotaEarliest,
		"quota_packs":        packs,
		"quota_checked_at":   int64(a.QuotaCheckedAt),
		"checkin_credits":    a.CheckinCredits,
		"checked_in_today":   a.CheckedInToday,
		"checkin_checked_at": int64(a.CheckinCheckedAt),
		"updated_at":         a.UpdatedAt,
	}
}

func copyState(from, to *Account) {
	to.Enabled = from.Enabled
	to.DisabledReason = from.DisabledReason
	to.TasksEnabled = from.TasksEnabled
	to.ProxySlot = from.ProxySlot
	to.Note = from.Note
	to.Weight = from.effectiveWeight()
	to.DisabledModels = normalizeDisabledModels(from.DisabledModels)
	to.Plan = from.Plan
	to.QuotaRemain = from.QuotaRemain
	to.QuotaLimit = from.QuotaLimit
	to.QuotaUsed = from.QuotaUsed
	to.QuotaExpireAt = from.QuotaExpireAt
	to.QuotaEarliest = from.QuotaEarliest
	to.QuotaPacks = append([]any(nil), from.QuotaPacks...)
	to.QuotaCheckedAt = from.QuotaCheckedAt
	to.CheckinCredits = from.CheckinCredits
	to.CheckedInToday = from.CheckedInToday
	to.CheckinCheckedAt = from.CheckinCheckedAt
	to.InFlight = from.InFlight
	to.DispatchCount = from.DispatchCount
	to.LastUsed = from.LastUsed
	to.CooldownUntil = from.CooldownUntil
	to.LastError = from.LastError
	to.LastErrorAt = from.LastErrorAt
}

func applyState(acct *Account, st map[string]any) {
	if v, ok := st["enabled"].(bool); ok {
		acct.Enabled = v
	}
	acct.DisabledReason = strings.TrimSpace(str(st["disabled_reason"]))
	if v, ok := st["tasks_enabled"].(bool); ok {
		acct.TasksEnabled = v
	}
	acct.ProxySlot = strings.TrimSpace(str(st["proxy_slot"]))
	acct.Note = strings.TrimSpace(str(st["note"]))
	acct.Weight = normalizeWeight(intOr(st["weight"], 1))
	acct.DisabledModels = parseDisabledModelsAny(st["disabled_models"])
	acct.Plan = strings.TrimSpace(str(st["plan"]))
	if v := st["quota_remain"]; v != nil {
		f := floatOr(v, 0)
		acct.QuotaRemain = &f
	}
	if v := st["quota_limit"]; v != nil {
		f := floatOr(v, 0)
		acct.QuotaLimit = &f
	}
	if v := st["quota_used"]; v != nil {
		f := floatOr(v, 0)
		acct.QuotaUsed = &f
	}
	acct.QuotaExpireAt = int64(floatOr(st["quota_expire_at"], 0))
	if m, ok := st["quota_earliest"].(map[string]any); ok {
		acct.QuotaEarliest = m
	}
	if list, ok := st["quota_packs"].([]any); ok {
		acct.QuotaPacks = list
	}
	acct.QuotaCheckedAt = floatOr(st["quota_checked_at"], 0)
	acct.CheckinCredits = intOr(st["checkin_credits"], 0)
	if v, ok := st["checked_in_today"].(bool); ok {
		acct.CheckedInToday = v
	}
	acct.CheckinCheckedAt = floatOr(st["checkin_checked_at"], 0)
}

func (a *Account) stateMap() map[string]any {
	packs := a.QuotaPacks
	if packs == nil {
		packs = []any{}
	}
	return map[string]any{
		"enabled":            a.Enabled,
		"disabled_reason":    a.DisabledReason,
		"tasks_enabled":      a.TasksEnabled,
		"proxy_slot":         a.ProxySlot,
		"note":               a.Note,
		"weight":             a.effectiveWeight(),
		"disabled_models":    normalizeDisabledModels(a.DisabledModels),
		"plan":               a.Plan,
		"quota_remain":       quotaValue(a.QuotaRemain),
		"quota_limit":        quotaValue(a.QuotaLimit),
		"quota_used":         quotaValue(a.QuotaUsed),
		"quota_expire_at":    a.QuotaExpireAt,
		"quota_earliest":     a.QuotaEarliest,
		"quota_packs":        packs,
		"quota_checked_at":   a.QuotaCheckedAt,
		"checkin_credits":    a.CheckinCredits,
		"checked_in_today":   a.CheckedInToday,
		"checkin_checked_at": a.CheckinCheckedAt,
	}
}

// ---------------------------------------------------------------------------
// Pool：账号文件 + state.json 的原子读写与轮转
// ---------------------------------------------------------------------------

// Pool 管理 <accounts_dir>/trae/ 下的账号文件与 state.json。
type Pool struct {
	dir string

	mu       sync.Mutex
	accounts []*Account
	byUID    map[string]*Account
	affinity *core.SessionAffinity

	// MaxConcurrent 返回当前配置的最大并发（<=0 视为 2）。
	MaxConcurrent func() int

	// maxConcurrent 是配置并发的内存缓存，供 Candidates 在热路径上免读配置文件。
	maxConcurrent int
}

// SetMaxConcurrent 记录配置的并发上限，供只读候选快照使用。
func (p *Pool) SetMaxConcurrent(n int) {
	if n < 1 {
		n = 1
	}
	p.mu.Lock()
	p.maxConcurrent = n
	p.mu.Unlock()
}

// NewPool 创建账号池并加载已有文件。
func NewPool(storeDir string) (*Pool, error) {
	p := &Pool{
		dir:      storeDir,
		byUID:    map[string]*Account{},
		affinity: core.NewSessionAffinity(0, 0, 0),
	}
	if err := p.Load(); err != nil {
		return p, err
	}
	return p, nil
}

func (p *Pool) accountPath(uid string) string {
	return filepath.Join(p.dir, "trae-"+safeUID(uid)+".json")
}

func (p *Pool) statePath() string { return filepath.Join(p.dir, "state.json") }

// Load 重新扫描账号目录与 state.json（保留内存中在途计数之外的状态）。
func (p *Pool) Load() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := map[string]map[string]any{}
	if raw, err := os.ReadFile(p.statePath()); err == nil {
		_ = json.Unmarshal(raw, &state)
	}
	entries, err := os.ReadDir(p.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	loaded := []*Account{}
	byUID := map[string]*Account{}
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasPrefix(name, "trae-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(p.dir, name)) //nolint:gosec // name 来自同目录 ReadDir 枚举且已过滤前缀/后缀
		if err != nil {
			continue
		}
		var auth map[string]any
		if json.Unmarshal(raw, &auth) != nil || auth == nil {
			continue
		}
		acct := accountFromAuth(auth)
		if acct == nil {
			continue
		}
		if st, ok := state[acct.UID]; ok && st != nil {
			applyState(acct, st)
		}
		loaded = append(loaded, acct)
		byUID[acct.UID] = acct
	}
	p.accounts = loaded
	p.byUID = byUID
	return nil
}

func atomicWrite(path string, payload []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp.*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func marshalIndented(v any) []byte {
	buf, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return []byte("{}\n")
	}
	return append(buf, '\n')
}

func (p *Pool) saveAuthLocked(acct *Account) error {
	return atomicWrite(p.accountPath(acct.UID), marshalIndented(acct.asDict()), 0o600)
}

func (p *Pool) saveStateLocked() error {
	data := make(map[string]any, len(p.accounts))
	for _, a := range p.accounts {
		data[a.UID] = a.stateMap()
	}
	return atomicWrite(p.statePath(), marshalIndented(data), 0o600)
}

// Save 把全部账号与状态写盘（原子替换）。
func (p *Pool) Save() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.accounts {
		if err := p.saveAuthLocked(a); err != nil {
			return err
		}
	}
	return p.saveStateLocked()
}

// Get 返回指定 uid 的账号。
func (p *Pool) Get(uid string) *Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.byUID[strings.TrimSpace(uid)]
}

// Accounts 返回账号快照（指针仍指向池内对象，用于读）。
func (p *Pool) Accounts() []*Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*Account, len(p.accounts))
	copy(out, p.accounts)
	return out
}

// Upsert 写入/更新账号；已有账号保留治理状态。
func (p *Pool) Upsert(acct *Account) (*Account, error) {
	uid := strings.TrimSpace(acct.UID)
	if uid == "" {
		sum := sha256.Sum256([]byte(acct.AccessToken))
		uid = "trae-" + hex.EncodeToString(sum[:])[:12]
		acct.UID = uid
	}
	if acct.Nickname == "" {
		acct.Nickname = uid
	}
	if acct.DeviceID == "" {
		acct.DeviceID = deriveDeviceID(uid)
	}
	if acct.MachineID == "" {
		acct.MachineID = deriveMachineID(uid)
	}
	if acct.Source == "" {
		acct.Source = "manual"
	}
	if acct.UpdatedAt == 0 {
		acct.UpdatedAt = time.Now().Unix()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if existing := p.byUID[uid]; existing != nil {
		copyState(existing, acct)
		replaced := false
		for i, a := range p.accounts {
			if a.UID == uid {
				p.accounts[i] = acct
				replaced = true
				break
			}
		}
		if !replaced {
			p.accounts = append(p.accounts, acct)
		}
	} else {
		acct.Enabled = true
		acct.TasksEnabled = true
		p.accounts = append(p.accounts, acct)
	}
	p.byUID[uid] = acct
	if err := p.saveAuthLocked(acct); err != nil {
		return acct, err
	}
	if err := p.saveStateLocked(); err != nil {
		return acct, err
	}
	return acct, nil
}

// Delete 删除账号文件与状态。
func (p *Pool) Delete(uid string) error {
	uid = strings.TrimSpace(uid)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byUID[uid] == nil {
		return NotFound("账号不存在：%s", uid)
	}
	delete(p.byUID, uid)
	for i, a := range p.accounts {
		if a.UID == uid {
			p.accounts = append(p.accounts[:i], p.accounts[i+1:]...)
			break
		}
	}
	if err := os.Remove(p.accountPath(uid)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return p.saveStateLocked()
}

// Acquire 按负载/额度挑一个可用账号并占用一个并发名额。
func (p *Pool) Acquire(exclude, allowed map[string]bool) *Account {
	return p.AcquireForModel("", "", "", exclude, allowed)
}

// AcquireForSession 优先沿用该会话最近成功服务的可用账号以复用 prompt cache，
// 未命中或不可用时再按负载/额度选号并回写会话亲和。
func (p *Pool) AcquireForSession(sessionKey string, exclude, allowed map[string]bool) *Account {
	return p.AcquireForModel("", "", sessionKey, exclude, allowed)
}

// AcquireForModel 在 AcquireForSession 基础上过滤已禁用目标模型的账号，并按调度权重分配流量。
func (p *Pool) AcquireForModel(origModel, resolvedModel, sessionKey string, exclude, allowed map[string]bool) *Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := float64(time.Now().Unix())
	maxConc := p.maxConcurrent
	if maxConc < 1 {
		maxConc = 2
	}
	if sessionKey != "" && p.affinity != nil {
		for _, uid := range p.affinity.Recent(sessionKey) {
			if exclude != nil && exclude[uid] {
				continue
			}
			if len(allowed) > 0 && !allowed[uid] {
				continue
			}
			a := p.byUID[uid]
			if a == nil || !a.isUsable(now, maxConc) || a.isModelDisabled(origModel, resolvedModel) {
				continue
			}
			a.InFlight++
			a.DispatchCount++
			a.LastUsed = now
			p.affinity.Bind(sessionKey, a.UID)
			return a
		}
	}
	type candidate struct {
		acct   *Account
		remain float64
	}
	var cands []candidate
	for _, a := range p.accounts {
		if exclude != nil && exclude[a.UID] {
			continue
		}
		if len(allowed) > 0 && !allowed[a.UID] {
			continue
		}
		if !a.isUsable(now, maxConc) || a.isModelDisabled(origModel, resolvedModel) {
			continue
		}
		remain := -1e9
		if a.QuotaRemain != nil {
			remain = -(*a.QuotaRemain)
		}
		cands = append(cands, candidate{acct: a, remain: remain})
	}
	if len(cands) == 0 {
		return nil
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		wa := float64(a.acct.effectiveWeight())
		wb := float64(b.acct.effectiveWeight())
		la := float64(a.acct.InFlight) / wa
		lb := float64(b.acct.InFlight) / wb
		if la != lb {
			return la < lb
		}
		da := float64(a.acct.DispatchCount) / wa
		db := float64(b.acct.DispatchCount) / wb
		if da != db {
			return da < db
		}
		if a.remain != b.remain {
			return a.remain < b.remain
		}
		return a.acct.LastUsed < b.acct.LastUsed
	})
	chosen := cands[0].acct
	chosen.InFlight++
	chosen.DispatchCount++
	chosen.LastUsed = now
	if sessionKey != "" && p.affinity != nil {
		p.affinity.Bind(sessionKey, chosen.UID)
	}
	return chosen
}

// HasBusyCandidate 报告是否存在健康、有额度、未排除但当前占满并发的候选账号。
func (p *Pool) HasBusyCandidate(exclude, allowed map[string]bool) bool {
	return p.HasBusyCandidateForModel("", "", exclude, allowed)
}

// HasBusyCandidateForModel 在 HasBusyCandidate 基础上排除已禁用目标模型的账号。
func (p *Pool) HasBusyCandidateForModel(origModel, resolvedModel string, exclude, allowed map[string]bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := float64(time.Now().Unix())
	for _, a := range p.accounts {
		if exclude != nil && exclude[a.UID] {
			continue
		}
		if len(allowed) > 0 && !allowed[a.UID] {
			continue
		}
		if !a.Enabled || strings.TrimSpace(a.AccessToken) == "" || a.CooldownUntil > now || isQuotaExhausted(a) || a.isModelDisabled(origModel, resolvedModel) {
			continue
		}
		if a.InFlight > 0 {
			return true
		}
	}
	return false
}

func (p *Pool) markQuotaExhaustedLocked(acct *Account, msg string) {
	if acct == nil {
		return
	}
	detail := strings.TrimSpace(msg)
	if detail == "" {
		detail = "可用额度已归 0"
	}
	reason := QuotaExhaustedReasonPrefix + " " + truncate(detail, 180)
	acct.Enabled = false
	acct.DisabledReason = reason
	acct.LastError = reason
	acct.LastErrorAt = float64(time.Now().Unix())
	acct.CooldownUntil = 0
	zero := 0.0
	acct.QuotaRemain = &zero
	_ = p.saveStateLocked()
}

// NoteQuotaExhausted 在上游返回额度耗尽时自动停用账号并同步清零余额。
func (p *Pool) NoteQuotaExhausted(acct *Account, msg string) {
	if acct == nil {
		return
	}
	p.mu.Lock()
	p.markQuotaExhaustedLocked(acct, msg)
	p.mu.Unlock()
}

// DemoteSession 在账号调用失败时将其移出该会话亲和队首。
func (p *Pool) DemoteSession(sessionKey, uid string) {
	if sessionKey == "" || uid == "" || p.affinity == nil {
		return
	}
	p.affinity.Demote(sessionKey, uid)
}

// release 归还并发名额（幂等保护）。
func (p *Pool) release(acct *Account) {
	if acct == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if acct.InFlight > 0 {
		acct.InFlight--
	}
}

// noteError 记录错误并按错误级别设置冷却。
func (p *Pool) noteError(acct *Account, msg string, cooldown float64) {
	if acct == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(msg) > 240 {
		msg = msg[:240]
	}
	now := float64(time.Now().Unix())
	acct.LastError = msg
	acct.LastErrorAt = now
	if cooldown <= 0 {
		cooldown = cooldownSeconds
	}
	until := now + cooldown
	if acct.CooldownUntil < until {
		acct.CooldownUntil = until
	}
}

// ClearCooldown 清除冷却与错误。
func (p *Pool) ClearCooldown(uid string) (*Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	acct := p.byUID[strings.TrimSpace(uid)]
	if acct == nil {
		return nil, NotFound("账号不存在：%s", uid)
	}
	acct.CooldownUntil = 0
	acct.LastError = ""
	acct.LastErrorAt = 0
	return acct, nil
}

func (p *Pool) SetEnabled(uid string, enabled bool) (*Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	acct := p.byUID[strings.TrimSpace(uid)]
	if acct == nil {
		return nil, NotFound("账号不存在：%s", uid)
	}
	acct.Enabled = enabled
	if enabled {
		acct.DisabledReason = ""
		acct.CooldownUntil = 0
		acct.LastError = ""
	} else if acct.DisabledReason == "" {
		acct.DisabledReason = "手动停用"
	}
	if err := p.saveStateLocked(); err != nil {
		return acct, err
	}
	return acct, nil
}

func (p *Pool) SetTasksEnabled(uid string, enabled bool) (*Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	acct := p.byUID[strings.TrimSpace(uid)]
	if acct == nil {
		return nil, NotFound("账号不存在：%s", uid)
	}
	acct.TasksEnabled = enabled
	if err := p.saveStateLocked(); err != nil {
		return acct, err
	}
	return acct, nil
}

func (p *Pool) SetNote(uid, note string) (*Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	acct := p.byUID[strings.TrimSpace(uid)]
	if acct == nil {
		return nil, NotFound("账号不存在：%s", uid)
	}
	note = strings.TrimSpace(note)
	if len(note) > 128 {
		note = note[:128]
	}
	acct.Note = note
	if err := p.saveStateLocked(); err != nil {
		return acct, err
	}
	return acct, nil
}

func (p *Pool) SetProxySlot(uid, slot string) (*Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	acct := p.byUID[strings.TrimSpace(uid)]
	if acct == nil {
		return nil, NotFound("账号不存在：%s", uid)
	}
	acct.ProxySlot = strings.TrimSpace(slot)
	if err := p.saveStateLocked(); err != nil {
		return acct, err
	}
	return acct, nil
}

func (p *Pool) SetWeight(uid string, weight int) (*Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	acct := p.byUID[strings.TrimSpace(uid)]
	if acct == nil {
		return nil, NotFound("账号不存在：%s", uid)
	}
	acct.Weight = normalizeWeight(weight)
	if err := p.saveStateLocked(); err != nil {
		return acct, err
	}
	return acct, nil
}

func (p *Pool) SetDisabledModels(uid string, models []string) (*Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	acct := p.byUID[strings.TrimSpace(uid)]
	if acct == nil {
		return nil, NotFound("账号不存在：%s", uid)
	}
	acct.DisabledModels = normalizeDisabledModels(models)
	if err := p.saveStateLocked(); err != nil {
		return acct, err
	}
	return acct, nil
}

// DropMissingBindings 清空指向已删除代理槽的绑定。
func (p *Pool) DropMissingBindings(valid map[string]bool) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	dropped := 0
	for _, a := range p.accounts {
		if a.ProxySlot != "" && !valid[a.ProxySlot] {
			a.ProxySlot = ""
			dropped++
		}
	}
	if dropped > 0 {
		_ = p.saveStateLocked()
	}
	return dropped
}

// UpdateQuota 写入额度快照（实现update_quota）。
func (p *Pool) UpdateQuota(acct *Account, quota map[string]any) {
	if acct == nil || quota == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if v := strings.TrimSpace(str(quota["plan"])); v != "" {
		acct.Plan = v
	}
	if v, ok := quota["remain"]; ok && v != nil {
		f := floatOr(v, 0)
		acct.QuotaRemain = &f
	}
	if v, ok := quota["limit"]; ok && v != nil {
		f := floatOr(v, 0)
		acct.QuotaLimit = &f
	}
	if v, ok := quota["used"]; ok && v != nil {
		f := floatOr(v, 0)
		acct.QuotaUsed = &f
	}
	if v, ok := quota["quota_expire_at"]; ok {
		acct.QuotaExpireAt = int64(floatOr(v, 0))
	}
	if v, ok := quota["earliest_expiring"]; ok {
		acct.QuotaEarliest = v
	}
	if v, ok := quota["packs"].([]any); ok {
		acct.QuotaPacks = v
	} else if v, ok := quota["packs"].([]map[string]any); ok {
		list := make([]any, 0, len(v))
		for _, item := range v {
			list = append(list, item)
		}
		acct.QuotaPacks = list
	}
	acct.QuotaCheckedAt = float64(time.Now().Unix())
	if acct.QuotaRemain != nil {
		if *acct.QuotaRemain <= 0 {
			if acct.Enabled {
				p.markQuotaExhaustedLocked(acct, "可用额度已归 0")
				return
			}
		} else if isQuotaExhaustedDisabled(acct) {
			acct.Enabled = true
			acct.DisabledReason = ""
			acct.LastError = ""
			acct.CooldownUntil = 0
		}
	}
	_ = p.saveStateLocked()
}

// UpdateCheckin 写入签到结果。
func (p *Pool) UpdateCheckin(acct *Account, info map[string]any) {
	if acct == nil || info == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if v, ok := info["credits"]; ok && v != nil {
		acct.CheckinCredits = intOr(v, 0)
	}
	if v, ok := info["checked_in"].(bool); ok {
		acct.CheckedInToday = v
	}
	acct.CheckinCheckedAt = float64(time.Now().Unix())
	_ = p.saveStateLocked()
}

// TouchCheckinCheckedAt 记录一次签到状态同步尝试（查询失败也写），用于节流。
func (p *Pool) TouchCheckinCheckedAt(acct *Account) {
	if acct == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	acct.CheckinCheckedAt = float64(time.Now().Unix())
	_ = p.saveStateLocked()
}

// StaleCheckinAccounts 返回启用（或因额度归 0 自动停用）且超过 ttl 未同步过签到状态的账号。
func (p *Pool) StaleCheckinAccounts(ttl time.Duration) []*Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	out := make([]*Account, 0, len(p.accounts))
	for _, acct := range p.accounts {
		if acct == nil || (!acct.Enabled && !isQuotaExhaustedDisabled(acct)) {
			continue
		}
		if acct.CheckinCheckedAt > 0 && now.Sub(time.Unix(int64(acct.CheckinCheckedAt), 0)) < ttl {
			continue
		}
		out = append(out, acct)
	}
	return out
}

// ApplyRefresh 写入刷新后的 token。
func (p *Pool) ApplyRefresh(acct *Account, fresh *TokenRefresh) {
	p.mu.Lock()
	defer p.mu.Unlock()
	acct.AccessToken = fresh.AccessToken
	if fresh.RefreshToken != "" {
		acct.RefreshToken = fresh.RefreshToken
	}
	acct.ExpiresAt = fresh.ExpiresAt
	if fresh.RefreshExpiresAt > 0 {
		acct.RefreshExpiresAt = fresh.RefreshExpiresAt
	}
	acct.UpdatedAt = time.Now().Unix()
	acct.CooldownUntil = 0
	acct.LastError = ""
	_ = p.saveAuthLocked(acct)
	_ = p.saveStateLocked()
}

// stats 返回账号池统计（Python stats 字段名一致）。
func (p *Pool) stats() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := float64(time.Now().Unix())
	total := len(p.accounts)
	enabled, disabled, ready := 0, 0, 0
	totalRemain, totalLimit := 0.0, 0.0
	for _, a := range p.accounts {
		if a.Enabled {
			enabled++
			if a.QuotaRemain != nil {
				totalRemain += *a.QuotaRemain
			}
			if a.QuotaLimit != nil {
				totalLimit += *a.QuotaLimit
			}
		} else {
			disabled++
		}
		if a.statusLabel(now) == "ready" {
			ready++
		}
	}
	totalRemain = round2(totalRemain)
	totalLimit = round2(totalLimit)
	return map[string]any{
		"total":        total,
		"enabled":      enabled,
		"disabled":     disabled,
		"ready":        ready,
		"healthy":      ready,
		"cooling":      0,
		"total_remain": totalRemain,
		"quota_remain": totalRemain,
		"quota_limit":  totalLimit,
	}
}

// Stats 返回账号池统计快照。
func (p *Pool) Stats() map[string]any { return p.stats() }

// Counts 返回 (total, ready) 供 /health 汇总。
func (p *Pool) Counts() (int, int) {
	st := p.stats()
	return st["total"].(int), st["ready"].(int)
}

// ProxyFor 解析账号绑定的代理 URL（槽位不存在或未启用时返回空）。
func (p *Pool) ProxyFor(acct *Account, lookup func(slotID string) string) string {
	if acct == nil || acct.ProxySlot == "" || lookup == nil {
		return ""
	}
	return lookup(acct.ProxySlot)
}

var _ = fmt.Sprintf
