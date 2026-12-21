// Package core 的 at-rest 解密支持：解析桌面客户端保存的 $wbEncrypted 信封，
// 以及用仅存于进程内存的密钥解出明文。
//
// 实现当前规范。加密算法是 AES-256-GCM（12 字节 nonce、
// 16 字节 tag）；AAD 把「用途 + 帧格式 + 套件 + keyId」都绑进去，所以同一份
// 密文换个用途就解不开。密钥永远不落盘、不进日志，导出里也不带。
package core

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

const (
	// AtRestSuite 是唯一支持的加密套件编号。
	AtRestSuite = 1
	// AtRestEnvelopeKey 是信封包装对象的魔法字段名。
	AtRestEnvelopeKey = "$wbEncrypted"

	atRestSymVersion = "sym-v1"
	atRestKeySize    = 32
	atRestNonceSize  = 12
	atRestTagSize    = 16

	atRestKeyblobFile = "keyblob"
)

// AtRestFraming 表示密文用途；不同用途用不同 AAD，互相不能串用。
type AtRestFraming string

// 用途常量必须与 Python 的 FRAME_* / FRAMING_* 常量逐一对应。
const (
	AtRestFrameFile   AtRestFraming = "file"
	AtRestFrameField  AtRestFraming = "field"
	AtRestFrameRecord AtRestFraming = "record"
	AtRestFrameStream AtRestFraming = "stream"
)

var atRestAADDomain = []byte("WB-AAD\x00")

// atRestFramingSpec 返回该用途的帧魔法与第 8 字节的用途码。
func atRestFramingSpec(framing AtRestFraming) (magic string, code byte, ok bool) {
	switch framing {
	case AtRestFrameFile:
		return "WBEF1", 1, true
	case AtRestFrameField:
		return "WBEV1", 2, true
	case AtRestFrameRecord:
		return "WBER1", 3, true
	case AtRestFrameStream:
		return "WBES1", 4, true
	default:
		return "", 0, false
	}
}

func atRestAppendLP(dst, value []byte) []byte {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(value))) //nolint:gosec // LP 长度来自内存中的切片，不可能超过 4 GiB；格式本身只可表示 uint32
	dst = append(dst, n[:]...)
	return append(dst, value...)
}

// AtRestAAD 构造附加认证数据：
//
//	"WB-AAD\x00" | 0x01 | LP(framingMagic) | LP("sym-v1") | u32be(suite) |
//	LP(keyId) | framingCode | 0x00 | 0x00
func AtRestAAD(keyID string, suite int, framing AtRestFraming) ([]byte, error) {
	magic, code, ok := atRestFramingSpec(framing)
	if !ok {
		return nil, fmt.Errorf("未知信封用途：%q", string(framing))
	}
	out := make([]byte, 0, 96)
	out = append(out, atRestAADDomain...)
	out = append(out, 0x01)
	out = atRestAppendLP(out, []byte(magic))
	out = atRestAppendLP(out, []byte(atRestSymVersion))
	if suite < 0 || uint64(suite) > uint64(^uint32(0)) {
		return nil, fmt.Errorf("suite 无效：%d", suite)
	}
	var suiteBytes [4]byte
	binary.BigEndian.PutUint32(suiteBytes[:], uint32(suite)) //nolint:gosec // 上一行已限制在 uint32 范围内
	out = append(out, suiteBytes[:]...)
	out = atRestAppendLP(out, []byte(keyID))
	out = append(out, code, 0x00, 0x00)
	return out, nil
}

// AtRestDeriveKeyID 返回密钥指纹：sha256(key) 的前 8 字节（16 位小写 hex）。
func AtRestDeriveKeyID(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:8])
}

// AtRestEnvelope 是解包后的信封字段。
type AtRestEnvelope struct {
	Suite      int
	KeyID      string
	Nonce      []byte
	AuthTag    []byte
	Ciphertext []byte
}

