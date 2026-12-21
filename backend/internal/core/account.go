package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// 账号池磁盘文件名中不参与账号扫描的保留文件。按当前规范
// accounts.NON_ACCOUNT_FILES 保持一致，M3/M4 新增的 model_windows.json、
// quota_scan.json 也在此列。
var NonAccountFiles = map[string]bool{
	"settings.json":          true,
	"active_realm.json":      true,
	"model.json":             true,
	"model_windows.json":     true,
	"quota_scan.json":        true,
	"integration-state.json": true,
}

// RuntimeOnlyFields 是只存在于内存、绝不落盘的账号字段：它们是「上一次上游
// 回答的痕迹」，不是凭证的一部分，写进磁盘只会在重启后变成过期状态。
var RuntimeOnlyFields = []string{"lastError", "cooldownUntil"}

// 账号字段名。落盘格式必须按当前规范双向互通，所以这些字符串不能改。
const (
	FieldUID            = "uid"
	FieldRealm          = "realm"
	FieldNickname       = "nickname"
	FieldSource         = "source"
	FieldProduct        = "product"
	FieldEnabled        = "enabled"
	FieldDisabledReason = "disabledReason"
	FieldTasksEnabled   = "tasksEnabled"
	FieldAccessToken    = "accessToken"
	FieldRefreshToken   = "refreshToken"
	FieldExpiresAt      = "expiresAt"
	FieldWeight         = "weight"
	FieldNote           = "note"
	FieldGroup          = "group"
	FieldProxy          = "proxy"
	FieldProxySlot      = "proxySlot"
	FieldDisabled       = "disabledModels"
	FieldCredits        = "credits"
	FieldTier           = "tier"
	FieldModelCaps      = "modelCaps"
	FieldRestricted     = "restrictedUntil"
	FieldLastCheckin    = "lastCheckin"
	FieldDailyChat      = "lastDailyChat"
	FieldActivity       = "lastActivityReport"
)

// 账号来源与产品族取值，按当前规范一致。
const (
	SourceOAuth  = "oauth"
	SourceAPIKey = "api-key"

	ProductDesktop = "workbuddy"
	ProductVSCode  = "vscode"
	ProductCLI     = "cli"

	// RealmAPIKey 是静态 API Key 账号固定归属的 realm。
	RealmAPIKey = "cn"

	// QuotaExhaustedReasonPrefix 标记「因可用积分归 0 而自动停用」的账号，刷新积分恢复后会自动重新启用。
	QuotaExhaustedReasonPrefix = "quota_exhausted:"
)

// Account 是账号池中的一个账号。
//
// 已知字段用强类型表达，便于调度判断；未识别的扩展字段保留在 extra 里原样
// 写回，保证按当前规范（以及未来版本）写出的文件双向兼容，不会因为 Go 侧
// 不认识某个字段就把它抹掉。
type Account struct {
	UID            string
	Realm          string
	Nickname       string
	Source         string
	Product        string
	Enabled        bool
	DisabledReason string
	TasksEnabled   bool
	AccessToken    string
	RefreshToken   string
	ExpiresAt      int64 // unix 秒；0 表示无过期（静态 API Key）
	Weight         int   // 1–100，1 表示不干预调度
	Note           string
	Group          string
	Proxy          string
	ProxySlot      string
	DisabledModels []string
	// Credits 是上游返回的额度字典（remain/used/size/packages/updated_at…），
	// 原样透传；旧数据里也可能是数字，因此用 any 承接而不做类型假设。
	Credits any
	// Tier 同理：Python 侧是 dict（paid/package/trial/checked_at…），老数据可能为空串。
	Tier any

	// RestrictedUntil 是风控封禁截止时间（unix 秒），必须持久化。
	RestrictedUntil int64

	LastCheckin        string
	LastDailyChat      string
	LastActivityReport string

	// ModelCaps 是免费模型的额度标记表，原样透传。
	ModelCaps map[string]json.RawMessage

	extra map[string]json.RawMessage

	// 以下字段只在内存中存在（RuntimeOnlyFields）。
	lastError string
	cooldowns map[string]int64 // 模型 -> 冷却截止 unix 秒

	// verified 表示账号最近一次探测成功过；未验证账号的软限流退避更短更快。
	verified bool

	// 积分临期视图：由 M3 的 credits 解析填充，只影响调度、不落盘。
	expiringWindowDays    int
	soonestExpiringDays   float64
	soonestExpiringKnown  bool
	soonestExpiringRemain float64
	soonestRemainKnown    bool

	// 文件来源，便于回写时定位。
	path string
}

