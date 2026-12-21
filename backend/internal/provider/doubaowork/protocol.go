package doubaowork

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// 豆包网页端 /chat/completion 协议常量（来自 doubao2api config.example.json）
// ---------------------------------------------------------------------------

// DefaultModelName 是未显式指定模型时的默认对外模型 ID。
const DefaultModelName = defaultModelName

// DefaultMaxHistoryRunes 是首轮或跨账号切换压平历史时的默认字符预算，
// 避免超长首轮输入触发上游 502。
const DefaultMaxHistoryRunes = 24000

// compactRetryHistoryRunes 是遇到上游 502/504 后可用的更紧历史预算。
const compactRetryHistoryRunes = 10000

// defaultChatQuery 是 /chat/completion 的客户端版本 query 参数。
var defaultChatQuery = map[string]string{
	"aid":                    "582478",
	"real_aid":               "582478",
	"channel":                "win",
	"client_platform":        "pc_client",
	"device_platform":        "web",
	"doubao_device_platform": "desktop",
	"doubao_pc_version":      "2.32.6",
	"pc_version":             "2.32.6",
	"pkg_type":               "release_version",
	"language":               "zh",
	"region":                 "CN",
	"sys_region":             "CN",
	"runtime":                "web",
	"runtime_version":        "3.42.0",
	"samantha_web":           "1",
	"use-olympus-account":    "1",
	"version_code":           "20800",
	"web_platform":           "desktop",
	"chromium_version":       "147.0.7727.149",
}

// upstreamUserAgent 是豆包桌面客户端 User-Agent（与 doubao2api 默认一致）。
const upstreamUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/147.0.0.0 Safari/537.36 SamanthaDoubao/2.32.6"

const (
	defaultBotID         = "7338286299411103781"
	defaultModeID        = "3"
	defaultEffort        = "4"
	defaultMemoryProfile = "300k_230"
	defaultTotalWindow   = 300000
	defaultModelName     = "deepseek-v4-flash"
	defaultCheckinScene  = "pc_incentive_task_mvp_v3"
	upstreamChatPath     = "/chat/completion"
	upstreamQuotaPath    = "/alice/commerce/sale/subscription/quota/summary/"
	upstreamRewardHost   = "https://www.doubao.com"
	upstreamQuotaReferer = "https://www.doubao.com/"
)

// ---------------------------------------------------------------------------
// 模型目录：上下文窗口、memory_profile、别名、思考强度
// ---------------------------------------------------------------------------

// ModelSpec 是一个对外暴露的「豆包工作」模型说明。
type ModelSpec struct {
	ID              string   `json:"id"`
	Display         string   `json:"display"`
	Upstream        string   `json:"-"`
	ItemID          string   `json:"item_id,omitempty"`
	Ratio           string   `json:"ratio,omitempty"`
	MemoryProfile   string   `json:"memory_profile"`
	TotalWindow     int      `json:"total_window_size"`
	ContextLength   int      `json:"context_length"`
	MaxOutput       int      `json:"max_output_tokens"`
	Aliases         []string `json:"aliases,omitempty"`
	ReasoningLevels []string `json:"reasoning_levels,omitempty"`
}