// AtRestIsEnvelopeValue 按当前规范现有实现：
// map 形式看是否有字符串 envelope；字符串形式看它是不是以 JSON 对象开头且
// 头部 64 字符内出现 $wbEncrypted。
func AtRestIsEnvelopeValue(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		_, has := v[AtRestEnvelopeKey]
		_, ok := v["envelope"].(string)
		return has && ok
	case map[string]string:
		_, has := v[AtRestEnvelopeKey]
		_, ok := v["envelope"]
		return has && ok
	case string:
		head := strings.TrimLeftFunc(v, unicode.IsSpace)
		if !strings.HasPrefix(head, "{") {
			return false
		}
		if len(head) > 64 {
			head = head[:64]
		}
		return strings.Contains(head, AtRestEnvelopeKey)
	default:
		return false
	}
}

// atRestB64Decode 为base64.b64decode(validate=False) 的宽松解码：
// 先丢掉字母表之外的字符（包括换行），再按标准字母表解码。
func atRestB64Decode(s string) ([]byte, error) {
	cleaned := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=' {
			cleaned = append(cleaned, c)
		}
	}
	return base64.StdEncoding.DecodeString(string(cleaned))
}

func atRestEnvelopeString(value any) string {
	switch v := value.(type) {
	case map[string]any:
		s, _ := v["envelope"].(string)
		return s
	case map[string]string:
		return v["envelope"]
	case string:
		return v
	case nil:
		return "None"
	default:
		return fmt.Sprint(v)
	}
}

func atRestSuiteNumber(v any) (int, error) {
	if v == nil {
		return AtRestSuite, nil
	}
	switch x := v.(type) {
	case float64:
		if x == 0 {
			return AtRestSuite, nil
		}
		return int(x), nil
	case int:
		if x == 0 {
			return AtRestSuite, nil
		}
		return x, nil
	case int64:
		if x == 0 {
			return AtRestSuite, nil
		}
		return int(x), nil
	case json.Number:
		if n, err := x.Int64(); err == nil {
			if n == 0 {
				return AtRestSuite, nil
			}
			return int(n), nil
		}
		return AtRestSuite, fmt.Errorf("suite 无效：%s", x)
	case string:
		if x == "" {
			return AtRestSuite, nil
		}
		n, err := strconv.Atoi(strings.TrimSpace(x))
		if err != nil {
			return 0, fmt.Errorf("suite 无效：%w", err)
		}
		return n, nil
	case bool:
		if !x {
			return AtRestSuite, nil
		}
		return 1, nil
	default:
		return 0, fmt.Errorf("suite 无效：%T", v)
	}
}

func atRestEnvelopeBytes(env map[string]any, field string) ([]byte, error) {
	value, ok := env[field]
	if !ok {
		return nil, fmt.Errorf("envelope 缺字段：%s", field)
	}
	s, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("envelope 字段 %s 不是字符串", field)
	}
	b, err := atRestB64Decode(s)
	if err != nil {
		return nil, fmt.Errorf("envelope 缺字段：%w", err)
	}
	return b, nil
}

// AtRestParseEnvelope 解码 $wbEncrypted 包装（或 JSON 信封字符串）。
func AtRestParseEnvelope(value any) (AtRestEnvelope, error) {
	var out AtRestEnvelope
	text := atRestEnvelopeString(value)
	blob, err := atRestB64Decode(text)
	if err != nil {
		return out, fmt.Errorf("envelope 不是 base64(JSON)：%w", err)
	}
	var env map[string]any
	if err := json.Unmarshal(blob, &env); err != nil {
		return out, fmt.Errorf("envelope 不是 base64(JSON)：%w", err)
	}
	suite, err := atRestSuiteNumber(env["suite"])
	if err != nil {
		return out, err
	}
	if suite != AtRestSuite {
		return out, fmt.Errorf("不支持的加密套件：%d", suite)
	}
	out.Suite = suite
	if keyID, ok := env["keyId"]; ok && keyID != nil {
		if s, ok := keyID.(string); ok {
			out.KeyID = s
		} else {
			out.KeyID = fmt.Sprint(keyID)
		}
	}
	if out.Nonce, err = atRestEnvelopeBytes(env, "nonce"); err != nil {
		return out, err
	}
	if out.AuthTag, err = atRestEnvelopeBytes(env, "authTag"); err != nil {
		return out, err
	}
	if out.Ciphertext, err = atRestEnvelopeBytes(env, "ciphertext"); err != nil {
		return out, err
	}
	return out, nil
}

