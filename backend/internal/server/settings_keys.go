package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"muxpool2api/backend/internal/core"
)

// deletedAPIKeyIDsField 是面板提交时用来声明「只删除这些 id」的字段。
// 它只作为一次请求的指令，绝不落盘。
const deletedAPIKeyIDsField = "deleted_api_key_ids" //nolint:gosec // G101: 这是请求字段名，不是凭据。

// apiKeyValidationError 表示提交的密钥列表不合法，应回 400 而不是 500。
type apiKeyValidationError struct{ msg string }

func (e *apiKeyValidationError) Error() string { return e.msg }

func invalidKeys(format string, args ...any) error {
	return &apiKeyValidationError{msg: fmt.Sprintf(format, args...)}
}

// applyAPIKeyPatch 在通用设置合并之前，把面板提交的 api_keys / deleted_api_key_ids
// 规整为完整的有效密钥列表：
//   - 提交里带 deleted_api_key_ids（数组）时是 upsert：直接移除点名的 id，
//     未提及的已存密钥原样保留；
//   - 不带该字段时是旧版的替换语义：提交列表里没有的已存密钥直接删除；
//   - 不再做归档软删除，同时清空历史上遗留的 deleted_api_keys。
func (g *Gateway) applyAPIKeyPatch(patch map[string]any) error {
	rawKeys, hasKeys := patch[core.KeyAPIKeys]
	rawDrop, hasDrop := patch[deletedAPIKeyIDsField]
	if !hasKeys && !hasDrop {
		return nil
	}

	items := []any{}
	if hasKeys {
		arr, ok := rawKeys.([]any)
		if !ok {
			return invalidKeys("api_keys must be an array")
		}
		items = arr
	}

	drop := map[string]bool{}
	upsert := hasDrop
	if hasDrop {
		arr, ok := rawDrop.([]any)
		if !ok {
			return invalidKeys("deleted_api_key_ids must be an array")
		}
		for _, value := range arr {
			if id, ok := value.(string); ok && strings.TrimSpace(id) != "" {
				drop[strings.TrimSpace(id)] = true
			}
		}
	}

	data, err := g.settings.Load()
	if err != nil {
		return fmt.Errorf("读取设置失败: %w", err)
	}

	previous := decodeKeyEntries(data, core.KeyAPIKeys)
	stored := map[string]map[string]any{}
	for _, entry := range previous {
		if id := entryID(entry); id != "" {
			stored[id] = entry
		}
	}

	used := map[string]bool{}
	submitted := make([]map[string]any, 0, len(items))
	submittedByID := map[string]map[string]any{}
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			return invalidKeys("each api key must be an object")
		}
		id := strings.TrimSpace(asString(obj["id"]))
		var old map[string]any
		if id != "" {
			old = stored[id]
		}
		// 删除列表里点名的 id 若同时出现在提交里，直接跳过，不要复活它。
		if id != "" && drop[id] {
			continue
		}

		key := strings.TrimSpace(asString(obj["key"]))
		if key == "" && old != nil {
			key = strings.TrimSpace(asString(old["key"]))
		}
		if key != "" && utf8.RuneCountInString(key) < 4 {
			return invalidKeys("api key must be at least 4 characters")
		}
		if key == "" {
			return invalidKeys("a key entry is empty - fill it in or remove the row")
		}

		realm := normalizeRealmAlias(storedString(obj, "realm", old))
		if _, ok := obj["realm"]; ok {
			realm = normalizeRealmAlias(asString(obj["realm"]))
		}
		if !validKeyRealm(realm) {
			return invalidKeys("realm must be intl, cn, codearts, quwork, doubaowork, trae, auto or empty")
		}

		name := strings.TrimSpace(asString(obj["name"]))
		if name == "" && old != nil {
			name = strings.TrimSpace(asString(old["name"]))
		}
		if name == "" {
			name = "未命名"
		}

		enabled := true
		if old != nil {
			enabled = asBool(old["enabled"], true)
		}
		if _, ok := obj["enabled"]; ok {
			enabled = asBool(obj["enabled"], true)
		}

		createdAt := ""
		if old != nil {
			createdAt = strings.TrimSpace(asString(old["created_at"]))
		}
		if createdAt == "" {
			createdAt = time.Now().Format("2006/01/02 15:04")
		}

		if id == "" {
			id = mintKeyID(used)
		}
		used[id] = true

		entry := map[string]any{
			"id":                id,
			"name":              name,
			"key":               key,
			"realm":             realm,
			"models":            pickList(obj, old, "models"),
			"accounts":          pickList(obj, old, "accounts"),
			"concurrency_limit": pickInt(obj, old, "concurrency_limit"),
			"enabled":           enabled,
			"created_at":        createdAt,
		}
		submitted = append(submitted, entry)
		submittedByID[id] = entry
	}

	live := make([]map[string]any, 0, len(previous)+len(submitted))
	emitted := map[string]bool{}
	// 先按已存顺序重放活动列表：被编辑的用新条目替换，点名删除的直接移除。
	for _, entry := range previous {
		id := entryID(entry)
		if id != "" && submittedByID[id] != nil {
			live = append(live, submittedByID[id])
			emitted[id] = true
			continue
		}
		if strings.TrimSpace(asString(entry["deleted_at"])) != "" {
			continue
		}
		if id != "" && drop[id] {
			continue
		}
		if upsert {
			live = append(live, entry)
			if id != "" {
				emitted[id] = true
			}
			continue
		}
		// 替换语义：提交列表没提到它，直接删除。
	}
	// 再追加真正的新建行（提交里带新 id、前面没出现过的）。
	for _, entry := range submitted {
		id := entryID(entry)
		if !emitted[id] {
			live = append(live, entry)
			emitted[id] = true
		}
	}

	patch[core.KeyAPIKeys] = toAnySlice(live)
	patch[core.KeyDeletedAPIKeys] = []any{}
	delete(patch, deletedAPIKeyIDsField)
	return nil
}

