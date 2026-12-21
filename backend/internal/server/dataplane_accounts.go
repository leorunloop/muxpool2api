package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/protocol"
	"muxpool2api/backend/internal/provider/workbuddy"
)

// 账号控制面常量。
const (
	// accountProbeDefaultModel 按当前规范 TEST_MODEL_DEFAULT。
	accountProbeDefaultModel = "deepseek-v4.1-flash"
	// accountProbeTimeout 是 /accounts/test 单次上游最小会话探测的超时。
	accountProbeTimeout = 25 * time.Second
	// accountProbeBodyLimit 限制探测时读取的上游响应体大小。
	accountProbeBodyLimit = 128 << 10
	// accountNoteMaxRunes 按当前规范备注长度一致。
	accountNoteMaxRunes = 200
	// accountGroupMaxRunes 按当前规范分组长度一致。
	accountGroupMaxRunes = 64
)

// accountsAPIError 是账号控制面内部的校验错误，带 HTTP 状态码。
type accountsAPIError struct {
	status  int
	message string
	typ     string
}

// newAccountsAPIError 构造一个错误，type 按状态码统一映射。
func newAccountsAPIError(status int, message string) *accountsAPIError {
	return &accountsAPIError{status: status, message: message, typ: errorTypeFor(status)}
}

// Error 实现 error 接口。
func (e *accountsAPIError) Error() string { return e.message }

// writeAccountsAPIError 输出统一错误体。
func (d *DataPlane) writeAccountsAPIError(w http.ResponseWriter, apiErr *accountsAPIError) {
	writeError(w, apiErr.status, apiErr.message, apiErr.typ)
}

// routeAccounts 分派 /accounts 控制面路由。
//
// 每个入口同时保留可直接调用的两参数方法；这里仅按路径转发，便于
// DataPlane.dispatch 统一接入。
func (d *DataPlane) routeAccounts(w http.ResponseWriter, r *http.Request, path string) {
	switch path {
	case "/accounts":
		d.handleAccounts(w, r)
	case "/accounts/export":
		d.handleAccountsExport(w, r)
	case "/accounts/set":
		d.handleAccountSet(w, r)
	case "/accounts/set-all":
		d.handleAccountSetAll(w, r)
	case "/accounts/product":
		d.handleAccountProduct(w, r)
	case "/accounts/delete":
		d.handleAccountDelete(w, r)
	case "/accounts/refresh":
		d.handleAccountRefresh(w, r)
	case "/accounts/test":
		d.handleAccountTest(w, r)
	case "/accounts/import":
		d.handleAccountImport(w, r)
	case "/accounts/add-api-key":
		d.handleAccountAddAPIKey(w, r)
	default:
		writeError(w, http.StatusNotFound, "unknown account endpoint", "not_found_error")
	}
}

// accountsAuthorized 校验面板会话；所有账号控制面入口先调用它。
func (d *DataPlane) accountsAuthorized(w http.ResponseWriter, r *http.Request) bool {
	if d.sessions == nil || !d.sessions.Valid(panelToken(r)) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return false
	}
	return true
}

// accountsRequireMethod 校验请求方法；与现有 Go 数据面一致，方法不符返回 404。
func accountsRequireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method != method {
		writeError(w, http.StatusNotFound, "not found", "not_found_error")
		return false
	}
	return true
}

// accountsPoolReady 报告账号池是否可用。
func (d *DataPlane) accountsPoolReady(w http.ResponseWriter) bool {
	if d.pool == nil {
		writeError(w, http.StatusServiceUnavailable, "account pool unavailable", "api_error")
		return false
	}
	return true
}

// accountsDecodeJSON 读取有上限的 JSON 请求体，拒绝非法 JSON 与尾随内容。
func accountsDecodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil {
		writeError(w, http.StatusBadRequest, "invalid json body", "invalid_request_error")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large", "invalid_request_error")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid json body", "invalid_request_error")
		return false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid json body", "invalid_request_error")
		return false
	}
	return true
}

// accountsFirstRunes 取字符串前 n 个字符（按 rune，避免截断多字节字符）。
func accountsFirstRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// accountsMaskToken 按面板规则脱敏凭证：只回前 6 位加 "***"。
func accountsMaskToken(token string) string {
	if token == "" {
		return ""
	}
	return accountsFirstRunes(token, 6) + "***"
}

// accountsMaskProxy 把代理 URL 的 userinfo 脱敏成 "***:***@"，其余部分保持原样。
func accountsMaskProxy(proxy string) string {
	raw := strings.TrimSpace(proxy)
	if raw == "" {
		return ""
	}
	idx := strings.Index(raw, "://")
	if idx < 0 {
		return raw
	}
	rest := raw[idx+3:]
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return raw
	}
	return raw[:idx+3] + "***:***@" + rest[at+1:]
}

// accountsCredentialMask 按当前规范 credential_mask：仅静态 Key 有值。
func accountsCredentialMask(acc *core.Account) string {
	if acc == nil || !acc.IsAPIKey() {
		return ""
	}
	head := acc.AccessToken
	if idx := strings.Index(head, "."); idx >= 0 {
		head = head[:idx]
	}
	if head == "" {
		return "***"
	}
	return head + ".***"
}