// LastError 返回最近一次上游错误的标签（仅内存）。
func (a *Account) LastError() string { return a.lastError }

// SetLastError 记录最近一次上游错误标签，不落盘。
func (a *Account) SetLastError(msg string) { a.lastError = msg }

// SetCooldown 为某个模型设置冷却截止时间（仅内存）。model 为空表示整账号。
func (a *Account) SetCooldown(model string, until time.Time) {
	if a.cooldowns == nil {
		a.cooldowns = make(map[string]int64)
	}
	a.cooldowns[strings.ToLower(strings.TrimSpace(model))] = until.Unix()
}

// ClearCooldowns 清空所有模型冷却。
func (a *Account) ClearCooldowns() { a.cooldowns = nil }

// IsAPIKey 判断该账号是否为静态 API Key 账号（ck_/pt_ 前缀、不走 OAuth）。
func (a *Account) IsAPIKey() bool { return a.Source == SourceAPIKey }

// Verified 返回账号是否已通过一次成功探测。
func (a *Account) Verified() bool { return a.verified }

// SetVerified 记录账号的探测结论。
func (a *Account) SetVerified(ok bool) { a.verified = ok }

// HasStaticKey 判断访问令牌是否为静态 API Key。
func (a *Account) HasStaticKey() bool {
	return strings.HasPrefix(a.AccessToken, "ck_") || strings.HasPrefix(a.AccessToken, "pt_")
}

// NewAPIKeyAccount 构造一个静态 API Key 账号。按当前契约：realm 固定 cn、
// source 为 api-key、expiresAt 为 0（无过期）、不参与 OAuth 刷新。
func NewAPIKeyAccount(uid, key, nickname string) *Account {
	if uid == "" {
		uid = "apikey-" + uuid.NewString()
	}
	return &Account{
		UID:          uid,
		Realm:        RealmAPIKey,
		Nickname:     nickname,
		Source:       SourceAPIKey,
		Product:      ProductDesktop,
		Enabled:      true,
		TasksEnabled: true,
		AccessToken:  key,
		ExpiresAt:    0,
		Weight:       1,
	}
}

// AccountFromJSON 解析一个账号文件。字段口径按当前规范 Account 一致。
func AccountFromJSON(data []byte) (*Account, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("账号 JSON 解析失败: %w", err)
	}
	acc := &Account{Weight: 1, Enabled: true, cooldowns: nil, extra: make(map[string]json.RawMessage)}
	take := func(key string) json.RawMessage {
		v, ok := raw[key]
		if ok {
			delete(raw, key)
		}
		return v
	}
	decode := func(key string, dst any) error {
		v := take(key)
		if len(v) == 0 {
			return nil
		}
		if err := json.Unmarshal(v, dst); err != nil {
			return fmt.Errorf("字段 %s 解析失败: %w", key, err)
		}
		return nil
	}
	for _, item := range []struct {
		key string
		dst any
	}{
		{FieldUID, &acc.UID},
		{FieldRealm, &acc.Realm},
		{FieldNickname, &acc.Nickname},
		{FieldSource, &acc.Source},
		{FieldProduct, &acc.Product},
		{FieldEnabled, &acc.Enabled},
		{FieldDisabledReason, &acc.DisabledReason},
		{FieldTasksEnabled, &acc.TasksEnabled},
		{FieldAccessToken, &acc.AccessToken},
		{FieldRefreshToken, &acc.RefreshToken},
		{FieldNote, &acc.Note},
		{FieldGroup, &acc.Group},
		{FieldProxy, &acc.Proxy},
		{FieldProxySlot, &acc.ProxySlot},
		{FieldCredits, &acc.Credits},
		{FieldTier, &acc.Tier},
		{FieldLastCheckin, &acc.LastCheckin},
		{FieldDailyChat, &acc.LastDailyChat},
		{FieldActivity, &acc.LastActivityReport},
	} {
		if err := decode(item.key, item.dst); err != nil {
			return nil, err
		}
	}
	if err := decodeUnixSeconds(take(FieldExpiresAt), &acc.ExpiresAt); err != nil {
		return nil, fmt.Errorf("字段 %s 解析失败: %w", FieldExpiresAt, err)
	}
	if err := decodeUnixSeconds(take(FieldRestricted), &acc.RestrictedUntil); err != nil {
		return nil, fmt.Errorf("字段 %s 解析失败: %w", FieldRestricted, err)
	}
	var weight json.RawMessage
	if v := take(FieldWeight); len(v) > 0 {
		weight = v
	}
	acc.Weight = normalizeWeight(weight)
	acc.DisabledModels = normalizeDisabledModels(take(FieldDisabled))
	if v := take(FieldModelCaps); len(v) > 0 {
		var caps map[string]json.RawMessage
		if err := json.Unmarshal(v, &caps); err == nil {
			acc.ModelCaps = caps
		}
	}
	// 运行期字段即使出现在磁盘上也丢弃，避免重启后带着过期状态。
	for _, key := range RuntimeOnlyFields {
		delete(raw, key)
	}
	if len(raw) > 0 {
		acc.extra = raw
	}
	acc.Note = truncateRunes(strings.TrimSpace(acc.Note), 200)
	acc.Group = truncateRunes(strings.TrimSpace(acc.Group), 64)
	if acc.Source == "" {
		if acc.HasStaticKey() {
			acc.Source = SourceAPIKey
		} else {
			acc.Source = SourceOAuth
		}
	}
	if acc.Product == "" {
		acc.Product = ProductDesktop
	}
	if acc.Realm == "" {
		acc.Realm = "intl"
	}
	if acc.UID == "" {
		return nil, fmt.Errorf("账号缺少 uid")
	}
	return acc, nil
}

