package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
	"muxpool2api/backend/internal/provider/codearts"
	"muxpool2api/backend/internal/provider/doubaowork"
	"muxpool2api/backend/internal/provider/quwork"
	"muxpool2api/backend/internal/updater"
	"muxpool2api/backend/internal/usage"
)

// handleSettings 返回面板设置视图（需已登录）。
func (g *Gateway) handleSettings(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}
	view, err := g.settingsView()
	if err != nil {
		g.logger.Error("读取设置失败", "tag", "settings", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load settings", "server_error")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// settingsView 组装设置视图：
// 先原样透传 settings.json 里的非敏感顶层字段（ui_language、page_visibility 等
// 前端真正在用的配置），再用派生值与掩码值覆盖同名字段，保证密钥永不出网。
func (g *Gateway) settingsView() (map[string]any, error) {
	data, err := g.settings.Load()
	if err != nil {
		return nil, err
	}

	view := make(map[string]any, len(data)+14)
	for key, raw := range data {
		if isSensitiveSetting(key) {
			continue
		}
		view[key] = json.RawMessage(raw)
	}

	// 以下字段以内存态为准，覆盖同名原值。
	view["panel_password_is_default"] = g.settings.PanelPasswordIsDefault()
	view["api_key_set"] = core.RawBool(data, core.KeyAPIKeySet)
	view["api_key_set_by_panel"] = core.RawBool(data, core.KeyAPIKeySet)
	view["api_key_masked"] = core.MaskSecret(core.RawString(data, core.KeyAPIKey))
	view["auth_required"] = g.apiKeyRequired()
	view["api_keys"] = maskKeyList(core.RawArray(data, core.KeyAPIKeys))
	view["identity_version_defaults"] = netx.IdentityVersionDefaults()
	view["keep_backups_max"] = updater.KeepBackupsMax
	if g.cfg != nil {
		// CodeArts 设置段只回掩码视图（configured/accounts/healthy），密钥不出网。
		view["codearts"] = codearts.MaskedConfig(g.cfg.AccountsDir)
		view["update_check_proxy_slots"] = buildProxySlotOptions(g.cfg.AccountsDir)
		view["quota_scans"] = usage.QuotaScanSnapshot(g.cfg.AccountsDir, time.Now(), 20)
	}
	if g.data != nil {
		view["quwork"] = g.data.quworkService().MaskedConfig()
		view["doubaowork"] = g.data.doubaoworkService().MaskedConfig()
		if m, err := g.data.traeManager(); err == nil {
			view["trae"] = m.MaskedConfig()
		}
		view["restriction_holds"] = activeRestrictionHolds(g.data.pool, time.Now())
	}
	return view, nil
}

// buildProxySlotOptions 把代理槽位列表整形为更新检查下拉选项。
func buildProxySlotOptions(accountsDir string) []map[string]any {
	slots := core.ProxySlots(accountsDir)
	out := make([]map[string]any, 0, len(slots))
	for _, slot := range slots {
		if strings.TrimSpace(slot.ID) == "" {
			continue
		}
		label := strings.TrimSpace(slot.Name)
		if label == "" {
			label = slot.ID
		}
		out = append(out, map[string]any{
			"id":      slot.ID,
			"label":   label,
			"enabled": slot.Enabled,
		})
	}
	return out
}

// activeRestrictionHolds 返回当前仍在风控暂停期的账号剩余秒数表。
func activeRestrictionHolds(pool *core.Pool, now time.Time) map[string]int64 {
	holds := map[string]int64{}
	if pool == nil {
		return holds
	}
	nowUnix := now.Unix()
	for _, acc := range pool.Accounts() {
		if acc == nil || acc.RestrictedUntil <= nowUnix {
			continue
		}
		holds[acc.UID] = acc.RestrictedUntil - nowUnix
	}
	return holds
}

// parseIntSetting 把 JSON 数字或数字字符串解析为整数。
func parseIntSetting(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, false
		}
		return int(v), true
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n), true
		}
		return 0, false
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, err == nil
	default:
		return 0, false
	}
}

// isSensitiveSetting 报告某个顶层字段是否绝不能出现在设置视图里。
func isSensitiveSetting(key string) bool {
	switch key {
	case "panel_password", core.KeyPanelPasswordHash, core.KeyPanelPasswordSalt, core.KeyPanelPasswordRounds, core.KeyAPIKey, core.KeyDeletedAPIKeys:
		return true
	default:
		return false
	}
}