// AtRestOpenEnvelope 验签并解密一个信封，返回明文字节。
// 任何认证失败（密钥不对、密文/标签/AAD 被改）都给同一条错误，不泄漏细节。
func AtRestOpenEnvelope(key []byte, value any, framing AtRestFraming) ([]byte, error) {
	if len(key) != atRestKeySize {
		return nil, fmt.Errorf("at-rest 密钥必须是 %d 字节（AES-256），得到 %d 字节", atRestKeySize, len(key))
	}
	env, err := AtRestParseEnvelope(value)
	if err != nil {
		return nil, err
	}
	want := AtRestDeriveKeyID(key)
	if env.KeyID != "" && env.KeyID != want {
		return nil, fmt.Errorf("envelope keyId %s 与当前密钥（%s）不匹配", env.KeyID, want)
	}
	if len(env.Nonce) != atRestNonceSize {
		return nil, fmt.Errorf("GCM nonce 长度必须是 %d 字节", atRestNonceSize)
	}
	if len(env.AuthTag) != atRestTagSize {
		return nil, errors.New("GCM 校验失败——密钥不对或信封被改动过")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	aadKey := env.KeyID
	if aadKey == "" {
		aadKey = want
	}
	aad, err := AtRestAAD(aadKey, env.Suite, framing)
	if err != nil {
		return nil, err
	}
	sealed := make([]byte, 0, len(env.Ciphertext)+len(env.AuthTag))
	sealed = append(sealed, env.Ciphertext...)
	sealed = append(sealed, env.AuthTag...)
	plain, err := gcm.Open(nil, env.Nonce, sealed, aad)
	if err != nil {
		return nil, errors.New("GCM 校验失败——密钥不对或信封被改动过")
	}
	return plain, nil
}

// AtRestDecryptField 按当前规范decrypt_field：nil/空串 → ""；非信封字符串
// 原样返回；其它非信封类型返回 ok=false；信封则解出 UTF-8 字符串。
func AtRestDecryptField(key []byte, value any) (string, bool, error) {
	switch v := value.(type) {
	case nil:
		return "", true, nil
	case string:
		if v == "" {
			return "", true, nil
		}
		if !AtRestIsEnvelopeValue(v) {
			return v, true, nil
		}
		plain, err := AtRestOpenEnvelope(key, v, AtRestFrameField)
		if err != nil {
			return "", false, err
		}
		return strings.ToValidUTF8(string(plain), "\uFFFD"), true, nil
	case map[string]any, map[string]string:
		if !AtRestIsEnvelopeValue(v) {
			return "", false, nil
		}
		plain, err := AtRestOpenEnvelope(key, v, AtRestFrameField)
		if err != nil {
			return "", false, err
		}
		return strings.ToValidUTF8(string(plain), "\uFFFD"), true, nil
	default:
		return "", false, nil
	}
}

// AtRestSeal 用随机 nonce 加密，返回 {"$wbEncrypted":1,"envelope":"..."}。
func AtRestSeal(key, plaintext []byte, framing AtRestFraming) (map[string]any, error) {
	nonce := make([]byte, atRestNonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("生成 nonce 失败：%w", err)
	}
	return AtRestSealWithNonce(key, plaintext, framing, "", nonce)
}

// AtRestSealWithNonce 用指定 nonce 加密；keyID 为空时按密钥派生。
func AtRestSealWithNonce(key, plaintext []byte, framing AtRestFraming, keyID string, nonce []byte) (map[string]any, error) {
	if len(key) != atRestKeySize {
		return nil, fmt.Errorf("at-rest 密钥必须是 %d 字节（AES-256），得到 %d 字节", atRestKeySize, len(key))
	}
	if len(nonce) != atRestNonceSize {
		return nil, fmt.Errorf("GCM nonce 长度必须是 %d 字节", atRestNonceSize)
	}
	if keyID == "" {
		keyID = AtRestDeriveKeyID(key)
	}
	aad, err := AtRestAAD(keyID, AtRestSuite, framing)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nil, nonce, plaintext, aad)
	body := sealed[:len(sealed)-atRestTagSize]
	tag := sealed[len(sealed)-atRestTagSize:]
	env := struct {
		Suite      int    `json:"suite"`
		KeyID      string `json:"keyId"`
		Nonce      string `json:"nonce"`
		AuthTag    string `json:"authTag"`
		Ciphertext string `json:"ciphertext"`
	}{
		Suite:      AtRestSuite,
		KeyID:      keyID,
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		AuthTag:    base64.StdEncoding.EncodeToString(tag),
		Ciphertext: base64.StdEncoding.EncodeToString(body),
	}
	blob, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		AtRestEnvelopeKey: AtRestSuite,
		"envelope":        base64.StdEncoding.EncodeToString(blob),
	}, nil
}

