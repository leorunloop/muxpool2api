package codearts

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
)

// 常量（与 现有实现 一致）。
const (
	ClientID        = "codearts-agent"
	PluginName      = "snap_AIIDE"
	RedirectPath    = "/oauth/callback"
	EPChat          = "/api/v2/chat/completions"
	EPOAuthTokens   = "/v1/oauth2/tokens" //nolint:gosec // 协议公开的接口路径常量，非凭据
	EPLoginTicket   = "/v1/login/ticket"
	EPModelBuiltin  = "/v1/model/builtin"
	EPAgentList     = "/v1/agent-center/agents/useragents"
	EPAgentDetail   = "/v1/agent-center/agents/detail"
	EPBenefitCfg    = "/api/v1/gateway/config"
	EPBenefitClaim  = "/api/v1/benefit/claim"
	EPCreditDeliver = "/v1/ops/delivery" //nolint:gosec // 协议公开的接口路径常量，非凭据
	EPCreditClaim   = "/v1/ops/claim"    //nolint:gosec // 协议公开的接口路径常量，非凭据
	EPCreditConfirm = "/v1/ops/confirm"  //nolint:gosec // 协议公开的接口路径常量，非凭据
	EPPackageInfo   = "/v1/statistics/plugin"

	HeaderMaasType = "maas_type"
	MaasBenefit    = "benefit"

	ErrThreshold     = 3
	ErrCooldown      = 600.0
	SoftCooldown     = 60.0
	RefreshSkew      = 1800.0
	OAuthTTL         = 600.0
	ErrorBodyMax     = 256 * 1024
	DefaultMaxOutput = 65536
)

// PluginVersion 是插件版本（可被环境变量覆盖）。
var PluginVersion = envOr("MUXPOOL2API_CODEARTS_PLUGIN_VERSION", "26.10.0")

// Endpoints 保存可被测试覆盖的上游地址。
type Endpoints struct {
	SnapHost    string
	SnapManager string
	PortalHost  string
	STSHost     string
	BenefitHost string
}

// DefaultEndpoints 返回线上默认地址（可用 MUXPOOL2API_CODEARTS_* 环境变量覆盖）。
func DefaultEndpoints() Endpoints {
	snap := envOr("MUXPOOL2API_CODEARTS_SNAP_HOST", "https://snap-access.cn-north-4.myhuaweicloud.com")
	return Endpoints{
		SnapHost:    snap,
		SnapManager: envOr("MUXPOOL2API_CODEARTS_SNAP_MANAGER", snap+"/snap-manager"),
		PortalHost:  envOr("MUXPOOL2API_CODEARTS_PORTAL_HOST", "https://codearts.huaweicloud.com/portal"),
		STSHost:     envOr("MUXPOOL2API_CODEARTS_STS_HOST", "https://sts.cn-north-4.myhuaweicloud.com"),
		BenefitHost: envOr("MUXPOOL2API_CODEARTS_BENEFIT_HOST", "https://opengw.developer.huaweicloud.com"),
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// Config 是 settings.json 中 "codearts" 段的收敛视图。
type Config struct {
	Enabled              bool    `json:"enabled"`
	TimeoutSeconds       float64 `json:"timeout_seconds"`
	StreamTimeoutSeconds float64 `json:"stream_timeout_seconds"`
	ModelsTTLSeconds     float64 `json:"models_ttl_seconds"`
	MaxConcurrent        int     `json:"max_concurrent"`
	BenefitAutoClaim     bool    `json:"benefit_auto_claim"`
	CreditsAutoClaim     bool    `json:"credits_auto_claim"`
}

// DefaultConfig 是 DEFAULTS 的 Go 形态。
func DefaultConfig() Config {
	return Config{
		Enabled:              false,
		TimeoutSeconds:       30,
		StreamTimeoutSeconds: 600,
		ModelsTTLSeconds:     300,
		MaxConcurrent:        1,
		BenefitAutoClaim:     true,
		CreditsAutoClaim:     false,
	}
}

func positiveFloat(value any, fallback, low, high float64) float64 {
	var out float64
	switch v := value.(type) {
	case float64:
		out = v
	case int:
		out = float64(v)
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return fallback
		}
		out = f
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return fallback
		}
		out = f
	default:
		return fallback
	}
	if out < low {
		return low
	}
	if out > high {
		return high
	}
	return out
}

func positiveInt(value any, fallback, low, high int) int {
	var out int
	switch v := value.(type) {
	case float64:
		out = int(v)
	case int:
		out = v
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return fallback
		}
		out = int(n)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return fallback
		}
		out = n
	default:
		return fallback
	}
	if out < low {
		return low
	}
	if out > high {
		return high
	}
	return out
}

// configFromRaw 收敛一个 "codearts" 段对象。
func configFromRaw(raw map[string]any) Config {
	def := DefaultConfig()
	out := def
	if raw == nil {
		return out
	}
	out.Enabled = raw["enabled"] == true
	out.TimeoutSeconds = positiveFloat(raw["timeout_seconds"], def.TimeoutSeconds, 1, 600)
	out.StreamTimeoutSeconds = positiveFloat(raw["stream_timeout_seconds"], def.StreamTimeoutSeconds, 1, 3600)
	out.ModelsTTLSeconds = positiveFloat(raw["models_ttl_seconds"], def.ModelsTTLSeconds, 60, 86400)
	out.MaxConcurrent = positiveInt(raw["max_concurrent"], def.MaxConcurrent, 1, 20)
	if v, ok := raw["benefit_auto_claim"]; ok {
		out.BenefitAutoClaim = v != false
	} else {
		out.BenefitAutoClaim = true
	}
	out.CreditsAutoClaim = raw["credits_auto_claim"] == true
	return out
}

