package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
	"muxpool2api/backend/internal/provider/workbuddy"
	"muxpool2api/backend/internal/usage"
)

// creditsSweepRunning 是进程内的全池积分刷新单飞锁，实现// _CREDITS_SWEEP_RUNNING + _credits_sweep_begin/end。单账号刷新不走它。
var creditsSweepRunning atomic.Bool

// isCreditsPath 报告是否 M3 额度/扫描路由。此处只认五个 URL；其中
// /accounts/credits 与 /accounts/credits/detail 同时承载 GET 和 POST。
func isCreditsPath(path string) bool {
	switch path {
	case "/accounts/credits",
		"/accounts/credits/fetch",
		"/accounts/credits/detail",
		"/accounts/credits/grants",
		"/quota-scan/run":
		return true
	default:
		return false
	}
}

// handleCredits 按路径与方法分派 M3 额度与 quota-scan 请求。
func (d *DataPlane) handleCredits(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	switch r.URL.Path {
	case "/accounts/credits":
		switch r.Method {
		case http.MethodGet:
			d.handleCreditsGetAll(w, r)
		case http.MethodPost:
			d.handleCreditsFetch(w, r)
		default:
			writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
		}
	case "/accounts/credits/fetch":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
			return
		}
		d.handleCreditsFetch(w, r)
	case "/accounts/credits/detail":
		switch r.Method {
		case http.MethodGet:
			d.handleCreditsDetailGet(w, r)
		case http.MethodPost:
			d.handleCreditsDetailPost(w, r)
		default:
			writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
		}
	case "/accounts/credits/grants":
		if r.Method != http.MethodGet {
			writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
			return
		}
		accounts := make([]*core.Account, 0)
		if d.pool != nil {
			accounts = d.pool.Accounts()
		}
		writeJSON(w, http.StatusOK, usage.CreditGrants(accounts, d.usageDir(), d.creditNow()))
	case "/quota-scan/run":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
			return
		}
		d.handleQuotaScanRun(w, r)
	default:
		writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
	}
}

func (d *DataPlane) creditAccountsDir() string {
	if d.cfg != nil && strings.TrimSpace(d.cfg.AccountsDir) != "" {
		return d.cfg.AccountsDir
	}
	if d.pool != nil {
		return d.pool.Dir()
	}
	return ""
}

func (d *DataPlane) creditNow() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

// creditAccountViews 实现account_views(): 空池返回 []，不是 null。
func (d *DataPlane) creditAccountViews() []map[string]any {
	views := make([]map[string]any, 0)
	if d.pool == nil {
		return views
	}
	for _, acc := range d.pool.Accounts() {
		if acc != nil {
			views = append(views, d.accountPublicView(acc))
		}
	}
	return views
}

// creditsDecodePayload 按当前规范_read_payload 的额度路由口径：空体、
// 合法但非对象的 JSON 都按 {} 处理；非法 JSON 返回 400 "invalid JSON body"。
func creditsDecodePayload(w http.ResponseWriter, r *http.Request, dst *map[string]any) bool {
	*dst = map[string]any{}
	if r.Body == nil {
		return true
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large", "invalid_request_error")
		} else {
			writeError(w, http.StatusBadRequest, "invalid JSON body", "invalid_request_error")
		}
		return false
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return true
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body", "invalid_request_error")
		return false
	}
	if obj, ok := parsed.(map[string]any); ok {
		*dst = obj
	}
	return true
}

// creditsTruthy 近似 Python 的真值判断；用于复刻 uid / realm / refresh
// 这几个「按 truthiness 分支」的参数语义。
func creditsTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	default:
		return true
	}
}

// creditPyString 为str() 的轻量近似，足够还原 uids 中的 str(x)。
func creditPyString(value any) string {
	switch v := value.(type) {
	case nil:
		return "None"
	case bool:
		if v {
			return "True"
		}
		return "False"
	case float64:
		text := fmt.Sprintf("%v", v)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
		return text
	default:
		return fmt.Sprint(value)
	}
}

func creditClipRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

// creditsFetchOptions 为某个账号构造额度取数环境：HTTP 客户端必须来自该账号
// 的 netx registry 隔离池。测试可通过 d.upstreamOverride 指向 httptest。
func (d *DataPlane) creditsFetchOptions(acc *core.Account) usage.CreditFetchOptions {
	opts := usage.CreditFetchOptions{
		AccountsDir: d.creditAccountsDir(),
		UsageDir:    d.usageDir(),
		Now:         d.creditNow(),
	}
	if d.pool != nil {
		opts.Save = func(target *core.Account) error { return d.pool.Save(target) }
	}
	if d.registry != nil && acc != nil {
		if transport, err := d.registry.Pool(netx.PoolConfig{
			AccountUID:       acc.UID,
			CredentialDigest: workbuddy.CredentialDigest(acc.AccessToken),
			Proxy:            acc.Proxy,
		}); err == nil {
			opts.Client = transport.HTTPClient()
		}
	}
	if base := strings.TrimRight(strings.TrimSpace(d.upstreamOverride), "/"); base != "" {
		opts.BillingBaseURL = base
		opts.ChatBaseURL = base
	}
	if d.refresher != nil && d.pool != nil {
		opts.Refresh = func(ctx context.Context) (bool, error) {
			return d.refresher.Refresh(ctx, d.pool, acc)
		}
	}
	return opts
}

