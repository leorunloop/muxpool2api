package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
	"muxpool2api/backend/internal/protocol"
	"muxpool2api/backend/internal/provider/workbuddy"
	"muxpool2api/backend/internal/updater"
	"muxpool2api/backend/internal/usage"

	"golang.org/x/sync/singleflight"
)

// 数据面常量，取值按当前规范。
const (
	// headerPanelToken 是面板会话头名。
	headerPanelToken = "X-Panel-Token" //nolint:gosec // 这是 HTTP 头名，不是凭据
	// keyRealm 是账号/密钥绑定的 realm 字段。
	keyRealm = "realm"
	// 默认请求体上限（字节）。
	defaultMaxPayload = 64 << 20
	// 上游调用整体超时。
	defaultUpstreamTimeout = 300 * time.Second
	// 单账号最多尝试次数（含刷新后重试）。
	maxAttemptsPerAccount = 2
	// 一次请求最多切换的账号数。
	maxAccountSwitches = 3
)

// DataPlane 承载 M2 接管的数据面：WorkBuddy 主通道与账号/密钥治理。
type DataPlane struct {
	cfg       *config.Config
	pool      *core.Pool
	gov       *core.Governor
	settings  *core.Settings
	sessions  *core.Sessions
	registry  *netx.Registry
	client    *workbuddy.Client
	refresher *core.Refresher
	logger    *slog.Logger
	now       func() time.Time

	mu       sync.Mutex
	inflight map[string]int
	models   *modelCatalog
	// upstreamOverride 是测试/自建网关用的上游完整地址覆盖。
	upstreamOverride string

	// usageLedger 是 usage.jsonl 的增量索引（按 size+mtime 复用，同一 inode
	// 的纯追加只解析新增字节）。
	usageLedgerOnce sync.Once
	usageLedger     *usage.Ledger
	// usageSink 是 usage.jsonl 的进程内追加器单例（懒建，见 usageStore）。
	usageStoreOnce sync.Once
	usageSink      *usage.Store

	// usageCache 是 /usage* 响应的有界字节缓存（按账本状态拼键），
	// usageFlight 合并同一键的并发聚合（singleflight）。
	usageCacheOnce sync.Once
	usageCache     *usageResponseCache
	usageFlight    singleflight.Group

	// updates 是 /updates* 的更新服务（懒建单例）；测试可提前注入。
	updatesOnce sync.Once
	updates     *updater.Service

	// autoRouterInst 是全局自动池调度器的进程内单例；配置在每次调度前
	// 用 settings.json 的最新 auto_pool 段覆盖（见 handleAutoDataPlane）。
	autoRouterOnce sync.Once
	autoRouterInst *autoRouter
	// autoCatalogOnce 保证 WorkBuddy 模型目录快照只向账号池注入一次。
	autoCatalogOnce sync.Once
}

// NewDataPlane 构造数据面。
func NewDataPlane(
	cfg *config.Config,
	pool *core.Pool,
	gov *core.Governor,
	settings *core.Settings,
	sessions *core.Sessions,
	registry *netx.Registry,
	logger *slog.Logger,
) *DataPlane {
	if logger == nil {
		logger = slog.Default()
	}
	if registry == nil {
		registry = netx.NewRegistry()
	}
	dp := &DataPlane{
		cfg:       cfg,
		pool:      pool,
		gov:       gov,
		settings:  settings,
		sessions:  sessions,
		registry:  registry,
		client:    workbuddy.NewClient(registry),
		refresher: core.NewRefresher(nil),
		logger:    logger,
		now:       time.Now,
		inflight:  make(map[string]int),
	}
	dp.refresher.ClientFor = func(acc *core.Account) (*http.Client, error) {
		if acc == nil || dp.registry == nil {
			return nil, nil
		}
		p, err := dp.registry.Pool(netx.PoolConfig{
			AccountUID:       acc.UID,
			CredentialDigest: workbuddy.CredentialDigest(acc.AccessToken),
			Proxy:            acc.Proxy,
			Timeout:          30 * time.Second,
		})
		if err != nil {
			return nil, err
		}
		return p.HTTPClient(), nil
	}
	dp.models = newModelCatalog(cfg, logger)
	return dp
}

