package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/usage"
)

// 定价与模型目录刷新路由（M3）。
//
// Python 的契约在 现有实现（/pricing、/pricing/refresh、
// /pricing/mapping、/catalog/refresh）与 现有实现。
// 这里保持同样的路径、参数、错误码与 JSON 字段名；Go 侧尚未移植 Python 的
// 价目策略表/时间线，policy 相关计数字段如实返回空值（见 pricingStatusPayload）。
const (
	pricingRefreshTimeout  = 45 * time.Second
	catalogRefreshTimeout  = 25 * time.Second
	catalogRefreshCooldown = 30 * time.Second
)

// pricingSourcePattern 是面板手填 OpenRouter id 的形状校验（与 Python 同一条正则）。
var pricingSourcePattern = regexp.MustCompile(`^[A-Za-z0-9._\-]+/[A-Za-z0-9._\-:]+$`)

// isPricingPath 报告路径是否属于 M3 的定价/目录刷新路由（只有这 4 条）。
func isPricingPath(path string) bool {
	switch path {
	case "/pricing", "/pricing/refresh", "/pricing/mapping", "/catalog/refresh":
		return true
	}
	return false
}

// handlePricingRoute 分发 4 条定价与目录刷新路由。
func (d *DataPlane) handlePricingRoute(w http.ResponseWriter, r *http.Request) {
	// 定价/目录控制面与 /accounts* 同级：必须先过面板会话鉴权，未登录 401。
	if !d.accountsAuthorized(w, r) {
		return
	}
	switch r.URL.Path {
	case "/pricing":
		if r.Method != http.MethodGet {
			d.notFoundFor(w, "not found")
			return
		}
		writeJSON(w, http.StatusOK, d.pricingStatusPayload())
	case "/pricing/refresh":
		if r.Method != http.MethodPost {
			d.notFoundFor(w, "not found")
			return
		}
		d.handlePricingRefresh(w, r)
	case "/pricing/mapping":
		if r.Method != http.MethodPost {
			d.notFoundFor(w, "not found")
			return
		}
		d.handlePricingMapping(w, r)
	case "/catalog/refresh":
		if r.Method != http.MethodPost {
			d.notFoundFor(w, "not found")
			return
		}
		d.handleCatalogRefresh(w, r)
	default:
		d.notFoundFor(w, "not found")
	}
}

// pricingNow 用 DataPlane 的可注入时钟（测试里可能替换 d.now）。
func (d *DataPlane) pricingNow() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

// accountsSettings 读 accounts/settings.json 的原始 JSON 对象；读不到或坏文件返回空 map。
func (d *DataPlane) accountsSettings() map[string]any {
	out := map[string]any{}
	if d.cfg == nil || strings.TrimSpace(d.cfg.AccountsDir) == "" {
		return out
	}
	raw, err := os.ReadFile(filepath.Join(d.cfg.AccountsDir, "settings.json")) //nolint:gosec // accounts 目录由配置决定
	if err != nil {
		return out
	}
	if json.Unmarshal(raw, &out) != nil {
		return map[string]any{}
	}
	return out
}

// settingsBool 按当前规范「未设置/类型不对按默认，只有字面 true 才算开」。
func settingsBool(settings map[string]any, key string, fallback bool) bool {
	v, ok := settings[key]
	if !ok || v == nil {
		return fallback
	}
	b, ok := v.(bool)
	if !ok {
		return fallback
	}
	return b
}

// maxPricingRefreshMinutes 按当前规范 MAX_PRICING_REFRESH_MINUTES（一个月）。
const maxPricingRefreshMinutes = 24 * 30 * 60