func (d *DataPlane) sweepCredits(ctx context.Context, targets []*core.Account, paced bool) []map[string]any {
	return usage.SweepAccountCredits(ctx, targets, usage.CreditSweepOptions{
		Paced: paced,
		Fetch: func(ctx context.Context, acc *core.Account) map[string]any {
			return usage.FetchAccountCredits(ctx, acc, d.creditsFetchOptions(acc))
		},
	})
}

func (d *DataPlane) handleCreditsGetAll(w http.ResponseWriter, r *http.Request) {
	targets := make([]*core.Account, 0)
	if d.pool != nil {
		targets = d.pool.Accounts()
	}
	busy := !creditsSweepRunning.CompareAndSwap(false, true)
	if !busy {
		defer creditsSweepRunning.Store(false)
		_ = d.sweepCredits(r.Context(), targets, true)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts": d.creditAccountViews(),
		"busy":     busy,
	})
}

func (d *DataPlane) handleCreditsFetch(w http.ResponseWriter, r *http.Request) {
	if !d.accountsPoolReady(w) {
		return
	}
	payload := map[string]any{}
	if !creditsDecodePayload(w, r, &payload) {
		return
	}
	rawUIDs, hasUIDs := payload["uids"]
	if hasUIDs {
		if _, ok := rawUIDs.([]any); !ok {
			writeError(w, http.StatusBadRequest, "uids must be a list", "invalid_request_error")
			return
		}
	}

	targets := make([]*core.Account, 0)
	switch {
	case creditsTruthy(payload["uid"]):
		if uid, ok := payload["uid"].(string); ok {
			targets = append(targets, d.pool.Get(uid))
		} else {
			targets = append(targets, nil)
		}
	case hasUIDs:
		seen := make(map[string]bool)
		for _, rawUID := range rawUIDs.([]any) {
			if !creditsTruthy(rawUID) {
				continue
			}
			uid := creditPyString(rawUID)
			if seen[uid] {
				continue
			}
			seen[uid] = true
			targets = append(targets, d.pool.Get(uid))
		}
	case creditsTruthy(payload["realm"]):
		realm, isString := payload["realm"].(string)
		normalized := normalizeRealmAlias(realm)
		if isString && normalized == "all" {
			targets = append(targets, d.pool.Accounts()...)
		} else if isString && normalized != "" {
			for _, acc := range d.pool.Accounts() {
				if acc != nil && strings.EqualFold(acc.Realm, normalized) {
					targets = append(targets, acc)
				}
			}
		}
	default:
		targets = append(targets, d.pool.Accounts()...)
	}

	group := strings.TrimSpace(creditPyString(payload["group"]))
	if value, exists := payload["group"]; !exists || !creditsTruthy(value) {
		group = ""
	}
	if group != "" {
		filtered := make([]*core.Account, 0, len(targets))
		for _, acc := range targets {
			if acc != nil && usage.CreditAccountMatchesGroup(acc, group) {
				filtered = append(filtered, acc)
			}
		}
		targets = filtered
	}

	multi := 0
	for _, acc := range targets {
		if acc != nil {
			multi++
		}
	}
	if multi > 1 && !creditsSweepRunning.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusOK, map[string]any{
			"results":  []map[string]any{},
			"accounts": d.creditAccountViews(),
			"busy":     true,
		})
		return
	}
	if multi > 1 {
		defer creditsSweepRunning.Store(false)
	}
	results := d.sweepCredits(r.Context(), targets, multi > 1)
	writeJSON(w, http.StatusOK, map[string]any{
		"results":  results,
		"accounts": d.creditAccountViews(),
	})
}

func (d *DataPlane) handleCreditsDetailGet(w http.ResponseWriter, r *http.Request) {
	if d.pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "账号池未初始化"})
		return
	}
	uid := r.URL.Query().Get("uid")
	refreshRaw := r.URL.Query().Get("refresh")
	refresh := refreshRaw == "1" || refreshRaw == "true" || refreshRaw == "yes"
	var account *core.Account
	if uid != "" {
		account = d.pool.Get(uid)
	}
	if account == nil {
		accounts := d.pool.Accounts()
		if len(accounts) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "未找到指定账号"})
			return
		}
		account = accounts[0]
	}
	d.writeCreditDetail(w, r, account, refresh)
}