// ---------------------------------------------------------------------------
// keyblob：桌面客户端用 protector 包住主密钥的磁盘文件，只读，不写。
// ---------------------------------------------------------------------------

type atRestKeyblobSlot struct {
	Type           string `json:"type"`
	ProtectorKeyID string `json:"protectorKeyId"`
	Wrapped        any    `json:"wrapped"`
}

type atRestKeyblob struct {
	Version int                 `json:"version"`
	KeyID   string              `json:"keyId"`
	Slots   []atRestKeyblobSlot `json:"slots"`
}

var atRestConfigNames = []string{".workbuddy-ai", ".workbuddy"}

func atRestHomeDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	return os.Getenv("HOME")
}

func atRestExpandUser(path string) string {
	if path == "~" {
		return atRestHomeDir()
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, "~\\") {
		return filepath.Join(atRestHomeDir(), path[2:])
	}
	return path
}

// atRestRealPath 对齐 os.path.realpath：即使末级路径不存在，也把已经存在的
// 上级目录解析掉，再拼回不存在的部分。
func atRestRealPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
	}
	return abs
}

func atRestConfigDir() string {
	for _, envName := range []string{"WORKBUDDY_CONFIG_DIR", "CODEBUDDY_CONFIG_DIR"} {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return atRestRealPath(atRestExpandUser(v))
		}
	}
	home := atRestHomeDir()
	for _, name := range atRestConfigNames {
		candidate := filepath.Join(home, name)
		if st, err := os.Stat(filepath.Join(candidate, atRestKeyblobFile)); err == nil && st.Mode().IsRegular() {
			return atRestRealPath(candidate)
		}
	}
	return atRestRealPath(filepath.Join(home, atRestConfigNames[0]))
}

// atRestSafePath 把硬编码的文件名钉死在 root 里：拒绝 ".." 段、空名字，以及
// 通过符号链接（或原名）最终落到 root 之外的路径。
func atRestSafePath(root, name string) (string, error) {
	raw := strings.ReplaceAll(name, "\\", "/")
	for _, segment := range strings.Split(raw, "/") {
		if segment == ".." {
			return "", fmt.Errorf("非法文件名：%q", name)
		}
	}
	leaf := raw
	if idx := strings.LastIndex(raw, "/"); idx >= 0 {
		leaf = raw[idx+1:]
	}
	if leaf == "" || leaf == "." || leaf == ".." {
		return "", fmt.Errorf("非法文件名：%q", name)
	}
	rootReal := atRestRealPath(root)
	joined := filepath.Join(rootReal, leaf)
	resolved := atRestRealPath(joined)
	if filepath.Dir(resolved) != rootReal {
		return "", fmt.Errorf("路径越界：%s 不在 %s 内", resolved, rootReal)
	}
	return resolved, nil
}

func atRestKeyblobPath() (string, error) {
	return atRestSafePath(atRestConfigDir(), atRestKeyblobFile)
}

// KeyblobPath 暴露 keyblob 的绝对路径（只读信息，给状态页展示）。
func KeyblobPath() (string, error) { return atRestKeyblobPath() }

func atRestLoadKeyblob() (*atRestKeyblob, error) {
	path, err := atRestKeyblobPath()
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("keyblob 不存在：%s（桌面客户端没装或没登录过？）", path)
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: path 由 atRestSafePath 固定在配置目录内
	if err != nil {
		return nil, fmt.Errorf("keyblob 读取失败：%w", err)
	}
	var blob atRestKeyblob
	if err := json.Unmarshal(data, &blob); err != nil {
		return nil, fmt.Errorf("keyblob 读取失败：%w", err)
	}
	return &blob, nil
}