// Close 释放连接池。
func (d *DataPlane) Close() {
	d.closeMediaState()
	quworkReleaseService(d)
	codeartsReleaseService(d)
	tasksClose(d)
	d.updatesClose()
	if d.registry != nil {
		d.registry.CloseAll()
	}
}

// apiKeyRecord 是 settings.api_keys 中一条密钥记录。
type apiKeyRecord struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Key              string   `json:"key"`
	Realm            string   `json:"realm"`
	Models           []string `json:"models"`
	Accounts         []string `json:"accounts"`
	ConcurrencyLimit int      `json:"concurrency_limit"`
}

// handlesPath 报告该路径是否由 Go 数据面接管。
func (d *DataPlane) handlesPath(path string) bool {
	if isMediaPath(path) {
		return true
	}
	if _, ok := chatPathKind(path); ok {
		return true
	}
	if protocol.IsResponsesPath(path) || protocol.IsResponsesCompactPath(path) {
		return true
	}
	if protocol.IsMessagesPath(path) || protocol.IsMessagesCountTokensPath(path) {
		return true
	}
	if isUsagePath(path) || isCreditsPath(path) || isPricingPath(path) {
		return true
	}
	switch path {
	case "/v1/models", "/models", "/realm", "/accounts", "/accounts/export",
		"/accounts/set", "/accounts/set-all", "/accounts/product", "/accounts/delete",
		"/accounts/refresh", "/accounts/test", "/accounts/import",
		"/accounts/add-api-key",
		"/accounts/login/start", "/accounts/login/poll", "/accounts/login/cancel",
		proxySlotsPath, proxySlotsSavePath, proxySlotsTestPath, proxyDiscoverPath:
		return true
	}
	return false
}

// 路径种类。
type pathKind int

const (
	// kindChat 是 chat/completions 系列。
	kindChat pathKind = iota
	// kindCompletions 是旧版 completions 系列。
	kindCompletions
)

// chatPathKind 解析 chat 与 completions 路径。
func chatPathKind(path string) (pathKind, bool) {
	switch path {
	case "/v1/chat/completions", "/chat/completions":
		return kindChat, true
	case "/v1/completions", "/completions":
		return kindCompletions, true
	}
	return 0, false
}

// Route 尝试处理请求；返回 false 表示未命中任何数据面路径。
func (d *DataPlane) Route(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	// 桌面客户端凭据导入（/accounts/import/desktop）由 atrest 模块自己鉴权。
	if d.atrestRoute(w, r) {
		return true
	}
	// 任务/活动/调度器与账号任务路由（模块内部会复核面板会话）。
	if d.tasksRoute(w, r) {
		return true
	}
	// 六个客户端的配置读写（/agents*）。
	if path == "/agents" || strings.HasPrefix(path, "/agents/") {
		return d.agentsRoute(w, r)
	}
	// 更新检查与安装/回滚（/updates*）。
	if path == "/updates" || strings.HasPrefix(path, "/updates/") {
		return d.updatesRoute(w, r)
	}
	// QuWork 管理路由（面板闸门已在 Gateway.route 过了）。
	if path == "/quwork" || strings.HasPrefix(path, "/quwork/") {
		return d.quworkAdminRoute(w, r)
	}
	// 豆包工作管理路由（面板闸门已在 Gateway.route 过了）。
	if path == "/doubaowork" || strings.HasPrefix(path, "/doubaowork/") {
		return d.doubaoworkAdminRoute(w, r)
	}
	// Pinned 路由：/u/<ref>/v1/...
	if ref, rest, ok := splitPinned(path); ok {
		return d.handlePinned(w, r, ref, rest)
	}
	// 媒体路由必须在 realm 闸门之前：签名 content 请求不带 API Key，
	// 媒体 realm 取自 settings.media.realm 而非 active realm。
	if isMediaPath(path) {
		return d.mediaRoute(w, r)
	}
	if !d.handlesPath(path) {
		return false
	}
	// 非 WorkBuddy realm 的已迁移通道（codearts）由 Go 原生处理，其余交回 Python。
	record := d.matchRecord(apiToken(r))
	realm := d.realmFor(r, record)
	if realm == realmAuto {
		// 虚拟出口 auto：模型目录跨通道聚合，推理路径交给自动池调度器
		// （含首字节写出前的跨通道 Failover）；控制面路径与通道无关，
		// 继续走下面的通用分派。
		if path == "/v1/models" || path == "/models" {
			d.handleAutoModels(w, r)
			return true
		}
		if isAutoDataPath(path) {
			d.handleAutoDataPlane(w, r, record)
			return true
		}
	}
	if realmIsWorkBuddy(realm) || d.isControlPath(path) {
		d.dispatch(w, r)
		return true
	}
	if realm == realmCodeArts && d.codeartsDataPlane(w, r, nil) {
		return true
	}
	if realm == realmQuWork && d.quworkDataPlane(w, r, nil) {
		return true
	}
	if realm == realmDoubaoWork && d.doubaoworkDataPlane(w, r, nil) {
		return true
	}
	if realm == realmTrae && d.traeDataPlane(w, r, nil) {
		return true
	}
	return false
}

