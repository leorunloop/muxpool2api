package doubaowork

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// QuotaExhaustedReasonPrefix 标记「因可用额度归 0 而自动停用」的账号，刷新额度或签到恢复后会自动重新启用。
const QuotaExhaustedReasonPrefix = "quota_exhausted:"

func isQuotaExhaustedDisabled(a *account) bool {
	if a == nil || !a.Disabled {
		return false
	}
	return strings.HasPrefix(a.DisabledReason, QuotaExhaustedReasonPrefix) || strings.Contains(a.DisabledReason, "额度")
}

func quotaExhaustedLocked(a *account) bool {
	if a == nil || a.Quota == nil {
		return false
	}
	if truthy(a.Quota["exhausted"]) {
		return true
	}
	return rawFloat(a.Quota["total"]) > 0 && rawFloat(a.Quota["remaining"]) <= 0
}

// account 是内存态的渠道账号记录。Cookie 只在内存中为明文，落盘一律走 AtRestSeal 信封。
type account struct {
	UID            string
	Name           string
	Cookie         string
	DeviceID       string
	WebID          string
	LocalAppID     string
	Note           string
	ProxySlot      string
	Weight         int
	DisabledModels []string
	Disabled       bool
	DisabledReason string
	CoolUntil      float64
	LastError      string
	ErrorCount     int
	LastUsed       float64
	CreatedAt      float64
	UpdatedAt      float64
	Quota          map[string]any
	QuotaAt        float64
	Checkin        map[string]any
	CheckinAt      float64

	// 运行时状态（不落盘）。
	active        int
	dispatchCount int64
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

func (a *account) effectiveWeight() int {
	return normalizeWeight(a.Weight)
}

func (a *account) isModelDisabled(models ...string) bool {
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

type diskAccount struct {
	UID            string         `json:"uid"`
	Name           string         `json:"name"`
	Cookie         any            `json:"cookie"`
	DeviceID       string         `json:"device_id,omitempty"`
	WebID          string         `json:"web_id,omitempty"`
	LocalAppID     string         `json:"local_app_id,omitempty"`
	Note           string         `json:"note,omitempty"`
	ProxySlot      string         `json:"proxy_slot,omitempty"`
	Weight         int            `json:"weight,omitempty"`
	DisabledModels []string       `json:"disabled_models,omitempty"`
	Disabled       bool           `json:"disabled,omitempty"`
	DisabledReason string         `json:"disabled_reason,omitempty"`
	CoolUntil      float64        `json:"cool_until,omitempty"`
	LastError      string         `json:"last_error,omitempty"`
	ErrorCount     int            `json:"error_count,omitempty"`
	LastUsed       float64        `json:"last_used,omitempty"`
	CreatedAt      float64        `json:"created_at"`
	UpdatedAt      float64        `json:"updated_at"`
	Quota          map[string]any `json:"quota,omitempty"`
	QuotaAt        float64        `json:"quota_at,omitempty"`
	Checkin        map[string]any `json:"checkin,omitempty"`
	CheckinAt      float64        `json:"checkin_at,omitempty"`
}

// Service 是「豆包工作」渠道的服务实例。
type Service struct {
	accountsDir string
	registry    *netx.Registry

	opMu     sync.Mutex // 串行化写操作
	mu       sync.RWMutex
	acnts    map[string]*account
	order    []string
	conv     map[string]string // uid|sessionKey → conversation id（会话复用）
	sessions map[string]string // sessionKey → uid（会话亲和）

	overviewMu       sync.Mutex
	overviewCache    map[string]any
	overviewAt       float64
	overviewInflight bool

	qrMu       sync.Mutex
	qrSessions map[string]*qrSession // 扫码登录会话（内存态，短生命周期）

	imgCacheMu sync.Mutex
	imgCache   map[string]cachedUploadedImage
}

// New 创建一个 channe 服务实例（惰性加载账号）。
func New(accountsDir string, registry *netx.Registry) *Service {
	return &Service{
		accountsDir: accountsDir,
		registry:    registry,
		acnts:       map[string]*account{},
		conv:        map[string]string{},
		sessions:    map[string]string{},
		qrSessions:  map[string]*qrSession{},
	}
}

// AccountsDir 返回账号目录。
func (s *Service) AccountsDir() string { return s.accountsDir }

func (s *Service) channelDir() string { return filepath.Join(s.accountsDir, AccountKind) }

// Config 读取当前配置。
func (s *Service) Config() Config { return LoadConfig(s.accountsDir) }

// proxyURLForSlot 将代理槽 ID 解析为实际代理 URL；若已是带协议的代理 URL 则兼容原样返回。
func (s *Service) proxyURLForSlot(slotID string) string {
	trimmed := strings.TrimSpace(slotID)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") {
		return trimmed
	}
	for _, slot := range core.ProxySlots(s.accountsDir) {
		if slot.ID == trimmed && slot.Enabled && slot.URL != "" {
			return slot.URL
		}
	}
	return ""
}

func (s *Service) ensureLoaded() {
	s.mu.RLock()
	loaded := s.order != nil
	s.mu.RUnlock()
	if loaded {
		return
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.loadLocked()
}

func (s *Service) loadLocked() {
	entries, err := os.ReadDir(s.channelDir())
	if err != nil {
		s.mu.Lock()
		if s.order == nil {
			s.order = []string{}
		}
		s.mu.Unlock()
		return
	}
	key := s.keyLocked(false)
	files := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		files = append(files, filepath.Join(s.channelDir(), e.Name()))
	}
	sort.Strings(files)
	loaded := map[string]*account{}
	order := []string{}
	for _, path := range files {
		raw, err := os.ReadFile(path) //nolint:gosec // G304: path 来自 accounts/doubaowork 目录的 ReadDir 列表（*.json）
		if err != nil {
			continue
		}
		var d diskAccount
		if json.Unmarshal(raw, &d) != nil || strings.TrimSpace(d.UID) == "" {
			continue
		}
		cookie := ""
		if sval, ok := d.Cookie.(string); ok && sval != "" {
			cookie = sval
		} else if d.Cookie != nil {
			if plain, ok, err := core.AtRestDecryptField(key, d.Cookie); err == nil && ok {
				cookie = plain
			}
		}
		if cookie == "" {
			continue
		}
		a := &account{
			UID: d.UID, Name: d.Name, Cookie: cookie, DeviceID: d.DeviceID, WebID: d.WebID,
			LocalAppID: d.LocalAppID, Note: d.Note, ProxySlot: d.ProxySlot,
			Weight: normalizeWeight(d.Weight), DisabledModels: normalizeDisabledModels(d.DisabledModels),
			Disabled: d.Disabled, DisabledReason: d.DisabledReason, CoolUntil: d.CoolUntil,
			LastError: d.LastError, ErrorCount: d.ErrorCount, LastUsed: d.LastUsed,
			CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
			Quota: d.Quota, QuotaAt: d.QuotaAt, Checkin: d.Checkin, CheckinAt: d.CheckinAt,
		}
		if a.Name == "" {
			a.Name = a.UID
		}
		loaded[a.UID] = a
		order = append(order, a.UID)
	}
	sort.SliceStable(order, func(i, j int) bool {
		return loaded[order[i]].CreatedAt < loaded[order[j]].CreatedAt
	})
	s.mu.Lock()
	s.acnts = loaded
	s.order = order
	s.mu.Unlock()
}

// keyLocked 读取或生成账号静态加密密钥（32 字节，hex 存盘 0600）。
func (s *Service) keyLocked(create bool) []byte {
	path := filepath.Join(s.channelDir(), ".key")
	if raw, err := os.ReadFile(path); err == nil { //nolint:gosec // G304: path 是 accounts/doubaowork 下的固定 .key 文件
		if b, err := hex.DecodeString(strings.TrimSpace(string(raw))); err == nil && len(b) == 32 {
			return b
		}
	}
	if !create {
		return nil
	}
	if err := os.MkdirAll(s.channelDir(), 0o700); err != nil {
		return nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil
	}
	_ = atomicWriteFile(path, []byte(hex.EncodeToString(b)+"\n"), 0o600)
	return b
}

func (s *Service) saveLocked(a *account) error {
	if err := os.MkdirAll(s.channelDir(), 0o700); err != nil {
		return err
	}
	key := s.keyLocked(true)
	var cookie any = a.Cookie
	if len(key) == 32 {
		if env, err := core.AtRestSeal(key, []byte(a.Cookie), core.AtRestFrameField); err == nil {
			cookie = env
		}
	}
	d := diskAccount{
		UID: a.UID, Name: a.Name, Cookie: cookie, DeviceID: a.DeviceID, WebID: a.WebID,
		LocalAppID: a.LocalAppID, Note: a.Note, ProxySlot: a.ProxySlot,
		Weight: a.effectiveWeight(), DisabledModels: normalizeDisabledModels(a.DisabledModels),
		Disabled: a.Disabled, DisabledReason: a.DisabledReason, CoolUntil: a.CoolUntil,
		LastError: a.LastError, ErrorCount: a.ErrorCount, LastUsed: a.LastUsed,
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
		Quota: a.Quota, QuotaAt: a.QuotaAt, Checkin: a.Checkin, CheckinAt: a.CheckinAt,
	}
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(filepath.Join(s.channelDir(), safeUID(a.UID)+".json"), append(raw, '\n'), 0o600)
}

// Reload 丢弃内存状态并重新从磁盘加载。
func (s *Service) Reload() {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	s.order = nil
	s.mu.Unlock()
	s.loadLocked()
	s.InvalidateOverview()
}

// Get 返回账号快照。
func (s *Service) Get(uid string) *account {
	s.ensureLoaded()
	s.mu.RLock()
	defer s.mu.RUnlock()
	a := s.acnts[uid]
	if a == nil {
		return nil
	}
	cp := *a
	return &cp
}

// AccountView 是面板展示用的账号视图（永远不含 Cookie 明文）。
func accountView(a *account, now float64) map[string]any {
	state := "ready"
	switch {
	case isQuotaExhaustedDisabled(a) || quotaExhaustedLocked(a):
		state = "exhausted"
	case a.Disabled:
		state = "disabled"
	case a.CoolUntil > now:
		state = "cooling"
	}
	remaining := -1.0
	if a.Quota != nil {
		if v, ok := a.Quota["remaining"]; ok {
			remaining = rawFloat(v)
		}
	}
	view := map[string]any{
		"uid": a.UID, "name": a.Name, "state": state,
		"disabled": a.Disabled, "disabled_reason": a.DisabledReason,
		"cool_until": a.CoolUntil, "last_error": a.LastError, "error_count": a.ErrorCount,
		"last_used": a.LastUsed, "created_at": a.CreatedAt, "updated_at": a.UpdatedAt,
		"has_cookie": a.Cookie != "", "cookie_preview": maskSecret(a.Cookie),
		"device_id": a.DeviceID, "web_id": a.WebID, "local_app_id": a.LocalAppID,
		"note": a.Note, "proxy_slot": a.ProxySlot, "active": a.active,
		"weight": a.effectiveWeight(), "disabled_models": normalizeDisabledModels(a.DisabledModels),
		"quota": a.Quota, "quota_at": a.QuotaAt, "checkin": a.Checkin, "checkin_at": a.CheckinAt,
		"quota_remaining": remaining,
	}
	return view
}

// List 返回账号列表（稳定顺序）。
func (s *Service) List() []map[string]any {
	s.ensureLoaded()
	now := nowFloat()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]map[string]any, 0, len(s.order))
	for _, uid := range s.order {
		if a := s.acnts[uid]; a != nil {
			out = append(out, accountView(a, now))
		}
	}
	return out
}

