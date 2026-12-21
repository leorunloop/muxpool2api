package trae

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// Manager 是 Trae 通道的门面：配置读取、模型目录缓存、账号运维与推理转发。
// 一个 Manager 对应一个 accounts_dir（即 <accounts_dir>/trae 账号库）。
type Manager struct {
	settings    *core.Settings
	accountsDir string
	client      *Client
	pool        *Pool
	oauth       *OAuthManager

	mu          sync.Mutex
	modelsCache *modelsCacheEntry
}

type modelsCacheEntry struct {
	ts     float64
	data   []map[string]any
	source string
}

// NewManager 构造 Trae 通道门面并加载 <accountsDir>/trae 下的账号池。
func NewManager(settings *core.Settings, accountsDir string, registry *netx.Registry) (*Manager, error) {
	if strings.TrimSpace(accountsDir) == "" {
		return nil, BadRequest("trae config 缺少 accounts_dir")
	}
	dir := filepath.Join(accountsDir, "trae")
	pool, err := NewPool(dir)
	if err != nil {
		return nil, err
	}
	client := NewClient(registry)
	m := &Manager{
		settings:    settings,
		accountsDir: accountsDir,
		client:      client,
		pool:        pool,
	}
	m.pool.MaxConcurrent = func() int { return m.Config().MaxConcurrent }
	m.pool.SetMaxConcurrent(LoadConfig(settings, accountsDir).MaxConcurrent)
	m.oauth = NewOAuthManager(client)
	m.oauth.OnComplete = func(acct *Account) (map[string]any, error) {
		saved, err := m.pool.Upsert(acct)
		if err != nil {
			return nil, err
		}
		m.refreshQuota(saved, 15.0)
		m.InvalidateModels()
		return saved.publicView(float64(time.Now().Unix())), nil
	}
	return m, nil
}

// Config 从 settings.json 读取当前 "trae" 段。
func (m *Manager) Config() Config {
	cfg := LoadConfig(m.settings, m.accountsDir)
	if m.pool != nil {
		m.pool.SetMaxConcurrent(cfg.MaxConcurrent)
	}
	return cfg
}

// OAuth 返回 OAuth 会话管理器。
func (m *Manager) OAuth() *OAuthManager { return m.oauth }

// Pool 返回账号池（供测试与高级调用）。
func (m *Manager) Pool() *Pool { return m.pool }

