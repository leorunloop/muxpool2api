package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/protocol"
	"muxpool2api/backend/internal/provider/codearts"
	"muxpool2api/backend/internal/provider/doubaowork"
	"muxpool2api/backend/internal/provider/quwork"
	"muxpool2api/backend/internal/provider/trae"
	"muxpool2api/backend/internal/provider/workbuddy"
)

// realmAuto 是 Phase 3 引入的虚拟出口：请求不再绑定单一通道，而由
// autoRouter 在所有真实通道（cn/intl/codearts/quwork/trae）之间调度，
// 并在首字节写出之前跨通道 Failover。
const realmAuto = "auto"

// autoRealRealms 是自动池可调度的真实通道，顺序用于模型聚合与展示。
var autoRealRealms = []string{core.RealmIntl, core.RealmCN, realmCodeArts, realmQuWork, realmDoubaoWork, realmTrae}

// isAutoDataPath 报告该路径是否属于需要跨通道调度与 Failover 的推理接口。
func isAutoDataPath(path string) bool {
	if _, ok := chatPathKind(path); ok {
		return true
	}
	if protocol.IsResponsesPath(path) || protocol.IsResponsesCompactPath(path) {
		return true
	}
	if protocol.IsMessagesPath(path) || protocol.IsMessagesCountTokensPath(path) {
		return true
	}
	return false
}

// autoChannelEnabled 报告某个真实通道是否已被用户启用（决定是否进入自动池）。
func (d *DataPlane) autoChannelEnabled(realm string) bool {
	if d == nil || d.cfg == nil {
		return realm == core.RealmIntl || realm == core.RealmCN
	}
	switch realm {
	case core.RealmIntl, core.RealmCN:
		return true
	case realmCodeArts:
		return codearts.LoadConfig(d.cfg.AccountsDir).Enabled
	case realmQuWork:
		return quwork.LoadConfig(d.cfg.AccountsDir).Enabled
	case realmDoubaoWork:
		return doubaowork.LoadConfig(d.cfg.AccountsDir).Enabled
	case realmTrae:
		return trae.LoadConfig(d.settings, d.cfg.AccountsDir).Enabled
	default:
		return false
	}
}

// clockNow 返回数据面时钟；测试可注入 d.now 固定时间。
func (d *DataPlane) clockNow() time.Time {
	if d == nil || d.now == nil {
		return time.Now()
	}
	return d.now()
}

// autoCandidates 聚合四个通道的纯内存候选快照。
//
// 只有启用通道的账号才会进入快照；采集过程不发网络请求、不写磁盘，
// 调度热路径因此不受 IO 影响。
func (d *DataPlane) autoCandidates(now time.Time, cfg AutoPoolConfig) []core.AutoCandidate {
	if d == nil {
		return nil
	}
	out := make([]core.AutoCandidate, 0, 8)
	if d.pool != nil {
		out = append(out, d.pool.Candidates(now)...)
	}
	if d.autoChannelEnabled(realmCodeArts) {
		out = append(out, d.codeartsService().Candidates(now)...)
	}
	if d.autoChannelEnabled(realmQuWork) {
		out = append(out, d.quworkService().Candidates(now)...)
	}
	if d.autoChannelEnabled(realmDoubaoWork) {
		out = append(out, d.doubaoworkService().Candidates(now)...)
	}
	if d.autoChannelEnabled(realmTrae) {
		if manager, err := d.traeManager(); err == nil && manager != nil {
			out = append(out, manager.Candidates(now)...)
		}
	}
	for i := range out {
		out[i].Enabled = out[i].Enabled && d.autoChannelEnabled(out[i].Realm)
	}
	return out
}

// autoEnabledRealms 构造本次请求允许的通道集合（扣掉用户显式排除的通道）。
func (d *DataPlane) autoEnabledRealms(cfg AutoPoolConfig) map[string]bool {
	enabled := make(map[string]bool, len(autoRealRealms))
	for _, realm := range autoRealRealms {
		if autoRealmExcluded(cfg.ExcludeRealms, realm) {
			continue
		}
		if d.autoChannelEnabled(realm) {
			enabled[realm] = true
		}
	}
	return enabled
}

