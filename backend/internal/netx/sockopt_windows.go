//go:build windows

package netx

import (
	"syscall"
)

// controlNoDelay 在 Windows 为新连接开启 TCP_NODELAY。
//
// Windows 的 SetsockoptInt 接收 syscall.Handle，因此单独拆一个 build tag 文件，
// 保证 GOOS=windows 能编译且行为与 unix 一致。
func controlNoDelay(network, address string, conn syscall.RawConn) error {
	var sockErr error
	if err := conn.Control(func(fd uintptr) {
		// fd 在 Control 回调内有效。
		sockErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_TCP, syscall.TCP_NODELAY, 1)
	}); err != nil {
		return err
	}
	return sockErr
}