// accountPublicView 生成脱敏后的账号公共视图。
func (d *DataPlane) accountPublicView(acc *core.Account) map[string]any {
	now := time.Now()
	if d.now != nil {
		now = d.now()
	}
	nickname := strings.TrimSpace(acc.Nickname)
	if nickname == "" {
		nickname = accountsFirstRunes(acc.UID, 8)
	}
	disabled := make([]string, len(acc.DisabledModels))
	copy(disabled, acc.DisabledModels)

	wait := acc.CooldownRemaining("", now)
	var cooldownFor int64
	if wait > 0 {
		cooldownFor = int64((wait + time.Second - 1) / time.Second)
	}
	var restrictedFor int64
	if acc.RestrictedUntil > now.Unix() {
		restrictedFor = acc.RestrictedUntil - now.Unix()
	}
	expired := acc.ExpiresAt > 0 && now.Unix() >= acc.ExpiresAt
	var expiresIn any
	if acc.ExpiresAt > 0 {
		if remaining := acc.ExpiresAt - now.Unix(); remaining > 0 {
			expiresIn = remaining
		} else {
			expiresIn = int64(0)
		}
	}

	view := map[string]any{
		"uid":             acc.UID,
		"nickname":        nickname,
		"realm":           acc.Realm,
		"product":         acc.Product,
		"source":          acc.Source,
		"enabled":         acc.Enabled,
		"tasksEnabled":    acc.TasksEnabled,
		"weight":          acc.Weight,
		"note":            acc.Note,
		"group":           acc.Group,
		"disabledModels":  disabled,
		"proxySlot":       acc.ProxySlot,
		"proxy":           accountsMaskProxy(acc.Proxy),
		"hasRefreshToken": acc.RefreshToken != "",
		"expiresAt":       acc.ExpiresAt,
		"expiresIn":       expiresIn,
		"expired":         expired,
		"tokenExpired":    expired,
		"cooling":         wait > 0,
		"cooldownFor":     cooldownFor,
		"restricted":      restrictedFor > 0,
		"restrictedFor":   restrictedFor,
		"restrictedUntil": acc.RestrictedUntil,
		"lastError":       acc.LastError(),
		"credits":         acc.Credits,
		"tier":            acc.Tier,
		"apiKey":          acc.IsAPIKey(),
		"credentialMask":  accountsCredentialMask(acc),
		"verified":        acc.Verified(),
	}
	if wait > 0 {
		view["coolingUntil"] = now.Add(wait).Unix()
	} else {
		view["coolingUntil"] = int64(0)
	}
	if acc.DisabledReason != "" {
		view["disabledReason"] = acc.DisabledReason
	}
	if len(acc.ModelCaps) > 0 {
		view["modelCaps"] = acc.ModelCaps
	}
	// priority 是 Go 端的扩展字段，当前版本没有，持久化在账号文件的额外字段里。
	if raw, ok := acc.ToMap()["priority"]; ok {
		var value any
		if encoded, err := json.Marshal(raw); err == nil && json.Unmarshal(encoded, &value) == nil {
			view["priority"] = value
		}
	}
	return view
}

// accountsResolve 按 uid 或 nickname 定位唯一账号。
func (d *DataPlane) accountsResolve(uid, nickname string) (*core.Account, *accountsAPIError) {
	uid = strings.TrimSpace(uid)
	nickname = strings.TrimSpace(nickname)
	if uid != "" {
		if acc := d.pool.Get(uid); acc != nil {
			return acc, nil
		}
		return nil, newAccountsAPIError(http.StatusNotFound, "no such account")
	}
	if nickname == "" {
		return nil, newAccountsAPIError(http.StatusBadRequest, "uid or nickname required")
	}
	var matches []*core.Account
	for _, acc := range d.pool.Accounts() {
		if strings.TrimSpace(acc.Nickname) == nickname {
			matches = append(matches, acc)
		}
	}
	switch len(matches) {
	case 0:
		return nil, newAccountsAPIError(http.StatusNotFound, "no such account")
	case 1:
		return matches[0], nil
	default:
		return nil, newAccountsAPIError(http.StatusConflict, "ambiguous nickname: pass uid")
	}
}

// accountPatch 是一组已校验的账号修改项；nil 指针表示调用方没有传该字段。
type accountPatch struct {
	enabled        *bool
	tasksEnabled   *bool
	weight         *int
	note           *string
	group          *string
	product        *string
	realm          *string
	proxySlot      *string
	proxy          *string
	disabledModels *[]string
	priority       json.RawMessage
}

// empty 报告 patch 是否没有任何可识别的修改项。
func (p *accountPatch) empty() bool {
	return p.enabled == nil && p.tasksEnabled == nil && p.weight == nil &&
		p.note == nil && p.group == nil && p.product == nil && p.realm == nil &&
		p.proxySlot == nil && p.proxy == nil && p.disabledModels == nil &&
		len(p.priority) == 0
}