// builtinModels 对齐 doubao2api config.example.json 的 models / model_aliases /
// model_params（model_item_key 取 model_aliases 的值）。
var builtinModels = []ModelSpec{
	{ID: "auto", Display: "自动", Upstream: "9", ItemID: "9", Ratio: "免费", MemoryProfile: "256k", TotalWindow: 256000, ContextLength: 256000, MaxOutput: 32768},
	{ID: "doubao-2.1-lite", Display: "豆包 2.1 Lite", Upstream: "seed-lite-7b", ItemID: "10001", Ratio: "限时 0.01x", MemoryProfile: "256k", TotalWindow: 256000, ContextLength: 256000, MaxOutput: 32768},
	{ID: "doubao-2.1-pro", Display: "豆包 2.1 Pro", Upstream: "5", ItemID: "5", Ratio: "0.65x", MemoryProfile: "256k", TotalWindow: 256000, ContextLength: 256000, MaxOutput: 32768},
	{ID: "deepseek-v4-flash", Display: "DeepSeek V4.1 Flash", Upstream: "person-deepseek-v4-1-flash-261017", ItemID: "10001", Ratio: "限时 0.01x", MemoryProfile: "300k_230", TotalWindow: 300000, ContextLength: 300000, MaxOutput: 65536, Aliases: []string{"doubao", "deepseek"}},
	{ID: "deepseek-v4-pro", Display: "DeepSeek V4 Pro", Upstream: "person-deepseek-v4-pro-ga-260813", ItemID: "10001", Ratio: "0.46x", MemoryProfile: "300k_230", TotalWindow: 300000, ContextLength: 300000, MaxOutput: 65536},
	{ID: "kimi-k3", Display: "Kimi K3", Upstream: "person-kimi-k3-261111", ItemID: "10001", Ratio: "1.48x", MemoryProfile: "300k_230", TotalWindow: 300000, ContextLength: 300000, MaxOutput: 65536},
	{ID: "kimi-k3.1-pro", Display: "Kimi K3.1 Pro", Upstream: "person-kimi-k3-1-pro-261111", ItemID: "10001", Ratio: "0.95x", MemoryProfile: "300k_230", TotalWindow: 300000, ContextLength: 300000, MaxOutput: 65536},
	{ID: "kimi-k3.1-pro-fast", Display: "Kimi K3.1 Pro 高速", Upstream: "person-kimi-k3-1-pro-highspeed-261111", ItemID: "10001", Ratio: "1.44x", MemoryProfile: "300k_230", TotalWindow: 300000, ContextLength: 300000, MaxOutput: 65536},
	{ID: "glm-5.3", Display: "GLM 5.3", Upstream: "person-glm-5-3-261111", ItemID: "10001", Ratio: "0.80x", MemoryProfile: "300k_230", TotalWindow: 300000, ContextLength: 300000, MaxOutput: 65536},
	{ID: "glm-5.3-flash", Display: "GLM 5.3 Flash", Upstream: "person-glm-5-3-flash-261111", ItemID: "10001", Ratio: "0.08x", MemoryProfile: "300k_230", TotalWindow: 300000, ContextLength: 300000, MaxOutput: 65536},
}

// reasoningLevels 是豆包工作模式模型支持的思考强度档位。
var reasoningLevels = []string{"3", "4", "5", "6", "7"}

// ModelSpecs 返回内置模型目录的副本。
func ModelSpecs() []ModelSpec {
	out := make([]ModelSpec, len(builtinModels))
	copy(out, builtinModels)
	for i := range out {
		out[i].ReasoningLevels = append([]string(nil), reasoningLevels...)
	}
	return out
}

// SpecByID 按 id（含别名）查模型说明。
func SpecByID(id string) *ModelSpec {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	for i := range builtinModels {
		if builtinModels[i].ID == id {
			sp := builtinModels[i]
			return &sp
		}
		for _, alias := range builtinModels[i].Aliases {
			if alias == id {
				sp := builtinModels[i]
				return &sp
			}
		}
	}
	return nil
}

// ModelSuffixes 是模型名的思考强度后缀（与 doubao2api ParseModelModifiers 一致）。
var modelSuffixes = []struct {
	suffix   string
	effort   string
	thinkTag bool
}{
	{"-thinking", "5", true},
	{"-think", "5", true},
	{"-no-think", "0", false},
	{"-nothink", "0", false},
	{"-max", "7", false},
	{"-xhigh", "6", false},
	{"-high", "5", false},
	{"-medium", "4", false},
	{"-low", "3", false},
	{"-auto", "8", false},
}

// ParsedModel 是模型名解析结果。
type ParsedModel struct {
	Raw          string
	Spec         *ModelSpec // nil 表示未知模型（原样透传 upstream key）
	DisplayModel string
	UpstreamKey  string
	Effort       string // 后缀指定的思考强度（空表示请求体/默认值说了算）
	ThinkTag     bool
}

// ParseModel 解析请求里的 model 名：别名、-think/-low/... 后缀。
func ParseModel(raw, defaultModel string) ParsedModel {
	name := strings.TrimSpace(raw)
	if name == "" {
		name = strings.TrimSpace(defaultModel)
	}
	if name == "" {
		name = defaultModelName
	}
	res := ParsedModel{Raw: name, DisplayModel: name}
	if sp := SpecByID(name); sp != nil {
		res.Spec = sp
		res.DisplayModel = sp.ID
		res.UpstreamKey = sp.Upstream
		return res
	}
	lower := strings.ToLower(name)
	for _, s := range modelSuffixes {
		if strings.HasSuffix(lower, s.suffix) && len(name) > len(s.suffix) {
			cand := name[:len(name)-len(s.suffix)]
			if sp := SpecByID(cand); sp != nil {
				res.Spec = sp
				res.DisplayModel = sp.ID
				res.UpstreamKey = sp.Upstream
				res.Effort = s.effort
				res.ThinkTag = s.thinkTag
				return res
			}
		}
	}
	// 未知模型：按原样当 upstream key 透传（上游会报错，这里不做本地拒绝）。
	res.UpstreamKey = name
	return res
}

