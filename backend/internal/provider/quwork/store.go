package quwork

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// Account 是一个 QuWork 账号（凭证 + 运行时状态）。
type Account struct {
	UID         string
	Nickname    string
	Username    string
	Phone       string
	APIKey      string
	AccessToken string
	ExpiresAt   float64
	Source      string
	UpdatedAt   float64

	Disabled       bool
	DisabledReason string
	Note           string
	ProxySlot      string
	Proxy          string
	TasksEnabled   bool
	Weight         int
	DisabledModels []string
	CoolUntil      float64
	LastError      string
	ErrorCount     int

	ActiveConcurrent int
	DispatchCount    int64
	LRUSeq           int64

	Credits          map[string]any
	CreditsFetchedAt float64
	Checkin          map[string]any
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

func (a *Account) isModelDisabled(model string) bool {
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

func (a *Account) tokenExpired(now float64) bool {
	if a.AccessToken == "" || a.ExpiresAt <= 0 {
		return false
	}
	return a.ExpiresAt <= now
}

// QuotaExhaustedReasonPrefix 标识因可用积分归 0 自动停用的 QuWork 账号。
// 这类账号不参与推理调度，但仍允许参与签到与积分刷新，积分恢复后自动重新启用。
const QuotaExhaustedReasonPrefix = "quota_exhausted:"

func isQuotaExhaustedDisabled(a *Account) bool {
	return a != nil && a.Disabled && strings.HasPrefix(a.DisabledReason, QuotaExhaustedReasonPrefix)
}

func isQuotaExhausted(a *Account) bool {
	if a == nil {
		return false
	}
	rem, ok := a.balanceRemain()
	return ok && rem <= 0
}

func (a *Account) cooling(now float64) bool { return a.CoolUntil > now }

func (a *Account) balanceRemain() (float64, bool) {
	if a.Credits == nil {
		return 0, false
	}
	v, ok := a.Credits["remain"]
	if !ok || v == nil {
		return 0, false
	}
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%g", &f); err == nil {
			return f, true
		}
	}
	return 0, false
}

func copyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// public 按当前规范QuWorkAccount.public。
func (a *Account) public(maxConcurrent int, now float64) map[string]any {
	cooling := a.cooling(now)
	expired := a.tokenExpired(now)
	reason := ""
	switch {
	case a.Disabled:
		reason = a.DisabledReason
		if reason == "" {
			reason = "已停用"
		}
	case expired:
		reason = "Token 已过期，请重新抓取"
	case cooling:
		left := int(a.CoolUntil - now)
		if left < 1 {
			left = 1
		}
		reason = fmt.Sprintf("冷却 %ds", left)
		if a.LastError != "" {
			reason += "：" + truncateRunes(a.LastError, 60)
		}
	}
	return map[string]any{
		"uid":               a.UID,
		"nickname":          a.Nickname,
		"username":          a.Username,
		"phone":             a.Phone,
		"source":            a.Source,
		"api_key_masked":    maskSecret(a.APIKey),
		"has_access_token":  a.AccessToken != "",
		"disabled":          a.Disabled,
		"cooling":           cooling,
		"expired":           expired,
		"reason":            reason,
		"note":              a.Note,
		"proxy_slot":        a.ProxySlot,
		"tasks_enabled":     a.TasksEnabled,
		"weight":            a.effectiveWeight(),
		"disabled_models":   normalizeDisabledModels(a.DisabledModels),
		"expires_at":        formatISO(a.ExpiresAt),
		"token_remaining":   formatRemaining(a.ExpiresAt, now),
		"credits":           copyMap(a.Credits),
		"active_concurrent": a.ActiveConcurrent,
		"max_concurrent":    maxConcurrent,
		"checkin":           copyMap(a.Checkin),
	}
}

// authMap 返回写入账号文件的凭证字段（与 Python save_auth 的 auth dict 一致）。
func (a *Account) authMap() map[string]any {
	return map[string]any{
		"uid":          a.UID,
		"nickname":     a.Nickname,
		"username":     a.Username,
		"phone":        a.Phone,
		"api_key":      a.APIKey,
		"access_token": a.AccessToken,
		"expires_at":   a.ExpiresAt,
		"source":       a.Source,
		"updated_at":   a.UpdatedAt,
	}
}