// accountsParseString 解析可为 null 的 JSON 字符串字段。
func accountsParseString(raw json.RawMessage) (string, bool) {
	if strings.TrimSpace(string(raw)) == "null" {
		return "", true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// accountsParseWeight 解析 1–100 的整数权重；接受 50.0 这类整数值浮点数。
func accountsParseWeight(raw json.RawMessage) (int, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return 0, errors.New("weight must be an integer between 1 and 100")
	}
	number, ok := value.(json.Number)
	if !ok {
		return 0, errors.New("weight must be an integer between 1 and 100")
	}
	if integer, err := number.Int64(); err == nil {
		if integer > math.MaxInt32 || integer < math.MinInt32 {
			return 0, errors.New("weight out of range (1-100)")
		}
		return int(integer), nil
	}
	floating, err := number.Float64()
	if err != nil || math.IsNaN(floating) || math.IsInf(floating, 0) ||
		floating != math.Trunc(floating) || floating > 1e9 || floating < -1e9 {
		return 0, errors.New("weight must be an integer between 1 and 100")
	}
	return int(floating), nil
}

// accountsNormalizeDisabledModels 按当前规范归一：去空白、转小写、去重、保序。
func accountsNormalizeDisabledModels(input []string) []string {
	out := make([]string, 0, len(input))
	seen := make(map[string]bool, len(input))
	for _, item := range input {
		model := strings.ToLower(strings.TrimSpace(item))
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		out = append(out, model)
	}
	return out
}

// parseAccountPatch 从原始 JSON 字段表校验并解析修改项；未知字段忽略。
func parseAccountPatch(raw map[string]json.RawMessage) (*accountPatch, *accountsAPIError) {
	patch := &accountPatch{}
	if value, ok := raw["enabled"]; ok {
		var parsed bool
		if err := json.Unmarshal(value, &parsed); err != nil {
			return nil, newAccountsAPIError(http.StatusBadRequest, "enabled must be true or false")
		}
		patch.enabled = &parsed
	}
	if value, ok := raw["tasksEnabled"]; ok {
		var parsed bool
		if err := json.Unmarshal(value, &parsed); err != nil {
			return nil, newAccountsAPIError(http.StatusBadRequest, "tasksEnabled must be true or false")
		}
		patch.tasksEnabled = &parsed
	}
	if value, ok := raw["weight"]; ok {
		weight, err := accountsParseWeight(value)
		if err != nil {
			return nil, newAccountsAPIError(http.StatusBadRequest, err.Error())
		}
		if weight < 1 || weight > 100 {
			return nil, newAccountsAPIError(http.StatusBadRequest, "weight out of range (1-100)")
		}
		patch.weight = &weight
	}
	if value, ok := raw["note"]; ok {
		note, valid := accountsParseString(value)
		if !valid {
			return nil, newAccountsAPIError(http.StatusBadRequest, "note must be a string")
		}
		note = strings.TrimSpace(note)
		if utf8.RuneCountInString(note) > accountNoteMaxRunes {
			return nil, newAccountsAPIError(http.StatusBadRequest, "note too long (max 200 characters)")
		}
		patch.note = &note
	}
	if value, ok := raw["group"]; ok {
		group, valid := accountsParseString(value)
		if !valid {
			return nil, newAccountsAPIError(http.StatusBadRequest, "group must be a string")
		}
		group = strings.TrimSpace(group)
		if utf8.RuneCountInString(group) > accountGroupMaxRunes {
			return nil, newAccountsAPIError(http.StatusBadRequest, "group too long (max 64 characters)")
		}
		patch.group = &group
	}
	if value, ok := raw["product"]; ok {
		product, valid := accountsParseString(value)
		if !valid {
			return nil, newAccountsAPIError(http.StatusBadRequest, "product must be 'workbuddy', 'vscode', or 'cli'")
		}
		product = strings.ToLower(strings.TrimSpace(product))
		switch product {
		case core.ProductDesktop, core.ProductVSCode, core.ProductCLI:
		default:
			return nil, newAccountsAPIError(http.StatusBadRequest, "product must be 'workbuddy', 'vscode', or 'cli'")
		}
		patch.product = &product
	}
	if value, ok := raw["realm"]; ok {
		realm, valid := accountsParseString(value)
		if !valid {
			return nil, newAccountsAPIError(http.StatusBadRequest, "realm must be 'intl' or 'cn'")
		}
		realm = strings.ToLower(strings.TrimSpace(realm))
		switch realm {
		case core.RealmIntl, core.RealmCN:
		default:
			return nil, newAccountsAPIError(http.StatusBadRequest, "realm must be 'intl' or 'cn'")
		}
		patch.realm = &realm
	}
	if value, ok := raw["proxySlot"]; ok {
		slot, valid := accountsParseString(value)
		if !valid {
			return nil, newAccountsAPIError(http.StatusBadRequest, "proxySlot must be a string")
		}
		slot = strings.TrimSpace(slot)
		patch.proxySlot = &slot
	}
	if value, ok := raw["proxy"]; ok {
		proxy, valid := accountsParseString(value)
		if !valid {
			return nil, newAccountsAPIError(http.StatusBadRequest, "proxy must be a string")
		}
		proxy = strings.TrimSpace(proxy)
		patch.proxy = &proxy
	}
	if value, ok := raw["disabledModels"]; ok {
		var models []string
		if strings.TrimSpace(string(value)) != "null" {
			if err := json.Unmarshal(value, &models); err != nil {
				return nil, newAccountsAPIError(http.StatusBadRequest, "disabledModels must be an array of strings")
			}
		}
		normalized := accountsNormalizeDisabledModels(models)
		patch.disabledModels = &normalized
	}
	if value, ok := raw["priority"]; ok {
		patch.priority = append(json.RawMessage(nil), value...)
	}
	return patch, nil
}

// apply 把修改项应用到账号上；返回值 rebuilt 表示需要交给 pool.Add 替换指针
// （只有写扩展字段 priority 时才会发生）。
func (p *accountPatch) apply(acc *core.Account) (updated *core.Account, rebuilt bool, err error) {
	if p.enabled != nil {
		acc.Enabled = *p.enabled
		// 按当前规范set_enabled：启用会清掉上次错误与自动停用原因。
		if *p.enabled {
			acc.SetLastError("")
			acc.DisabledReason = ""
		}
	}
	if p.tasksEnabled != nil {
		acc.TasksEnabled = *p.tasksEnabled
	} else if p.enabled != nil {
		// 按当前规范：只改 enabled 时任务开关跟随 enabled；显式传 tasksEnabled 时以它为准。
		acc.TasksEnabled = *p.enabled
	}
	if p.weight != nil {
		acc.Weight = *p.weight
	}
	if p.note != nil {
		acc.Note = *p.note
	}
	if p.group != nil {
		acc.Group = *p.group
	}
	if p.product != nil {
		acc.Product = *p.product
	}
	if p.realm != nil {
		acc.Realm = *p.realm
	}
	if p.proxySlot != nil {
		acc.ProxySlot = *p.proxySlot
	}
	if p.proxy != nil {
		acc.Proxy = *p.proxy
	}
	if p.disabledModels != nil {
		acc.DisabledModels = append([]string(nil), (*p.disabledModels)...)
	}
	if len(p.priority) > 0 {
		fields := acc.ToMap()
		fields["priority"] = json.RawMessage(p.priority)
		encoded, marshalErr := json.Marshal(fields)
		if marshalErr != nil {
			return acc, false, marshalErr
		}
		next, parseErr := core.AccountFromJSON(encoded)
		if parseErr != nil {
			return acc, false, parseErr
		}
		return next, true, nil
	}
	return acc, false, nil
}

// accountsPersist 用池级写入保存修改；priority 的重建账号用 Add 替换池中指针并落盘。
func (d *DataPlane) accountsPersist(acc *core.Account, rebuilt bool) error {
	if rebuilt {
		return d.pool.Add(acc)
	}
	return d.pool.Save(acc)
}

// handleAccounts 返回当前 realm 的账号公共视图列表。
func (d *DataPlane) handleAccounts(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodGet) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	realm := d.activeRealm()
	filter := normalizeRealmAlias(r.URL.Query().Get("realm"))
	if filter == "" {
		filter = normalizeRealmAlias(realm)
	}
	if filter == "all" {
		filter = ""
	}
	views := make([]map[string]any, 0)
	for _, acc := range d.pool.Accounts() {
		if filter != "" && !strings.EqualFold(acc.Realm, filter) {
			continue
		}
		views = append(views, d.accountPublicView(acc))
	}
	views = d.attachTodayUsage(views, filter)
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts": views,
		"realm":    realm,
		"count":    len(views),
	})
}