func atRestReadKeyID() (string, error) {
	blob, err := atRestLoadKeyblob()
	if err != nil {
		return "", err
	}
	for _, slot := range blob.Slots {
		if slot.Type == "static-v1" && slot.ProtectorKeyID != "" {
			return strings.ToLower(slot.ProtectorKeyID), nil
		}
	}
	path, _ := atRestKeyblobPath()
	return "", fmt.Errorf("keyblob 里没有带 protectorKeyId 的 static-v1 槽（%s）", path)
}

// atRestUnwrapKeyblob 用 protector 解开 keyblob 里的主密钥；这是进入内存缓存
// 之前、以及每次使用缓存密钥之前的自检。
func atRestUnwrapKeyblob(protector []byte) ([]byte, error) {
	blob, err := atRestLoadKeyblob()
	if err != nil {
		return nil, err
	}
	keyID := AtRestDeriveKeyID(protector)
	for _, slot := range blob.Slots {
		if slot.Type != "static-v1" || slot.Wrapped == nil {
			continue
		}
		if strings.ToLower(slot.ProtectorKeyID) != keyID {
			return nil, errors.New("密钥与 keyblob 的 protectorKeyId 不匹配")
		}
		master, err := AtRestOpenEnvelope(protector, slot.Wrapped, AtRestFrameFile)
		if err != nil {
			return nil, err
		}
		if len(master) != atRestKeySize {
			return nil, errors.New("keyblob 解出的主密钥校验失败")
		}
		if AtRestDeriveKeyID(master) != strings.ToLower(blob.KeyID) {
			return nil, errors.New("keyblob 解出的主密钥校验失败")
		}
		return append([]byte(nil), master...), nil
	}
	return nil, errors.New("keyblob 里没有可用的 static-v1 槽")
}

// ---------------------------------------------------------------------------
// 进程内密钥缓存（唯一的密钥存放处）
// ---------------------------------------------------------------------------

var atRestCache = struct {
	sync.Mutex
	key    []byte
	source string
}{}

func atRestRememberKey(key []byte, source string) {
	atRestCache.Lock()
	defer atRestCache.Unlock()
	atRestCache.key = append([]byte(nil), key...)
	atRestCache.source = source
}

func atRestForgetCached() {
	atRestCache.Lock()
	defer atRestCache.Unlock()
	atRestCache.key = nil
	atRestCache.source = ""
}

// CachedKey 返回当前缓存的 at-rest 主密钥；每次取用都重新过一遍 keyblob
// 自检，客户端换钥后缓存会立刻失效。没有密钥或自检失败返回 nil。
func CachedKey() []byte {
	atRestCache.Lock()
	key := append([]byte(nil), atRestCache.key...)
	atRestCache.Unlock()
	if len(key) == 0 {
		return nil
	}
	if _, err := atRestUnwrapKeyblob(key); err != nil {
		atRestCache.Lock()
		if bytes.Equal(atRestCache.key, key) {
			atRestCache.key = nil
			atRestCache.source = ""
		}
		atRestCache.Unlock()
		return nil
	}
	return key
}

func atRestParseKeyText(text string) ([]byte, error) {
	s := strings.TrimSpace(text)
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		s = s[2:]
	}
	if len(s) == 64 {
		if key, err := hex.DecodeString(s); err == nil {
			return key, nil
		}
	}
	if len(s) == 44 && strings.HasSuffix(s, "=") {
		if _, err := base64.StdEncoding.DecodeString(s); err != nil {
			return nil, fmt.Errorf("base64 解码失败：%w", err)
		}
		// 与 Python 的载荷档一致：对 base64 字符串本身做 sha256，不是它解出的字节。
		sum := sha256.Sum256([]byte(s))
		return sum[:], nil
	}
	return nil, errors.New("认不出密钥格式：需要 64 位 hex 保护密钥，或 44 字符 base64 的 atRestSecretKey")
}

// AdoptKey 接受手动导入的密钥文本（64 位 hex，或 44 字符 base64 的
// atRestSecretKey），必须先通过 keyblob 自检才会进入内存缓存。
func AdoptKey(text string) ([]byte, error) {
	key, err := atRestParseKeyText(text)
	if err != nil {
		return nil, err
	}
	if _, err := atRestUnwrapKeyblob(key); err != nil {
		return nil, err
	}
	atRestRememberKey(key, "manual")
	return append([]byte(nil), key...), nil
}