// AuthData 是待写入账号文件的凭证集合。
type AuthData struct {
	UID         string
	Nickname    string
	Username    string
	Phone       string
	APIKey      string
	AccessToken string
	ExpiresAt   float64
	Source      string
	UpdatedAt   float64
}

func (d AuthData) toMap() map[string]any {
	return map[string]any{
		"uid":          d.UID,
		"nickname":     d.Nickname,
		"username":     d.Username,
		"phone":        d.Phone,
		"api_key":      d.APIKey,
		"access_token": d.AccessToken,
		"expires_at":   d.ExpiresAt,
		"source":       d.Source,
		"updated_at":   d.UpdatedAt,
	}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func mapStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s := strings.TrimSpace(str(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

// BuildAuthFromSession 按当前规范build_auth_from_session。
func BuildAuthFromSession(apiKey string, session map[string]any, source, fallbackLabel, fallbackUID string) AuthData {
	if session == nil {
		session = map[string]any{}
	}
	user, _ := session["user"].(map[string]any)
	if user == nil {
		user = map[string]any{}
	}
	accessToken := mapStr(session, "accessToken", "access_token")
	expiresAt := normalizeExpiresAt(rawFloat(session["expiresAt"]), accessToken)
	if v, ok := session["expiresAt"]; !ok || v == nil {
		expiresAt = normalizeExpiresAt(rawFloat(session["expires_at"]), accessToken)
	}
	rawUID := mapStr(user, "id", "uid")
	if rawUID == "" {
		rawUID = strings.TrimSpace(fallbackUID)
	}
	if rawUID == "" {
		// 登录态 token 是 JWT，user_id 就在载荷里；用它当 uid 才能与旧账号（数字 uid）对齐，
		// 否则同一用户会被当成新账号重复入池。
		rawUID = jwtUserID(accessToken)
	}
	if rawUID == "" {
		seed := firstNonEmptyStr(accessToken, apiKey)
		if seed == "" {
			seed = fmt.Sprintf("%f", nowFloat())
		}
		rawUID = "qw-" + sha256Hex(seed)[:12]
	}
	nickname := strings.TrimSpace(firstNonEmptyStr(
		fallbackLabel,
		str(user["display_name"]),
		str(user["nickname"]),
		str(user["username"]),
		str(user["phone"]),
		rawUID,
	))
	return AuthData{
		UID:         rawUID,
		Nickname:    nickname,
		Username:    strings.TrimSpace(str(user["username"])),
		Phone:       strings.TrimSpace(str(user["phone"])),
		APIKey:      NormalizeAPIKey(apiKey),
		AccessToken: accessToken,
		ExpiresAt:   expiresAt,
		Source:      source,
		UpdatedAt:   float64(time.Now().Unix()),
	}
}

// NormalizeAPIKey 统一 sk- 前缀：上游 /api/token 返回裸 key，桌面端会话里带 sk- 前缀，
// 两种来源必须归一化，否则同一账号会被当作两个账号，且裸 key 转发会被上游拒绝。
func NormalizeAPIKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" || strings.HasPrefix(key, "sk-") {
		return key
	}
	return "sk-" + key
}

// jwtUserID 从 JWT 载荷里取 user_id / username 作为账号 uid（解析失败返回空串）。
func jwtUserID(token string) string {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	for _, k := range []string{"user_id", "userID", "uid"} {
		v, ok := claims[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			if id := strings.TrimSpace(t); id != "" && id != "0" {
				return id
			}
		case float64:
			if t > 0 {
				return strconv.FormatFloat(t, 'f', -1, 64)
			}
		case json.Number:
			if id := t.String(); id != "" && id != "0" {
				return id
			}
		}
	}
	return strings.TrimSpace(mapStr(claims, "username"))
}

// Service 是 QuWork 通道的门面：账号池、模型/额度缓存、管理操作与推理转发。
type Service struct {
	accountsDir string
	registry    *netx.Registry

	mu         sync.Mutex
	accounts   []*Account
	byUID      map[string]*Account
	loaded     bool
	lruCounter int64
	sessions   map[string]string
	// maxConcurrent 是配置并发的内存缓存，供 Candidates 在热路径上免读配置文件。
	maxConcurrent int

	modelsMu      sync.Mutex
	modelsEntries []map[string]any
	modelsAt      float64
	modelsStale   bool

	healthMu    sync.Mutex
	healthAt    float64
	healthCache map[string]any

	overviewMu    sync.Mutex
	overviewAt    float64
	overviewCache map[string]any

	autoMu sync.Mutex
	autoAt float64

	// qrMu/qrSessions 保存进行中的微信扫码授权会话（id = 微信 uuid）。
	qrMu       sync.Mutex
	qrSessions map[string]*qrSession

	// nowFn 仅供测试替换。
	nowFn func() time.Time
}

// New 创建 Service（账号池按需懒加载）。
func New(accountsDir string, registry *netx.Registry) *Service {
	if registry == nil {
		registry = netx.NewRegistry()
	}
	return &Service{
		accountsDir: accountsDir,
		registry:    registry,
		byUID:       map[string]*Account{},
		sessions:    map[string]string{},
		nowFn:       time.Now,
	}
}

// AccountsDir 返回账号目录。
func (s *Service) AccountsDir() string { return s.accountsDir }

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// Config 读取当前 settings.json 的 quwork 段。
func (s *Service) Config() Config { return LoadConfig(s.accountsDir) }

func (s *Service) storeDir() string { return filepath.Join(s.accountsDir, "quwork") }

func (s *Service) accountFile(uid string) string {
	return filepath.Join(s.storeDir(), "quwork-"+safeUID(uid)+".json")
}

func (s *Service) stateFile() string { return filepath.Join(s.storeDir(), "state.json") }

// Reload 丢弃内存状态并从磁盘重新加载（例如 当前版本写入新账号后）。
func (s *Service) Reload() {
	s.mu.Lock()
	s.loaded = false
	s.accounts = nil
	s.byUID = map[string]*Account{}
	s.mu.Unlock()
	s.ensureLoaded()
}

func (s *Service) ensureLoaded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loaded {
		s.loadLocked()
	}
}