// RealmStats 返回（账号数，可用数）给 realm 下拉与 health 用。
func (s *Service) RealmStats() (int, int) {
	s.ensureLoaded()
	now := nowFloat()
	s.mu.RLock()
	defer s.mu.RUnlock()
	ready := 0
	for _, a := range s.acnts {
		if !a.Disabled && a.Cookie != "" && a.CoolUntil <= now && !quotaExhaustedLocked(a) {
			ready++
		}
	}
	return len(s.acnts), ready
}

// Stats 返回统计摘要。
func (s *Service) Stats() map[string]int {
	s.ensureLoaded()
	now := nowFloat()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string]int{"total": len(s.acnts), "ready": 0, "disabled": 0, "cooling": 0, "active": 0}
	for _, a := range s.acnts {
		switch {
		case a.Disabled || quotaExhaustedLocked(a):
			out["disabled"]++
		case a.CoolUntil > now:
			out["cooling"]++
		default:
			out["ready"]++
		}
		out["active"] += a.active
	}
	return out
}

// Upsert 新增或更新账号（按 UID 或 Cookie 去重）。
// hasLoginCookie 判断 Cookie 是否带有任一登录态字段（sessionid / sid_tt / ttwid）。
func hasLoginCookie(cookie string) bool {
	for _, key := range []string{"sessionid", "sid_tt", "ttwid"} {
		if cookieValue(cookie, key) != "" {
			return true
		}
	}
	return false
}