// ToMap 生成落盘形态的字段表：已知字段在前，扩展字段原样附加，运行期字段
// 一律不出现。
func (a *Account) ToMap() map[string]any {
	out := make(map[string]any, len(a.extra)+20)
	for k, v := range a.extra {
		out[k] = v
	}
	out[FieldUID] = a.UID
	out[FieldRealm] = a.Realm
	out[FieldNickname] = a.Nickname
	out[FieldSource] = a.Source
	out[FieldProduct] = a.Product
	out[FieldEnabled] = a.Enabled
	if a.DisabledReason != "" {
		out[FieldDisabledReason] = a.DisabledReason
	}
	out[FieldTasksEnabled] = a.TasksEnabled
	out[FieldAccessToken] = a.AccessToken
	out[FieldRefreshToken] = a.RefreshToken
	out[FieldExpiresAt] = a.ExpiresAt
	out[FieldWeight] = normalizeWeightValue(a.Weight)
	out[FieldNote] = a.Note
	out[FieldGroup] = a.Group
	out[FieldProxy] = a.Proxy
	out[FieldProxySlot] = a.ProxySlot
	out[FieldDisabled] = a.DisabledModels
	out[FieldCredits] = a.Credits
	out[FieldTier] = a.Tier
	out[FieldRestricted] = a.RestrictedUntil
	out[FieldLastCheckin] = a.LastCheckin
	out[FieldDailyChat] = a.LastDailyChat
	out[FieldActivity] = a.LastActivityReport
	if a.ModelCaps != nil {
		out[FieldModelCaps] = a.ModelCaps
	}
	for _, key := range RuntimeOnlyFields {
		delete(out, key)
	}
	return out
}

// JSON 返回紧凑的落盘字节流。
func (a *Account) JSON() ([]byte, error) { return json.Marshal(a.ToMap()) }

// Save 以「同目录唯一临时文件 + os.Rename」的原子方式把账号写回磁盘。
func (a *Account) Save(dir string) error {
	payload, err := a.JSON()
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	name := a.UID + ".json"
	path := filepath.Join(dir, name)
	if a.path != "" {
		path = a.path
	}
	if err := writeFileAtomic(path, payload); err != nil {
		return err
	}
	a.path = path
	return nil
}

// Path 返回账号文件路径（加载后才有值）。
func (a *Account) Path() string { return a.path }

// IsQuotaExhaustedDisabled 判断账号是否因积分耗尽而被自动停用。
func (a *Account) IsQuotaExhaustedDisabled() bool {
	return a != nil && !a.Enabled && strings.HasPrefix(a.DisabledReason, QuotaExhaustedReasonPrefix)
}

// CreditsExhausted 判断账号本地积分快照是否明确已归 0。
func (a *Account) CreditsExhausted() bool {
	if a == nil || a.Credits == nil {
		return false
	}
	if f, ok := a.Credits.(float64); ok {
		return f <= 0
	}
	return creditsExhausted(a.Credits)
}

