//go:build linux

package nettrace

import (
	"context"
	"net"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"hostmoon/pkg/protocol"
)

func probeCapabilitiesPlatform() (string, string) {
	v4 := BackendUnsupported
	if canOpenRawICMP(false) {
		v4 = BackendTCPRawICMP
	} else if canUseTCPRecvErr(false) {
		v4 = BackendTCPRecvErr
	}
	v6 := BackendUnsupported
	if canOpenRawICMP(true) {
		v6 = BackendTCPRawICMP
	} else if canUseTCPRecvErr(true) {
		v6 = BackendTCPRecvErr
	}
	return v4, v6
}

func canOpenRawICMP(isV6 bool) bool {
	domain := unix.AF_INET
	proto := unix.IPPROTO_ICMP
	if isV6 {
		domain = unix.AF_INET6
		proto = unix.IPPROTO_ICMPV6
	}
	fd, err := unix.Socket(domain, unix.SOCK_RAW|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return false
	}
	_ = unix.Close(fd)
	return true
}

func canUseTCPRecvErr(isV6 bool) bool {
	domain := unix.AF_INET
	level := unix.SOL_IP
	recverrOpt := unix.IP_RECVERR
	ttlOpt := unix.IP_TTL
	if isV6 {
		domain = unix.AF_INET6
		level = unix.SOL_IPV6
		recverrOpt = unix.IPV6_RECVERR
		ttlOpt = unix.IPV6_UNICAST_HOPS
	}
	fd, err := unix.Socket(domain, unix.SOCK_STREAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	if err := unix.SetsockoptInt(fd, level, recverrOpt, 1); err != nil {
		return false
	}
	if err := unix.SetsockoptInt(fd, level, ttlOpt, 1); err != nil {
		return false
	}
	return true
}

type linuxICMPMatch struct {
	routerIP net.IP
	recvAt   time.Time
}

type linuxRawICMPMatcher struct {
	fd      int
	isV6    bool
	dstIP   net.IP
	dstPort uint16

	mu      sync.Mutex
	waiters map[uint16]linuxICMPWaiter
	stopCh  chan struct{}
	doneCh  chan struct{}
}

type linuxICMPWaiter struct {
	localIP   net.IP
	startedAt time.Time
	ch        chan linuxICMPMatch
}

func newLinuxRawICMPMatcher(dstIP net.IP, dstPort uint16, isV6 bool) (*linuxRawICMPMatcher, error) {
	domain := unix.AF_INET
	proto := unix.IPPROTO_ICMP
	if isV6 {
		domain = unix.AF_INET6
		proto = unix.IPPROTO_ICMPV6
	}
	fd, err := unix.Socket(domain, unix.SOCK_RAW|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return nil, err
	}
	tv := unix.Timeval{Sec: 0, Usec: 100000} // 100ms 读超时以便优雅退出
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)

	// IPv6 配置 ICMP6_FILTER（Linux 内核位语义：1=BLOCK, 0=PASS），仅放行 Dest Unreachable (1)、Packet Too Big (2)、Time Exceeded (3)
	if isV6 {
		var f unix.ICMPv6Filter
		for i := range f.Data {
			f.Data[i] = 0xffffffff
		}
		for _, t := range []uint32{1, 2, 3} {
			f.Data[t>>5] &^= 1 << (t & 31)
		}
		_ = unix.SetsockoptICMPv6Filter(fd, unix.SOL_ICMPV6, unix.ICMPV6_FILTER, &f)
	}

	m := &linuxRawICMPMatcher{
		fd:      fd,
		isV6:    isV6,
		dstIP:   dstIP,
		dstPort: dstPort,
		waiters: make(map[uint16]linuxICMPWaiter),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
	}
	go m.readLoop()
	return m, nil
}

func (m *linuxRawICMPMatcher) register(localIP net.IP, srcPort uint16) chan linuxICMPMatch {
	ch := make(chan linuxICMPMatch, 1)
	m.mu.Lock()
	m.waiters[srcPort] = linuxICMPWaiter{localIP: localIP, startedAt: time.Now(), ch: ch}
	m.mu.Unlock()
	return ch
}

func (m *linuxRawICMPMatcher) unregister(srcPort uint16) {
	m.mu.Lock()
	delete(m.waiters, srcPort)
	m.mu.Unlock()
}

func (m *linuxRawICMPMatcher) close() {
	close(m.stopCh)
	_ = unix.Close(m.fd)
	<-m.doneCh
}

