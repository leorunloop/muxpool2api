//go:build unix

package netx

import (
	"syscall"
)

// controlNoDelay 在 Linux/macOS 等 unix 平台为新连接开启 TCP_NODELAY。
//
// net 包默认也会开启，但这里显式设置是为了在自定义 Dialer 时保持行为确定，
// 避免小请求被 Nagle 算法合并成 40ms 级别的额外延迟。
func controlNoDelay(network, address string, conn syscall.RawConn) error {
	var sockErr error
	if err := conn.Control(func(fd uintptr) {
		// fd 在本回调内有效；Control 返回后必须立刻使用。
		sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_NODELAY, 1)
	}); err != nil {
		return err
	}
	return sockErr
}
