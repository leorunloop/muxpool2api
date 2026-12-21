//go:build windows

package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows 侧从桌面客户端（Electron）主进程内存里只读找回 at-rest 保护密钥。
// 实现现有实现 的 _main_pids / _private_regions /
// _scan_regions / hunt_key：OpenProcess(PROCESS_VM_READ) + VirtualQueryEx +
// ReadProcessMemory，从不写目标进程。
const (
	atRestChunk     = 4 << 20
	atRestOverlap   = 31
	atRestMemPrivat = 0x20000

	atRestReadableMask = windows.PAGE_READONLY | windows.PAGE_READWRITE |
		windows.PAGE_WRITECOPY | windows.PAGE_EXECUTE_READ |
		windows.PAGE_EXECUTE_READWRITE | windows.PAGE_EXECUTE_WRITECOPY
)

const (
	atRestModeLiteral = iota
	atRestModeSecret
	atRestModeWindow
)

// HuntSupported 为 true：Windows 上可以从进程内存回收密钥。
func HuntSupported() bool { return true }

// HuntHint 在支持回收的平台上为空。
func HuntHint() string { return "" }

type atRestRegion struct {
	base uintptr
	size uintptr
}

func atRestListProcesses() ([]atRestProcess, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("CreateToolhelp32Snapshot 失败：%v", err)
	}
	defer windows.CloseHandle(snapshot) //nolint:errcheck // 只读快照，关闭失败无补救

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	out := make([]atRestProcess, 0, 128)
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return out, nil
	}
	for {
		out = append(out, atRestProcess{
			PID:       entry.ProcessID,
			ParentPID: entry.ParentProcessID,
			Name:      windows.UTF16ToString(entry.ExeFile[:]),
		})
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			break
		}
	}
	return out, nil
}

func atRestPrivateRegions(handle windows.Handle) []atRestRegion {
	regions := make([]atRestRegion, 0, 64)
	addr := uintptr(0)
	var mbi windows.MemoryBasicInformation
	for addr < 0x7FFFFFFFFFFF {
		if err := windows.VirtualQueryEx(handle, addr, &mbi, unsafe.Sizeof(mbi)); err != nil {
			break
		}
		base, size := mbi.BaseAddress, mbi.RegionSize
		if mbi.State == windows.MEM_COMMIT && mbi.Protect&windows.PAGE_GUARD == 0 &&
			mbi.Protect&atRestReadableMask != 0 && mbi.Type == atRestMemPrivat {
			regions = append(regions, atRestRegion{base: base, size: size})
		}
		next := base + size
		if next <= addr {
			break
		}
		addr = next
	}
	return regions
}

// atRestScanWindow 是第 3/4 档：把每个 32 字节窗口当成候选密钥，
// 用 sha256(窗口) 的前 8 字节对 keyId 判据；start 是 data[0] 的绝对地址，
// 用来把 stride 对齐到绝对地址（跨 chunk 也不错位）。
func atRestScanWindow(data []byte, start uintptr, stride int, target []byte) [][]byte {
	first := 0
	if stride > 1 {
		rem := int(start % uintptr(stride))
		first = (stride - rem) % stride
	}
	for i := first; i+32 <= len(data); i += stride {
		sum := sha256.Sum256(data[i : i+32])
		if bytes.Equal(sum[:8], target) {
			return [][]byte{append([]byte(nil), data[i:i+32]...)}
		}
	}
	return nil
}

func atRestScanRegion(handle windows.Handle, region atRestRegion, mode, stride int, keyID string, target []byte) [][]byte {
	if region.size == 0 {
		return nil
	}
	buf := make([]byte, atRestChunk)
	var carry []byte
	var hits [][]byte
	off := 0
	for off < int(region.size) {
		want := atRestChunk
		if remaining := int(region.size) - off; remaining < want {
			want = remaining
		}
		var read uintptr
		_ = windows.ReadProcessMemory(handle, region.base+uintptr(off), &buf[0], uintptr(want), &read)
		if read > uintptr(want) {
			read = uintptr(want)
		}
		data := make([]byte, 0, len(carry)+int(read))
		data = append(data, carry...)
		data = append(data, buf[:int(read)]...)
		start := region.base + uintptr(off) - uintptr(len(carry))
		switch mode {
		case atRestModeLiteral:
			hits = atRestScanLiteral(data, keyID)
		case atRestModeSecret:
			hits = atRestScanSecrets(data, keyID)
		default:
			hits = atRestScanWindow(data, start, stride, target)
		}
		if len(hits) > 0 {
			return hits
		}
		if len(data) > atRestOverlap {
			carry = append(carry[:0], data[len(data)-atRestOverlap:]...)
		} else {
			carry = append(carry[:0], data...)
		}
		off += want
	}
	return hits
}

func atRestScanProcess(handle windows.Handle, keyID string, target []byte) []byte {
	regions := atRestPrivateRegions(handle)
	for _, pass := range []struct {
		mode   int
		stride int
	}{
		{atRestModeLiteral, 1},
		{atRestModeSecret, 1},
		{atRestModeWindow, 8},
		{atRestModeWindow, 1},
	} {
		for _, region := range regions {
			for _, key := range atRestScanRegion(handle, region, pass.mode, pass.stride, keyID, target) {
				if _, err := atRestUnwrapKeyblob(key); err == nil {
					return key
				}
			}
		}
	}
	return nil
}

func atRestValidKeyID(keyID string) bool {
	if len(keyID) != 16 {
		return false
	}
	for i := 0; i < len(keyID); i++ {
		c := keyID[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// HuntKey 从桌面客户端主进程的内存里找回保护密钥，返回 64 位小写 hex。
func HuntKey(keyID string) (string, error) {
	resolved := strings.TrimSpace(strings.ToLower(keyID))
	if resolved == "" {
		resolved = strings.TrimSpace(strings.ToLower(os.Getenv("MUXPOOL2API_ATREST_KEYID")))
	}
	if resolved == "" {
		id, err := atRestReadKeyID()
		if err != nil {
			return "", err
		}
		resolved = id
	}
	if !atRestValidKeyID(resolved) {
		return "", fmt.Errorf("keyId 必须是 16 个 hex 字符，得到 %q", resolved)
	}
	target, err := hex.DecodeString(resolved)
	if err != nil || len(target) != 8 {
		return "", fmt.Errorf("keyId 必须是 16 个 hex 字符，得到 %q", resolved)
	}
	procs, err := atRestListProcesses()
	if err != nil {
		return "", err
	}
	mainPIDs := atRestDesktopMainPIDs(procs, atRestDesktopExeNames)
	if len(mainPIDs) == 0 {
		return "", fmt.Errorf("没有发现正在运行的 %s —— 请先启动并登录桌面客户端", strings.Join(atRestDesktopExeNames, " / "))
	}
	lastError := ""
	for _, pid := range mainPIDs {
		handle, openErr := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, pid)
		if openErr != nil {
			lastError = fmt.Sprintf("无法读取 pid %d 的内存（错误码 %v）—— 试试以管理员身份运行", pid, openErr)
			continue
		}
		key := atRestScanProcess(handle, resolved, target)
		_ = windows.CloseHandle(handle)
		if key != nil {
			return hex.EncodeToString(key), nil
		}
	}
	if lastError != "" {
		return "", fmt.Errorf("%s", lastError)
	}
	return "", fmt.Errorf("没能在桌面客户端进程内存里找到密钥（keyId=%s）", resolved)
}