// readSettings 读取 settings.json 顶层键值（缺失/损坏返回空表）。
func readSettings(accountsDir string) map[string]json.RawMessage {
	s := core.OpenSettings(accountsDir)
	data, err := s.Load()
	if err != nil || data == nil {
		return map[string]json.RawMessage{}
	}
	return data
}

// LoadConfig 读取并收敛 CodeArts 配置；非法值回落默认。
func LoadConfig(accountsDir string) Config {
	data := readSettings(accountsDir)
	raw := map[string]any{}
	if section, ok := data["codearts"]; ok && len(section) > 0 {
		_ = json.Unmarshal(section, &raw)
	}
	return configFromRaw(raw)
}

// SaveConfig 合并补丁（只认 DEFAULTS 里的键）并原子写回 settings.json。
func SaveConfig(accountsDir string, patch map[string]any) (Config, error) {
	if patch == nil {
		patch = map[string]any{}
	}
	current := LoadConfig(accountsDir)
	merged := map[string]any{
		"enabled":                current.Enabled,
		"timeout_seconds":        current.TimeoutSeconds,
		"stream_timeout_seconds": current.StreamTimeoutSeconds,
		"models_ttl_seconds":     current.ModelsTTLSeconds,
		"max_concurrent":         current.MaxConcurrent,
		"benefit_auto_claim":     current.BenefitAutoClaim,
		"credits_auto_claim":     current.CreditsAutoClaim,
	}
	for key := range merged {
		if v, ok := patch[key]; ok {
			merged[key] = v
		}
	}
	cfg := configFromRaw(merged)
	section, err := json.Marshal(map[string]any{
		"enabled":                cfg.Enabled,
		"timeout_seconds":        cfg.TimeoutSeconds,
		"stream_timeout_seconds": cfg.StreamTimeoutSeconds,
		"models_ttl_seconds":     cfg.ModelsTTLSeconds,
		"max_concurrent":         cfg.MaxConcurrent,
		"benefit_auto_claim":     cfg.BenefitAutoClaim,
		"credits_auto_claim":     cfg.CreditsAutoClaim,
	})
	if err != nil {
		return cfg, err
	}
	data := readSettings(accountsDir)
	data["codearts"] = section
	if err := core.OpenSettings(accountsDir).Save(data); err != nil {
		return cfg, err
	}
	return LoadConfig(accountsDir), nil
}

// AccountsPath 返回 accounts/codearts 目录。
func AccountsPath(accountsDir string) string {
	return filepath.Join(accountsDir, "codearts")
}

// authFilename 按当前规范_auth_filename：codearts-<uid>.json，路径分隔符替换为 "_"。
func authFilename(uid string) string {
	safe := strings.ReplaceAll(uid, string(os.PathSeparator), "_")
	safe = strings.ReplaceAll(safe, "/", "_")
	if safe == "" {
		safe = "unknown"
	}
	return "codearts-" + safe + ".json"
}

// atomicWriteJSON 以「同目录临时文件 → Sync → Rename」原子落盘。
func atomicWriteJSON(path string, payload any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".codearts-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(body); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// jsonUnmarshal 是一个小包装，方便统一替换。
func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

// fileExists 报告路径是否存在。
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}

// nowUnix 返回当前时间戳（秒，float）。
func nowUnix(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// localStamp 按当前规范strftime("%Y-%m-%dT%H:%M:%S")。
func localStamp(t time.Time) string { return t.Format("2006-01-02T15:04:05") }

// fmtDuration 按当前规范_fmt_duration（小时/分钟）。
func fmtDuration(seconds float64) string {
	if seconds <= 0 {
		return ""
	}
	total := int(seconds)
	if total >= 3600 {
		return fmt.Sprintf("%dh%dm", total/3600, (total%3600)/60)
	}
	return fmt.Sprintf("%dm", total/60)
}

// ConfiguredConfig 按当前规范configured_config：是否已启用 CodeArts 出口。
func ConfiguredConfig(cfg Config) bool { return cfg.Enabled }

// MaskedConfig 按当前规范masked_config：设置页视图（不含任何密钥）。
func MaskedConfig(accountsDir string) map[string]any {
	cfg := LoadConfig(accountsDir)
	accounts, healthy := For(accountsDir, nil).RealmStats()
	return map[string]any{
		"enabled":                cfg.Enabled,
		"timeout_seconds":        cfg.TimeoutSeconds,
		"stream_timeout_seconds": cfg.StreamTimeoutSeconds,
		"models_ttl_seconds":     cfg.ModelsTTLSeconds,
		"max_concurrent":         cfg.MaxConcurrent,
		"benefit_auto_claim":     cfg.BenefitAutoClaim,
		"credits_auto_claim":     cfg.CreditsAutoClaim,
		"configured":             cfg.Enabled,
		"accounts":               accounts,
		"healthy":                healthy,
	}
}
