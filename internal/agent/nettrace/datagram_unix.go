//go:build linux || darwin

package nettrace

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
	"golang.org/x/sys/unix"

	"hostmoon/pkg/protocol"
)

// 每个在途探针独占一个发送套接字。Linux 直接读取此套接字的错误队列；
// 无错误队列的 UDP 后端另开 ICMP 监听，核对被引用的原始报文。
type datagramSockets struct {
	fd, listener int
}

func (s datagramSockets) close() {
	if s.listener >= 0 {
		_ = unix.Close(s.listener)
	}
	if s.fd >= 0 {
		_ = unix.Close(s.fd)
	}
}

func datagramAddr(ip net.IP, port int, isV6 bool) unix.Sockaddr {
	if isV6 {
		sa := &unix.SockaddrInet6{Port: port}
		copy(sa.Addr[:], ip.To16())
		return sa
	}
	sa := &unix.SockaddrInet4{Port: port}
	copy(sa.Addr[:], ip.To4())
	return sa
}

func datagramPeer(sa unix.Sockaddr, isV6 bool) (net.IP, uint16) {
	switch peer := sa.(type) {
	case *unix.SockaddrInet4:
		if !isV6 {
			return peer.Addr[:], uint16(peer.Port)
		}
	case *unix.SockaddrInet6:
		if isV6 && net.IP(peer.Addr[:]).To4() == nil {
			return peer.Addr[:], uint16(peer.Port)
		}
	}
	return nil, 0
}

func openDatagramSockets(backend string, isV6 bool, localIP net.IP, ttl int) (datagramSockets, error) {
	s := datagramSockets{fd: -1, listener: -1}
	family, level, ttlOpt, proto := unix.AF_INET, unix.IPPROTO_IP, unix.IP_TTL, unix.IPPROTO_ICMP
	if isV6 {
		family, level, ttlOpt, proto = unix.AF_INET6, unix.IPPROTO_IPV6, unix.IPV6_UNICAST_HOPS, unix.IPPROTO_ICMPV6
	}
	kind := unix.SOCK_DGRAM
	switch backend {
	case BackendUDPRecvErr, BackendUDPMatch:
		proto = unix.IPPROTO_UDP
	case BackendICMPRaw:
		kind = unix.SOCK_RAW
	case BackendICMPMatch, BackendICMPRecvErr:
	default:
		return s, errors.New("未知的路由追踪后端")
	}

	fd, err := openTraceSocket(family, kind, proto)
	if err != nil {
		return s, err
	}
	s.fd = fd
	if err = unix.SetNonblock(fd, true); err == nil {
		err = unix.SetsockoptInt(fd, level, ttlOpt, ttl)
	}
	if err == nil {
		err = unix.Bind(fd, datagramAddr(localIP, 0, isV6))
	}
	if err == nil {
		switch backend {
		case BackendUDPRecvErr, BackendICMPRecvErr:
			err = enableDatagramRecvErr(fd, isV6)
		case BackendUDPMatch:
			s.listener, err = openUDPErrorListener(isV6)
		}
	}
	if err != nil {
		s.close()
		return datagramSockets{fd: -1, listener: -1}, err
	}
	return s, nil
}

func probeDatagramBackend(method string, isV6 bool) string {
	for _, backend := range datagramBackends(method) {
		if s, err := openDatagramSockets(backend, isV6, nil, 1); err == nil {
			s.close()
			return backend
		}
	}
	return BackendUnsupported
}

func runDatagramTrace(ctx context.Context, resp protocol.TraceRouteResp, dstIP net.IP, port int, isV6 bool, maxHops, queries int, timeout time.Duration) protocol.TraceRouteResp {
	// ICMP 只借用 UDP 路由查询选取源 IP，不发送 UDP 包，也不使用用户传入的端口。
	localIP := probeRouteLocalIP(dstIP, max(port, 1), isV6)
	if localIP == nil {
		resp.Error = "无法确定路由追踪的出站源地址"
		return resp
	}
	probeCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	hops := runHopBatches(probeCtx, maxHops, queries, func(ttl int) (protocol.TraceProbeResult, bool) {
		p := datagramProbe{src: localIP, dst: dstIP, isV6: isV6, dstPort: uint16(port)}
		result, err := p.run(probeCtx, resp.Backend, ttl, timeout)
		if err != nil {
			stop(err)
		}
		return result, result.IP != ""
	})
	result := finalizeTraceHops(resp, hops)
	if ctx.Err() != nil {
		result.Error = "路由追踪已取消或超时: " + ctx.Err().Error()
	} else if err := context.Cause(probeCtx); err != nil {
		result.Error = fmt.Sprintf("%s 路由追踪失败: %v", strings.ToUpper(resp.Protocol), err)
	}
	return result
}