// EffortOverride 解析请求体里的 reasoning_effort / reasoning_effort 字段。
func EffortOverride(v any) string {
	switch t := v.(type) {
	case string:
		return normalizeEffort(t)
	case float64:
		return normalizeEffort(fmt.Sprintf("%d", int(t)))
	}
	return ""
}

// normalizeEffort 对齐 doubao2api normalizeEffort。
func normalizeEffort(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return ""
	case "none", "off", "disabled", "0":
		return "0"
	case "auto", "自动", "8":
		return "8"
	case "minimal", "low", "低", "1", "3":
		return "3"
	case "medium", "中", "2", "4":
		return "4"
	case "high", "高", "5":
		return "5"
	case "xhigh", "极高", "6":
		return "6"
	case "max", "maximum", "最高", "7":
		return "7"
	}
	return ""
}

// ResolveEffort 按「后缀 > 请求体 > 配置默认」的顺序得出最终思考强度。
func ResolveEffort(p ParsedModel, requested any, fallback string) string {
	if p.Effort != "" {
		return p.Effort
	}
	if v := EffortOverride(requested); v != "" {
		return v
	}
	if f := normalizeEffort(fallback); f != "" {
		return f
	}
	return defaultEffort
}

// FormatModelEntry 生成 /v1/models 里的模型条目。
func FormatModelEntry(sp ModelSpec, cfg Config) map[string]any {
	display := sp.Display
	if display == "" {
		display = sp.ID
	}
	window := sp.TotalWindow
	if window <= 0 {
		window = defaultTotalWindow
	}
	contextLength := sp.ContextLength
	if contextLength <= 0 {
		contextLength = window
	}
	out := map[string]any{
		"id":                    sp.ID,
		"object":                "model",
		"owned_by":              "doubaowork",
		"name":                  display,
		"supports_vision":       true,
		"supports_tool_calls":   true,
		"supports_reasoning":    true,
		"context_length":        contextLength,
		"max_output_tokens":     sp.MaxOutput,
		"context_window":        window,
		"memory_profile":        sp.MemoryProfile,
		"reasoning_efforts":     append([]string(nil), reasoningLevels...),
		"default_effort":        ResolveEffort(ParsedModel{Spec: &sp}, nil, cfg.ReasoningEffort),
		"reasoning_can_disable": true,
	}
	if sp.Ratio != "" {
		out["ratio"] = sp.Ratio
	}
	if sp.ItemID != "" {
		out["item_id"] = sp.ItemID
	}
	if len(sp.Aliases) > 0 {
		out["aliases"] = append([]string(nil), sp.Aliases...)
	}
	if sp.ID == cfg.DefaultModel {
		out["default"] = true
	}
	return out
}

// ModelEntries 返回当前配置下的模型目录（内置 10 个模型）。
func ModelEntries(cfg Config) []map[string]any {
	specs := ModelSpecs()
	out := make([]map[string]any, 0, len(specs))
	for _, sp := range specs {
		out = append(out, FormatModelEntry(sp, cfg))
	}
	return out
}

// ---------------------------------------------------------------------------
// /chat/completion 请求体构造
// ---------------------------------------------------------------------------

// chatMsg 是内部使用的消息形态（保留纯文本正文、历史占位文本、图片列表、tool_call_id 与 assistant tool_calls）。
type chatMsg struct {
	Role           string
	Name           string
	ToolCallID     string
	Content        string
	HistoryContent string
	Images         []ImageInput
	ToolCalls      []chatToolCall
}

