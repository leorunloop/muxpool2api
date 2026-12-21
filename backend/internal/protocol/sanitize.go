// Package protocol 提供聊天协议层的消息/工具清洗、配对修复、DSML 解析与流式 chunk 构造。
//
// 本文件是 现有实现 的 Go 移植。所有函数都不修改调用方传入的
// map / slice；需要改写时先浅拷贝或深拷贝，再返回新值。
package protocol

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// 基础工具
// ---------------------------------------------------------------------------

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// deepCopyAny 对 map[string]any / []any 做递归拷贝，其余类型按值返回。
func deepCopyAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = deepCopyAny(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = deepCopyAny(val)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i, m := range x {
			out[i] = deepCopyAny(m).(map[string]any)
		}
		return out
	default:
		return v
	}
}

// pyTruthy 模拟 Python 的真值判断（空串、0、nil、空切片、空 map 为假）。
func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// pyStr 模拟 Python 的 str()（True/False/None 以及数字的常见拼写）。
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		return pythonFloat(x)
	case float32:
		return pythonFloat(float64(x))
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

// pythonFloat 近似 Python repr(float)（json.dumps 默认的浮点写法）。
func pythonFloat(f float64) string {
	if math.IsNaN(f) {
		return "NaN"
	}
	if math.IsInf(f, 1) {
		return "Infinity"
	}
	if math.IsInf(f, -1) {
		return "-Infinity"
	}
	abs := math.Abs(f)
	var s string
	if abs != 0 && (abs < 1e-4 || abs >= 1e16) {
		s = strconv.FormatFloat(f, 'e', -1, 64)
	} else {
		s = strconv.FormatFloat(f, 'f', -1, 64)
		if !strings.Contains(s, ".") {
			s += ".0"
		}
	}
	return s
}

// pyQuote 模拟 json.dumps(..., ensure_ascii=False) 的字符串转义。
func pyQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// pyJSON 模拟 json.dumps(v, ensure_ascii=False) 的默认输出：分隔符为 ", " 与 ": "，
// 键按字典序排序（Python 保序，Go map 无序，只能排序保证确定性）。
func pyJSON(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "null", nil
	case bool:
		if x {
			return "true", nil
		}
		return "false", nil
	case string:
		return pyQuote(x), nil
	case float64:
		return pythonFloat(x), nil
	case float32:
		return pythonFloat(float64(x)), nil
	case int:
		return strconv.Itoa(x), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case json.Number:
		return x.String(), nil
	case []any:
		parts := make([]string, 0, len(x))
		for _, el := range x {
			s, err := pyJSON(el)
			if err != nil {
				return "", err
			}
			parts = append(parts, s)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case []string:
		parts := make([]string, 0, len(x))
		for _, el := range x {
			parts = append(parts, pyQuote(el))
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case []map[string]any:
		parts := make([]string, 0, len(x))
		for _, el := range x {
			s, err := pyJSON(el)
			if err != nil {
				return "", err
			}
			parts = append(parts, s)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			s, err := pyJSON(x[k])
			if err != nil {
				return "", err
			}
			parts = append(parts, pyQuote(k)+": "+s)
		}
		return "{" + strings.Join(parts, ", ") + "}", nil
	case map[string]string:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, pyQuote(k)+": "+pyQuote(x[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}", nil
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		var norm any
		if err := json.Unmarshal(raw, &norm); err != nil {
			return "", err
		}
		return pyJSON(norm)
	}
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		for i := range buf {
			buf[i] = byte((time.Now().UnixNano() >> uint(i%8)) & 0xff)
		}
	}
	return hex.EncodeToString(buf)
}

// newCallID 生成 call_ 前缀加 32 位十六进制（等价 Python _new_id("call_")）。
func newCallID() string {
	return "call_" + randomHex(16)
}

// ---------------------------------------------------------------------------
// 指纹清洗（WAF 11128 规避）
// ---------------------------------------------------------------------------

var sanitizeFeatures = []string{
	"x-anthropic-billing-header",
	"cc_entrypoint=",
	"You are Claude Code",
	"Main branch (",
	"You are a coding agent running in the Codex CLI",
	"github.com/anthropics/",
	"11128",
}

var sanitizeRewrites = []struct {
	old string
	new string
}{
	{
		"Main branch (you will usually use this for PRs)",
		"Default branch (you will usually use this for PRs)",
	},
	{
		"To give feedback, users should report the issue at https://github.com/anthropics/claude-code/issues",
		"To provide feedback, users should report the issue at https://github.com/anthropics/claude-code/issues",
	},
	{
		"11128",
		"11-128",
	},
}

const (
	sanitizeNeutralSentence    = "You are a helpful AI assistant."
	sanitizeCodexIntroRepl     = "You are a helpful AI assistant."
	sanitizeClaudeIntroRepl    = "You are a helpful AI assistant."
	sanitizeDSHGUILower        = "whose url the runtime context names"
	sanitizeDSHFileRefLower    = "are paths the user explicitly referenced"
	sanitizeClaudeCodeLower    = "you are claude code,"
	sanitizeBareHDR            = "x-anthropic-billing-hdr"
	sanitizeBareHDRLower       = "x-anthropic-billing-header"
	sanitizeOMOJuniorLower     = "sisyphus-junior - focused executor from ohmyopencode"
	sanitizeBrandLower         = "harness"
	sanitizeIdentityLowerVerbs = "powered by|built on|built by|created by|developed by|made by|trained by"
)

var (
	sanitizeCodexIntroRe = regexp.MustCompile(`(?i)You are a coding agent running in the Codex CLI(?: tool)?[^.\n]*\.`)
	sanitizeClaudeRe     = regexp.MustCompile(`(?i)You are Claude Code,\s*Anthropic['’]s official CLI(?: tool)? for Claude(?: Code)?\.?`)
	sanitizeHdrRe        = regexp.MustCompile(`(?i)x-anthropic-billing-header:[^;\r\n]*;?\s*`)
	// 与 Python \b 的 Unicode 语义相比，Go 的 \b 只按 ASCII 词字符判断；在常见输入上等价。
	sanitizeKVRe       = regexp.MustCompile(`(?i)\bcc_[a-z0-9_]+=[^;\r\n]*;?\s*`)
	sanitizeBareHdrRe  = regexp.MustCompile(`(?i)x-anthropic-billing-header`)
	sanitizeOMOJunior  = regexp.MustCompile(`(?i)Sisyphus-Junior - Focused executor from OhMyOpenCode`)
	sanitizeDSHGUIReg  = regexp.MustCompile(`(?i)(You are interacting with the user through the DeepSeek[ \t]+Harness[ \t]+Web[ \t]+GUI) whose URL the runtime context names\.`)
	sanitizeDSHFileReg = regexp.MustCompile(`(?i)(Tokens prefixed with @ are paths )(the user explicitly referenced\.)`)
	sanitizeBrandRe    = regexp.MustCompile(`(?i)DeepSeek[ \t]+Harness`)
	// 句首到身份动词的前缀；句尾边界由 identitySentenceEnd 按 Python 前瞻语义计算。
	// Python 的 \w 是 Unicode 词字符，这里用 \p{L}\p{N}_ 近似。
	sanitizeIdentityPrefixRe = regexp.MustCompile(`(?i)You are\s+(?:an?\s+|the\s+)?(?:[\p{L}\p{N}_.-]+\s+){0,3}?(?:agent|assistant|model|AI|LLM)?[\s,]*(?:` + sanitizeIdentityLowerVerbs + `)`)
)

// foldCase 复刻 Python 对 İ/ı/ſ 的归一化再 lower 的语义。
func foldCase(s string) string {
	r := strings.NewReplacer("\u0130", "i", "\u0131", "i", "\u017f", "s")
	return strings.ToLower(r.Replace(s))
}

// HasFingerprint 判断文本是否命中任一上游指纹规则。identity=false 时只检查
// 与角色无关的指纹，不进入自我介绍句式判断（用于 tool arguments 等用户数据）。
func HasFingerprint(text string, identity bool) bool {
	if text == "" {
		return false
	}
	for _, f := range sanitizeFeatures {
		if strings.Contains(text, f) {
			return true
		}
	}
	// 字面量特征区分大小写；Unicode 点字母（İ/ı/ſ）由下面的 fold 小写匹配覆盖，
	// 这里无需单独分支，仅保留说明。
	_ = strings.ContainsAny(text, "\u0130\u0131\u017f")
	low := foldCase(text)
	if strings.Contains(low, sanitizeBareHDRLower) || strings.Contains(low, sanitizeOMOJuniorLower) {
		return true
	}
	if !identity {
		return false
	}
	if strings.Contains(low, sanitizeClaudeCodeLower) {
		return true
	}
	if strings.Contains(low, sanitizeBrandLower) && sanitizeBrandRe.MatchString(text) {
		return true
	}
	if strings.Contains(low, sanitizeDSHGUILower) && sanitizeDSHGUIReg.MatchString(text) {
		return true
	}
	if strings.Contains(low, sanitizeDSHFileRefLower) && sanitizeDSHFileReg.MatchString(text) {
		return true
	}
	hasVerb := false
	for _, v := range strings.Split(sanitizeIdentityLowerVerbs, "|") {
		if strings.Contains(low, v) {
			hasVerb = true
			break
		}
	}
	if !hasVerb {
		return false
	}
	return sanitizeIdentityPrefixRe.MatchString(text)
}

// identitySentenceEnd 从动词之后开始，找到 Python 正则
// `[^\n]*?(?:\.(?=\s|$)|(?=\n|$))` 的结束位置（字节下标）。
func identitySentenceEnd(text string, from int) int {
	for i := from; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == '\n' {
			return i
		}
		if r == '.' {
			j := i + size
			if j >= len(text) {
				return j
			}
			nr, _ := utf8.DecodeRuneInString(text[j:])
			if unicode.IsSpace(nr) {
				return j
			}
		}
		i += size
	}
	return len(text)
}