type datagramProbe struct {
	src, dst         net.IP
	isV6             bool
	srcPort, dstPort uint16 // dstPort 为 0 时使用 ICMP Echo
	id, seq          uint16
	nonce            [8]byte
}

// 原始 ICMP 和 Darwin 数据报套接字会同时收到其他探针的回包。
// 每次探针分配独立的 ID/Seq，对完整 Echo Reply 再核对随机载荷。
var echoSerial atomic.Uint32

func init() {
	var seed [4]byte
	_, _ = rand.Read(seed[:])
	echoSerial.Store(binary.BigEndian.Uint32(seed[:]))
}

func (p *datagramProbe) run(ctx context.Context, backend string, ttl int, timeout time.Duration) (protocol.TraceProbeResult, error) {
	var empty protocol.TraceProbeResult
	s, err := openDatagramSockets(backend, p.isV6, p.src, ttl)
	if err != nil {
		return empty, err
	}
	defer s.close()
	lsa, err := unix.Getsockname(s.fd)
	if err != nil {
		return empty, err
	}
	_, localPort := datagramPeer(lsa, p.isV6)
	dst := datagramAddr(p.dst, int(p.dstPort), p.isV6)
	_, _ = rand.Read(p.nonce[:])
	data := p.nonce[:]
	if p.dstPort != 0 {
		p.srcPort = localPort
		// 连接式 UDP 由内核先按对端过滤，收到数据时仍核验目标地址和端口。
		if err := unix.Connect(s.fd, dst); err != nil {
			return empty, err
		}
		dst = nil
	} else {
		serial := echoSerial.Add(1)
		p.id, p.seq = uint16(serial>>16), uint16(serial)
		if backend == BackendICMPRecvErr {
			// Linux ping socket 使用内核分配的本地端口重写 Echo ID。
			p.id = localPort
		}
		var typ icmp.Type = ipv4.ICMPTypeEcho
		if p.isV6 {
			typ = ipv6.ICMPTypeEchoRequest
		}
		msg := icmp.Message{Type: typ, Body: &icmp.Echo{ID: int(p.id), Seq: int(p.seq), Data: data}}
		data, err = msg.Marshal(nil) // ICMPv6 伪首部校验和由内核填充。
		if err != nil {
			return empty, err
		}
	}
	if ctx.Err() != nil {
		return empty, nil
	}
	start := time.Now()
	if err := unix.Sendto(s.fd, data, 0, dst); err != nil {
		return empty, err
	}
	return p.wait(ctx, s, start, timeout)
}

func (p *datagramProbe) wait(ctx context.Context, s datagramSockets, start time.Time, timeout time.Duration) (protocol.TraceProbeResult, error) {
	var empty protocol.TraceProbeResult
	fds := []unix.PollFd{{Fd: int32(s.fd), Events: unix.POLLIN}}
	if s.listener >= 0 {
		fds = append(fds, unix.PollFd{Fd: int32(s.listener), Events: unix.POLLIN})
	}
	deadline := start.Add(timeout)
	var buf [2048]byte
	for ctx.Err() == nil {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		// 非阻塞收发与有界 poll，取消不依赖网络回包或长超时到期。
		_, err := unix.Poll(fds, min(20, max(1, int(remaining.Milliseconds()))))
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return empty, err
		}
		if ctx.Err() != nil {
			return empty, nil
		}
		for _, fd := range fds {
			if fd.Revents == 0 {
				continue
			}
			if fd.Revents&(unix.POLLNVAL|unix.POLLHUP) != 0 {
				return empty, errors.New("路由追踪套接字已关闭")
			}
			if fd.Revents&unix.POLLERR != 0 && int(fd.Fd) == s.fd && s.listener < 0 {
				if ip, reached := p.readDatagramErrQueue(s.fd); ip != nil {
					return datagramResult(ip, reached, start), nil
				}
			}
			n, from, err := unix.Recvfrom(int(fd.Fd), buf[:], unix.MSG_DONTWAIT)
			if err != nil {
				// ECONNREFUSED 等异步错误不带发件人，不能据此判定终点。
				if err == unix.EAGAIN || err == unix.EINTR || err == unix.ECONNREFUSED || err == unix.EHOSTUNREACH || err == unix.ENETUNREACH || err == unix.EMSGSIZE {
					continue
				}
				return empty, err
			}
			ip, port := datagramPeer(from, p.isV6)
			if ip == nil || ip.IsUnspecified() {
				continue
			}
			if int(fd.Fd) == s.fd && p.dstPort != 0 {
				if ip.Equal(p.dst) && port == p.dstPort {
					return datagramResult(ip, true, start), nil
				}
				continue
			}
			if matched, reached := p.matchICMP(ip, buf[:n]); matched {
				return datagramResult(ip, reached, start), nil
			}
		}
	}
	return empty, nil
}