func (s *Service) loadLocked() {
	s.loaded = true
	if cfg := LoadConfig(s.accountsDir); cfg.MaxConcurrent > 0 {
		s.maxConcurrent = cfg.MaxConcurrent
	}
	s.accounts = nil
	s.byUID = map[string]*Account{}
	stateAccounts := map[string]any{}
	if raw, err := os.ReadFile(s.stateFile()); err == nil {
		var root map[string]any
		if json.Unmarshal(raw, &root) == nil {
			if m, ok := root["accounts"].(map[string]any); ok {
				stateAccounts = m
			}
		}
	}
	entries, err := os.ReadDir(s.storeDir())
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		if !strings.HasPrefix(name, "quwork-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.storeDir(), name)) //nolint:gosec // G304: name 来自 accounts/quwork 目录的 ReadDir 列表（quwork-*.json）
		if err != nil {
			continue
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		uid := strings.TrimSpace(str(m["uid"]))
		if uid == "" {
			continue
		}
		if _, dup := s.byUID[uid]; dup {
			continue
		}
		acct := &Account{
			UID:            uid,
			Nickname:       firstNonEmptyStr(str(m["nickname"]), uid),
			Username:       str(m["username"]),
			Phone:          str(m["phone"]),
			APIKey:         strings.TrimSpace(str(m["api_key"])),
			AccessToken:    strings.TrimSpace(str(m["access_token"])),
			Source:         firstNonEmptyStr(str(m["source"]), "manual"),
			UpdatedAt:      rawFloat(m["updated_at"]),
			TasksEnabled:   true,
			Weight:         1,
			DisabledModels: []string{},
		}
		acct.ExpiresAt = normalizeExpiresAt(rawFloat(m["expires_at"]), acct.AccessToken)
		if st, ok := stateAccounts[uid].(map[string]any); ok {
			acct.Disabled = truthy(st["disabled"])
			acct.DisabledReason = str(st["disabled_reason"])
			acct.Note = str(st["note"])
			acct.ProxySlot = str(st["proxy_slot"])
			if v, present := st["tasks_enabled"]; present {
				acct.TasksEnabled = truthy(v)
			}
			acct.Weight = normalizeWeight(int(rawFloat(st["weight"])))
			acct.DisabledModels = parseDisabledModelsAny(st["disabled_models"])
			if ck, ok := st["checkin"].(map[string]any); ok {
				acct.Checkin = copyMap(ck)
			}
			if cr, ok := st["credits"].(map[string]any); ok {
				acct.Credits = copyMap(cr)
				acct.CreditsFetchedAt = rawFloat(cr["fetched_at"])
			}
		}
		s.accounts = append(s.accounts, acct)
		s.byUID[uid] = acct
	}
	s.applyProxySlotsLocked()
}

func (s *Service) applyProxySlotsLocked() {
	slots := core.ProxySlots(s.accountsDir)
	byID := map[string]core.ProxySlot{}
	for _, sl := range slots {
		if sl.ID != "" {
			byID[sl.ID] = sl
		}
	}
	for _, acct := range s.accounts {
		sl, ok := byID[acct.ProxySlot]
		if acct.ProxySlot != "" && ok && sl.Enabled && strings.TrimSpace(sl.URL) != "" {
			acct.Proxy = strings.TrimSpace(sl.URL)
		} else {
			acct.Proxy = ""
		}
	}
}

// ApplyProxySlots 重新按 settings.proxy_slots 绑定出口代理。
func (s *Service) ApplyProxySlots() {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applyProxySlotsLocked()
}

// DropMissingBindings 清理已删除代理槽的绑定（按当前规范drop_missing_bindings）。
func (s *Service) DropMissingBindings(slots []core.ProxySlot) int {
	s.ensureLoaded()
	valid := map[string]bool{}
	for _, sl := range slots {
		if sl.ID != "" {
			valid[sl.ID] = true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dropped := 0
	for _, acct := range s.accounts {
		if acct.ProxySlot != "" && !valid[acct.ProxySlot] {
			acct.ProxySlot = ""
			acct.Proxy = ""
			dropped++
		}
	}
	if dropped > 0 {
		_ = s.saveStateLocked()
	}
	byID := map[string]core.ProxySlot{}
	for _, sl := range slots {
		if sl.ID != "" {
			byID[sl.ID] = sl
		}
	}
	for _, acct := range s.accounts {
		sl, ok := byID[acct.ProxySlot]
		if acct.ProxySlot != "" && ok && sl.Enabled && strings.TrimSpace(sl.URL) != "" {
			acct.Proxy = strings.TrimSpace(sl.URL)
		} else {
			acct.Proxy = ""
		}
	}
	return dropped
}

func (s *Service) saveStateLocked() error {
	accounts := map[string]any{}
	for _, acct := range s.accounts {
		accounts[acct.UID] = map[string]any{
			"disabled":        acct.Disabled,
			"disabled_reason": acct.DisabledReason,
			"note":            acct.Note,
			"proxy_slot":      acct.ProxySlot,
			"tasks_enabled":   acct.TasksEnabled,
			"weight":          acct.effectiveWeight(),
			"disabled_models": normalizeDisabledModels(acct.DisabledModels),
			"checkin":         acct.Checkin,
			"credits":         acct.Credits,
		}
	}
	state := map[string]any{
		"accounts":   accounts,
		"updated_at": time.Now().Unix(),
	}
	return atomicWriteJSON(s.stateFile(), state)
}

// identityUIDLocked 按「同一用户」的判断找出已存在账号的 uid（找不到返回空串）。
// 判据依次为：已含该 uid、API Key 相同、手机号/用户名互相命中。
func (s *Service) identityUIDLocked(auth AuthData) string {
	if s.byUID[auth.UID] != nil {
		return auth.UID
	}
	key := NormalizeAPIKey(auth.APIKey)
	phone := strings.TrimSpace(auth.Phone)
	username := strings.TrimSpace(auth.Username)
	for _, a := range s.accounts {
		if key != "" && NormalizeAPIKey(a.APIKey) == key {
			return a.UID
		}
		if phone != "" && (a.Phone == phone || a.Username == phone) {
			return a.UID
		}
		if username != "" && (a.Username == username || a.Phone == username) {
			return a.UID
		}
	}
	return ""
}

// upsertLocked 写入账号文件并合并运行时状态；调用方需持有 s.mu。
func (s *Service) upsertLocked(auth AuthData, note *string) (*Account, bool, error) {
	auth.UID = strings.TrimSpace(auth.UID)
	auth.APIKey = NormalizeAPIKey(auth.APIKey)
	if auth.UID == "" {
		return nil, false, errBadRequest("账号缺少 uid")
	}
	// 同一用户可能从不同入口进来（桌面抓取 / 扫码授权 / 手工粘贴），uid 形式不同但身份相同。
	// 命中已有账号时复用它的 uid，并清掉本次入口生成的临时账号，避免重复入池。
	if uid := s.identityUIDLocked(auth); uid != "" && uid != auth.UID {
		stale := auth.UID
		_ = os.Remove(s.accountFile(stale))
		if old := s.byUID[stale]; old != nil {
			delete(s.byUID, stale)
			kept := make([]*Account, 0, len(s.accounts))
			for _, a := range s.accounts {
				if a.UID != stale {
					kept = append(kept, a)
				}
			}
			s.accounts = kept
		}
		auth.UID = uid
	}
	if err := atomicWriteJSON(s.accountFile(auth.UID), auth.toMap()); err != nil {
		return nil, false, err
	}
	existing := s.byUID[auth.UID]
	created := existing == nil
	var acct *Account
	if existing != nil {
		acct = existing
		if auth.Nickname != "" {
			acct.Nickname = auth.Nickname
		}
		if acct.Nickname == "" {
			acct.Nickname = acct.UID
		}
		acct.Username = auth.Username
		acct.Phone = auth.Phone
		acct.APIKey = strings.TrimSpace(auth.APIKey)
		acct.AccessToken = strings.TrimSpace(auth.AccessToken)
		acct.ExpiresAt = normalizeExpiresAt(auth.ExpiresAt, acct.AccessToken)
		if auth.Source != "" {
			acct.Source = auth.Source
		}
		if auth.UpdatedAt > 0 {
			acct.UpdatedAt = auth.UpdatedAt
		} else {
			acct.UpdatedAt = float64(time.Now().Unix())
		}
		acct.Disabled = false
		acct.DisabledReason = ""
		acct.CoolUntil = 0
		acct.LastError = ""
		acct.ErrorCount = 0
	} else {
		acct = &Account{
			UID:            auth.UID,
			Nickname:       firstNonEmptyStr(auth.Nickname, auth.UID),
			Username:       auth.Username,
			Phone:          auth.Phone,
			APIKey:         strings.TrimSpace(auth.APIKey),
			AccessToken:    strings.TrimSpace(auth.AccessToken),
			ExpiresAt:      normalizeExpiresAt(auth.ExpiresAt, auth.AccessToken),
			Source:         firstNonEmptyStr(auth.Source, "manual"),
			UpdatedAt:      auth.UpdatedAt,
			TasksEnabled:   true,
			Weight:         1,
			DisabledModels: []string{},
		}
		s.accounts = append(s.accounts, acct)
		s.byUID[auth.UID] = acct
	}
	if note != nil {
		acct.Note = *note
	}
	if err := s.saveStateLocked(); err != nil {
		return nil, created, err
	}
	return acct, created, nil
}

// Upsert 公开的 upsert（用于 capture / import / add）。
func (s *Service) Upsert(auth AuthData, note *string) (*Account, bool, error) {
	s.ensureLoaded()
	s.mu.Lock()
	acct, created, err := s.upsertLocked(auth, note)
	s.mu.Unlock()
	if err != nil {
		return nil, created, err
	}
	s.ApplyProxySlots()
	return acct, created, nil
}

// Get 按 uid 取账号（不存在返回 nil）。
func (s *Service) Get(uid string) *Account {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byUID[strings.TrimSpace(uid)]
}

// Remove 删除账号（按当前规范pool.remove）。
func (s *Service) Remove(uid string) (map[string]any, error) {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	uid = strings.TrimSpace(uid)
	acct := s.byUID[uid]
	if acct == nil {
		return nil, errNotFound("账号不存在：" + uid)
	}
	delete(s.byUID, uid)
	kept := make([]*Account, 0, len(s.accounts))
	for _, a := range s.accounts {
		if a.UID != uid {
			kept = append(kept, a)
		}
	}
	s.accounts = kept
	for k, v := range s.sessions {
		if v == uid {
			delete(s.sessions, k)
		}
	}
	_ = os.Remove(s.accountFile(uid))
	_ = s.saveStateLocked()
	return map[string]any{"ok": true, "uid": acct.UID, "message": "已删除账号 " + acct.Nickname}, nil
}

func (s *Service) acquireLocked(acct *Account, maxConcurrent int) bool {
	if acct.ActiveConcurrent >= maxConcurrent {
		return false
	}
	acct.ActiveConcurrent++
	acct.DispatchCount++
	s.lruCounter++
	acct.LRUSeq = s.lruCounter
	return true
}

func (s *Service) release(acct *Account) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if acct.ActiveConcurrent > 0 {
		acct.ActiveConcurrent--
	}
}

func (s *Service) bindSessionLocked(sessionKey, uid string) {
	if sessionKey == "" || uid == "" {
		return
	}
	if len(s.sessions) > 500 {
		s.sessions = map[string]string{}
	}
	s.sessions[sessionKey] = uid
}

func (s *Service) noteSuccess(uid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if acct := s.byUID[uid]; acct != nil {
		acct.ErrorCount = 0
		acct.LastError = ""
		acct.CoolUntil = 0
	}
}

func (s *Service) noteError(uid, message string, terminal, soft bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.byUID[uid]
	if acct == nil {
		return
	}
	acct.LastError = truncateRunes(message, 200)
	acct.ErrorCount++
	if terminal {
		acct.Disabled = true
		if acct.LastError != "" {
			acct.DisabledReason = acct.LastError
		} else {
			acct.DisabledReason = "凭据失效"
		}
		_ = s.saveStateLocked()
		return
	}
	acct.CoolUntil = nowFloat() + softCooldownSeconds
}

func (s *Service) markQuotaExhaustedLocked(acct *Account, msg string) {
	if acct == nil {
		return
	}
	detail := strings.TrimSpace(msg)
	if detail == "" {
		detail = "可用积分已归 0"
	}
	reason := QuotaExhaustedReasonPrefix + " " + truncateRunes(detail, 180)
	acct.Disabled = true
	acct.DisabledReason = reason
	acct.LastError = reason
	acct.CoolUntil = 0
	acct.ErrorCount = 0
	if acct.Credits == nil {
		acct.Credits = map[string]any{"remain": 0.0, "unit": "points"}
	} else {
		acct.Credits["remain"] = 0.0
	}
	_ = s.saveStateLocked()
}

func (s *Service) noteQuotaExhausted(uid, msg string) {
	s.mu.Lock()
	acct := s.byUID[uid]
	if acct != nil {
		s.markQuotaExhaustedLocked(acct, msg)
	}
	s.mu.Unlock()
	s.InvalidateOverview()
}

func (s *Service) reconcileCreditsLocked(acct *Account) {
	if acct == nil {
		return
	}
	rem, ok := acct.balanceRemain()
	if !ok {
		return
	}
	if rem <= 0 {
		if !acct.Disabled {
			s.markQuotaExhaustedLocked(acct, "可用积分已归 0")
		}
		return
	}
	if isQuotaExhaustedDisabled(acct) {
		acct.Disabled = false
		acct.DisabledReason = ""
		acct.LastError = ""
		acct.CoolUntil = 0
		acct.ErrorCount = 0
	}
}

// pickLocked 挑选健康、非冷却、未禁用目标模型、有可用积分且并发未满的账号。
func (s *Service) pickLocked(model, sessionKey string, exclude map[string]bool, allowed map[string]bool, maxConcurrent int, now float64) *Account {
	poolSlice := make([]*Account, 0, len(s.accounts))
	for _, acct := range s.accounts {
		if exclude[acct.UID] {
			continue
		}
		if allowed != nil && !allowed[acct.UID] {
			continue
		}
		if acct.Disabled || acct.APIKey == "" || acct.CoolUntil > now || isQuotaExhausted(acct) {
			continue
		}
		if acct.isModelDisabled(model) {
			continue
		}
		if acct.ActiveConcurrent >= maxConcurrent {
			continue
		}
		poolSlice = append(poolSlice, acct)
	}
	if len(poolSlice) == 0 {
		return nil
	}
	if sessionKey != "" {
		if bound := s.sessions[sessionKey]; bound != "" {
			for _, acct := range poolSlice {
				if acct.UID == bound {
					return acct
				}
			}
		}
	}
	sort.SliceStable(poolSlice, func(i, j int) bool {
		wi := float64(poolSlice[i].effectiveWeight())
		wj := float64(poolSlice[j].effectiveWeight())
		li := float64(poolSlice[i].ActiveConcurrent) / wi
		lj := float64(poolSlice[j].ActiveConcurrent) / wj
		if li != lj {
			return li < lj
		}
		di := float64(poolSlice[i].DispatchCount) / wi
		dj := float64(poolSlice[j].DispatchCount) / wj
		if di != dj {
			return di < dj
		}
		ti, bi := balanceSortKey(poolSlice[i])
		tj, bj := balanceSortKey(poolSlice[j])
		if ti != tj {
			return ti < tj
		}
		if bi != bj {
			return bi < bj
		}
		return poolSlice[i].LRUSeq < poolSlice[j].LRUSeq
	})
	return poolSlice[0]
}

func balanceSortKey(a *Account) (int, float64) {
	rem, ok := a.balanceRemain()
	if ok && rem > 0 {
		return 0, -rem
	}
	if !ok {
		return 1, 0
	}
	return 2, -rem
}

// Stats 返回账号统计（按当前规范pool.stats）。
func (s *Service) Stats() map[string]int {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := nowFloat()
	out := map[string]int{"total": len(s.accounts), "healthy": 0, "cooling": 0, "disabled": 0, "expired": 0}
	for _, a := range s.accounts {
		expired := a.tokenExpired(now)
		if a.Disabled {
			out["disabled"]++
		}
		if !a.Disabled && expired {
			out["expired"]++
		}
		if !a.Disabled && !expired && a.CoolUntil > now {
			out["cooling"]++
		}
		if !a.Disabled && a.APIKey != "" && a.CoolUntil <= now {
			out["healthy"]++
		}
	}
	return out
}

// List 返回账号公开视图。
func (s *Service) List() []map[string]any {
	s.ensureLoaded()
	cfg := s.Config()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := nowFloat()
	out := make([]map[string]any, 0, len(s.accounts))
	for _, a := range s.accounts {
		out = append(out, a.public(cfg.MaxConcurrent, now))
	}
	return out
}

// RealmStats 供 /health 汇聚：总账号数与可用（未停用、有 Key、不在冷却）账号数。
func (s *Service) RealmStats() (accounts, ready int) {
	s.ensureLoaded()
	cfg := s.Config()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := nowFloat()
	accounts = len(s.accounts)
	for _, a := range s.accounts {
		if a.Disabled || a.APIKey == "" || a.CoolUntil > now || isQuotaExhausted(a) || a.ActiveConcurrent >= cfg.MaxConcurrent {
			continue
		}
		ready++
	}
	return accounts, ready
}

// maxConcurrentFor 返回配置的并发上限。
func (s *Service) maxConcurrentFor(cfg Config) int {
	if cfg.MaxConcurrent < 1 {
		return 1
	}
	return cfg.MaxConcurrent
}
