package core

// One-click agent integration for local AI clients.
//
// This file is a Go port of 现有实现: it detects installed AI clients
// (Claude Code, Codex, OpenCode, DSH, Crush, ZCode), rewrites their config to
// point at this gateway, keeps byte-exact backups of every file it touches,
// and can restore the original state with one call.
//
// The YAML/TOML editing is a deliberately conservative text-level upserter:
// lines the integration does not own are preserved byte for byte, so
// hand-written comments and ordering survive.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Provider identity and limits, aligned with 现有实现
const (
	// AgentProviderID 是写进各客户端配置的 provider 键。
	AgentProviderID = "muxpool2api"
	// AgentProviderName 是 provider 的显示名。
	AgentProviderName = "WB Proxy"
	// AgentCredentialRef 是 DSH 凭据文件里的引用名。
	AgentCredentialRef = "MUXPOOL2API_PROXY_API_KEY" //nolint:gosec // G101: 这是 DSH 凭据文件里的变量名，不是凭据值
	// AgentMaxConfigBytes 是允许改写的配置文件大小上限。
	AgentMaxConfigBytes = 8 * 1024 * 1024
	// AgentBackupKeep 是每个文件名保留的最新备份数量。
	AgentBackupKeep = 10
	// AgentStateFile 是账号目录下的集成状态文件名。
	AgentStateFilename = "integration-state.json"
	// AgentBackupDirname 是账号目录下的备份目录名。
	AgentBackupDirname = "agent-backups"
	// AgentModelsKey 是 settings.json 里保存「网关模型清单」勾选结果的键。
	AgentModelsKey = "agent_models"
	// AgentMaxModels 是勾选清单清洗后的上限。
	AgentMaxModels = 200
	// AgentMaxApplyModels 是一次 apply 最多接受的模型条目数。
	AgentMaxApplyModels = 80

	agentWriteMode = 0o600
)

// AgentConfigError 是探测、生成配置、应用或还原时的可读失败。
type AgentConfigError struct {
	Message string
}

func (e *AgentConfigError) Error() string { return e.Message }

func agentErrf(format string, args ...any) error {
	return &AgentConfigError{Message: fmt.Sprintf(format, args...)}
}

// IsAgentConfigError 报告 err 是否是 AgentConfigError。
func IsAgentConfigError(err error) bool {
	var target *AgentConfigError
	return errors.As(err, &target)
}

// AgentModel 是一次写入的模型条目（JSON 形态，未知字段原样保留）。
type AgentModel map[string]any

// AgentApplied 是概览里「最近一次应用」的摘要。
type AgentApplied struct {
	At             any  `json:"at"`
	BaseURL        any  `json:"base_url"`
	Model          any  `json:"model"`
	Files          int  `json:"files"`
	ExternalChange bool `json:"external_change"`
}

// AgentOverviewEntry 是概览里的单个客户端条目。
type AgentOverviewEntry struct {
	ID          string        `json:"id"`
	Label       string        `json:"label"`
	Desc        string        `json:"desc"`
	Protocol    string        `json:"protocol"`
	Installed   bool          `json:"installed"`
	Configured  bool          `json:"configured"`
	ConfigPaths []string      `json:"config_paths"`
	Applied     *AgentApplied `json:"applied"`
}

// AgentPlannedFile 是 plan() 预览的一个目标文件。
type AgentPlannedFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Existed bool   `json:"existed"`
}

// AgentPlanResult 是 plan() 的结果：integrate() 将要写入的精确内容。
type AgentPlanResult struct {
	Client  string             `json:"client"`
	Label   string             `json:"label"`
	BaseURL string             `json:"base_url"`
	Model   *string            `json:"model"`
	Files   []AgentPlannedFile `json:"files"`
}

// AgentStateFile 是 integration-state.json 中记录的一个已写文件。
type AgentStateFile struct {
	Path    string  `json:"path"`
	Existed bool    `json:"existed"`
	Backup  *string `json:"backup"`
	SHA256  string  `json:"sha256"`
	Bytes   int     `json:"bytes"`
}

// AgentIntegrateResult 是 integrate() 的结果。
type AgentIntegrateResult struct {
	Client    string           `json:"client"`
	Label     string           `json:"label"`
	AppliedAt string           `json:"applied_at"`
	BaseURL   string           `json:"base_url"`
	Model     *string          `json:"model"`
	Files     []AgentStateFile `json:"files"`
}

// AgentRestoreAction 是 restore() 对单个文件执行的动作。
type AgentRestoreAction struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

// AgentRestoreResult 是 restore() 的结果。
type AgentRestoreResult struct {
	Client   string               `json:"client"`
	Label    string               `json:"label"`
	Restored []AgentRestoreAction `json:"restored"`
}

// ---------------------------------------------------------------------------
// Small file helpers
// ---------------------------------------------------------------------------

// resolveAgentHome 返回 home 的绝对路径；home 为空时使用当前用户的家目录。
func resolveAgentHome(home string) string {
	if home != "" {
		if abs, err := filepath.Abs(home); err == nil {
			return abs
		}
		return home
	}
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

func agentSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// readAgentBytes 读取文件；超过 8 MB 直接拒绝。
func readAgentBytes(path string) ([]byte, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: path 来自六客户端的固定配置白名单
	if err != nil {
		return nil, err
	}
	if len(data) > AgentMaxConfigBytes {
		return nil, agentErrf("refusing to edit %s: file is %d bytes (limit %d)",
			path, len(data), AgentMaxConfigBytes)
	}
	return data, nil
}

// readAgentText 读取 UTF-8 文本；文件不存在时返回空串。
func readAgentText(path string) (string, error) {
	data, err := readAgentBytes(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if !utf8.Valid(data) {
		return "", agentErrf("%s is not valid UTF-8", path)
	}
	return string(data), nil
}

// agentTargetMode 是下一次写 path 时要落到的权限位：新文件或过宽的文件
// 用 0600；用户手设的更严格权限（如 0400）保持不变。
func agentTargetMode(path string) os.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		return agentWriteMode
	}
	current := info.Mode().Perm()
	if current&0o077 != 0 || current&0o400 == 0 {
		return agentWriteMode
	}
	return current
}

// atomicWriteAgent 用 tmp + rename 原子替换；临时文件从创建起就是 0600。
func atomicWriteAgent(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: 按当前规范配置目录权限一致
			return err
		}
	}
	tmp := path + ".tmp"
	mode := agentTargetMode(path)
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, agentWriteMode) //nolint:gosec // G304: tmp 由已校验的配置路径派生，且 O_EXCL|0600
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	if cerr != nil {
		_ = os.Remove(tmp)
		return cerr
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func atomicWriteAgentText(path, text string) error {
	return atomicWriteAgent(path, []byte(text))
}

// pruneAgentEmptyParents 删除我们创建过的空父目录；到 home 为止，绝不越过。
func pruneAgentEmptyParents(path, home string) {
	if home == "" {
		home = resolveAgentHome("")
	}
	homeAbs, err := filepath.Abs(home)
	if err != nil {
		return
	}
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return
	}
	for {
		if dir == "" || dir == homeAbs {
			return
		}
		if !strings.HasPrefix(dir, homeAbs+string(filepath.Separator)) {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return
		}
		dir = parent
	}
}

// ---------------------------------------------------------------------------
// JSON helpers
// ---------------------------------------------------------------------------

// decodeAgentJSON 把 JSON 文本解码为对象；数字保留为 json.Number 以便原样
// 回写（不会把 300000 变成科学计数法或改写精度）。
func decodeAgentJSON(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var data any
	if err := dec.Decode(&data); err != nil {
		return nil, err
	}
	return data, nil
}

// loadAgentJSON 读取 JSON 配置文件；文件缺失或空白视为空对象。
func loadAgentJSON(path, what string) (map[string]any, error) {
	text, err := readAgentText(path)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(text) == "" {
		return map[string]any{}, nil
	}
	data, err := decodeAgentJSON(text)
	if err != nil {
		return nil, agentErrf("%s is not valid JSON (%s): %v", what, path, err)
	}
	obj, ok := data.(map[string]any)
	if !ok {
		return nil, agentErrf("%s must be a JSON object: %s", what, path)
	}
	return obj, nil
}

// encodeAgentJSON 为json.dumps(data, ensure_ascii=False, indent=2) + "\n"。
func encodeAgentJSON(data any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func dumpAgentJSON(data map[string]any) (string, error) {
	return encodeAgentJSON(data)
}

// jsonQuote 返回一个 JSON 字符串字面量（不转义 HTML 字符）。
func jsonQuote(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}

// deepMergeValue 递归合并 patch 到 base；patch 之外的键保留。
func deepMergeValue(base, patch any) any {
	bm, bok := base.(map[string]any)
	pm, pok := patch.(map[string]any)
	if !bok || !pok {
		return patch
	}
	out := make(map[string]any, len(bm)+len(pm))
	for k, v := range bm {
		out[k] = v
	}
	for k, v := range pm {
		if vmap, ok := v.(map[string]any); ok {
			if existing, ok2 := out[k].(map[string]any); ok2 {
				out[k] = deepMergeValue(existing, vmap)
				continue
			}
		}
		out[k] = v
	}
	return out
}

// ---------------------------------------------------------------------------
// Text-level YAML editor (subset; standard library only)
// ---------------------------------------------------------------------------

type orderedYAML struct {
	keys []string
	vals map[string]any
}

func newOrderedYAML() *orderedYAML {
	return &orderedYAML{vals: map[string]any{}}
}

func (o *orderedYAML) Set(key string, value any) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = value
}