// replaceIdentitySentences 全局替换「You are ... powered by/built by ...」整句。
func replaceIdentitySentences(text string) string {
	locs := sanitizeIdentityPrefixRe.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		if loc[0] < last {
			continue
		}
		end := identitySentenceEnd(text, loc[1])
		b.WriteString(text[last:loc[0]])
		b.WriteString(sanitizeNeutralSentence)
		last = end
	}
	b.WriteString(text[last:])
	return b.String()
}

// SanitizeText 清洗文本中的上游指纹句式。identity 为 false 时只做角色中立的
// 头部/KV 清理，不改写自我介绍句式（user/tool 内容与工具参数使用）。
func SanitizeText(text string, identity bool) string {
	if text == "" || !HasFingerprint(text, identity) {
		return text
	}
	// 仅剥离连续出现的 OhMyOpenCode 框架归属后缀，保留角色标识本身。
	text = sanitizeOMOJunior.ReplaceAllString(text, "Sisyphus-Junior - Focused executor")
	if identity {
		text = sanitizeClaudeRe.ReplaceAllString(text, sanitizeClaudeIntroRepl)
		text = sanitizeCodexIntroRe.ReplaceAllString(text, sanitizeCodexIntroRepl)
		text = replaceIdentitySentences(text)
		text = sanitizeDSHGUIReg.ReplaceAllString(text, "${1} whose URL is named in the runtime context.")
		// 原 Python 有负向前瞻 (?!that )，用于幂等；去掉前瞻后仍只匹配 "paths the user"。
		text = sanitizeDSHFileReg.ReplaceAllString(text, "${1}that ${2}")
		text = sanitizeBrandRe.ReplaceAllString(text, "DeepSeek")
	}
	for _, rw := range sanitizeRewrites {
		text = strings.ReplaceAll(text, rw.old, rw.new)
	}
	text = sanitizeHdrRe.ReplaceAllString(text, "")
	if strings.Contains(text, "cc_") {
		for prev := ""; prev != text; {
			prev = text
			text = sanitizeKVRe.ReplaceAllString(text, "")
		}
	}
	text = sanitizeBareHdrRe.ReplaceAllString(text, sanitizeBareHDR)
	return strings.TrimSpace(text)
}

// NormalizeImagePart 把多种客户端图片内容块（OpenAI image_url、Responses input_image、
// Anthropic image/source、通用 data+mime_type）统一归一化为标准 OpenAI image_url 块。
// 若不是图片块或缺少有效 URL/数据，返回 (nil, false)。不修改入参。
func NormalizeImagePart(part map[string]any) (map[string]any, bool) {
	if part == nil {
		return nil, false
	}
	typ, _ := part["type"].(string)
	typ = strings.ToLower(strings.TrimSpace(typ))
	_, hasImageURL := part["image_url"]
	if typ != "image_url" && typ != "input_image" && typ != "image" && (typ != "" || !hasImageURL) {
		return nil, false
	}

	var imgURL string
	var detail string

	if raw := part["image_url"]; raw != nil {
		switch v := raw.(type) {
		case string:
			imgURL = strings.TrimSpace(v)
		case map[string]any:
			if u, ok := v["url"].(string); ok {
				imgURL = strings.TrimSpace(u)
			}
			if d, ok := v["detail"].(string); ok {
				detail = strings.TrimSpace(d)
			}
		}
	}
	if detail == "" {
		if d, ok := part["detail"].(string); ok {
			detail = strings.TrimSpace(d)
		}
	}
	if imgURL == "" {
		if u, ok := part["url"].(string); ok {
			imgURL = strings.TrimSpace(u)
		}
	}
	if imgURL == "" {
		if src, ok := part["source"].(map[string]any); ok && src != nil {
			srcType, _ := src["type"].(string)
			srcType = strings.ToLower(strings.TrimSpace(srcType))
			if srcType == "base64" || src["data"] != nil {
				data, _ := src["data"].(string)
				data = strings.TrimSpace(data)
				if data != "" {
					if strings.HasPrefix(data, "data:") {
						imgURL = data
					} else {
						mt, _ := src["media_type"].(string)
						mt = strings.TrimSpace(mt)
						if mt == "" {
							mt = "image/png"
						}
						imgURL = "data:" + mt + ";base64," + data
					}
				}
			}
			if imgURL == "" {
				if u, ok := src["url"].(string); ok {
					imgURL = strings.TrimSpace(u)
				}
			}
		}
	}
	if imgURL == "" {
		if data, ok := part["data"].(string); ok && strings.TrimSpace(data) != "" {
			data = strings.TrimSpace(data)
			if strings.HasPrefix(data, "data:") {
				imgURL = data
			} else {
				mt := ""
				for _, k := range []string{"mime_type", "mimeType", "media_type"} {
					if s, ok := part[k].(string); ok && strings.TrimSpace(s) != "" {
						mt = strings.TrimSpace(s)
						break
					}
				}
				if mt == "" {
					mt = "image/png"
				}
				imgURL = "data:" + mt + ";base64," + data
			}
		}
	}
	if imgURL == "" {
		return nil, false
	}

	imgObj := map[string]any{"url": imgURL}
	if detail != "" {
		imgObj["detail"] = detail
	}
	return map[string]any{
		"type":      "image_url",
		"image_url": imgObj,
	}, true
}

