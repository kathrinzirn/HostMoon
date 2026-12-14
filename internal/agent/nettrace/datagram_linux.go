//go:build linux

package nettrace

import (
	"net"

	"golang.org/x/sys/unix"
)

func datagramBackends(method string) []string {
	if method == "udp" {
		return []string{BackendUDPRecvErr, BackendUDPMatch}
	}
	return []string{BackendICMPRecvErr, BackendICMPRaw}
}

func openTraceSocket(domain, kind, proto int) (int, error) {
	return unix.Socket(domain, kind|unix.SOCK_CLOEXEC, proto)
}

func openUDPErrorListener(isV6 bool) (int, error) {
	domain, proto := unix.AF_INET, unix.IPPROTO_ICMP
	if isV6 {
		domain, proto = unix.AF_INET6, unix.IPPROTO_ICMPV6
	}
	return openTraceSocket(domain, unix.SOCK_RAW|unix.SOCK_NONBLOCK, proto)
}

func datagramErrOption(isV6 bool) (level, option int) {
	if isV6 {
		return unix.SOL_IPV6, unix.IPV6_RECVERR
	}
	return unix.SOL_IP, unix.IP_RECVERR
}

func enableDatagramRecvErr(fd int, isV6 bool) error {
	level, option := datagramErrOption(isV6)
	return unix.SetsockoptInt(fd, level, option, 1)
}

// 每个队列只对应一次发送，内核已按 UDP 四元组或 ping socket ID 分流。
// MSG_ERRQUEUE 的 msg_name 给出原目的地址，SO_EE_OFFENDER 才是实际答复者。
func (p *datagramProbe) readDatagramErrQueue(fd int) (net.IP, bool) {
	var data [128]byte
	var oob [512]byte
	n, oobn, flags, from, err := unix.Recvmsg(fd, data[:], oob[:], unix.MSG_ERRQUEUE|unix.MSG_DONTWAIT)
	if err != nil || flags&unix.MSG_CTRUNC != 0 {
		return nil, false
	}
	dst, port := datagramPeer(from, p.isV6)
	if !dst.Equal(p.dst) || (p.dstPort != 0 && port != p.dstPort) {
		return nil, false
	}
	// UDP 返回用户载荷（可为空），ping socket 则从原始 Echo 头开始。
	if p.dstPort != 0 && !p.quotedPayloadMatches(data[:n]) || p.dstPort == 0 && !p.quotedEchoMatches(data[:n]) {
		return nil, false
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return nil, false
	}
	level, option := datagramErrOption(p.isV6)
	for _, msg := range msgs {
		if int(msg.Header.Level) != level || int(msg.Header.Type) != option {
			continue
		}
		if ip, _, ok := parseLinuxSockExtendedErr(msg.Data, p.isV6); ok {
			return ip, p.reachedByError(ip, msg.Data[5], msg.Data[6])
		}
	}
	return nil, false
}
