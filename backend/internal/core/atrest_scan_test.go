package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"testing"
)

// atrestScanTestPayload 是一段固定的 32 字节密钥载荷（恰好 44 字符 base64），
// keyID 由 sha256(载荷字符串) 派生，与桌面客户端的判据完全一致。
var atrestScanTestPayload = base64.StdEncoding.EncodeToString([]byte(
	"atrust-scan-vector-0123456789abc")) // 32 字节 -> 44 字符，末尾恰好一个 '='

// atrestScanTestKeyID 返回载荷字符串的 keyID。
func atrestScanTestKeyID(t *testing.T) string {
	t.Helper()
	if len(atrestScanTestPayload) != 44 {
		t.Fatalf("测试载荷应为 44 字符，实际 %d: %q", len(atrestScanTestPayload), atrestScanTestPayload)
	}
	sum := sha256.Sum256([]byte(atrestScanTestPayload))
	return AtRestDeriveKeyID(sum[:])
}

// atrestScanTestUTF16 把 ASCII 字节按 UTF-16LE 展开（每个字节后补 0x00）。
func atrestScanTestUTF16(value []byte) []byte {
	out := make([]byte, 0, 2*len(value))
	for _, b := range value {
		out = append(out, b, 0)
	}
	return out
}

// atrestScanTestExpect 断言命中且派生密钥等于期望值。
func atrestScanTestExpect(t *testing.T, hits [][]byte, wantPayload string) {
	t.Helper()
	if len(hits) != 1 {
		t.Fatalf("应命中 1 个候选，实际 %d", len(hits))
	}
	want := sha256.Sum256([]byte(wantPayload))
	if !bytes.Equal(hits[0], want[:]) {
		t.Fatalf("命中密钥 = %x，期望 %x", hits[0], want)
	}
}

// TestAtRestScanLiteralUTF16 覆盖第 1 档的 UTF-16 排布。
//
// 修复前第 1 档在 UTF-16 载荷上必然落空：它拿 ASCII 的 44 连排规则去匹配
// 「字符 + 0x00」的 88 字节数据，永远找不到，只能退回更慢的逐窗口哈希。
// 这个用例钉住「UTF-16 字段名 + UTF-16 载荷」必须被第 1 档直接命中。
func TestAtRestScanLiteralUTF16(t *testing.T) {
	keyID := atrestScanTestKeyID(t)

	// 模拟 Electron V8 堆里的一小段：字段名与载荷都是 UTF-16LE，
	// 中间夹着 JSON 的 `":"`（同样 UTF-16）。
	payload := atrestScanTestUTF16([]byte(atrestScanTestPayload))
	colon := atrestScanTestUTF16([]byte(`":"`))
	data := bytes.Join([][]byte{
		{0xff, 0xfe, 0x00, 0x11}, // 前缀噪声
		atRestLiteralUTF16,
		colon,
		payload,
		{0x00, 0x00, 0xff, 0xff}, // 尾部噪声
	}, nil)

	// 先确认数据里确实存在 UTF-16 排布（否则用例会退化成假绿）。
	if !bytes.Contains(data, atRestLiteralUTF16) {
		t.Fatal("夹具里应包含 UTF-16 字段名")
	}
	if bytes.Contains(data, []byte("atRestSecretKey")) {
		t.Fatal("夹具不应包含 ASCII 字段名，否则测不到 UTF-16 分支")
	}

	atrestScanTestExpect(t, atRestScanLiteral(data, keyID), atrestScanTestPayload)
}

// TestAtRestScanLiteralASCII 确认第 1 档的 ASCII 分支没有被修复改坏。
func TestAtRestScanLiteralASCII(t *testing.T) {
	keyID := atrestScanTestKeyID(t)
	data := []byte(`{"atRestSecretKey":"` + atrestScanTestPayload + `","other":1}`)
	// ASCII 分支先跑，夹具里也不能混入 UTF-16 排布。
	if bytes.Contains(data, atRestLiteralUTF16) {
		t.Fatal("夹具不应包含 UTF-16 字段名")
	}
	atrestScanTestExpect(t, atRestScanLiteral(data, keyID), atrestScanTestPayload)
}