// ProxyFor 解析账号绑定的代理 URL（槽位不存在或未启用时返回空）。
func (m *Manager) ProxyFor(acct *Account) string {
	if acct == nil || acct.ProxySlot == "" {
		return ""
	}
	for _, slot := range core.ProxySlots(m.accountsDir) {
		if slot.ID == acct.ProxySlot && slot.Enabled && slot.URL != "" {
			return slot.URL
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// 模型目录
// ---------------------------------------------------------------------------

type seedModelSpec struct {
	ID        string
	Name      string
	Context   int
	MaxOutput int
	Vision    bool
}

var seedModelSpecs = []seedModelSpec{
	{"deepseek-v4.1-flash", "DeepSeek-V4.1-Flash", 1000000, 64000, false},
	{"DeepSeek-V4-Flash-Official", "DeepSeek-V4-Flash", 128000, 32000, false},
	{"DeepSeek-V4-Pro-Official", "DeepSeek-V4-Pro", 128000, 32000, false},
	{"Doubao-Seed-Code", "Seed-Code", 256000, 32000, true},
	{"glm-5.3", "GLM-5.3", 200000, 32000, false},
	{"glm-5.3-flash", "GLM-5.3-Flash", 200000, 32000, false},
	{"glm-5.2", "GLM-5.2", 200000, 32000, false},
	{"kimi-k3", "Kimi-K3", 256000, 32000, true},
	{"kimi-k2.8-preview", "Kimi-K2.8-Preview", 256000, 32000, true},
	{"minimax-m3", "MiniMax-M3", 200000, 32000, false},
	{"qwen-3.7-plus", "Qwen3.7-Plus", 256000, 32000, false},
	{"qwen3.8-flash", "Qwen3.8-Flash", 256000, 32000, false},
	{"mimo-v2.6-pro", "MiMo-V2.6-Pro", 256000, 32000, false},
	{"mimo-v2.6-flash", "MiMo-V2.6-Flash", 256000, 32000, false},
}

func seedEntries() []map[string]any {
	now := time.Now().Unix()
	out := make([]map[string]any, 0, len(seedModelSpecs))
	for _, spec := range seedModelSpecs {
		out = append(out, map[string]any{
			"id": spec.ID, "object": "model", "created": now, "owned_by": "trae-cn",
			"display_name": spec.Name, "context_length": spec.Context,
			"max_output_tokens": spec.MaxOutput, "supports_vision": spec.Vision,
			"supports_tool_calls": true,
		})
	}
	return out
}

func traeEntrySupportsVision(m map[string]any, mid string) bool {
	if m != nil {
		for _, k := range []string{
			"supports_vision", "supportsVision", "vision",
			"supports_images", "supportsImages", "multimodal", "is_multimodal",
		} {
			if raw, exists := m[k]; exists && raw != nil {
				if boolOr(raw) {
					return true
				}
			}
		}
		for _, k := range []string{"capabilities", "modalities", "input_modalities"} {
			switch v := m[k].(type) {
			case map[string]any:
				if boolOr(v["vision"]) || boolOr(v["image"]) || boolOr(v["images"]) || boolOr(v["multimodal"]) {
					return true
				}
			case []any:
				for _, item := range v {
					s := strings.ToLower(strings.TrimSpace(str(item)))
					if s == "image" || s == "images" || s == "vision" || s == "multimodal" {
						return true
					}
				}
			}
		}
	}
	// 上游未显式给出视觉字段时，对照内置 seed 清单兜底，避免上游字段改名误判。
	want := strings.ToLower(strings.TrimSpace(mid))
	if want != "" {
		for _, spec := range seedModelSpecs {
			if spec.Vision && (strings.ToLower(spec.ID) == want || strings.ToLower(spec.Name) == want) {
				return true
			}
		}
	}
	return false
}

func normalizeUpstreamModels(raw []map[string]any) []map[string]any {
	now := time.Now().Unix()
	seen := map[string]bool{}
	out := make([]map[string]any, 0, len(raw))
	for _, m := range raw {
		if m == nil {
			continue
		}
		mid := strings.TrimSpace(str(firstNonNil(m, "name", "model_name", "upstream_key", "id")))
		if mid == "" || seen[mid] {
			continue
		}
		seen[mid] = true
		display := strings.TrimSpace(str(firstNonNil(m, "display_name", "displayName")))
		if display == "" {
			display = mid
		}
		ctxLen := firstNonNil(m, "context_length", "max_context_tokens")
		if ctxLen == nil {
			ctxLen = 128000
		}
		maxOut := firstNonNil(m, "max_output_tokens", "max_tokens")
		if maxOut == nil {
			maxOut = 32000
		}
		vision := traeEntrySupportsVision(m, mid)
		out = append(out, map[string]any{
			"id": mid, "object": "model", "created": now, "owned_by": "trae-cn",
			"display_name": display, "context_length": intOr(ctxLen, 128000),
			"max_output_tokens": intOr(maxOut, 32000), "supports_vision": vision,
			"supports_tool_calls": true,
		})
	}
	return out
}

// Models 返回模型目录（带 TTL 缓存）。source 为 upstream 或 seed。
func (m *Manager) Models(force bool) ([]map[string]any, map[string]any) {
	cfg := m.Config()
	now := float64(time.Now().Unix())
	m.mu.Lock()
	if !force && m.modelsCache != nil && now-m.modelsCache.ts < cfg.ModelsTTLSeconds {
		data := append([]map[string]any(nil), m.modelsCache.data...)
		meta := m.modelsMetaLocked()
		m.mu.Unlock()
		return data, meta
	}
	m.mu.Unlock()

	source := "seed"
	entries := seedEntries()
	if acct := m.pool.Acquire(nil, nil); acct != nil {
		timeout := time.Duration(cfg.TimeoutSeconds * float64(time.Second))
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		raw, err := m.client.FetchModelList(ctx, acct, m.ProxyFor(acct), timeout)
		cancel()
		m.pool.release(acct)
		if err == nil {
			if parsed := normalizeUpstreamModels(raw); len(parsed) > 0 {
				entries = parsed
				source = "upstream"
			}
		}
	}
	m.mu.Lock()
	m.modelsCache = &modelsCacheEntry{ts: float64(time.Now().Unix()), data: entries, source: source}
	meta := m.modelsMetaLocked()
	m.mu.Unlock()
	return entries, meta
}

// CachedModelEntries 只读内存中的目录缓存（未缓存时用内置种子），不触发远端拉取。
func (m *Manager) CachedModelEntries() []map[string]any {
	m.mu.Lock()
	var entries []map[string]any
	if m.modelsCache != nil {
		entries = m.modelsCache.data
	}
	m.mu.Unlock()
	if len(entries) == 0 {
		return seedEntries()
	}
	out := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		copied := make(map[string]any, len(entry))
		for key, value := range entry {
			copied[key] = value
		}
		out = append(out, copied)
	}
	return out
}

func (m *Manager) modelsMetaLocked() map[string]any {
	meta := map[string]any{"source": "seed", "count": len(seedModelSpecs), "updated_at": 0}
	if m.modelsCache != nil {
		meta["source"] = m.modelsCache.source
		meta["count"] = len(m.modelsCache.data)
		meta["updated_at"] = int64(m.modelsCache.ts)
	}
	return meta
}

// ModelsMeta 返回目录元信息（不触发刷新）。
func (m *Manager) ModelsMeta() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.modelsMetaLocked()
}

// InvalidateModels 清空模型目录缓存。
func (m *Manager) InvalidateModels() {
	m.mu.Lock()
	m.modelsCache = nil
	m.mu.Unlock()
}

// RefreshModels 强制刷新模型目录。
func (m *Manager) RefreshModels() (map[string]any, error) {
	data, meta := m.Models(true)
	return map[string]any{"ok": true, "count": len(data), "meta": meta, "models": data}, nil
}

func modelEntryID(entry map[string]any) string {
	return strings.TrimSpace(str(entry["id"]))
}

func modelEntryDisplayName(entry map[string]any) string {
	return strings.TrimSpace(str(entry["display_name"]))
}

func isDeepSeekV41FlashAlias(lower string) bool {
	return lower == "deepseek-v4.1-flash" || strings.HasPrefix(lower, "deepseek-v4.1-flash-")
}

// resolveModelInEntries 在模型目录中把客户端模型名映射到 Trae 上游真实 model_name。
func resolveModelInEntries(model string, entries []map[string]any, source string) (string, bool) {
	want := strings.TrimSpace(model)
	if want == "" || len(entries) == 0 {
		return want, false
	}
	wantLower := strings.ToLower(want)

	// 1. 精确匹配（忽略大小写）：优先 id，其次 display_name。
	//    seed 目录里的占位项 deepseek-v4.1-flash 不是上游真实 ID，需要跳过以触发同系列映射。
	for _, entry := range entries {
		id := modelEntryID(entry)
		if id == "" {
			continue
		}
		if strings.ToLower(id) == wantLower {
			if source == "seed" && wantLower == "deepseek-v4.1-flash" && id == "deepseek-v4.1-flash" {
				continue
			}
			return id, true
		}
	}
	for _, entry := range entries {
		id := modelEntryID(entry)
		if id == "" {
			continue
		}
		if strings.ToLower(modelEntryDisplayName(entry)) == wantLower {
			if source == "seed" && wantLower == "deepseek-v4.1-flash" && id == "deepseek-v4.1-flash" {
				continue
			}
			return id, true
		}
	}

	// 2. 前缀匹配（例如 deepseek-v4.1-flash → DeepSeek-V4.1-Flash-Official）。
	prefix := wantLower + "-"
	for _, entry := range entries {
		id := modelEntryID(entry)
		if id != "" && strings.HasPrefix(strings.ToLower(id), prefix) {
			return id, true
		}
	}

	// 3. deepseek-v4.1-flash 同系列兼容回退：
	//    依次尝试 DeepSeek-V4-Flash* → 任意 deepseek*flash* → 任意 deepseek* → 上游目录首个可用模型。
	if isDeepSeekV41FlashAlias(wantLower) {
		matchers := []func(string) bool{
			func(s string) bool { return s == "deepseek-v4-flash" || strings.HasPrefix(s, "deepseek-v4-flash-") },
			func(s string) bool { return strings.Contains(s, "deepseek") && strings.Contains(s, "flash") },
			func(s string) bool { return strings.Contains(s, "deepseek") },
		}
		for _, match := range matchers {
			for _, entry := range entries {
				id := modelEntryID(entry)
				if id == "" || (source == "seed" && id == "deepseek-v4.1-flash") {
					continue
				}
				if match(strings.ToLower(id)) || match(strings.ToLower(modelEntryDisplayName(entry))) {
					return id, true
				}
			}
		}
		if source == "upstream" {
			for _, entry := range entries {
				if id := modelEntryID(entry); id != "" {
					return id, true
				}
			}
		}
	}

	return want, false
}

// ResolveModel 把客户端请求的模型名解析为 Trae 上游 model_name。
func (m *Manager) ResolveModel(model string) (string, bool) {
	return m.resolveModel(model, false)
}

func (m *Manager) resolveModel(model string, forceRefresh bool) (string, bool) {
	entries, meta := m.Models(forceRefresh)
	source := str(meta["source"])
	return resolveModelInEntries(model, entries, source)
}

func cloneChatBody(body map[string]any, modelName string) map[string]any {
	out := make(map[string]any, len(body)+1)
	for k, v := range body {
		out[k] = v
	}
	if strings.TrimSpace(modelName) != "" {
		out["model_name"] = modelName
	}
	return out
}

// ---------------------------------------------------------------------------
// 健康检查与概览
// ---------------------------------------------------------------------------

// Health 返回健康检查对象。
func (m *Manager) Health() map[string]any {
	cfg := m.Config()
	st := m.pool.Stats()
	ready := intOr(st["ready"], 0)
	total := intOr(st["total"], 0)
	ok := cfg.Enabled && ready > 0
	msg := fmt.Sprintf("Trae 国内版就绪（可用 %d / %d）", ready, total)
	if !ok {
		if total == 0 {
			msg = "未添加 Trae 国内版账号"
		} else {
			msg = "当前没有可用的 Trae 国内版账号"
		}
	}
	return map[string]any{
		"ok": ok, "ready": ready, "total": total,
		"enabled": intOr(st["enabled"], 0), "message": msg, "core_url": coreURL(),
	}
}

// AccountViews 返回所有账号的公开视图。
func (m *Manager) AccountViews() []map[string]any {
	now := float64(time.Now().Unix())
	accounts := m.pool.Accounts()
	out := make([]map[string]any, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, a.publicView(now))
	}
	return out
}

