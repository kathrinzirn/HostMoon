//go:build darwin

package nettrace

import (
	"net"

	"golang.org/x/sys/unix"
)

func datagramBackends(method string) []string {
	if method == "udp" {
		return []string{BackendUDPMatch}
	}
	return []string{BackendICMPMatch, BackendICMPRaw}
}

func openUDPErrorListener(isV6 bool) (int, error) {
	fd, err := openDarwinICMP(isV6, unix.SOCK_DGRAM)
	if err != nil {
		fd, err = openDarwinICMP(isV6, unix.SOCK_RAW)
	}
	if err != nil {
		return -1, err
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// Darwin 没有 MSG_ERRQUEUE，UDP 由独立 ICMP 套接字接收错误。
func enableDatagramRecvErr(int, bool) error                    { return unix.ENOPROTOOPT }
func (*datagramProbe) readDatagramErrQueue(int) (net.IP, bool) { return nil, false }
