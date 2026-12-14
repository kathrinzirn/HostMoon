//go:build !linux && !darwin

package netprobe

import "net"

// ReadTCPConnStats 在非 Linux / Darwin 平台诚实返回不可用。
func ReadTCPConnStats(_ net.Conn) TCPConnStats {
	return TCPConnStats{}
}
