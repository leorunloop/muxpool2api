package trae

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"muxpool2api/backend/internal/core"
)

// Trae CN 协议常量（与 现有实现 对齐，可用环境变量覆盖 URL）。
const (
	APP_ID           = "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8"
	PLUGIN_CHANNEL   = "icube-ai"
	IDE_VERSION_CODE = "20260212"
	CLIENT_ID        = "ono9krqynydwx5"
	CLIENT_SECRET    = "-"
	USER_AGENT       = "Trae CN/3.4.3"
	APP_VERSION      = "3.3.100"
	PLUGIN_VERSION   = "2.3.83560"

	PATH_CHAT           = "/api/ide/v1/llm_raw_chat"
	PATH_MODEL_LIST     = "/api/ide/v1/model_list"
	PATH_EXCHANGE       = "/cloudide/api/v3/trae/oauth/ExchangeToken"
	PATH_USER_INFO      = "/cloudide/api/v3/trae/GetUserInfo"
	PATH_ENT_USAGE_V2   = "/trae/api/v2/pay/ide_user_ent_usage"
	PATH_PAY_STATUS     = "/trae/api/v1/pay/ide_user_pay_status"
	PATH_CHECKIN_STATE  = "/trae/api/v2/ug/checkin_credits/status"
	PATH_CHECKIN_CLAIM  = "/trae/api/v2/ug/checkin_credits/claim"
	PATH_OAUTH_EXCHANGE = "/trae/api/v3/oauth/ExchangeToken"

	// OAuth 前端与回调默认地址。
	oauthAuthURL    = "https://www.trae.cn/authorization"
	oauthDefaultAPI = "https://api.trae.cn"

	errAuth         = "1001"
	errParam        = "4001"
	errRejected     = "4015"
	errRisk         = "4019"
	errModelUnknown = "4023"

	cooldownSeconds     = 120.0
	softCooldownSeconds = 120.0
	riskCooldownSeconds = 1800.0
	errorBodyMax        = 256 * 1024
)

// 默认上游地址；测试可通过 MUXPOOL2API_TRAE_* 环境变量指向 httptest。
func coreURL() string {
	return envOr("MUXPOOL2API_TRAE_CORE_URL", "https://trae-api-cn.mchost.guru")
}
func accountURL() string { return envOr("MUXPOOL2API_TRAE_ACCOUNT_URL", "https://api.trae.com.cn") }
func payURL() string     { return envOr("MUXPOOL2API_TRAE_PAY_URL", "https://api.trae.com.cn") }
func ugURL() string      { return envOr("MUXPOOL2API_TRAE_UG_URL", "https://api.trae.cn") }

// CoreURL 返回当前 Trae 推理核心地址（可用 MUXPOOL2API_TRAE_CORE_URL 覆盖）。
func CoreURL() string { return coreURL() }

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return strings.TrimRight(v, "/")
	}
	return fallback
}

// Config 是 settings.json 中 "trae" 段（与 Python normalize_config 对齐）。
type Config struct {
	Enabled              bool
	AutoCheckin          bool
	MaxConcurrent        int
	TimeoutSeconds       float64
	StreamTimeoutSeconds float64
	ModelsTTLSeconds     float64
	BalanceTTLSeconds    float64
	AccountsDir          string
}

func defaultConfig(accountsDir string) Config {
	return Config{
		Enabled:              false,
		AutoCheckin:          false,
		MaxConcurrent:        2,
		TimeoutSeconds:       30.0,
		StreamTimeoutSeconds: 600.0,
		ModelsTTLSeconds:     300.0,
		BalanceTTLSeconds:    60.0,
		AccountsDir:          accountsDir,
	}
}

// LoadConfig 从 settings.json 读取 "trae" 段；缺失或损坏时退回默认值。
func LoadConfig(settings *core.Settings, accountsDir string) Config {
	cfg := defaultConfig(accountsDir)
	if settings == nil {
		return cfg
	}
	data, err := settings.Load()
	if err != nil {
		return cfg
	}
	raw, ok := data["trae"]
	if !ok || len(raw) == 0 {
		return cfg
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return cfg
	}
	return normalizeConfig(m, accountsDir)
}