// handleAccountsExport 输出 当前版本兼容的导出文档。
func (d *DataPlane) handleAccountsExport(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodGet) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	query := r.URL.Query()
	realm := strings.ToLower(strings.TrimSpace(query.Get("realm")))
	if realm != core.RealmIntl && realm != core.RealmCN {
		realm = ""
	}
	includeSecrets := true
	switch strings.ToLower(strings.TrimSpace(query.Get("secrets"))) {
	case "0", "false", "no":
		includeSecrets = false
	}
	uidSet := make(map[string]bool)
	uids := make([]string, 0)
	for _, raw := range query["uid"] {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" || uidSet[part] {
				continue
			}
			uidSet[part] = true
			uids = append(uids, part)
		}
	}
	if len(uids) > 0 {
		missing := make([]string, 0)
		for _, uid := range uids {
			if d.pool.Get(uid) == nil {
				missing = append(missing, uid)
			}
		}
		if len(missing) > 0 {
			shown := missing
			if len(shown) > 5 {
				shown = shown[:5]
			}
			writeError(w, http.StatusNotFound, "no such account: "+strings.Join(shown, ", "), "invalid_request_error")
			return
		}
	}
	rows := make([]map[string]any, 0)
	for _, acc := range d.pool.Accounts() {
		if realm != "" && !strings.EqualFold(acc.Realm, realm) {
			continue
		}
		if len(uids) > 0 && !uidSet[acc.UID] {
			continue
		}
		row := acc.ToMap()
		if !includeSecrets {
			delete(row, "accessToken")
			delete(row, "refreshToken")
		}
		rows = append(rows, row)
	}
	doc := map[string]any{
		"format":     "workbuddy-accounts",
		"version":    1,
		"exportedAt": time.Now().Format("2006-01-02 15:04:05"),
		"count":      len(rows),
		"accounts":   rows,
	}
	switch strings.ToLower(strings.TrimSpace(query.Get("download"))) {
	case "1", "true", "yes":
		label := ""
		if len(uids) == 1 {
			label = accountsFirstRunes(uids[0], 8)
		} else if realm != "" {
			label = realm + "-"
		}
		name := "workbuddy-accounts-" + label + time.Now().Format("20060102-150405") + ".json"
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	}
	writeJSON(w, http.StatusOK, doc)
}

// handleAccountSet 修改单个账号的字段并返回公共视图。
func (d *DataPlane) handleAccountSet(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	var raw map[string]json.RawMessage
	if !accountsDecodeJSON(w, r, &raw) {
		return
	}
	uid := ""
	if value, ok := raw["uid"]; ok {
		parsed, valid := accountsParseString(value)
		if !valid {
			writeError(w, http.StatusBadRequest, "uid must be a string", "invalid_request_error")
			return
		}
		uid = parsed
	}
	nickname := ""
	if value, ok := raw["nickname"]; ok {
		parsed, valid := accountsParseString(value)
		if !valid {
			writeError(w, http.StatusBadRequest, "nickname must be a string", "invalid_request_error")
			return
		}
		nickname = parsed
	}
	patch, apiErr := parseAccountPatch(raw)
	if apiErr != nil {
		d.writeAccountsAPIError(w, apiErr)
		return
	}
	if patch.empty() {
		writeError(w, http.StatusBadRequest,
			"nothing to update: pass 'enabled', 'tasksEnabled', 'proxy', 'proxySlot', 'weight', 'note', 'group', 'product', 'realm', 'disabledModels' or 'priority'",
			"invalid_request_error")
		return
	}
	acc, apiErr := d.accountsResolve(uid, nickname)
	if apiErr != nil {
		d.writeAccountsAPIError(w, apiErr)
		return
	}
	updated, rebuilt, err := patch.apply(acc)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to apply account update", "api_error")
		return
	}
	if err := d.accountsPersist(updated, rebuilt); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save account", "api_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": d.accountPublicView(updated)})
}

