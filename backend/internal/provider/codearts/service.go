package codearts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// Service 是某个 accounts 目录下的 CodeArts 通道单例：账号池 + OAuth 会话 +
// 模型/信息缓存。所有方法都可并发调用。
type Service struct {
	AccountsDir string
	Registry    *netx.Registry
	Now         func() time.Time
	EP          Endpoints

	cfgMu sync.Mutex // 串行化 SaveConfig（读-改-写）

	mu       sync.Mutex
	loaded   bool
	accounts []*Account

	oauthMu sync.Mutex
	oauth   map[string]*OAuthSession

	affinity map[string]string

	healthMu     sync.Mutex
	healthCache  map[string]any
	healthCached time.Time
}

var (
	servicesMu sync.Mutex
	services   = map[string]*Service{}
)

// For 返回 accountsDir 对应的 Service 单例。registry 为 nil 时新建一个。
func For(accountsDir string, registry *netx.Registry) *Service {
	key, err := filepath.Abs(accountsDir)
	if err != nil {
		key = accountsDir
	}
	servicesMu.Lock()
	defer servicesMu.Unlock()
	if svc, ok := services[key]; ok {
		if svc.Registry == nil && registry != nil {
			svc.Registry = registry
		}
		return svc
	}
	if registry == nil {
		registry = netx.NewRegistry()
	}
	svc := &Service{
		AccountsDir: accountsDir,
		Registry:    registry,
		Now:         time.Now,
		EP:          DefaultEndpoints(),
		oauth:       map[string]*OAuthSession{},
		affinity:    map[string]string{},
	}
	services[key] = svc
	return svc
}

// now 返回当前时间。
func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// ResetCaches 清空模型/账号信息/健康缓存（测试与设置变更后使用）。
func (s *Service) ResetCaches() {
	s.mu.Lock()
	for _, a := range s.accounts {
		a.Models = nil
		a.ModelBenefit = map[string]bool{}
		a.ModelsFetchedAt = 0
		a.Info = nil
		a.InfoFetchedAt = 0
	}
	s.mu.Unlock()
	s.healthMu.Lock()
	s.healthCache = nil
	s.healthCached = time.Time{}
	s.healthMu.Unlock()
}

// ---------------------------------------------------------------------------
// 账号文件
// ---------------------------------------------------------------------------

// authDoc 是 accounts/codearts/codearts-*.json 的原始文档（保留未知字段）。
type authDoc map[string]any

