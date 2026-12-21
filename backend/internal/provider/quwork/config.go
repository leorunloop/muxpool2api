package quwork

import (
	"encoding/json"
	"os"
	"strings"

	"muxpool2api/backend/internal/core"
)

// 协议常量（与 Python 现有实现 对齐）。
const (
	quworkEnv     = "prod"
	quworkVersion = "1.7.5"

	epChat       = "/chat/completions"
	epModels     = "/models"
	epUserSelf   = "/api/user/self"
	epDailyState = "/api/user/daily-reward/status"
	epDailyClaim = "/api/user/daily-reward/claim"

	defaultLLMBaseURL = "https://llm.quwork.cn/v1"
)

// 冷却与读取上限。
const (
	softCooldownSeconds = 120.0
	errorBodyMax        = 256 * 1024
	accountBodyMax      = 2 * 1024 * 1024
)

// LLMBaseURL 返回 QuWork 推理接口基址（可用 MUXPOOL2API_QUWORK_LLM_BASE_URL 覆盖）。
func LLMBaseURL() string {
	return strings.TrimRight(envOr("MUXPOOL2API_QUWORK_LLM_BASE_URL", defaultLLMBaseURL), "/")
}

// AccountHosts 返回账户/积分接口的主机列表（可用 MUXPOOL2API_QUWORK_ACCOUNT_HOST 覆盖，逗号分隔）。
func AccountHosts() []string {
	raw := strings.TrimSpace(os.Getenv("MUXPOOL2API_QUWORK_ACCOUNT_HOST"))
	if raw != "" {
		out := make([]string, 0, 2)
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimRight(strings.TrimSpace(part), "/")
			if part != "" {
				out = append(out, part)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []string{"https://llm.rrzu.com", "https://qurwork-llm.rrzu.com"}
}

// Config 是 settings.json 中 "quwork" 段的规范化形态。
type Config struct {
	Enabled              bool    `json:"enabled"`
	AutoCheckin          bool    `json:"auto_checkin"`
	MaxConcurrent        int     `json:"max_concurrent"`
	TimeoutSeconds       float64 `json:"timeout_seconds"`
	StreamTimeoutSeconds float64 `json:"stream_timeout_seconds"`
	ModelsTTLSeconds     float64 `json:"models_ttl_seconds"`
	BalanceTTLSeconds    float64 `json:"balance_ttl_seconds"`

	// AccountsDir 是账号目录（不写入 settings.json 的 quwork 段）。
	AccountsDir string `json:"-"`
}

// DefaultConfig 返回 Python 默认值。
func DefaultConfig() Config {
	return Config{
		Enabled:              false,
		AutoCheckin:          false,
		MaxConcurrent:        2,
		TimeoutSeconds:       30,
		StreamTimeoutSeconds: 600,
		ModelsTTLSeconds:     300,
		BalanceTTLSeconds:    60,
	}
}

func clampFloat(v, lo, hi, def float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	if v == 0 {
		return def
	}
	return v
}

func clampInt(v, lo, hi, def int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	if v == 0 {
		return def
	}
	return v
}

// NormalizeConfig 把原始 map 规范化为 Config（按当前规范normalize_config）。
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
		c.MaxConcurrent = clampInt(int(rawFloat(v)), 1, 20, 2)
	}
	if v, ok := m["timeout_seconds"]; ok {
		c.TimeoutSeconds = clampFloat(rawFloat(v), 5, 120, 30)
	}
	if v, ok := m["stream_timeout_seconds"]; ok {
		c.StreamTimeoutSeconds = clampFloat(rawFloat(v), 30, 1800, 600)
	}
	if v, ok := m["models_ttl_seconds"]; ok {
		c.ModelsTTLSeconds = clampFloat(rawFloat(v), 30, 3600, 300)
	}
	if v, ok := m["balance_ttl_seconds"]; ok {
		c.BalanceTTLSeconds = clampFloat(rawFloat(v), 15, 600, 60)
	}
	return c
}

// LoadConfig 从 accountsDir/settings.json 读取 "quwork" 段。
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
	qraw, ok := root["quwork"]
	if !ok || len(qraw) == 0 {
		return c
	}
	var m map[string]any
	if json.Unmarshal(qraw, &m) != nil {
		return c
	}
	return NormalizeConfig(m, accountsDir)
}

// SaveConfig 把规范化后的 quwork 段写回 settings.json（原子写，保留其它键）。
func SaveConfig(c Config) error {
	c = NormalizeConfig(map[string]any{
		"enabled":                c.Enabled,
		"auto_checkin":           c.AutoCheckin,
		"max_concurrent":         float64(c.MaxConcurrent),
		"timeout_seconds":        c.TimeoutSeconds,
		"stream_timeout_seconds": c.StreamTimeoutSeconds,
		"models_ttl_seconds":     c.ModelsTTLSeconds,
		"balance_ttl_seconds":    c.BalanceTTLSeconds,
	}, c.AccountsDir)

	path := core.SettingsPath(c.AccountsDir)
	root := map[string]json.RawMessage{}
	if raw, err := os.ReadFile(path); err == nil { //nolint:gosec // G304: path 是 core.SettingsPath(accountsDir) 派生的固定配置路径
		_ = json.Unmarshal(raw, &root)
	}
	if root == nil {
		root = map[string]json.RawMessage{}
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return err
	}
	root["quwork"] = payload
	raw, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicWriteFile(path, raw, 0o600)
}

// SaveConfigPatch 合并面板提交的 quwork 段（只认 DEFAULTS 键）并落盘。
// 与 Python 现有实现 一致：未提交的键沿用当前值，再整体规范化。
func SaveConfigPatch(accountsDir string, patch map[string]any) (Config, error) {
	current := LoadConfig(accountsDir)
	merged := map[string]any{
		"enabled":                current.Enabled,
		"auto_checkin":           current.AutoCheckin,
		"max_concurrent":         current.MaxConcurrent,
		"timeout_seconds":        current.TimeoutSeconds,
		"stream_timeout_seconds": current.StreamTimeoutSeconds,
		"models_ttl_seconds":     current.ModelsTTLSeconds,
		"balance_ttl_seconds":    current.BalanceTTLSeconds,
	}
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

// MaskedConfig 按当前规范masked_config：设置页视图（不含任何密钥）。
func (s *Service) MaskedConfig() map[string]any {
	cfg := s.Config()
	st := s.Stats()
	return map[string]any{
		"enabled":                cfg.Enabled,
		"auto_checkin":           cfg.AutoCheckin,
		"max_concurrent":         cfg.MaxConcurrent,
		"timeout_seconds":        cfg.TimeoutSeconds,
		"stream_timeout_seconds": cfg.StreamTimeoutSeconds,
		"models_ttl_seconds":     cfg.ModelsTTLSeconds,
		"balance_ttl_seconds":    cfg.BalanceTTLSeconds,
		"configured":             cfg.Enabled,
		"base_url":               LLMBaseURL(),
		"accounts":               st["total"],
		"healthy":                st["healthy"],
	}
}
