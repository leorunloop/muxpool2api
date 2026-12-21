package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/provider/workbuddy"
)

// agentsDeniedMessage 按当前规范 _get_agents 的 reason 文本一致。
const agentsDeniedMessage = "agent config is only available from the machine running the gateway"

// agentsEmbeddingClients 是会把模型清单写进自身配置的客户端：空清单会生成
// 一个没有任何模型的 provider，所以空勾选要在入口拒绝。
var agentsEmbeddingClients = map[string]bool{
	"opencode": true,
	"dsh":      true,
	"crush":    true,
	"zcode":    true,
}

var agentsHTTPURLRe = regexp.MustCompile(`^https?://`)

// agentsHomeDir 返回客户端配置的根目录；生产环境返回 ""，交给 core 解析
// os.UserHomeDir。测试把它替换为 t.TempDir()，绝不碰真实的 HOME。
var agentsHomeDir = func() string { return "" }

// agentsContainerProbe 是「服务端形态」检测，测试可以替换为常量。
var agentsContainerProbe = agentsDeploymentForm

var (
	agentsDeploymentOnce     sync.Once
	agentsDeploymentDetected bool
)

// agentsDeploymentForm 缓存进程是否明显跑在容器 / OpenWrt 里，与 Python
// 版 server_deployment_form 的判定顺序一致：结果在进程生命周期内不变。
func agentsDeploymentForm() bool {
	agentsDeploymentOnce.Do(func() {
		agentsDeploymentDetected = agentsDetectDeploymentForm()
	})
	return agentsDeploymentDetected
}

func agentsDetectDeploymentForm() bool {
	if fileExistsAs("/.dockerenv") || fileExistsAs("/run/.containerenv") {
		return true
	}
	if data, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		lower := strings.ToLower(string(data))
		if strings.Contains(lower, "docker") || strings.Contains(lower, "containerd") || strings.Contains(lower, "kubepods") {
			return true
		}
	}
	if fileExistsAs("/etc/openwrt_release") {
		return true
	}
	if data, err := os.ReadFile("/etc/os-release"); err == nil {
		if strings.Contains(strings.ToLower(string(data)), "id=openwrt") {
			return true
		}
	}
	return false
}

func fileExistsAs(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// agentsRemoteHost 从 RemoteAddr 中取出对端 IP 文本，去掉端口与 IPv6 方括号。
func agentsRemoteHost(addr string) string {
	addr = strings.TrimSpace(addr)
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(addr, "[]")
}

// agentsLoopbackHost 为版 agents_client_allowed 的同一份白名单。
func agentsLoopbackHost(host string) bool {
	switch host {
	case "127.0.0.1", "::1", "::ffff:127.0.0.1":
		return true
	}
	return false
}

// agentsClientAllowed 报告本次请求是否来自网关所在机器（且不是容器部署）。
func (d *DataPlane) agentsClientAllowed(r *http.Request) bool {
	if agentsContainerProbe() {
		return false
	}
	if r == nil {
		return false
	}
	return agentsLoopbackHost(agentsRemoteHost(r.RemoteAddr))
}

// ---------------------------------------------------------------------------
// Routing
// ---------------------------------------------------------------------------

// agentsRoute 处理所有 /agents* 路由；处理了（包括 401/403/404）返回 true。
//
// 所有 /agents* 路由都在面板闸门之后调用；本函数仍然自行校验面板令牌，
// 直接测试或其它调用方绕过 Gateway 时也不会失守。
func (d *DataPlane) agentsRoute(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if path != "/agents" && !strings.HasPrefix(path, "/agents/") {
		return false
	}

	if d.sessions == nil || !d.sessions.Valid(panelToken(r)) {
		writeError(w, http.StatusUnauthorized, "panel password required", "invalid_request_error")
		return true
	}

	switch path {
	case "/agents":
		d.handleAgentsOverview(w, r)
	case "/agents/available":
		d.handleAgentsAvailable(w, r)
	case "/agents/model-selection":
		d.handleAgentsModelSelection(w, r)
	case "/agents/apply":
		d.handleAgentsApply(w, r)
	case "/agents/restore":
		d.handleAgentsRestore(w, r)
	default:
		writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
	}
	return true
}

// agentsAccountsDir 返回账号池目录（配置与集成状态都在这里）。
func (d *DataPlane) agentsAccountsDir() string {
	if d == nil || d.cfg == nil {
		return ""
	}
	return d.cfg.AccountsDir
}

// ---------------------------------------------------------------------------
// GET /agents and GET /agents/available
// ---------------------------------------------------------------------------

func (d *DataPlane) handleAgentsAvailable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
		return
	}
	// 便宜检查：只看来源与部署形态，不读 settings、不探测任何客户端。
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": d.agentsClientAllowed(r)})
}