// Overview 返回 provider 概览（Python overview 同构）。
func (m *Manager) Overview(force bool) map[string]any {
	models, _ := m.Models(force)
	return map[string]any{
		"provider": "trae", "realm": "trae", "core_url": coreURL(),
		"accounts": m.AccountViews(), "stats": m.pool.Stats(), "models": models,
	}
}

// AccountsView 返回 /trae/accounts 的响应对象。
func (m *Manager) AccountsView() map[string]any {
	models, _ := m.Models(false)
	return map[string]any{
		"provider": "trae", "accounts": m.AccountViews(),
		"stats": m.pool.Stats(), "models": models, "base_url": coreURL(),
	}
}

// ---------------------------------------------------------------------------
// 账号运维
// ---------------------------------------------------------------------------

func (m *Manager) refreshQuota(acct *Account, timeoutSeconds float64) map[string]any {
	timeout := time.Duration(timeoutSeconds * float64(time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ent := m.client.FetchEntitlement(ctx, acct, m.ProxyFor(acct), timeout)
	quota := ParseEntitlementQuota(ent)
	m.pool.UpdateQuota(acct, quota)
	return quota
}

func (m *Manager) publicAccount(acct *Account) map[string]any {
	return acct.publicView(float64(time.Now().Unix()))
}

func payloadString(payload map[string]any, keys ...string) string {
	return strings.TrimSpace(str(firstNonNil(payload, keys...)))
}

// AddAccount 手工添加账号（access_token 或 token 字段）。
func (m *Manager) AddAccount(payload map[string]any) (map[string]any, error) {
	cfg := m.Config()
	token := payloadString(payload, "access_token", "token")
	if token == "" {
		return nil, BadRequest("请提供 access_token")
	}
	refresh := payloadString(payload, "refresh_token")
	uid := payloadString(payload, "uid")
	name := payloadString(payload, "nickname")
	if uid == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		if u, n, err := m.client.FetchUserInfo(ctx, token, 15*time.Second); err == nil {
			uid = u
			if name == "" {
				name = n
			}
		}
		cancel()
	}
	if uid == "" {
		sum := sha256.Sum256([]byte(token))
		uid = "trae-" + hex.EncodeToString(sum[:])[:12]
	}
	if name == "" {
		name = uid
	}
	deviceID := payloadString(payload, "device_id")
	if deviceID == "" {
		deviceID = deriveDeviceID(uid)
	}
	machineID := payloadString(payload, "machine_id")
	if machineID == "" {
		machineID = deriveMachineID(uid)
	}
	acct := &Account{
		UID: uid, Nickname: name, AccessToken: token, RefreshToken: refresh,
		ExpiresAt: normalizeExpiresAt(nil, token), DeviceID: deviceID,
		MachineID: machineID, Source: "manual", UpdatedAt: time.Now().Unix(),
	}
	saved, err := m.pool.Upsert(acct)
	if err != nil {
		return nil, err
	}
	if note := payloadString(payload, "note"); note != "" {
		_, _ = m.pool.SetNote(saved.UID, note)
	}
	m.refreshQuota(saved, 15.0)
	m.InvalidateModels()
	_ = cfg
	return map[string]any{"ok": true, "account": m.publicAccount(saved)}, nil
}

// DeleteAccount 删除账号。
func (m *Manager) DeleteAccount(uid string) (map[string]any, error) {
	if err := m.pool.Delete(uid); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "uid": uid, "deleted": true}, nil
}