func normalizeConfig(raw map[string]any, accountsDir string) Config {
	cfg := defaultConfig(accountsDir)
	if v, ok := raw["enabled"].(bool); ok {
		cfg.Enabled = v
	}
	if v, ok := raw["auto_checkin"].(bool); ok {
		cfg.AutoCheckin = v
	}
	cfg.MaxConcurrent = clampInt(intOr(raw["max_concurrent"], 2), 1, 32)
	cfg.TimeoutSeconds = clampFloat(floatOr(raw["timeout_seconds"], 30), 5, 120)
	cfg.StreamTimeoutSeconds = clampFloat(floatOr(raw["stream_timeout_seconds"], 600), 30, 1800)
	cfg.ModelsTTLSeconds = clampFloat(floatOr(raw["models_ttl_seconds"], 300), 10, 3600)
	cfg.BalanceTTLSeconds = clampFloat(floatOr(raw["balance_ttl_seconds"], 60), 10, 3600)
	if accountsDir != "" {
		if abs, err := filepath.Abs(accountsDir); err == nil {
			cfg.AccountsDir = abs
		}
	}
	return cfg
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampFloat(v, lo, hi float64) float64 {
	if math.IsNaN(v) || v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ---------------------------------------------------------------------------
// 通用值转换
// ---------------------------------------------------------------------------

func str(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(t), 'f', -1, 32)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case json.Number:
		return t.String()
	default:
		return fmt.Sprint(t)
	}
}

func intOr(v any, fallback int) int {
	switch t := v.(type) {
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return fallback
		}
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	case string:
		if n, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
			return int(n)
		}
	}
	return fallback
}

func floatOr(v any, fallback float64) float64 {
	switch t := v.(type) {
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return fallback
		}
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case string:
		if n, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
			return n
		}
	}
	return fallback
}

func boolOr(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "1" || s == "true" || s == "yes"
	}
	return false
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func maskSecret(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return ""
	}
	if len(text) <= 13 {
		if len(text) <= 2 {
			return "***"
		}
		return text[:2] + "***"
	}
	return text[:6] + "…" + text[len(text)-4:]
}

var uidCleaner = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// safeUID 与 Python safe_uid 一致：清洗为文件名安全的片段。
func safeUID(uid string) string {
	cleaned := uidCleaner.ReplaceAllString(strings.TrimSpace(uid), "_")
	cleaned = strings.Trim(cleaned, "._")
	if cleaned == "" {
		return "trae"
	}
	return cleaned
}

// normalizeExpiresAt 解析毫秒/秒时间戳、ISO 文本或 JWT exp。
func normalizeExpiresAt(value any, accessToken string) int64 {
	switch v := value.(type) {
	case float64:
		if v > 0 {
			if v > 1e11 {
				v /= 1000
			}
			return int64(v)
		}
	case int64:
		f := float64(v)
		if f > 1e11 {
			f /= 1000
		}
		if f > 0 {
			return int64(f)
		}
	case string:
		text := strings.TrimSpace(v)
		if text != "" {
			if f, err := strconv.ParseFloat(text, 64); err == nil {
				if f > 1e11 {
					f /= 1000
				}
				if f > 0 {
					return int64(f)
				}
			} else {
				for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
					if t, err := time.Parse(layout, text); err == nil {
						return t.Unix()
					}
				}
			}
		}
	}
	if accessToken != "" {
		return jwtExp(accessToken)
	}
	return 0
}

// jwtExp 解析 JWT 的 exp 声明；失败返回 0。
func jwtExp(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return 0
	}
	raw := strings.TrimRight(parts[1], "=")
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		if decoded, err = base64.URLEncoding.DecodeString(parts[1]); err != nil {
			return 0
		}
	}
	var obj map[string]any
	if json.Unmarshal(decoded, &obj) != nil {
		return 0
	}
	if exp, ok := obj["exp"]; ok {
		return int64(floatOr(exp, 0))
	}
	return 0
}

// msToEpoch 把上游毫秒时间戳转为秒。
func msToEpoch(v any) int64 {
	if v == nil {
		return 0
	}
	if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
		return 0
	}
	f := floatOr(v, 0)
	if f <= 0 {
		return 0
	}
	if f > 1e11 {
		f /= 1000
	}
	return int64(f)
}

// ---------------------------------------------------------------------------
// 设备标识
// ---------------------------------------------------------------------------

func deriveMachineID(uid string) string {
	if uid == "" {
		uid = "anonymous"
	}
	sum := sha256.Sum256([]byte("machine:" + uid))
	return hex.EncodeToString(sum[:])
}

func deriveDeviceID(uid string) string {
	sum := sha256.Sum256([]byte("device:" + uid))
	head := hex.EncodeToString(sum[:])[:16]
	n, err := strconv.ParseUint(head, 16, 64)
	if err != nil {
		n = 0
	}
	return strconv.FormatUint(1_000_000_000_000_000+n%(9_000_000_000_000_000), 10)
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		// 退回到时间熵，保证不返回空。
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func newUUIDv4() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16])
}

// newRandomState 生成 32 位十六进制 state（16 字节）。
func newRandomState() string { return randomHex(16) }

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