func (d *DataPlane) handleAgentsOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
		return
	}
	if !d.agentsClientAllowed(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled": false,
			"reason":  agentsDeniedMessage,
		})
		return
	}

	accountsDir := d.agentsAccountsDir()
	overview := core.AgentOverview(accountsDir, agentsHomeDir())
	clients := make([]core.AgentOverviewEntry, 0, 6)
	for _, id := range core.AgentClientIDs() {
		if entry, ok := overview[id]; ok {
			clients = append(clients, entry)
		}
	}

	selection, configured := core.AgentModelSelection(accountsDir)
	keys := make([]map[string]any, 0)
	for _, k := range d.agentsConfiguredKeys() {
		if k.Enabled {
			keys = append(keys, map[string]any{"id": k.ID, "name": k.Name, "enabled": true})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":                 true,
		"clients":                 clients,
		"models":                  d.agentsModelSpecs(r.Context()),
		"selected_models":         selection,
		"models_configured":       configured,
		"model_embedding_clients": []string{"crush", "dsh", "opencode", "zcode"},
		"keys":                    keys,
		"global_key_set":          d.agentsGlobalKey() != "",
		"auth_required":           d.agentsAuthRequired(),
		"gateway":                 map[string]any{"base_url": d.agentsBaseURLHint(r)},
	})
}

// agentsBaseURLHint 从请求 Host（或配置的监听地址）推出本机客户端应指向的
// /v1 地址；0.0.0.0 / :: 换成 127.0.0.1，按当前规范提示一致。
func (d *DataPlane) agentsBaseURLHint(r *http.Request) string {
	host, port := "", ""
	if r != nil && strings.TrimSpace(r.Host) != "" {
		h := strings.TrimSpace(r.Host)
		if parsedHost, parsedPort, err := net.SplitHostPort(h); err == nil {
			host, port = parsedHost, parsedPort
		} else {
			host = h
		}
	}
	if host == "" && d != nil && d.cfg != nil {
		host = d.cfg.Host
	}
	host = strings.Trim(host, "[]")
	if host == "" || host == "0.0.0.0" || host == "::" || host == "::ffff:0.0.0.0" {
		host = "127.0.0.1"
	}
	if port == "" && d != nil && d.cfg != nil && d.cfg.Port > 0 {
		port = strconv.Itoa(d.cfg.Port)
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port == "" {
		return "http://" + host + "/v1"
	}
	return "http://" + host + ":" + port + "/v1"
}

// agentsModelSpecs 构造模型选择器用的扁平清单。与 Python 的静态内建目录不同，
// Go 侧直接复用 /v1/models 的目录（intl + cn，去重）；上游不可达时 fetchModels
// 会降级到本地清单，因此这里永不报错。目录里能拿到的规格字段（Extra）原样
// 透出，拿不到就只给 {"id": ...}。
func (d *DataPlane) agentsModelSpecs(ctx context.Context) []map[string]any {
	out := make([]map[string]any, 0)
	if d == nil || d.models == nil {
		return out
	}
	seen := make(map[string]bool)
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, realm := range []string{"intl", "cn"} {
		for _, model := range d.fetchModels(cctx, realm) {
			id := strings.TrimSpace(model.ID)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, agentsModelSpecFromCatalog(model))
		}
	}
	return out
}

func agentsModelSpecFromCatalog(model workbuddy.Model) map[string]any {
	spec := map[string]any{"id": model.ID}
	for key, raw := range model.Extra {
		if key == "id" || key == "object" {
			continue
		}
		var value any
		if err := json.Unmarshal(raw, &value); err == nil {
			spec[key] = value
		}
	}
	return spec
}