func (a authDoc) str(key string) string {
	if v, ok := a[key]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func (a authDoc) set(key string, value any) { a[key] = value }

// LoadAuths 读取 accounts/codearts/codearts-*.json（按文件名排序）。
func (s *Service) LoadAuths() []authDoc {
	folder := AccountsPath(s.AccountsDir)
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	out := make([]authDoc, 0, len(names))
	for _, name := range names {
		if !strings.HasPrefix(name, "codearts-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(folder, name)) //nolint:gosec // name 来自同目录 ReadDir 枚举且已过滤前缀/后缀
		if err != nil {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		if doc == nil {
			continue
		}
		if strings.TrimSpace(fmt.Sprint(doc["cloud_dragon_token"])) == "" ||
			strings.TrimSpace(fmt.Sprint(doc["user_id"])) == "" {
			continue
		}
		out = append(out, authDoc(doc))
	}
	return out
}

// SaveAuth 原子写回一个 auth 文档；返回带路径的新文档。
func (s *Service) SaveAuth(auth authDoc) (authDoc, error) {
	uid := auth.str("user_id")
	path := filepath.Join(AccountsPath(s.AccountsDir), authFilename(uid))
	body := make(map[string]any, len(auth))
	for k, v := range auth {
		if k == "_path" {
			continue
		}
		body[k] = v
	}
	if err := atomicWriteJSON(path, body); err != nil {
		return auth, err
	}
	out := authDoc(body)
	return out, nil
}

// DeleteAuth 删除账号文件，返回是否存在。
func (s *Service) DeleteAuth(uid string) bool {
	path := filepath.Join(AccountsPath(s.AccountsDir), authFilename(uid))
	if err := os.Remove(path); err != nil {
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// 账号池
// ---------------------------------------------------------------------------

// Account 是内存中的 CodeArts 账号。
type Account struct {
	UID      string
	Auth     authDoc
	Path     string
	Nickname string

	ProxySlot string
	Proxy     string

	Disabled       bool
	DisabledReason string
	CoolUntil      float64
	ErrCount       int
	LastError      string

	ActiveConcurrent int
	MaxConcurrent    int
	LastUsed         float64
	DispatchCount    int64

	Models          []Model
	ModelBenefit    map[string]bool
	ModelsFetchedAt float64

	Checkin        map[string]any
	Note           string
	TasksEnabled   bool
	Weight         int
	DisabledModels []string

	Info          map[string]any
	InfoFetchedAt float64

	tokenMu  sync.Mutex
	modelsMu sync.Mutex
	infoMu   sync.Mutex
}

// Name 是账号显示名（与 Python 一致，等于 uid）。
func (a *Account) Name() string { return a.UID }

// Realm 返回通道名。
func (a *Account) Realm() string { return "codearts" }

// EffectiveWeight 返回归一化后的调度权重（1..100）。
func (a *Account) EffectiveWeight() int {
	return normalizeWeight(a.Weight)
}

// IsModelDisabled 判断模型是否被该账号人工禁用（大小写不敏感）。
func (a *Account) IsModelDisabled(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" || len(a.DisabledModels) == 0 {
		return false
	}
	for _, item := range a.DisabledModels {
		if item == m {
			return true
		}
	}
	return false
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

// stateEntry 是 state.json 的单条记录。
type stateEntry struct {
	Name           string         `json:"name"`
	ErrCount       int            `json:"err_count"`
	CoolUntil      float64        `json:"cool_until"`
	Disabled       bool           `json:"disabled"`
	Reason         string         `json:"reason"`
	LastError      string         `json:"last_error"`
	Checkin        map[string]any `json:"checkin"`
	Note           string         `json:"note"`
	TasksEnabled   bool           `json:"tasks_enabled"`
	Weight         int            `json:"weight,omitempty"`
	DisabledModels []string       `json:"disabled_models,omitempty"`
}

func (s *Service) statePath() string {
	return filepath.Join(AccountsPath(s.AccountsDir), "state.json")
}

// loadState 读取 state.json，返回 uid → 条目。
func (s *Service) loadState() map[string]stateEntry {
	raw, err := os.ReadFile(s.statePath())
	if err != nil {
		return map[string]stateEntry{}
	}
	var list []stateEntry
	if err := json.Unmarshal(raw, &list); err != nil {
		// 兼容 {"accounts":[...]} 形态。
		var wrapper struct {
			Accounts []stateEntry `json:"accounts"`
		}
		if err2 := json.Unmarshal(raw, &wrapper); err2 != nil {
			return map[string]stateEntry{}
		}
		list = wrapper.Accounts
	}
	out := map[string]stateEntry{}
	for _, item := range list {
		if item.Name != "" {
			out[item.Name] = item
		}
	}
	return out
}

// ensureLoaded 懒加载账号池。
func (s *Service) ensureLoaded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded {
		return
	}
	s.loadLocked()
}

func (s *Service) loadLocked() {
	cfg := LoadConfig(s.AccountsDir)
	auths := s.LoadAuths()
	state := s.loadState()
	accounts := make([]*Account, 0, len(auths))
	for _, auth := range auths {
		uid := auth.str("user_id")
		acct := &Account{
			UID:            uid,
			Auth:           auth,
			Path:           filepath.Join(AccountsPath(s.AccountsDir), authFilename(uid)),
			Nickname:       auth.str("user_name"),
			ProxySlot:      strings.TrimSpace(auth.str("proxySlot")),
			MaxConcurrent:  cfg.MaxConcurrent,
			ModelBenefit:   map[string]bool{},
			TasksEnabled:   true,
			Weight:         1,
			DisabledModels: []string{},
		}
		if acct.Nickname == "" {
			acct.Nickname = uid
		}
		if entry, ok := state[uid]; ok {
			acct.ErrCount = entry.ErrCount
			acct.CoolUntil = entry.CoolUntil
			acct.Disabled = entry.Disabled
			acct.DisabledReason = entry.Reason
			acct.LastError = entry.LastError
			acct.Note = truncate(entry.Note, 200)
			if !entry.TasksEnabled && entry.Name != "" {
				acct.TasksEnabled = false
			}
			acct.Weight = normalizeWeight(entry.Weight)
			acct.DisabledModels = normalizeDisabledModels(entry.DisabledModels)
			if entry.Checkin != nil {
				acct.Checkin = entry.Checkin
			}
		}
		accounts = append(accounts, acct)
	}
	s.accounts = accounts
	s.loaded = true
	s.applyProxySlotsLocked()
}

// reloadLocked 重新读盘（设置或外部 Python 进程改动之后）。
func (s *Service) reloadLocked() {
	s.loadLocked()
}

// applyProxySlots 根据 settings 中的代理槽重新解析每个账号的运行时代理。
func (s *Service) applyProxySlots() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applyProxySlotsLocked()
}

func (s *Service) applyProxySlotsLocked() {
	slots := core.ProxySlots(s.AccountsDir)
	byID := map[string]string{}
	for _, slot := range slots {
		if slot.Enabled {
			byID[slot.ID] = slot.URL
		}
	}
	for _, acct := range s.accounts {
		if acct.ProxySlot != "" {
			acct.Proxy = byID[acct.ProxySlot]
		} else {
			acct.Proxy = ""
		}
	}
}

// saveStateLocked 原子写 state.json。
func (s *Service) saveStateLocked() {
	items := make([]stateEntry, 0, len(s.accounts))
	for _, acct := range s.accounts {
		items = append(items, stateEntry{
			Name:           acct.UID,
			ErrCount:       acct.ErrCount,
			CoolUntil:      acct.CoolUntil,
			Disabled:       acct.Disabled,
			Reason:         acct.DisabledReason,
			LastError:      acct.LastError,
			Checkin:        acct.Checkin,
			Note:           acct.Note,
			TasksEnabled:   acct.TasksEnabled,
			Weight:         acct.EffectiveWeight(),
			DisabledModels: normalizeDisabledModels(acct.DisabledModels),
		})
	}
	_ = atomicWriteJSON(s.statePath(), items)
}

// SaveState 公开的原子状态落盘。
func (s *Service) SaveState() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveStateLocked()
}

// getAccountLocked 按 uid 查找账号。
func (s *Service) getAccountLocked(uid string) *Account {
	for _, acct := range s.accounts {
		if acct.UID == uid {
			return acct
		}
	}
	return nil
}

// GetAccount 按 uid 返回账号。
func (s *Service) GetAccount(uid string) *Account {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getAccountLocked(uid)
}

// Accounts 返回账号切片副本。
func (s *Service) Accounts() []*Account {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Account, len(s.accounts))
	copy(out, s.accounts)
	return out
}

// Len 返回账号数。
func (s *Service) Len() int {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.accounts)
}

