package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"log/slog"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
	"muxpool2api/backend/internal/provider/workbuddy"

	"golang.org/x/sync/singleflight"
)

// builtinModels 是上游不可达时的兜底模型目录。
var builtinModels = []string{
	"hy4-preview-f",
	"hy4-preview",
	"hunyuan-turbo",
	"deepseek-v3",
	"deepseek-r1",
}

// 模型目录相关常量。
const (
	// modelCatalogTTL 是上游模型目录的缓存时间。
	modelCatalogTTL = 5 * time.Minute
	// modelCatalogTimeout 是一次 /v1/models 请求等待上游的最长时间，
	// 超时后立即降级到本地目录，不让面板卡在不可达的上游上。
	modelCatalogTimeout = 10 * time.Second
)

// catalogMeta 描述模型目录的来源与拉取时间（供前端展示）。
type catalogMeta struct {
	Source    string `json:"source"`
	FetchedAt int64  `json:"fetched_at,omitempty"`
}

// configCatalogEntry 是某个 realm 的 /v3/config 模型目录缓存快照。
type configCatalogEntry struct {
	at        time.Time
	fetchedAt int64
	source    string
	models    []workbuddy.Model
}

// modelCatalog 缓存模型目录（优先 /v3/config，兼容 /v1/models）。
type modelCatalog struct {
	catalog *workbuddy.Catalog
	cfg     *config.Config
	logger  *slog.Logger
	now     func() time.Time

	configMu     sync.RWMutex
	configByRlm  map[string]configCatalogEntry
	configFlight singleflight.Group
}

// newModelCatalog 构造模型目录缓存。
func newModelCatalog(cfg *config.Config, logger *slog.Logger) *modelCatalog {
	return &modelCatalog{
		catalog:     workbuddy.NewCatalog(modelCatalogTTL),
		cfg:         cfg,
		logger:      logger,
		now:         time.Now,
		configByRlm: make(map[string]configCatalogEntry),
	}
}

func (c *modelCatalog) currentTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *modelCatalog) invalidateConfig() {
	if c == nil {
		return
	}
	c.configMu.Lock()
	c.configByRlm = make(map[string]configCatalogEntry)
	c.configMu.Unlock()
}

func (c *modelCatalog) cachedConfig(realm string) (configCatalogEntry, bool) {
	if c == nil {
		return configCatalogEntry{}, false
	}
	c.configMu.RLock()
	entry, ok := c.configByRlm[realm]
	c.configMu.RUnlock()
	if !ok || len(entry.models) == 0 {
		return configCatalogEntry{}, false
	}
	if !entry.at.Add(modelCatalogTTL).After(c.currentTime()) {
		return configCatalogEntry{}, false
	}
	return entry, true
}

func (c *modelCatalog) setCachedConfig(realm string, entry configCatalogEntry) {
	if c == nil || len(entry.models) == 0 {
		return
	}
	c.configMu.Lock()
	c.configByRlm[realm] = entry
	c.configMu.Unlock()
}

func (c *modelCatalog) allCachedConfigModels() []workbuddy.Model {
	if c == nil {
		return nil
	}
	c.configMu.RLock()
	defer c.configMu.RUnlock()
	var out []workbuddy.Model
	now := c.currentTime()
	for _, entry := range c.configByRlm {
		if entry.at.Add(modelCatalogTTL).After(now) {
			out = append(out, entry.models...)
		}
	}
	return out
}

