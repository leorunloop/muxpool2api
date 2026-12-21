package core

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// JWTUID 从 JWT 的 payload 中取 sub 声明，按当前规范jwt_uid。
// 解析失败返回空串；数字型 sub 按 Python str() 的文本形式返回。
func JWTUID(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return ""
	}
	seg := parts[1]
	if pad := len(seg) % 4; pad != 0 {
		seg += strings.Repeat("=", 4-pad)
	}
	raw, err := base64.URLEncoding.DecodeString(seg)
	if err != nil {
		return ""
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return ""
	}
	switch v := claims["sub"].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return ""
	}
}

// NormalizeEpoch 把秒或毫秒时间戳归一化成秒，按当前规范normalize_epoch。
// 超过 1e11 的数按毫秒处理（除以 1000）；无法解析或非有限值返回 0。
func NormalizeEpoch(value any) int64 {
	var number float64
	switch v := value.(type) {
	case float64:
		number = v
	case float32:
		number = float64(v)
	case int:
		number = float64(v)
	case int64:
		number = float64(v)
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return 0
		}
		number = parsed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0
		}
		number = parsed
	case bool:
		if v {
			number = 1
		}
	default:
		return 0
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0
	}
	if number > 1e11 {
		number = number / 1000
	}
	if number > float64(math.MaxInt64) || number < float64(math.MinInt64) {
		return 0
	}
	return int64(number)
}