// AddAccount 把新登录的 auth 文档加入账号池（已存在则更新）。
func (s *Service) AddAccount(auth authDoc) *Account {
	s.ensureLoaded()
	uid := auth.str("user_id")
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.getAccountLocked(uid); existing != nil {
		existing.Auth = auth
		existing.Nickname = auth.str("user_name")
		if existing.Nickname == "" {
			existing.Nickname = uid
		}
		existing.ProxySlot = strings.TrimSpace(auth.str("proxySlot"))
		existing.Disabled = false
		existing.DisabledReason = ""
		existing.LastError = ""
		existing.ErrCount = 0
		existing.CoolUntil = 0
		s.applyProxySlotsLocked()
		return existing
	}
	cfg := LoadConfig(s.AccountsDir)
	acct := &Account{
		UID:            uid,
		Auth:           auth,
		Path:           filepath.Join(AccountsPath(s.AccountsDir), authFilename(uid)),
		Nickname:       auth.str("user_name"),
		ProxySlot:      strings.TrimSpace(auth.str("proxySlot")),
		MaxConcurrent:  cfg.MaxConcurrent,
		ModelBenefit:   map[string]bool{},
		TasksEnabled:   true,
		Weight:         1,
		DisabledModels: []string{},
	}
	if acct.Nickname == "" {
		acct.Nickname = uid
	}
	s.accounts = append(s.accounts, acct)
	s.applyProxySlotsLocked()
	return acct
}