// SetEnabled 启用/停用账号。
func (m *Manager) SetEnabled(uid string, enabled bool) (map[string]any, error) {
	acct, err := m.pool.SetEnabled(uid, enabled)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "account": m.publicAccount(acct)}, nil
}

// SetTasksEnabled 开关定时任务。
func (m *Manager) SetTasksEnabled(uid string, enabled bool) (map[string]any, error) {
	acct, err := m.pool.SetTasksEnabled(uid, enabled)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "account": m.publicAccount(acct)}, nil
}

// SetNote 设置备注。
func (m *Manager) SetNote(uid, note string) (map[string]any, error) {
	acct, err := m.pool.SetNote(uid, note)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "account": m.publicAccount(acct)}, nil
}

// SetProxySlot 绑定代理槽。
func (m *Manager) SetProxySlot(uid, slotID string) (map[string]any, error) {
	acct, err := m.pool.SetProxySlot(uid, slotID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "account": m.publicAccount(acct)}, nil
}

// SetWeight 设置调度权重（1..100）。
func (m *Manager) SetWeight(uid string, weight int) (map[string]any, error) {
	acct, err := m.pool.SetWeight(uid, weight)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "account": m.publicAccount(acct)}, nil
}

// SetDisabledModels 设置禁用模型列表。
func (m *Manager) SetDisabledModels(uid string, models []string) (map[string]any, error) {
	acct, err := m.pool.SetDisabledModels(uid, models)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "account": m.publicAccount(acct)}, nil
}