// autoRealmExcluded 报告通道是否在排除列表里（大小写与空白不敏感）。
func autoRealmExcluded(excluded []string, realm string) bool {
	realm = normalizeRealmAlias(realm)
	for _, item := range excluded {
		if normalizeRealmAlias(item) == realm {
			return true
		}
	}
	return false
}

// autoPoolReady 报告自动池是否可作为默认出口：开关打开，且至少有一个真实
// 通道存在可调度账号。纯内存判断，供 /realm 的可选性与写入校验使用。
func (d *DataPlane) autoPoolReady() bool {
	if d == nil || d.settings == nil {
		return false
	}
	cfg := LoadAutoPoolConfig(d.settings)
	if !cfg.Enabled {
		return false
	}
	for _, cand := range d.autoCandidates(d.clockNow(), cfg) {
		if cand.Enabled {
			return true
		}
	}
	return false
}

// autoRouterInstance 返回数据面唯一的 autoRouter（懒建，配置在每次调度前
// 用 settings 的最新值覆盖，保证面板改配置后无需重启）。
func (d *DataPlane) autoRouterInstance() *autoRouter {
	d.autoRouterOnce.Do(func() {
		d.autoRouterInst = newAutoRouter(LoadAutoPoolConfig(d.settings))
	})
	return d.autoRouterInst
}

// ensureAutoModelCatalog 把 WorkBuddy 的只读模型目录快照注入账号池，
// 让 core 侧候选快照也能携带 SupportsVision / Models，而不用反向依赖 server。
func (d *DataPlane) ensureAutoModelCatalog() {
	d.autoCatalogOnce.Do(func() {
		if d.pool == nil {
			return
		}
		d.pool.SetAutoModelCatalog(func(realm string) []string {
			if d.models == nil {
				return nil
			}
			entry, ok := d.models.cachedConfig(realm)
			if !ok {
				return nil
			}
			ids := make([]string, 0, len(entry.models))
			for _, model := range entry.models {
				ids = append(ids, model.ID)
			}
			return ids
		})
	})
}

// autoModelAggregate 聚合各渠道同一模型的元数据；channels 始终按 autoRealRealms 输出。
type autoModelAggregate struct {
	id       string
	ownedBy  string
	created  int64
	fields   map[string]any
	channels map[string]bool
}

// autoModelRawMap 把模型条目归一成 JSON 通用字段表，方便做并集合并。
func autoModelRawMap(value any) map[string]any {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	return fields
}

// autoModelNumber 读取 JSON 解码后的数值（部分入口是原生 int 字段）。
func autoModelNumber(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	default:
		return 0, false
	}
}

// autoModelBool 读取能力标志，只认 JSON 布尔真值。
func autoModelBool(value any) bool {
	flag, ok := value.(bool)
	return ok && flag
}

// autoModelMaxField 标记跨渠道合并时取最大值的容量字段。
func autoModelMaxField(key string) bool {
	switch key {
	case "context_window", "context_length", "max_input_tokens",
		"max_output_tokens", "max_completion_tokens", "max_tokens", "max_output":
		return true
	default:
		return false
	}
}

// autoModelIdentityField 是聚合时单独处理的顶层字段，不进入合并字段表。
func autoModelIdentityField(key string) bool {
	switch key {
	case "id", "object", "created", "owned_by", "channels", "disabled_accounts":
		return true
	default:
		return false
	}
}

// autoUnionJSONItems 保序合并数组（如 reasoning_efforts、input_modalities），去掉完全相同的项。
func autoUnionJSONItems(left, right []any) []any {
	out := make([]any, 0, len(left)+len(right))
	seen := make(map[string]bool, len(left)+len(right))
	for _, item := range append(append([]any(nil), left...), right...) {
		raw, err := json.Marshal(item)
		if err != nil {
			continue
		}
		key := string(raw)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, item)
	}
	return out
}