// parseMessages 把 OpenAI 风格 messages 数组转成 chatMsg 列表。
func parseMessages(raw any) []chatMsg {
	var arr []any
	switch v := raw.(type) {
	case []any:
		arr = v
	case []map[string]any:
		arr = make([]any, len(v))
		for i, m := range v {
			arr[i] = m
		}
	}
	out := make([]chatMsg, 0, len(arr))
	for _, item := range arr {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		plain, hist, imgs := parseContentParts(m["content"])
		msg := chatMsg{
			Role:           str(m["role"]),
			Name:           str(m["name"]),
			ToolCallID:     str(m["tool_call_id"]),
			Content:        plain,
			HistoryContent: hist,
			Images:         imgs,
			ToolCalls:      parseMsgToolCalls(m["tool_calls"]),
		}
		out = append(out, msg)
	}
	return out
}

func parseMsgToolCalls(raw any) []chatToolCall {
	var items []any
	switch v := raw.(type) {
	case []any:
		items = v
	case []map[string]any:
		items = make([]any, len(v))
		for i, m := range v {
			items[i] = m
		}
	default:
		return nil
	}
	out := make([]chatToolCall, 0, len(items))
	for _, it := range items {
		m, _ := it.(map[string]any)
		if m == nil {
			continue
		}
		fn, _ := m["function"].(map[string]any)
		name := strings.TrimSpace(str(m["name"]))
		args := str(m["arguments"])
		if fn != nil {
			if n := strings.TrimSpace(str(fn["name"])); n != "" {
				name = n
			}
			if rawArgs, ok := fn["arguments"]; ok && rawArgs != nil {
				if s, ok := rawArgs.(string); ok {
					args = s
				} else if b, err := json.Marshal(rawArgs); err == nil {
					args = string(b)
				}
			}
		}
		if name == "" {
			continue
		}
		out = append(out, chatToolCall{
			ID:        str(m["id"]),
			Name:      name,
			Arguments: args,
		})
	}
	return out
}

// contentText 把 content 字段（字符串或 [{type:text,text:...}] 数组）转成纯文本（不插 [图片] 占位）。
func contentText(v any) string {
	plain, _, _ := parseContentParts(v)
	return plain
}

func extractImageInput(p map[string]any) (ImageInput, bool) {
	if p == nil {
		return ImageInput{}, false
	}
	typ := strings.ToLower(strings.TrimSpace(str(p["type"])))
	_, hasImageURL := p["image_url"]
	if typ != "image_url" && typ != "image" && typ != "input_image" && (typ != "" || !hasImageURL) {
		return ImageInput{}, false
	}
	var imgURL string
	switch v := p["image_url"].(type) {
	case string:
		imgURL = v
	case map[string]any:
		imgURL = str(v["url"])
	}
	if strings.TrimSpace(imgURL) == "" {
		imgURL = str(p["url"])
	}
	if strings.TrimSpace(imgURL) == "" {
		if src, ok := p["source"].(map[string]any); ok {
			switch strings.ToLower(strings.TrimSpace(str(src["type"]))) {
			case "base64":
				if data := strings.TrimSpace(str(src["data"])); data != "" {
					mime := strings.TrimSpace(str(src["media_type"]))
					if mime == "" {
						mime = "image/png"
					}
					imgURL = "data:" + mime + ";base64," + data
				}
			default:
				imgURL = str(src["url"])
			}
		}
	}
	if strings.TrimSpace(imgURL) == "" {
		if data := strings.TrimSpace(str(p["data"])); data != "" {
			mime := firstNonEmpty(str(p["mimeType"]), str(p["mime_type"]), "image/png")
			imgURL = "data:" + mime + ";base64," + data
		}
	}
	return ImageInput{URL: strings.TrimSpace(imgURL)}, true
}

func parseContentParts(v any) (plain string, history string, images []ImageInput) {
	switch t := v.(type) {
	case string:
		return t, t, nil
	case []any, []map[string]any:
		var items []any
		if arr, ok := t.([]any); ok {
			items = arr
		} else if arr, ok := t.([]map[string]any); ok {
			items = make([]any, len(arr))
			for i, m := range arr {
				items[i] = m
			}
		}
		var pb, hb strings.Builder
		for _, pv := range items {
			if s, ok := pv.(string); ok {
				pb.WriteString(s)
				hb.WriteString(s)
				continue
			}
			p, _ := pv.(map[string]any)
			if p == nil {
				continue
			}
			if img, isImg := extractImageInput(p); isImg {
				images = append(images, img)
				hb.WriteString("\n[图片]\n")
				continue
			}
			if s := str(p["text"]); s != "" {
				pb.WriteString(s)
				hb.WriteString(s)
				continue
			}
			if s := str(p["content"]); s != "" {
				pb.WriteString(s)
				hb.WriteString(s)
			}
		}
		return pb.String(), hb.String(), images
	default:
		return "", "", nil
	}
}