func (o *orderedYAML) Get(key string) (any, bool) {
	v, ok := o.vals[key]
	return v, ok
}

func (o *orderedYAML) Len() int { return len(o.keys) }

var (
	yamlKeyRe    = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9_.-]*)\s*:(?:\s|$)`)
	yamlScalarRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_ ./:@+()\[\]{}<>~-]*$`)
)

func yamlIndent(line string) int {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n
}

func yamlKey(line string) (string, bool) {
	stripped := strings.TrimSpace(line)
	if stripped == "" || strings.HasPrefix(stripped, "#") || strings.HasPrefix(stripped, "-") {
		return "", false
	}
	m := yamlKeyRe.FindStringSubmatch(strings.TrimLeft(line, " "))
	if m == nil {
		return "", false
	}
	return m[1], true
}

func yamlBlockEnd(lines []string, start, indent int) int {
	idx := start + 1
	for idx < len(lines) {
		line := lines[idx]
		if strings.TrimSpace(line) != "" && yamlIndent(line) <= indent {
			break
		}
		idx++
	}
	return idx
}

func yamlInsertPoint(lines []string, start, end int) int {
	idx := end
	for idx > start && strings.TrimSpace(lines[idx-1]) == "" {
		idx--
	}
	if idx > start {
		return idx
	}
	return end
}

// yamlInlineToBlock 把 `key: <inline>` 展开为 `key:` 加一行子块。
func yamlInlineToBlock(lines []string, idx int, key, inlineValue string) ([]string, error) {
	indent := yamlIndent(lines[idx])
	value := strings.TrimSpace(inlineValue)
	if strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}") {
		inner := strings.TrimSpace(value[1 : len(value)-1])
		out := []string{strings.Repeat(" ", indent) + key + ":"}
		if inner != "" {
			for _, part := range strings.Split(inner, ",") {
				part = strings.TrimSpace(part)
				if part != "" {
					out = append(out, strings.Repeat(" ", indent+2)+part)
				}
			}
		}
		replaced := make([]string, 0, len(lines)-1+len(out))
		replaced = append(replaced, lines[:idx]...)
		replaced = append(replaced, out...)
		replaced = append(replaced, lines[idx+1:]...)
		return replaced, nil
	}
	if value == "" {
		return lines, nil
	}
	return nil, agentErrf("cannot nest keys under `%s: %s` - only an inline {..} mapping can be expanded",
		key, inlineValue)
}

func yamlScalar(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		if v {
			return "true"
		}
		return "false"
	case json.Number:
		return v.String()
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case string:
		if yamlScalarRe.MatchString(v) && !strings.HasSuffix(v, " ") &&
			!strings.Contains(v, ": ") && !strings.Contains(v, " #") {
			return v
		}
		return jsonQuote(v)
	default:
		text := fmt.Sprint(v)
		if yamlScalarRe.MatchString(text) && !strings.HasSuffix(text, " ") &&
			!strings.Contains(text, ": ") && !strings.Contains(text, " #") {
			return text
		}
		return jsonQuote(text)
	}
}

func isYAMLMap(v any) bool {
	switch v.(type) {
	case map[string]any, *orderedYAML:
		return true
	}
	return false
}

// yamlEmit 生成 block 风格的 YAML 行。
func yamlEmit(value any, indent int) ([]string, error) {
	pad := strings.Repeat(" ", indent)
	switch v := value.(type) {
	case *orderedYAML:
		out := make([]string, 0, len(v.keys))
		for _, key := range v.keys {
			lines, err := yamlEmitPair(pad, key, v.vals[key], indent, "")
			if err != nil {
				return nil, err
			}
			out = append(out, lines...)
		}
		return out, nil
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]string, 0, len(keys))
		for _, key := range keys {
			lines, err := yamlEmitPair(pad, key, v[key], indent, "")
			if err != nil {
				return nil, err
			}
			out = append(out, lines...)
		}
		return out, nil
	case []any:
		return yamlEmitList(v, indent)
	default:
		return []string{pad + yamlScalar(value)}, nil
	}
}

// yamlEmitPair 输出一个 mapping 键值对；prefix 为空时是普通块，否则是列表项
// 的 `- key: val` / `  key: val` 前缀。
func yamlEmitPair(pad, key string, value any, indent int, prefix string) ([]string, error) {
	if prefix == "" {
		prefix = pad
	}
	name := yamlScalar(key)
	if isYAMLMap(value) {
		out := []string{prefix + name + ":"}
		sub, err := yamlEmit(value, indent+2)
		if err != nil {
			return nil, err
		}
		return append(out, sub...), nil
	}
	if list, ok := value.([]any); ok {
		out := []string{prefix + name + ":"}
		sub, err := yamlEmitList(list, indent+2)
		if err != nil {
			return nil, err
		}
		return append(out, sub...), nil
	}
	return []string{prefix + name + ": " + yamlScalar(value)}, nil
}

func yamlEmitList(items []any, indent int) ([]string, error) {
	pad := strings.Repeat(" ", indent)
	out := []string{}
	for _, item := range items {
		switch v := item.(type) {
		case *orderedYAML:
			first := true
			for _, key := range v.keys {
				prefix := pad + "  "
				if first {
					prefix = pad + "- "
				}
				lines, err := yamlEmitListPair(pad, prefix, key, v.vals[key], indent)
				if err != nil {
					return nil, err
				}
				out = append(out, lines...)
				first = false
			}
		case map[string]any:
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			first := true
			for _, key := range keys {
				prefix := pad + "  "
				if first {
					prefix = pad + "- "
				}
				lines, err := yamlEmitListPair(pad, prefix, key, v[key], indent)
				if err != nil {
					return nil, err
				}
				out = append(out, lines...)
				first = false
			}
		case []any:
			return nil, agentErrf("nested lists are outside the supported subset")
		default:
			out = append(out, pad+"- "+yamlScalar(item))
		}
	}
	return out, nil
}

func yamlEmitListPair(pad, prefix, key string, value any, indent int) ([]string, error) {
	name := yamlScalar(key)
	if isYAMLMap(value) {
		out := []string{prefix + name + ":"}
		sub, err := yamlEmit(value, indent+4)
		if err != nil {
			return nil, err
		}
		return append(out, sub...), nil
	}
	if list, ok := value.([]any); ok {
		out := []string{prefix + name + ":"}
		sub, err := yamlEmitList(list, indent+4)
		if err != nil {
			return nil, err
		}
		return append(out, sub...), nil
	}
	return []string{prefix + name + ": " + yamlScalar(value)}, nil
}

// yamlUpsertInline 按 dotted path 覆盖写入一个 inline（JSON 兼容）值。
func yamlUpsertInline(text, keyPath string, value any) (string, error) {
	keys := splitYAMLKeys(keyPath)
	if len(keys) == 0 {
		return "", agentErrf("yaml_upsert_inline: empty key path")
	}
	raw, err := encodeAgentJSONInline(value)
	if err != nil {
		return "", err
	}
	lines := strings.Split(text, "\n")
	lines, err = yamlUpsertAt(lines, 0, len(lines), 0, keys, raw, nil)
	if err != nil {
		return "", err
	}
	return strings.Join(lines, "\n"), nil
}

// yamlUpsertBlock 按 dotted path 写入一个 block 风格的子树。
func yamlUpsertBlock(text, keyPath string, value any) (string, error) {
	keys := splitYAMLKeys(keyPath)
	if len(keys) == 0 {
		return "", agentErrf("yaml_upsert_block: empty key path")
	}
	lines := strings.Split(text, "\n")
	lines, err := yamlUpsertAt(lines, 0, len(lines), 0, keys, "", func(indent int) ([]string, error) {
		return yamlEmit(value, indent)
	})
	if err != nil {
		return "", err
	}
	return strings.Join(lines, "\n"), nil
}

