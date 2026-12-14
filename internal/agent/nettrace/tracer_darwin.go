//go:build darwin

package nettrace

import (
	"context"
	"net"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"hostmoon/pkg/protocol"
)

// Darwin 不提供 SOCK_CLOEXEC，按 net.sysSocket 的做法与 Go 子进程创建互斥。
func openTraceSocket(domain, kind, proto int) (int, error) {
	syscall.ForkLock.RLock()
	fd, err := unix.Socket(domain, kind, proto)
	if err == nil {
		unix.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	return fd, err
}

// Darwin 的 ICMP 数据报套接字也会收到其他协议的 ICMP 错误引用。
func openDarwinICMP(isV6 bool, kind int) (int, error) {
	domain, proto := unix.AF_INET, unix.IPPROTO_ICMP
	if isV6 {
		domain, proto = unix.AF_INET6, unix.IPPROTO_ICMPV6
	}
	return openTraceSocket(domain, kind, proto)
}

func probeCapabilitiesPlatform() (string, string) {
	probe := func(isV6 bool) string {
		if fd, err := openDarwinICMP(isV6, unix.SOCK_RAW); err == nil {
			_ = unix.Close(fd)
			return BackendTCPRawICMP
		}
		if fd, err := openDarwinICMP(isV6, unix.SOCK_DGRAM); err == nil {
			_ = unix.Close(fd)
			return BackendICMPMatch
		}
		return BackendUnsupported
	}
	return probe(false), probe(true)
}

type darwinICMPMatch struct {
	routerIP net.IP
	recvAt   time.Time
}

type darwinICMPWaiter struct {
	localIP   net.IP
	startedAt time.Time
	ch        chan darwinICMPMatch
}

type darwinICMPMatcher struct {
	fd      int
	isV6    bool
	dstIP   net.IP
	dstPort uint16

	mu      sync.Mutex
	waiters map[uint16]darwinICMPWaiter
	stopCh  chan struct{}
	doneCh  chan struct{}
}

func newDarwinICMPMatcher(dstIP net.IP, dstPort uint16, isV6 bool, backend string) (*darwinICMPMatcher, error) {
	sockType := unix.SOCK_DGRAM
	if backend == BackendTCPRawICMP {
		sockType = unix.SOCK_RAW
	}
	fd, err := openDarwinICMP(isV6, sockType)
	if err != nil {
		return nil, err
	}
	tv := unix.Timeval{Sec: 0, Usec: 100000} // 100ms 读超时以便优雅退出
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)

	// Darwin BSD 内核位语义：1=PASS, 0=BLOCK，仅放行 Dest Unreachable (1)、Packet Too Big (2)、Time Exceeded (3)
	if isV6 {
		var f unix.ICMPv6Filter
		for _, t := range []uint32{1, 2, 3} {
			f.Filt[t>>5] |= 1 << (t & 31)
		}
		_ = unix.SetsockoptICMPv6Filter(fd, unix.IPPROTO_ICMPV6, unix.ICMP6_FILTER, &f)
	}

	m := &darwinICMPMatcher{
		fd:      fd,
		isV6:    isV6,
		dstIP:   dstIP,
		dstPort: dstPort,
		waiters: make(map[uint16]darwinICMPWaiter),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
	}
	go m.readLoop()
	return m, nil
}

func (m *darwinICMPMatcher) register(localIP net.IP, srcPort uint16) chan darwinICMPMatch {
	ch := make(chan darwinICMPMatch, 1)
	m.mu.Lock()
	m.waiters[srcPort] = darwinICMPWaiter{localIP: localIP, startedAt: time.Now(), ch: ch}
	m.mu.Unlock()
	return ch
}

func (m *darwinICMPMatcher) unregister(srcPort uint16) {
	m.mu.Lock()
	delete(m.waiters, srcPort)
	m.mu.Unlock()
}

func (m *darwinICMPMatcher) close() {
	close(m.stopCh)
	_ = unix.Close(m.fd)
	<-m.doneCh
}

func (m *darwinICMPMatcher) readLoop() {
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
			if !w.startedAt.IsZero() && recvAt.Before(w.startedAt) {
				continue
			}
			if len(w.localIP) > 0 && !w.localIP.IsUnspecified() && !w.localIP.Equal(origSrc) {
				continue
			}
			select {
			case w.ch <- darwinICMPMatch{routerIP: routerIP, recvAt: recvAt}:
			default:
			}
		}
	}
}