// handleAccountSetAll 把同一补丁批量应用到指定 uid 列表或全部账号。
func (d *DataPlane) handleAccountSetAll(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	var raw map[string]json.RawMessage
	if !accountsDecodeJSON(w, r, &raw) {
		return
	}
	var uids []string
	if v, ok := raw["uids"]; ok && strings.TrimSpace(string(v)) != "null" {
		if err := json.Unmarshal(v, &uids); err != nil {
			writeError(w, http.StatusBadRequest, "uids must be an array of strings", "invalid_request_error")
			return
		}
	}
	allFlag := false
	hasAllFlag := false
	if v, ok := raw["all"]; ok && strings.TrimSpace(string(v)) != "null" {
		if err := json.Unmarshal(v, &allFlag); err != nil {
			writeError(w, http.StatusBadRequest, "all must be true or false", "invalid_request_error")
			return
		}
		hasAllFlag = true
	}
	realmFilter := ""
	if v, ok := raw["realm"]; ok && strings.TrimSpace(string(v)) != "null" {
		if parsed, valid := accountsParseString(v); valid {
			realmFilter = normalizeRealmAlias(parsed)
			if realmFilter == "all" {
				realmFilter = ""
			}
		}
	}
	patchRaw := map[string]json.RawMessage{}
	flatMode := false
	if v, ok := raw["patch"]; ok && strings.TrimSpace(string(v)) != "null" {
		if err := json.Unmarshal(v, &patchRaw); err != nil {
			writeError(w, http.StatusBadRequest, "patch must be an object", "invalid_request_error")
			return
		}
	} else {
		// 兼容前端直接发送扁平补丁（如 {"enabled": true, "realm": "cn"}）；
		// 顶层 realm 作为作用域过滤，不改写账号自身的 realm 字段。
		flatMode = true
		for k, v := range raw {
			switch k {
			case "uids", "all", "patch", "realm":
				continue
			}
			patchRaw[k] = v
		}
	}
	patch, apiErr := parseAccountPatch(patchRaw)
	if apiErr != nil {
		d.writeAccountsAPIError(w, apiErr)
		return
	}
	if patch.empty() {
		writeError(w, http.StatusBadRequest, "patch must contain at least one updatable field", "invalid_request_error")
		return
	}
	var targets []*core.Account
	if allFlag || (flatMode && len(uids) == 0 && !hasAllFlag) {
		for _, acc := range d.pool.Accounts() {
			if realmFilter != "" && !strings.EqualFold(acc.Realm, realmFilter) {
				continue
			}
			targets = append(targets, acc)
		}
	} else {
		if len(uids) == 0 {
			writeError(w, http.StatusBadRequest, "uids or all=true required", "invalid_request_error")
			return
		}
		seen := make(map[string]bool)
		for _, rawUID := range uids {
			uid := strings.TrimSpace(rawUID)
			if uid == "" || seen[uid] {
				continue
			}
			seen[uid] = true
			acc := d.pool.Get(uid)
			if acc == nil {
				writeError(w, http.StatusNotFound, "no such account: "+uid, "not_found_error")
				return
			}
			targets = append(targets, acc)
		}
		if len(targets) == 0 {
			writeError(w, http.StatusBadRequest, "uids or all=true required", "invalid_request_error")
			return
		}
	}
	updatedUIDs := make([]string, 0, len(targets))
	views := make([]map[string]any, 0, len(targets))
	for _, acc := range targets {
		updated, rebuilt, err := patch.apply(acc)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to apply account update", "api_error")
			return
		}
		if err := d.accountsPersist(updated, rebuilt); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to save account", "api_error")
			return
		}
		updatedUIDs = append(updatedUIDs, updated.UID)
		views = append(views, d.accountPublicView(updated))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"count":    len(updatedUIDs),
		"updated":  updatedUIDs,
		"accounts": views,
	})
}

// handleAccountProduct 切换单个账号的产品身份族。
func (d *DataPlane) handleAccountProduct(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	var payload struct {
		UID      string `json:"uid"`
		Nickname string `json:"nickname"`
		Product  string `json:"product"`
	}
	if !accountsDecodeJSON(w, r, &payload) {
		return
	}
	product := strings.ToLower(strings.TrimSpace(payload.Product))
	switch product {
	case core.ProductDesktop, core.ProductVSCode, core.ProductCLI:
	default:
		writeError(w, http.StatusBadRequest, "product must be 'workbuddy', 'vscode', or 'cli'", "invalid_request_error")
		return
	}
	acc, apiErr := d.accountsResolve(payload.UID, payload.Nickname)
	if apiErr != nil {
		d.writeAccountsAPIError(w, apiErr)
		return
	}
	acc.Product = product
	if err := d.pool.Save(acc); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save account", "api_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"uid":     acc.UID,
		"product": product,
		"account": d.accountPublicView(acc),
	})
}

// handleAccountDelete 按 uid 或 nickname 删除账号。
func (d *DataPlane) handleAccountDelete(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	var payload struct {
		UID      string `json:"uid"`
		Nickname string `json:"nickname"`
	}
	if !accountsDecodeJSON(w, r, &payload) {
		return
	}
	acc, apiErr := d.accountsResolve(payload.UID, payload.Nickname)
	if apiErr != nil {
		d.writeAccountsAPIError(w, apiErr)
		return
	}
	if err := d.pool.Remove(acc.UID); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "no such account", "not_found_error")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to delete account", "api_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": acc.UID})
}