func datagramResult(ip net.IP, reached bool, start time.Time) protocol.TraceProbeResult {
	return protocol.TraceProbeResult{IP: ip.String(), Reach: reached, RTTMs: float64(time.Since(start)) / float64(time.Millisecond)}
}

// 只有目标本身返回的 UDP 端口不可达才说明 UDP 探针抵达。
// 路由器代答、管理禁止、TTL 耗尽等均只作中间跳。
func (p *datagramProbe) reachedByError(peer net.IP, typ, code byte) bool {
	return p.dstPort != 0 && p.dst.Equal(peer) &&
		((!p.isV6 && typ == 3 && code == 3) || (p.isV6 && typ == 1 && code == 4))
}

func (p *datagramProbe) matchICMP(peer net.IP, pkt []byte) (matched, reached bool) {
	if peer.To16() == nil || peer.IsUnspecified() || (peer.To4() == nil) != p.isV6 {
		return false, false
	}
	msg := icmpMessage(pkt, p.isV6)
	if msg == nil {
		return false, false
	}
	echoReply, proto := byte(ipv4.ICMPTypeEchoReply), byte(unix.IPPROTO_ICMP)
	if p.isV6 {
		echoReply, proto = byte(ipv6.ICMPTypeEchoReply), unix.IPPROTO_ICMPV6
	}
	if p.dstPort != 0 {
		proto = unix.IPPROTO_UDP
	} else if msg[0] == echoReply {
		ok := msg[1] == 0 && p.dst.Equal(peer) && p.echoMatches(msg) && bytes.Equal(msg[8:], p.nonce[:])
		return ok, ok
	}
	src, dst, quoted := parseICMPQuote(msg, p.isV6, proto)
	if len(quoted) < 8 || !src.Equal(p.src) || !dst.Equal(p.dst) {
		return false, false
	}
	if p.dstPort == 0 {
		return p.quotedEchoMatches(quoted), false
	}
	if binary.BigEndian.Uint16(quoted[0:2]) != p.srcPort || binary.BigEndian.Uint16(quoted[2:4]) != p.dstPort ||
		binary.BigEndian.Uint16(quoted[4:6]) != uint16(8+len(p.nonce)) || !p.quotedPayloadMatches(quoted[8:]) {
		return false, false
	}
	return true, p.reachedByError(peer, msg[0], msg[1])
}

// IPv4 路由器可能只引用 8 字节传输层头，若包含额外载荷再核对 nonce。
func (p *datagramProbe) quotedPayloadMatches(payload []byte) bool {
	n := min(len(payload), len(p.nonce))
	return bytes.Equal(payload[:n], p.nonce[:n])
}

func (p *datagramProbe) quotedEchoMatches(quoted []byte) bool {
	request := byte(ipv4.ICMPTypeEcho)
	if p.isV6 {
		request = byte(ipv6.ICMPTypeEchoRequest)
	}
	return len(quoted) >= 8 && quoted[0] == request && quoted[1] == 0 && p.echoMatches(quoted) && p.quotedPayloadMatches(quoted[8:])
}

func (p *datagramProbe) echoMatches(header []byte) bool {
	return binary.BigEndian.Uint16(header[4:6]) == p.id && binary.BigEndian.Uint16(header[6:8]) == p.seq
}