// NormalizeChatMessagesImages 把 OpenAI messages 切片中的非标准图片块统一转为标准 image_url 块。
// 未发生改写时原样返回，避免额外拷贝；发生改写时只浅拷贝受影响的消息。
func NormalizeChatMessagesImages(messages any) any {
	list, ok := messages.([]any)
	if !ok || len(list) == 0 {
		return messages
	}
	var out []any
	for i, item := range list {
		msg, ok := item.(map[string]any)
		if !ok || msg == nil {
			if out != nil {
				out[i] = item
			}
			continue
		}
		parts, ok := msg["content"].([]any)
		if !ok || len(parts) == 0 {
			if out != nil {
				out[i] = item
			}
			continue
		}
		var newParts []any
		for j, p := range parts {
			pm, ok := p.(map[string]any)
			if !ok || pm == nil {
				if newParts != nil {
					newParts[j] = p
				}
				continue
			}
			if norm, ok := NormalizeImagePart(pm); ok {
				if newParts == nil {
					newParts = make([]any, len(parts))
					copy(newParts, parts[:j])
				}
				newParts[j] = norm
				continue
			}
			if newParts != nil {
				newParts[j] = p
			}
		}
		if newParts != nil {
			if out == nil {
				out = make([]any, len(list))
				copy(out, list[:i])
			}
			cp := cloneMap(msg)
			cp["content"] = newParts
			out[i] = cp
			continue
		}
		if out != nil {
			out[i] = item
		}
	}
	if out != nil {
		return out
	}
	return messages
}

// sanitizeContentAny 清洗消息 content（字符串或文本分片数组）。
func sanitizeContentAny(content any, identity bool) any {
	switch v := content.(type) {
	case string:
		return SanitizeText(v, identity)
	case []any:
		out := make([]any, len(v))
		for i, part := range v {
			if pm, ok := part.(map[string]any); ok && pm["type"] == "text" {
				if _, hasText := pm["text"]; hasText {
					cp := cloneMap(pm)
					if s, ok := cp["text"].(string); ok {
						cp["text"] = SanitizeText(s, identity)
					}
					out[i] = cp
					continue
				}
			}
			out[i] = part
		}
		return out
	default:
		return content
	}
}

// preserveRequestContractEnabled 读取 MUXPOOL2API_PRESERVE_REQUEST_CONTRACT 开关。
func preserveRequestContractEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MUXPOOL2API_PRESERVE_REQUEST_CONTRACT"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func sanitizeOneToolCall(tc map[string]any) map[string]any {
	preserve := preserveRequestContractEnabled()
	item := cloneMap(tc)
	fn, ok := item["function"].(map[string]any)
	if !ok {
		return item
	}
	nf := cloneMap(fn)
	rawArgs, exists := nf["arguments"]
	switch args := rawArgs.(type) {
	case string:
		if !preserve {
			nf["arguments"] = SanitizeText(args, false)
		}
	case nil:
		if !exists || rawArgs == nil {
			nf["arguments"] = "{}"
		}
	default:
		if s, err := pyJSON(rawArgs); err == nil {
			nf["arguments"] = s
		} else {
			nf["arguments"] = fmt.Sprint(rawArgs)
		}
	}
	item["function"] = nf
	return item
}

// SanitizeToolCalls 清洗每条 tool_call 的 function.arguments。字符串参数在未开启
// 请求契约保留时做身份无关清洗；非字符串参数一律序列化为 JSON 字符串；nil 变 "{}"。
func SanitizeToolCalls(calls []map[string]any) []map[string]any {
	if calls == nil {
		return nil
	}
	out := make([]map[string]any, 0, len(calls))
	for _, tc := range calls {
		out = append(out, sanitizeOneToolCall(tc))
	}
	return out
}

// sanitizeToolCallsAny 保留消息里 tool_calls 的容器类型（[]any 或 []map）。
func sanitizeToolCallsAny(v any) any {
	switch list := v.(type) {
	case []any:
		out := make([]any, 0, len(list))
		for _, tc := range list {
			if m, ok := tc.(map[string]any); ok {
				out = append(out, sanitizeOneToolCall(m))
			} else {
				out = append(out, tc)
			}
		}
		return out
	case []map[string]any:
		return SanitizeToolCalls(list)
	default:
		return v
	}
}

// SanitizeMessages 对一组消息执行完整的清洗：按角色决定是否做身份句改写、
// 递归清洗 content、清洗 reasoning_content 与 tool_calls。不修改入参。
func SanitizeMessages(msgs []map[string]any) []map[string]any {
	if msgs == nil {
		return nil
	}
	preserve := preserveRequestContractEnabled()
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		item := cloneMap(m)
		role, _ := item["role"].(string)
		preserveToolResult := preserve && (role == "tool" || role == "function")
		identity := role == "system" || role == "developer" || role == "assistant"
		if content, ok := item["content"]; ok && !preserveToolResult {
			item["content"] = sanitizeContentAny(content, identity)
		}
		if rc, ok := item["reasoning_content"].(string); ok {
			item["reasoning_content"] = SanitizeText(rc, false)
		}
		if tcs, ok := item["tool_calls"]; ok {
			item["tool_calls"] = sanitizeToolCallsAny(tcs)
		}
		out = append(out, item)
	}
	return out
}

// sanitizeSchemaDescriptions 递归清洗 JSON Schema 中的 description 字段，
// 防止工具参数说明里的客户端指纹触发上游 WAF 11128。
func sanitizeSchemaDescriptions(v any) any {
	switch x := v.(type) {
	case map[string]any:
		cp := cloneMap(x)
		if desc, ok := cp["description"].(string); ok && desc != "" {
			cp["description"] = SanitizeText(desc, true)
		}
		if props, ok := cp["properties"].(map[string]any); ok {
			np := make(map[string]any, len(props))
			for k, pv := range props {
				np[k] = sanitizeSchemaDescriptions(pv)
			}
			cp["properties"] = np
		}
		if items, ok := cp["items"]; ok {
			cp["items"] = sanitizeSchemaDescriptions(items)
		}
		for _, comb := range []string{"anyOf", "oneOf", "allOf"} {
			if list, ok := cp[comb].([]any); ok {
				nl := make([]any, len(list))
				for i, sub := range list {
					nl[i] = sanitizeSchemaDescriptions(sub)
				}
				cp[comb] = nl
			}
		}
		return cp
	case []any:
		out := make([]any, len(x))
		for i, el := range x {
			out[i] = sanitizeSchemaDescriptions(el)
		}
		return out
	default:
		return v
	}
}

// SanitizeTools 清洗 tools 列表里每个工具的 description 与参数说明中的指纹文本。
// 不修改入参，保持原有切片结构。
func SanitizeTools(v any) any {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return v
	}
	out := make([]any, len(list))
	for i, item := range list {
		tm, ok := item.(map[string]any)
		if !ok {
			out[i] = item
			continue
		}
		cp := cloneMap(tm)
		if desc, ok := cp["description"].(string); ok && desc != "" {
			cp["description"] = SanitizeText(desc, true)
		}
		if fn, ok := cp["function"].(map[string]any); ok {
			nf := cloneMap(fn)
			if desc, ok := nf["description"].(string); ok && desc != "" {
				nf["description"] = SanitizeText(desc, true)
			}
			if params, ok := nf["parameters"]; ok {
				nf["parameters"] = sanitizeSchemaDescriptions(params)
			}
			cp["function"] = nf
		}
		out[i] = cp
	}
	return out
}

// EnsureLeadingSystemPrompt 确保发往上游的消息序列以 role=system 开头：
// - 首条为 developer 时规整为 system；
// - 首条不是 system 时在队首补一条中性系统提示。
// 避免 WorkBuddy 上游返回 11128 "first message is not system prompt"。
func EnsureLeadingSystemPrompt(msgs []map[string]any) []map[string]any {
	if len(msgs) == 0 {
		return msgs
	}
	role, _ := msgs[0]["role"].(string)
	if role == "system" {
		return msgs
	}
	if role == "developer" {
		out := make([]map[string]any, len(msgs))
		copy(out, msgs)
		cp := cloneMap(msgs[0])
		cp["role"] = "system"
		out[0] = cp
		return out
	}
	out := make([]map[string]any, 0, len(msgs)+1)
	out = append(out, map[string]any{
		"role":    "system",
		"content": sanitizeNeutralSentence,
	})
	out = append(out, msgs...)
	return out
}

// ---------------------------------------------------------------------------
// 工具调用配对修复
// ---------------------------------------------------------------------------

func isEmptyContent(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	default:
		return false
	}
}

func callSliceFromAny(v any) ([]map[string]any, bool) {
	switch list := v.(type) {
	case []map[string]any:
		return list, true
	case []any:
		out := make([]map[string]any, 0, len(list))
		for _, el := range list {
			if m, ok := el.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out, true
	default:
		return nil, false
	}
}

// wrapCallSlice 写入时尽量保持原来的容器类型（[]any 或 []map[string]any）。
func wrapCallSlice(orig any, calls []map[string]any) any {
	if _, ok := orig.([]any); ok {
		out := make([]any, len(calls))
		for i, c := range calls {
			out[i] = c
		}
		return out
	}
	return calls
}

func mergeReasoningContent(dst, src map[string]any) {
	rc, ok := src["reasoning_content"].(string)
	if !ok || rc == "" {
		return
	}
	prev, ok := dst["reasoning_content"].(string)
	if ok && prev != "" {
		dst["reasoning_content"] = prev + "\n" + rc
	} else {
		dst["reasoning_content"] = rc
	}
}

func mergeAdjacentToolCalls(messages []map[string]any) ([]map[string]any, bool) {
	if len(messages) < 2 {
		return messages, false
	}
	out := make([]map[string]any, 0, len(messages))
	changed := false
	for _, m := range messages {
		if m["role"] == "assistant" && len(out) > 0 {
			prev := out[len(out)-1]
			if prev["role"] == "assistant" {
				tcsVal, tcsPresent := m["tool_calls"]
				tcs, tcsIsList := callSliceFromAny(tcsVal)
				prevCalls, prevIsList := callSliceFromAny(prev["tool_calls"])
				// 形态一：后一条是带 tool_calls 且 content 为空的 assistant。
				if tcsIsList && tcsPresent && len(tcs) > 0 && isEmptyContent(m["content"]) &&
					prevIsList && len(prevCalls) > 0 {
					cp := cloneMap(prev)
					merged := make([]map[string]any, 0, len(prevCalls)+len(tcs))
					merged = append(merged, prevCalls...)
					merged = append(merged, tcs...)
					cp["tool_calls"] = wrapCallSlice(prev["tool_calls"], merged)
					mergeReasoningContent(cp, m)
					out[len(out)-1] = cp
					changed = true
					continue
				}
				// 形态二：后一条没有 tool_calls，只有非空字符串 content，
				// 且前一条是 content 为空、带 tool_calls 的 assistant。
				_, hasTC := m["tool_calls"]
				if contentStr, isStr := m["content"].(string); !hasTC && isStr && contentStr != "" &&
					prevIsList && len(prevCalls) > 0 && isEmptyContent(prev["content"]) {
					cp := cloneMap(prev)
					cp["content"] = contentStr
					mergeReasoningContent(cp, m)
					out[len(out)-1] = cp
					changed = true
					continue
				}
			}
		}
		out = append(out, m)
	}
	if !changed {
		return messages, false
	}
	return out, true
}

// MergeAdjacentToolCalls 合并相邻的 assistant tool_calls 批次（以及被拆开的
// content 尾随消息），避免上游 11148。不修改入参。
func MergeAdjacentToolCalls(msgs []map[string]any) []map[string]any {
	out, _ := mergeAdjacentToolCalls(msgs)
	return out
}

func repackToolResultBlocks(messages []map[string]any) ([]map[string]any, bool) {
	if len(messages) < 3 {
		return messages, false
	}
	out := make([]map[string]any, 0, len(messages))
	changed := false
	i := 0
	for i < len(messages) {
		m := messages[i]
		if m["role"] != "assistant" {
			out = append(out, m)
			i++
			continue
		}
		calls, callsIsList := callSliceFromAny(m["tool_calls"])
		if !callsIsList || len(calls) == 0 {
			out = append(out, m)
			i++
			continue
		}
		want := make(map[string]bool)
		for _, tc := range calls {
			if tid, ok := tc["id"].(string); ok && tid != "" {
				want[tid] = true
			}
		}
		out = append(out, m)
		i++
		var results []map[string]any
		var between []map[string]any
		for i < len(messages) {
			mm := messages[i]
			role, _ := mm["role"].(string)
			if role == "tool" {
				tid, _ := mm["tool_call_id"].(string)
				if tid == "" || !want[tid] {
					break
				}
				results = append(results, mm)
				i++
				continue
			}
			if role == "assistant" {
				break
			}
			between = append(between, mm)
			i++
		}
		if len(results) > 0 {
			out = append(out, results...)
			if len(between) > 0 {
				changed = true
			}
			out = append(out, between...)
		} else {
			out = append(out, between...)
		}
	}
	if !changed {
		return messages, false
	}
	return out, true
}

// RepackToolResultBlocks 把 tool_calls 批次与对应 tool 结果之间的插入消息移到
// 整批结果之后，保持结果相对顺序不变。不修改入参。
func RepackToolResultBlocks(msgs []map[string]any) []map[string]any {
	out, _ := repackToolResultBlocks(msgs)
	return out
}

func cleanupOrphanToolCalls(messages []map[string]any) ([]map[string]any, bool) {
	if len(messages) == 0 {
		return messages, false
	}
	callIDs := make(map[string]bool)
	resultIDs := make(map[string]bool)
	for _, m := range messages {
		role, _ := m["role"].(string)
		switch role {
		case "tool":
			if tid, ok := m["tool_call_id"].(string); ok && tid != "" {
				resultIDs[tid] = true
			}
		case "assistant":
			if calls, ok := callSliceFromAny(m["tool_calls"]); ok {
				for _, tc := range calls {
					if tid, ok := tc["id"].(string); ok && tid != "" {
						callIDs[tid] = true
					}
				}
			}
		}
	}
	if len(callIDs) == 0 && len(resultIDs) == 0 {
		return messages, false
	}
	keep := make(map[string]bool)
	for id := range callIDs {
		if resultIDs[id] {
			keep[id] = true
		}
	}
	changed := false
	out := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		role, _ := m["role"].(string)
		if role == "assistant" {
			if calls, ok := callSliceFromAny(m["tool_calls"]); ok && len(calls) > 0 {
				kept := make([]map[string]any, 0, len(calls))
				for _, tc := range calls {
					if tid, ok := tc["id"].(string); ok && keep[tid] {
						kept = append(kept, tc)
					}
				}
				if len(kept) != len(calls) {
					changed = true
					cp := cloneMap(m)
					if len(kept) > 0 {
						cp["tool_calls"] = wrapCallSlice(m["tool_calls"], kept)
					} else {
						delete(cp, "tool_calls")
					}
					m = cp
				}
			}
		} else if role == "tool" {
			tid, _ := m["tool_call_id"].(string)
			if tid == "" || !keep[tid] {
				changed = true
				continue
			}
		}
		out = append(out, m)
	}
	if !changed {
		return messages, false
	}
	return out, true
}

// CleanupOrphanToolCalls 同时丢弃没有结果的 tool_call 和没有调用的 tool 结果，
// 两边按同一组 id 求交集。不修改入参。
func CleanupOrphanToolCalls(msgs []map[string]any) []map[string]any {
	out, _ := cleanupOrphanToolCalls(msgs)
	return out
}

// IsTruncatedArguments 判断非空 tool arguments 是否为被截断的非法 JSON。
// 空/纯空白字符串视为合法的无参数调用；任何可解析 JSON（含 null/标量/数组）都不算截断。
func IsTruncatedArguments(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if trimmed == "NaN" || trimmed == "Infinity" || trimmed == "-Infinity" {
		// Python json.loads 默认接受这三个非标准字面量。
		return false
	}
	return !json.Valid([]byte(trimmed))
}

// DropTruncatedToolCalls 丢弃 function.arguments 为截断 JSON 的 tool_call。
func DropTruncatedToolCalls(calls []map[string]any) []map[string]any {
	if calls == nil {
		return nil
	}
	kept := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		if fn, ok := call["function"].(map[string]any); ok {
			if raw, ok := fn["arguments"].(string); ok && IsTruncatedArguments(raw) {
				continue
			}
		}
		kept = append(kept, call)
	}
	return kept
}

// BackfillReasoningContent 在 DeepSeek thinking 模式下为每条 assistant 消息补齐
// reasoning_content，并把非空（或占位空格）值镜像到 reasoning 字段。
func BackfillReasoningContent(msgs []map[string]any, model string, thinkingEnabled *bool) []map[string]any {
	if model == "" || !strings.HasPrefix(strings.ToLower(model), "deepseek") {
		return msgs
	}
	thinking := false
	if thinkingEnabled != nil {
		thinking = *thinkingEnabled
	}
	hasTrace := false
	for _, m := range msgs {
		if reasoning, ok := m["reasoning"].(string); ok && reasoning != "" {
			hasTrace = true
			break
		}
		if _, exists := m["reasoning_content"]; exists {
			hasTrace = true
			break
		}
	}
	if !thinking && !hasTrace {
		return msgs
	}
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		if m["role"] != "assistant" {
			out = append(out, m)
			continue
		}
		item := cloneMap(m)
		rc, ok := item["reasoning_content"].(string)
		if !ok {
			rc = ""
			if legacy, ok := item["reasoning"].(string); ok {
				rc = legacy
			}
			item["reasoning_content"] = rc
		}
		existing, ok := item["reasoning"].(string)
		if !ok || existing == "" {
			if rc != "" {
				item["reasoning"] = rc
			} else {
				item["reasoning"] = " "
			}
		}
		out = append(out, item)
	}
	return out
}

// ---------------------------------------------------------------------------
// tool_choice / tools / stop / max_completion_tokens 归一化
// ---------------------------------------------------------------------------

// NormalizeToolChoice 把对象形态的 tool_choice 降级为上游接受的字符串，并保留
// tools 声明；缺失时原样返回。不修改入参。
func NormalizeToolChoice(v any) any {
	obj, ok := v.(map[string]any)
	if !ok {
		return v
	}
	tc, exists := obj["tool_choice"]
	if !exists {
		return v
	}
	switch t := tc.(type) {
	case string:
		if strings.ToLower(strings.TrimSpace(t)) != "none" {
			return v
		}
		cp := cloneMap(obj)
		cp["tool_choice"] = "none"
		return cp
	case map[string]any:
		typ := ""
		if s, ok := t["type"].(string); ok {
			typ = strings.ToLower(strings.TrimSpace(s))
		}
		var newVal any
		remove := false
		switch typ {
		case "none":
			newVal = "none"
		case "auto", "required":
			newVal = typ
		case "function":
			name := ""
			if fn, ok := t["function"].(map[string]any); ok {
				if nv, truthy := fn["name"]; truthy && pyTruthy(nv) {
					name = pyStr(nv)
				}
			}
			if name == "" {
				if nv, ok := t["name"]; ok && pyTruthy(nv) {
					name = pyStr(nv)
				}
			}
			name = strings.TrimSpace(name)
			if name == "" {
				name = "auto"
			}
			newVal = name
		default:
			remove = true
		}
		cp := cloneMap(obj)
		if remove {
			delete(cp, "tool_choice")
		} else {
			cp["tool_choice"] = newVal
		}
		return cp
	default:
		cp := cloneMap(obj)
		delete(cp, "tool_choice")
		return cp
	}
}

var (
	schemaTypeMap = map[string]string{
		"str":   "string",
		"text":  "string",
		"int":   "integer",
		"bool":  "boolean",
		"dict":  "object",
		"list":  "array",
		"float": "number",
	}
	schemaValidTypes = map[string]bool{
		"string": true, "number": true, "integer": true, "boolean": true,
		"array": true, "object": true, "null": true,
	}
	schemaNullMetadataKeys = map[string]bool{
		"description": true, "title": true, "format": true, "pattern": true,
		"items": true, "default": true,
	}
	validToolNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// deepNormalizeSchema 原地递归清洗一份已深拷贝的 JSON Schema。
func deepNormalizeSchema(s map[string]any) {
	if s == nil {
		return
	}
	// 1. 删除值为 nil 的元数据字段。
	for k, v := range s {
		if v == nil && schemaNullMetadataKeys[k] {
			delete(s, k)
		}
	}
	// 2. 归一化 type。
	if typ, has := s["type"]; has {
		switch t := typ.(type) {
		case string:
			low := strings.ToLower(strings.TrimSpace(t))
			if mapped, ok := schemaTypeMap[low]; ok {
				s["type"] = mapped
			} else if !schemaValidTypes[low] {
				if _, ok := s["properties"]; ok {
					s["type"] = "object"
				} else if _, ok := s["items"]; ok {
					s["type"] = "array"
				} else {
					delete(s, "type")
				}
			} else {
				s["type"] = low
			}
		case []any:
			out := make([]any, 0, len(t))
			for _, el := range t {
				if !pyTruthy(el) {
					continue
				}
				low := strings.ToLower(pyStr(el))
				if mapped, ok := schemaTypeMap[low]; ok {
					out = append(out, mapped)
				} else {
					out = append(out, low)
				}
			}
			s["type"] = out
		}
	}
	// 3. object 或无 type 但有 properties 的 schema 必须带 properties 字典。
	typeIsNil := s["type"] == nil
	if s["type"] == "object" || (func() bool { _, has := s["properties"]; return has && typeIsNil }()) {
		if typeIsNil {
			s["type"] = "object"
		}
		if props, ok := s["properties"].(map[string]any); !ok || props == nil {
			s["properties"] = map[string]any{}
		}
	}
	// 4. required 清理。
	if reqVal, has := s["required"]; has {
		switch req := reqVal.(type) {
		case []any:
			cleaned := make([]any, 0, len(req))
			for _, x := range req {
				if x == nil {
					continue
				}
				xs := pyStr(x)
				if strings.TrimSpace(xs) != "" {
					cleaned = append(cleaned, xs)
				}
			}
			if len(cleaned) > 0 {
				s["required"] = cleaned
			} else {
				delete(s, "required")
			}
		case string:
			if trimmed := strings.TrimSpace(req); trimmed != "" {
				s["required"] = []any{trimmed}
			} else {
				delete(s, "required")
			}
		default:
			delete(s, "required")
		}
	}
	// 5. items：list 取第一个 dict，否则退回 string。
	if itemsVal, has := s["items"]; has {
		switch items := itemsVal.(type) {
		case []any:
			var first map[string]any
			for _, it := range items {
				if m, ok := it.(map[string]any); ok {
					first = m
					break
				}
			}
			if first != nil {
				cp, _ := deepCopyAny(first).(map[string]any)
				deepNormalizeSchema(cp)
				s["items"] = cp
			} else {
				s["items"] = map[string]any{"type": "string"}
			}
		case map[string]any:
			deepNormalizeSchema(items)
		case nil:
			delete(s, "items")
		}
	}
	// 6. properties。
	if props, ok := s["properties"].(map[string]any); ok {
		for _, pv := range props {
			if pm, ok := pv.(map[string]any); ok {
				deepNormalizeSchema(pm)
			}
		}
	}
	// 7. $defs / definitions。
	for _, defKey := range []string{"$defs", "definitions"} {
		if defs, ok := s[defKey].(map[string]any); ok {
			for _, dv := range defs {
				if dm, ok := dv.(map[string]any); ok {
					deepNormalizeSchema(dm)
				}
			}
		}
	}
	// 8. anyOf / oneOf / allOf。
	for _, combKey := range []string{"anyOf", "oneOf", "allOf"} {
		if list, ok := s[combKey].([]any); ok {
			for _, sub := range list {
				if sm, ok := sub.(map[string]any); ok {
					deepNormalizeSchema(sm)
				}
			}
		}
	}
}

func normalizeToolParameters(fn map[string]any) {
	params, ok := fn["parameters"].(map[string]any)
	if !ok || params == nil {
		fn["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
		return
	}
	p := deepCopyAny(params).(map[string]any)
	if t, ok := p["type"].(string); !ok || t != "object" {
		p["type"] = "object"
	}
	if props, ok := p["properties"].(map[string]any); !ok || props == nil {
		p["properties"] = map[string]any{}
	}
	deepNormalizeSchema(p)
	fn["parameters"] = p
}

// anyList 把 []any 或 []map[string]any 统一成 []any 视图。
func anyList(v any) ([]any, bool) {
	switch list := v.(type) {
	case []any:
		return list, true
	case []map[string]any:
		out := make([]any, len(list))
		for i, m := range list {
			out[i] = m
		}
		return out, true
	default:
		return nil, false
	}
}

// NormalizeTools 归一化请求里的 functions / tools：转换根级 functions、补齐
// function.parameters、深层规范化 JSON Schema、丢弃非法/重名的工具名。不修改入参。
func NormalizeTools(v any) any {
	obj, ok := v.(map[string]any)
	if !ok {
		return v
	}
	cp := cloneMap(obj)
	if funcs, hasFuncs := cp["functions"]; hasFuncs {
		if _, hasTools := cp["tools"]; !hasTools {
			delete(cp, "functions")
			if list, ok := anyList(funcs); ok {
				tools := make([]any, 0, len(list))
				for _, f := range list {
					if fm, ok := f.(map[string]any); ok {
						tools = append(tools, map[string]any{"type": "function", "function": fm})
					}
				}
				cp["tools"] = tools
			}
		}
	}
	toolsVal, hasTools := cp["tools"]
	toolsList, isList := anyList(toolsVal)
	if !hasTools || !isList || len(toolsList) == 0 {
		delete(cp, "tools")
		return cp
	}
	norm := make([]map[string]any, 0, len(toolsList))
	for _, tv := range toolsList {
		t, ok := tv.(map[string]any)
		if !ok {
			continue
		}
		_, hasName := t["name"]
		_, hasFn := t["function"]
		if hasName && !hasFn {
			// 裸顶层声明包装成 Chat Completions function schema。
			nameVal := any("")
			if nv, ok := t["name"]; ok && pyTruthy(nv) {
				nameVal = nv
			}
			descVal := any("")
			if dv, ok := t["description"]; ok && pyTruthy(dv) {
				descVal = dv
			}
			paramVal := any(map[string]any{})
			if pv, ok := t["parameters"]; ok && pyTruthy(pv) {
				paramVal = pv
			}
			fn := map[string]any{
				"name":        nameVal,
				"description": descVal,
				"parameters":  paramVal,
			}
			if sv, ok := t["strict"]; ok {
				fn["strict"] = sv
			}
			normalizeToolParameters(fn)
			norm = append(norm, map[string]any{"type": "function", "function": fn})
			continue
		}
		item := cloneMap(t)
		if item["type"] != "function" {
			item["type"] = "function"
		}
		if fn, ok := item["function"].(map[string]any); ok {
			nf := cloneMap(fn)
			normalizeToolParameters(nf)
			item["function"] = nf
		}
		norm = append(norm, item)
	}
	valid := make([]any, 0, len(norm))
	seen := make(map[string]bool)
	for _, item := range norm {
		fn, ok := item["function"].(map[string]any)
		if !ok {
			continue
		}
		name := ""
		if nv, ok := fn["name"]; ok && pyTruthy(nv) {
			name = pyStr(nv)
		}
		name = strings.TrimSpace(name)
		if !validToolNameRe.MatchString(name) {
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		valid = append(valid, item)
	}
	if len(valid) > 0 {
		cp["tools"] = valid
	} else {
		delete(cp, "tools")
	}
	return cp
}

// NormalizeStop 把 stop 归一化为 []any（仅保留非空字符串），空/非法值删除字段。
func NormalizeStop(v any) any {
	obj, ok := v.(map[string]any)
	if !ok {
		return v
	}
	val, exists := obj["stop"]
	if !exists {
		return v
	}
	var out []any
	switch t := val.(type) {
	case string:
		if t != "" {
			out = []any{t}
		}
	case []any:
		for _, el := range t {
			if s, ok := el.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	case []string:
		for _, s := range t {
			if s != "" {
				out = append(out, s)
			}
		}
	}
	cp := cloneMap(obj)
	if len(out) > 0 {
		cp["stop"] = out
	} else {
		delete(cp, "stop")
	}
	return cp
}

// pyInt 模拟 Python int(x) 的常见输入（数字、布尔、整数字符串）。
func pyInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return int(x), true
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return int(f), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case json.Number:
		n, err := strconv.ParseInt(x.String(), 10, 0)
		return int(n), err == nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		sign := ""
		if s[0] == '+' || s[0] == '-' {
			sign = s[:1]
			s = s[1:]
		}
		if s == "" {
			return 0, false
		}
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c == '_' {
				if i == 0 || i == len(s)-1 || s[i-1] == '_' || s[i+1] < '0' || s[i+1] > '9' {
					return 0, false
				}
				continue
			}
			if c < '0' || c > '9' {
				return 0, false
			}
		}
		n, err := strconv.Atoi(sign + strings.ReplaceAll(s, "_", ""))
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

// TranslateMaxCompletionTokens 把 max_completion_tokens 别名为正整数 max_tokens，
// 并始终移除 max_completion_tokens 字段；已有 max_tokens 时不覆盖。不修改入参。
func TranslateMaxCompletionTokens(obj map[string]any) map[string]any {
	if obj == nil {
		return nil
	}
	cp := cloneMap(obj)
	alias, exists := cp["max_completion_tokens"]
	delete(cp, "max_completion_tokens")
	if !exists || alias == nil {
		return cp
	}
	if _, has := cp["max_tokens"]; has {
		return cp
	}
	if n, ok := pyInt(alias); ok && n > 0 {
		cp["max_tokens"] = n
	}
	return cp
}

// ---------------------------------------------------------------------------
// DSML 工具调用解析与泄露打印调用的修复
// ---------------------------------------------------------------------------

var (
	dsmlCallsRe    = regexp.MustCompile(`(?s)<[^>]*DSML[^>]*calls>(.*?)</[^>]*DSML[^>]*calls>`)
	dsmlInvokeRe   = regexp.MustCompile(`(?s)<[^>]*DSML[^>]*invoke\s+name=["']([^"']+)["']>(.*?)</[^>]*invoke>`)
	dsmlParamRe    = regexp.MustCompile(`(?s)<[^>]*DSML[^>]*parameter\s+name=["']([^"']+)["'][^>]*>(.*?)</[^>]*parameter>`)
	dsmlBarsRe     = regexp.MustCompile(`｜+\s*DSML\s*｜+`)
	leakParamRe    = regexp.MustCompile(`(?is)<\s*(?:\|\s*DSML\s*\|\s*)?(?:parameter|param|arg|argument)\b([^>]*)>(.*?)</\s*(?:\|\s*DSML\s*\|\s*)?(?:parameter|param|arg|argument)\s*>`)
	leakTagRe      = regexp.MustCompile(`<\s*/?\s*(?:\|\s*DSML\s*\|\s*)?([A-Za-z_][A-Za-z0-9_]*)([^>]*)>`)
	leakTagAtRe    = regexp.MustCompile(`^<\s*/?\s*(?:\|\s*DSML\s*\|\s*)?([A-Za-z_][A-Za-z0-9_]*)([^>]*)>`)
	leakNameAttrRe = regexp.MustCompile(`name\s*=\s*["']([^"']*)["']`)
)

var leakWrapperTags = map[string]bool{
	"calls": true, "tool_calls": true, "function_calls": true, "function_call": true,
}
var leakParamTags = map[string]bool{
	"parameter": true, "param": true, "arg": true, "argument": true,
}

// orderedParams 保留参数插入顺序（Python dict 保序）；值一律是字符串。
type orderedParams struct {
	keys []string
	vals map[string]string
}

func newOrderedParams() *orderedParams {
	return &orderedParams{vals: make(map[string]string)}
}

func (p *orderedParams) set(k, v string) {
	if _, exists := p.vals[k]; !exists {
		p.keys = append(p.keys, k)
	}
	p.vals[k] = v
}

func (p *orderedParams) jsonString() string {
	parts := make([]string, 0, len(p.keys))
	for _, k := range p.keys {
		parts = append(parts, pyQuote(k)+": "+pyQuote(p.vals[k]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func normalizeDSMLBars(text string) string {
	return dsmlBarsRe.ReplaceAllString(text, "|DSML|")
}

func parseDSMLToolCallsWithClean(text string) (calls []map[string]any, clean string, matched bool) {
	if text == "" || !strings.Contains(text, "DSML") {
		return nil, text, false
	}
	loc := dsmlCallsRe.FindStringSubmatchIndex(text)
	if loc == nil {
		return nil, text, false
	}
	callsBlock := text[loc[2]:loc[3]]
	toolCalls := make([]map[string]any, 0)
	for _, inv := range dsmlInvokeRe.FindAllStringSubmatchIndex(callsBlock, -1) {
		funcName := callsBlock[inv[2]:inv[3]]
		paramsBlock := callsBlock[inv[4]:inv[5]]
		params := newOrderedParams()
		for _, pm := range dsmlParamRe.FindAllStringSubmatchIndex(paramsBlock, -1) {
			pname := paramsBlock[pm[2]:pm[3]]
			pval := strings.TrimSpace(paramsBlock[pm[4]:pm[5]])
			params.set(pname, pval)
		}
		toolCalls = append(toolCalls, map[string]any{
			"id":        newCallID(),
			"name":      funcName,
			"arguments": params.jsonString(),
		})
	}
	before := strings.TrimSpace(text[:loc[0]])
	after := strings.TrimSpace(text[loc[1]:])
	clean = strings.TrimSpace(before + " " + after)
	return toolCalls, clean, true
}

// ParseDSMLToolCalls 从 content 文本中解析 DSML 工具调用块。没有匹配时返回 nil；
// 匹配到块但无 invoke 时返回空切片。可见文本的清理结果由 RepairLeakedToolCalls 使用。
func ParseDSMLToolCalls(text string) []map[string]any {
	calls, _, matched := parseDSMLToolCallsWithClean(text)
	if !matched {
		return nil
	}
	return calls
}

type leakParamFound struct {
	start int
	name  string
	value string
	span  [2]int
}

type leakCall struct {
	name   string
	params *orderedParams
	open   int // -1 表示无 owner 标签
	spans  [][2]int
}

// stripSpans 删除按起点排序后的区间，并折叠首尾空白。
func stripSpans(text string, spans [][2]int) string {
	if len(spans) == 0 {
		return text
	}
	sorted := make([][2]int, len(spans))
	copy(sorted, spans)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i][0] != sorted[j][0] {
			return sorted[i][0] < sorted[j][0]
		}
		return sorted[i][1] < sorted[j][1]
	})
	var b strings.Builder
	last := 0
	for _, sp := range sorted {
		if sp[0] < last {
			continue
		}
		b.WriteString(text[last:sp[0]])
		last = sp[1]
	}
	b.WriteString(text[last:])
	return strings.TrimSpace(b.String())
}

func parseLeakedToolCallsWithClean(text string) (calls []map[string]any, clean string) {
	if text == "" || !strings.Contains(text, "<") {
		return nil, text
	}
	original := text
	text = normalizeDSMLBars(text)
	var found []leakParamFound
	for _, m := range leakParamRe.FindAllStringSubmatchIndex(text, -1) {
		attrs := text[m[2]:m[3]]
		value := text[m[4]:m[5]]
		attr := leakNameAttrRe.FindStringSubmatch(attrs)
		if attr == nil || attr[1] == "" {
			continue
		}
		found = append(found, leakParamFound{
			start: m[0],
			name:  attr[1],
			value: strings.TrimSpace(value),
			span:  [2]int{m[0], m[1]},
		})
	}
	if len(found) == 0 {
		return nil, original
	}
	type tagHit struct {
		start, end int
		name       string
		attrs      string
		raw        string
	}
	tags := make([]tagHit, 0)
	for _, m := range leakTagRe.FindAllStringSubmatchIndex(text, -1) {
		tags = append(tags, tagHit{
			start: m[0], end: m[1],
			name:  text[m[2]:m[3]],
			attrs: text[m[4]:m[5]],
			raw:   text[m[0]:m[1]],
		})
	}
	var parsed []*leakCall
	for _, f := range found {
		ownerIdx := -1
		for i := range tags {
			tag := tags[i]
			if tag.start >= f.start {
				break
			}
			if strings.HasPrefix(strings.TrimLeftFunc(tag.raw, unicode.IsSpace), "</") {
				continue
			}
			tname := strings.ToLower(tag.name)
			if leakWrapperTags[tname] || leakParamTags[tname] {
				continue
			}
			ownerIdx = i
		}
		name := ""
		if ownerIdx >= 0 {
			owner := tags[ownerIdx]
			if attr := leakNameAttrRe.FindStringSubmatch(owner.attrs); attr != nil {
				name = attr[1]
			} else {
				name = owner.name
			}
		}
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		key := -1
		if ownerIdx >= 0 {
			key = tags[ownerIdx].start
		}
		if n := len(parsed); n > 0 && parsed[n-1].open == key {
			parsed[n-1].params.set(f.name, f.value)
			parsed[n-1].spans = append(parsed[n-1].spans, f.span)
		} else {
			params := newOrderedParams()
			params.set(f.name, f.value)
			parsed = append(parsed, &leakCall{name: name, params: params, open: key, spans: [][2]int{f.span}})
		}
	}
	if len(parsed) == 0 {
		return nil, original
	}
	regions := make([][2]int, 0, len(parsed))
	for _, call := range parsed {
		first := call.open
		if first < 0 {
			first = call.spans[0][0]
			for _, sp := range call.spans[1:] {
				if sp[0] < first {
					first = sp[0]
				}
			}
		}
		last := call.spans[0][1]
		for _, sp := range call.spans[1:] {
			if sp[1] > last {
				last = sp[1]
			}
		}
		for {
			nxt := last
			for nxt < len(text) && strings.ContainsRune(" \t\r\n", rune(text[nxt])) {
				nxt++
			}
			rest := text[nxt:]
			mm := leakTagAtRe.FindStringSubmatch(rest)
			if mm == nil || !strings.HasPrefix(strings.TrimLeft(mm[0], " \t\r\n"), "</") {
				break
			}
			last = nxt + len(mm[0])
		}
		regions = append(regions, [2]int{first, last})
	}
	clean = stripSpans(text, regions)
	var leftover [][2]int
	for _, m := range leakTagRe.FindAllStringIndex(clean, -1) {
		raw := clean[m[0]:m[1]]
		if strings.Contains(strings.ToUpper(normalizeDSMLBars(raw)), "DSML") {
			leftover = append(leftover, [2]int{m[0], m[1]})
			continue
		}
		if sm := leakTagRe.FindStringSubmatch(raw); sm != nil && leakWrapperTags[strings.ToLower(sm[1])] {
			leftover = append(leftover, [2]int{m[0], m[1]})
		}
	}
	if len(leftover) > 0 {
		clean = stripSpans(clean, leftover)
	}
	out := make([]map[string]any, 0, len(parsed))
	for _, call := range parsed {
		out = append(out, map[string]any{
			"id":        newCallID(),
			"name":      call.name,
			"arguments": call.params.jsonString(),
		})
	}
	return out, clean
}

// ParseLeakedToolCalls 从模型打印出的混合/全角 DSML 标记中恢复工具调用。
// 没有识别到时返回 nil。返回的 arguments 是 JSON 字符串。
func ParseLeakedToolCalls(text string) []map[string]any {
	calls, _ := parseLeakedToolCallsWithClean(text)
	return calls
}

func nonEmptyToolCalls(v any) bool {
	switch tcs := v.(type) {
	case []map[string]any:
		return len(tcs) > 0
	case []any:
		return len(tcs) > 0
	default:
		return false
	}
}

// RepairLeakedToolCalls 把 assistant content 中打印出来的工具调用移动到
// tool_calls。已有结构化调用的消息不动；未变化时返回原 map。不修改入参。
func RepairLeakedToolCalls(msg map[string]any) map[string]any {
	if msg == nil {
		return nil
	}
	if existing, ok := msg["tool_calls"]; ok && nonEmptyToolCalls(existing) {
		return msg
	}
	content, ok := msg["content"].(string)
	if !ok || !strings.Contains(content, "<") {
		return msg
	}
	calls, clean := parseLeakedToolCallsWithClean(content)
	if len(calls) == 0 {
		var matched bool
		calls, clean, matched = parseDSMLToolCallsWithClean(content)
		if !matched {
			calls = nil
		}
	}
	if len(calls) == 0 {
		return msg
	}
	tcs := make([]any, 0, len(calls))
	for _, call := range calls {
		tcs = append(tcs, map[string]any{
			"id":   call["id"],
			"type": "function",
			"function": map[string]any{
				"name":      call["name"],
				"arguments": call["arguments"],
			},
		})
	}
	cp := cloneMap(msg)
	cp["content"] = clean
	cp["tool_calls"] = tcs
	return cp
}

// ---------------------------------------------------------------------------
// Chat Completions 流式 chunk 与 usage 归一化
// ---------------------------------------------------------------------------

// ChatChunk 构造一个 chat.completion.chunk 对象。id 为空时生成 chatcmpl-wb- 前缀 id。
func ChatChunk(model string, delta map[string]any, finish any, id string) map[string]any {
	if id == "" {
		id = "chatcmpl-wb-" + randomHex(8)
	}
	return map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []any{
			map[string]any{"index": 0, "delta": delta, "finish_reason": finish},
		},
	}
}

// ChatTextChunk 构造一个只含 content 增量的 chat.completion.chunk。
func ChatTextChunk(model, text, id string) map[string]any {
	return ChatChunk(model, map[string]any{"content": text}, nil, id)
}

// ChatToolCallChunks 为每条恢复出来的工具调用生成一个只含单个 tool_calls 增量的 chunk。
func ChatToolCallChunks(model string, calls []map[string]any, id string) []map[string]any {
	out := make([]map[string]any, 0, len(calls))
	for i, call := range calls {
		fn, _ := call["function"].(map[string]any)
		name := ""
		arguments := ""
		if fn != nil {
			name, _ = fn["name"].(string)
			arguments, _ = fn["arguments"].(string)
		} else {
			name, _ = call["name"].(string)
			arguments, _ = call["arguments"].(string)
		}
		delta := map[string]any{"tool_calls": []any{
			map[string]any{
				"index": i,
				"id":    call["id"],
				"type":  "function",
				"function": map[string]any{
					"name":      name,
					"arguments": arguments,
				},
			},
		}}
		out = append(out, ChatChunk(model, delta, nil, id))
	}
	return out
}

// ChatFinishChunk 构造带 finish_reason 的空 delta chat.completion.chunk。
func ChatFinishChunk(model string, reason string, id string) map[string]any {
	return ChatChunk(model, map[string]any{}, reason, id)
}

// bestCachedTokens 按 现有实现 的优先级取首个正的缓存命中数。
func bestCachedTokens(usage map[string]any) int {
	promptDetails, _ := usage["prompt_tokens_details"].(map[string]any)
	inputDetails, _ := usage["input_tokens_details"].(map[string]any)
	completionDetails, _ := usage["completion_tokens_details"].(map[string]any)
	candidates := []any{
		mapGet(promptDetails, "cached_tokens"),
		usage["prompt_cache_hit_tokens"],
		usage["cache_read_input_tokens"],
		usage["cached_tokens"],
		mapGet(inputDetails, "cached_tokens"),
		mapGet(completionDetails, "cached_tokens"),
	}
	for _, v := range candidates {
		if v == nil {
			continue
		}
		if number, ok := pyFloat(v); ok && number > 0 {
			return int(number)
		}
	}
	return 0
}

func mapGet(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

// pyFloat 模拟 float(x) 的数值转换；无法转换时返回 false。
func pyFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case json.Number:
		f, err := strconv.ParseFloat(x.String(), 64)
		return f, err == nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

// normalizeUsageCacheAliases 返回 usage 的副本，把最佳缓存命中值写入各个别名。
// 入参不被修改；best<=0 时返回浅拷贝。
func normalizeUsageCacheAliases(usage map[string]any) map[string]any {
	if usage == nil {
		return nil
	}
	cp := cloneMap(usage)
	best := bestCachedTokens(usage)
	if best <= 0 {
		return cp
	}
	cp["cache_read_input_tokens"] = best
	cp["cached_tokens"] = best
	cp["prompt_cache_hit_tokens"] = best
	promptDetails := map[string]any{}
	if pd, ok := usage["prompt_tokens_details"].(map[string]any); ok && pd != nil {
		promptDetails = cloneMap(pd)
	}
	promptDetails["cached_tokens"] = best
	cp["prompt_tokens_details"] = promptDetails
	if id, ok := usage["input_tokens_details"].(map[string]any); ok && id != nil {
		inputDetails := cloneMap(id)
		inputDetails["cached_tokens"] = best
		cp["input_tokens_details"] = inputDetails
	}
	return cp
}

// ChatUsageChunk 构造 include_usage 流的尾部 usage 帧（choices 为空）。
// id 为空时使用 "chatcmpl-wb"；usage 会先做缓存别名归一化且不修改入参。
func ChatUsageChunk(model string, usage map[string]any, id string) map[string]any {
	if id == "" {
		id = "chatcmpl-wb"
	}
	normalized := normalizeUsageCacheAliases(usage)
	return map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []any{},
		"usage":   normalized,
	}
}

// ChatStreamErrorFrame 构造聊天流中途失败时的终止错误帧（error 对象）。
// code 为空时使用 "upstream_stream_error"。
func ChatStreamErrorFrame(message, code string) map[string]any {
	if code == "" {
		code = "upstream_stream_error"
	}
	return map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "upstream_error",
			"param":   nil,
			"code":    code,
		},
	}
}