// UpdateCookie 热更新已有账号的 Cookie（保持 uid 不变）并清掉错误状态。
func (s *Service) UpdateCookie(uid, cookie string) error {
	cookie = ParseCookieHeader(cookie)
	if cookie == "" {
		return errBadRequestMsg("缺少 Cookie")
	}
	if !hasLoginCookie(cookie) {
		return errBadRequestMsg("Cookie 中缺少登录态字段（sessionid / sid_tt / ttwid）")
	}
	return s.mutate(uid, func(a *account) {
		a.Cookie = cookie
		a.WebID = ""
		a.DeviceID = ""
		a.LocalAppID = localAppIDFromCookie(cookie)
		a.Disabled = false
		a.DisabledReason = ""
		a.CoolUntil = 0
		a.ErrorCount = 0
		a.LastError = ""
		a.UpdatedAt = nowFloat()
	})
}

func (s *Service) Upsert(name, cookie, deviceID, webID, localAppID, note string) (*account, error) {
	cookie = strings.TrimSpace(cookie)
	if cookie == "" {
		return nil, errBadRequestMsg("缺少 Cookie")
	}
	if !hasLoginCookie(cookie) {
		return nil, errBadRequestMsg("Cookie 中缺少登录态字段（sessionid / sid_tt / ttwid）")
	}
	s.ensureLoaded()
	s.opMu.Lock()
	defer s.opMu.Unlock()

	now := nowFloat()
	s.mu.Lock()
	defer s.mu.Unlock()
	var existing *account
	// Cookie 完全一致则视为同一账号。
	for _, a := range s.acnts {
		if a.Cookie == cookie {
			existing = a
			break
		}
	}
	if existing == nil {
		uid := "dw-" + shortHash(cookie+name+randomHex(4))
		existing = &account{UID: uid, Weight: 1, DisabledModels: []string{}, CreatedAt: now}
		s.acnts[uid] = existing
		s.order = append(s.order, uid)
	}
	if strings.TrimSpace(name) != "" {
		existing.Name = strings.TrimSpace(name)
	} else if existing.Name == "" {
		existing.Name = existing.UID
	}
	existing.Cookie = cookie
	if deviceID != "" {
		existing.DeviceID = deviceID
	}
	if webID != "" {
		existing.WebID = webID
	}
	if localAppID != "" {
		existing.LocalAppID = localAppID
	} else if existing.LocalAppID == "" {
		existing.LocalAppID = localAppIDFromCookie(cookie)
	}
	if note != "" {
		existing.Note = note
	}
	existing.Disabled = false
	existing.DisabledReason = ""
	existing.CoolUntil = 0
	existing.ErrorCount = 0
	existing.LastError = ""
	existing.UpdatedAt = now
	if err := s.saveLocked(existing); err != nil {
		return nil, err
	}
	s.InvalidateOverview()
	return existing, nil
}