// isControlPath 报告是否控制面路径（不参与 realm 分流）。
func (d *DataPlane) isControlPath(path string) bool {
	// 模型目录跟随 realm：非 WorkBuddy realm 的 /v1/models、/models 必须交回 Python。
	if path == "/v1/models" || path == "/models" {
		return false
	}
	if _, ok := chatPathKind(path); ok {
		return false
	}
	if protocol.IsResponsesPath(path) || protocol.IsResponsesCompactPath(path) ||
		protocol.IsMessagesPath(path) || protocol.IsMessagesCountTokensPath(path) {
		return false
	}
	return true
}

// dispatch 按路径分发。
func (d *DataPlane) dispatch(w http.ResponseWriter, r *http.Request) {
	if d.mediaRoute(w, r) {
		return
	}
	path := r.URL.Path
	if kind, ok := chatPathKind(path); ok {
		d.handleChat(w, r, kind)
		return
	}
	switch {
	case protocol.IsResponsesCompactPath(path):
		d.handleResponsesCompact(w, r)
	case protocol.IsResponsesPath(path):
		d.handleResponses(w, r)
	case protocol.IsMessagesCountTokensPath(path):
		d.handleMessagesCount(w, r)
	case protocol.IsMessagesPath(path):
		d.handleMessages(w, r)
	case path == "/v1/models" || path == "/models":
		d.handleModels(w, r)
	case path == "/realm":
		d.handleRealm(w, r)
	case isUsagePath(path):
		d.handleUsage(w, r)
	default:
		if isCreditsPath(path) {
			d.handleCredits(w, r)
			return
		}
		if isPricingPath(path) {
			d.handlePricingRoute(w, r)
			return
		}
		if d.routeProxy(w, r, path) {
			return
		}
		if d.routeLogin(w, r, path) {
			return
		}
		d.routeAccounts(w, r, path)
	}
}

// splitPinned 解析 /u/<ref>/v1/... 前缀。
func splitPinned(path string) (ref, rest string, ok bool) {
	if !strings.HasPrefix(path, "/u/") {
		return "", "", false
	}
	tail := strings.TrimPrefix(path, "/u/")
	idx := strings.Index(tail, "/")
	if idx <= 0 {
		return "", "", false
	}
	ref = tail[:idx]
	rest = tail[idx:]
	if !strings.HasPrefix(rest, "/v1/") {
		return "", "", false
	}
	return ref, rest, true
}

