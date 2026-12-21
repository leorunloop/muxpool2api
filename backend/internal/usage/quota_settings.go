package usage

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// quotaReadSettings 读取 accounts/settings.json。
//
// 这里刻意宽松地解析：设置文件缺失或损坏时等价于空设置（Python settings.load
// 的默认行为），读取额度扫描设置不能因为settings文件有问题而影响其他接口。
func quotaReadSettings(accountsDir string) map[string]any {
	if strings.TrimSpace(accountsDir) == "" {
		return map[string]any{}
	}
	raw, err := os.ReadFile(filepath.Join(accountsDir, "settings.json")) //nolint:gosec // 路径来自 accounts 数据目录配置
	if err != nil {
		return map[string]any{}
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil || data == nil {
		return map[string]any{}
	}
	return data
}

// QuotaWindowProbeEnabled 报告是否开启了模型额度窗口探针。
//
// 对齐 现有实现: window_probe 缺失（或 null）时默认开启，只有显式
// 的布尔 true 才算开启——数字 1、字符串 "true" 都不算。
func QuotaWindowProbeEnabled(accountsDir string) bool {
	value, ok := quotaReadSettings(accountsDir)["window_probe"]
	if !ok || value == nil {
		return true
	}
	enabled, ok := value.(bool)
	return ok && enabled
}

// QuotaScanModels 返回管理员要求观察的模型列表，保持设置中的顺序并去重。
//
// 对齐 现有实现:_clean_quota_scan_models: 字符串按逗号、分号或换行
// 切分，数组逐项处理；每个条目先按 Python str() 的语义转成文本再 TrimSpace，
// 空串忽略，重复项只保留第一次出现的位置。
func QuotaScanModels(accountsDir string) []string {
	value, ok := quotaReadSettings(accountsDir)["quota_scan_models"]
	if !ok {
		return []string{}
	}
	var raw []any
	switch v := value.(type) {
	case string:
		// 等价于 Python 的 re.split(r"[,;\n]", value)。
		parts := strings.FieldsFunc(v, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n'
		})
		// FieldsFunc 会丢掉空字段，但空字段本来也会被下面的 trim + name != "" 丢掉。
		raw = make([]any, 0, len(parts))
		for _, part := range parts {
			raw = append(raw, part)
		}
	case []any:
		raw = v
	default:
		return []string{}
	}

	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		if !truthy(item) {
			// str(item or ""): Python 的 or 对 falsy 值取空串。
			continue
		}
		name := strings.TrimSpace(strValue(item))
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}