// ---------------------------------------------------------------------------
// 凭证 / 状态
// ---------------------------------------------------------------------------

// Credential 返回签名用的三元组。
func (a *Account) Credential() (accessKey, secretKey, securityToken string) {
	return a.Auth.str("access_key_id"), a.Auth.str("secret_access_key"), a.Auth.str("cloud_dragon_token")
}

func parseExpiration(value string) float64 {
	text := strings.TrimSpace(value)
	if text == "" {
		return 0
	}
	text = strings.ReplaceAll(text, "Z", "+00:00")
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.999999999-07:00", "2006-01-02T15:04:05-07:00"} {
		if t, err := time.Parse(layout, text); err == nil {
			return nowUnix(t)
		}
	}
	// 无时区的 ISO 时间按本地时间解释（对齐 datetime.fromisoformat）。
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, text, time.Local); err == nil {
			return nowUnix(t)
		}
	}
	return 0
}

// ExpiresAt 返回 access token 过期时间戳。
func (a *Account) ExpiresAt() float64 { return parseExpiration(a.Auth.str("expiration")) }

// TokenRemaining 返回剩余秒数。
func (a *Account) TokenRemaining(now time.Time) float64 {
	exp := a.ExpiresAt()
	if exp == 0 {
		return 0
	}
	rem := exp - nowUnix(now)
	if rem < 0 {
		return 0
	}
	return rem
}

// Expired 报告 token 是否已过期。
func (a *Account) Expired(now time.Time) bool {
	exp := a.ExpiresAt()
	return exp != 0 && exp <= nowUnix(now)
}

// ExpiringSoon 报告 token 是否在 skew 秒内过期。
func (a *Account) ExpiringSoon(now time.Time, skew float64) bool {
	exp := a.ExpiresAt()
	return exp != 0 && exp-nowUnix(now) <= skew
}

// Healthy 报告账号是否可调度（不看 token 过期，与 Python 一致）。
func (a *Account) Healthy(now time.Time) bool {
	return !a.Disabled && nowUnix(now) >= a.CoolUntil
}