func lastTurnRange(msgs []chatMsg) (int, int) {
	start := len(msgs)
	for i := len(msgs) - 1; i >= 0; i-- {
		r := strings.ToLower(strings.TrimSpace(msgs[i].Role))
		if r == "user" || r == "tool" {
			start = i
		} else {
			break
		}
	}
	end := len(msgs)
	if start >= len(msgs) {
		for i := len(msgs) - 1; i >= 0; i-- {
			r := strings.ToLower(strings.TrimSpace(msgs[i].Role))
			if r == "user" || r == "tool" {
				start = i
				end = i + 1
				break
			}
		}
	}
	return start, end
}

// ExtractCurrentTurnImages 只提取当前轮次（lastTurnStart..lastTurnEnd 中 user 和 tool 消息）的图片。
func ExtractCurrentTurnImages(payload map[string]any) []ImageInput {
	if payload == nil {
		return nil
	}
	msgs := parseMessages(payload["messages"])
	start, end := lastTurnRange(msgs)
	if start >= end {
		return nil
	}
	var out []ImageInput
	for i := start; i < end; i++ {
		if len(msgs[i].Images) > 0 {
			out = append(out, msgs[i].Images...)
		}
	}
	return out
}

// buildBodyOptions 是 BuildChatBody 的可选项。
type buildBodyOptions struct {
	Config          Config
	ConversationID  string
	Flatten         bool
	MaxHistoryRunes int
	UniqueKey       string
	Effort          string
	Images          []UploadedImage
}

// flattenHistory 在首轮或跨号新建会话时压平历史消息：
// 1. system/developer 提示完整保留；
// 2. 历史中的超长 tool / assistant / user 内容按角色做头尾摘要；
// 3. 当总历史超出 maxRunes 时，优先保留最近轮次并折叠更早消息。
func flattenHistory(msgs []chatMsg, lastTurnStart, maxRunes int) string {
	if lastTurnStart <= 0 {
		return ""
	}
	if maxRunes <= 0 {
		maxRunes = DefaultMaxHistoryRunes
	}
	toolCap, asstCap, userCap := 2000, 3000, 4000
	if maxRunes <= 12000 {
		toolCap, asstCap, userCap = 1000, 1500, 2000
	}

	var sysLines []string
	var turnLines []string
	sysRunes := 0

	for i := 0; i < lastTurnStart; i++ {
		m := msgs[i]
		t := strings.TrimSpace(m.HistoryContent)
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role == "assistant" && len(m.ToolCalls) > 0 {
			tcText := formatAssistantToolCalls(m.ToolCalls)
			if t != "" {
				t = t + "\n" + tcText
			} else {
				t = tcText
			}
		}
		if t == "" {
			continue
		}
		switch role {
		case "system", "developer":
			line := "系统指令：" + t + "\n"
			sysLines = append(sysLines, line)
			sysRunes += utf8.RuneCountInString(line)
		case "user":
			turnLines = append(turnLines, "用户："+clipHeadTail(t, userCap)+"\n")
		case "assistant":
			turnLines = append(turnLines, "助手："+clipHeadTail(t, asstCap)+"\n")
		case "tool":
			prefix := "工具返回"
			if m.Name != "" {
				prefix += "(" + m.Name + ")"
			}
			if m.ToolCallID != "" {
				prefix += "[" + m.ToolCallID + "]"
			}
			turnLines = append(turnLines, prefix+"："+clipHeadTail(t, toolCap)+"\n")
		default:
			turnLines = append(turnLines, m.Role+"："+clipHeadTail(t, userCap)+"\n")
		}
	}

	if len(sysLines) == 0 && len(turnLines) == 0 {
		return ""
	}

	turnBudget := maxRunes - sysRunes
	if turnBudget < 2000 {
		turnBudget = 2000
	}

	var keptRev []string
	used := 0
	for i := len(turnLines) - 1; i >= 0; i-- {
		line := turnLines[i]
		n := utf8.RuneCountInString(line)
		if len(keptRev) == 0 {
			if n > turnBudget {
				line = clipHeadTail(strings.TrimSuffix(line, "\n"), turnBudget) + "\n"
				n = utf8.RuneCountInString(line)
			}
			keptRev = append(keptRev, line)
			used += n
			continue
		}
		if used+n > turnBudget {
			break
		}
		keptRev = append(keptRev, line)
		used += n
	}

	dropped := len(turnLines) - len(keptRev)
	var b strings.Builder
	for _, s := range sysLines {
		b.WriteString(s)
	}
	if dropped > 0 {
		fmt.Fprintf(&b, "[已省略更早的 %d 条历史消息]\n", dropped)
	}
	for i := len(keptRev) - 1; i >= 0; i-- {
		b.WriteString(keptRev[i])
	}
	return b.String()
}