// ---------------------------------------------------------------------------
// Panel key helpers (settings.json api_keys)
// ---------------------------------------------------------------------------

// agentsPanelKey 是 settings.api_keys 里一条对 agent 写入有用的字段。
type agentsPanelKey struct {
	ID      string
	Name    string
	Key     string
	Enabled bool
}

// agentsValueString 近似 Python 的 str(v)：把 JSON 值转成字符串。
func agentsValueString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(t), 'f', -1, 32)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	default:
		return fmt.Sprint(t)
	}
}

// agentsPickString 取第一个非空的候选字段（模拟 Python 的 a or b or ""）。
func agentsPickString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if s := strings.TrimSpace(agentsValueString(payload[key])); s != "" {
			return s
		}
	}
	return ""
}

func agentsJSONIsArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '['
}

// agentsConfiguredKeys 读取 settings.json 的 api_keys（含禁用项，调用方按
// Enabled 过滤），并处理 Python 的旧版 api_key / api_key_set 兼容分支。
func (d *DataPlane) agentsConfiguredKeys() []agentsPanelKey {
	if d == nil || d.settings == nil {
		return nil
	}
	data, err := d.settings.Load()
	if err != nil {
		return nil
	}
	if raw, ok := data["api_keys"]; ok && agentsJSONIsArray(raw) {
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil
		}
		out := make([]agentsPanelKey, 0, len(list))
		seen := make(map[string]bool)
		for i, item := range list {
			var probe map[string]any
			if err := json.Unmarshal(item, &probe); err != nil {
				continue
			}
			key := strings.TrimSpace(agentsValueString(probe["key"]))
			deleted := strings.TrimSpace(agentsValueString(probe["deleted_at"]))
			if deleted != "" {
				continue
			}
			if key == "" {
				continue
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			id := strings.TrimSpace(agentsValueString(probe["id"]))
			if id == "" {
				id = "key-" + strconv.Itoa(i+1)
			}
			name := strings.TrimSpace(agentsValueString(probe["name"]))
			if name == "" {
				name = "未命名"
			}
			enabled := true
			if value, present := probe["enabled"]; present {
				if b, isBool := value.(bool); isBool && !b {
					enabled = false
				}
			}
			out = append(out, agentsPanelKey{ID: id, Name: name, Key: key, Enabled: enabled})
		}
		return out
	}
	// 旧版兼容：没有 api_keys 列表但存过单个 api_key 时，面板把它当作一条
	// 默认密钥。
	if core.RawBool(data, "api_key_set") {
		legacy := strings.TrimSpace(core.RawString(data, "api_key"))
		if legacy != "" {
			return []agentsPanelKey{{
				ID:      "legacy",
				Name:    "默认（跟随面板切换）",
				Key:     legacy,
				Enabled: true,
			}}
		}
	}
	return nil
}

// agentsGlobalKey 是全局 API Key：命令行 --api-key 优先，其次 settings.api_key。
func (d *DataPlane) agentsGlobalKey() string {
	if d == nil {
		return ""
	}
	if d.cfg != nil && strings.TrimSpace(d.cfg.APIKey) != "" {
		return d.cfg.APIKey
	}
	return strings.TrimSpace(d.settingsAPIKey())
}

// agentsAuthRequired 复刻 Python 的 auth_required()：auth_disabled 为 true
// 时不需要；否则任一启用中的面板密钥或全局密钥都意味着需要。
func (d *DataPlane) agentsAuthRequired() bool {
	if d != nil && d.settings != nil {
		if data, err := d.settings.Load(); err == nil {
			if raw, ok := data["auth_disabled"]; ok && strings.EqualFold(strings.TrimSpace(string(raw)), "true") {
				return false
			}
		}
	}
	for _, key := range d.agentsConfiguredKeys() {
		if key.Enabled {
			return true
		}
	}
	return d.agentsGlobalKey() != ""
}