// ClearCooldown 清除账号冷却。
func (m *Manager) ClearCooldown(uid string) (map[string]any, error) {
	acct, err := m.pool.ClearCooldown(uid)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "account": m.publicAccount(acct)}, nil
}

// RefreshTokens 刷新指定账号（uid 为空则全部）的 Token。
func (m *Manager) RefreshTokens(uid string) (map[string]any, error) {
	cfg := m.Config()
	var targets []*Account
	if strings.TrimSpace(uid) != "" {
		if acct := m.pool.Get(strings.TrimSpace(uid)); acct != nil {
			targets = []*Account{acct}
		}
	} else {
		targets = m.pool.Accounts()
	}
	results := make([]map[string]any, 0, len(targets))
	for _, acct := range targets {
		timeout := time.Duration(cfg.TimeoutSeconds * float64(time.Second))
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		fresh, err := m.client.RefreshToken(ctx, acct, m.ProxyFor(acct), timeout)
		cancel()
		if err != nil {
			results = append(results, map[string]any{"uid": acct.UID, "ok": false, "error": err.Error()})
			continue
		}
		m.pool.ApplyRefresh(acct, fresh)
		results = append(results, map[string]any{"uid": acct.UID, "ok": true, "account": m.publicAccount(acct)})
	}
	return map[string]any{"ok": true, "results": results}, nil
}

// RefreshCredits 刷新额度（uid 为空则全部账号）。
func (m *Manager) RefreshCredits(uid string) (map[string]any, error) {
	cfg := m.Config()
	var targets []*Account
	if strings.TrimSpace(uid) != "" {
		if acct := m.pool.Get(strings.TrimSpace(uid)); acct != nil {
			targets = []*Account{acct}
		}
	} else {
		targets = m.pool.Accounts()
	}
	results := make([]map[string]any, 0, len(targets))
	for _, acct := range targets {
		timeout := time.Duration(cfg.TimeoutSeconds * float64(time.Second))
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		ent := m.client.FetchEntitlement(ctx, acct, m.ProxyFor(acct), timeout)
		quota := ParseEntitlementQuota(ent)
		m.pool.UpdateQuota(acct, quota)
		if ck, err := m.client.CheckinStatus(ctx, acct, m.ProxyFor(acct), 15*time.Second); err == nil {
			m.pool.UpdateCheckin(acct, ck)
		}
		cancel()
		if errs, _ := ent["errors"].([]string); len(errs) > 0 && len(quota) == 0 {
			results = append(results, map[string]any{"uid": acct.UID, "ok": false, "error": strings.Join(errs, "; ")})
			continue
		}
		results = append(results, map[string]any{"uid": acct.UID, "ok": true, "quota": quota})
	}
	return map[string]any{"ok": true, "results": results}, nil
}

// Checkin 执行签到（uid 为空则所有启用或因额度归 0 自动停用且开启任务的账号）。
func (m *Manager) Checkin(uid string) (map[string]any, error) {
	uid = strings.TrimSpace(uid)
	var targets []*Account
	if uid != "" {
		acct := m.pool.Get(uid)
		if acct == nil {
			return nil, NotFound("账号不存在：%s", uid)
		}
		targets = []*Account{acct}
	} else {
		for _, a := range m.pool.Accounts() {
			if (a.Enabled || isQuotaExhaustedDisabled(a)) && a.TasksEnabled {
				targets = append(targets, a)
			}
		}
		if len(targets) == 0 {
			return map[string]any{
				"ok":      false,
				"results": []map[string]any{},
				"message": "当前没有可签到的 Trae 账号（请确认账号已启用且开启了定时任务）",
			}, nil
		}
	}

	checkinOne := func(acct *Account) map[string]any {
		proxy := m.ProxyFor(acct)
		if acct.needsRefresh() && acct.RefreshToken != "" {
			rctx, rcancel := context.WithTimeout(context.Background(), 20*time.Second)
			if fresh, err := m.client.RefreshToken(rctx, acct, proxy, 20*time.Second); err == nil {
				m.pool.ApplyRefresh(acct, fresh)
			}
			rcancel()
		}

		// 单次 HTTP 超时 15s，整轮重试（含 9074 递增退避）总预算 50s。
		runClaim := func() (map[string]any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
			defer cancel()
			return m.client.ClaimCheckin(ctx, acct, proxy, 15*time.Second)
		}
		res, err := runClaim()
		if err != nil {
			if e := asError(err); e != nil && e.Kind == KindAuth && acct.RefreshToken != "" {
				rctx, rcancel := context.WithTimeout(context.Background(), 20*time.Second)
				fresh, rerr := m.client.RefreshToken(rctx, acct, proxy, 20*time.Second)
				rcancel()
				if rerr == nil {
					m.pool.ApplyRefresh(acct, fresh)
					res, err = runClaim()
				}
			}
		}
		if err != nil {
			return map[string]any{
				"uid": acct.UID, "nickname": acct.Nickname, "ok": false, "error": err.Error(),
			}
		}
		m.pool.UpdateCheckin(acct, res)
		if boolOr(res["ok"]) || boolOr(res["checked_in"]) {
			m.refreshQuota(acct, 15.0)
		}
		item := map[string]any{}
		for k, v := range res {
			item[k] = v
		}
		item["uid"] = acct.UID
		item["nickname"] = acct.Nickname
		return item
	}

	results := make([]map[string]any, len(targets))
	if len(targets) == 1 {
		results[0] = checkinOne(targets[0])
		return map[string]any{"ok": true, "results": results}, nil
	}

	// 限并发（2 并发）：缩短多号全员签到总耗时，同时避免并发过高触发上游 9074 排队。
	const maxParallel = 2
	sem := make(chan struct{}, maxParallel)
	var wg sync.WaitGroup
	for i, acct := range targets {
		wg.Add(1)
		go func(idx int, a *Account) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = checkinOne(a)
		}(i, acct)
	}
	wg.Wait()
	return map[string]any{"ok": true, "results": results}, nil
}