// fromSettings 读取 settings.model_catalog 里的模型清单。
func (c *modelCatalog) fromSettings() []string {
	if c.cfg == nil || c.cfg.AccountsDir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(c.cfg.AccountsDir, "settings.json"))
	if err != nil {
		return nil
	}
	var payload struct {
		ModelCatalog []string `json:"model_catalog"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	out := make([]string, 0, len(payload.ModelCatalog))
	for _, id := range payload.ModelCatalog {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// localModels 是上游不可达时的降级目录：settings.model_catalog > 内置清单。
func (d *DataPlane) localModels() []workbuddy.Model {
	var ids []string
	if d.models != nil {
		ids = d.models.fromSettings()
	}
	if len(ids) == 0 {
		ids = append([]string(nil), builtinModels...)
	}
	sort.Strings(ids)
	out := make([]workbuddy.Model, 0, len(ids))
	for _, id := range ids {
		out = append(out, workbuddy.Model{ID: id, Object: "model", OwnedBy: ServiceName})
	}
	return out
}

// catalogDumpPath 返回 catalog/product-config-<realm>.json 的磁盘路径。
func (d *DataPlane) catalogDumpPath(realm string) string {
	if d.cfg == nil || strings.TrimSpace(d.cfg.AccountsDir) == "" {
		return ""
	}
	r := normalizeRealmAlias(realm)
	if r != core.RealmCN && r != core.RealmIntl {
		return ""
	}
	root := filepath.Dir(filepath.Clean(d.cfg.AccountsDir))
	return filepath.Join(root, "catalog", fmt.Sprintf("product-config-%s.json", r))
}

func (d *DataPlane) saveCatalogDump(realm string, payload any) {
	path := d.catalogDumpPath(realm)
	if path == "" || payload == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return
	}
	_ = atomicWrite(path, append(raw, '\n'))
}

func (d *DataPlane) loadCatalogDump(realm string) ([]workbuddy.Model, int64, bool) {
	path := d.catalogDumpPath(realm)
	if path == "" {
		return nil, 0, false
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, false
	}
	raw, err := os.ReadFile(path) //nolint:gosec // 路径由配置目录与规范化后的 realm 拼出
	if err != nil {
		return nil, 0, false
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, 0, false
	}
	models := parseConfigCatalog(payload)
	if len(models) == 0 {
		return nil, 0, false
	}
	return models, info.ModTime().Unix(), true
}

// catalogBase 返回某个 realm 的模型目录上游 base（scheme://host）。
func (d *DataPlane) catalogBase(realm string, acc *core.Account) (string, error) {
	if override := strings.TrimSpace(d.upstreamOverride); override != "" {
		return originOfURL(override)
	}
	product := netx.ProductWorkBuddy
	if acc != nil && strings.TrimSpace(acc.Product) != "" {
		product = netx.NormalizeProduct(acc.Product)
	}
	return netx.Endpoint(realm, product)
}

// originOfURL 把完整的 chat 端点地址（如 http://host:port/chat）收敛为目录用的
// scheme://host 基址。
func originOfURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("模型目录上游地址非法: %q", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// upstreamV3Config 通过账号池拉取 WorkBuddy 的 /v3/config 并解析为模型目录。
func (d *DataPlane) upstreamV3Config(ctx context.Context, realm string) ([]workbuddy.Model, error) {
	if d.pool == nil || d.registry == nil {
		return nil, errors.New("缺少账号池")
	}
	acc := d.pool.PickForSession("", core.PickOptions{Realm: realm})
	if acc == nil {
		return nil, fmt.Errorf("realm %s 没有可用账号", realm)
	}
	st := d.mediaState()
	payload, merr := st.client.FetchConfig(ctx, acc)
	if merr != nil {
		return nil, errors.New(merr.Message)
	}
	models := parseConfigCatalog(payload)
	if len(models) == 0 {
		return nil, errors.New("/v3/config 未返回可用模型")
	}
	d.saveCatalogDump(realm, payload)
	return models, nil
}

// upstreamModels 通过账号池向上游拉取该 realm 的模型目录（优先 /v3/config，兼容 /v1/models）。
func (d *DataPlane) upstreamModels(ctx context.Context, realm string) ([]workbuddy.Model, error) {
	if d.models == nil || d.models.catalog == nil {
		return nil, errors.New("模型目录未初始化")
	}
	if d.pool == nil || d.registry == nil {
		return nil, errors.New("缺少账号池")
	}
	r := normalizeRealmAlias(realm)
	if entry, ok := d.models.cachedConfig(r); ok {
		return entry.models, nil
	}

	val, err, _ := d.models.configFlight.Do(r, func() (any, error) {
		if entry, ok := d.models.cachedConfig(r); ok {
			return entry.models, nil
		}
		models, cfgErr := d.upstreamV3Config(ctx, r)
		if cfgErr == nil && len(models) > 0 {
			d.models.setCachedConfig(r, configCatalogEntry{
				at:        d.models.currentTime(),
				fetchedAt: d.models.currentTime().Unix(),
				source:    "remote",
				models:    models,
			})
			return models, nil
		}

		// 兼容旧测试或非 WorkBuddy /v1/models 上游。
		acc := d.pool.PickForSession("", core.PickOptions{Realm: r})
		if acc == nil {
			if cfgErr != nil {
				return nil, cfgErr
			}
			return nil, fmt.Errorf("realm %s 没有可用账号", r)
		}
		base, berr := d.catalogBase(r, acc)
		if berr != nil {
			if cfgErr != nil {
				return nil, cfgErr
			}
			return nil, berr
		}
		ident := d.buildIdentity(acc, r, nil)
		pool, perr := d.registry.Pool(netx.PoolConfig{
			AccountUID:       acc.UID,
			CredentialDigest: workbuddy.CredentialDigest(acc.AccessToken),
			Proxy:            acc.Proxy,
		})
		if perr != nil {
			if cfgErr != nil {
				return nil, cfgErr
			}
			return nil, perr
		}
		turn := netx.Turn{RootRequestID: netx.NewTurnRequestID()}
		v1Models, v1Err := d.models.catalog.Fetch(ctx, pool, ident, turn, base)
		if v1Err == nil && len(v1Models) > 0 {
			return v1Models, nil
		}
		if cfgErr != nil {
			return nil, cfgErr
		}
		return nil, v1Err
	})
	if err != nil {
		return nil, err
	}
	models, _ := val.([]workbuddy.Model)
	return models, nil
}

// fetchModelsWithMeta 返回 realm 的模型目录及来源元信息：
// 上游（/v3/config 或 /v1/models）> 磁盘快照（catalog/product-config-<realm>.json）> 本地兜底清单。
func (d *DataPlane) fetchModelsWithMeta(ctx context.Context, realm string) ([]workbuddy.Model, *catalogMeta) {
	r := normalizeRealmAlias(realm)
	models, err := d.upstreamModels(ctx, r)
	if err == nil && len(models) > 0 {
		fetchedAt := time.Now().Unix()
		if d.models != nil {
			if entry, ok := d.models.cachedConfig(r); ok && entry.fetchedAt > 0 {
				fetchedAt = entry.fetchedAt
			} else {
				fetchedAt = d.models.currentTime().Unix()
			}
		}
		return models, &catalogMeta{Source: "remote", FetchedAt: fetchedAt}
	}
	if err != nil && d.logger != nil {
		d.logger.Debug("模型目录上游拉取失败，尝试本地磁盘缓存", "realm", r, "err", err)
	}
	if dumpModels, modTime, ok := d.loadCatalogDump(r); ok {
		return dumpModels, &catalogMeta{Source: "cache", FetchedAt: modTime}
	}
	now := time.Now().Unix()
	if d.models != nil {
		now = d.models.currentTime().Unix()
	}
	return d.localModels(), &catalogMeta{Source: "bundled", FetchedAt: now}
}

// fetchModels 返回 realm 的模型目录：上游优先，不可达时降级磁盘快照或本地目录。
func (d *DataPlane) fetchModels(ctx context.Context, realm string) []workbuddy.Model {
	models, _ := d.fetchModelsWithMeta(ctx, realm)
	return models
}

// parseConfigCatalog 从 WorkBuddy /v3/config 响应中提取并投影可用对话模型。
func parseConfigCatalog(payload any) []workbuddy.Model {
	root, ok := payload.(map[string]any)
	if !ok || root == nil {
		return nil
	}
	dataObj := root
	if nested, ok := root["data"].(map[string]any); ok && nested != nil {
		dataObj = nested
	}

	rawModels, _ := dataObj["models"].([]any)
	metaByID := make(map[string]map[string]any, len(rawModels))
	fallbackIDs := make([]string, 0, len(rawModels))
	for _, item := range rawModels {
		m, ok := item.(map[string]any)
		if !ok || m == nil {
			continue
		}
		id, _ := m["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		metaByID[id] = m
		if disabled, _ := m["disabled"].(bool); disabled {
			continue
		}
		if isConfigMediaModel(m) {
			continue
		}
		fallbackIDs = append(fallbackIDs, id)
	}

	// 优先读取 agents[].models（WorkBuddy 客户端实际展示的精选模型列表，优先 cli agent）。
	var selectedIDs []string
	if rawAgents, ok := dataObj["agents"].([]any); ok {
		var bestCLI []string
		var bestAny []string
		for _, item := range rawAgents {
			ag, ok := item.(map[string]any)
			if !ok || ag == nil {
				continue
			}
			ids := extractStringList(ag["models"])
			if len(ids) == 0 {
				continue
			}
			if len(ids) > len(bestAny) {
				bestAny = ids
			}
			if isCLIAgent(ag) && len(ids) > len(bestCLI) {
				bestCLI = ids
			}
		}
		if len(bestCLI) > 0 {
			selectedIDs = bestCLI
		} else {
			selectedIDs = bestAny
		}
	}
	if len(selectedIDs) == 0 {
		selectedIDs = fallbackIDs
	}

	seen := make(map[string]bool, len(selectedIDs))
	out := make([]workbuddy.Model, 0, len(selectedIDs))
	for _, id := range selectedIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		meta := metaByID[id]
		if meta != nil {
			if disabled, _ := meta["disabled"].(bool); disabled {
				continue
			}
		}
		out = append(out, buildWorkBuddyModel(id, meta))
	}
	return out
}

func isCLIAgent(ag map[string]any) bool {
	if name, _ := ag["name"].(string); strings.EqualFold(strings.TrimSpace(name), "cli") {
		return true
	}
	for _, tag := range extractStringList(ag["tags"]) {
		if strings.EqualFold(tag, "cli") {
			return true
		}
	}
	return false
}

func isConfigMediaModel(m map[string]any) bool {
	if _, hasVideo := m["videoGeneration"]; hasVideo {
		return true
	}
	for _, tag := range extractStringList(m["tags"]) {
		switch strings.ToLower(tag) {
		case "text-to-image", "image-to-image", "text-to-video", "image-to-video", "video-generation":
			return true
		}
	}
	return false
}

func extractStringList(raw any) []string {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func buildWorkBuddyModel(id string, meta map[string]any) workbuddy.Model {
	extra := make(map[string]json.RawMessage)
	putJSON := func(key string, val any) {
		if raw, err := json.Marshal(val); err == nil {
			extra[key] = raw
		}
	}

	name := id
	desc := ""
	vendor := ""
	credits := ""
	vision := false
	tools := false
	reasoning := false
	var efforts []string
	var maxInput int
	var maxOutput int
	var temperature *float64

	if meta != nil {
		if s, _ := meta["name"].(string); strings.TrimSpace(s) != "" {
			name = strings.TrimSpace(s)
		}
		if s, _ := meta["descriptionZh"].(string); strings.TrimSpace(s) != "" {
			desc = strings.TrimSpace(s)
		} else if s, _ := meta["descriptionEn"].(string); strings.TrimSpace(s) != "" {
			desc = strings.TrimSpace(s)
		}
		if s, _ := meta["vendor"].(string); strings.TrimSpace(s) != "" {
			vendor = strings.TrimSpace(s)
		}
		switch v := meta["credits"].(type) {
		case string:
			credits = strings.TrimSpace(v)
		case float64:
			credits = strconv.FormatFloat(v, 'f', -1, 64)
		}
		supportsImages, _ := meta["supportsImages"].(bool)
		disabledMultimodal, _ := meta["disabledMultimodal"].(bool)
		vision = supportsImages && !disabledMultimodal
		tools, _ = meta["supportsToolCall"].(bool)
		reasoning, _ = meta["supportsReasoning"].(bool)
		if rObj, ok := meta["reasoning"].(map[string]any); ok && rObj != nil {
			efforts = extractStringList(rObj["supportedEfforts"])
		}
		if n := intFrom(meta["maxInputTokens"]); n > 0 {
			maxInput = n
		} else if cw, ok := meta["contextWindow"].(map[string]any); ok && cw != nil {
			if n := intFrom(cw["defaultLength"]); n > 0 {
				maxInput = n
			}
		}
		if n := intFrom(meta["maxOutputTokens"]); n > 0 {
			maxOutput = n
		}
		if t, ok := meta["temperature"].(float64); ok {
			temperature = &t
		}
	}

	putJSON("name", name)
	if desc != "" {
		putJSON("description", desc)
	}
	if vendor != "" {
		putJSON("vendor", vendor)
	}
	if credits != "" {
		putJSON("credits", credits)
	}
	if maxInput > 0 {
		putJSON("context_length", maxInput)
		putJSON("max_input_tokens", maxInput)
	}
	if maxOutput > 0 {
		putJSON("max_output_tokens", maxOutput)
		putJSON("max_completion_tokens", maxOutput)
	}
	if temperature != nil {
		putJSON("temperature", *temperature)
	}
	putJSON("supports_vision", vision)
	putJSON("supports_images", vision)
	putJSON("supports_tool_calls", tools)
	putJSON("supports_reasoning", reasoning)
	putJSON("capabilities", map[string]bool{
		"vision":     vision,
		"tool_calls": tools,
		"reasoning":  reasoning,
	})
	putJSON("abilities", map[string]bool{
		"vision":        vision,
		"functionCall":  tools,
		"function_call": tools,
		"reasoning":     reasoning,
	})
	if len(efforts) > 0 {
		putJSON("reasoning_efforts", efforts)
	}

	return workbuddy.Model{
		ID:      id,
		Object:  "model",
		OwnedBy: "workbuddy",
		Extra:   extra,
	}
}

// filterModels 按 API Key 的 models 白名单过滤目录（空名单不过滤）。
func filterModels(record *apiKeyRecord, models []workbuddy.Model) []workbuddy.Model {
	if record == nil || len(record.Models) == 0 {
		return models
	}
	out := make([]workbuddy.Model, 0, len(models))
	for _, m := range models {
		if record.allowedModel(m.ID) {
			out = append(out, m)
		}
	}
	return out
}

// modelListRuntime 是 /v1/models 附带的零网络运行态摘要；字段全部来自内存账号状态。
type modelListRuntime struct {
	ChannelEnabled  bool `json:"channel_enabled"`
	TotalAccounts   int  `json:"total_accounts"`
	HealthyAccounts int  `json:"healthy_accounts"`
}

// modelListRuntimeFor 汇总某个渠道（或 auto）的运行态，并返回该渠道中健康账号
// 禁用了各模型的账号数（仅单渠道用于 disabled_accounts 提示）。
func (d *DataPlane) modelListRuntimeFor(realm string) (modelListRuntime, map[string]int) {
	if d == nil {
		return modelListRuntime{}, nil
	}
	r := normalizeRealmAlias(realm)
	if r == realmAuto {
		cfg := LoadAutoPoolConfig(d.settings)
		rt := modelListRuntime{ChannelEnabled: cfg.Enabled}
		enabled := d.autoEnabledRealms(cfg)
		for _, item := range autoRealRealms {
			if !enabled[item] {
				continue
			}
			part, _ := d.channelRuntimeDetail(item)
			rt.TotalAccounts += part.TotalAccounts
			rt.HealthyAccounts += part.HealthyAccounts
		}
		return rt, nil
	}
	rt, counts := d.channelRuntimeDetail(r)
	rt.ChannelEnabled = d.autoChannelEnabled(r)
	return rt, counts
}

// runtimeModelKey 统一账号禁用模型与目录模型 ID 的比较口径（去空白、忽略大小写）。
func runtimeModelKey(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// runtimeTextList 兼容 provider 视图中的 []string 与 JSON 风格的 []any。
func runtimeTextList(raw any) []string {
	switch list := raw.(type) {
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

// channelRuntimeDetail 只读服务内存中的账号快照，不调用任何网络接口。
func (d *DataPlane) channelRuntimeDetail(realm string) (modelListRuntime, map[string]int) {
	rt := modelListRuntime{}
	disabled := make(map[string]int)
	addDisabled := func(raw any) {
		seen := make(map[string]bool)
		for _, name := range runtimeTextList(raw) {
			key := runtimeModelKey(name)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			disabled[key]++
		}
	}
	switch normalizeRealmAlias(realm) {
	case core.RealmIntl, core.RealmCN:
		if d.pool == nil {
			return rt, disabled
		}
		now := d.clockNow()
		for _, acc := range d.pool.Accounts() {
			if acc == nil || normalizeRealmAlias(acc.Realm) != normalizeRealmAlias(realm) {
				continue
			}
			rt.TotalAccounts++
			if !acc.Ready("", now) {
				continue
			}
			rt.HealthyAccounts++
			addDisabled(acc.DisabledModels)
		}
	case realmCodeArts:
		svc := d.codeartsService()
		now := d.clockNow()
		byUID := make(map[string][]string)
		for _, acct := range svc.Accounts() {
			if acct != nil {
				byUID[acct.UID] = acct.DisabledModels
			}
		}
		for _, cand := range svc.Candidates(now) {
			rt.TotalAccounts++
			if !cand.Enabled || !cand.TokenValid || cand.Cooling {
				continue
			}
			rt.HealthyAccounts++
			addDisabled(byUID[cand.UID])
		}
	case realmQuWork:
		for _, row := range d.quworkService().List() {
			rt.TotalAccounts++
			if asBool(row["disabled"], false) || asBool(row["cooling"], false) || stringField(row, "api_key_masked") == "" {
				continue
			}
			rt.HealthyAccounts++
			addDisabled(row["disabled_models"])
		}
	case realmDoubaoWork:
		for _, row := range d.doubaoworkService().List() {
			rt.TotalAccounts++
			if stringField(row, "state") != "ready" {
				continue
			}
			rt.HealthyAccounts++
			addDisabled(row["disabled_models"])
		}
	case realmTrae:
		m, err := d.traeManager()
		if err != nil || m == nil {
			return rt, disabled
		}
		for _, row := range m.AccountViews() {
			rt.TotalAccounts++
			if stringField(row, "status") != "ready" {
				continue
			}
			rt.HealthyAccounts++
			addDisabled(row["disabled_models"])
		}
	}
	return rt, disabled
}

// annotateEntryDisabledAccounts 给扩展渠道的模型条目补 disabled_accounts，
// 只统计健康账号；为 0 时保持响应不变。
func annotateEntryDisabledAccounts(entry map[string]any, counts map[string]int) map[string]any {
	count := counts[runtimeModelKey(stringField(entry, "id"))]
	if count <= 0 {
		return entry
	}
	out := make(map[string]any, len(entry)+1)
	for key, value := range entry {
		out[key] = value
	}
	out["disabled_accounts"] = count
	return out
}

// annotateWorkbuddyDisabledAccounts 克隆条目后再补字段，避免污染模型目录缓存。
func annotateWorkbuddyDisabledAccounts(models []workbuddy.Model, counts map[string]int) []workbuddy.Model {
	if len(counts) == 0 {
		return models
	}
	out := make([]workbuddy.Model, len(models))
	for i, model := range models {
		out[i] = model
		count := counts[runtimeModelKey(model.ID)]
		if count <= 0 {
			continue
		}
		extra := make(map[string]json.RawMessage, len(model.Extra)+1)
		for key, value := range model.Extra {
			extra[key] = value
		}
		raw, err := json.Marshal(count)
		if err != nil {
			continue
		}
		extra["disabled_accounts"] = raw
		out[i].Extra = extra
	}
	return out
}

// modelListPayload 输出 {"object":"list","data":[...],"realm":...,"catalog":...,"runtime":...}。
// runtime 是可选增量字段；既有的 object/data/id/owned_by 保持原样。
func modelListPayload(models []workbuddy.Model, realm string, meta *catalogMeta, runtime ...*modelListRuntime) []byte {
	if models == nil {
		models = []workbuddy.Model{}
	}
	var pool *modelListRuntime
	if len(runtime) > 0 {
		pool = runtime[0]
	}
	payload, err := json.Marshal(struct {
		Object  string            `json:"object"`
		Data    []workbuddy.Model `json:"data"`
		Realm   string            `json:"realm,omitempty"`
		Catalog *catalogMeta      `json:"catalog,omitempty"`
		Runtime *modelListRuntime `json:"runtime,omitempty"`
	}{
		Object:  "list",
		Data:    models,
		Realm:   realm,
		Catalog: meta,
		Runtime: pool,
	})
	if err != nil {
		return []byte(`{"object":"list","data":[]}`)
	}
	return payload
}

// writeModelList 写出模型列表响应。
func (d *DataPlane) writeModelList(w http.ResponseWriter, record *apiKeyRecord, models []workbuddy.Model, realm string, meta *catalogMeta) {
	runtime, disabledCounts := d.modelListRuntimeFor(realm)
	filtered := filterModels(record, models)
	if normalizeRealmAlias(realm) != realmAuto {
		filtered = annotateWorkbuddyDisabledAccounts(filtered, disabledCounts)
	}
	payload := modelListPayload(filtered, realm, meta, &runtime)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	//nolint:gosec // G705: 响应体是上游模型目录 JSON，按既有契约原样透传。
	_, _ = w.Write(payload)
}

// handleModels 输出模型目录；必须先通过 API Key 鉴权，再按密钥白名单过滤。
func (d *DataPlane) handleModels(w http.ResponseWriter, r *http.Request) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		d.notFoundFor(w, "not found")
		return
	}
	realm := d.realmFor(r, record)
	ctx, cancel := context.WithTimeout(r.Context(), modelCatalogTimeout)
	defer cancel()
	models, meta := d.fetchModelsWithMeta(ctx, realm)
	d.writeModelList(w, record, models, realm, meta)
}

// handlePinnedModels 处理 /u/<ref>/v1/models：目录来自 pinned 账号的 realm。
func (d *DataPlane) handlePinnedModels(w http.ResponseWriter, r *http.Request, acc *core.Account) {
	record, ok := d.authorizeAPI(w, r)
	if !ok {
		return
	}
	realm := acc.Realm
	if realm == "" {
		realm = core.RealmIntl
	}
	ctx, cancel := context.WithTimeout(r.Context(), modelCatalogTimeout)
	defer cancel()
	models, meta := d.fetchModelsWithMeta(ctx, realm)
	d.writeModelList(w, record, models, realm, meta)
}

// realmCodeArts 等为多通道 realm 枚举中非 WorkBuddy 的成员。
const (
	realmCodeArts   = "codearts"
	realmQuWork     = "quwork"
	realmDoubaoWork = "doubaowork"
	realmTrae       = "trae"
)

// validRealm 报告 realm 是否属于 Python 认可的通道枚举。
func validRealm(realm string) bool {
	switch realm {
	case core.RealmIntl, core.RealmCN, realmCodeArts, realmQuWork, realmDoubaoWork, realmTrae, realmAuto:
		return true
	default:
		return false
	}
}

// handleRealm 读写默认出口（按当前规范/realm 契约）。
//
// GET 与 Python 一样保持开放：它只报告当前出口与可选选项，不携带敏感数据。
// POST 会改变所有未绑定 Key 的默认出口，是管理动作，必须持面板会话。
func (d *DataPlane) handleRealm(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		current := d.activeRealm()
		if current == "" {
			current = core.RealmIntl
		}
		options := d.realmOptions()
		if !realmOptionContains(options, current) {
			// 与 Python 的 _get_realm 一致：持久化的出口已不可用时静默收敛回 intl。
			current = core.RealmIntl
			if err := d.writeActiveRealm(current); err != nil {
				d.logger.Warn("默认出口收敛落盘失败", "err", err)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"current": current, "options": options})
	case http.MethodPost:
		if d.sessions == nil || !d.sessions.Valid(panelToken(r)) {
			writeError(w, http.StatusForbidden,
				"changing the upstream exit requires the panel session, not an API key",
				"invalid_request_error")
			return
		}
		var payload struct {
			Realm string `json:"realm"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&payload); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json", "invalid_request_error")
			return
		}
		realm := payload.Realm
		if !validRealm(realm) {
			writeError(w, http.StatusBadRequest, "realm must be intl, cn, codearts, quwork, doubaowork, trae or auto", "invalid_request_error")
			return
		}
		if realm != core.RealmIntl && realm != core.RealmCN && !d.realmSelectable(realm) {
			writeError(w, http.StatusBadRequest, realm+" realm is not configured; enable it in settings first", "invalid_request_error")
			return
		}
		if err := d.writeActiveRealm(realm); err != nil {
			writeError(w, http.StatusInternalServerError, "write failed", "server_error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "current": realm, "persisted": true})
	default:
		writeError(w, http.StatusNotFound, "not found", "not_found_error")
	}
}

// writeActiveRealm 原子写入 active_realm.json（保持 Python 的三字段形状），
// 同时在 settings.json 里记一份 active_realm 镜像（settings.json 的未知字段
// 历史版透传，双写不破坏已有能力）。
func (d *DataPlane) writeActiveRealm(realm string) error {
	if d.cfg == nil || d.cfg.AccountsDir == "" {
		return os.ErrInvalid
	}
	now := time.Now()
	if d.now != nil {
		now = d.now()
	}
	payload, err := json.MarshalIndent(map[string]any{
		keyRealm:      realm,
		"updated_at":  float64(now.UnixNano()) / 1e9,
		"updated_iso": now.Format("2006-01-02 15:04:05"),
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(d.cfg.AccountsDir, "active_realm.json"), append(payload, '\n')); err != nil {
		return err
	}
	d.mirrorRealmToSettings(realm)
	return nil
}

// atomicWrite 同目录临时文件 + rename 落盘。
func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}