// agentsResolveKey 按 payload.key_id 选写入客户端的密钥，并处理「没有密钥
// 但认证已关闭」的占位符降级（追加一条警告）。
func (d *DataPlane) agentsResolveKey(payload map[string]any, warnings *[]string) (string, error) {
	keyID := strings.TrimSpace(agentsValueString(payload["key_id"]))
	if keyID == "__global" {
		return d.agentsGlobalKey(), nil
	}
	keys := d.agentsConfiguredKeys()
	if keyID != "" {
		for _, entry := range keys {
			if entry.ID == keyID {
				return entry.Key, nil
			}
		}
		return "", &core.AgentConfigError{Message: fmt.Sprintf("no configured key with id '%s'", keyID)}
	}
	if global := d.agentsGlobalKey(); global != "" {
		return global, nil
	}
	for _, entry := range keys {
		if entry.Enabled {
			return entry.Key, nil
		}
	}
	if d.agentsAuthRequired() {
		return "", &core.AgentConfigError{Message: "no gateway key available - 请先配置 API Key"}
	}
	*warnings = append(*warnings, "gateway has no key configured; wrote placeholder 'muxpool2api-local' (auth is off, so any value works)")
	return "muxpool2api-local", nil
}

// ---------------------------------------------------------------------------
// POST payload parsing
// ---------------------------------------------------------------------------

func (d *DataPlane) agentsReadPayload(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	body, ok := d.readBody(w, r)
	if !ok {
		return nil, false
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		writeError(w, http.StatusBadRequest, "invalid JSON body", "invalid_request_error")
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body", "invalid_request_error")
		return nil, false
	}
	return payload, true
}

// ---------------------------------------------------------------------------
// POST /agents/model-selection
// ---------------------------------------------------------------------------

func (d *DataPlane) handleAgentsModelSelection(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		selection, configured := core.AgentModelSelection(d.agentsAccountsDir())
		writeJSON(w, http.StatusOK, map[string]any{
			"configured":      configured,
			"selected_models": selection,
		})
	case http.MethodPost:
		payload, ok := d.agentsReadPayload(w, r)
		if !ok {
			return
		}
		models, present := payload["models"]
		if !present || models == nil {
			writeError(w, http.StatusBadRequest, "models is required", "invalid_request_error")
			return
		}
		list, isList := models.([]any)
		if !isList {
			writeError(w, http.StatusBadRequest, "models must be a list", "invalid_request_error")
			return
		}
		selection, err := core.SetAgentModelSelection(d.agentsAccountsDir(), list)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "agents model selection failed: "+err.Error(), "server_error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"configured":      true,
			"selected_models": selection,
		})
	default:
		writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
	}
}

// ---------------------------------------------------------------------------
// POST /agents/apply
// ---------------------------------------------------------------------------

// agentsApplyResponse 是 integrate 的结果再加上 warnings 字段。
type agentsApplyResponse struct {
	*core.AgentIntegrateResult
	Warnings []string `json:"warnings"`
}

func agentsMergeAgentModel(item map[string]any, spec map[string]any) core.AgentModel {
	merged := make(map[string]any, len(spec)+len(item))
	for key, value := range spec {
		merged[key] = value
	}
	for key, value := range item {
		if value == nil {
			continue
		}
		if s, isString := value.(string); isString && s == "" {
			continue
		}
		merged[key] = value
	}
	if _, ok := merged["id"]; !ok {
		merged["id"] = strings.TrimSpace(agentsValueString(item["id"]))
	}
	return core.AgentModel(merged)
}

// agentsApplyModelList 把 payload.models（或模型清单回退）清洗成带规格的条目。
// 返回 nil slice 与 ok=false 表示格式非法。
func (d *DataPlane) agentsApplyModelList(raw any, provided bool, specs []map[string]any) ([]core.AgentModel, bool) {
	specByID := make(map[string]map[string]any, len(specs))
	for _, spec := range specs {
		if id, ok := spec["id"].(string); ok && id != "" {
			specByID[id] = spec
		}
	}

	var list []any
	if provided {
		typed, ok := raw.([]any)
		if !ok {
			return nil, false
		}
		list = typed
	} else {
		selection, configured := core.AgentModelSelection(d.agentsAccountsDir())
		if configured {
			list = make([]any, 0, len(selection))
			for _, mid := range selection {
				list = append(list, map[string]any{"id": mid})
			}
		} else {
			list = make([]any, 0, len(specs))
			for _, spec := range specs {
				list = append(list, spec)
			}
		}
	}

	cleaned := make([]core.AgentModel, 0, len(list))
	for i, item := range list {
		if i >= core.AgentMaxApplyModels {
			break
		}
		switch typed := item.(type) {
		case map[string]any:
			id := strings.TrimSpace(agentsValueString(typed["id"]))
			if id == "" {
				continue
			}
			cleaned = append(cleaned, agentsMergeAgentModel(typed, specByID[id]))
		case string:
			id := strings.TrimSpace(typed)
			if id == "" {
				continue
			}
			cleaned = append(cleaned, agentsMergeAgentModel(map[string]any{"id": id}, specByID[id]))
		}
	}
	return cleaned, true
}