// pricingRefreshNumber 接受 JSON 数字或数字字符串（Python 的 float(raw) 口径）。
func pricingRefreshNumber(raw any) (float64, bool) {
	switch v := raw.(type) {
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

// pricingRefreshMinutes 读 settings.pricing_refresh_minutes（兼容旧 key 的小时版本）。
// Python 口径：未设置默认 5；非数字退回 5；<=0 记作 0（关闭定时刷新）；
// 正数截到一个月。
func pricingRefreshMinutes(settings map[string]any) float64 {
	if raw, ok := settings["pricing_refresh_minutes"]; ok && raw != nil {
		f, ok := pricingRefreshNumber(raw)
		if !ok {
			return 5
		}
		if f <= 0 {
			return 0
		}
		if f > maxPricingRefreshMinutes {
			return maxPricingRefreshMinutes
		}
		return f
	}
	if raw, ok := settings["pricing_refresh_hours"]; ok && raw != nil {
		f, ok := pricingRefreshNumber(raw)
		if !ok {
			return 5
		}
		f *= 60
		if f <= 0 {
			return 0
		}
		if f > maxPricingRefreshMinutes {
			return maxPricingRefreshMinutes
		}
		return f
	}
	return 5
}

// pricingCandidates 返回未定价清单/刷新解析用的 hub 模型名：
// settings.model_catalog（缺省内置清单）∪ 当前快照已收录的模型。
func (d *DataPlane) pricingCandidates(doc *usage.PriceDoc) []string {
	seen := map[string]bool{}
	add := func(id string) {
		if id = strings.TrimSpace(id); id != "" {
			seen[id] = true
		}
	}
	if d.models != nil {
		if ids := d.models.fromSettings(); len(ids) > 0 {
			for _, id := range ids {
				add(id)
			}
		}
		if d.models.catalog != nil {
			for _, m := range d.models.catalog.Cached() {
				add(m.ID)
			}
		}
		for _, m := range d.models.allCachedConfigModels() {
			add(m.ID)
		}
	}
	for _, m := range d.localModels() {
		add(m.ID)
	}
	if doc != nil {
		for name := range doc.Models {
			add(name)
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// pricingStatusPayload 组装 GET /pricing 的状态对象（字段名按当前规范status()）。
func (d *DataPlane) pricingStatusPayload() map[string]any {
	settings := d.accountsSettings()
	master := settingsBool(settings, "pricing_enabled", true)
	minutes := pricingRefreshMinutes(settings)
	variantInherit := settingsBool(settings, "pricing_variant_inherit", true)

	price := d.usagePricing()
	doc := price.Load()
	if doc == nil {
		doc = &usage.PriceDoc{Models: map[string]*usage.PriceEntry{}}
	}
	state := usage.StateFor(d.usageDir()).Status()

	gaps, gapSummary := usage.PricingGaps(doc, d.pricingCandidates(doc), variantInherit)

	current := make(map[string]any, len(doc.Models))
	for name, entry := range doc.Models {
		if entry == nil {
			continue
		}
		via := entry.Via
		if via == "" {
			via = "direct"
		}
		label := entry.Display
		if label == "" {
			label = name
		}
		var inherited any
		if entry.InheritedFrom != "" {
			inherited = entry.InheritedFrom
		}
		current[name] = map[string]any{
			"id":             entry.ORID,
			"label":          label,
			"via":            via,
			"inherited_from": inherited,
		}
	}

	usageDir := d.usageDir()
	logs := state.Logs
	if logs == nil {
		logs = []string{}
	}
	var lastRun any
	var lastRunLabel any
	if state.LastRun > 0 {
		at := time.Unix(int64(state.LastRun), 0)
		lastRun = state.LastRun
		lastRunLabel = at.Format("2006-01-02 15:04")
	}
	var lastError any
	if state.LastError != "" {
		lastError = state.LastError
	}
	msg := ""
	if state.LastRun == 0 {
		msg = "未运行"
	}
	return map[string]any{
		"interval_minutes": minutes,
		"enabled":          master && minutes > 0,
		"master_enabled":   master,
		"running":          state.Running > 0,
		"last_run":         lastRun,
		"last_run_label":   lastRunLabel,
		"next_run":         nil,
		"next_run_label":   nil,
		"last_error":       lastError,
		"last_models":      state.LastModels,
		"last_extra":       state.LastExtra,
		"policies":         0,
		"models":           len(doc.Models),
		"current_at":       nil,
		"current_at_label": nil,
		"current":          current,
		"gaps":             gaps,
		"gap_summary":      gapSummary,
		"variant_inherit":  variantInherit,
		"overrides_file":   filepath.Join(usageDir, usage.PricingOverridesFile),
		"policies_file":    filepath.Join(usageDir, usage.PricingPoliciesFile),
		"timeline":         filepath.Join(usageDir, usage.PricingTimelineFile),
		"logs":             logs,
		"msg":              msg,
	}
}

// handlePricingRefresh 处理 POST /pricing/refresh。
//
// 与 Python 一样：起后台取价后立刻返回当前 status() + ok + msg，面板轮询
// GET /pricing 查看结果。取价本身有 45s 的独立超时（见 usage.RefreshPricing）。
func (d *DataPlane) handlePricingRefresh(w http.ResponseWriter, r *http.Request) {
	_ = r
	if !d.startPricingRefresh() {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "价估算已关闭，请先启用"})
		return
	}
	payload := d.pricingStatusPayload()
	payload["ok"] = true
	payload["msg"] = "已开始抓取，稍候刷新查看结果"
	writeJSON(w, http.StatusOK, payload)
}

// startPricingRefresh 在后台跑一次取价；价估算总开关关闭时返回 false。
//
// 取价走 usage.RefreshPricing：singleflight 合并同 URL 的并发请求、45s 超时、
// 成功才原子替换快照。调用方拿到 true 只代表 goroutine 已起，不代表已成功。
func (d *DataPlane) startPricingRefresh() bool {
	settings := d.accountsSettings()
	if !settingsBool(settings, "pricing_enabled", true) {
		return false
	}
	variantInherit := settingsBool(settings, "pricing_variant_inherit", true)
	price := d.usagePricing()
	candidates := d.pricingCandidates(price.Load())
	overrides := price.Overrides()
	dataDir := d.usageDir()
	now := d.pricingNow()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pricingRefreshTimeout)
		defer cancel()
		usage.RefreshPricing(ctx, dataDir, candidates, overrides, variantInherit, now)
	}()
	return true
}

// handlePricingMapping 处理 POST /pricing/mapping：记录/删除一条手填
// 「hub 模型 → OpenRouter id」映射，写入 usage/pricing-overrides.json。
func (d *DataPlane) handlePricingMapping(w http.ResponseWriter, r *http.Request) {
	settings := d.accountsSettings()
	if !settingsBool(settings, "pricing_enabled", true) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "价估算已关闭，请先启用"})
		return
	}
	var payload struct {
		Model string `json:"model"`
		ORID  string `json:"or_id"`
	}
	if err := decodePanelPayload(r, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json", "invalid_request_error")
		return
	}
	model := strings.TrimSpace(payload.Model)
	orID := strings.TrimSpace(payload.ORID)
	if model == "" {
		writeError(w, http.StatusBadRequest, "model is required", "invalid_request_error")
		return
	}
	if orID != "" && !pricingSourcePattern.MatchString(orID) {
		writeError(w, http.StatusBadRequest, "or_id must look like 'vendor/model'", "invalid_request_error")
		return
	}

	// 「known」与 Python 一样只是提示：or_id 是否出现在最近一次取回的
	// OpenRouter 索引（live_index）里；再兜底看当前快照里的 or_id。
	known := false
	if orID != "" {
		known = usage.KnownORID(d.usageDir(), orID)
		if !known {
			doc := d.usagePricing().Load()
			if doc != nil {
				for _, entry := range doc.Models {
					if entry != nil && entry.ORID == orID {
						known = true
						break
					}
				}
			}
		}
	}
	if _, err := usage.SavePricingOverride(d.usageDir(), model, orID); err != nil {
		writeError(w, http.StatusInternalServerError, "write failed: "+err.Error(), "server_error")
		return
	}

	// 与 Python 一致：写入后立刻触发一次取价，让新映射尽快生效（后台执行，不阻塞响应）。
	d.startPricingRefresh()

	msg := ""
	switch {
	case orID == "":
		msg = fmt.Sprintf("已删除 %s 的手填映射，下次取价起按自动匹配", model)
	case known:
		msg = fmt.Sprintf("已记录 %s → %s，正在重新取价", model, orID)
	default:
		msg = fmt.Sprintf("已记录 %s → %s；本次快照里还没看到该条目，取价后仍可能显示未定价", model, orID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "model": model, "or_id": orID, "known": known, "msg": msg,
	})
}

