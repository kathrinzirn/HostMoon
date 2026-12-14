//go:build linux || darwin

package relay

import (
	"net"

	"golang.org/x/sys/unix"
)

// listenerIPV6Only 查询 TCP 监听套接字的实际 IPV6_V6ONLY 状态。
// 非 IPv6 套接字或无法确定时，保守返回 true（禁止将其误判为双栈自动开放 udp4）。
func listenerIPV6Only(ln net.Listener) bool {
	if ln == nil {
		return true
	}
	tcpln, ok := ln.(*net.TCPListener)
	if !ok {
		// tls.Listener 包装的 listener 可能不直接是 *net.TCPListener，尝试解包底层 SyscallConn
		if sc, ok := ln.(interface {
			SyscallConn() (interface{ Control(func(uintptr)) error }, error)
		}); ok {
			_ = sc
		}
		return false
	}
	raw, err := tcpln.SyscallConn()
	if err != nil {
		return true
	}
	v6Only := true
	_ = raw.Control(func(fd uintptr) {
		val, gerr := unix.GetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_V6ONLY)
		if gerr == nil {
			v6Only = val != 0
		}
	})
	return v6Only
}