// CheckedInToday 报告今天是否已签到。
func (a *Account) CheckedInToday(now time.Time) bool {
	if a.Checkin == nil {
		return false
	}
	ok, _ := a.Checkin["ok"].(bool)
	if !ok {
		return false
	}
	at := fmt.Sprint(a.Checkin["checked_at"])
	return strings.HasPrefix(at, now.Format("2006-01-02"))
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func matchDatedModel(models []Model, baseLower string) (string, bool) {
	prefix := baseLower + "-"
	bestID := ""
	bestSuffix := ""
	for _, m := range models {
		lower := strings.ToLower(strings.TrimSpace(m.ID))
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		suffix := lower[len(prefix):]
		if !isAllDigits(suffix) {
			continue
		}
		if bestID == "" || suffix > bestSuffix {
			bestID = m.ID
			bestSuffix = suffix
		}
	}
	if bestID != "" {
		return bestID, true
	}
	return "", false
}

// ResolveModel 在账号目录里解析客户端请求的模型名：
// 1. 精确匹配（忽略大小写）；
// 2. 带日期后缀的同名变体（如 deepseek-v4.1-flash -> deepseek-v4.1-flash-1017，优先最新后缀）；
// 3. 针对 deepseek-v4.1-flash，若目录中无 4.1 变体则回退到同系列 deepseek-v4-flash-<日期>（如 deepseek-v4-flash-0731）。
func (a *Account) ResolveModel(model string) (string, bool) {
	mid := strings.ToLower(strings.TrimSpace(model))
	if mid == "" || len(a.Models) == 0 {
		return "", false
	}
	for _, m := range a.Models {
		if strings.ToLower(strings.TrimSpace(m.ID)) == mid {
			return m.ID, true
		}
	}
	if resolved, ok := matchDatedModel(a.Models, mid); ok {
		return resolved, true
	}
	if mid == "deepseek-v4.1-flash" {
		if resolved, ok := matchDatedModel(a.Models, "deepseek-v4-flash"); ok {
			return resolved, true
		}
	}
	return "", false
}

// HasModel 报告账号是否提供某模型（空目录视为支持任意模型；允许通过 ResolveModel 映射到带日期后缀的同系列模型）。
func (a *Account) HasModel(model string) bool {
	mid := strings.ToLower(strings.TrimSpace(model))
	if mid == "" || len(a.Models) == 0 {
		return true
	}
	_, ok := a.ResolveModel(mid)
	return ok
}

// IsBenefit 报告模型是否属于限时福利模型。
func (a *Account) IsBenefit(model string) bool {
	return a.ModelBenefit[strings.ToLower(strings.TrimSpace(model))]
}

// updateAuthLocked 用刷新得到的 token 更新 auth 并落盘。
func (s *Service) updateAuthLocked(acct *Account, token *Token) error {
	creds := token.Credentials
	if token.UserID != "" {
		acct.Auth.set("user_id", token.UserID)
	}
	if token.UserName != "" {
		acct.Auth.set("user_name", token.UserName)
	}
	if token.DomainID != "" {
		acct.Auth.set("domain_id", token.DomainID)
	} else if acct.Auth.str("domain_id") == "" {
		acct.Auth.set("domain_id", "")
	}
	acct.Auth.set("cloud_dragon_token", creds.SecurityToken)
	acct.Auth.set("access_key_id", creds.AccessKeyID)
	acct.Auth.set("secret_access_key", creds.SecretAccessKey)
	acct.Auth.set("expiration", creds.Expiration)
	if token.RefreshToken != "" {
		acct.Auth.set("refresh_token", token.RefreshToken)
	}
	acct.Auth.set("updated_at", s.now().Unix())
	saved, err := s.SaveAuth(acct.Auth)
	if err != nil {
		return err
	}
	acct.Auth = saved
	acct.Disabled = false
	acct.DisabledReason = ""
	acct.LastError = ""
	return nil
}

// updateAuth 带锁版本的 updateAuth。
func (s *Service) updateAuth(acct *Account, token *Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateAuthLocked(acct, token)
}

// viewLocked 输出账号面板视图（与 Python view() 字段一致）。
func (s *Service) viewLocked(acct *Account) map[string]any {
	now := s.now()
	cooling := !acct.Disabled && nowUnix(now) < acct.CoolUntil
	reason := acct.DisabledReason
	if reason == "" {
		reason = acct.LastError
	}
	info := acct.Info
	credits := any(nil)
	if info != nil {
		if c, ok := info["credits"].(map[string]any); ok {
			if total, ok := c["total"].(map[string]any); ok && len(total) > 0 {
				endDate := stringOr(info["end_date"], "")
				creditMap := map[string]any{
					"remain":   asFloat(total["remain"]),
					"amount":   asFloat(total["amount"]),
					"used":     asFloat(total["used"]),
					"expiring": asFloat(total["expiring"]),
					"unit":     "credit",
					"package":  stringOr(info["package_name"], ""),
					"end_date": endDate,
				}
				breakdownSpecs := []struct {
					key   string
					label string
				}{
					{"basic", "基础套餐积分"},
					{"on_demand", "按需积分"},
					{"bonus", "赠送积分"},
				}
				packages := make([]map[string]any, 0, len(breakdownSpecs))
				for _, spec := range breakdownSpecs {
					sub, ok := c[spec.key].(map[string]any)
					if !ok || len(sub) == 0 {
						continue
					}
					amount := asFloat(sub["amount"])
					used := asFloat(sub["used"])
					remain := asFloat(sub["remain"])
					expiring := asFloat(sub["expiring"])
					if amount <= 0 && remain <= 0 && used <= 0 {
						continue
					}
					packages = append(packages, map[string]any{
						"code":     spec.key,
						"name":     spec.label,
						"amount":   amount,
						"used":     used,
						"remain":   remain,
						"expiring": expiring,
						"end_date": endDate,
					})
				}
				if len(packages) > 0 {
					creditMap["packages"] = packages
				}
				credits = creditMap
			}
		}
	}
	until := ""
	if cooling {
		until = localStamp(time.Unix(int64(acct.CoolUntil), 0))
	}
	expiresAt := ""
	if exp := acct.ExpiresAt(); exp != 0 {
		expiresAt = localStamp(time.Unix(int64(exp), 0))
	}
	pkg := ""
	if info != nil {
		pkg = stringOr(info["package_name"], "")
	}
	return map[string]any{
		"name":              acct.UID,
		"uid":               acct.UID,
		"nickname":          acct.Nickname,
		"user_name":         acct.Nickname,
		"default_model":     "",
		"credits":           credits,
		"package":           pkg,
		"checkin":           acct.Checkin,
		"disabled":          acct.Disabled,
		"cooling":           cooling,
		"until":             until,
		"err_count":         acct.ErrCount,
		"reason":            reason,
		"last_error":        acct.LastError,
		"active_concurrent": acct.ActiveConcurrent,
		"max_concurrent":    acct.MaxConcurrent,
		"token_remaining":   fmtDuration(acct.TokenRemaining(now)),
		"expires_at":        expiresAt,
		"models":            len(acct.Models),
		"proxy_slot":        acct.ProxySlot,
		"proxy":             acct.Proxy,
		"note":              acct.Note,
		"tasks_enabled":     acct.TasksEnabled,
		"weight":            acct.EffectiveWeight(),
		"disabled_models":   normalizeDisabledModels(acct.DisabledModels),
	}
}

// View 返回单个账号视图。
func (s *Service) View(uid string) (map[string]any, bool) {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.getAccountLocked(uid)
	if acct == nil {
		return nil, false
	}
	return s.viewLocked(acct), true
}

// List 返回按 uid 排序的账号视图。
func (s *Service) List() []map[string]any {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	accounts := make([]*Account, len(s.accounts))
	copy(accounts, s.accounts)
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].UID < accounts[j].UID })
	out := make([]map[string]any, 0, len(accounts))
	for _, acct := range accounts {
		out = append(out, s.viewLocked(acct))
	}
	return out
}

