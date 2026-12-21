// Package core 承载按当前规范共享磁盘状态的核心能力：
// 面板设置（accounts/settings.json）、日志环形缓冲与面板会话令牌。
//
// 本包只依赖标准库与 golang.org/x/crypto/pbkdf2：设置文件的读写必须与
// 当前版本 现有实现 逐字段互通，因此这里不引入任何框架。
package core

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/pbkdf2"
)

// 面板口令相关常量，全部对齐 现有实现。
const (
	// DefaultPanelPassword 是面板初始口令。
	DefaultPanelPassword = "admin"
	// PBKDF2Rounds 是默认迭代轮数。
	PBKDF2Rounds = 120000
	// PBKDF2KeyLen 是摘要字节数（SHA-256 输出 32 字节）。
	PBKDF2KeyLen = sha256.Size
	// PanelSaltBytes 是随机盐字节数，hex 编码后为 32 个字符。
	PanelSaltBytes = 16
	// MinPanelPasswordLen 是修改口令时的最小长度。
	MinPanelPasswordLen = 4

	settingsFileName = "settings.json"
)

// settings.json 中的键名，按当前规范保持一致。
const (
	// KeyPanelPasswordHash 是口令摘要（hex）键。
	KeyPanelPasswordHash = "panel_password_hash"
	// KeyPanelPasswordSalt 是盐（hex）键。
	KeyPanelPasswordSalt = "panel_password_salt"
	// KeyPanelPasswordRounds 是迭代轮数键。
	KeyPanelPasswordRounds = "panel_password_rounds"
	// KeyPanelPasswordDefault 标记当前口令是否仍是默认口令。
	KeyPanelPasswordDefault = "panel_password_default"
	// KeyAPIKey 是面板写入的 API Key。
	KeyAPIKey = "api_key"
	// KeyAPIKeyID 是单 Key 模式下这把 Key 的标识。
	KeyAPIKeyID = "api_key_id"
	// KeyAPIKeySet 标记 API Key 是否由面板设置。
	KeyAPIKeySet = "api_key_set"
	// KeyAPIKeys 是多 Key 列表。
	KeyAPIKeys = "api_keys"
	// KeyDeletedAPIKeys 是已删除 Key 列表。
	KeyDeletedAPIKeys = "deleted_api_keys"
)

// ErrCrypto 表示当前环境无法完成 PBKDF2 计算。
var ErrCrypto = errors.New("pbkdf2 不可用")

// Settings 是 accounts/settings.json 的读写句柄。
//
// 所有读取都重新落盘读一次，写入走
// 「同目录临时文件 → Sync → Rename」的原子替换，保证两个实现可以交替运行。
type Settings struct {
	path string
	mu   sync.Mutex
}

// SettingsPath 返回账号目录下的设置文件路径。
func SettingsPath(accountsDir string) string {
	return filepath.Join(accountsDir, settingsFileName)
}

// OpenSettings 返回指向 accountsDir/settings.json 的句柄（不立即读取）。
func OpenSettings(accountsDir string) *Settings {
	return &Settings{path: SettingsPath(accountsDir)}
}

// Path 返回设置文件绝对或相对路径。
func (s *Settings) Path() string { return s.path }

// Load 读取顶层键值。文件缺失或内容损坏时返回空表，按当前规范一致。
func (s *Settings) Load() (map[string]json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *Settings) loadLocked() (map[string]json.RawMessage, error) {
	raw := map[string]json.RawMessage{}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return raw, nil
		}
		return nil, fmt.Errorf("读取设置文件失败 %s: %w", s.path, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return raw, nil
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		// 坏文件按空表处理：按默认策略宁可从默认值继续，也不让面板崩掉。
		return map[string]json.RawMessage{}, nil
	}
	return raw, nil
}

// Save 原子写回整份设置。
func (s *Settings) Save(data map[string]json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化设置失败: %w", err)
	}
	return s.writeLocked(append(body, '\n'))
}

// Merge 把面板提交的补丁深度合并进现有设置，未提交的键原样保留。
func (s *Settings) Merge(patch map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	current, err := s.loadLocked()
	if err != nil {
		return err
	}
	base, err := decodeObjectBytes(current)
	if err != nil {
		return err
	}
	merged, ok := mergeDeep(base, patch).(map[string]any)
	if !ok {
		return errors.New("设置补丁必须是 JSON 对象")
	}
	body, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化设置失败: %w", err)
	}
	return s.writeLocked(append(body, '\n'))
}