func splitYAMLKeys(keyPath string) []string {
	out := []string{}
	for _, part := range strings.Split(keyPath, ".") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func encodeAgentJSONInline(value any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

type yamlValueLines func(indent int) ([]string, error)

func yamlUpsertAt(lines []string, start, end, indent int, keys []string,
	valueJSON string, valueLines yamlValueLines) ([]string, error) {
	if len(keys) == 0 {
		return nil, agentErrf("empty yaml key path")
	}
	key := keys[0] //nolint:gosec // G602: 上方已判空
	for idx := start; idx < end; idx++ {
		line := lines[idx]
		stripped := strings.TrimSpace(line)
		if stripped == "" || strings.HasPrefix(stripped, "#") || yamlIndent(line) != indent {
			continue
		}
		found, ok := yamlKey(line)
		if !ok || found != key {
			continue
		}
		after := ""
		if colon := strings.Index(line, ":"); colon >= 0 {
			after = strings.TrimSpace(line[colon+1:])
		}
		childEnd := yamlBlockEnd(lines, idx, indent)
		if len(keys) == 1 {
			if valueLines != nil {
				sub, err := valueLines(indent + 2)
				if err != nil {
					return nil, err
				}
				newLines := []string{strings.Repeat(" ", indent) + key + ":"}
				newLines = append(newLines, sub...)
				out := make([]string, 0, len(lines)-(childEnd-idx)+len(newLines))
				out = append(out, lines[:idx]...)
				out = append(out, newLines...)
				out = append(out, lines[childEnd:]...)
				return out, nil
			}
			lines[idx] = strings.Repeat(" ", indent) + key + ": " + valueJSON
			return lines, nil
		}
		if after != "" {
			var err error
			lines, err = yamlInlineToBlock(lines, idx, key, after)
			if err != nil {
				return nil, err
			}
			childEnd = yamlBlockEnd(lines, idx, indent)
			return yamlUpsertAt(lines, idx+1, childEnd, indent+2, keys[1:], valueJSON, valueLines) //nolint:gosec // G602: 上方已判空
		}
		return yamlUpsertAt(lines, idx+1, childEnd, indent+2, keys[1:], valueJSON, valueLines) //nolint:gosec // G602: 上方已判空
	}
	insert := yamlInsertPoint(lines, start, end)
	var newLines []string
	if len(keys) == 1 {
		if valueLines != nil {
			sub, err := valueLines(indent + 2)
			if err != nil {
				return nil, err
			}
			newLines = []string{strings.Repeat(" ", indent) + key + ":"}
			newLines = append(newLines, sub...)
		} else {
			newLines = []string{strings.Repeat(" ", indent) + key + ": " + valueJSON}
		}
	} else {
		newLines = []string{strings.Repeat(" ", indent) + keys[0] + ":"}               //nolint:gosec // G602: 上方已判空
		sub, err := yamlUpsertAt(nil, 0, 0, indent+2, keys[1:], valueJSON, valueLines) //nolint:gosec // G602: 上方已判空
		if err != nil {
			return nil, err
		}
		newLines = append(newLines, sub...)
	}
	out := make([]string, 0, len(lines)+len(newLines))
	out = append(out, lines[:insert]...)
	out = append(out, newLines...)
	out = append(out, lines[insert:]...)
	return out, nil
}

// yamlRefsUpsert 在顶层 `refs:` 块里写入 `key: value`。
func yamlRefsUpsert(text, key, value string) (string, error) {
	lines := strings.Split(text, "\n")
	idx := 0
	for idx < len(lines) {
		line := lines[idx]
		stripped := strings.TrimSpace(line)
		if stripped != "" && !strings.HasPrefix(stripped, "#") && yamlIndent(line) == 0 {
			if found, ok := yamlKey(line); ok && found == "refs" {
				after := ""
				if colon := strings.Index(line, ":"); colon >= 0 {
					after = strings.TrimSpace(line[colon+1:])
				}
				if after != "" {
					return "", agentErrf("cannot upsert into `refs: %s` - only a block-style refs: mapping is supported", after)
				}
				end := yamlBlockEnd(lines, idx, 0)
				for j := idx + 1; j < end; j++ {
					if strings.TrimSpace(lines[j]) != "" && yamlIndent(lines[j]) == 2 {
						if foundKey, ok := yamlKey(lines[j]); ok && foundKey == key {
							lines[j] = "  " + key + ": " + value
							return strings.Join(lines, "\n"), nil
						}
					}
				}
				insert := yamlInsertPoint(lines, idx+1, end)
				newLines := []string{"  " + key + ": " + value}
				out := make([]string, 0, len(lines)+1)
				out = append(out, lines[:insert]...)
				out = append(out, newLines...)
				out = append(out, lines[insert:]...)
				return strings.Join(out, "\n"), nil
			}
		}
		idx++
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	lines = append(lines, "refs:")
	lines = append(lines, "  "+key+": "+value)
	return strings.Join(lines, "\n") + "\n", nil
}

// ---------------------------------------------------------------------------
// Text-level TOML editor (subset; standard library only)
// ---------------------------------------------------------------------------

var (
	tomlTableRe = regexp.MustCompile(`^\s*\[([A-Za-z0-9_.-]+)\]\s*(?:#.*)?$`)
	tomlKeyRe   = regexp.MustCompile(`^\s*([A-Za-z0-9_-]+)\s*=`)
)

func tomlValue(value any) (string, error) {
	switch v := value.(type) {
	case string:
		return jsonQuote(v), nil
	case bool:
		if v {
			return "true", nil
		}
		return "false", nil
	case nil:
		return "", agentErrf("TOML has no null value")
	default:
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return "", err
		}
		return strings.TrimSuffix(buf.String(), "\n"), nil
	}
}

// agentKVPair 是有序的键值对，TOML 写入按此顺序落行。
type agentKVPair struct {
	Key   string
	Value any
}

func tomlUpsertTopKey(text, key string, value any) (string, error) {
	renderedValue, err := tomlValue(value)
	if err != nil {
		return "", err
	}
	rendered := key + " = " + renderedValue
	lines := strings.Split(text, "\n")
	lastTop := -1
	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		if tomlTableRe.MatchString(line) {
			break
		}
		if m := tomlKeyRe.FindStringSubmatch(line); m != nil {
			lastTop = idx
			if m[1] == key {
				lines[idx] = rendered
				return strings.Join(lines, "\n"), nil
			}
		}
	}
	insert := lastTop + 1
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:insert]...)
	out = append(out, rendered)
	out = append(out, lines[insert:]...)
	return strings.Join(out, "\n"), nil
}

func tomlUpsertTable(text, table string, mapping []agentKVPair) (string, error) {
	lines := strings.Split(text, "\n")
	for idx := 0; idx < len(lines); idx++ {
		m := tomlTableRe.FindStringSubmatch(lines[idx])
		if m != nil && m[1] == table {
			end := idx + 1
			for end < len(lines) && !tomlTableRe.MatchString(lines[end]) {
				end++
			}
			updated, err := tomlUpsertInRange(lines, idx+1, end, mapping)
			if err != nil {
				return "", err
			}
			return strings.Join(updated, "\n"), nil
		}
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > 0 {
		lines = append(lines, "")
	}
	lines = append(lines, "["+table+"]")
	for _, pair := range mapping {
		rendered, err := tomlValue(pair.Value)
		if err != nil {
			return "", err
		}
		lines = append(lines, pair.Key+" = "+rendered)
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func tomlDropTableKeys(text, table string, keys []string) string {
	wanted := make(map[string]bool, len(keys))
	for _, k := range keys {
		wanted[k] = true
	}
	lines := strings.Split(text, "\n")
	for idx := 0; idx < len(lines); idx++ {
		m := tomlTableRe.FindStringSubmatch(lines[idx])
		if m == nil || m[1] != table {
			continue
		}
		end := idx + 1
		for end < len(lines) && !tomlTableRe.MatchString(lines[end]) {
			end++
		}
		kept := []string{lines[idx]}
		for _, line := range lines[idx+1 : end] {
			if km := tomlKeyRe.FindStringSubmatch(line); km != nil && wanted[km[1]] {
				continue
			}
			kept = append(kept, line)
		}
		out := make([]string, 0, len(lines))
		out = append(out, lines[:idx]...)
		out = append(out, kept...)
		out = append(out, lines[end:]...)
		return strings.Join(out, "\n")
	}
	return text
}

func tomlUpsertInRange(lines []string, start, end int, mapping []agentKVPair) ([]string, error) {
	remaining := make([]agentKVPair, len(mapping))
	copy(remaining, mapping)
	lastContent := start
	for idx := start; idx < end; idx++ {
		stripped := strings.TrimSpace(lines[idx])
		if stripped != "" && !strings.HasPrefix(stripped, "#") {
			lastContent = idx + 1
			if m := tomlKeyRe.FindStringSubmatch(lines[idx]); m != nil {
				for i, pair := range remaining {
					if pair.Key != m[1] {
						continue
					}
					rendered, err := tomlValue(pair.Value)
					if err != nil {
						return nil, err
					}
					lines[idx] = m[1] + " = " + rendered
					remaining = append(remaining[:i], remaining[i+1:]...)
					break
				}
			}
		}
	}
	insert := lastContent
	for _, pair := range remaining {
		rendered, err := tomlValue(pair.Value)
		if err != nil {
			return nil, err
		}
		lines = append(lines, "")
		copy(lines[insert+1:], lines[insert:])
		lines[insert] = pair.Key + " = " + rendered
		insert++
	}
	return lines, nil
}

// ---------------------------------------------------------------------------
// Integration state, backups, and restore bookkeeping
// ---------------------------------------------------------------------------

func agentStatePath(accountsDir string) string {
	return filepath.Join(accountsDir, AgentStateFilename)
}

// loadAgentState 读取 integration-state.json；顶层是对象映射，其他键原样保留。
func loadAgentState(accountsDir string) map[string]json.RawMessage {
	state := map[string]json.RawMessage{}
	data, err := os.ReadFile(agentStatePath(accountsDir))
	if err != nil {
		return state
	}
	if err := json.Unmarshal(data, &state); err != nil || state == nil {
		return map[string]json.RawMessage{}
	}
	return state
}

func saveAgentState(accountsDir string, state map[string]json.RawMessage) error {
	if err := os.MkdirAll(accountsDir, 0o755); err != nil { //nolint:gosec // G301: 按当前规范配置目录权限一致
		return err
	}
	body, err := encodeAgentJSON(state)
	if err != nil {
		return err
	}
	return atomicWriteAgentText(agentStatePath(accountsDir), body)
}

// agentStateEntry 是 state record 的 files 数组里的一项。
type agentStateEntry struct {
	raw     map[string]json.RawMessage
	Path    string
	Existed bool
	Backup  *string
	SHA256  string
	Bytes   int
}

// parseAgentStateRecord 解析一个客户端的状态记录。第二个返回值是 nil 表示
// 记录不是对象（未配置）。
func parseAgentStateRecord(raw json.RawMessage) (map[string]json.RawMessage, []*agentStateEntry) {
	var rec map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &rec) != nil || rec == nil {
		return nil, nil
	}
	entries := []*agentStateEntry{}
	filesRaw, ok := rec["files"]
	if !ok {
		return rec, entries
	}
	var list []json.RawMessage
	if json.Unmarshal(filesRaw, &list) != nil {
		return rec, entries
	}
	for _, item := range list {
		var m map[string]json.RawMessage
		if json.Unmarshal(item, &m) != nil || m == nil {
			continue
		}
		e := &agentStateEntry{raw: m}
		if v, ok := m["path"]; ok {
			_ = json.Unmarshal(v, &e.Path)
		}
		if v, ok := m["existed"]; ok {
			_ = json.Unmarshal(v, &e.Existed)
		}
		if v, ok := m["backup"]; ok && string(bytes.TrimSpace(v)) != "null" {
			var s string
			if json.Unmarshal(v, &s) == nil {
				e.Backup = &s
			}
		}
		if v, ok := m["sha256"]; ok {
			_ = json.Unmarshal(v, &e.SHA256)
		}
		if v, ok := m["bytes"]; ok {
			_ = json.Unmarshal(v, &e.Bytes)
		}
		entries = append(entries, e)
	}
	return rec, entries
}

func rawJSON(v any) json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return json.RawMessage("null")
	}
	return json.RawMessage(bytes.TrimSpace(buf.Bytes()))
}