// Stats 返回账号统计 {total, healthy, disabled, cooling}。
func (s *Service) Stats() map[string]int {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	total := len(s.accounts)
	healthy := 0
	disabled := 0
	cooling := 0
	for _, acct := range s.accounts {
		if acct.Disabled {
			disabled++
		}
		if acct.Healthy(now) {
			healthy++
		}
		if !acct.Disabled && nowUnix(now) < acct.CoolUntil {
			cooling++
		}
	}
	return map[string]int{"total": total, "healthy": healthy, "disabled": disabled, "cooling": cooling}
}

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	case string:
		var f float64
		_, _ = fmt.Sscanf(n, "%g", &f)
		return f
	}
	return 0
}

func stringOr(v any, fallback string) string {
	if v == nil {
		return fallback
	}
	s := fmt.Sprint(v)
	if s == "" {
		return fallback
	}
	return s
}

// digestOf 返回凭证摘要（sha256 hex，取前 16 位用于连接池隔离键）。
func digestOf(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])[:16]
}

// clientFor 返回按 (proxy, credentialDigest) 隔离的 HTTP 客户端。
func (s *Service) clientFor(accountUID, proxy, credential string, timeout time.Duration) (*http.Client, error) {
	if s.Registry == nil {
		return nil, errors.New("codearts: 缺少 netx.Registry")
	}
	pool, err := s.Registry.Pool(netx.PoolConfig{
		AccountUID:       accountUID,
		CredentialDigest: digestOf(credential),
		Proxy:            proxy,
		Timeout:          timeout,
	})
	if err != nil {
		return nil, err
	}
	return pool.HTTPClient(), nil
}