// MarkQuotaExhausted 将账号标记为积分耗尽并自动停用，同时把内存剩余积分置 0。
func (a *Account) MarkQuotaExhausted(detail string) {
	if a == nil {
		return
	}
	msg := strings.TrimSpace(detail)
	if msg == "" {
		msg = "可用积分已归 0"
	}
	reason := QuotaExhaustedReasonPrefix + " " + truncateRunes(msg, 120)
	a.Enabled = false
	a.DisabledReason = reason
	a.lastError = reason
	switch c := a.Credits.(type) {
	case map[string]any:
		c["remain"] = 0.0
		if pkgs, ok := c["packages"].([]any); ok {
			for _, raw := range pkgs {
				if pkg, ok := raw.(map[string]any); ok && pkg != nil && !truthyFlag(pkg["is_expired"]) {
					pkg["remain"] = 0.0
				}
			}
		}
	case float64:
		a.Credits = 0.0
	}
}

// ReconcileCreditsState 按最新积分快照自动停用或恢复自动停用的账号；返回是否发生状态变更。
func (a *Account) ReconcileCreditsState() bool {
	if a == nil || a.Credits == nil {
		return false
	}
	if a.CreditsExhausted() {
		if a.Enabled {
			a.MarkQuotaExhausted("可用积分已归 0")
			return true
		}
		return false
	}
	if a.IsQuotaExhaustedDisabled() {
		a.Enabled = true
		a.DisabledReason = ""
		a.lastError = ""
		return true
	}
	return false
}

// Ready 判断账号此刻能否接单。model 为空表示不针对具体模型。
func (a *Account) Ready(model string, now time.Time) bool {
	if !a.Enabled || a.AccessToken == "" {
		return false
	}
	if a.CreditsExhausted() {
		return false
	}
	if a.IsModelDisabled(model) {
		return false
	}
	if a.RestrictedUntil > 0 && a.RestrictedUntil > now.Unix() {
		return false
	}
	if wait := a.CooldownRemaining(model, now); wait > 0 {
		return false
	}
	if !a.IsAPIKey() && a.ExpiresAt > 0 && a.ExpiresAt <= now.Add(120*time.Second).Unix() {
		// 即将过期且没有刷新能力时不参与调度；刷新由上层负责。
		return false
	}
	return true
}

// IsModelDisabled 判断某模型是否被人工禁用（大小写不敏感，精确匹配）。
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

// CooldownRemaining 返回模型冷却的剩余时长；0 表示可用。
func (a *Account) CooldownRemaining(model string, now time.Time) time.Duration {
	if len(a.cooldowns) == 0 {
		return 0
	}
	key := strings.ToLower(strings.TrimSpace(model))
	var until int64
	if v, ok := a.cooldowns[key]; ok {
		until = v
	}
	if v, ok := a.cooldowns[""]; ok && v > until {
		until = v
	}
	remaining := until - now.Unix()
	if remaining <= 0 {
		return 0
	}
	return time.Duration(remaining) * time.Second
}

// SetRestricted 记录风控封禁截止时间（会落盘）。
func (a *Account) SetRestricted(until time.Time) {
	if until.Unix() > a.RestrictedUntil {
		a.RestrictedUntil = until.Unix()
	}
}

// ClearRestricted 解除风控封禁。
func (a *Account) ClearRestricted() { a.RestrictedUntil = 0 }

// normalizeWeight 把任意 JSON 权重收敛到 1–100，非法值回落 1。
func normalizeWeight(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 1
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err != nil {
		return 1
	}
	return normalizeWeightValue(int(num))
}

// decodeUnixSeconds 解析秒级时间戳，兼容 Python 写出的浮点（如 0.0、1797333091.759659）与 null。
func decodeUnixSeconds(raw json.RawMessage, dst *int64) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		*dst = n
		return nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return err
	}
	*dst = int64(f)
	return nil
}

func normalizeWeightValue(v int) int {
	if v < 1 {
		return 1
	}
	if v > 100 {
		return 100
	}
	return v
}

// normalizeDisabledModels 统一小写、去空白、去重并排序，随后持久化。
func normalizeDisabledModels(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var items []string
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		m := strings.ToLower(strings.TrimSpace(item))
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// truncateRunes 按字符（而非字节）截断，避免切坏多字节文本。
func truncateRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// writeFileAtomic 在目标同目录写入唯一临时文件，fsync 后原子替换。
func writeFileAtomic(path string, payload []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("创建目录 %s 失败: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".muxpool2api-tmp-*.json")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("同步临时文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("关闭临时文件失败: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("原子替换 %s 失败: %w", path, err)
	}
	return nil
}
