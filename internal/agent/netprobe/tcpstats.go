package netprobe

import (
	"crypto/tls"
	"net"
)

// TCPConnStats 描述底层 TCP 连接的逐连接内核重传计数与生效拥塞控制算法。
type TCPConnStats struct {
	HasRetrans   bool
	TotalRetrans uint64
	CCAlgo       string // 如 bbr / cubic / reno；系统未提供时为空字符串
}

// UnwrapTCPConn 递归解包 *tls.Conn 与任意包装连接（如 B2 首包分流的 peekConn），提取底层 *net.TCPConn。
func UnwrapTCPConn(conn net.Conn) *net.TCPConn {
	for conn != nil {
		if tc, ok := conn.(*net.TCPConn); ok {
			return tc
		}
		if tlsConn, ok := conn.(*tls.Conn); ok {
			conn = tlsConn.NetConn()
			continue
		}
		if uw, ok := conn.(interface{ Unwrap() net.Conn }); ok {
			next := uw.Unwrap()
			if next == conn {
				return nil
			}
			conn = next
			continue
		}
		if nc, ok := conn.(interface{ NetConn() net.Conn }); ok {
			next := nc.NetConn()
			if next == conn {
				return nil
			}
			conn = next
			continue
		}
		return nil
	}
	return nil
}