// ForgetKey 清空内存缓存，返回此前是否缓存着密钥。
func ForgetKey() bool {
	atRestCache.Lock()
	had := len(atRestCache.key) > 0
	atRestCache.key = nil
	atRestCache.source = ""
	atRestCache.Unlock()
	return had
}

// AtRestStatus 是给状态面板的只读描述；绝不含密钥字节。
type AtRestStatus struct {
	Platform      string `json:"platform"`
	HuntSupported bool   `json:"huntSupported"`
	HuntHint      string `json:"huntHint,omitempty"`
	Keyblob       string `json:"keyblob"`
	KeyblobFound  bool   `json:"keyblobFound"`
	KeyID         string `json:"keyId"`
	KeyCached     bool   `json:"keyCached"`
	KeySource     string `json:"keySource,omitempty"`
	Error         string `json:"error,omitempty"`
}

func atRestPlatform() string {
	if runtime.GOOS == "windows" {
		return "windows"
	}
	return runtime.GOOS
}

// Status 只读：不触发进程内存回收，也不会修改缓存。
func Status() AtRestStatus {
	info := AtRestStatus{
		Platform:      atRestPlatform(),
		HuntSupported: HuntSupported(),
		Keyblob:       "",
		KeyID:         "",
	}
	if !info.HuntSupported {
		info.HuntHint = HuntHint()
	}
	if path, err := atRestKeyblobPath(); err != nil {
		info.Error = err.Error()
	} else {
		info.Keyblob = path
		if st, statErr := os.Stat(path); statErr == nil && st.Mode().IsRegular() {
			info.KeyblobFound = true
		}
	}
	if id, err := atRestReadKeyID(); err != nil {
		if info.Error == "" {
			info.Error = err.Error()
		}
	} else {
		info.KeyID = id
	}
	if CachedKey() != nil {
		info.KeyCached = true
		atRestCache.Lock()
		info.KeySource = atRestCache.source
		atRestCache.Unlock()
	}
	return info
}

// RecoverKey 取回内存密钥；force 为 false 时先用缓存。平台相关实现见
// atrest_windows.go / atrest_other.go。
func RecoverKey(force bool) ([]byte, error) {
	if !force {
		if key := CachedKey(); key != nil {
			return key, nil
		}
	}
	keyText, err := HuntKey("")
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimSpace(keyText))
	if err != nil || len(key) != atRestKeySize {
		return nil, errors.New("回收到的密钥格式异常")
	}
	if _, err := atRestUnwrapKeyblob(key); err != nil {
		return nil, err
	}
	atRestRememberKey(key, "hunt")
	return append([]byte(nil), key...), nil
}

// ---------------------------------------------------------------------------
// 共享的纯逻辑：进程父子关系判断（平台相关的取进程列表在 windows 文件里）
// ---------------------------------------------------------------------------

type atRestProcess struct {
	PID       uint32
	ParentPID uint32
	Name      string
}

var atRestDesktopExeNames = []string{"workbuddy.exe", "workbuddyai.exe"}

// atRestDesktopMainPIDs 从进程表里挑出桌面客户端主进程：匹配 exe 名，且其
// 父进程不也是匹配 exe 的进程（排除渲染/GPU 等子进程）。
func atRestDesktopMainPIDs(procs []atRestProcess, exeNames []string) []uint32 {
	wanted := make(map[string]bool, len(exeNames))
	for _, name := range exeNames {
		wanted[strings.ToLower(strings.TrimSpace(name))] = true
	}
	var matched []atRestProcess
	matchSet := make(map[uint32]bool)
	for _, proc := range procs {
		if wanted[strings.ToLower(strings.TrimSpace(proc.Name))] {
			matched = append(matched, proc)
			matchSet[proc.PID] = true
		}
	}
	out := make([]uint32, 0, len(matched))
	for _, proc := range matched {
		if !matchSet[proc.ParentPID] {
			out = append(out, proc.PID)
		}
	}
	return out
}