// decodePanelPayload 解一个小 JSON 请求体；空 body 当空对象（Python 的面板惯例）。
func decodePanelPayload(r *http.Request, dst any) error {
	err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// catalogRefreshState 记录每个数据面、每个 realm 上次手动刷新的时刻（30s 冷却）。
type catalogRefreshState struct {
	mu   sync.Mutex
	last map[string]time.Time
}

var catalogRefreshStates sync.Map // *DataPlane -> *catalogRefreshState

func (d *DataPlane) catalogRefresher() *catalogRefreshState {
	if v, ok := catalogRefreshStates.Load(d); ok {
		return v.(*catalogRefreshState)
	}
	actual, _ := catalogRefreshStates.LoadOrStore(d, &catalogRefreshState{last: map[string]time.Time{}})
	return actual.(*catalogRefreshState)
}

// handleCatalogRefresh 处理 POST /catalog/refresh：强制向上游拉一次该 realm 的模型目录。
// 成功/失败都用 200 + ok 标志回答（与 Python 相同）。
func (d *DataPlane) handleCatalogRefresh(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Realm string `json:"realm"`
	}
	if err := decodePanelPayload(r, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json", "invalid_request_error")
		return
	}
	realm := strings.ToLower(strings.TrimSpace(payload.Realm))
	writeJSON(w, http.StatusOK, d.refreshCatalog(realm))
}