var agentBackupStampRe = regexp.MustCompile(`^\d{8}-\d{6}-`)

// agentBackupFile 把原始字节写入 <accounts>/agent-backups/<client>/ 并轮转。
func agentBackupFile(accountsDir, clientID, path string, original []byte) (string, error) {
	name := time.Now().Format("20060102-150405") + "-" + filepath.Base(path)
	directory := filepath.Join(accountsDir, AgentBackupDirname, clientID)
	if err := os.MkdirAll(directory, 0o755); err != nil { //nolint:gosec // G301: 按当前规范配置目录权限一致
		return "", err
	}
	target := filepath.Join(directory, name)
	// 同秒冲突时在「时间戳-原名」后追加 "-N"。用现有最大序号 +1，
	// 而不是第一个空位：轮转删掉序号 0 之后，新备份若重新用 0，
	// 下一轮按 (时间戳,序号) 排序时会被误当成最旧的一份删掉。
	maxSeq := -1
	if entries, readErr := os.ReadDir(directory); readErr == nil {
		for _, entry := range entries {
			if _, seq, candidateBase, ok := agentBackupName(entry.Name()); ok &&
				candidateBase == filepath.Base(path) && seq > maxSeq {
				maxSeq = seq
			}
		}
	}
	if maxSeq >= 0 {
		for seq := maxSeq + 1; ; seq++ {
			candidate := filepath.Join(directory, fmt.Sprintf("%s-%d", name, seq))
			if _, statErr := os.Stat(candidate); statErr != nil {
				target = candidate
				break
			}
		}
	}
	if err := atomicWriteAgent(target, original); err != nil {
		return "", err
	}
	pruneAgentBackups(directory, AgentBackupKeep)
	return target, nil
}

// agentBackupName 把备份文件名拆成时间戳、同秒序号与原文件名。同秒冲突时
// agentBackupFile 会在时间戳-原名之后追加 "-N"，这里要把它剥掉，否则同一秒
// 内的多次备份会被当成不同文件名，轮转永远清不掉。
func agentBackupName(name string) (stamp string, seq int, base string, ok bool) {
	prefix := agentBackupStampRe.FindString(name)
	if prefix == "" {
		return "", 0, "", false
	}
	stamp = strings.TrimSuffix(prefix, "-")
	base = name[len(prefix):]
	if i := strings.LastIndex(base, "-"); i > 0 {
		if n, err := strconv.Atoi(base[i+1:]); err == nil {
			seq = n
			base = base[:i]
		}
	}
	return stamp, seq, base, base != ""
}

// agentBackupRef 把绝对备份路径折算成账号目录内的相对引用，记账时不再写入
// 安装位置；旧记录里的绝对路径保持原样，仍按原路径读取。
func agentBackupRef(accountsDir, absPath string) string {
	rel, err := filepath.Rel(accountsDir, absPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return absPath
	}
	return filepath.ToSlash(rel)
}

// agentBackupCandidates 返回备份可能所在的路径：相对引用落在当前账号目录，
// 旧绝对路径先试原位置，再试当前账号目录下的同名文件（去掉时间戳前缀）。
func agentBackupCandidates(accountsDir, clientID, ref string) []string {
	if ref == "" {
		return nil
	}
	if !filepath.IsAbs(ref) {
		return []string{filepath.Join(accountsDir, filepath.FromSlash(ref))}
	}
	candidates := []string{ref}
	candidates = append(candidates, filepath.Join(accountsDir, AgentBackupDirname, clientID, filepath.Base(ref)))
	return candidates
}

// readAgentBackupRef 按候选顺序读取备份，兼容旧绝对路径。
func readAgentBackupRef(accountsDir, clientID, ref string) ([]byte, error) {
	var lastErr error
	for _, p := range agentBackupCandidates(accountsDir, clientID, ref) {
		data, err := readAgentBytes(p)
		if err == nil {
			return data, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// readAgentBackup 读取账本记录指向的备份，兼容旧绝对路径。
func readAgentBackup(accountsDir, clientID string, entry *agentStateEntry) ([]byte, error) {
	data, err := readAgentBackupRef(accountsDir, clientID, *entry.Backup)
	if err != nil {
		return nil, agentErrf("backup missing for %s: %s", entry.Path, *entry.Backup)
	}
	return data, nil
}

// agentBackupReadable 报告账本里的备份引用当前是否可读。
func agentBackupReadable(accountsDir, clientID, ref string) bool {
	_, err := readAgentBackupRef(accountsDir, clientID, ref)
	return err == nil
}

// pruneAgentBackups 对每个原始文件名只保留最新 keep 份备份。
func pruneAgentBackups(directory string, keep int) {
	type candidate struct {
		name  string
		stamp string
		seq   int
	}
	dirEntries, err := os.ReadDir(directory)
	if err != nil {
		return
	}
	groups := map[string][]candidate{}
	for _, entry := range dirEntries {
		stamp, seq, base, ok := agentBackupName(entry.Name())
		if !ok {
			continue
		}
		groups[base] = append(groups[base], candidate{name: entry.Name(), stamp: stamp, seq: seq})
	}
	for _, list := range groups {
		if len(list) <= keep {
			continue
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].stamp != list[j].stamp {
				return list[i].stamp < list[j].stamp
			}
			return list[i].seq < list[j].seq
		})
		for _, stale := range list[:len(list)-keep] {
			_ = os.Remove(filepath.Join(directory, stale.name))
		}
	}
}

// ---------------------------------------------------------------------------
// Client detection, paths, and apply functions
// ---------------------------------------------------------------------------

func agentFileExists(path string) bool {
	_, err := os.Stat(path) //nolint:gosec // G703: 只做存在性判断，path 来自固定的客户端配置表
	return err == nil
}

func agentDirExists(path string) bool {
	info, err := os.Stat(path) //nolint:gosec // G703: 同上
	return err == nil && info.IsDir()
}

func agentWhich(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func agentTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case json.Number:
		f, err := t.Float64()
		return err == nil && f != 0
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	default:
		return true
	}
}

// agentPositiveInt 模拟 Python 的 int(value or 0)，非法值返回 0。
func agentPositiveInt(v any) int {
	switch t := v.(type) {
	case nil:
		return 0
	case json.Number:
		if f, err := t.Float64(); err == nil {
			return int(f)
		}
	case float64:
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
			return n
		}
	}
	return 0
}

func agentStringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	if n, ok := v.(json.Number); ok {
		return n.String()
	}
	return fmt.Sprint(v)
}

func agentLookPathHome() string { return resolveAgentHome("") }

func claudeAgentSettingsPath(home string) string {
	if override := os.Getenv("CLAUDE_CONFIG_DIR"); override != "" {
		return filepath.Join(override, "settings.json")
	}
	return filepath.Join(home, ".claude", "settings.json")
}

func codexAgentHome(home string) string {
	if override := os.Getenv("CODEX_HOME"); override != "" {
		return override
	}
	return filepath.Join(home, ".codex")
}

// dshProfilePatches 返回 ~/.dsh/profiles/*/cordis.patch.yml 中存在的文件。
func dshProfilePatches(home string) []string {
	matches, _ := filepath.Glob(filepath.Join(home, ".dsh", "profiles", "*", "cordis.patch.yml"))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if info, err := os.Stat(m); err == nil && !info.IsDir() {
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}

// dshFiles 返回 dsh 的目标文件顺序（与 Python 一致）。
func dshFiles(home string) []agentPath {
	files := []agentPath{
		{Key: "credentials", Path: filepath.Join(home, ".dsh", ".credentials.yaml")},
	}
	patches := dshProfilePatches(home)
	if len(patches) > 0 {
		for i, p := range patches {
			files = append(files, agentPath{Key: fmt.Sprintf("patch-%d", i), Path: p})
		}
		settings := filepath.Join(home, ".dsh", "settings.yaml")
		if agentFileExists(settings) {
			files = append(files, agentPath{Key: "settings", Path: settings})
		}
	} else {
		files = append(files, agentPath{Key: "settings", Path: filepath.Join(home, ".dsh", "settings.yaml")})
	}
	return files
}

// dshReasoningLevels 把模型元数据的 reasoning_efforts 归一成 name → wire 名。
func dshReasoningLevels(raw any) any {
	type pair struct{ name, wire any }
	pairs := make([]pair, 0)
	switch r := raw.(type) {
	case map[string]any:
		keys := make([]string, 0, len(r))
		for k := range r {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			pairs = append(pairs, pair{k, r[k]})
		}
	case []any:
		for _, lvl := range r {
			pairs = append(pairs, pair{lvl, lvl})
		}
	default:
		return nil
	}
	levels := newOrderedYAML()
	for _, p := range pairs {
		name := strings.TrimSpace(agentStringValue(p.name))
		if name == "" {
			continue
		}
		wire := strings.TrimSpace(agentStringValue(p.wire))
		if wire == "" {
			wire = name
		}
		levels.Set(name, wire)
	}
	if levels.Len() == 0 {
		return nil
	}
	return levels
}

// dshDefaultModel 在已有 agent-default-model inline JSON 的基础上改 provider/model。
func dshDefaultModel(text, model string) map[string]any {
	out := map[string]any{"provider": AgentProviderID, "model": model}
	for _, line := range strings.Split(text, "\n") {
		stripped := strings.TrimSpace(line)
		if !strings.HasPrefix(stripped, "agent-default-model:") {
			continue
		}
		raw := strings.TrimSpace(stripped[len("agent-default-model:"):])
		if strings.HasPrefix(raw, "{") {
			if data, err := decodeAgentJSON(raw); err == nil {
				if m, ok := data.(map[string]any); ok {
					out = m
				}
			}
		}
		break
	}
	out["provider"] = AgentProviderID
	out["model"] = model
	return out
}

var (
	dshDashIDRe  = regexp.MustCompile(`^-\s+id:\s*(.+?)\s*$`)
	dshPlainIDRe = regexp.MustCompile(`^id:\s*(.+?)\s*$`)
)

type dshPatchItem struct {
	start, end, indent int
	id                 string
}

func dshPatchItems(lines []string) []dshPatchItem {
	out := []dshPatchItem{}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(line, "- ") && trimmed != "-" {
			continue
		}
		indent := yamlIndent(line)
		end := yamlBlockEnd(lines, i, indent)
		id := ""
		if m := dshDashIDRe.FindStringSubmatch(line); m != nil {
			id = unquoteYAML(strings.TrimSpace(m[1]))
		} else {
			for j := i + 1; j < end; j++ {
				sub := strings.TrimSpace(lines[j])
				if sub == "" {
					continue
				}
				if yamlIndent(lines[j]) <= indent {
					break
				}
				if m := dshPlainIDRe.FindStringSubmatch(sub); m != nil {
					id = unquoteYAML(strings.TrimSpace(m[1]))
					break
				}
			}
		}
		out = append(out, dshPatchItem{start: i, end: end, indent: indent, id: id})
	}
	return out
}

func unquoteYAML(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		if u, err := strconv.Unquote(value); err == nil {
			return u
		}
	}
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	}
	return value
}

// dshPatchUpsert 把 muxpool2api provider 与（可选）默认模型写进 profile patch。
func dshPatchUpsert(text string, provider *orderedYAML, model string) (string, error) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "[]" {
			lines = append(lines[:i], lines[i+1:]...)
			break
		}
	}
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}

	insertProvider := true
	for _, item := range dshPatchItems(lines) {
		if item.id != "llm-pi-ai" {
			continue
		}
		updated, err := yamlUpsertAt(lines, item.start+1, item.end, 2,
			[]string{"config", "providers", AgentProviderID}, "",
			func(indent int) ([]string, error) { return yamlEmit(provider, indent) })
		if err != nil {
			return "", err
		}
		lines = updated
		insertProvider = false
		break
	}
	if insertProvider {
		sub, err := yamlEmit(map[string]any{AgentProviderID: provider}, 6)
		if err != nil {
			return "", err
		}
		lines = append(lines,
			"- id: llm-pi-ai",
			"  name: @deepseek-ai/dsh-llm-pi-ai",
			"  config:",
			"    providers:")
		lines = append(lines, sub...)
	}

	if model != "" {
		hasDefault := false
		for _, item := range dshPatchItems(lines) {
			if item.id != "agent-default-model" {
				continue
			}
			hasDefault = true
			updated, err := yamlUpsertAt(lines, item.start+1, item.end, 2,
				[]string{"config", "provider"}, jsonQuote(AgentProviderID), nil)
			if err != nil {
				return "", err
			}
			lines = updated
			for _, refreshed := range dshPatchItems(lines) {
				if refreshed.id != "agent-default-model" {
					continue
				}
				updated, err = yamlUpsertAt(lines, refreshed.start+1, refreshed.end, 2,
					[]string{"config", "model"}, jsonQuote(model), nil)
				if err != nil {
					return "", err
				}
				lines = updated
				break
			}
			break
		}
		if !hasDefault {
			lines = append(lines,
				"- id: agent-default-model",
				"  config:",
				"    provider: "+yamlScalar(AgentProviderID),
				"    model: "+yamlScalar(model))
		}
	}
	return strings.Join(lines, "\n") + "\n", nil
}

// agentPlanContext carries everything the client apply functions need.
type agentPlanContext struct {
	BaseURL   string
	BaseURLV1 string
	APIKey    string
	Model     string
	Models    []AgentModel
	Home      string
}

type agentClientDef struct {
	ID       string
	Label    string
	Desc     string
	Protocol string
	Files    func(home string) []agentPath
	Probe    func(home string) bool
	Apply    func(paths map[string]string, ctx *agentPlanContext) (map[string]string, error)
}

// applyClaudeCode 把 Anthropic 环境变量写进 ~/.claude/settings.json 的 env。
func applyClaudeCode(paths map[string]string, ctx *agentPlanContext) (map[string]string, error) {
	path := paths["settings"]
	data, err := loadAgentJSON(path, "claude settings")
	if err != nil {
		return nil, err
	}
	env := map[string]any{}
	if raw, ok := data["env"]; ok && raw != nil {
		existing, ok := raw.(map[string]any)
		if !ok {
			return nil, agentErrf("claude settings env must be a JSON object: %s", path)
		}
		for k, v := range existing {
			env[k] = v
		}
	}
	env["ANTHROPIC_BASE_URL"] = strings.TrimRight(regexp.MustCompile(`/v1/?$`).ReplaceAllString(ctx.BaseURL, ""), "/")
	env["ANTHROPIC_AUTH_TOKEN"] = ctx.APIKey
	if ctx.Model != "" {
		env["ANTHROPIC_MODEL"] = ctx.Model
		env["ANTHROPIC_DEFAULT_SONNET_MODEL"] = ctx.Model
		env["ANTHROPIC_DEFAULT_OPUS_MODEL"] = ctx.Model
		env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = ctx.Model
	}
	data["env"] = env
	out, err := dumpAgentJSON(data)
	if err != nil {
		return nil, err
	}
	return map[string]string{path: out}, nil
}