func (m *linuxRawICMPMatcher) readLoop() {
	defer close(m.doneCh)
	buf := make([]byte, 1500)
	for {
		select {
		case <-m.stopCh:
			return
		default:
		}
		n, from, err := unix.Recvfrom(m.fd, buf, 0)
		if err != nil {
			if err == unix.EAGAIN || err == unix.EWOULDBLOCK || err == unix.EINTR {
				continue
			}
			return
		}
		if n <= 0 {
			continue
		}
		recvAt := time.Now()
		var (
			routerIP net.IP
			origSrc  net.IP
			origDst  net.IP
			srcPort  uint16
			dstPort  uint16
			parsed   bool
		)
		if !m.isV6 {
			sa4, ok := from.(*unix.SockaddrInet4)
			if !ok {
				continue
			}
			origSrc, origDst, srcPort, dstPort, parsed = parseICMPv4EmbeddedTCP(buf[:n])
			if parsed {
				routerIP = make(net.IP, 4)
				copy(routerIP, sa4.Addr[:])
			}
		} else {
			sa6, ok := from.(*unix.SockaddrInet6)
			if !ok {
				continue
			}
			origSrc, origDst, srcPort, dstPort, parsed = parseICMPv6EmbeddedTCP(buf[:n])
			if parsed {
				routerIP = make(net.IP, 16)
				copy(routerIP, sa6.Addr[:])
			}
		}
		if !parsed || dstPort != m.dstPort || !origDst.Equal(m.dstIP) || routerIP.IsUnspecified() {
			continue
		}
		m.mu.Lock()
		w, ok := m.waiters[srcPort]
		m.mu.Unlock()
		if ok && w.ch != nil {
			// 隔离端口复用迟到包，并严格核对完整四元组防止多网卡串包
			if !w.startedAt.IsZero() && recvAt.Before(w.startedAt) {
				continue
			}
			if len(w.localIP) > 0 && !w.localIP.IsUnspecified() && !w.localIP.Equal(origSrc) {
				continue
			}
			select {
			case w.ch <- linuxICMPMatch{routerIP: routerIP, recvAt: recvAt}:
			default:
			}
		}
	}
}

func runTracePlatform(ctx context.Context, reqID string, dstIP net.IP, port int, isV6 bool, maxHops, queries int, timeout time.Duration, backend string) protocol.TraceRouteResp {
	var matcher *linuxRawICMPMatcher
	if backend == BackendTCPRawICMP {
		if m, err := newLinuxRawICMPMatcher(dstIP, uint16(port), isV6); err == nil {
			matcher = m
			defer matcher.close()
		} else if canUseTCPRecvErr(isV6) {
			backend = BackendTCPRecvErr
		} else {
			return protocol.TraceRouteResp{
				RequestID:  reqID,
				ResolvedIP: dstIP.String(),
				Protocol:   "tcp",
				Backend:    BackendUnsupported,
				Error:      "无法开启路由追踪套接字: " + err.Error(),
			}
		}
	}

	allHops := runHopBatches(ctx, maxHops, queries, func(hopTTL int) (protocol.TraceProbeResult, bool) {
		return probeOneTCPLinux(ctx, matcher, dstIP, port, isV6, hopTTL, timeout)
	})

	resp := finalizeTraceResp(reqID, dstIP.String(), backend, allHops)
	if ctx.Err() != nil {
		resp.Error = "路由追踪已取消或超时: " + ctx.Err().Error()
	}
	return resp
}