// autoMergeModelFields 合并同模型的多渠道元数据：
// 能力布尔取并集、容量数字取最大、字符串保留首个非空值、数组取并集。
func autoMergeModelFields(dst, src map[string]any) {
	for key, incoming := range src {
		if autoModelIdentityField(key) || incoming == nil {
			continue
		}
		existing, ok := dst[key]
		if !ok || existing == nil {
			dst[key] = incoming
			continue
		}
		if incomingMap, ok := incoming.(map[string]any); ok {
			if existingMap, ok := existing.(map[string]any); ok {
				autoMergeModelFields(existingMap, incomingMap)
			}
			continue
		}
		switch left := existing.(type) {
		case bool:
			if right, ok := incoming.(bool); ok {
				dst[key] = left || right
			}
		case float64:
			if right, ok := incoming.(float64); ok && autoModelMaxField(key) && right > left {
				dst[key] = right
			}
		case string:
			if right, ok := incoming.(string); ok && strings.TrimSpace(left) == "" && strings.TrimSpace(right) != "" {
				dst[key] = right
			}
		case []any:
			if right, ok := incoming.([]any); ok {
				dst[key] = autoUnionJSONItems(left, right)
			}
		}
	}
}

// autoFinalizeModelFields 对齐能力别名与容量别名，保证合并结果可被前端完整消费。
func autoFinalizeModelFields(fields map[string]any) {
	maxContext := 0.0
	for _, key := range []string{"context_length", "max_input_tokens", "context_window"} {
		if value, ok := autoModelNumber(fields[key]); ok && value > maxContext {
			maxContext = value
		}
	}
	if maxContext > 0 {
		fields["context_length"] = maxContext
		fields["max_input_tokens"] = maxContext
		fields["context_window"] = maxContext
	}
	maxOutput := 0.0
	for _, key := range []string{"max_output_tokens", "max_completion_tokens", "max_tokens", "max_output"} {
		if value, ok := autoModelNumber(fields[key]); ok && value > maxOutput {
			maxOutput = value
		}
	}
	if maxOutput > 0 {
		fields["max_output_tokens"] = maxOutput
		fields["max_completion_tokens"] = maxOutput
		fields["max_tokens"] = maxOutput
		fields["max_output"] = maxOutput
	}

	capabilities, _ := fields["capabilities"].(map[string]any)
	abilities, _ := fields["abilities"].(map[string]any)
	vision := autoModelBool(fields["supports_vision"]) || autoModelBool(fields["supports_images"])
	vision = vision || autoModelBool(fields["vision"]) || autoModelBool(fields["multimodal"])
	vision = vision || autoModelBool(capabilities["vision"]) || autoModelBool(abilities["vision"])
	tools := autoModelBool(fields["supports_tool_calls"]) || autoModelBool(fields["tool_calls"])
	tools = tools || autoModelBool(capabilities["tool_calls"]) || autoModelBool(capabilities["tools"])
	tools = tools || autoModelBool(abilities["functionCall"]) || autoModelBool(abilities["function_call"])
	reasoning := autoModelBool(fields["supports_reasoning"]) || autoModelBool(fields["reasoning"])
	reasoning = reasoning || autoModelBool(capabilities["reasoning"]) || autoModelBool(abilities["reasoning"])
	if efforts, ok := fields["reasoning_efforts"].([]any); ok && len(efforts) > 0 {
		reasoning = true
	}
	fields["supports_vision"] = vision
	fields["supports_tool_calls"] = tools
	fields["supports_reasoning"] = reasoning
	for _, key := range []string{"supports_images", "vision", "multimodal"} {
		if _, ok := fields[key]; ok {
			fields[key] = vision
		}
	}
	if capabilities != nil {
		capabilities["vision"] = vision
		capabilities["tool_calls"] = tools
		capabilities["reasoning"] = reasoning
	}
	if abilities != nil {
		abilities["vision"] = vision
		abilities["functionCall"] = tools
		abilities["function_call"] = tools
		abilities["reasoning"] = reasoning
	}
}

// autoWorkbuddyCatalog 优先读内存目录，其次读磁盘快照；若均不存在，仅在该渠道
// 至少有一个账号时才回落到本地兜底清单，避免无账号渠道给 auto 模型误打标签。
func (d *DataPlane) autoWorkbuddyCatalog(realm string) ([]workbuddy.Model, bool) {
	if d.models != nil {
		if entry, ok := d.models.cachedConfig(realm); ok {
			return entry.models, true
		}
	}
	if models, _, ok := d.loadCatalogDump(realm); ok {
		return models, true
	}
	if rt, _ := d.channelRuntimeDetail(realm); rt.TotalAccounts > 0 {
		return d.localModels(), true
	}
	return nil, false
}