// httpDo 执行一次出站请求（超时由 timeout 控制）。
func (s *Service) httpDo(method, rawURL string, headers map[string]string, body []byte,
	timeout time.Duration, accountUID, proxy, credential string) (int, []byte, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	client, err := s.clientFor(accountUID, proxy, credential, timeout)
	if err != nil {
		return 0, nil, Unavailablef("连不上华为云 CodeArts：%v - 请检查本机网络或代理。", err)
	}
	var reader *strings.Reader
	if body != nil {
		reader = strings.NewReader(string(body))
	} else {
		reader = strings.NewReader("")
	}
	req, err := http.NewRequest(method, rawURL, reader)
	if err != nil {
		return 0, nil, Errorf("无效的上游地址 %s: %v", rawURL, err)
	}
	for k, v := range headers {
		if strings.EqualFold(k, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req = req.WithContext(ctx)
	resp, err := client.Do(req)
	if err != nil {
		// 用 url.Error 里内层的错误文本，保持与 Python 的可读性一致。
		var uerr *url.Error
		msg := err.Error()
		if errors.As(err, &uerr) && uerr.Err != nil {
			msg = uerr.Err.Error()
		}
		return 0, nil, Unavailablef("连不上华为云 CodeArts：%s - 请检查本机网络或代理。", msg)
	}
	defer resp.Body.Close()
	raw, rerr := readAllLimit(resp.Body, ErrorBodyMax)
	if rerr != nil {
		return resp.StatusCode, raw, nil
	}
	return resp.StatusCode, raw, nil
}

// jsonHTTP 按当前规范_json_http：非 2xx 抛分类错误。
func (s *Service) jsonHTTP(method, rawURL string, headers map[string]string, body []byte,
	timeout time.Duration, accountUID, proxy, credential string) (map[string]any, error) {
	status, raw, err := s.httpDo(method, rawURL, headers, body, timeout, accountUID, proxy, credential)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		msg := errorText(raw)
		switch status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, newError(KindAuth, status, "", "华为云返回 HTTP %d：%s", status, msg)
		case http.StatusBadRequest:
			return nil, newError(KindBadRequest, status, "", "华为云返回 HTTP %d：%s", status, msg)
		case http.StatusNotFound:
			return nil, newError(KindNotFound, status, "", "华为云返回 HTTP %d：%s", status, msg)
		case http.StatusConflict:
			return nil, newError(KindConflict, status, "", "华为云返回 HTTP %d：%s", status, msg)
		default:
			return nil, newError(KindError, status, "", "华为云返回 HTTP %d：%s", status, msg)
		}
	}
	var obj map[string]any
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, Errorf("华为云返回了无法解析的响应：%s", truncate(string(raw), 300))
	}
	if obj == nil {
		return map[string]any{}, nil
	}
	return obj, nil
}

// IsNotExist 报告错误是否为文件不存在。
func IsNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }
