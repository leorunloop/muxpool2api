package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

const (
	sessionFingerprintUserMaxBytes = 512
	sessionFingerprintSysMaxBytes  = 256
	prefixFingerprintSysMaxBytes   = 1024
	prefixFingerprintToolsMaxBytes = 1024
)

// sessionKeyHeaders 按优先级列出客户端显式传递会话标识的请求头。
var sessionKeyHeaders = []string{
	"X-Conversation-ID",
	"Conversation-Id",
	"X-Session-ID",
	"Session-Id",
	"X-Prompt-Cache-Key",
	"Prompt-Cache-Key",
}

// extractSessionKeyFromHeaders 只检查 HTTP 请求头里的显式会话标识。
func extractSessionKeyFromHeaders(r *http.Request) string {
	if r == nil {
		return ""
	}
	for _, name := range sessionKeyHeaders {
		if v := strings.TrimSpace(r.Header.Get(name)); v != "" {
			return v
		}
	}
	return ""
}

// extractSessionKey 统一提取用于「账号会话亲和 + 上游 ConversationID 派生 + 自动池粘性」
// 的稳定会话键，覆盖 Chat Completions / Completions / Responses / Anthropic Messages。
//
// 优先级（刻意跳过每轮都会变化的 previous_response_id）：
//  1. 显式 HTTP 头（X-Conversation-ID / X-Session-ID / X-Prompt-Cache-Key 等）；
//  2. 显式载荷字段（prompt_cache_key / conversation_id / session_id /
//     metadata.{conversation_id,session_id,prompt_cache_key,user_id} / user）；
//  3. 会话前缀稳定指纹（"fp:<24-hex>"）：优先取首条 user 文本（多轮对话中
//     Turn 1..N 恒定不变，且不受动态 system 时间戳/git 状态影响，同时天然隔离
//     共享同一 system prompt 的并行会话），无 user 文本时退回 system/instructions。
func extractSessionKey(r *http.Request, payload map[string]any, apiKeyID string) string {
	if v := extractSessionKeyFromHeaders(r); v != "" {
		return v
	}
	if payload != nil {
		for _, key := range []string{"prompt_cache_key", "conversation_id", "session_id"} {
			if v := sessionScalarString(payload[key]); v != "" {
				return v
			}
		}
		if meta, ok := payload["metadata"].(map[string]any); ok {
			for _, key := range []string{"conversation_id", "session_id", "prompt_cache_key", "user_id"} {
				if v := sessionScalarString(meta[key]); v != "" {
					return v
				}
			}
		}
		if v := sessionScalarString(payload["user"]); v != "" {
			return v
		}
	}
	return buildConversationFingerprint(payload, strings.TrimSpace(apiKeyID))
}

// extractSessionKeyFromRaw 从原始 JSON 请求体与 HTTP 头提取统一会话键。
func extractSessionKeyFromRaw(r *http.Request, rawBody []byte, apiKeyID string) string {
	if v := extractSessionKeyFromHeaders(r); v != "" {
		return v
	}
	var payload map[string]any
	if len(rawBody) > 0 {
		_ = json.Unmarshal(rawBody, &payload)
	}
	return extractSessionKey(nil, payload, apiKeyID)
}

// extractPrefixKey 提取 L2 公共前缀指纹（"pfx:<24-hex>"）：基于稳定的
// system/instructions 文本与 tools 定义签名计算，用于让同一客户端开启的新会话
// 在首轮（Turn 1）直接路由到已预热相同 system+tools 前缀缓存的账号。
// 若请求既无 system/instructions 也无 tools，返回空串以避免空前缀误撞。
func extractPrefixKey(payload map[string]any, apiKeyID string) string {
	if payload == nil {
		return ""
	}
	_, firstSys := extractConversationPrefix(payload)
	toolsSig := extractToolsSignature(payload["tools"])
	if firstSys == "" && toolsSig == "" {
		return ""
	}
	h := sha256.New()
	h.Write([]byte("pfx"))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(apiKeyID)))
	h.Write([]byte{0})
	h.Write([]byte(truncateUTF8Bytes(firstSys, prefixFingerprintSysMaxBytes)))
	h.Write([]byte{0})
	h.Write([]byte(truncateUTF8Bytes(toolsSig, prefixFingerprintToolsMaxBytes)))
	return "pfx:" + hex.EncodeToString(h.Sum(nil))[:24]
}

// extractPrefixKeyFromRaw 从原始 JSON 请求体提取 L2 公共前缀指纹。
func extractPrefixKeyFromRaw(rawBody []byte, apiKeyID string) string {
	if len(rawBody) == 0 {
		return ""
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return ""
	}
	return extractPrefixKey(payload, apiKeyID)
}

// extractToolsSignature 提取 tools 列表的轻量稳定签名（保留原序，兼容 OpenAI /
// Anthropic / Responses 三种工具声明形态），避免全量序列化大 schema 带来开销。
func extractToolsSignature(raw any) string {
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return ""
	}
	var b strings.Builder
	for _, elem := range list {
		m, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		name := ""
		if fn, ok := m["function"].(map[string]any); ok {
			name = sessionScalarString(fn["name"])
		}
		if name == "" {
			name = sessionScalarString(m["name"])
		}
		if name == "" {
			name = sessionScalarString(m["type"])
		}
		if name == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(name)
		if b.Len() >= prefixFingerprintToolsMaxBytes {
			break
		}
	}
	return b.String()
}

// buildConversationFingerprint 为未携带显式会话 ID 的多轮对话构造稳定指纹。
func buildConversationFingerprint(payload map[string]any, apiKeyID string) string {
	firstUser, firstSys := extractConversationPrefix(payload)
	if firstUser != "" {
		return hashSessionFingerprint("u", apiKeyID, truncateUTF8Bytes(firstUser, sessionFingerprintUserMaxBytes))
	}
	if firstSys != "" {
		return hashSessionFingerprint("s", apiKeyID, truncateUTF8Bytes(firstSys, sessionFingerprintSysMaxBytes))
	}
	if apiKeyID != "" {
		return hashSessionFingerprint("k", apiKeyID, "")
	}
	return ""
}

func hashSessionFingerprint(kind, apiKeyID, text string) string {
	h := sha256.New()
	h.Write([]byte(kind))
	h.Write([]byte{0})
	h.Write([]byte(apiKeyID))
	h.Write([]byte{0})
	h.Write([]byte(text))
	return "fp:" + hex.EncodeToString(h.Sum(nil))[:24]
}

// extractConversationPrefix 从 Chat / Anthropic / Responses / Completions 载荷中
// 提取首条 user 文本与首条 system/instructions 文本。
func extractConversationPrefix(payload map[string]any) (firstUser, firstSys string) {
	if payload == nil {
		return "", ""
	}
	// Anthropic top-level system / OpenAI Responses top-level instructions
	if v, ok := payload["system"]; ok {
		firstSys = flattenSessionContent(v)
	}
	if firstSys == "" {
		if v, ok := payload["instructions"]; ok {
			firstSys = flattenSessionContent(v)
		}
	}

	// OpenAI Chat & Anthropic Messages: messages[]
	if msgs, ok := payload["messages"]; ok {
		u, s := scanMessageList(msgs)
		if firstUser == "" {
			firstUser = u
		}
		if firstSys == "" {
			firstSys = s
		}
	}

	// OpenAI Responses: input (string 或 items[])
	if firstUser == "" {
		if input, ok := payload["input"]; ok {
			u, s := scanResponsesInput(input)
			if firstUser == "" {
				firstUser = u
			}
			if firstSys == "" {
				firstSys = s
			}
		}
	}

	// Legacy /v1/completions: prompt
	if firstUser == "" {
		if prompt, ok := payload["prompt"]; ok {
			firstUser = flattenSessionContent(prompt)
		}
	}
	return firstUser, firstSys
}

func scanMessageList(raw any) (firstUser, firstSys string) {
	inspect := func(item map[string]any) bool {
		if item == nil {
			return false
		}
		role := strings.ToLower(strings.TrimSpace(sessionScalarString(item["role"])))
		switch role {
		case "user", "human":
			if firstUser == "" {
				firstUser = flattenSessionContent(item["content"])
			}
		case "system", "developer":
			if firstSys == "" {
				firstSys = flattenSessionContent(item["content"])
			}
		}
		return firstUser != "" && firstSys != ""
	}
	switch list := raw.(type) {
	case []any:
		for _, elem := range list {
			if m, ok := elem.(map[string]any); ok {
				if inspect(m) {
					break
				}
			}
		}
	case []map[string]any:
		for _, m := range list {
			if inspect(m) {
				break
			}
		}
	}
	return firstUser, firstSys
}

func scanResponsesInput(input any) (firstUser, firstSys string) {
	switch v := input.(type) {
	case string:
		return strings.TrimSpace(v), ""
	case []any:
		for _, elem := range v {
			switch item := elem.(type) {
			case string:
				if firstUser == "" {
					firstUser = strings.TrimSpace(item)
				}
			case map[string]any:
				role := strings.ToLower(strings.TrimSpace(sessionScalarString(item["role"])))
				text := flattenSessionContent(item["content"])
				if text == "" {
					text = flattenSessionContent(item["text"])
				}
				switch role {
				case "user", "human":
					if firstUser == "" {
						firstUser = text
					}
				case "system", "developer":
					if firstSys == "" {
						firstSys = text
					}
				case "":
					typ := strings.ToLower(strings.TrimSpace(sessionScalarString(item["type"])))
					if firstUser == "" && (typ == "input_text" || typ == "text") {
						firstUser = text
					}
				}
			}
			if firstUser != "" && firstSys != "" {
				break
			}
		}
	}
	return firstUser, firstSys
}

// flattenSessionContent 把 string 或 OpenAI/Anthropic/Responses 的 content 数组摊平成纯文本。
func flattenSessionContent(v any) string {
	switch c := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(c)
	case []any:
		var b strings.Builder
		for _, item := range c {
			switch part := item.(type) {
			case string:
				if t := strings.TrimSpace(part); t != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(t)
				}
			case map[string]any:
				typ := strings.ToLower(strings.TrimSpace(sessionScalarString(part["type"])))
				if typ != "" && typ != "text" && typ != "input_text" && typ != "output_text" {
					continue
				}
				if t := strings.TrimSpace(sessionScalarString(part["text"])); t != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(t)
				}
			}
			if b.Len() >= sessionFingerprintUserMaxBytes {
				break
			}
		}
		return strings.TrimSpace(b.String())
	case map[string]any:
		return strings.TrimSpace(sessionScalarString(c["text"]))
	}
	return ""
}

func sessionScalarString(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strings.TrimSpace(strconv.FormatFloat(t, 'f', -1, 64))
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case json.Number:
		return strings.TrimSpace(t.String())
	default:
		return ""
	}
}

// truncateUTF8Bytes 按字节上限截断，同时避免切碎 UTF-8 多字节字符。
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	// 回退到最近的合法 UTF-8 rune 起始字节（UTF-8 延续字节满足 (b & 0xC0) == 0x80）。
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}