// TestAtRestScanLiteralRejectsWrongKey 确认第 1 档仍然要过 keyID 判据。
func TestAtRestScanLiteralRejectsWrongKey(t *testing.T) {
	// 载荷合法但 keyID 对不上：三种排布都不许返回候选。
	other := sha256.Sum256([]byte("some-other-payload-value-01234567"))
	wrongID := AtRestDeriveKeyID(other[:])

	ascii := []byte(`{"atRestSecretKey":"` + atrestScanTestPayload + `"}`)
	if hits := atRestScanLiteral(ascii, wrongID); len(hits) != 0 {
		t.Fatalf("ASCII 载荷在错 keyID 下不应命中: %x", hits)
	}

	utf16 := bytes.Join([][]byte{
		atRestLiteralUTF16,
		atrestScanTestUTF16([]byte(`":"`)),
		atrestScanTestUTF16([]byte(atrestScanTestPayload)),
	}, nil)
	if hits := atRestScanLiteral(utf16, wrongID); len(hits) != 0 {
		t.Fatalf("UTF-16 载荷在错 keyID 下不应命中: %x", hits)
	}
}

// TestAtRestScanLiteralWindowEdge 覆盖载荷恰好贴在观察窗口末尾的情况：
// UTF-16 载荷 88 字节，必须落在 atRestPayloadWindow 之内才能被第 1 档看到。
func TestAtRestScanLiteralWindowEdge(t *testing.T) {
	keyID := atrestScanTestKeyID(t)
	utf16Payload := atrestScanTestUTF16([]byte(atrestScanTestPayload))

	// 字段名之后垫 168 字节噪声：30 + 168 + 88 = 286 > 256，本该看不到；
	// 把噪声缩到 120 字节（30 + 120 + 88 = 238 <= 256）时必须命中。
	filler := bytes.Repeat([]byte{0x41, 0x00}, 60) // 120 字节 UTF-16 噪声

	inside := bytes.Join([][]byte{atRestLiteralUTF16, filler, utf16Payload}, nil)
	if got := len(inside); got != len(atRestLiteralUTF16)+120+88 {
		t.Fatalf("夹具长度 = %d", got)
	}
	atrestScanTestExpect(t, atRestScanLiteral(inside, keyID), atrestScanTestPayload)

	outside := bytes.Join([][]byte{
		atRestLiteralUTF16,
		bytes.Repeat([]byte{0x42, 0x00}, 100), // 200 字节噪声（UTF-16 'B'）
		{0x20, 0x00},                          // UTF-16 空格，打断与载荷的粘连
		utf16Payload,
	}, nil)
	if hits := atRestScanLiteral(outside, keyID); len(hits) != 0 {
		t.Fatalf("超出观察窗口的载荷不应被第 1 档命中: %x", hits)
	}
	// 但第 2 档（孤立 token 扫描）应当还能捞到它，保证不漏。
	atrestScanTestExpect(t, atRestScanSecrets(outside, keyID), atrestScanTestPayload)
}

// TestAtRestFindCanonical44UTF16 直接覆盖 UTF-16 载荷定位函数。
func TestAtRestFindCanonical44UTF16(t *testing.T) {
	payload := atrestScanTestUTF16([]byte(atrestScanTestPayload))
	prefix := []byte{0x01, 0x00, 0x02, 0x00}
	data := append(append([]byte(nil), prefix...), payload...)

	if got := atRestFindCanonical44UTF16(data); got != len(prefix) {
		t.Fatalf("UTF-16 载荷偏移 = %d，期望 %d", got, len(prefix))
	}
	// ASCII 排布的 44 连排里含奇数位置的 0x00，绝不能认成 UTF-16 载荷。
	if got := atRestFindCanonical44UTF16([]byte(atrestScanTestPayload)); got != -1 {
		t.Fatalf("ASCII 载荷不应被当成 UTF-16: %d", got)
	}
	// 只差最后一个字符的高位字节时也不该命中。
	broken := append([]byte(nil), payload...)
	broken[len(broken)-1] = 0xff
	if got := atRestFindCanonical44UTF16(broken); got != -1 {
		t.Fatalf("末尾高位字节非 0 不应命中: %d", got)
	}
	if got := atRestFindCanonical44UTF16([]byte{}); got != -1 {
		t.Fatalf("空数据应返回 -1: %d", got)
	}
}

// TestAtRestScanSecretsUTF16 覆盖第 2 档的 UTF-16 排布（孤立 token）。
func TestAtRestScanSecretsUTF16(t *testing.T) {
	keyID := atrestScanTestKeyID(t)
	data := bytes.Join([][]byte{
		{0x00, 0x01, 0x02, 0x03},
		atrestScanTestUTF16([]byte(atrestScanTestPayload)),
		{0x04, 0x00, 0x05},
	}, nil)
	atrestScanTestExpect(t, atRestScanSecrets(data, keyID), atrestScanTestPayload)
}