// decodeKeyEntries 把 settings.json 里的一个列表键解码为通用对象列表。
func decodeKeyEntries(data map[string]json.RawMessage, key string) []map[string]any {
	rawList := core.RawArray(data, key)
	out := make([]map[string]any, 0, len(rawList))
	for _, raw := range rawList {
		obj := map[string]any{}
		if err := json.Unmarshal(raw, &obj); err != nil {
			continue
		}
		out = append(out, obj)
	}
	return out
}

func entryID(entry map[string]any) string {
	return strings.TrimSpace(asString(entry["id"]))
}

func toAnySlice(entries []map[string]any) []any {
	out := make([]any, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry)
	}
	return out
}

func validKeyRealm(realm string) bool {
	if realm == "" {
		return true
	}
	return validRealm(realm)
}

// mintKeyID 生成 12 位十六进制 id，并避开 submitted/已存里已用过的值。
func mintKeyID(used map[string]bool) string {
	for {
		buf := make([]byte, 6)
		if _, err := rand.Read(buf); err != nil {
			return fmt.Sprintf("k%d", time.Now().UnixNano())
		}
		id := hex.EncodeToString(buf)
		if !used[id] {
			return id
		}
	}
}

func storedString(obj map[string]any, key string, old map[string]any) string {
	if _, ok := obj[key]; ok {
		return strings.TrimSpace(asString(obj[key]))
	}
	if old != nil {
		return strings.TrimSpace(asString(old[key]))
	}
	return ""
}

func pickList(obj, old map[string]any, key string) []any {
	if value, ok := obj[key]; ok {
		return asSlice(value)
	}
	if old != nil {
		return asSlice(old[key])
	}
	return []any{}
}

func pickInt(obj, old map[string]any, key string) int {
	if value, ok := obj[key]; ok {
		return asInt(value)
	}
	if old != nil {
		return asInt(old[key])
	}
	return 0
}

func asString(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func asBool(value any, fallback bool) bool {
	if flag, ok := value.(bool); ok {
		return flag
	}
	return fallback
}

func asSlice(value any) []any {
	if items, ok := value.([]any); ok {
		return items
	}
	return []any{}
}

func asInt(value any) int {
	switch number := value.(type) {
	case json.Number:
		if parsed, err := number.Int64(); err == nil && parsed > 0 {
			return int(parsed)
		}
		if parsed, err := number.Float64(); err == nil && parsed > 0 {
			return int(parsed)
		}
		return 0
	case float64:
		if number <= 0 {
			return 0
		}
		return int(number)
	case int:
		if number <= 0 {
			return 0
		}
		return number
	case int64:
		if number <= 0 {
			return 0
		}
		return int(number)
	default:
		return 0
	}
}