// autoExtensionCatalog 返回扩展渠道的只读内存目录（不触发远端刷新）。
func (d *DataPlane) autoExtensionCatalog(realm string) []map[string]any {
	switch realm {
	case realmCodeArts:
		return d.codeartsService().CachedModelEntries()
	case realmQuWork:
		return d.quworkService().CachedModelEntries()
	case realmDoubaoWork:
		return d.doubaoworkService().ModelEntries(false)
	case realmTrae:
		if manager, err := d.traeManager(); err == nil && manager != nil {
			return manager.CachedModelEntries()
		}
	}
	return nil
}

// autoModelList 聚合自动池的模型目录：保留各渠道完整元数据，合并能力与容量，
// 并附带当前可用渠道 channels。全部来自只读缓存/磁盘快照，不会触发上游拉取。
func (d *DataPlane) autoModelList(cfg AutoPoolConfig) []workbuddy.Model {
	aggregates := make(map[string]*autoModelAggregate, 16)
	add := func(realm, id, ownedBy string) *autoModelAggregate {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		item := aggregates[id]
		if item == nil {
			item = &autoModelAggregate{
				id:       id,
				ownedBy:  ownedBy,
				fields:   make(map[string]any),
				channels: make(map[string]bool),
			}
			aggregates[id] = item
		}
		if realm != "" {
			item.channels[realm] = true
		}
		return item
	}
	merge := func(item *autoModelAggregate, fields map[string]any) {
		if item == nil || fields == nil {
			return
		}
		if item.created == 0 {
			if created, ok := autoModelNumber(fields["created"]); ok && created > 0 {
				item.created = int64(created)
			}
		}
		autoMergeModelFields(item.fields, fields)
	}

	eligible := make([]string, 0, len(autoRealRealms))
	for _, realm := range autoRealRealms {
		if autoRealmExcluded(cfg.ExcludeRealms, realm) || !d.autoChannelEnabled(realm) {
			continue
		}
		if realm == core.RealmIntl || realm == core.RealmCN {
			models, ok := d.autoWorkbuddyCatalog(realm)
			if !ok {
				continue
			}
			eligible = append(eligible, realm)
			for _, model := range models {
				item := add(realm, model.ID, ServiceName)
				merge(item, autoModelRawMap(model))
			}
			continue
		}
		eligible = append(eligible, realm)
		for _, entry := range d.autoExtensionCatalog(realm) {
			id := strings.TrimSpace(stringField(entry, "id"))
			item := add(realm, id, realm)
			merge(item, autoModelRawMap(entry))
		}
	}

	// flash 是跨通道统一默认入口；即便目录未标注，也视为所有可用通道可用。
	flash := aggregates[autoPoolModelFlash]
	if flash == nil {
		flash = add("", autoPoolModelFlash, ServiceName)
	}
	for _, realm := range eligible {
		flash.channels[realm] = true
	}

	out := make([]workbuddy.Model, 0, len(aggregates))
	for _, item := range aggregates {
		autoFinalizeModelFields(item.fields)
		channels := make([]string, 0, len(item.channels))
		for _, realm := range autoRealRealms {
			if item.channels[realm] {
				channels = append(channels, realm)
			}
		}
		item.fields["channels"] = channels
		extra := make(map[string]json.RawMessage, len(item.fields))
		for key, value := range item.fields {
			raw, err := json.Marshal(value)
			if err != nil {
				continue
			}
			extra[key] = raw
		}
		out = append(out, workbuddy.Model{
			ID:      item.id,
			Object:  "model",
			Created: item.created,
			OwnedBy: item.ownedBy,
			Extra:   extra,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// autoRequestFeatures 是从请求体里轻量提取的调度特征。
type autoRequestFeatures struct {
	Model          string
	Stream         bool
	NeedsVision    bool
	SessionID      string
	ConversationID string
	FirstMessage   string
}

// parseAutoRequestFeatures 尽力解析请求体；解析失败不阻断调度，只是少了
// 粘性与视觉判断所需的字段。
func parseAutoRequestFeatures(body []byte) autoRequestFeatures {
	var features autoRequestFeatures
	if len(body) == 0 {
		return features
	}
	var payload struct {
		Model          string `json:"model"`
		Stream         bool   `json:"stream"`
		SessionID      string `json:"session_id"`
		ConversationID string `json:"conversation_id"`
		Messages       []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return features
	}
	features.Model = strings.TrimSpace(payload.Model)
	features.Stream = payload.Stream
	features.SessionID = strings.TrimSpace(payload.SessionID)
	features.ConversationID = strings.TrimSpace(payload.ConversationID)
	features.NeedsVision = autoBodyNeedsVision(body)
	for _, message := range payload.Messages {
		if message.Role != "system" && message.Role != "user" {
			continue
		}
		features.FirstMessage = autoContentText(message.Content)
		break
	}
	return features
}

// autoContentText 把字符串或分段数组形式的 content 摊平成文本。
func autoContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var builder strings.Builder
	for _, part := range parts {
		if part.Type != "text" || part.Text == "" {
			continue
		}
		if builder.Len() > 0 {
			builder.WriteString("\n")
		}
		builder.WriteString(part.Text)
	}
	return strings.TrimSpace(builder.String())
}

// autoBodyNeedsVision 用轻量字节扫描判断请求是否携带视觉输入块
// （OpenAI image_url / Responses input_image / 多模态 image 键）。
func autoBodyNeedsVision(body []byte) bool {
	for _, marker := range [][]byte{
		[]byte(`"image_url"`),
		[]byte(`"input_image"`),
		[]byte(`"image":`),
		[]byte(`"type":"image`),
		[]byte(`"type": "image`),
	} {
		if bytes.Contains(body, marker) {
			return true
		}
	}
	return false
}

// autoRouteRequest 组装一次调度的请求特征（粘性键、白名单、通道集合）。
func (d *DataPlane) autoRouteRequest(record *apiKeyRecord, body []byte, cfg AutoPoolConfig) AutoRouteRequest {
	return d.autoRouteRequestWithHTTP(nil, record, body, cfg)
}

// autoRouteRequestWithHTTP 结合 HTTP 头与请求体组装调度特征，保证 Chat/Responses/Messages
// 与 WorkBuddy/CodeArts/QuWork/Trae 共享同一套会话粘性键提取规则。
func (d *DataPlane) autoRouteRequestWithHTTP(r *http.Request, record *apiKeyRecord, body []byte, cfg AutoPoolConfig) AutoRouteRequest {
	features := parseAutoRequestFeatures(body)
	req := AutoRouteRequest{
		Model:         features.Model,
		NeedsVision:   features.NeedsVision,
		EnabledRealms: d.autoEnabledRealms(cfg),
	}
	// 粘性键优先走统一的 extractSessionKeyFromRaw（支持 X-Conversation-ID / X-Session-ID /
	// prompt_cache_key / metadata.user_id / user 以及 Chat/Responses/Messages 首条 user 指纹），
	// 仅在无法提取时回退到原有 BuildStickyKey。
	keyID := autoRecordKeyID(record)
	req.StickyKey = extractSessionKeyFromRaw(r, body, keyID)
	if req.StickyKey == "" {
		req.StickyKey = BuildStickyKey(features.SessionID, features.ConversationID, keyID, features.FirstMessage)
	}
	req.PrefixKey = extractPrefixKeyFromRaw(body, keyID)
	if record == nil {
		return req
	}
	if len(record.Models) > 0 {
		req.AllowedModels = make(map[string]bool, len(record.Models))
		for _, id := range record.Models {
			req.AllowedModels[strings.TrimSpace(id)] = true
		}
	}
	if len(record.Accounts) > 0 {
		req.AllowedAccounts = make(map[string]bool, len(record.Accounts))
		for _, uid := range record.Accounts {
			req.AllowedAccounts[strings.TrimSpace(uid)] = true
		}
	}
	return req
}

// autoRecordKeyID 取密钥记录的稳定标识（优先自定义 id，退回密钥原文）。
func autoRecordKeyID(record *apiKeyRecord) string {
	if record == nil {
		return ""
	}
	if id := strings.TrimSpace(record.ID); id != "" {
		return id
	}
	return strings.TrimSpace(record.Key)
}