func probeOneTCPLinux(ctx context.Context, matcher *linuxRawICMPMatcher, dstIP net.IP, port int, isV6 bool, ttl int, timeout time.Duration) (protocol.TraceProbeResult, bool) {
	domain := unix.AF_INET
	level := unix.SOL_IP
	recverrOpt := unix.IP_RECVERR
	ttlOpt := unix.IP_TTL
	if isV6 {
		domain = unix.AF_INET6
		level = unix.SOL_IPV6
		recverrOpt = unix.IPV6_RECVERR
		ttlOpt = unix.IPV6_UNICAST_HOPS
	}

	fd, err := unix.Socket(domain, unix.SOCK_STREAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return protocol.TraceProbeResult{}, false
	}
	defer unix.Close(fd)

	// 特权 raw 模式下也顺带尝试开启 RECVERR 双保险；即使设置失败只要 raw 可用仍继续
	recverrOK := unix.SetsockoptInt(fd, level, recverrOpt, 1) == nil
	if !recverrOK && matcher == nil {
		return protocol.TraceProbeResult{}, false
	}

	// 特权 raw 匹配：先选择出站源 IP 并 bind(localIP:0) 取回内核分配的临时本地端口，在 connect 前完成四元组登记
	var icmpCh chan linuxICMPMatch
	if matcher != nil {
		localIP := probeRouteLocalIP(dstIP, port, isV6)
		var bindSA unix.Sockaddr
		if isV6 {
			sa6 := &unix.SockaddrInet6{Port: 0}
			if ip16 := localIP.To16(); ip16 != nil {
				copy(sa6.Addr[:], ip16)
			}
			bindSA = sa6
		} else {
			sa4 := &unix.SockaddrInet4{Port: 0}
			if ip4 := localIP.To4(); ip4 != nil {
				copy(sa4.Addr[:], ip4)
			}
			bindSA = sa4
		}
		if err := unix.Bind(fd, bindSA); err == nil {
			if lsa, gerr := unix.Getsockname(fd); gerr == nil {
				var srcPort uint16
				var boundIP net.IP
				if isV6 {
					if sa6, ok := lsa.(*unix.SockaddrInet6); ok {
						srcPort = uint16(sa6.Port)
						boundIP = make(net.IP, 16)
						copy(boundIP, sa6.Addr[:])
					}
				} else {
					if sa4, ok := lsa.(*unix.SockaddrInet4); ok {
						srcPort = uint16(sa4.Port)
						boundIP = make(net.IP, 4)
						copy(boundIP, sa4.Addr[:])
					}
				}
				if srcPort > 0 {
					icmpCh = matcher.register(boundIP, srcPort)
					defer matcher.unregister(srcPort)
				}
			}
		}
	}

	// 仅发送 1 个初始 SYN，禁止 Linux 内核在 1000ms RTO 自动重传第 2 个 SYN，
	// 防止重传包触发的 ICMP Time Exceeded 把 1000ms 等待时间误算进跳点 RTT（消除 1030ms+ 假尖峰）。
	_ = unix.SetsockoptInt(fd, unix.IPPROTO_TCP, unix.TCP_SYNCNT, 1)

	if err := unix.SetsockoptInt(fd, level, ttlOpt, ttl); err != nil {
		return protocol.TraceProbeResult{}, false
	}

	var sa unix.Sockaddr
	if isV6 {
		var addr [16]byte
		copy(addr[:], dstIP.To16())
		sa = &unix.SockaddrInet6{Port: port, Addr: addr}
	} else {
		var addr [4]byte
		copy(addr[:], dstIP.To4())
		sa = &unix.SockaddrInet4{Port: port, Addr: addr}
	}

	start := time.Now()
	deadline := start.Add(timeout)

	err = unix.Connect(fd, sa)
	if err == nil {
		rtt := float64(time.Since(start).Microseconds()) / 1000.0
		return protocol.TraceProbeResult{IP: dstIP.String(), RTTMs: rtt, Reach: true}, true
	}
	if err != unix.EINPROGRESS && err != unix.EALREADY {
		if recverrOK {
			if ip, ok := readLinuxErrQueue(fd, isV6); ok {
				rtt := float64(time.Since(start).Microseconds()) / 1000.0
				// ICMP 回包绝不单独判 TCP 到达（Astra P0）
				return protocol.TraceProbeResult{IP: ip.String(), RTTMs: rtt, Reach: false}, true
			}
		}
		if err == unix.ECONNREFUSED {
			rtt := float64(time.Since(start).Microseconds()) / 1000.0
			return protocol.TraceProbeResult{IP: dstIP.String(), RTTMs: rtt, Reach: true}, true
		}
		return protocol.TraceProbeResult{}, false
	}

	pfds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT | unix.POLLERR}}
	for {
		if icmpCh != nil {
			select {
			case m := <-icmpCh:
				rtt := float64(m.recvAt.Sub(start).Microseconds()) / 1000.0
				if rtt < 0 {
					rtt = float64(time.Since(start).Microseconds()) / 1000.0
				}
				return protocol.TraceProbeResult{IP: m.routerIP.String(), RTTMs: rtt, Reach: false}, true
			default:
			}
		}
		if ctx.Err() != nil {
			return protocol.TraceProbeResult{}, false
		}
		remain := time.Until(deadline)
		if remain <= 0 {
			if icmpCh != nil {
				select {
				case m := <-icmpCh:
					rtt := float64(m.recvAt.Sub(start).Microseconds()) / 1000.0
					return protocol.TraceProbeResult{IP: m.routerIP.String(), RTTMs: rtt, Reach: false}, true
				default:
				}
			}
			if recverrOK {
				if ip, ok := readLinuxErrQueue(fd, isV6); ok {
					rtt := float64(time.Since(start).Microseconds()) / 1000.0
					return protocol.TraceProbeResult{IP: ip.String(), RTTMs: rtt, Reach: false}, true
				}
			}
			return protocol.TraceProbeResult{}, false
		}
		waitMs := int(remain.Milliseconds())
		if waitMs > 40 {
			waitMs = 40
		}
		if waitMs < 1 {
			waitMs = 1
		}
		pfds[0].Revents = 0
		n, perr := unix.Poll(pfds, waitMs)
		if perr == unix.EINTR {
			continue
		}
		if perr != nil {
			return protocol.TraceProbeResult{}, false
		}
		if n == 0 {
			continue
		}

		// 1. 优先结算已到达的 raw ICMP 匹配或 MSG_ERRQUEUE（同一探针只结算一次）
		if icmpCh != nil {
			select {
			case m := <-icmpCh:
				rtt := float64(m.recvAt.Sub(start).Microseconds()) / 1000.0
				return protocol.TraceProbeResult{IP: m.routerIP.String(), RTTMs: rtt, Reach: false}, true
			default:
			}
		}
		if recverrOK {
			if ip, ok := readLinuxErrQueue(fd, isV6); ok {
				rtt := float64(time.Since(start).Microseconds()) / 1000.0
				return protocol.TraceProbeResult{IP: ip.String(), RTTMs: rtt, Reach: false}, true
			}
		}

		revents := pfds[0].Revents
		if revents&(unix.POLLOUT|unix.POLLERR|unix.POLLHUP) != 0 {
			soErr, gerr := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ERROR)
			if gerr != nil {
				return protocol.TraceProbeResult{}, false
			}
			if recverrOK {
				if ip, ok := readLinuxErrQueue(fd, isV6); ok {
					rtt := float64(time.Since(start).Microseconds()) / 1000.0
					return protocol.TraceProbeResult{IP: ip.String(), RTTMs: rtt, Reach: false}, true
				}
			}
			// 三次握手成功明确到达目标主机
			if soErr == 0 {
				rtt := float64(time.Since(start).Microseconds()) / 1000.0
				return protocol.TraceProbeResult{IP: dstIP.String(), RTTMs: rtt, Reach: true}, true
			}
			// 对 ECONNREFUSED 先给 raw ICMP 极短收敛窗口，防止中间路由器 ICMP Dest Unreachable 被误判为目标 TCP RST
			if icmpCh != nil {
				select {
				case m := <-icmpCh:
					rtt := float64(m.recvAt.Sub(start).Microseconds()) / 1000.0
					return protocol.TraceProbeResult{IP: m.routerIP.String(), RTTMs: rtt, Reach: false}, true
				case <-time.After(25 * time.Millisecond):
				}
			}
			if soErr == int(unix.ECONNREFUSED) {
				rtt := float64(time.Since(start).Microseconds()) / 1000.0
				return protocol.TraceProbeResult{IP: dstIP.String(), RTTMs: rtt, Reach: true}, true
			}
			return protocol.TraceProbeResult{}, false
		}
	}
}

func readLinuxErrQueue(fd int, isV6 bool) (net.IP, bool) {
	var data [128]byte
	var oob [512]byte
	for i := 0; i < 4; i++ {
		_, oobn, _, _, err := unix.Recvmsg(fd, data[:], oob[:], unix.MSG_ERRQUEUE)
		if err != nil {
			return nil, false
		}
		if oobn <= 0 {
			continue
		}
		cmsgs, perr := unix.ParseSocketControlMessage(oob[:oobn])
		if perr != nil {
			continue
		}
		for _, cm := range cmsgs {
			if !isV6 && cm.Header.Level == unix.SOL_IP && cm.Header.Type == unix.IP_RECVERR {
				if ip, isICMP, ok := parseLinuxSockExtendedErr(cm.Data, false); ok && isICMP {
					return ip, true
				}
			}
			if isV6 && cm.Header.Level == unix.SOL_IPV6 && cm.Header.Type == unix.IPV6_RECVERR {
				if ip, isICMP, ok := parseLinuxSockExtendedErr(cm.Data, true); ok && isICMP {
					return ip, true
				}
			}
		}
	}
	return nil, false
}