func (d *DataPlane) handleCreditsDetailPost(w http.ResponseWriter, r *http.Request) {
	payload := map[string]any{}
	if !creditsDecodePayload(w, r, &payload) {
		return
	}
	if d.pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "账号池未初始化"})
		return
	}
	refresh := true
	if value, exists := payload["refresh"]; exists {
		refresh = creditsTruthy(value)
	}
	var account *core.Account
	if creditsTruthy(payload["uid"]) {
		if uid, ok := payload["uid"].(string); ok {
			account = d.pool.Get(uid)
		}
	}
	if account == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "未找到指定账号"})
		return
	}
	d.writeCreditDetail(w, r, account, refresh)
}

func (d *DataPlane) writeCreditDetail(w http.ResponseWriter, r *http.Request, account *core.Account, refresh bool) {
	credits := usage.CreditsMap(account.Credits)
	packages := false
	if credits != nil {
		packages = creditsTruthy(credits["packages"])
	}
	if refresh || !creditsTruthy(account.Credits) || !packages {
		result := usage.FetchAccountCredits(r.Context(), account, d.creditsFetchOptions(account))
		if !creditsTruthy(result["ok"]) {
			message := any("获取积分明细失败")
			if value, exists := result["error"]; exists {
				message = value
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":       false,
				"uid":      account.UID,
				"nickname": account.Nickname,
				"realm":    account.Realm,
				"credits":  account.Credits,
				"error":    message,
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"uid":      account.UID,
		"nickname": account.Nickname,
		"realm":    account.Realm,
		"credits":  account.Credits,
	})
}

func (d *DataPlane) handleQuotaScanRun(w http.ResponseWriter, r *http.Request) {
	if !d.accountsPoolReady(w) {
		return
	}
	opts := usage.QuotaRunOptions{
		QuotaScanOptions: usage.QuotaScanOptions{
			AccountsDir: d.creditAccountsDir(),
			Now:         d.creditNow(),
			Force:       true,
		},
		Probe: d.probeQuotaModel,
	}
	if d.refresher != nil {
		opts.Refresh = func(ctx context.Context, acc *core.Account) error {
			_, err := d.refresher.Refresh(ctx, d.pool, acc)
			return err
		}
	}
	if d.logger != nil {
		opts.Log = func(message string) {
			d.logger.Info(message, "tag", "scheduler")
		}
	}
	sent := 0
	var failed any
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				failed = recovered
			}
		}()
		sent = usage.RunQuotaScan(r.Context(), d.pool, opts)
	}()
	if failed != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("quota scan failed: %v", failed), "server_error")
		return
	}
	message := "没有需要查询的配额线（未勾选模型或都已到下一次查询时刻）"
	if sent > 0 {
		message = fmt.Sprintf("已查询 %d 条配额线", sent)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"sent": sent,
		"msg":  message,
	})
}

// probeQuotaModel 是 quota_scan 的最小探测请求：沿用该账号的 netx 隔离客户端
// 与身份头，body 走与 chat 相同的清洗管线。
func (d *DataPlane) probeQuotaModel(ctx context.Context, account *core.Account, model string) (bool, float64, string) {
	if account == nil {
		return false, 0, "账号为空"
	}
	client := d.client
	if client == nil && d.registry != nil {
		client = workbuddy.NewClient(d.registry)
	}
	if client == nil {
		return false, 0, "额度查询缺少 HTTP 客户端"
	}
	raw, err := json.Marshal(map[string]any{
		"model":            model,
		"messages":         []any{map[string]any{"role": "user", "content": usage.QuotaWindowProbePrompt}},
		"stream":           true,
		"max_tokens":       usage.QuotaWindowProbeTokens,
		"reasoning_effort": "none",
	})
	if err != nil {
		return false, 0, "构造请求失败: " + err.Error()
	}
	prepared, err := d.prepareChatBody(raw)
	if err != nil {
		return false, 0, "构造请求失败: " + err.Error()
	}
	identity := d.buildIdentity(account, account.Realm, nil)
	resp, err := client.Do(ctx, workbuddy.Request{
		Account:  account,
		Identity: identity,
		Body:     prepared.Body,
		Timeout:  60 * time.Second,
		BaseURL:  d.upstreamOverride,
	})
	if err != nil {
		return false, 0, creditClipRunes(err.Error(), 200)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return true, 0, ""
	}
	detailBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 600))
	detail := string(detailBytes)
	if resp.StatusCode == http.StatusTooManyRequests {
		resetAt, _ := usage.QuotaParseRateLimitReset(detail)
		return false, resetAt, creditClipRunes(detail, 200)
	}
	return false, 0, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, creditClipRunes(detail, 120))
}
