package core

// 进程内存扫描用的纯字节查找：从 atrest_windows.go 拆出来，是为了让
// UTF-16 排布这些纯字节逻辑在**所有平台**都能被单测覆盖（Windows 专属的
// OpenProcess / VirtualQueryEx 那部分仍留在 atrest_windows.go）。
//
// 扫描分三档、命中即止，与 Python 现有实现 的 hunt_key 一致：
//  1. literal：字段名 atRestSecretKey 之后的 base64 载荷，密钥 = sha256(载荷)；
//  2. secret：孤立的 44 字符规范 base64 token（ASCII 与 UTF-16 两种排布）；
//  3. window：按窗口哈希兜底（在 atrest_windows.go）。
// 三档的候选都要过 keyID 判据、再由 unwrap_keyblob 复核，所以快档不会引入误判。

import (
	"bytes"
	"crypto/sha256"
)

// atRestPayloadWindow 是字段名之后向前观察的字节数。
//
// Python 取 128 字节；UTF-16 排布下字段名本身占 30 字节，JSON 的 `":"` 再占
// 6 字节，44 字符载荷占 88 字节，合计 124 字节——刚好卡在 128 的边上。这里
// 放宽到 256 字节，给「字段名与载荷之间还有空白/转义」的客户端版本留余量。
const atRestPayloadWindow = 256

// atRestLiteralUTF16 是 "atRestSecretKey" 的 UTF-16LE 排布（每个 ASCII 字符后
// 跟一个 0x00）。Electron 的 JS 字符串在内存里就是这样存的。
var atRestLiteralUTF16 = []byte{
	'a', 0, 't', 0, 'R', 0, 'e', 0, 's', 0, 't', 0, 'S', 0, 'e', 0, 'c', 0,
	'r', 0, 'e', 0, 't', 0, 'K', 0, 'e', 0, 'y', 0,
}

// atRestIsB64Char 报告 c 是否属于 base64 标准字母表。
func atRestIsB64Char(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
		(c >= '0' && c <= '9') || c == '+' || c == '/'
}

