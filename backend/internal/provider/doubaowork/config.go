package doubaowork

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"

	"muxpool2api/backend/internal/core"
)

// 渠道级常量。
const (
	AccountKind      = "doubaowork"
	defaultTimeout   = 60.0
	defaultStreamTO  = 600.0
	maxTimeoutSecond = 1800.0
)

// Config 是 settings.json 中 "doubaowork" 段的规范化形态。
type Config struct {
	Enabled              bool    `json:"enabled"`
	AutoCheckin          bool    `json:"auto_checkin"`
	MaxConcurrent        int     `json:"max_concurrent"`
	TimeoutSeconds       float64 `json:"timeout_seconds"`
	StreamTimeoutSeconds float64 `json:"stream_timeout_seconds"`
	DefaultModel         string  `json:"default_model"`
	BotID                string  `json:"bot_id"`
	ModeID               string  `json:"mode_id"`
	ReasoningEffort      string  `json:"reasoning_effort"`
	MemoryProfile        string  `json:"memory_profile"`
	TotalWindowSize      int     `json:"total_window_size"`
	MaxHistoryRunes      int     `json:"max_history_runes"`
	CheckinHour          int     `json:"checkin_hour"`

	// AccountsDir 是账号目录（不写入 settings.json 的 doubaowork 段）。
	AccountsDir string `json:"-"`
}

// DefaultConfig 返回「豆包工作」渠道默认配置。
func DefaultConfig() Config {
	return Config{
		Enabled:              false,
		AutoCheckin:          false,
		MaxConcurrent:        2,
		TimeoutSeconds:       defaultTimeout,
		StreamTimeoutSeconds: defaultStreamTO,
		DefaultModel:         defaultModelName,
		BotID:                defaultBotID,
		ModeID:               defaultModeID,
		ReasoningEffort:      defaultEffort,
		MemoryProfile:        defaultMemoryProfile,
		TotalWindowSize:      defaultTotalWindow,
		MaxHistoryRunes:      DefaultMaxHistoryRunes,
		CheckinHour:          9,
	}
}