// writeLocked 以原子替换方式写入设置文件。
func (s *Settings) writeLocked(body []byte) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("创建设置目录失败 %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, settingsFileName+".tmp*")
	if err != nil {
		return fmt.Errorf("创建设置临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(body); err != nil {
		cleanup()
		return fmt.Errorf("写设置临时文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("同步设置临时文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("关闭设置临时文件失败: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("设置文件权限失败: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("替换设置文件失败: %w", err)
	}
	return nil
}

// PanelPasswordIsDefault 报告当前是否仍在使用默认口令。
func (s *Settings) PanelPasswordIsDefault() bool {
	data, err := s.Load()
	if err != nil {
		return true
	}
	if RawString(data, KeyPanelPasswordHash) == "" {
		return true
	}
	return RawBool(data, KeyPanelPasswordDefault)
}

// VerifyPanelPassword 校验口令，语义按当前规范 verify_panel_password 一致。
func (s *Settings) VerifyPanelPassword(password string) (bool, error) {
	data, err := s.Load()
	if err != nil {
		return false, err
	}
	stored := RawString(data, KeyPanelPasswordHash)
	if stored == "" {
		return password == DefaultPanelPassword, nil
	}
	if RawBool(data, KeyPanelPasswordDefault) {
		return password == DefaultPanelPassword, nil
	}
	salt := RawString(data, KeyPanelPasswordSalt)
	if salt == "" {
		return false, nil
	}
	rounds := RawInt(data, KeyPanelPasswordRounds, PBKDF2Rounds)
	given, err := DigestPanelPassword(password, salt, rounds)
	if err != nil {
		// 盐不合法时 当前版本抛 ValueError 并视为校验失败。
		return false, nil
	}
	return subtle.ConstantTimeCompare([]byte(given), []byte(stored)) == 1, nil
}

// SetPanelPassword 写入新口令；设为默认口令时清空盐与摘要。
func (s *Settings) SetPanelPassword(password string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := s.loadLocked()
	if err != nil {
		return err
	}
	if password == DefaultPanelPassword {
		delete(data, KeyPanelPasswordSalt)
		delete(data, KeyPanelPasswordRounds)
		if err := setRaw(data, KeyPanelPasswordHash, ""); err != nil {
			return err
		}
		if err := setRaw(data, KeyPanelPasswordDefault, true); err != nil {
			return err
		}
	} else {
		salt, err := randomHex(PanelSaltBytes)
		if err != nil {
			return err
		}
		digest, err := DigestPanelPassword(password, salt, PBKDF2Rounds)
		if err != nil {
			return err
		}
		if err := setRaw(data, KeyPanelPasswordSalt, salt); err != nil {
			return err
		}
		if err := setRaw(data, KeyPanelPasswordRounds, PBKDF2Rounds); err != nil {
			return err
		}
		if err := setRaw(data, KeyPanelPasswordHash, digest); err != nil {
			return err
		}
		if err := setRaw(data, KeyPanelPasswordDefault, false); err != nil {
			return err
		}
	}
	body, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化设置失败: %w", err)
	}
	return s.writeLocked(append(body, '\n'))
}

// DigestPanelPassword 实现 _digest：PBKDF2-HMAC-SHA256 取 hex。
func DigestPanelPassword(password, saltHex string, rounds int) (string, error) {
	salt, err := hex.DecodeString(saltHex)
	if err != nil {
		return "", fmt.Errorf("口令盐不是合法十六进制: %w", err)
	}
	if rounds <= 0 {
		rounds = PBKDF2Rounds
	}
	key := pbkdf2.Key([]byte(password), salt, rounds, PBKDF2KeyLen, sha256.New)
	return hex.EncodeToString(key), nil
}

// APIKeySet 报告面板是否已写入 API Key。
func (s *Settings) APIKeySet() bool {
	data, err := s.Load()
	if err != nil {
		return false
	}
	return RawBool(data, KeyAPIKeySet)
}

// APIKey 返回面板写入的 API Key 明文（可能为空）。
func (s *Settings) APIKey() string {
	data, err := s.Load()
	if err != nil {
		return ""
	}
	return RawString(data, KeyAPIKey)
}

// RawString 读取字符串键，缺失或类型不符时返回空串。
func RawString(data map[string]json.RawMessage, key string) string {
	raw, ok := data[key]
	if !ok {
		return ""
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return ""
	}
	return out
}

// RawBool 读取布尔键，缺失或类型不符时返回 false。
func RawBool(data map[string]json.RawMessage, key string) bool {
	raw, ok := data[key]
	if !ok {
		return false
	}
	var out bool
	if err := json.Unmarshal(raw, &out); err != nil {
		return false
	}
	return out
}

// RawInt 读取整数键，缺失或类型不符时返回 fallback。
func RawInt(data map[string]json.RawMessage, key string, fallback int) int {
	raw, ok := data[key]
	if !ok {
		return fallback
	}
	var out int
	if err := json.Unmarshal(raw, &out); err != nil {
		return fallback
	}
	if out <= 0 {
		return fallback
	}
	return out
}

// RawArray 读取数组键，缺失或类型不符时返回 nil。
func RawArray(data map[string]json.RawMessage, key string) []json.RawMessage {
	raw, ok := data[key]
	if !ok {
		return nil
	}
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

// RawObject 解码一个 JSON 对象键，失败时返回 nil。
func RawObject(raw json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

// MaskSecret 按面板规则掩码：长度超过 8 时保留首尾 4 位。
func MaskSecret(secret string) string {
	if secret == "" {
		return ""
	}
	runes := []rune(secret)
	if len(runes) > 8 {
		return string(runes[:4]) + "******" + string(runes[len(runes)-4:])
	}
	return strings.Repeat("*", len(runes))
}

// setRaw 把一个值写入 RawMessage 表。
func setRaw(data map[string]json.RawMessage, key string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("序列化设置项 %s 失败: %w", key, err)
	}
	data[key] = encoded
	return nil
}

// randomHex 生成 n 字节随机数的 hex 串。
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成随机盐失败: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// decodeObjectBytes 把顶层 RawMessage 表解码成便于深合并的 any 表。
func decodeObjectBytes(data map[string]json.RawMessage) (map[string]any, error) {
	body, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("序列化设置失败: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	out := map[string]any{}
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("解析设置失败: %w", err)
	}
	return out, nil
}

// mergeDeep 深度合并 patch 到 base：对象逐键递归，其它类型整体覆盖。
func mergeDeep(base, patch any) any {
	baseMap, baseOK := base.(map[string]any)
	patchMap, patchOK := patch.(map[string]any)
	if !baseOK || !patchOK {
		return patch
	}
	for key, value := range patchMap {
		if existing, ok := baseMap[key]; ok {
			baseMap[key] = mergeDeep(existing, value)
			continue
		}
		baseMap[key] = value
	}
	return baseMap
}
