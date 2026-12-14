//go:build linux

package netprobe

import (
	"net"
	"strings"

	"golang.org/x/sys/unix"
)

// ReadTCPConnStats 在 Linux 上读取逐连接 TCP_INFO.Total_retrans 与 TCP_CONGESTION（真实生效流控算法）。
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
		if info, err := unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO); err == nil && info != nil {
			out.HasRetrans = true
			out.TotalRetrans = uint64(info.Total_retrans)
		}
		if algo, err := unix.GetsockoptString(int(fd), unix.IPPROTO_TCP, unix.TCP_CONGESTION); err == nil {
			algo = strings.TrimSpace(strings.TrimRight(algo, "\x00"))
			if algo != "" {
				out.CCAlgo = algo
			}
		}
	})
	return out
}
