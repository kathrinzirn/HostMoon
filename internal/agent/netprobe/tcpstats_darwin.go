//go:build darwin

package netprobe

import (
	"net"

	"golang.org/x/sys/unix"
)

// ReadTCPConnStats 在 macOS (Darwin) 上读取逐连接 TCP_CONNECTION_INFO.Txretransmitpackets。
// Darwin 不提供可靠的逐连接拥塞控制算法名称 getsockopt，CCAlgo 诚实留空。
func ReadTCPConnStats(conn net.Conn) TCPConnStats {
	tcpConn := UnwrapTCPConn(conn)
	if tcpConn == nil {
		return TCPConnStats{}
	}
	rawConn, err := tcpConn.SyscallConn()
	if err != nil {
		return TCPConnStats{}
	}
	var out TCPConnStats
	_ = rawConn.Control(func(fd uintptr) {
		if info, err := unix.GetsockoptTCPConnectionInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO); err == nil && info != nil {
			out.HasRetrans = true
			out.TotalRetrans = uint64(info.Txretransmitpackets)
		}
	})
	return out
}
