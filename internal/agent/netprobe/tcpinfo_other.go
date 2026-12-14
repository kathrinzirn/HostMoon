//go:build !linux

package netprobe

import "net"

// tcpTotalRetrans 在非 Linux 平台回退返回 false，由单包 900ms 超时上限保证不放行 1000ms SYN 重传。
func tcpTotalRetrans(_ net.Conn) (uint32, bool) {
	return 0, false
}
