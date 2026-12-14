//go:build linux

package netprobe

import "net"

// tcpTotalRetrans 读取 Linux 内核 TCP_INFO.Total_retrans，精确感知握手阶段 SYN 重传与长连接数据段重传。
func tcpTotalRetrans(conn net.Conn) (uint32, bool) {
	st := ReadTCPConnStats(conn)
	if !st.HasRetrans {
		return 0, false
	}
	return uint32(st.TotalRetrans), true
}