// refreshCatalog 主动刷新 workbuddy 的模型缓存，返回 Python refresh_catalog 的结果字段。
func (d *DataPlane) refreshCatalog(realm string) map[string]any {
	if realm != "intl" && realm != "cn" {
		return map[string]any{
			"ok": false, "realm": nil, "source": nil, "count": 0,
			"msg": "realm 必须是 intl 或 cn",
		}
	}
	now := d.pricingNow()
	state := d.catalogRefresher()
	state.mu.Lock()
	wait := catalogRefreshCooldown - now.Sub(state.last[realm])
	if wait > 0 {
		state.mu.Unlock()
		return map[string]any{
			"ok": false, "realm": realm, "source": nil, "count": 0,
			"cooldown": true, "retry_after": math.Round(wait.Seconds()*10) / 10,
			"msg": fmt.Sprintf("刷新太频繁：约 %d 秒后可再试", max(1, int(wait.Seconds()+0.5))),
		}
	}
	// 先登记再拉取：失败也进冷却（与 Python 相同）。
	state.last[realm] = now
	state.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), catalogRefreshTimeout)
	defer cancel()
	d.forceFetchModels()
	models, err := d.upstreamModels(ctx, realm)
	if err != nil || len(models) == 0 {
		if d.logger != nil {
			d.logger.Warn("模型目录刷新失败，已保留现有清单", "realm", realm, "err", err)
		}
		return map[string]any{
			"ok": false, "realm": realm, "source": nil, "count": 0,
			"msg": "上游未返回可用目录（账号不可用或网络异常），已保留现有清单",
		}
	}
	return map[string]any{
		"ok": true, "realm": realm, "source": "remote", "count": len(models),
		"msg": fmt.Sprintf("已从上游 API 更新清单，共 %d 个模型", len(models)),
	}
}

// forceFetchModels 丢弃模型目录缓存，保证紧接着的 upstreamModels 真的打上游。
func (d *DataPlane) forceFetchModels() {
	if d.models != nil {
		d.models.invalidateConfig()
		if d.models.catalog != nil {
			d.models.catalog.Invalidate()
		}
	}
}