// handleAccountRefresh 刷新单个或全部账号的凭证。
func (d *DataPlane) handleAccountRefresh(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	var payload struct {
		UID   string `json:"uid"`
		All   *bool  `json:"all"`
		Realm string `json:"realm"`
	}
	if !accountsDecodeJSON(w, r, &payload) {
		return
	}
	uid := strings.TrimSpace(payload.UID)
	realmFilter := normalizeRealmAlias(payload.Realm)
	if realmFilter == "all" {
		realmFilter = ""
	}
	refreshAll := (payload.All != nil && *payload.All) || (uid == "" && payload.All == nil)
	var targets []*core.Account
	if refreshAll {
		for _, acc := range d.pool.Accounts() {
			if realmFilter != "" && !strings.EqualFold(acc.Realm, realmFilter) {
				continue
			}
			targets = append(targets, acc)
		}
	} else {
		if uid == "" {
			writeError(w, http.StatusBadRequest, "uid required or all=true", "invalid_request_error")
			return
		}
		acc := d.pool.Get(uid)
		if acc == nil {
			writeError(w, http.StatusNotFound, "no such account", "not_found_error")
			return
		}
		targets = []*core.Account{acc}
	}
	if d.refresher == nil {
		writeError(w, http.StatusServiceUnavailable, "account refresher unavailable", "api_error")
		return
	}
	refreshed := make([]string, 0)
	failed := make([]map[string]string, 0)
	skipped := make([]map[string]string, 0)
	for _, acc := range targets {
		ok, err := d.refresher.Refresh(r.Context(), d.pool, acc)
		switch {
		case err != nil:
			failed = append(failed, map[string]string{
				"uid":   acc.UID,
				"error": accountsRedactText(err.Error(), acc),
			})
		case ok:
			refreshed = append(refreshed, acc.UID)
		case acc.IsAPIKey():
			skipped = append(skipped, map[string]string{
				"uid":    acc.UID,
				"reason": "static api key is not refreshable",
			})
		default:
			skipped = append(skipped, map[string]string{
				"uid":    acc.UID,
				"reason": "not refreshed",
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"refreshed": refreshed,
		"failed":    failed,
		"skipped":   skipped,
	})
}

// accountProbeResult 是 /accounts/test 的最小会话探测结果。
type accountProbeResult struct {
	OK        bool   `json:"ok"`
	UID       string `json:"uid,omitempty"`
	Model     string `json:"model,omitempty"`
	Status    int    `json:"status"`
	LatencyMs int64  `json:"latencyMs"`
	Latency   int64  `json:"latency_ms"`
	Reply     string `json:"reply,omitempty"`
	Error     string `json:"error"`
	Message   string `json:"message,omitempty"`
}

// accountsTruncateText 按 rune 截断错误文本。
func accountsTruncateText(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return accountsFirstRunes(text, limit)
}

// accountsRedactText 把错误文本里可能出现的账号凭证替换掉。
func accountsRedactText(text string, acc *core.Account) string {
	if acc == nil {
		return text
	}
	for _, secret := range []string{acc.AccessToken, acc.RefreshToken} {
		if len(secret) >= 4 {
			text = strings.ReplaceAll(text, secret, "***")
		}
	}
	return text
}

// formatProbeLatency 把耗时格式化为简洁可读文案。
func formatProbeLatency(ms int64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	}
	return strconv.FormatInt(ms, 10) + "ms"
}

// extractProbeEmbeddedError 从上游 JSON 对象里提取业务错误（error 字段或非 0 code）。
func extractProbeEmbeddedError(obj map[string]any) string {
	if obj == nil {
		return ""
	}
	if rawErr, ok := obj["error"]; ok && rawErr != nil {
		switch e := rawErr.(type) {
		case string:
			if s := strings.TrimSpace(e); s != "" {
				return s
			}
		case map[string]any:
			msg := strings.TrimSpace(fmt.Sprint(e["message"]))
			if msg == "" || msg == "<nil>" {
				msg = strings.TrimSpace(fmt.Sprint(e["msg"]))
			}
			if msg != "" && msg != "<nil>" {
				return msg
			}
			if encoded, err := json.Marshal(e); err == nil {
				return string(encoded)
			}
		}
	}
	if rawCode, ok := obj["code"]; ok && rawCode != nil {
		codeStr := strings.TrimSpace(fmt.Sprint(rawCode))
		if codeStr != "" && codeStr != "0" && codeStr != "200" && codeStr != "<nil>" {
			msg := ""
			for _, key := range []string{"msg", "message", "error_msg"} {
				if v, exists := obj[key]; exists && v != nil {
					if s := strings.TrimSpace(fmt.Sprint(v)); s != "" && s != "<nil>" {
						msg = s
						break
					}
				}
			}
			if msg != "" {
				return fmt.Sprintf("code %s: %s", codeStr, msg)
			}
			return "upstream code " + codeStr
		}
	}
	return ""
}

// extractProbeChoiceText 从单个 OpenAI chunk 或完整 chat.completion JSON 中提取文本片段。
func extractProbeChoiceText(obj map[string]any) (content string, reasoning string) {
	choices, _ := obj["choices"].([]any)
	for _, raw := range choices {
		ch, _ := raw.(map[string]any)
		if ch == nil {
			continue
		}
		if delta, ok := ch["delta"].(map[string]any); ok && delta != nil {
			if s, ok := delta["content"].(string); ok && s != "" {
				content += s
			}
			if s, ok := delta["reasoning_content"].(string); ok && s != "" {
				reasoning += s
			}
		}
		if msg, ok := ch["message"].(map[string]any); ok && msg != nil {
			if s, ok := msg["content"].(string); ok && s != "" {
				content += s
			}
			if s, ok := msg["reasoning_content"].(string); ok && s != "" {
				reasoning += s
			}
		}
	}
	return content, reasoning
}

// parseProbeResponse 解析上游 2xx 的 SSE 或 JSON 响应，返回有效回复文本或业务错误。
func parseProbeResponse(r io.Reader) (string, string) {
	limited := io.LimitReader(r, accountProbeBodyLimit)
	reader := bufio.NewReaderSize(limited, 16<<10)
	var rawAll bytes.Buffer
	var contentBuf, reasonBuf strings.Builder
	sawSSE := false
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			if rawAll.Len() < 4096 {
				rawAll.WriteString(line)
			}
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				sawSSE = true
				data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if data == "" || data == "[DONE]" {
					if data == "[DONE]" {
						break
					}
					continue
				}
				var obj map[string]any
				if json.Unmarshal([]byte(data), &obj) == nil && obj != nil {
					if embErr := extractProbeEmbeddedError(obj); embErr != "" {
						return "", embErr
					}
					c, rc := extractProbeChoiceText(obj)
					contentBuf.WriteString(c)
					reasonBuf.WriteString(rc)
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return "", "读取上游流失败: " + err.Error()
			}
			break
		}
	}
	if !sawSSE {
		trimmed := bytes.TrimSpace(rawAll.Bytes())
		if len(trimmed) > 0 {
			var obj map[string]any
			if json.Unmarshal(trimmed, &obj) == nil && obj != nil {
				if embErr := extractProbeEmbeddedError(obj); embErr != "" {
					return "", embErr
				}
				c, rc := extractProbeChoiceText(obj)
				contentBuf.WriteString(c)
				reasonBuf.WriteString(rc)
			}
		}
	}
	reply := strings.TrimSpace(contentBuf.String())
	if reply == "" {
		reply = strings.TrimSpace(reasonBuf.String())
	}
	if reply == "" {
		return "", "模型返回空回复"
	}
	reply = strings.ReplaceAll(reply, "\r", " ")
	reply = strings.ReplaceAll(reply, "\n", " ")
	return accountsTruncateText(strings.TrimSpace(reply), 40), ""
}

