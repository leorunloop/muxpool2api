package quwork

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// envOr 读取环境变量，缺省时返回 fallback。
func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// nowFloat 返回当前 Unix 时间（秒，浮点）。
func nowFloat() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// toFloat 把任意值转成 float（按当前规范to_float：失败为 0，保留两位小数）。
func toFloat(v any) float64 {
	var f float64
	switch t := v.(type) {
	case float64:
		f = t
	case float32:
		f = float64(t)
	case int:
		f = float64(t)
	case int64:
		f = float64(t)
	case json.Number:
		if x, err := t.Float64(); err == nil {
			f = x
		}
	case string:
		var x float64
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%g", &x); err == nil {
			f = x
		}
	default:
		return 0
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return math.Round(f*100) / 100
}

// rawFloat 是不做两位小数舍入的 float 转换（用于积分展示与阈值比较）。
func rawFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case json.Number:
		f, _ := t.Float64()
		return f
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%g", &f); err == nil {
			return f
		}
	}
	return 0
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	case map[string]any:
		return len(t) > 0
	case []any:
		return len(t) > 0
	}
	return true
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// sha256Hex 返回十六进制摘要。
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// maskSecret 按当前规范mask_secret。
func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) <= 8 {
		if len(r) <= 2 {
			return strings.Repeat("…", len(r))
		}
		return string(r[:2]) + "…" + string(r[len(r)-2:])
	}
	return string(r[:6]) + "…" + string(r[len(r)-4:])
}

// decodeJWTExp 解出 JWT 的 exp（秒）；失败返回 0。
func decodeJWTExp(token string) float64 {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return 0
	}
	seg := parts[1]
	if pad := len(seg) % 4; pad != 0 {
		seg += strings.Repeat("=", 4-pad)
	}
	raw, err := base64.URLEncoding.DecodeString(seg)
	if err != nil {
		raw, err = base64.RawURLEncoding.DecodeString(strings.TrimRight(seg, "="))
		if err != nil {
			return 0
		}
	}
	var claims map[string]any
	if json.Unmarshal(raw, &claims) != nil {
		return 0
	}
	switch v := claims["exp"].(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case json.Number:
		f, _ := v.Float64()
		return f
	case string:
		var f float64
		if _, err := fmt.Sscanf(v, "%g", &f); err == nil {
			return f
		}
	}
	return 0
}

// normalizeExpiresAt 按当前规范normalize_expires_at。
func normalizeExpiresAt(value float64, accessToken string) float64 {
	if value > 1e12 {
		value /= 1000
	}
	if value <= 0 && accessToken != "" {
		if exp := decodeJWTExp(accessToken); exp > 0 {
			return exp
		}
	}
	return value
}

// formatISO 按当前规范format_iso_ts（本地时区 "2006-01-02 15:04"）。
func formatISO(ts float64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(int64(ts), 0).Local().Format("2006-01-02 15:04")
}

// formatRemaining 按当前规范format_remaining。
func formatRemaining(expiresAt, now float64) string {
	if expiresAt <= 0 {
		return "未知"
	}
	if expiresAt <= now {
		return "已过期"
	}
	remain := expiresAt - now
	if remain >= 86400 {
		d := int(remain / 86400)
		h := int((remain - float64(d)*86400) / 3600)
		return fmt.Sprintf("%dd %dh", d, h)
	}
	if remain >= 3600 {
		h := int(remain / 3600)
		m := int((remain - float64(h)*3600) / 60)
		return fmt.Sprintf("%dh %dm", h, m)
	}
	m := int(remain / 60)
	if m < 1 {
		m = 1
	}
	return fmt.Sprintf("%dm", m)
}

// todayStr 按当前规范today_str（本地日期）。
func todayStr() string { return time.Now().Format("2006-01-02") }

// safeUID 按当前规范safe_uid。
func safeUID(uid string) string {
	uid = strings.TrimSpace(uid)
	var b strings.Builder
	prevUnderscore := false
	for _, r := range uid {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if ok {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	out := strings.Trim(b.String(), "._-")
	out = truncateRunes(out, 80)
	if out == "" {
		return "unknown"
	}
	return out
}

// atomicWriteFile 以「同目录临时文件 + Sync + Rename」原子写盘。
func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	if d, derr := os.Open(dir); derr == nil { //nolint:gosec // G304: dir 是本次原子写临时文件所在目录（filepath.Dir(path)）
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// atomicWriteJSON 按当前规范atomic_write_json：indent=2、结尾换行、0600。
func atomicWriteJSON(path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicWriteFile(path, raw, 0o600)
}