// ---------------------------------------------------------------------------
// 账号连通性测试
// ---------------------------------------------------------------------------

// Test 测试账号（uid 为空则测试所有已启用账号）。
func (m *Manager) Test(ctx context.Context, uid, model string) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	uid = strings.TrimSpace(uid)
	if uid != "" {
		acct := m.pool.Get(uid)
		if acct == nil {
			return nil, NotFound("账号不存在：%s", uid)
		}
		return m.testSingleAccount(ctx, acct, model), nil
	}
	var targets []*Account
	for _, a := range m.pool.Accounts() {
		if a.Enabled {
			targets = append(targets, a)
		}
	}
	if len(targets) == 0 {
		return nil, BadRequest("当前没有已启用的 Trae 国内版账号可测试")
	}
	results := make([]map[string]any, 0, len(targets))
	passed := 0
	for _, acct := range targets {
		r := m.testSingleAccount(ctx, acct, model)
		if ok, _ := r["ok"].(bool); ok {
			passed++
		}
		results = append(results, r)
	}
	return map[string]any{
		"ok": passed == len(results), "tested": len(results), "passed": passed,
		"failed": len(results) - passed, "results": results,
		"message": fmt.Sprintf("测试完成：%d/%d 个账号对话正常", passed, len(results)),
	}, nil
}