// BuildChatBody 把 OpenAI chat/completions 形状的请求体转换成豆包 /chat/completion
// 的请求体。返回 (body, parsedModel, effort, error)。
func BuildChatBody(payload map[string]any, model ParsedModel, o buildBodyOptions) ([]byte, string, error) {
	cfg := o.Config
	msgs := parseMessages(payload["messages"])
	if len(msgs) == 0 {
		return nil, "", errBadRequestMsg("messages 不能为空")
	}

	lastTurnStart, lastTurnEnd := lastTurnRange(msgs)

	var lastTurnParts []string
	turnHasImages := false
	if lastTurnStart < lastTurnEnd {
		for i := lastTurnStart; i < lastTurnEnd; i++ {
			m := msgs[i]
			if len(m.Images) > 0 {
				turnHasImages = true
			}
			t := strings.TrimSpace(m.Content)
			if strings.ToLower(strings.TrimSpace(m.Role)) == "tool" {
				hdr := "[工具返回"
				if m.Name != "" {
					hdr += " name=" + m.Name
				}
				if m.ToolCallID != "" {
					hdr += " call_id=" + m.ToolCallID
				}
				hdr += "]\n"
				lastTurnParts = append(lastTurnParts, hdr+t)
			} else if t != "" {
				lastTurnParts = append(lastTurnParts, t)
			}
		}
	}
	lastUser := strings.Join(lastTurnParts, "\n\n")
	hasImages := len(o.Images) > 0 || turnHasImages
	if lastTurnStart >= lastTurnEnd || (lastUser == "" && !hasImages) {
		return nil, "", errBadRequestMsg("缺少 user 消息")
	}
	if lastUser == "" && hasImages {
		lastUser = "请查看这张图片"
	}

	text := lastUser
	if o.ConversationID == "" && o.Flatten {
		maxHist := o.MaxHistoryRunes
		if maxHist <= 0 {
			maxHist = cfg.MaxHistoryRunes
		}
		if maxHist <= 0 {
			maxHist = DefaultMaxHistoryRunes
		}
		if hist := flattenHistory(msgs, lastTurnStart, maxHist); hist != "" {
			text = hist + "用户：" + lastUser
		}
	}

	tools, choiceMode, choiceForced, _, toolsActive := resolveToolConfig(payload)
	if toolsActive {
		if o.ConversationID == "" {
			text = buildToolsSystemPrompt(tools, choiceMode, choiceForced) + text
		}
		text = text + buildToolsTurnTail(choiceMode, choiceForced)
	} else {
		// 纯文本 API 模式：不使用 Agent / 沙箱能力，注入约束避免模型尝试调用豆包内置工具。
		const noBuiltinToolGuard = "[API运行约束] 当前处于纯文本 API 对话环境，严禁调用豆包内置的本地/云端工具、技能文档（skill）、文件读写、终端命令或沙箱环境；请勿读取任何技能说明或创建外部文件，直接把完整回答与代码输出在当前回复正文中。\n\n"
		const noBuiltinToolTail = "\n\n[重要执行约束] 严禁调用豆包内置沙箱、本地设备连接、技能文档或文件读写/交付工具，不要创建外部文件或后台等待，请直接把完整回答与代码输出在当前回复正文中。"
		if o.ConversationID == "" {
			text = noBuiltinToolGuard + text
		}
		text = text + noBuiltinToolTail
	}

	modeID := strings.TrimSpace(cfg.ModeID)
	if modeID == "" {
		modeID = defaultModeID
	}
	botID := strings.TrimSpace(cfg.BotID)
	if botID == "" {
		botID = defaultBotID
	}
	effort := strings.TrimSpace(o.Effort)
	if effort == "" {
		effort = defaultEffort
	}
	msgID := uuid()
	localConv := "local_" + randomDigits(16)
	nowMs := time.Now().UnixMilli()

	block := map[string]any{
		"block_type": 10000,
		"content": map[string]any{
			"text_block":     map[string]any{"text": text, "icon_url": "", "icon_url_dark": "", "summary": ""},
			"pc_event_block": "",
		},
		"block_id":      uuid(),
		"parent_id":     "",
		"meta_info":     []any{},
		"append_fields": []any{},
	}

	contentBlocks := make([]any, 0, 2)
	if len(o.Images) > 0 {
		attachments := make([]any, 0, len(o.Images))
		for _, img := range o.Images {
			name := strings.TrimSpace(img.Name)
			if name == "" {
				name = imageNameFor(img.Format)
			}
			attachments = append(attachments, map[string]any{
				"type":       1,
				"identifier": uuid(),
				"image": map[string]any{
					"name": name,
					"uri":  img.URI,
					"image_ori": map[string]any{
						"url":         "",
						"width":       img.Width,
						"height":      img.Height,
						"format":      img.Format,
						"url_formats": map[string]any{},
					},
				},
				"parse_state":   0,
				"review_state":  1,
				"upload_status": 1,
				"progress":      100,
				"src":           "",
			})
		}
		contentBlocks = append(contentBlocks, map[string]any{
			"block_type": 10052,
			"content": map[string]any{
				"attachment_block": map[string]any{
					"attachments": attachments,
				},
				"pc_event_block": "",
			},
			"block_id":      uuid(),
			"parent_id":     "",
			"meta_info":     []any{},
			"append_fields": []any{},
		})
	}
	contentBlocks = append(contentBlocks, block)

	body := map[string]any{
		"client_meta": map[string]any{
			"local_conversation_id": localConv,
			"conversation_id":       o.ConversationID,
			"bot_id":                botID,
			"last_section_id":       "",
			"last_message_index":    nil,
			"local_permissions": []any{
				map[string]any{"permission_name": "ACCESS_COARSE_LOCATION", "status": 1},
				map[string]any{"permission_name": "ACCESS_FINE_LOCATION", "status": 1},
				map[string]any{"permission_name": "ACCESS_BACKGROUND_LOCATION", "status": 1},
			},
		},
		"messages": []any{map[string]any{
			"local_message_id": msgID,
			"content_block":    contentBlocks,
			"message_status":   0,
		}},
	}

	uniqueKey := strings.TrimSpace(o.UniqueKey)
	if uniqueKey == "" {
		uniqueKey = uuid()
	}

	opt := map[string]any{
		"create_time_ms":            nowMs,
		"answer_with_suggest":       false,
		"agent_mode":                1,
		"need_deep_think":           10001,
		"unique_key":                uniqueKey,
		"start_seq":                 0,
		"need_create_conversation":  o.ConversationID == "",
		"conversation_init_option":  map[string]any{"need_ack_conversation": true},
		"sse_recv_event_options":    map[string]any{"support_chunk_delta": true},
		"support_lazy_fetch_stream": true,
		"is_old_user":               true,
		"message_storage_type":      0,
		"conversation_mode":         2,
	}

	opt["conversation_init_ext"] = map[string]any{
		"model_item_key":   model.UpstreamKey,
		"reasoning_effort": effort,
		"mode_id":          modeID,
	}
	// 注意：不要下发 model_extra_params。实测（网页版 Cookie 账户）带上
	// memory_profile / total_window_size 会让上游直接返回 STREAM_ERROR
	// 710020202 common invalid param；只保留 model_item_key + reasoning_effort。
	opt["model_config"] = map[string]any{
		"model_item_key":   model.UpstreamKey,
		"reasoning_effort": atoiSafe(effort),
	}
	opt["aggregate_params"] = map[string]any{
		"mention_skill_list":  "[]",
		"mention_plugin_list": "[]",
		"mention_ext":         "[{}]",
		"conversation_mode":   "2",
		"mode_id":             modeID,
		"model_item_key":      model.UpstreamKey,
		"agent_mode":          "1",
		"reasoning_effort":    effort,
		"provider_id":         "",
	}

	opt["ext"] = map[string]any{
		"use_deep_think":                "10001",
		"agent_mode":                    "1",
		"is_finish":                     "1",
		"conversation_init_option":      `{"need_ack_conversation":true}`,
		"commerce_credit_config_enable": "0",
	}
	body["ext"] = map[string]any{
		"use_deep_think":                "10001",
		"agent_mode":                    "1",
		"collection_id":                 "",
		"is_finish":                     "1",
		"commerce_credit_config_enable": "0",
		"conversation_init_option":      mustJSONString(map[string]any{"project_id": "", "need_ack_conversation": true}),
		"sub_conv_firstmet_type":        "1",
	}

	optionDefaults := map[string]any{
		"click_clear_context":         false,
		"collect_id":                  "",
		"connector_info_list":         []any{},
		"disable_sse_cache":           false,
		"edit_query_id":               []any{},
		"from_suggest":                false,
		"is_ai_playground":            false,
		"is_audio":                    false,
		"is_from_click_option":        false,
		"is_from_click_softlink":      false,
		"is_regen":                    false,
		"is_replace":                  false,
		"is_select_text":              false,
		"message_from":                0,
		"no_replace_for_regen":        false,
		"queue_client_state":          map[string]any{"queue_enabled": true, "queue_is_empty": true, "queue_submit_mode": 2},
		"recovery_option":             map[string]any{"is_recovery": false, "append_sse_event_scene": 0},
		"regen_instruction":           "",
		"regen_query_id":              []any{},
		"related_deleted_message_ids": map[string]any{},
		"resend_for_regen":            false,
		"scene_type":                  0,
		"select_text_action":          "",
		"send_message_scene":          "",
		"shared_app_id":               "",
		"shared_app_name":             "",
		"tts_switch":                  false,
	}
	for k, v := range optionDefaults {
		if _, ok := opt[k]; !ok {
			opt[k] = v
		}
	}
	body["option"] = opt
	body["user_context"] = []any{}

	raw, err := json.Marshal(body)
	if err != nil {
		return nil, "", errBadRequest("构造豆包请求体失败：%v", err)
	}
	return raw, effort, nil
}

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

