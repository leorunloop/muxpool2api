package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"muxpool2api/backend/internal/core"
)

// authorizeAPI 解析并校验调用方 API Key；返回命中的密钥记录（可为 nil 表示全局密钥或免密）。
func (d *DataPlane) authorizeAPI(w http.ResponseWriter, r *http.Request) (*apiKeyRecord, bool) {
	token := apiToken(r)
	if !d.apiKeyRequired() {
		// 未配置任何密钥：与 Python 一致，放行但记录为空。
		return d.matchRecord(token), true
	}
	if token == "" {
		// 面板会话同样可作为凭证（浏览器直接调管理接口的场景）。
		if d.sessions != nil && d.sessions.Valid(panelToken(r)) {
			return nil, true
		}
		writeError(w, http.StatusUnauthorized, "invalid api key", "authentication_error")
		return nil, false
	}
	if d.cfg != nil && d.cfg.APIKey != "" && token == d.cfg.APIKey {
		return nil, true
	}
	if stored := d.settingsAPIKey(); stored != "" && token == stored {
		return nil, true
	}
	if record := d.matchRecord(token); record != nil {
		return record, true
	}
	if d.sessions != nil && d.sessions.Valid(token) {
		return nil, true
	}
	writeError(w, http.StatusUnauthorized, "invalid api key", "authentication_error")
	return nil, false
}

// apiKeyRequired 报告是否启用了密钥校验。
//
// 口径与 health.go 的 Gateway.apiKeyRequired 保持一致：显式开启 auth_disabled 时
// 直接免密放行；否则 --api-key 明文、面板保存的全局单 api_key、以及 settings.api_keys
// 中的有效多 Key 三者任一存在即要求鉴权。
func (d *DataPlane) apiKeyRequired() bool {
	if d.authDisabled() {
		return false
	}
	if d.cfg != nil && d.cfg.APIKey != "" {
		return true
	}
	if d.settingsAPIKey() != "" {
		return true
	}
	return len(d.keyRecords()) > 0
}

// authDisabled 报告面板是否显式关闭了 API Key 校验（settings.auth_disabled）。
func (d *DataPlane) authDisabled() bool {
	if d == nil || d.settings == nil {
		return false
	}
	data, err := d.settings.Load()
	if err != nil {
		return false
	}
	return core.RawBool(data, "auth_disabled")
}

// settingsAPIKey 读取面板保存的全局单 api_key（settings.json 的 api_key 字段）。
func (d *DataPlane) settingsAPIKey() string {
	if d.settings == nil {
		return ""
	}
	return strings.TrimSpace(d.settings.APIKey())
}

// apiToken 按 Bearer > 自定义头 > 查询参数的顺序取密钥。
func apiToken(r *http.Request) string {
	if v := r.Header.Get("Authorization"); v != "" {
		parts := strings.SplitN(v, " ", 2)
		if len(parts) == 2 && strings.EqualFold(strings.TrimSpace(parts[0]), "bearer") {
			return trimQuotes(parts[1])
		}
		if len(parts) == 1 {
			return trimQuotes(v)
		}
	}
	for _, name := range []string{"x-api-key", "api-key", "x-auth-token"} {
		if v := r.Header.Get(name); v != "" {
			return trimQuotes(v)
		}
	}
	for _, name := range []string{"key", "api_key", "api-key"} {
		if v := r.URL.Query().Get(name); v != "" {
			return trimQuotes(v)
		}
	}
	return ""
}

// trimQuotes 去掉包裹密钥的单双引号与空白（客户端经常带引号）。
func trimQuotes(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return strings.TrimSpace(v[1 : len(v)-1])
		}
	}
	return v
}

// keyRecords 读取 settings.api_keys 中的密钥记录。
func (d *DataPlane) keyRecords() []apiKeyRecord {
	if d.settings == nil {
		return nil
	}
	data, err := d.settings.Load()
	if err != nil {
		return nil
	}
	raw, ok := data["api_keys"]
	if !ok {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	out := make([]apiKeyRecord, 0, len(items))
	for _, item := range items {
		var probe map[string]any
		if err := json.Unmarshal(item, &probe); err != nil {
			continue
		}
		// 已删除或显式停用的记录不参与鉴权与「是否要求 Key」的判断。
		if stringField(probe, "deleted_at") != "" {
			continue
		}
		if enabled, ok := probe["enabled"].(bool); ok && !enabled {
			continue
		}
		record := apiKeyRecord{
			ID:               stringField(probe, "id"),
			Name:             stringField(probe, "name"),
			Realm:            stringField(probe, "realm"),
			ConcurrencyLimit: intField(probe, "concurrency_limit"),
		}
		for _, name := range []string{"key", "api_key", "apiKey", "value", "token"} {
			if v := stringField(probe, name); v != "" {
				record.Key = v
				break
			}
		}
		record.Models = stringSliceField(probe, "models")
		record.Accounts = stringSliceField(probe, "accounts")
		out = append(out, record)
	}
	return out
}

// matchRecord 按密钥值查找记录。
func (d *DataPlane) matchRecord(token string) *apiKeyRecord {
	if token == "" {
		return nil
	}
	records := d.keyRecords()
	for i := range records {
		if records[i].Key == token {
			return &records[i]
		}
	}
	return nil
}

// stringField 读取 map 中的字符串字段。
func stringField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// intField 读取 map 中的整数字段。
func intField(m map[string]any, key string) int {
	if v, ok := m[key]; ok {
		return intFrom(v)
	}
	return 0
}

// stringSliceField 读取 map 中的字符串数组字段。
func stringSliceField(m map[string]any, key string) []string {
	raw, ok := m[key]
	if !ok {
		return nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

// allowedModel 报告密钥是否允许该模型（空名单表示不限）。
func (r *apiKeyRecord) allowedModel(model string) bool {
	if r == nil || len(r.Models) == 0 || model == "" {
		return true
	}
	for _, item := range r.Models {
		if item == model || item == "*" {
			return true
		}
		if strings.HasSuffix(item, "*") && strings.HasPrefix(model, strings.TrimSuffix(item, "*")) {
			return true
		}
	}
	return false
}

// allowedAccount 报告密钥是否允许使用该账号（空名单表示不限）。
func (r *apiKeyRecord) allowedAccount(uid string) bool {
	if r == nil || len(r.Accounts) == 0 {
		return true
	}
	for _, item := range r.Accounts {
		if item == uid {
			return true
		}
	}
	return false
}

// 防止 core 未使用（面板会话类型引用）。
var _ = core.RealmIntl