func clampFloat(v, lo, hi, def float64) float64 {
	if v <= 0 {
		return def
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampInt(v, lo, hi, def int) int {
	if v == 0 {
		return def
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// NormalizeConfig 把原始 map 规范化为 Config。
func NormalizeConfig(m map[string]any, accountsDir string) Config {
	c := DefaultConfig()
	c.AccountsDir = accountsDir
	if m == nil {
		return c
	}
	if v, ok := m["enabled"]; ok {
		c.Enabled = truthy(v)
	}
	if v, ok := m["auto_checkin"]; ok {
		c.AutoCheckin = truthy(v)
	}
	if v, ok := m["max_concurrent"]; ok {
		c.MaxConcurrent = clampInt(int(rawFloat(v)), 1, 16, 2)
	}
	if v, ok := m["timeout_seconds"]; ok {
		c.TimeoutSeconds = clampFloat(rawFloat(v), 1, 300, defaultTimeout)
	}
	if v, ok := m["stream_timeout_seconds"]; ok {
		c.StreamTimeoutSeconds = clampFloat(rawFloat(v), 1, maxTimeoutSecond, defaultStreamTO)
	}
	if v, ok := m["default_model"]; ok {
		if s := strings.TrimSpace(str(v)); s != "" {
			c.DefaultModel = s
		}
	}
	if v, ok := m["bot_id"]; ok {
		if s := strings.TrimSpace(str(v)); s != "" {
			c.BotID = s
		}
	}
	if v, ok := m["mode_id"]; ok {
		if s := strings.TrimSpace(str(v)); s != "" {
			c.ModeID = s
		}
	}
	if v, ok := m["reasoning_effort"]; ok {
		if s := normalizeEffort(str(v)); s != "" {
			c.ReasoningEffort = s
		}
	}
	if v, ok := m["memory_profile"]; ok {
		if s := strings.TrimSpace(str(v)); s != "" {
			c.MemoryProfile = s
		}
	}
	if v, ok := m["total_window_size"]; ok {
		c.TotalWindowSize = clampInt(int(rawFloat(v)), 8000, 2000000, defaultTotalWindow)
	}
	if v, ok := m["max_history_runes"]; ok {
		c.MaxHistoryRunes = clampInt(int(rawFloat(v)), 1000, 200000, DefaultMaxHistoryRunes)
	}
	if v, ok := m["checkin_hour"]; ok {
		c.CheckinHour = clampInt(int(rawFloat(v)), 0, 23, 9)
	}
	return c
}

// LoadConfig 读取 accountsDir/settings.json 的 doubaowork 段。
func LoadConfig(accountsDir string) Config {
	c := DefaultConfig()
	c.AccountsDir = accountsDir
	raw, err := os.ReadFile(core.SettingsPath(accountsDir))
	if err != nil {
		return c
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil {
		return c
	}
	qraw, ok := root["doubaowork"]
	if !ok || len(qraw) == 0 || string(qraw) == "null" {
		return c
	}
	var m map[string]any
	if json.Unmarshal(qraw, &m) != nil {
		return c
	}
	return NormalizeConfig(m, accountsDir)
}

// configMap 把 Config 转成 settings 里持久化的 map 形态。
func (c Config) configMap() map[string]any {
	return map[string]any{
		"enabled":                c.Enabled,
		"auto_checkin":           c.AutoCheckin,
		"max_concurrent":         c.MaxConcurrent,
		"timeout_seconds":        c.TimeoutSeconds,
		"stream_timeout_seconds": c.StreamTimeoutSeconds,
		"default_model":          c.DefaultModel,
		"bot_id":                 c.BotID,
		"mode_id":                c.ModeID,
		"reasoning_effort":       c.ReasoningEffort,
		"memory_profile":         c.MemoryProfile,
		"total_window_size":      c.TotalWindowSize,
		"max_history_runes":      c.MaxHistoryRunes,
		"checkin_hour":           c.CheckinHour,
	}
}

// SaveConfig 把规范化后的 doubaowork 段写回 settings.json（原子写，保留其它键）。
func SaveConfig(c Config) error {
	c = NormalizeConfig(c.configMap(), c.AccountsDir)

	path := core.SettingsPath(c.AccountsDir)
	root := map[string]json.RawMessage{}
	if raw, err := os.ReadFile(path); err == nil { //nolint:gosec // G304: path 是 core.SettingsPath(accountsDir) 派生的固定配置文件
		_ = json.Unmarshal(raw, &root)
	}
	if root == nil {
		root = map[string]json.RawMessage{}
	}
	payload, err := json.Marshal(c.configMap())
	if err != nil {
		return err
	}
	root["doubaowork"] = payload
	raw, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicWriteFile(path, raw, 0o600)
}

// SaveConfigPatch 合并面板提交的 doubaowork 段（只认已知键）并落盘。
func SaveConfigPatch(accountsDir string, patch map[string]any) (Config, error) {
	current := LoadConfig(accountsDir)
	merged := current.configMap()
	for key := range merged {
		if v, ok := patch[key]; ok {
			merged[key] = v
		}
	}
	cfg := NormalizeConfig(merged, accountsDir)
	if err := SaveConfig(cfg); err != nil {
		return cfg, err
	}
	return LoadConfig(accountsDir), nil
}

// MaskedConfig 是设置页视图（不含任何密钥）。
func (s *Service) MaskedConfig() map[string]any {
	cfg := s.Config()
	st := s.Stats()
	out := cfg.configMap()
	out["configured"] = cfg.Enabled
	out["base_url"] = "/v1"
	out["accounts"] = st["total"]
	out["healthy"] = st["ready"]
	return out
}

// configBool 把字符串解析为 bool 的小工具（给 settings 补丁读取用）。
func configBool(v any) bool {
	switch t := v.(type) {
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(t))
		return b
	default:
		return truthy(v)
	}
}