// handlePinned 解析 pinned 引用并把请求钉在单个账号上。
// 返回 false 表示该请求未命中任何 pinned 数据路径。
func (d *DataPlane) handlePinned(w http.ResponseWriter, r *http.Request, ref, rest string) bool {
	acc, status, err := d.resolvePinned(ref)
	if err != nil {
		// codearts/quwork 账号在独立目录里，不在 WorkBuddy 的 pool 中，回退解析。
		if ca, _, cerr := d.codeartsPinnedAccount(ref); cerr == nil {
			acc = ca
		} else if qa, _, qerr := d.quworkPinnedAccount(ref); qerr == nil {
			acc = qa
		} else if da, _, derr := d.doubaoworkPinnedAccount(ref); derr == nil {
			acc = da
		} else if ta, _, terr := d.traePinnedAccount(ref); terr == nil {
			acc = ta
		} else {
			writeError(w, status, err.Error(), errorTypeFor(status))
			return true
		}
	}
	if acc.Realm == realmCodeArts {
		return d.codeartsDataPlane(w, r, acc)
	}
	if acc.Realm == realmQuWork {
		clone := r.Clone(r.Context())
		clone.URL.Path = rest
		clone.RequestURI = rest
		return d.quworkDataPlane(w, clone, acc)
	}
	if acc.Realm == realmDoubaoWork {
		clone := r.Clone(r.Context())
		clone.URL.Path = rest
		clone.RequestURI = rest
		return d.doubaoworkDataPlane(w, clone, acc)
	}
	if acc.Realm == realmTrae {
		clone := r.Clone(r.Context())
		clone.URL.Path = rest
		clone.RequestURI = rest
		return d.traeDataPlane(w, clone, acc)
	}
	// pinned 账号不属于 WorkBuddy realm（如 codearts）时，Go 侧没有任何可用的
	// 上游契约，交回 Python 处理，避免拿非 WorkBuddy 账号打 WorkBuddy 上游。
	if !realmIsWorkBuddy(acc.Realm) {
		return false
	}
	clone := r.Clone(r.Context())
	clone.URL.Path = rest
	clone.RequestURI = rest
	if rest == "/v1/models" || rest == "/models" {
		d.handlePinnedModels(w, clone, acc)
		return true
	}
	if kind, ok := chatPathKind(rest); ok {
		d.handleChatPinned(w, clone, kind, acc)
		return true
	}
	if protocol.IsResponsesCompactPath(rest) {
		d.handleResponsesCompactPinned(w, clone, acc)
		return true
	}
	if protocol.IsResponsesPath(rest) {
		d.handleResponsesPinned(w, clone, acc)
		return true
	}
	if protocol.IsMessagesCountTokensPath(rest) {
		d.handleMessagesCountPinned(w, clone, acc)
		return true
	}
	if protocol.IsMessagesPath(rest) {
		d.handleMessagesPinned(w, clone, acc)
		return true
	}
	writeError(w, http.StatusNotFound, "not found", "not_found_error")
	return true
}

// resolvePinned 按 uid > nickname > uid 前缀 解析账号。
func (d *DataPlane) resolvePinned(ref string) (*core.Account, int, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, http.StatusNotFound, errors.New("no such account")
	}
	if acc := d.pool.Get(ref); acc != nil {
		return acc, 0, nil
	}
	var byNick, byPrefix []*core.Account
	for _, acc := range d.pool.Accounts() {
		if acc.Nickname != "" && acc.Nickname == ref {
			byNick = append(byNick, acc)
		}
		if strings.HasPrefix(acc.UID, ref) {
			byPrefix = append(byPrefix, acc)
		}
	}
	if len(byNick) == 1 {
		return byNick[0], 0, nil
	}
	if len(byNick) > 1 {
		return nil, http.StatusConflict, errors.New("ambiguous account reference")
	}
	if len(byPrefix) == 1 {
		return byPrefix[0], 0, nil
	}
	if len(byPrefix) > 1 {
		return nil, http.StatusConflict, errors.New("ambiguous account reference")
	}
	return nil, http.StatusNotFound, errors.New("no such account")
}