func (m *Manager) testSingleAccount(parentCtx context.Context, acct *Account, model string) map[string]any {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	cfg := m.Config()
	targetModel := strings.TrimSpace(model)
	if targetModel == "" {
		if entries, _ := m.Models(false); len(entries) > 0 {
			targetModel = str(entries[0]["id"])
		}
	}
	if targetModel != "" {
		if resolved, ok := m.ResolveModel(targetModel); ok {
			targetModel = resolved
		}
	}
	if targetModel == "" {
		targetModel = "doubao-seed-2.0-code"
	}
	timeoutSeconds := cfg.TimeoutSeconds
	if timeoutSeconds > 30 {
		timeoutSeconds = 30
	}
	body, err := BuildChatBody(map[string]any{
		"model":      targetModel,
		"messages":   []any{map[string]any{"role": "user", "content": "请只回复OK"}},
		"max_tokens": 16, "temperature": 0, "stream": true,
	}, "")
	if err != nil {
		return map[string]any{"ok": false, "uid": acct.UID, "nickname": acct.Nickname, "model": targetModel, "error": err.Error()}
	}

	runOnce := func() (string, error) {
		ctx, cancel := context.WithTimeout(parentCtx, time.Duration(timeoutSeconds*float64(time.Second)))
		defer cancel()
		resp, err := m.client.OpenChat(ctx, acct, m.ProxyFor(acct), body) //nolint:bodyclose // 响应体由 NewStream 接管，stream.Close() 关闭
		if err != nil {
			return "", err
		}
		m.pool.holdAccount(acct)
		stream := NewStream(resp.Body, m.pool, acct, targetModel, cancel)
		if err := stream.Preflight(); err != nil {
			stream.Close()
			return "", err
		}
		parts := make([]string, 0, 8)
		for {
			chunk, err := stream.Next()
			if err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				stream.Close()
				return "", err
			}
			if strings.TrimSpace(chunk) == "[DONE]" {
				break
			}
			obj := mapFrom(decodeJSONLoose(chunk))
			if obj == nil {
				continue
			}
			if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
				if first, ok := choices[0].(map[string]any); ok {
					if delta, ok := first["delta"].(map[string]any); ok {
						if piece := str(delta["content"]); piece != "" {
							parts = append(parts, piece)
						} else if piece := str(delta["reasoning_content"]); piece != "" {
							parts = append(parts, piece)
						}
					}
				}
			}
		}
		stream.Close()
		return strings.TrimSpace(strings.Join(parts, "")), nil
	}

	t0 := time.Now()
	if acct.needsRefresh() && acct.RefreshToken != "" {
		ctx, cancel := context.WithTimeout(parentCtx, 20*time.Second)
		if fresh, err := m.client.RefreshToken(ctx, acct, m.ProxyFor(acct), 20*time.Second); err == nil {
			m.pool.ApplyRefresh(acct, fresh)
		}
		cancel()
	}
	reply, err := runOnce()
	if err != nil {
		if e := asError(err); e != nil && e.Kind == KindAuth && acct.RefreshToken != "" {
			ctx, cancel := context.WithTimeout(parentCtx, 20*time.Second)
			if fresh, ferr := m.client.RefreshToken(ctx, acct, m.ProxyFor(acct), 20*time.Second); ferr == nil {
				m.pool.ApplyRefresh(acct, fresh)
				cancel()
				reply, err = runOnce()
			} else {
				cancel()
			}
		}
	}
	latency := int(time.Since(t0).Milliseconds())
	latencyLabel := fmt.Sprintf("%dms", latency)
	if latency >= 1000 {
		latencyLabel = fmt.Sprintf("%.1fs", float64(latency)/1000.0)
	}
	redact := func(text string) string {
		for _, secret := range []string{acct.AccessToken, acct.RefreshToken} {
			if len(secret) >= 6 {
				text = strings.ReplaceAll(text, secret, "***")
			}
		}
		return text
	}
	if err != nil {
		msg := truncate(redact(err.Error()), 200)
		return map[string]any{
			"ok": false, "uid": acct.UID, "nickname": acct.Nickname, "model": targetModel,
			"latency_ms": latency, "reply": "", "error": msg,
			"message": fmt.Sprintf("对话测试失败（%s · %s）：%s", latencyLabel, targetModel, msg),
		}
	}
	preview := strings.ReplaceAll(strings.ReplaceAll(reply, "\r", " "), "\n", " ")
	preview = strings.TrimSpace(preview)
	if preview == "" {
		msg := "模型返回空回复"
		return map[string]any{
			"ok": false, "uid": acct.UID, "nickname": acct.Nickname, "model": targetModel,
			"latency_ms": latency, "reply": "", "error": msg,
			"message": fmt.Sprintf("对话测试失败（%s · %s）：%s", latencyLabel, targetModel, msg),
		}
	}
	_, _ = m.pool.ClearCooldown(acct.UID)
	quotaHint := ""
	if quota := m.refreshQuota(acct, 10.0); quota["remain"] != nil {
		quotaHint = " · 剩余额度 " + str(quota["remain"])
	}
	if runes := []rune(preview); len(runes) > 40 {
		preview = string(runes[:40])
	}
	return map[string]any{
		"ok": true, "uid": acct.UID, "nickname": acct.Nickname, "model": targetModel,
		"latency_ms": latency, "reply": preview, "error": "",
		"message": fmt.Sprintf("对话测试通过（%s · %s · 回复: %s%s）", latencyLabel, targetModel, preview, quotaHint),
	}
}

func decodeJSONLoose(s string) any {
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		return nil
	}
	return v
}

// ---------------------------------------------------------------------------
// 推理转发（选号 / 刷新 / 轮换）
// ---------------------------------------------------------------------------