func runTracePlatform(ctx context.Context, reqID string, dstIP net.IP, port int, isV6 bool, maxHops, queries int, timeout time.Duration, backend string) protocol.TraceRouteResp {
	matcher, err := newDarwinICMPMatcher(dstIP, uint16(port), isV6, backend)
	if err != nil && backend == BackendTCPRawICMP {
		backend = BackendICMPMatch
		matcher, err = newDarwinICMPMatcher(dstIP, uint16(port), isV6, backend)
	}
	if err != nil {
		return protocol.TraceRouteResp{
			RequestID:  reqID,
			ResolvedIP: dstIP.String(),
			Protocol:   "tcp",
			Backend:    BackendUnsupported,
			Error:      "无法开启 ICMP 监听套接字: " + err.Error(),
		}
	}
	defer matcher.close()

	allHops := runHopBatches(ctx, maxHops, queries, func(hopTTL int) (protocol.TraceProbeResult, bool) {
		return probeOneTCPDarwin(ctx, matcher, dstIP, port, isV6, hopTTL, timeout)
	})

	resp := finalizeTraceResp(reqID, dstIP.String(), backend, allHops)
	if ctx.Err() != nil {
		resp.Error = "路由追踪已取消或超时: " + ctx.Err().Error()
	}
	return resp
}

func probeOneTCPDarwin(ctx context.Context, matcher *darwinICMPMatcher, dstIP net.IP, port int, isV6 bool, ttl int, timeout time.Duration) (protocol.TraceProbeResult, bool) {
	domain := unix.AF_INET
	level := unix.IPPROTO_IP
	ttlOpt := unix.IP_TTL
	if isV6 {
		domain = unix.AF_INET6
		level = unix.IPPROTO_IPV6
		ttlOpt = unix.IPV6_UNICAST_HOPS
	}

	fd, err := openTraceSocket(domain, unix.SOCK_STREAM, 0)
	if err != nil {
		return protocol.TraceProbeResult{}, false
	}
	defer unix.Close(fd)

	if err := unix.SetNonblock(fd, true); err != nil {
		return protocol.TraceProbeResult{}, false
	}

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
	if err := unix.Bind(fd, bindSA); err != nil {
		return protocol.TraceProbeResult{}, false
	}
	lsa, err := unix.Getsockname(fd)
	if err != nil {
		return protocol.TraceProbeResult{}, false
	}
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
	if srcPort == 0 {
		return protocol.TraceProbeResult{}, false
	}
	icmpCh := matcher.register(boundIP, srcPort)
	defer matcher.unregister(srcPort)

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
		if err == unix.ECONNREFUSED {
			rtt := float64(time.Since(start).Microseconds()) / 1000.0
			return protocol.TraceProbeResult{IP: dstIP.String(), RTTMs: rtt, Reach: true}, true
		}
		return protocol.TraceProbeResult{}, false
	}

	pfds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT | unix.POLLERR}}
	for {
		select {
		case <-ctx.Done():
			return protocol.TraceProbeResult{}, false
		case m := <-icmpCh:
			rtt := float64(m.recvAt.Sub(start).Microseconds()) / 1000.0
			if rtt < 0 {
				rtt = float64(time.Since(start).Microseconds()) / 1000.0
			}
			// ICMP 回包绝不单独判 TCP 到达（Astra P0）
			return protocol.TraceProbeResult{IP: m.routerIP.String(), RTTMs: rtt, Reach: false}, true
		default:
		}
		remain := time.Until(deadline)
		if remain <= 0 {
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
		if pfds[0].Revents&(unix.POLLOUT|unix.POLLERR|unix.POLLHUP) != 0 {
			soErr, gerr := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ERROR)
			if gerr != nil {
				return protocol.TraceProbeResult{}, false
			}
			if soErr == 0 {
				rtt := float64(time.Since(start).Microseconds()) / 1000.0
				return protocol.TraceProbeResult{IP: dstIP.String(), RTTMs: rtt, Reach: true}, true
			}
			// 对 ECONNREFUSED 等错误先给 ICMP 读线程 30ms 收敛窗口，防止把路由器 ICMP 错误误判为到达目标主机
			select {
			case m := <-icmpCh:
				rtt := float64(m.recvAt.Sub(start).Microseconds()) / 1000.0
				return protocol.TraceProbeResult{IP: m.routerIP.String(), RTTMs: rtt, Reach: false}, true
			case <-time.After(30 * time.Millisecond):
			}
			if soErr == int(unix.ECONNREFUSED) {
				rtt := float64(time.Since(start).Microseconds()) / 1000.0
				return protocol.TraceProbeResult{IP: dstIP.String(), RTTMs: rtt, Reach: true}, true
			}
			return protocol.TraceProbeResult{}, false
		}
	}
}