// errorTypeFor 把状态码映射成统一错误 type。
func errorTypeFor(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusConflict:
		return "conflict_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusRequestEntityTooLarge:
		return "invalid_request_error"
	default:
		return "api_error"
	}
}

// normalizeRealmAlias 把前端/外部传来的通道别名收敛到内部标准 realm。
func normalizeRealmAlias(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "workbuddy-cn":
		return core.RealmCN
	case "workbuddy-intl":
		return core.RealmIntl
	default:
		return v
	}
}

// realmFor 按优先级解析目标 realm：查询参数 > 密钥绑定 > X-Realm > active_realm.json。
func (d *DataPlane) realmFor(r *http.Request, record *apiKeyRecord) string {
	if v := normalizeRealmAlias(r.URL.Query().Get("realm")); v != "" {
		return v
	}
	if record != nil && strings.TrimSpace(record.Realm) != "" {
		return normalizeRealmAlias(record.Realm)
	}
	if v := normalizeRealmAlias(r.Header.Get("X-Realm")); v != "" {
		return v
	}
	if v := normalizeRealmAlias(d.activeRealm()); v != "" {
		return v
	}
	return core.RealmIntl
}

// activeRealm 读取 accounts/active_realm.json 的 realm 字段；该文件缺失或
// 损坏时退回 settings.json 里的 active_realm 镜像。
func (d *DataPlane) activeRealm() string {
	if d.cfg == nil || d.cfg.AccountsDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(d.cfg.AccountsDir, "active_realm.json"))
	if err == nil {
		var payload struct {
			Realm string `json:"realm"`
		}
		if json.Unmarshal(raw, &payload) == nil {
			if realm := strings.TrimSpace(payload.Realm); realm != "" {
				return realm
			}
		}
	}
	return d.realmFromSettings()
}

// realmIsWorkBuddy 报告该 realm 是否由 Go 接管。
func realmIsWorkBuddy(realm string) bool {
	switch normalizeRealmAlias(realm) {
	case core.RealmIntl, core.RealmCN, "":
		return true
	default:
		return false
	}
}

// maxPayload 返回请求体上限。
func (d *DataPlane) maxPayload() int64 {
	if d.cfg != nil && d.cfg.MaxPayloadBytes > 0 {
		return d.cfg.MaxPayloadBytes
	}
	return defaultMaxPayload
}

// readBody 读取并限制请求体大小。
func (d *DataPlane) readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	limit := d.maxPayload()
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read body failed", "invalid_request_error")
		return nil, false
	}
	if int64(len(body)) > limit {
		writeError(w, http.StatusRequestEntityTooLarge, "payload too large", "invalid_request_error")
		return nil, false
	}
	return body, true
}

// acquireKey 统计密钥并发；超过 concurrency_limit 返回 false。
func (d *DataPlane) acquireKey(record *apiKeyRecord) bool {
	if record == nil || record.ConcurrencyLimit <= 0 {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	id := record.ID
	if id == "" {
		id = record.Key
	}
	if d.inflight[id] >= record.ConcurrencyLimit {
		return false
	}
	d.inflight[id]++
	return true
}

// releaseKey 释放并发计数。
func (d *DataPlane) releaseKey(record *apiKeyRecord) {
	if record == nil || record.ConcurrencyLimit <= 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	id := record.ID
	if id == "" {
		id = record.Key
	}
	if d.inflight[id] > 0 {
		d.inflight[id]--
	}
	if d.inflight[id] == 0 {
		delete(d.inflight, id)
	}
}

// jsonError 输出 OpenAI 风格错误。
func (d *DataPlane) jsonError(w http.ResponseWriter, status int, message string) {
	writeError(w, status, message, errorTypeFor(status))
}

// presence 判断字符串是否是有效 JSON 对象。
func isJSONObject(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '{'
}

// intFrom 读取 map 中的整数值。
func intFrom(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	}
	return 0
}

// ctxDone 报告上下文是否已取消。
func ctxDone(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// ensure fmt 被使用（日志格式化）。
var _ = fmt.Sprintf