// maskKeyList 把 Key 列表里的明文换成掩码，其余字段原样透传。
func maskKeyList(entries []json.RawMessage) []map[string]any {
	out := make([]map[string]any, 0, len(entries))
	for _, raw := range entries {
		entry := core.RawObject(raw)
		if entry == nil {
			continue
		}
		if core.RawString(entry, "deleted_at") != "" {
			continue
		}
		item := map[string]any{
			"id":         core.RawString(entry, "id"),
			"name":       core.RawString(entry, "name"),
			"realm":      core.RawString(entry, "realm"),
			"enabled":    core.RawBool(entry, "enabled"),
			"masked":     core.MaskSecret(core.RawString(entry, "key")),
			"source":     core.RawString(entry, "source"),
			"created_at": core.RawString(entry, "created_at"),
		}
		for _, key := range []string{"models", "accounts"} {
			if value, ok := entry[key]; ok {
				item[key] = json.RawMessage(value)
			}
		}
		if rawLimit, ok := entry["concurrency_limit"]; ok {
			var limit int
			if json.Unmarshal(rawLimit, &limit) == nil && limit > 0 {
				item["concurrency_limit"] = limit
			}
		}
		out = append(out, item)
	}
	return out
}

// handleSettingsSave 深度合并面板提交的设置并落盘（需已登录）。
func (g *Gateway) handleSettingsSave(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}

	patch := map[string]any{}
	if err := decodeJSON(r, &patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body", "invalid_request_error")
		return
	}
	if len(patch) == 0 {
		writeError(w, http.StatusBadRequest, "empty settings patch", "invalid_request_error")
		return
	}

	// 提取用于敏感项二次校验的明文口令，并立即从 patch 剥离，绝不落盘。
	panelPassword, _ := patch["panel_password"].(string)

	// 口令只能走 /panel/password 修改，这里一律剥掉，避免绕过旧口令校验或明文落盘。
	for _, key := range []string{
		"panel_password",
		core.KeyPanelPasswordHash,
		core.KeyPanelPasswordSalt,
		core.KeyPanelPasswordRounds,
		core.KeyPanelPasswordDefault,
	} {
		delete(patch, key)
	}

	// 修改身份版本伪装必须校验当前面板密码。
	if _, ok := patch["identity_versions"]; ok {
		if strings.TrimSpace(panelPassword) == "" {
			writeError(w, http.StatusBadRequest, "修改身份版本需要提供当前面板密码", "invalid_request_error")
			return
		}
		matched, err := g.settings.VerifyPanelPassword(panelPassword)
		if err != nil {
			g.logger.Error("校验面板密码失败", "tag", "settings", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to verify panel password", "server_error")
			return
		}
		if !matched {
			writeError(w, http.StatusForbidden, "面板密码不正确", "invalid_request_error")
			return
		}
	}

	// 校验 keep_backups 范围，落盘后立即清理超出上限的本地备份。
	var pruneKeep *int
	if rawKeep, ok := patch["keep_backups"]; ok {
		keep, valid := parseIntSetting(rawKeep)
		if !valid || keep < 0 || keep > updater.KeepBackupsMax {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("keep_backups 必须在 0–%d 之间", updater.KeepBackupsMax), "invalid_request_error")
			return
		}
		patch["keep_backups"] = keep
		pruneKeep = &keep
	}

	// 面板写入 api_key 时同时置 api_key_set，按当前规范语义一致。
	if _, ok := patch[core.KeyAPIKey]; ok {
		patch[core.KeyAPIKeySet] = true
	}
	// codearts 段由 provider 自己校验/落盘（独立 schema），不要进 settings.Merge。
	if raw, ok := patch["codearts"]; ok {
		section, isObject := raw.(map[string]any)
		if !isObject {
			writeError(w, http.StatusBadRequest, "codearts must be an object", "invalid_request_error")
			return
		}
		if _, err := codearts.SaveConfig(g.cfg.AccountsDir, section); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error(), "server_error")
			return
		}
		delete(patch, "codearts")
		if g.data != nil {
			g.data.codeartsService().InvalidateModels()
			g.data.codeartsService().InvalidateOverview()
		}
	}
	// quwork / trae 段同样由各自 provider 校验、规范化并落盘。
	if raw, ok := patch["quwork"]; ok {
		section, isObject := raw.(map[string]any)
		if !isObject {
			writeError(w, http.StatusBadRequest, "quwork must be an object", "invalid_request_error")
			return
		}
		if _, err := quwork.SaveConfigPatch(g.cfg.AccountsDir, section); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error(), "server_error")
			return
		}
		delete(patch, "quwork")
		if g.data != nil {
			svc := g.data.quworkService()
			svc.InvalidateModels()
			svc.InvalidateOverview()
			svc.ApplyProxySlots()
		}
	}
	if raw, ok := patch["doubaowork"]; ok {
		section, isObject := raw.(map[string]any)
		if !isObject {
			writeError(w, http.StatusBadRequest, "doubaowork must be an object", "invalid_request_error")
			return
		}
		if _, err := doubaowork.SaveConfigPatch(g.cfg.AccountsDir, section); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error(), "server_error")
			return
		}
		delete(patch, "doubaowork")
		if g.data != nil {
			g.data.doubaoworkService().InvalidateOverview()
		}
	}
	if raw, ok := patch["trae"]; ok {
		section, isObject := raw.(map[string]any)
		if !isObject {
			writeError(w, http.StatusBadRequest, "trae must be an object", "invalid_request_error")
			return
		}
		m, err := g.data.traeManager()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error(), "server_error")
			return
		}
		if _, err := m.SaveConfigPatch(section); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error(), "server_error")
			return
		}
		delete(patch, "trae")
		m.InvalidateModels()
	}

	// auto_pool 段：面板提交的字段先按 §6.1 归一化（夹取 max_failovers、
	// 别名归一小写），再深度合并进已有对象，未提交的字段与未知字段都原样保留。
	if raw, ok := patch["auto_pool"]; ok {
		section, isObject := raw.(map[string]any)
		if !isObject {
			writeError(w, http.StatusBadRequest, "auto_pool must be an object", "invalid_request_error")
			return
		}
		normalized, err := normalizeAutoPoolPatch(section)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
			return
		}
		patch["auto_pool"] = normalized
	}

	// 密钥列表不是普通字段：必须先按 upsert/删除语义整形成完整的有效列表，
	// 再交给通用合并落盘，否则空数组会把整份 api_keys 清空。
	if err := g.applyAPIKeyPatch(patch); err != nil {
		var invalid *apiKeyValidationError
		if errors.As(err, &invalid) {
			writeError(w, http.StatusBadRequest, invalid.msg, "invalid_request_error")
			return
		}
		g.logger.Error("处理密钥设置失败", "tag", "settings", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to save api keys", "server_error")
		return
	}

	if err := g.settings.Merge(patch); err != nil {
		g.logger.Error("保存设置失败", "tag", "settings", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to save settings", "server_error")
		return
	}
	var prunedBackups []string
	if pruneKeep != nil && g.data != nil {
		prunedBackups = g.data.updatesService().PruneLocalBackups(*pruneKeep)
	}
	if g.data != nil {
		syncPoolExpiringFirst(g.data.pool, g.settings)
	}
	g.logger.Info("面板设置已保存", "tag", "settings", "keys", len(patch))

	view, err := g.settingsView()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load settings", "server_error")
		return
	}
	resp := map[string]any{"ok": true, "settings": view}
	if len(prunedBackups) > 0 {
		resp["pruned_backups"] = prunedBackups
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleSettingsReveal 返回单个 Key 的明文（需已登录面板会话）。
func (g *Gateway) handleSettingsReveal(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return
	}
	data, err := g.settings.Load()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load settings", "server_error")
		return
	}

	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id != "" {
		for _, raw := range core.RawArray(data, core.KeyAPIKeys) {
			entry := core.RawObject(raw)
			if entry == nil || core.RawString(entry, "id") != id {
				continue
			}
			if key := core.RawString(entry, "key"); key != "" {
				writeJSON(w, http.StatusOK, map[string]any{"id": id, "key": key})
				return
			}
		}
	}

	// 单 Key 模式：只有「没带 id」或 id 正好是单 Key 自己的 ID 才回退；
	// 明确传了一个不存在的 id 必须 404，否则前端会拿到错的那把 Key。
	if single := core.RawString(data, core.KeyAPIKey); single != "" {
		singleID := core.RawString(data, core.KeyAPIKeyID)
		if id == "" || (singleID != "" && id == singleID) {
			writeJSON(w, http.StatusOK, map[string]any{"id": singleID, "key": single})
			return
		}
	}
	writeError(w, http.StatusNotFound, "no such key", "invalid_request_error")
}