// applyCodex 写 codex config.toml 的 model_provider 段与 auth.json。
func applyCodex(paths map[string]string, ctx *agentPlanContext) (map[string]string, error) {
	configPath := paths["config"]
	authPath := paths["auth"]
	text, err := readAgentText(configPath)
	if err != nil {
		return nil, err
	}
	text, err = tomlUpsertTopKey(text, "model_provider", AgentProviderID)
	if err != nil {
		return nil, err
	}
	if ctx.Model != "" {
		text, err = tomlUpsertTopKey(text, "model", ctx.Model)
		if err != nil {
			return nil, err
		}
	}
	text, err = tomlUpsertTable(text, "model_providers."+AgentProviderID, []agentKVPair{
		{Key: "name", Value: AgentProviderName},
		{Key: "base_url", Value: ctx.BaseURLV1},
		{Key: "wire_api", Value: "responses"},
		{Key: "experimental_bearer_token", Value: ctx.APIKey},
	})
	if err != nil {
		return nil, err
	}
	text = tomlDropTableKeys(text, "model_providers."+AgentProviderID, []string{"env_key", "env_key_instructions"})

	auth, err := loadAgentJSON(authPath, "codex auth")
	if err != nil {
		return nil, err
	}
	merged, ok := deepMergeValue(auth, map[string]any{"OPENAI_API_KEY": ctx.APIKey}).(map[string]any)
	if !ok {
		return nil, agentErrf("codex auth must be a JSON object: %s", authPath)
	}
	authText, err := dumpAgentJSON(merged)
	if err != nil {
		return nil, err
	}
	return map[string]string{configPath: text, authPath: authText}, nil
}

// agentCatalogModels 把模型元数据转成 opencode 的 models 映射。
func agentCatalogModels(models []AgentModel) map[string]any {
	out := map[string]any{}
	for _, entry := range models {
		id := strings.TrimSpace(agentStringValue(entry["id"]))
		if id == "" {
			continue
		}
		limits := map[string]any{}
		if ctxWindow := agentPositiveInt(entry["context_window"]); ctxWindow > 0 {
			limits["context"] = ctxWindow
		}
		if maxOutput := agentPositiveInt(entry["max_output"]); maxOutput > 0 {
			limits["output"] = maxOutput
		}
		item := map[string]any{}
		if len(limits) > 0 {
			item["limit"] = limits
		}
		out[id] = item
	}
	return out
}

func applyOpenCode(paths map[string]string, ctx *agentPlanContext) (map[string]string, error) {
	path := paths["config"]
	data, err := loadAgentJSON(path, "opencode config")
	if err != nil {
		return nil, err
	}
	if _, ok := data["$schema"]; !ok {
		data["$schema"] = "https://opencode.ai/config.json"
	}
	models := agentCatalogModels(ctx.Models)
	provider := map[string]any{
		"npm":  "@ai-sdk/openai-compatible",
		"name": AgentProviderName,
		"options": map[string]any{
			"baseURL": ctx.BaseURLV1,
			"apiKey":  ctx.APIKey,
		},
	}
	if len(models) > 0 {
		provider["models"] = models
	}
	merged, ok := deepMergeValue(data, map[string]any{
		"provider": map[string]any{AgentProviderID: provider},
	}).(map[string]any)
	if !ok {
		return nil, agentErrf("opencode config must be a JSON object: %s", path)
	}
	if providers, ok := merged["provider"].(map[string]any); ok {
		if entry, ok := providers[AgentProviderID].(map[string]any); ok {
			if len(models) > 0 {
				entry["models"] = models
			} else {
				delete(entry, "models")
			}
		}
	}
	if ctx.Model != "" {
		merged["model"] = AgentProviderID + "/" + ctx.Model
	}
	out, err := dumpAgentJSON(merged)
	if err != nil {
		return nil, err
	}
	return map[string]string{path: out}, nil
}

func applyDSH(paths map[string]string, ctx *agentPlanContext) (map[string]string, error) {
	provider := newOrderedYAML()
	provider.Set("displayName", AgentProviderName)
	provider.Set("apiKeyEnv", AgentCredentialRef)
	provider.Set("api", "openai-completions")
	provider.Set("baseURL", ctx.BaseURLV1)
	compat := newOrderedYAML()
	compat.Set("thinkingFormat", "openai")
	compat.Set("supportsReasoningEffort", true)
	provider.Set("compat", compat)
	retry := newOrderedYAML()
	retry.Set("mode", "normal")
	retry.Set("maxRetries", 8)
	backoff := newOrderedYAML()
	backoff.Set("initialDelayMs", 2000)
	backoff.Set("maxDelayMs", 30000)
	backoff.Set("jitterRatio", 0.1)
	retry.Set("backoff", backoff)
	provider.Set("retryPolicy", retry)

	if len(ctx.Models) > 0 {
		items := make([]any, 0, len(ctx.Models))
		for _, entry := range ctx.Models {
			id := strings.TrimSpace(agentStringValue(entry["id"]))
			if id == "" {
				continue
			}
			item := newOrderedYAML()
			item.Set("id", id)
			if agentTruthy(entry["context_window"]) {
				if n := agentPositiveInt(entry["context_window"]); n > 0 {
					item.Set("contextWindow", entry["context_window"])
				}
			}
			if agentTruthy(entry["max_output"]) {
				if n := agentPositiveInt(entry["max_output"]); n > 0 {
					item.Set("maxTokens", n)
				}
			}
			if levels := dshReasoningLevels(entry["reasoning_efforts"]); levels != nil {
				item.Set("reasoningEfforts", levels)
			}
			if agentTruthy(entry["supports_vision"]) || agentTruthy(entry["supportsVision"]) {
				item.Set("input", []any{"text", "image"})
			}
			items = append(items, item)
		}
		if len(items) > 0 {
			provider.Set("models", items)
		}
	}

	out := map[string]string{}
	patches := dshProfilePatches(ctx.Home)
	for i, patch := range patches {
		text, err := readAgentText(patch)
		if err != nil {
			return nil, err
		}
		updated, err := dshPatchUpsert(text, provider, ctx.Model)
		if err != nil {
			return nil, err
		}
		out[patch] = updated
		_ = i
	}
	settingsPath := paths["settings"]
	if settingsPath != "" && (len(patches) == 0 || agentFileExists(settingsPath)) {
		text, err := readAgentText(settingsPath)
		if err != nil {
			return nil, err
		}
		text, err = yamlUpsertInline(text, "llm-pi-ai.providers."+AgentProviderID, provider)
		if err != nil {
			return nil, err
		}
		if ctx.Model != "" {
			text, err = yamlUpsertInline(text, "agent-default-model", dshDefaultModel(text, ctx.Model))
			if err != nil {
				return nil, err
			}
		}
		out[settingsPath] = text
	}
	if credentialsPath := paths["credentials"]; credentialsPath != "" {
		text, err := readAgentText(credentialsPath)
		if err != nil {
			return nil, err
		}
		text, err = yamlRefsUpsert(text, AgentCredentialRef, ctx.APIKey)
		if err != nil {
			return nil, err
		}
		out[credentialsPath] = text
	}
	return out, nil
}

func applyCrush(paths map[string]string, ctx *agentPlanContext) (map[string]string, error) {
	path := paths["config"]
	data, err := loadAgentJSON(path, "crush config")
	if err != nil {
		return nil, err
	}
	items := make([]any, 0, len(ctx.Models))
	for _, entry := range ctx.Models {
		id := strings.TrimSpace(agentStringValue(entry["id"]))
		if id == "" {
			continue
		}
		item := map[string]any{"id": id, "name": id}
		if agentTruthy(entry["context_window"]) {
			if n := agentPositiveInt(entry["context_window"]); n > 0 {
				item["context_window"] = n
			}
		}
		if agentTruthy(entry["max_output"]) {
			if n := agentPositiveInt(entry["max_output"]); n > 0 {
				item["default_max_tokens"] = n
			}
		}
		items = append(items, item)
	}
	provider := map[string]any{
		"name":     AgentProviderName,
		"type":     "openai",
		"base_url": ctx.BaseURLV1,
		"api_key":  ctx.APIKey,
		"models":   items,
	}
	merged, ok := deepMergeValue(data, map[string]any{"providers": map[string]any{AgentProviderID: provider}}).(map[string]any)
	if !ok {
		return nil, agentErrf("crush config must be a JSON object: %s", path)
	}
	out, err := dumpAgentJSON(merged)
	if err != nil {
		return nil, err
	}
	return map[string]string{path: out}, nil
}