// probeAccount 发起一次最小流式会话测试；绝不回退到 /v1/models 掩盖对话失败。
func (d *DataPlane) probeAccount(ctx context.Context, acc *core.Account, model string) accountProbeResult {
	start := time.Now()
	model = strings.TrimSpace(model)
	if model == "" {
		model = accountProbeDefaultModel
	}
	uid := ""
	if acc != nil {
		uid = acc.UID
	}
	finish := func(result accountProbeResult) accountProbeResult {
		latency := time.Since(start).Milliseconds()
		result.UID = uid
		result.Model = model
		result.LatencyMs = latency
		result.Latency = latency
		if result.Error != "" {
			result.Error = accountsTruncateText(accountsRedactText(result.Error, acc), 300)
		}
		if result.OK {
			if result.Message == "" {
				result.Message = fmt.Sprintf("对话测试通过（%s · %s · 回复: %s）", formatProbeLatency(latency), model, result.Reply)
			}
		} else {
			if result.Error == "" {
				result.Error = "对话测试失败"
			}
			if result.Message == "" {
				result.Message = fmt.Sprintf("对话测试失败（%s · %s）：%s", formatProbeLatency(latency), model, result.Error)
			}
			result.Message = accountsTruncateText(accountsRedactText(result.Message, acc), 360)
		}
		return result
	}
	if acc == nil || strings.TrimSpace(acc.AccessToken) == "" {
		return finish(accountProbeResult{Error: "账号缺少 access token"})
	}
	if d.client == nil {
		return finish(accountProbeResult{Error: "上游对话客户端不可用"})
	}
	// 若 OAuth 凭证已过期，先尝试自动刷新一次再发起最小会话。
	now := time.Now()
	if d.now != nil {
		now = d.now()
	}
	if !acc.IsAPIKey() && acc.ExpiresAt > 0 && now.Unix() >= acc.ExpiresAt && d.refresher != nil {
		_, _ = d.refresher.Refresh(ctx, d.pool, acc)
	}

	msgs := protocol.EnsureLeadingSystemPrompt([]map[string]any{
		{"role": "user", "content": "请只回复OK"},
	})
	payload := map[string]any{
		"model":       model,
		"messages":    msgs,
		"stream":      true,
		"max_tokens":  16,
		"temperature": 0,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return finish(accountProbeResult{Error: "构造最小会话请求失败"})
	}

	sendOnce := func() (*http.Response, error) {
		return d.client.Do(ctx, workbuddy.Request{
			Account:  acc,
			Identity: d.buildIdentity(acc, acc.Realm, nil),
			Body:     body,
			Timeout:  accountProbeTimeout,
			BaseURL:  d.upstreamOverride,
		})
	}

	resp, err := sendOnce()
	if err != nil {
		return finish(accountProbeResult{Error: err.Error()})
	}
	if resp.StatusCode == http.StatusUnauthorized && d.refresher != nil && !acc.IsAPIKey() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		refreshed, rerr := d.refresher.Refresh(ctx, d.pool, acc)
		if rerr != nil {
			return finish(accountProbeResult{Status: http.StatusUnauthorized, Error: "凭证失效(401)且刷新失败: " + rerr.Error()})
		}
		if refreshed {
			resp, err = sendOnce()
			if err != nil {
				return finish(accountProbeResult{Error: err.Error()})
			}
		} else {
			return finish(accountProbeResult{Status: http.StatusUnauthorized, Error: "凭证失效(401)，请重新登录或刷新凭证"})
		}
	}
	defer func() { _ = resp.Body.Close() }()
	status := resp.StatusCode
	if status < 200 || status >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, accountProbeBodyLimit))
		chatErr := "upstream status " + strconv.Itoa(status)
		if text := strings.TrimSpace(string(snippet)); text != "" {
			chatErr += ": " + text
		}
		return finish(accountProbeResult{Status: status, Error: chatErr})
	}
	reply, parseErr := parseProbeResponse(resp.Body)
	if parseErr != "" {
		return finish(accountProbeResult{Status: status, Error: parseErr})
	}
	return finish(accountProbeResult{OK: true, Status: status, Reply: reply})
}

// handleAccountTest 用指定账号向上游发一个最小 chat 探测。
func (d *DataPlane) handleAccountTest(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	var payload struct {
		UID      string `json:"uid"`
		Nickname string `json:"nickname"`
		Model    string `json:"model"`
	}
	if !accountsDecodeJSON(w, r, &payload) {
		return
	}
	acc, apiErr := d.accountsResolve(payload.UID, payload.Nickname)
	if apiErr != nil {
		d.writeAccountsAPIError(w, apiErr)
		return
	}
	writeJSON(w, http.StatusOK, d.probeAccount(r.Context(), acc, payload.Model))
}

// accountsRowContainer 从导入文档里取出账号行；支持导出文档、裸数组与单账号对象。
func accountsRowContainer(raw []byte) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty document")
	}
	if trimmed[0] == '[' {
		var rows []json.RawMessage
		if err := json.Unmarshal(trimmed, &rows); err != nil {
			return nil, errors.New("expected an array of account objects")
		}
		return rows, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("expected an object or a list of accounts")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return nil, errors.New("invalid account document")
	}
	if accounts, ok := object["accounts"]; ok {
		var rows []json.RawMessage
		if err := json.Unmarshal(accounts, &rows); err != nil {
			return nil, errors.New("accounts must be an array")
		}
		return rows, nil
	}
	// 兼容单账号对象（含 {"account": {...}, "auth": {...}} 的桌面端凭据）。
	if _, ok := object["accessToken"]; ok {
		return []json.RawMessage{trimmed}, nil
	}
	if _, ok := object["account"]; ok {
		if nested, ok := object["account"]; ok {
			if _, hasToken := object["auth"]; hasToken {
				// 桌面端凭据结构：account 里是资料，auth 里是凭证，合并后交给 AccountFromJSON。
				var profile, auth map[string]json.RawMessage
				if json.Unmarshal(nested, &profile) == nil {
					if rawAuth, ok := object["auth"]; ok && json.Unmarshal(rawAuth, &auth) == nil {
						for k, v := range auth {
							if _, exists := profile[k]; !exists {
								profile[k] = v
							}
						}
						merged, err := json.Marshal(profile)
						if err == nil {
							return []json.RawMessage{merged}, nil
						}
					}
				}
			}
		}
	}
	return nil, errors.New("not an account document (expected an accounts array, a list, or an account object)")
}