// atRestFindCanonical44 找第一个 ASCII 排布的 44 字符规范 base64 token
// （43 个字母表字符 + '='）。
func atRestFindCanonical44(data []byte) int {
	for i := 0; i+44 <= len(data); i++ {
		if data[i+43] != '=' {
			continue
		}
		ok := true
		for j := 0; j < 43; j++ {
			if !atRestIsB64Char(data[i+j]) {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

// atRestFindCanonical44UTF16 找第一个 UTF-16LE 排布的 44 字符规范 base64 token：
// 88 字节，每个字母表字符后跟 0x00，末尾是 '='、0x00。返回载荷首字节的偏移。
func atRestFindCanonical44UTF16(data []byte) int {
	const span = 88
	if len(data) < span {
		return -1
	}
	for i := 0; i+span <= len(data); i++ {
		// chunk 长度固定为 88，下面的下标都在范围内；用子切片可让越界检查
		// 与可读性都清晰（gosec 也不会误报 G602）。
		chunk := data[i : i+span]
		if chunk[1] != 0 { //nolint:gosec // chunk 长度恒为 88，[1] 必在界内
			continue
		}
		ok := true
		for j := 0; j < 43; j++ {
			hi := 2 * j
			if !atRestIsB64Char(chunk[hi]) || chunk[hi+1] != 0 {
				ok = false
				break
			}
		}
		if ok && chunk[86] == '=' && chunk[87] == 0 { //nolint:gosec // chunk 长度恒为 88
			return i
		}
	}
	return -1
}

// atRestLiteralPayload 从字段名之后的窗口里取出 44 字符载荷。
//
// utf16 为真时必须按「字符 + 0x00」的 88 字节排布匹配，取出来后逐个还原成
// ASCII 字节；此前这里直接在 UTF-16 数据上找 ASCII 的 44 连排，永远匹配不上，
// 于是第 1 档在 UTF-16 载荷上必然落空、只能退回更慢的逐窗口哈希。
func atRestLiteralPayload(window []byte, utf16 bool) ([]byte, bool) {
	if !utf16 {
		pos := atRestFindCanonical44(window)
		if pos < 0 {
			return nil, false
		}
		return window[pos : pos+44], true
	}
	pos := atRestFindCanonical44UTF16(window)
	if pos < 0 {
		return nil, false
	}
	cand := make([]byte, 44)
	for j := 0; j < 44; j++ {
		cand[j] = window[pos+2*j]
	}
	return cand, true
}

// atRestScanLiteral 是第 1 档：在 atRestSecretKey 字段名之后找 base64 载荷，
// 密钥 = sha256(载荷字符串)。ASCII 与 UTF-16 两种排布都覆盖，命中即返回。
func atRestScanLiteral(data []byte, keyID string) [][]byte {
	literals := []struct {
		pattern []byte
		utf16   bool
	}{
		{[]byte("atRestSecretKey"), false},
		{atRestLiteralUTF16, true},
	}
	for _, literal := range literals {
		from := 0
		for from <= len(data)-len(literal.pattern) {
			rel := bytes.Index(data[from:], literal.pattern)
			if rel < 0 {
				break
			}
			idx := from + rel
			window := data[idx:]
			if len(window) > atRestPayloadWindow {
				window = window[:atRestPayloadWindow]
			}
			if cand, ok := atRestLiteralPayload(window, literal.utf16); ok {
				sum := sha256.Sum256(cand)
				if AtRestDeriveKeyID(sum[:]) == keyID {
					return [][]byte{append([]byte(nil), sum[:]...)}
				}
			}
			from = idx + 1
		}
	}
	return nil
}

// atRestSecretASCIIAt 报告 data[i:] 是否是一个前后都不粘 base64 字符的 44 字符 token。
func atRestSecretASCIIAt(data []byte, i int) bool {
	if i+44 > len(data) {
		return false
	}
	if i > 0 && atRestIsB64Char(data[i-1]) {
		return false
	}
	for j := 0; j < 43; j++ {
		if !atRestIsB64Char(data[i+j]) {
			return false
		}
	}
	if data[i+43] != '=' {
		return false
	}
	if i+44 < len(data) && (atRestIsB64Char(data[i+44]) || data[i+44] == '=') {
		return false
	}
	return true
}

// atRestSecretUTF16At 报告 data[i:] 是否是 UTF-16LE 排布、前后都不粘字符的 44 字符 token。
func atRestSecretUTF16At(data []byte, i int) bool {
	if i+88 > len(data) {
		return false
	}
	if i >= 2 && atRestIsB64Char(data[i-2]) && data[i-1] == 0 {
		return false
	}
	for j := 0; j < 43; j++ {
		if !atRestIsB64Char(data[i+2*j]) || data[i+2*j+1] != 0 {
			return false
		}
	}
	if data[i+86] != '=' || data[i+87] != 0 {
		return false
	}
	if i+89 < len(data) && (atRestIsB64Char(data[i+88]) || data[i+88] == '=') && data[i+89] == 0 {
		return false
	}
	return true
}

// atRestScanSecrets 是第 2 档：找孤立的 44 字符 base64 token，ASCII 与 UTF-16
// 两种排布都找；候选还是要过 keyID 判据，再交给 unwrap_keyblob 复核。
func atRestScanSecrets(data []byte, keyID string) [][]byte {
	for i := 0; i+44 <= len(data); i++ {
		if !atRestSecretASCIIAt(data, i) {
			continue
		}
		sum := sha256.Sum256(data[i : i+44])
		if AtRestDeriveKeyID(sum[:]) == keyID {
			return [][]byte{append([]byte(nil), sum[:]...)}
		}
	}
	for i := 0; i+88 <= len(data); i++ {
		if !atRestSecretUTF16At(data, i) {
			continue
		}
		cand := make([]byte, 44)
		for j := 0; j < 44; j++ {
			cand[j] = data[i+2*j]
		}
		sum := sha256.Sum256(cand)
		if AtRestDeriveKeyID(sum[:]) == keyID {
			return [][]byte{append([]byte(nil), sum[:]...)}
		}
	}
	return nil
}