func (d *DataPlane) handleAgentsApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
		return
	}
	if !d.agentsClientAllowed(r) {
		writeError(w, http.StatusForbidden, agentsDeniedMessage, "invalid_request_error")
		return
	}
	payload, ok := d.agentsReadPayload(w, r)
	if !ok {
		return
	}
	clientID := agentsPickString(payload, "client", "client_id")
	if clientID == "" {
		writeError(w, http.StatusBadRequest, "client is required", "invalid_request_error")
		return
	}
	baseURL := strings.TrimSpace(agentsValueString(payload["base_url"]))
	if !agentsHTTPURLRe.MatchString(baseURL) {
		writeError(w, http.StatusBadRequest, "base_url must start with http:// or https://", "invalid_request_error")
		return
	}
	model := strings.TrimSpace(agentsValueString(payload["model"]))

	specs := d.agentsModelSpecs(r.Context())
	rawModels, present := payload["models"]
	provided := present && rawModels != nil
	models, valid := d.agentsApplyModelList(rawModels, provided, specs)
	if !valid {
		writeError(w, http.StatusBadRequest, "models must be a list", "invalid_request_error")
		return
	}
	if len(models) == 0 && agentsEmbeddingClients[clientID] {
		writeError(w, http.StatusBadRequest, "请先在「网关模型清单」中勾选至少一个模型：只有勾选的模型才会写入客户端配置", "invalid_request_error")
		return
	}

	warnings := make([]string, 0)
	apiKey, err := d.agentsResolveKey(payload, &warnings)
	if err != nil {
		if core.IsAgentConfigError(err) {
			writeError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
		} else {
			writeError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
		}
		return
	}
	if apiKey == "" {
		if d.agentsAuthRequired() {
			writeError(w, http.StatusBadRequest, "no gateway key available - 请先配置 API Key", "invalid_request_error")
			return
		}
		apiKey = "muxpool2api-local" //nolint:gosec // G101: 无 Key 时的占位值，不是真实凭据
		warnings = append(warnings, "gateway has no key configured; wrote placeholder 'muxpool2api-local' (auth is off, so any value works)")
	}

	result, err := core.AgentIntegrate(d.agentsAccountsDir(), clientID, baseURL, apiKey, model, models, agentsHomeDir())
	if err != nil {
		if core.IsAgentConfigError(err) {
			writeError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
			return
		}
		writeError(w, http.StatusInternalServerError, "agents apply failed: "+err.Error(), "server_error")
		return
	}
	writeJSON(w, http.StatusOK, agentsApplyResponse{AgentIntegrateResult: result, Warnings: warnings})
}

// ---------------------------------------------------------------------------
// POST /agents/restore
// ---------------------------------------------------------------------------

func (d *DataPlane) handleAgentsRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusNotFound, "not found", "invalid_request_error")
		return
	}
	if !d.agentsClientAllowed(r) {
		writeError(w, http.StatusForbidden, agentsDeniedMessage, "invalid_request_error")
		return
	}
	payload, ok := d.agentsReadPayload(w, r)
	if !ok {
		return
	}
	clientID := agentsPickString(payload, "client", "client_id")
	if clientID == "" {
		writeError(w, http.StatusBadRequest, "client is required", "invalid_request_error")
		return
	}
	result, err := core.AgentRestore(d.agentsAccountsDir(), clientID, agentsHomeDir())
	if err != nil {
		if core.IsAgentConfigError(err) {
			writeError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
			return
		}
		writeError(w, http.StatusInternalServerError, "agents restore failed: "+err.Error(), "server_error")
		return
	}
	writeJSON(w, http.StatusOK, result)
}