func applyZCode(paths map[string]string, ctx *agentPlanContext) (map[string]string, error) {
	path := paths["config"]
	data, err := loadAgentJSON(path, "zcode provider config")
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		data = map[string]any{
			"schemaVersion": 1,
			"config": map[string]any{
				"providerOrder":       []any{},
				"providerConfigRules": map[string]any{"providerRules": []any{}},
			},
		}
	}
	cfg, ok := data["config"].(map[string]any)
	if !ok {
		return nil, agentErrf("zcode provider config has no config object: %s", path)
	}
	rulesHolder, ok := cfg["providerConfigRules"].(map[string]any)
	if !ok {
		return nil, agentErrf("zcode provider config has no providerConfigRules: %s", path)
	}
	rulesRaw, ok := rulesHolder["providerRules"].([]any)
	if !ok {
		return nil, agentErrf("zcode providerConfigRules has no providerRules list: %s", path)
	}
	modelIDs := []any{}
	seen := map[string]bool{}
	for _, entry := range ctx.Models {
		id := strings.TrimSpace(agentStringValue(entry["id"]))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		modelIDs = append(modelIDs, id)
	}
	ruleConfig := map[string]any{
		"group": "standard-personal",
		"access": map[string]any{
			"type":   "api-key",
			"apiKey": ctx.APIKey,
		},
		"api": map[string]any{
			"type":    "openai-chat-completions",
			"baseUrl": ctx.BaseURLV1,
		},
	}
	if len(modelIDs) > 0 {
		ruleConfig["personalModelIds"] = modelIDs
		ruleConfig["modelOrder"] = append([]any{}, modelIDs...)
	}
	rule := map[string]any{
		"providerId":   AgentProviderID,
		"providerName": AgentProviderName,
		"config":       ruleConfig,
	}
	found := false
	for i, raw := range rulesRaw {
		ruleEntry, ok := raw.(map[string]any)
		if !ok || ruleEntry["providerId"] != AgentProviderID {
			continue
		}
		merged, ok := deepMergeValue(ruleEntry, rule).(map[string]any)
		if !ok {
			return nil, agentErrf("zcode provider rule must be an object: %s", path)
		}
		rulesRaw[i] = merged
		found = true
		break
	}
	if !found {
		rulesRaw = append(rulesRaw, rule)
	}
	rulesHolder["providerRules"] = rulesRaw

	order, ok := cfg["providerOrder"].([]any)
	if !ok {
		order = []any{}
	}
	present := false
	for _, v := range order {
		if s, ok := v.(string); ok && s == AgentProviderID {
			present = true
			break
		}
	}
	if !present {
		order = append(order, AgentProviderID)
	}
	cfg["providerOrder"] = order
	data["config"] = cfg

	out, err := dumpAgentJSON(data)
	if err != nil {
		return nil, err
	}
	return map[string]string{path: out}, nil
}

type agentPath struct {
	Key  string
	Path string
}

var agentClientRegistry = map[string]*agentClientDef{
	"claude-code": {
		ID:       "claude-code",
		Label:    "Claude Code",
		Desc:     "Anthropic CLI; points ANTHROPIC_BASE_URL at this gateway.",
		Protocol: "anthropic",
		Files: func(home string) []agentPath {
			return []agentPath{{Key: "settings", Path: claudeAgentSettingsPath(home)}}
		},
		Probe: func(home string) bool {
			dir := filepath.Join(home, ".claude")
			if override := os.Getenv("CLAUDE_CONFIG_DIR"); override != "" {
				dir = override
			}
			return agentDirExists(dir) || agentFileExists(claudeAgentSettingsPath(home)) || agentWhich("claude")
		},
		Apply: applyClaudeCode,
	},
	"codex": {
		ID:       "codex",
		Label:    "Codex CLI",
		Desc:     "OpenAI Codex CLI; adds a muxpool2api model provider.",
		Protocol: "openai",
		Files: func(home string) []agentPath {
			base := codexAgentHome(home)
			return []agentPath{
				{Key: "config", Path: filepath.Join(base, "config.toml")},
				{Key: "auth", Path: filepath.Join(base, "auth.json")},
			}
		},
		Probe: func(home string) bool {
			base := codexAgentHome(home)
			return agentDirExists(base) || agentFileExists(filepath.Join(base, "config.toml")) || agentWhich("codex")
		},
		Apply: applyCodex,
	},
	"opencode": {
		ID:       "opencode",
		Label:    "OpenCode",
		Desc:     "OpenCode; registers an openai-compatible provider.",
		Protocol: "openai",
		Files: func(home string) []agentPath {
			return []agentPath{{Key: "config", Path: filepath.Join(home, ".config", "opencode", "opencode.json")}}
		},
		Probe: func(home string) bool {
			base := filepath.Join(home, ".config", "opencode")
			return agentDirExists(base) || agentFileExists(filepath.Join(base, "opencode.json")) || agentWhich("opencode")
		},
		Apply: applyOpenCode,
	},
	"dsh": {
		ID:       "dsh",
		Label:    "DeepSeek Harness",
		Desc:     "DSH; adds a muxpool2api provider to the profile patch layer (legacy settings.yaml kept).",
		Protocol: "openai",
		Files:    dshFiles,
		Probe: func(home string) bool {
			base := filepath.Join(home, ".dsh")
			return agentDirExists(base) || agentFileExists(filepath.Join(base, "settings.yaml")) || agentWhich("dsh")
		},
		Apply: applyDSH,
	},
	"crush": {
		ID:       "crush",
		Label:    "Crush",
		Desc:     "Charm Crush; adds a muxpool2api provider entry.",
		Protocol: "openai",
		Files: func(home string) []agentPath {
			return []agentPath{{Key: "config", Path: filepath.Join(home, ".config", "crush", "crush.json")}}
		},
		Probe: func(home string) bool {
			base := filepath.Join(home, ".config", "crush")
			return agentDirExists(base) || agentFileExists(filepath.Join(base, "crush.json")) || agentWhich("crush")
		},
		Apply: applyCrush,
	},
	"zcode": {
		ID:       "zcode",
		Label:    "ZCode",
		Desc:     "ZCode; adds a muxpool2api provider to its provider config. Quit ZCode first - it rewrites that file while running.",
		Protocol: "openai",
		Files: func(home string) []agentPath {
			return []agentPath{{Key: "config", Path: filepath.Join(home, ".zcode", "v2", "provider_config.json")}}
		},
		Probe: func(home string) bool {
			return agentDirExists(filepath.Join(home, ".zcode")) ||
				agentFileExists(filepath.Join(home, ".zcode", "v2", "provider_config.json"))
		},
		Apply: applyZCode,
	},
}