// accountsFillDerivedUID 对静态 API Key 行补出 apikey-<id> 的 uid（按当前规范导入）。
func accountsFillDerivedUID(row json.RawMessage) json.RawMessage {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(row, &object); err != nil {
		return row
	}
	uid := ""
	if raw, ok := object["uid"]; ok {
		_ = json.Unmarshal(raw, &uid)
	}
	if strings.TrimSpace(uid) != "" {
		return row
	}
	token := ""
	for _, key := range []string{"accessToken", "access_token"} {
		if raw, ok := object[key]; ok {
			_ = json.Unmarshal(raw, &token)
			break
		}
	}
	if id := accountsAPIKeyID(token); id != "" {
		object["uid"], _ = json.Marshal("apikey-" + id)
		if encoded, err := json.Marshal(object); err == nil {
			return encoded
		}
	}
	return row
}

// handleAccountImport 导入导出文档中的账号，重复 uid 跳过。
func (d *DataPlane) handleAccountImport(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	var payload map[string]json.RawMessage
	if !accountsDecodeJSON(w, r, &payload) {
		return
	}
	var rows []json.RawMessage
	if rawAccounts, ok := payload["accounts"]; ok {
		if err := json.Unmarshal(rawAccounts, &rows); err != nil {
			writeError(w, http.StatusBadRequest, "accounts must be an array", "invalid_request_error")
			return
		}
	} else if rawData, ok := payload["data"]; ok {
		parsed, err := accountsRowContainer(rawData)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
			return
		}
		rows = parsed
	} else if rawJSON, ok := payload["json"]; ok {
		var document string
		if err := json.Unmarshal(rawJSON, &document); err != nil {
			writeError(w, http.StatusBadRequest, "json must be a string", "invalid_request_error")
			return
		}
		parsed, err := accountsRowContainer([]byte(strings.TrimSpace(document)))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
			return
		}
		rows = parsed
	} else {
		writeError(w, http.StatusBadRequest, "accounts, data or json is required", "invalid_request_error")
		return
	}
	if len(rows) == 0 {
		writeError(w, http.StatusBadRequest, "no accounts found in the document", "invalid_request_error")
		return
	}
	added := 0
	skipped := make([]map[string]any, 0)
	invalid := make([]map[string]any, 0)
	for index, row := range rows {
		acc, err := core.AccountFromJSON(accountsFillDerivedUID(row))
		if err != nil {
			invalid = append(invalid, map[string]any{"index": index + 1, "reason": err.Error()})
			continue
		}
		if d.pool.Get(acc.UID) != nil {
			skipped = append(skipped, map[string]any{"uid": acc.UID, "reason": "already exists"})
			continue
		}
		if err := d.pool.Add(acc); err != nil {
			invalid = append(invalid, map[string]any{"index": index + 1, "reason": err.Error()})
			continue
		}
		added++
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"added":   added,
		"skipped": skipped,
		"invalid": invalid,
	})
}

// accountsAPIKeyID 从 ck_<id>.<secret> / pt_<id>.<secret> 取 <id> 段。
func accountsAPIKeyID(token string) string {
	text := strings.TrimSpace(token)
	for _, prefix := range []string{"ck_", "pt_"} {
		if strings.HasPrefix(text, prefix) {
			text = text[len(prefix):]
			break
		}
	}
	if idx := strings.Index(text, "."); idx >= 0 {
		text = text[:idx]
	}
	var builder strings.Builder
	for _, r := range text {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-' {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

// accountsIsAPIKeyToken 判断是否静态 API Key（只有 ck_/pt_ 前缀，没有本地签名）。
func accountsIsAPIKeyToken(token string) bool {
	return strings.HasPrefix(token, "ck_") || strings.HasPrefix(token, "pt_")
}

// handleAccountAddAPIKey 创建静态 API Key 账号并返回公共视图。
func (d *DataPlane) handleAccountAddAPIKey(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) {
		return
	}
	if !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	if !d.accountsPoolReady(w) {
		return
	}
	var payload struct {
		Key         string `json:"key"`
		AccessToken string `json:"accessToken"`
		Realm       string `json:"realm"`
		Nickname    string `json:"nickname"`
		Note        string `json:"note"`
		UID         string `json:"uid"`
	}
	if !accountsDecodeJSON(w, r, &payload) {
		return
	}
	key := strings.TrimSpace(payload.Key)
	if key == "" {
		key = strings.TrimSpace(payload.AccessToken)
	}
	if key == "" {
		writeError(w, http.StatusBadRequest, "key is required", "invalid_request_error")
		return
	}
	if !accountsIsAPIKeyToken(key) {
		writeError(w, http.StatusBadRequest,
			"this is not a static API key: expected the ck_/pt_ prefix issued by the CodeBuddy API console",
			"invalid_request_error")
		return
	}
	realm := normalizeRealmAlias(payload.Realm)
	if realm == "" {
		realm = core.RealmCN
	}
	if realm != core.RealmIntl && realm != core.RealmCN {
		writeError(w, http.StatusBadRequest, "realm must be 'intl' or 'cn'", "invalid_request_error")
		return
	}
	note := strings.TrimSpace(payload.Note)
	if utf8.RuneCountInString(note) > accountNoteMaxRunes {
		writeError(w, http.StatusBadRequest, "note too long (max 200 characters)", "invalid_request_error")
		return
	}
	uid := strings.TrimSpace(payload.UID)
	if uid == "" {
		id := accountsAPIKeyID(key)
		if id == "" {
			writeError(w, http.StatusBadRequest, "cannot derive a uid from this key; pass uid explicitly", "invalid_request_error")
			return
		}
		uid = "apikey-" + id
	}
	existed := d.pool.Get(uid) != nil
	acc := core.NewAPIKeyAccount(uid, key, strings.TrimSpace(payload.Nickname))
	acc.Realm = realm
	acc.Note = note
	// 按当前规范add-api-key：静态 Key 不参与任务调度。
	acc.TasksEnabled = false
	if err := d.pool.Add(acc); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save account", "api_error")
		return
	}
	view := d.accountPublicView(acc)
	nickname := strings.TrimSpace(acc.Nickname)
	if nickname == "" {
		nickname = accountsFirstRunes(acc.UID, 8)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"uid":      acc.UID,
		"nickname": nickname,
		"updated":  existed,
		"account":  view,
	})
}