// OpenChat 选号并打开 Trae SSE 上游，返回转换后的 OpenAI chunk 流。
// 调用方必须调用 Stream.Close() 释放上游与并发名额。
func (m *Manager) OpenChat(ctx context.Context, body map[string]any, allowed map[string]bool) (*Stream, *Account, error) {
	cfg := m.Config()
	origModel := strings.TrimSpace(str(firstNonNil(body, "model_name", "model")))
	resolvedModel := origModel
	if origModel != "" {
		if mapped, ok := m.resolveModel(origModel, false); ok {
			resolvedModel = mapped
		}
	}
	reqBody := cloneChatBody(body, resolvedModel)
	sessionKey := strings.TrimSpace(str(reqBody["session_id"]))
	timeout := time.Duration(cfg.StreamTimeoutSeconds * float64(time.Second))
	tried := map[string]bool{}
	var lastErr error
	maxAttempts := len(m.pool.Accounts()) + 1
	if maxAttempts < 3 {
		maxAttempts = 3
	}
	const maxBusyWaits = 300 // 最多等待 15 秒（300 * 50ms），不消耗切号次数
	busyWaits := 0

	for attempt := 0; attempt < maxAttempts; {
		acct := m.pool.AcquireForModel(origModel, resolvedModel, sessionKey, tried, allowed)
		if acct == nil {
			if m.pool.HasBusyCandidateForModel(origModel, resolvedModel, tried, allowed) && busyWaits < maxBusyWaits {
				busyWaits++
				select {
				case <-ctx.Done():
					return nil, nil, Unavailable("请求已取消")
				case <-time.After(50 * time.Millisecond):
					continue
				}
			}
			break
		}
		attempt++
		tried[acct.UID] = true
		proxy := m.ProxyFor(acct)

		if acct.needsRefresh() {
			rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			if fresh, err := m.client.RefreshToken(rctx, acct, proxy, 20*time.Second); err == nil {
				m.pool.ApplyRefresh(acct, fresh)
			}
			cancel()
		}

		stream, err := m.openStream(ctx, acct, proxy, reqBody, origModel, timeout)
		if err == nil {
			return stream, acct, nil
		}

		// 认证失败：刷新一次 Token 后重试同一账号（与 Python open_chat 一致）。
		if e := asError(err); e != nil && e.Kind == KindAuth && acct.RefreshToken != "" {
			rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			fresh, rerr := m.client.RefreshToken(rctx, acct, proxy, 20*time.Second)
			cancel()
			if rerr == nil {
				m.pool.ApplyRefresh(acct, fresh)
				stream, err = m.openStream(ctx, acct, proxy, reqBody, origModel, timeout)
				if err == nil {
					return stream, acct, nil
				}
			} else {
				err = rerr
			}
		}

		// 模型未知（4023）：若客户端请求的是 deepseek-v4.1-flash 别名，强制刷新上游模型目录后重试一次。
		if e := asError(err); e != nil && e.Kind == KindNotFound && isDeepSeekV41FlashAlias(strings.ToLower(origModel)) {
			if refreshed, ok := m.resolveModel(origModel, true); ok && refreshed != resolvedModel {
				resolvedModel = refreshed
				reqBody = cloneChatBody(body, resolvedModel)
				stream, err = m.openStream(ctx, acct, proxy, reqBody, origModel, timeout)
				if err == nil {
					return stream, acct, nil
				}
			}
		}

		e := asError(err)
		quotaExhausted := (e != nil && e.Code == "quota_exhausted") || isQuotaExhaustedMessage(err.Error())
		if !quotaExhausted && e != nil && (e.Kind == KindBadRequest || e.Kind == KindNotFound) {
			// 参数错误 / 模型不存在：直接返回给调用方，不冷却账号。
			m.pool.release(acct)
			return nil, acct, err
		}
		m.pool.DemoteSession(sessionKey, acct.UID)
		if quotaExhausted {
			m.pool.NoteQuotaExhausted(acct, err.Error())
			lastErr = err
		} else if e != nil {
			m.pool.noteError(acct, e.Error(), cooldownFor(e))
			lastErr = err
		} else {
			m.pool.noteError(acct, err.Error(), softCooldownSeconds)
			lastErr = Unavailable("%s", err.Error())
		}
		m.pool.release(acct)
	}
	if lastErr != nil {
		return nil, nil, lastErr
	}
	return nil, nil, Unavailable("当前没有可用的 Trae 国内版账号，请先在面板中添加或启用账号")
}

// openStream 执行一次上游打开 + preflight；失败时仅关闭上游响应体，并发名额由 OpenChat 统一释放。
func (m *Manager) openStream(ctx context.Context, acct *Account, proxy string, body map[string]any, model string, timeout time.Duration) (*Stream, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	resp, err := m.client.OpenChat(reqCtx, acct, proxy, body) //nolint:bodyclose // 响应体由 NewStream 接管，stream.Close() 关闭
	if err != nil {
		cancel()
		return nil, err
	}
	stream := NewStream(resp.Body, nil, acct, model, cancel)
	if err := stream.Preflight(); err != nil {
		stream.Close()
		return nil, err
	}
	stream.pool = m.pool
	return stream, nil
}

func isFatalOpenError(err error) bool {
	e := asError(err)
	return e != nil && (e.Kind == KindBadRequest || e.Kind == KindNotFound)
}

// ---------------------------------------------------------------------------
// OAuth 门面
// ---------------------------------------------------------------------------

// OAuthStart 启动 OAuth 会话。
func (m *Manager) OAuthStart(redirectURI string) (map[string]any, error) {
	return m.oauth.Start(redirectURI)
}

// OAuthStatus 查询 OAuth 会话。
func (m *Manager) OAuthStatus(state string) (map[string]any, error) {
	return m.oauth.Poll(state)
}

// OAuthComplete 提交 OAuth 回调。
func (m *Manager) OAuthComplete(callback any, state string) (map[string]any, error) {
	return m.oauth.CompleteCallback(callback, state)
}

// OAuthCancel 取消 OAuth 会话。
func (m *Manager) OAuthCancel(state string) (map[string]any, error) {
	return m.oauth.Cancel(state)
}

// holdAccount 手动占用一个并发名额（用于不走 Acquire 的测试路径）。
func (p *Pool) holdAccount(acct *Account) {
	if acct == nil {
		return
	}
	p.mu.Lock()
	acct.InFlight++
	p.mu.Unlock()
}