// AgentClientIDs 返回全部受支持的客户端 id（排好序）。
func AgentClientIDs() []string {
	ids := make([]string, 0, len(agentClientRegistry))
	for id := range agentClientRegistry {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func lookupAgentClient(clientID string) (*agentClientDef, error) {
	client, ok := agentClientRegistry[clientID]
	if !ok {
		return nil, agentErrf("unknown client %q (known: %s)", clientID, strings.Join(AgentClientIDs(), ", "))
	}
	return client, nil
}

// AgentOverview 返回 /agents 需要的全部客户端状态与最近一次应用摘要。
func AgentOverview(accountsDir, home string) map[string]AgentOverviewEntry {
	home = resolveAgentHome(home)
	state := loadAgentState(accountsDir)
	out := map[string]AgentOverviewEntry{}
	for _, clientID := range AgentClientIDs() {
		client := agentClientRegistry[clientID]
		pathList := client.Files(home)
		configPaths := make([]string, 0, len(pathList))
		existing := false
		for _, p := range pathList {
			configPaths = append(configPaths, p.Path)
			if agentFileExists(p.Path) {
				existing = true
			}
		}
		entry := AgentOverviewEntry{
			ID:          clientID,
			Label:       client.Label,
			Desc:        client.Desc,
			Protocol:    client.Protocol,
			Installed:   client.Probe(home) || existing,
			ConfigPaths: configPaths,
		}
		if raw, ok := state[clientID]; ok {
			if rec, entries := parseAgentStateRecord(raw); rec != nil {
				entry.Configured = true
				external := false
				for _, item := range entries {
					if item.Path == "" {
						continue
					}
					if !agentFileExists(item.Path) {
						external = true
						continue
					}
					data, err := os.ReadFile(item.Path)
					if err != nil {
						external = true
						continue
					}
					if agentSHA256(data) != item.SHA256 {
						external = true
					}
				}
				entry.Applied = &AgentApplied{
					At:             rawStringField(rec, "applied_at"),
					BaseURL:        rawStringField(rec, "base_url"),
					Model:          rawAnyField(rec, "model"),
					Files:          len(entries),
					ExternalChange: external,
				}
			}
		}
		out[clientID] = entry
	}
	return out
}

func rawStringField(rec map[string]json.RawMessage, key string) any {
	raw, ok := rec[key]
	if !ok {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return nil
}

func rawAnyField(rec map[string]json.RawMessage, key string) any {
	raw, ok := rec[key]
	if !ok {
		return nil
	}
	data, err := decodeAgentJSON(string(raw))
	if err != nil {
		return nil
	}
	return data
}

// agentNormalizeBaseURL 复用 plan 的 base_url 规则。
func agentNormalizeBaseURL(baseURL string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if !regexp.MustCompile(`^https?://`).MatchString(base) {
		return "", agentErrf("base_url must start with http:// or https://")
	}
	return base, nil
}

// AgentPlan 计算 integrate 将要写入的每个文件的完整内容（不落盘）。
func AgentPlan(clientID, baseURL, apiKey, model string, models []AgentModel, home string) (*AgentPlanResult, error) {
	client, err := lookupAgentClient(clientID)
	if err != nil {
		return nil, err
	}
	home = resolveAgentHome(home)
	base, err := agentNormalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	baseV1 := base
	if !strings.HasSuffix(baseV1, "/v1") {
		baseV1 += "/v1"
	}
	ctx := &agentPlanContext{
		BaseURL:   base,
		BaseURLV1: baseV1,
		APIKey:    apiKey,
		Model:     strings.TrimSpace(model),
		Models:    models,
		Home:      home,
	}
	pathList := client.Files(home)
	pathMap := make(map[string]string, len(pathList))
	for _, p := range pathList {
		pathMap[p.Key] = p.Path
	}
	contents, err := client.Apply(pathMap, ctx)
	if err != nil {
		if IsAgentConfigError(err) {
			return nil, err
		}
		return nil, agentErrf("failed to build %s config: %v", clientID, err)
	}
	files := make([]AgentPlannedFile, 0, len(pathList))
	for _, p := range pathList {
		content, ok := contents[p.Path]
		if !ok {
			continue
		}
		files = append(files, AgentPlannedFile{Path: p.Path, Content: content, Existed: agentFileExists(p.Path)})
	}
	var modelPtr *string
	if ctx.Model != "" {
		m := ctx.Model
		modelPtr = &m
	}
	return &AgentPlanResult{
		Client:  clientID,
		Label:   client.Label,
		BaseURL: base,
		Model:   modelPtr,
		Files:   files,
	}, nil
}

// AgentIntegrate 执行 plan：备份原件、原子写入、记状态。
func AgentIntegrate(accountsDir, clientID, baseURL, apiKey, model string, models []AgentModel, home string) (*AgentIntegrateResult, error) {
	built, err := AgentPlan(clientID, baseURL, apiKey, model, models, home)
	if err != nil {
		return nil, err
	}
	client, _ := lookupAgentClient(clientID)
	state := loadAgentState(accountsDir)
	recRaw := state[clientID]
	_, priorEntries := parseAgentStateRecord(recRaw)
	prior := map[string]*agentStateEntry{}
	for _, e := range priorEntries {
		if e.Path != "" {
			prior[e.Path] = e
		}
	}

	type stagedFile struct {
		plan    AgentPlannedFile
		existed bool
		backup  *string
	}
	staged := make([]stagedFile, 0, len(built.Files))
	for _, f := range built.Files {
		existed := f.Existed
		if p, ok := prior[f.Path]; ok && !p.Existed && existed {
			if data, err := os.ReadFile(f.Path); err == nil && agentSHA256(data) == p.SHA256 {
				existed = false
			}
		}
		var backup *string
		if existed {
			if p, ok := prior[f.Path]; ok && p.Backup != nil && *p.Backup != "" {
				// 文件仍是我们上次写入的内容时，沿用首次备份，保证多次接入后
				// 还原回到用户最初的原始文件。
				if data, err := os.ReadFile(f.Path); err == nil && agentSHA256(data) == p.SHA256 &&
					agentBackupReadable(accountsDir, clientID, *p.Backup) {
					backup = p.Backup
				}
			}
			if backup == nil {
				data, err := os.ReadFile(f.Path)
				if err != nil {
					return nil, err
				}
				saved, err := agentBackupFile(accountsDir, clientID, f.Path, data)
				if err != nil {
					return nil, err
				}
				backup = &saved
			}
		}
		staged = append(staged, stagedFile{plan: f, existed: existed, backup: backup})
	}

	type writtenFile struct {
		path    string
		existed bool
		backup  *string
	}
	written := make([]writtenFile, 0, len(staged))
	entries := make([]AgentStateFile, 0, len(staged))
	rollback := func() {
		for i := len(written) - 1; i >= 0; i-- {
			w := written[i]
			if w.existed && w.backup != nil {
				if data, err := readAgentBackupRef(accountsDir, clientID, *w.backup); err == nil {
					_ = atomicWriteAgent(w.path, data)
				}
				continue
			}
			if !w.existed {
				_ = os.Remove(w.path)
			}
		}
	}
	for _, s := range staged {
		if err := atomicWriteAgentText(s.plan.Path, s.plan.Content); err != nil {
			rollback()
			return nil, agentErrf("failed to write %s files: %v", clientID, err)
		}
		written = append(written, writtenFile{path: s.plan.Path, existed: s.existed, backup: s.backup})
		backupRef := s.backup
		if backupRef != nil {
			rel := agentBackupRef(accountsDir, *backupRef)
			backupRef = &rel
		}
		entries = append(entries, AgentStateFile{
			Path:    s.plan.Path,
			Existed: s.existed,
			Backup:  backupRef,
			SHA256:  agentSHA256([]byte(s.plan.Content)),
			Bytes:   len([]byte(s.plan.Content)),
		})
	}

	appliedAt := time.Now().Format("2006-01-02 15:04:05")
	var modelAny any
	if built.Model != nil {
		modelAny = *built.Model
	}
	record := map[string]json.RawMessage{
		"applied_at": rawJSON(appliedAt),
		"base_url":   rawJSON(built.BaseURL),
		"model":      rawJSON(modelAny),
		"files":      rawJSON(entries),
	}
	state[clientID] = rawJSON(record)
	if err := saveAgentState(accountsDir, state); err != nil {
		rollback()
		return nil, err
	}
	return &AgentIntegrateResult{
		Client:    clientID,
		Label:     client.Label,
		AppliedAt: appliedAt,
		BaseURL:   built.BaseURL,
		Model:     built.Model,
		Files:     entries,
	}, nil
}

// AgentRestore 还原某个客户端的全部已改文件，并清掉它的状态记录。
func AgentRestore(accountsDir, clientID string, home string) (*AgentRestoreResult, error) {
	client, err := lookupAgentClient(clientID)
	if err != nil {
		return nil, err
	}
	home = resolveAgentHome(home)
	state := loadAgentState(accountsDir)
	raw, ok := state[clientID]
	if !ok {
		return nil, agentErrf("%s has no recorded integration to restore", client.Label)
	}
	rec, entries := parseAgentStateRecord(raw)
	if rec == nil || len(entries) == 0 {
		return nil, agentErrf("%s has no recorded integration to restore", client.Label)
	}
	restored := make([]AgentRestoreAction, 0, len(entries))
	for _, entry := range entries {
		path := entry.Path
		if path == "" {
			continue
		}
		if entry.Existed && entry.Backup != nil {
			data, err := readAgentBackup(accountsDir, clientID, entry)
			if err != nil {
				return nil, err
			}
			if err := atomicWriteAgent(path, data); err != nil {
				return nil, err
			}
			restored = append(restored, AgentRestoreAction{Path: path, Action: "restored"})
			continue
		}
		err := os.Remove(path)
		action := "deleted"
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				action = "already-absent"
			} else {
				return nil, err
			}
		}
		if action != "already-absent" {
			pruneAgentEmptyParents(path, home)
		}
		restored = append(restored, AgentRestoreAction{Path: path, Action: action})
	}
	delete(state, clientID)
	if err := saveAgentState(accountsDir, state); err != nil {
		return nil, err
	}
	return &AgentRestoreResult{Client: clientID, Label: client.Label, Restored: restored}, nil
}

// ---------------------------------------------------------------------------
// Model selection persisted in settings.json (agent_models)
// ---------------------------------------------------------------------------

// CleanAgentModelIDs 只保留非空字符串、去重、保序，最多 AgentMaxModels 个。
func CleanAgentModelIDs(raw any) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(s string) bool {
		id := strings.TrimSpace(s)
		if id == "" || seen[id] {
			return true
		}
		seen[id] = true
		out = append(out, id)
		return len(out) < AgentMaxModels
	}
	switch list := raw.(type) {
	case []any:
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				continue
			}
			if !add(s) {
				break
			}
		}
	case []string:
		for _, s := range list {
			if !add(s) {
				break
			}
		}
	default:
		return out
	}
	return out
}

// AgentModelSelection 读取 settings.json 的 agent_models；configured=false 表示没存过。
func AgentModelSelection(accountsDir string) ([]string, bool) {
	s := OpenSettings(accountsDir)
	data, err := s.Load()
	if err != nil {
		return []string{}, false
	}
	raw, ok := data[AgentModelsKey]
	if !ok {
		return []string{}, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return []string{}, false
	}
	var list []any
	if err := json.Unmarshal(raw, &list); err != nil {
		return []string{}, false
	}
	return CleanAgentModelIDs(list), true
}

// SetAgentModelSelection 把勾选结果写回 settings.json（保留其他键）。
func SetAgentModelSelection(accountsDir string, models any) ([]string, error) {
	cleaned := CleanAgentModelIDs(models)
	s := OpenSettings(accountsDir)
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	data[AgentModelsKey] = rawJSON(cleaned)
	body, err := encodeAgentJSON(data)
	if err != nil {
		return nil, err
	}
	if err := s.writeLocked([]byte(body)); err != nil {
		return nil, err
	}
	return cleaned, nil
}