func uuid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	s := hex.EncodeToString(b[:])
	return s[0:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32]
}

func randomDigits(n int) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n)
	}
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteByte(byte('0' + int(b[i%8])%10))
	}
	return sb.String()
}

func mustJSONString(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func itoa(i int) string { return fmt.Sprintf("%d", i) }

func atoiSafe(s string) int {
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if r < '0' || r > '9' {
			return n
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// extractCookieValue 从 Cookie 串里取某个键的值。
func extractCookieValue(cookie, key string) string {
	for _, part := range strings.Split(cookie, ";") {
		part = strings.TrimSpace(part)
		if k, v, ok := strings.Cut(part, "="); ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// normalizeCookie 清理用户粘贴的 Cookie（去 Cookie: 前缀、换行）。
func normalizeCookie(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "Cookie:")
	s = strings.TrimPrefix(s, "cookie:")
	s = strings.ReplaceAll(s, "\r", "")
	parts := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		p = strings.TrimSuffix(p, ";")
		if p != "" {
			cleaned = append(cleaned, p)
		}
	}
	return strings.Join(cleaned, "; ")
}

const tokensPerImageEstimate = 768

// estimatePromptTokens 按消息纯文本与工具调用内容估算 token，每张图片固定按 768 tokens 计入，
// 避免 base64 原文把 prompt_tokens 虚高数万。
func estimatePromptTokens(raw any) int {
	msgs := parseMessages(raw)
	if len(msgs) == 0 {
		return 0
	}
	total := 0
	for _, m := range msgs {
		if m.Content != "" {
			total += estimateTokens(m.Content)
		}
		if len(m.ToolCalls) > 0 {
			total += estimateTokens(formatAssistantToolCalls(m.ToolCalls))
		}
		total += len(m.Images) * tokensPerImageEstimate
	}
	return total
}

// estimateTokens 按字符数估算 token（1 token ≈ 1.7 字符）。
func estimateTokens(s string) int {
	n := utf8.RuneCountInString(s)
	if n == 0 {
		return 0
	}
	return int(math.Ceil(float64(n) / 1.7))
}

// maxRunesForTokens 把 max_tokens 折算成字符预算（用于流式截断）。
func maxRunesForTokens(maxTokens int) int {
	if maxTokens <= 0 {
		return 0
	}
	return int(float64(maxTokens) * 1.7)
}