// Remove 删除一个账号。
func (s *Service) Remove(uid string) error {
	s.ensureLoaded()
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	a, ok := s.acnts[uid]
	if !ok {
		s.mu.Unlock()
		return errNotFound("未找到账号")
	}
	delete(s.acnts, uid)
	for i, id := range s.order {
		if id == uid {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
	if err := os.Remove(filepath.Join(s.channelDir(), safeUID(a.UID)+".json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	s.InvalidateOverview()
	return nil
}

// Enable 重新启用账号。
func (s *Service) Enable(uid string) error {
	return s.mutate(uid, func(a *account) {
		a.Disabled = false
		a.DisabledReason = ""
		a.CoolUntil = 0
		a.ErrorCount = 0
		a.LastError = ""
		a.UpdatedAt = nowFloat()
	})
}

// Disable 停用账号。
func (s *Service) Disable(uid, reason string) error {
	return s.mutate(uid, func(a *account) {
		a.Disabled = true
		if strings.TrimSpace(reason) == "" {
			reason = "手动停用"
		}
		a.DisabledReason = reason
		a.UpdatedAt = nowFloat()
	})
}

// ClearCooldown 清除冷却。
func (s *Service) ClearCooldown(uid string) error {
	return s.mutate(uid, func(a *account) {
		a.CoolUntil = 0
		a.ErrorCount = 0
		a.LastError = ""
		a.UpdatedAt = nowFloat()
	})
}

// SetNote 修改备注。
func (s *Service) SetNote(uid, note string) error {
	return s.mutate(uid, func(a *account) {
		a.Note = note
		a.UpdatedAt = nowFloat()
	})
}

// SetProxySlot 修改账号的代理槽（空串表示直连）。
func (s *Service) SetProxySlot(uid, slot string) error {
	return s.mutate(uid, func(a *account) {
		a.ProxySlot = slot
		a.UpdatedAt = nowFloat()
	})
}

// SetWeight 修改账号调度权重（1..100）。
func (s *Service) SetWeight(uid string, weight int) (int, error) {
	w := normalizeWeight(weight)
	err := s.mutate(uid, func(a *account) {
		a.Weight = w
		a.UpdatedAt = nowFloat()
	})
	return w, err
}

// SetDisabledModels 修改该账号禁用的模型列表。
func (s *Service) SetDisabledModels(uid string, models []string) ([]string, error) {
	list := normalizeDisabledModels(models)
	err := s.mutate(uid, func(a *account) {
		a.DisabledModels = list
		a.UpdatedAt = nowFloat()
	})
	return list, err
}

func (s *Service) mutate(uid string, f func(a *account)) error {
	s.ensureLoaded()
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	a, ok := s.acnts[uid]
	if !ok {
		s.mu.Unlock()
		return errNotFound("未找到账号")
	}
	f(a)
	err := s.saveLocked(a)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.InvalidateOverview()
	return nil
}

// localAppIDFromCookie 从 Cookie 里的 aid 推断客户端类型（497858 为网页版）。
func localAppIDFromCookie(cookie string) string {
	for _, part := range strings.Split(cookie, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && kv[0] == "aid" {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

// ParseCookieHeader 把浏览器复制出来的 Cookie 头规范化：去掉换行与多余空白。
func ParseCookieHeader(raw string) string {
	raw = strings.ReplaceAll(raw, "\r", "")
	parts := strings.Split(raw, "\n")
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		p = strings.TrimPrefix(p, "Cookie:")
		p = strings.TrimPrefix(p, "cookie:")
		p = strings.TrimSpace(p)
		p = strings.TrimSuffix(p, ";")
		kept = append(kept, p)
	}
	return strings.Join(kept, "; ")
}

// cookieValue 从 Cookie 串里取一个键的值。
func cookieValue(cookie, key string) string {
	for _, part := range strings.Split(cookie, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && kv[0] == key {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

// nowUnix 返回 time.Now().Unix()。
func nowUnix() int64 { return time.Now().Unix() }
