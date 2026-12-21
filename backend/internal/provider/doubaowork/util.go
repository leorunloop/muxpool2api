// Package doubaowork 是「豆包工作」通道的 Go 原生实现。
//
// 协议参考 github.com/yyydsz/doubao2api（MIT License）的 internal/doubao 与
// internal/server：把豆包网页端的 /chat/completion（工作模式 / agent_mode=1）
// 包装成 OpenAI / Anthropic 兼容接口。
//
// 本包只移植「账号池 + 对话协议」主链路：Cookie 凭证、号池并发/亲和/冷却、
// /chat/completion 请求体构造、SSE 状态机、额度查询与每日签到。
// 上游项目的 Python 管理面板、扫码登录、本机凭据读取与 /mcp（本机 Shell / 文件
// 执行）能力均不移植——muxpool2api 不需要也不应把本机执行能力暴露成 HTTP 接口。
//
// 磁盘布局：accounts/doubaowork/ 下每个账号一个 JSON 文件（cookie 字段用
// core.AtRestSeal 以本目录 .key 文件里的 32 字节密钥做 AES-256-GCM 静态加密），
// 与 muxpool2api 其它渠道一样由 accounts/ 目录统一承载。
package doubaowork

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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

// rawFloat 是不做舍入的 float 转换。
func rawFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case float32:
		return float64(t)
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
	case float64:
		return t != 0
	case int:
		return t != 0
	case string:
		return t != ""
	case []any:
		return len(t) > 0
	case map[string]any:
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

// shortHash 是上游 shortHash 的等价实现（取 sha256 前 12 位十六进制）。
func shortHash(s string) string {
	return sha256Hex(s)[:12]
}

func randomHex(n int) string {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n)
	}
	return hex.EncodeToString(b)[:n]
}

// percent 取 float 的一位小数字符串（对齐上游 percent 展示）。
func round1(f float64) float64 {
	if f != f { // NaN
		return 0
	}
	return float64(int64(f*10+0.5)) / 10
}

func clipHeadTail(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	if maxRunes < 80 {
		return string(rs[:maxRunes]) + "..."
	}
	head := (maxRunes * 6) / 10
	tail := maxRunes - head
	omitted := len(rs) - head - tail
	if omitted <= 0 {
		return s
	}
	return string(rs[:head]) + fmt.Sprintf("\n...[已省略 %d 字符]...\n", omitted) + string(rs[len(rs)-tail:])
}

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
	if d, derr := os.Open(dir); derr == nil { //nolint:gosec // G304: dir 是本次原子写临时文件所在目录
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
