package netprobe

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

const (
	dnsPositiveTTL     = 45 * time.Second
	dnsNegativeTTL     = 20 * time.Second
	dnsCacheMaxEntries = 2048
	dnsFlightTimeout   = 10 * time.Second
)

type bypassDNSCacheCtxKey struct{}

// WithBypassDNSCache 返回在本次探测中跳过周期 DNS 正负缓存的 context，用于即时诊断保留真实冷 DNSMs。
func WithBypassDNSCache(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, bypassDNSCacheCtxKey{}, true)
}

func shouldBypassDNSCache(ctx context.Context, target model.NetProbeTarget, relayAddr string) bool {
	if ctx != nil {
		if v, ok := ctx.Value(bypassDNSCacheCtxKey{}).(bool); ok && v {
			return true
		}
	}
	if relayAddr != "" || target.ID == "" || strings.HasPrefix(target.ID, "diag_") {
		return true
	}
	return false
}

// Engine 在 Agent 侧执行 ICMP、TCPing 以及直连 / 经中继 C 的 mTLS 隧道内真连接延迟探测。
type Engine struct {
	mu         sync.RWMutex
	tlsBaseCfg *tls.Config
	resolver   dnsResolver
	dnsCache   *probeDNSCache
	rawSockets map[icmpSocketKey]*sharedICMPSocket
	closed     bool
}

func NewEngine(agentTLS *tls.Config) *Engine {
	return &Engine{
		tlsBaseCfg: agentTLS,
		dnsCache:   newProbeDNSCache(dnsPositiveTTL, dnsNegativeTTL, dnsCacheMaxEntries),
		rawSockets: make(map[icmpSocketKey]*sharedICMPSocket),
	}
}

// Close 关闭所有已惰性打开的共享 raw ICMP socket 并停止其后台读协程。
func (e *Engine) Close() error {
	e.mu.Lock()
	e.closed = true
	socks := make([]*sharedICMPSocket, 0, len(e.rawSockets))
	for _, s := range e.rawSockets {
		socks = append(socks, s)
	}
	e.rawSockets = nil
	e.mu.Unlock()

	var firstErr error
	for _, s := range socks {
		if err := s.close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (e *Engine) getDNSCache() *probeDNSCache {
	e.mu.RLock()
	cache := e.dnsCache
	e.mu.RUnlock()
	if cache != nil {
		return cache
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dnsCache == nil {
		e.dnsCache = newProbeDNSCache(dnsPositiveTTL, dnsNegativeTTL, dnsCacheMaxEntries)
	}
	return e.dnsCache
}

func (e *Engine) getDNSResolver() dnsResolver {
	e.mu.RLock()
	r := e.resolver
	e.mu.RUnlock()
	if r != nil {
		return r
	}
	return net.DefaultResolver
}

func (e *Engine) resolveHost(ctx context.Context, host, family string, bypassCache bool) (string, error) {
	return e.getDNSCache().resolve(ctx, e.getDNSResolver(), host, family, bypassCache)
}

func (e *Engine) getSharedRawICMPSocket(network, listenAddr string, protoNum int, repType icmp.Type) (*sharedICMPSocket, bool) {
	key := icmpSocketKey{network: network, listenAddr: listenAddr}
	e.mu.RLock()
	if e.closed {
		e.mu.RUnlock()
		return nil, false
	}
	sock := e.rawSockets[key]
	e.mu.RUnlock()
	if sock != nil {
		return sock, true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, false
	}
	if e.rawSockets == nil {
		e.rawSockets = make(map[icmpSocketKey]*sharedICMPSocket)
	}
	if existing := e.rawSockets[key]; existing != nil {
		return existing, true
	}
	sock = newSharedICMPSocket(network, listenAddr, protoNum, repType, defaultICMPListen)
	e.rawSockets[key] = sock
	return sock, true
}

// UpdateTLSConfig 在证书自动续签后热更新探测使用的客户端 mTLS 配置。
func (e *Engine) UpdateTLSConfig(agentTLS *tls.Config) {
	if agentTLS == nil {
		return
	}
	e.mu.Lock()
	e.tlsBaseCfg = agentTLS
	e.mu.Unlock()
}

func (e *Engine) getTLSConfig() *tls.Config {
	e.mu.RLock()
	cfg := e.tlsBaseCfg
	e.mu.RUnlock()
	return cfg
}

func splitEndpoint(addr string) (string, int, bool) {
	host, rawPort, err := net.SplitHostPort(addr)
	if err != nil || strings.TrimSpace(host) == "" {
		return "", 0, false
	}
	port, err := strconv.ParseUint(rawPort, 10, 16)
	return host, int(port), err == nil && port > 0
}

// DirectEndpoint 供周期调度和即时探测共用。纳管主机的 TCP 自定义端口优先于宣告端口。
func DirectEndpoint(t model.NetProbeTarget, peerAddr string) (string, int, bool) {
	host, port := strings.TrimSpace(t.TargetAddr), t.TargetPort
	if t.Protocol == model.ProbeICMP {
		return host, 0, host != ""
	}
	if t.Protocol == model.ProbeTLS && peerAddr != "" {
		return splitEndpoint(peerAddr)
	}
	if t.Protocol == model.ProbeTCP && t.TargetHostID != "" && (host == "" || port == 0) {
		peerHost, peerPort, ok := splitEndpoint(peerAddr)
		if !ok {
			return "", 0, false
		}
		if host == "" {
			host = peerHost
		}
		if port == 0 {
			port = peerPort
		}
	}
	return host, port, host != "" && port > 0 && port <= 65535
}

// RunOnce 对单个目标执行一轮探测（单调时钟、32桶可合并直方图、uint32微秒原始采样 BLOB）。
// 若 ctx 被取消（如配置更新），立即中止并返回 StatusCode="cancelled"，由调用方丢弃绝不上报伪失败（A-02）。
func (e *Engine) RunOnce(ctx context.Context, target model.NetProbeTarget, peerAddr, relayAddr string, relayTicket *protocol.SignedRelayTicket) model.NetProbeSample {
	now := time.Now().UTC()
	count := target.PacketsPerRound
	if count <= 0 {
		count = 5
	}
	timeout := time.Duration(target.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	sm := model.NetProbeSample{
		TimestampMs:  now.UnixMilli(),
		TargetID:     target.ID,
		SourceID:     target.SourceHostID,
		TargetHost:   target.TargetHostID,
		TargetName:   target.Name,
		Protocol:     target.Protocol,
		Family:       target.AddressFamily,
		RouteMode:    target.RouteMode,
		RelayHostID:  target.RelayHostID,
		SentCount:    count,
		DNSMs:        -1,
		TCPConnectMs: -1,
		TLSHandMs:    -1,
		RelayQueueMs: -1,
	}

	if ctx.Err() != nil {
		sm.StatusCode = "cancelled"
		return sm
	}

	bypassDNS := shouldBypassDNSCache(ctx, target, relayAddr)
	if target.RouteMode == model.RouteRelay {
		host, port, ok := splitEndpoint(relayAddr)
		if !ok || target.Protocol != model.ProbeTLS || relayTicket == nil {
			sm.StatusCode, sm.SentCount = "invalid_relay", 0
			return sm
		}
		return e.runTLSRelay(ctx, sm, count, timeout, host, strconv.Itoa(port), relayTicket, bypassDNS)
	}
	host, port, ok := DirectEndpoint(target, peerAddr)
	if !ok {
		sm.StatusCode, sm.SentCount = "invalid_addr", 0
		return sm
	}
	switch target.Protocol {
	case model.ProbeTLS:
		return e.runTLSDirect(ctx, sm, count, timeout, host, strconv.Itoa(port), bypassDNS)
	case model.ProbeICMP:
		return e.runICMP(ctx, sm, host, count, timeout, bypassDNS)
	default:
		return e.runTCPing(ctx, sm, host, port, count, timeout, target.AcceptRST, bypassDNS)
	}
}

// runTLSDirect 执行冷建连拆解（DNS + TCP + TLS1.3）+ 持久 TLS 隧道内应用层真连接 Echo RTT 探测。
func (e *Engine) runTLSDirect(ctx context.Context, sm model.NetProbeSample, count int, timeout time.Duration, host, port string, bypassDNS bool) model.NetProbeSample {
	tlsBase := e.getTLSConfig()
	if tlsBase == nil {
		sm.StatusCode = "no_endpoint"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}

	// 1. DNS 解析计时
	t0 := time.Now()
	ip, err := e.resolveHost(ctx, host, sm.Family, bypassDNS)
	sm.DNSMs = float64(time.Since(t0).Microseconds()) / 1000.0
	if ctx.Err() != nil {
		sm.StatusCode = "cancelled"
		return sm
	}
	if err != nil {
		sm.StatusCode = "dns_error"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	sm.ResolvedIP = ip

	// 2. TCP Connect 计时 + 关闭 Nagle
	dialer := &net.Dialer{Timeout: timeout}
	t1 := time.Now()
	rawConn, err := dialer.DialContext(ctx, networkForFamily("tcp", sm.Family), net.JoinHostPort(ip, port))
	sm.TCPConnectMs = float64(time.Since(t1).Microseconds()) / 1000.0
	if ctx.Err() != nil {
		if rawConn != nil {
			_ = rawConn.Close()
		}
		sm.StatusCode = "cancelled"
		return sm
	}
	if err != nil {
		sm.StatusCode = "timeout"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	if tc, ok := rawConn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}

	// 3. 强制后量子 mTLS 1.3 握手计时
	cfg := pki.EnforcePostQuantumTLS(tlsBase.Clone())
	cfg.NextProtos = []string{protocol.ALPNProbe}
	cfg.ServerName = sm.TargetHost
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	t2 := time.Now()
	tlsConn := tls.Client(rawConn, cfg)
	_ = tlsConn.SetDeadline(time.Now().Add(timeout))
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		if ctx.Err() != nil {
			sm.StatusCode = "cancelled"
			return sm
		}
		sm.StatusCode = "tls_error"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	sm.TLSHandMs = float64(time.Since(t2).Microseconds()) / 1000.0
	defer tlsConn.Close()

	// 4. 在已建立的 TLS 隧道内连续发 Echo 帧测量真实连接延迟（彻底剔除握手开销，并结合 TCP_INFO 感知真实重传丢包）
	return measureEchoOnConn(ctx, tlsConn, rawConn, sm, count, timeout)
}

// runTLSRelay 经可信中继节点 C 会合测量端到端两段 mTLS 真连接延迟（天然穿透 NAT！）。
func (e *Engine) runTLSRelay(ctx context.Context, sm model.NetProbeSample, count int, timeout time.Duration, host, port string, ticket *protocol.SignedRelayTicket, bypassDNS bool) model.NetProbeSample {
	tlsBase := e.getTLSConfig()
	if tlsBase == nil {
		sm.StatusCode = "no_tls"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	t0 := time.Now()
	ip, err := e.resolveHost(ctx, host, sm.Family, bypassDNS)
	sm.DNSMs = float64(time.Since(t0).Microseconds()) / 1000.0
	if ctx.Err() != nil {
		sm.StatusCode = "cancelled"
		return sm
	}
	if err != nil {
		sm.StatusCode = "dns_error"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	sm.ResolvedIP = ip

	t1 := time.Now()
	rawConn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, networkForFamily("tcp", sm.Family), net.JoinHostPort(ip, port))
	sm.TCPConnectMs = float64(time.Since(t1).Microseconds()) / 1000.0
	if ctx.Err() != nil {
		if rawConn != nil {
			_ = rawConn.Close()
		}
		sm.StatusCode = "cancelled"
		return sm
	}
	if err != nil {
		sm.StatusCode = "relay_unreachable"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	if tc, ok := rawConn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}

	cfg := pki.EnforcePostQuantumTLS(tlsBase.Clone())
	cfg.NextProtos = []string{protocol.ALPNRelay}
	cfg.ServerName = sm.RelayHostID
	cfg.VerifyConnection = verifyRelayPeerConn(sm.RelayHostID)
	t2 := time.Now()
	tlsConn := tls.Client(rawConn, cfg)
	_ = tlsConn.SetDeadline(time.Now().Add(timeout * 2))
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		if ctx.Err() != nil {
			sm.StatusCode = "cancelled"
			return sm
		}
		sm.StatusCode = "relay_tls_error"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	sm.TLSHandMs = float64(time.Since(t2).Microseconds()) / 1000.0
	defer tlsConn.Close()

	// 提交中继会合票据，等待对端 B 主动连入 C 完成配对
	if err := protocol.WriteJSONFrame(tlsConn, protocol.MsgRelayJoin, protocol.RelayJoinMsg{Ticket: *ticket}); err != nil {
		if ctx.Err() != nil {
			sm.StatusCode = "cancelled"
			return sm
		}
		sm.StatusCode = "relay_join_error"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	typ, payload, err := protocol.ReadFrame(tlsConn)
	if ctx.Err() != nil {
		sm.StatusCode = "cancelled"
		return sm
	}
	if err != nil || typ != protocol.MsgRelayPaired {
		sm.StatusCode = "relay_pair_failed"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	var paired protocol.RelayPairedMsg
	if json.Unmarshal(payload, &paired) == nil {
		sm.RelayQueueMs = paired.RelayQueueMs
	}
	return measureEchoOnConn(ctx, tlsConn, rawConn, sm, count, timeout)
}

// ServeRelayProbeResponder 作为 NAT 后目标节点 B，主动连入 C 会合并响应来自 A 的 Echo 帧。
func (e *Engine) ServeRelayProbeResponder(ctx context.Context, relayAddr string, relayHostID string, ticket *protocol.SignedRelayTicket) error {
	if _, _, ok := splitEndpoint(relayAddr); !ok || ticket == nil {
		return errors.New("请检查中继地址、端口（1–65535）和会合票据")
	}
	tlsBase := e.getTLSConfig()
	if tlsBase == nil {
		return errors.New("tls config unavailable")
	}
	rawConn, err := (&net.Dialer{Timeout: 8 * time.Second}).DialContext(ctx, "tcp", relayAddr)
	if err != nil {
		return err
	}
	if tc, ok := rawConn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	cfg := pki.EnforcePostQuantumTLS(tlsBase.Clone())
	cfg.NextProtos = []string{protocol.ALPNRelay}
	cfg.ServerName = relayHostID
	cfg.VerifyConnection = verifyRelayPeerConn(relayHostID)
	tlsConn := tls.Client(rawConn, cfg)
	_ = tlsConn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		return err
	}
	defer tlsConn.Close()

	if err := protocol.WriteJSONFrame(tlsConn, protocol.MsgRelayJoin, protocol.RelayJoinMsg{Ticket: *ticket}); err != nil {
		return err
	}
	typ, _, err := protocol.ReadFrame(tlsConn)
	if err != nil || typ != protocol.MsgRelayPaired {
		return errors.New("relay pair failed")
	}
	return ServeEchoLoop(tlsConn)
}

// ServeEchoLoop 在直连或中继连接上持续响应 MsgProbeEchoReq，精确回传处理延迟。
func ServeEchoLoop(conn net.Conn) error {
	for {
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		typ, payload, err := protocol.ReadFrame(conn)
		if err != nil {
			return err
		}
		if typ != protocol.MsgProbeEchoReq {
			return nil
		}
		var req protocol.ProbeEchoReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return err
		}
		resp := protocol.ProbeEchoResp{
			Seq: req.Seq,
		}
		if err := protocol.WriteJSONFrame(conn, protocol.MsgProbeEchoResp, resp); err != nil {
			return err
		}
	}
}

func measureEchoOnConn(ctx context.Context, conn net.Conn, rawConn net.Conn, sm model.NetProbeSample, count int, timeout time.Duration) model.NetProbeSample {
	allMs := make([]float64, 0, count)
	okMs := make([]float64, 0, count)
	pad := strings.Repeat("H", 64)
	paceGap := model.ProbeGap(sm.Protocol, count)

	for i := 0; i < count; i++ {
		if ctx.Err() != nil {
			sm.StatusCode = "cancelled"
			return sm
		}
		retransBefore, hasTCPInfo := tcpTotalRetrans(rawConn)
		_ = conn.SetDeadline(time.Now().Add(timeout))
		tStart := time.Now()
		err := protocol.WriteJSONFrame(conn, protocol.MsgProbeEchoReq, protocol.ProbeEchoReq{
			Seq: uint64(i + 1), SentAtNs: tStart.UnixNano(), Padding: pad,
		})
		if err != nil {
			if ctx.Err() != nil {
				sm.StatusCode = "cancelled"
				return sm
			}
			allMs = append(allMs, -1)
			break
		}
		typ, payload, err := protocol.ReadFrame(conn)
		if ctx.Err() != nil {
			sm.StatusCode = "cancelled"
			return sm
		}
		if err != nil || typ != protocol.MsgProbeEchoResp {
			allMs = append(allMs, -1)
			break
		}
		var resp protocol.ProbeEchoResp
		if json.Unmarshal(payload, &resp) != nil || resp.Seq != uint64(i+1) {
			allMs = append(allMs, -1)
			continue
		}
		ms := float64(time.Since(tStart).Microseconds()) / 1000.0
		// 真实丢包感知：若本帧往返期间底层 TCP 发生过内核重传，则记为丢包而非假绿成功
		if hasTCPInfo {
			if retransAfter, ok := tcpTotalRetrans(rawConn); ok && retransAfter > retransBefore {
				allMs = append(allMs, -1)
				if i+1 < count {
					select {
					case <-ctx.Done():
						sm.StatusCode = "cancelled"
						return sm
					case <-time.After(paceGap):
					}
				}
				continue
			}
		}
		allMs = append(allMs, ms)
		okMs = append(okMs, ms)
		if i+1 < count {
			select {
			case <-ctx.Done():
				sm.StatusCode = "cancelled"
				return sm
			case <-time.After(paceGap):
			}
		}
	}
	if ctx.Err() != nil {
		sm.StatusCode = "cancelled"
		return sm
	}
	for len(allMs) < count {
		allMs = append(allMs, -1)
	}
	return finalizeSample(sm, allMs, okMs)
}

const maxSingleTCPingTimeout = 900 * time.Millisecond

func (e *Engine) runTCPing(ctx context.Context, sm model.NetProbeSample, host string, port, count int, timeout time.Duration, acceptRST bool, bypassDNS bool) model.NetProbeSample {
	t0 := time.Now()
	ip, err := e.resolveHost(ctx, host, sm.Family, bypassDNS)
	sm.DNSMs = float64(time.Since(t0).Microseconds()) / 1000.0
	if ctx.Err() != nil {
		sm.StatusCode = "cancelled"
		return sm
	}
	if err != nil {
		sm.StatusCode = "dns_error"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	sm.ResolvedIP = ip
	allMs := make([]float64, 0, count)
	okMs := make([]float64, 0, count)
	refusedCount := 0
	addr := net.JoinHostPort(ip, fmt.Sprint(port))
	netw := networkForFamily("tcp", sm.Family)
	// 单次 TCPing 超时严格上限 900ms（低于 Linux TCP 1000ms 初始 SYN RTO），
	// 防止首包 SYN 丢包被内核自动重传掩盖成“0% 丢包 + 1050ms~2100ms 假延迟”。
	singleTimeout := timeout
	if singleTimeout <= 0 || singleTimeout > maxSingleTCPingTimeout {
		singleTimeout = maxSingleTCPingTimeout
	}
	paceGap := model.ProbeGap(sm.Protocol, count)
	for i := 0; i < count; i++ {
		if ctx.Err() != nil {
			sm.StatusCode = "cancelled"
			return sm
		}
		tStart := time.Now()
		c, err := (&net.Dialer{Timeout: singleTimeout}).DialContext(ctx, netw, addr)
		if ctx.Err() != nil {
			if c != nil {
				_ = c.Close()
			}
			sm.StatusCode = "cancelled"
			return sm
		}
		if err != nil {
			if errors.Is(err, syscall.ECONNREFUSED) {
				refusedCount++
				if acceptRST {
					ms := float64(time.Since(tStart).Microseconds()) / 1000.0
					if ms <= 0 {
						ms = 0.001
					}
					allMs = append(allMs, ms)
					okMs = append(okMs, ms)
				} else {
					allMs = append(allMs, -1)
				}
			} else {
				allMs = append(allMs, -1)
			}
		} else {
			ms := float64(time.Since(tStart).Microseconds()) / 1000.0
			retrans, hasInfo := tcpTotalRetrans(c)
			_ = c.Close()
			// 双保险：若内核 TCP_INFO 显示握手阶段发生过重传，同样记为丢包
			if hasInfo && retrans > 0 {
				allMs = append(allMs, -1)
			} else {
				allMs = append(allMs, ms)
				okMs = append(okMs, ms)
			}
		}
		if i+1 < count {
			select {
			case <-ctx.Done():
				sm.StatusCode = "cancelled"
				return sm
			case <-time.After(paceGap):
			}
		}
	}
	if ctx.Err() != nil {
		sm.StatusCode = "cancelled"
		return sm
	}
	out := finalizeSample(sm, allMs, okMs)
	// A-11：区分端口 RST（主机可达）与真正超时丢包
	if len(okMs) == 0 && refusedCount > 0 && refusedCount == len(allMs) {
		out.StatusCode = "refused"
	}
	return out
}

func randomUint16() int {
	var b [2]byte
	if _, err := rand.Read(b[:]); err == nil {
		return int(binary.BigEndian.Uint16(b[:]))
	}
	return int(time.Now().UnixNano() & 0xffff)
}

func peerAddrIP(addr net.Addr) net.IP {
	switch v := addr.(type) {
	case *net.IPAddr:
		return v.IP
	case *net.UDPAddr:
		return v.IP
	default:
		return nil
	}
}

type icmpPacketConn interface {
	ReadFrom(b []byte) (int, net.Addr, error)
	WriteTo(b []byte, dst net.Addr) (int, error)
	Close() error
}

func defaultICMPListen(network, address string) (icmpPacketConn, error) {
	return icmp.ListenPacket(network, address)
}

type icmpSocketKey struct {
	network    string
	listenAddr string
}

type icmpWaiterKey struct {
	dst netip.Addr
	id  uint16
	seq uint16
}

type icmpReply struct {
	recvAt time.Time
}

// sharedICMPSocket 为同一 (network, listenAddr) 维护惰性初始化的共享 raw ICMP 连接与单读分发协程，
// 避免并发 raw ICMP 探针创建多个原始套接字并被全部回包广播唤醒；遇到致命读错后自动清理并在下次探测重建。
type sharedICMPSocket struct {
	network    string
	listenAddr string
	protoNum   int
	repType    icmp.Type
	listenFn   func(network, address string) (icmpPacketConn, error)
	idSeq      atomic.Uint32

	dialMu  sync.Mutex
	mu      sync.Mutex
	conn    icmpPacketConn
	gen     uint64
	closed  bool
	waiters map[icmpWaiterKey]chan icmpReply
}

func newSharedICMPSocket(network, listenAddr string, protoNum int, repType icmp.Type, listenFn func(string, string) (icmpPacketConn, error)) *sharedICMPSocket {
	s := &sharedICMPSocket{
		network:    network,
		listenAddr: listenAddr,
		protoNum:   protoNum,
		repType:    repType,
		listenFn:   listenFn,
		waiters:    make(map[icmpWaiterKey]chan icmpReply),
	}
	s.idSeq.Store(uint32(randomUint16()))
	return s
}

func (s *sharedICMPSocket) nextID() uint16 {
	for {
		if id := uint16(s.idSeq.Add(1)); id != 0 {
			return id
		}
	}
}

func (s *sharedICMPSocket) hasActiveConn() bool {
	s.mu.Lock()
	active := !s.closed && s.conn != nil
	s.mu.Unlock()
	return active
}

func (s *sharedICMPSocket) getOrDial() (icmpPacketConn, uint64, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, 0, net.ErrClosed
	}
	if s.conn != nil {
		pc, gen := s.conn, s.gen
		s.mu.Unlock()
		return pc, gen, nil
	}
	s.mu.Unlock()

	s.dialMu.Lock()
	defer s.dialMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, 0, net.ErrClosed
	}
	if s.conn != nil {
		pc, gen := s.conn, s.gen
		s.mu.Unlock()
		return pc, gen, nil
	}
	s.mu.Unlock()

	pc, err := s.listenFn(s.network, s.listenAddr)
	if err != nil {
		return nil, 0, err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = pc.Close()
		return nil, 0, net.ErrClosed
	}
	s.gen++
	gen := s.gen
	s.conn = pc
	if s.waiters == nil {
		s.waiters = make(map[icmpWaiterKey]chan icmpReply)
	}
	s.mu.Unlock()

	go s.readLoop(pc, gen)
	return pc, gen, nil
}

func (s *sharedICMPSocket) readLoop(pc icmpPacketConn, gen uint64) {
	rb := make([]byte, 2048)
	for {
		n, peer, err := pc.ReadFrom(rb)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			s.invalidateConn(gen, pc)
			return
		}
		recvAt := time.Now()
		peerAddr, ok := netip.AddrFromSlice(peerAddrIP(peer))
		if !ok {
			continue
		}
		rm, err := icmp.ParseMessage(s.protoNum, rb[:n])
		if err != nil || rm.Type != s.repType {
			continue
		}
		body, ok := rm.Body.(*icmp.Echo)
		if !ok {
			continue
		}
		key := icmpWaiterKey{
			dst: peerAddr.Unmap(),
			id:  uint16(body.ID),
			seq: uint16(body.Seq),
		}
		s.mu.Lock()
		var ch chan icmpReply
		if s.conn == pc && s.gen == gen && s.waiters != nil {
			ch = s.waiters[key]
			if ch != nil {
				delete(s.waiters, key)
			}
		}
		s.mu.Unlock()
		if ch != nil {
			ch <- icmpReply{recvAt: recvAt}
		}
	}
}

func (s *sharedICMPSocket) invalidateConn(gen uint64, pc icmpPacketConn) {
	s.mu.Lock()
	var oldWaiters map[icmpWaiterKey]chan icmpReply
	matched := s.conn == pc && s.gen == gen
	if matched {
		s.conn = nil
		oldWaiters = s.waiters
		if !s.closed {
			s.waiters = make(map[icmpWaiterKey]chan icmpReply)
		} else {
			s.waiters = nil
		}
	}
	s.mu.Unlock()

	if pc != nil {
		_ = pc.Close()
	}
	for _, ch := range oldWaiters {
		close(ch)
	}
}

func (s *sharedICMPSocket) close() error {
	s.mu.Lock()
	s.closed = true
	pc := s.conn
	s.conn = nil
	oldWaiters := s.waiters
	s.waiters = nil
	s.mu.Unlock()

	for _, ch := range oldWaiters {
		close(ch)
	}
	if pc != nil {
		return pc.Close()
	}
	return nil
}

func (s *sharedICMPSocket) registerWaiter(key icmpWaiterKey, ch chan icmpReply) (icmpPacketConn, uint64, error) {
	for attempt := 0; attempt < 2; attempt++ {
		pc, gen, err := s.getOrDial()
		if err != nil {
			return nil, 0, err
		}
		s.mu.Lock()
		if !s.closed && s.conn == pc && s.gen == gen {
			if s.waiters == nil {
				s.waiters = make(map[icmpWaiterKey]chan icmpReply)
			}
			s.waiters[key] = ch
			s.mu.Unlock()
			return pc, gen, nil
		}
		s.mu.Unlock()
	}
	return nil, 0, net.ErrClosed
}

func (s *sharedICMPSocket) removeWaiter(key icmpWaiterKey, ch chan icmpReply) {
	s.mu.Lock()
	if s.waiters != nil && s.waiters[key] == ch {
		delete(s.waiters, key)
	}
	s.mu.Unlock()
}

func isFatalICMPWriteErr(err error) bool {
	return errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.EBADF) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ENOTCONN)
}

func (s *sharedICMPSocket) roundTrip(ctx context.Context, dst netip.Addr, dstAddr net.Addr, id, seq uint16, wb []byte, timeout time.Duration) (float64, bool, error) {
	key := icmpWaiterKey{dst: dst.Unmap(), id: id, seq: seq}
	ch := make(chan icmpReply, 1)
	pc, gen, err := s.registerWaiter(key, ch)
	if err != nil {
		return 0, false, err
	}
	defer s.removeWaiter(key, ch)

	tStart := time.Now()
	if _, werr := pc.WriteTo(wb, dstAddr); werr != nil {
		if isFatalICMPWriteErr(werr) {
			s.invalidateConn(gen, pc)
		}
		return 0, false, nil
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return 0, false, ctx.Err()
	case rep, ok := <-ch:
		if !ok {
			return 0, false, nil
		}
		ms := float64(rep.recvAt.Sub(tStart).Microseconds()) / 1000.0
		if ms < 0 {
			ms = 0
		}
		return ms, true, nil
	case <-timer.C:
		return 0, false, nil
	}
}

func (e *Engine) runICMP(ctx context.Context, sm model.NetProbeSample, host string, count int, timeout time.Duration, bypassDNS bool) model.NetProbeSample {
	return e.runICMPWithSource(ctx, sm, host, "", count, timeout, bypassDNS)
}

func (e *Engine) runICMPWithSource(ctx context.Context, sm model.NetProbeSample, host, sourceIP string, count int, timeout time.Duration, bypassDNS bool) model.NetProbeSample {
	ipStr, err := e.resolveHost(ctx, host, sm.Family, bypassDNS)
	if ctx.Err() != nil {
		sm.StatusCode = "cancelled"
		return sm
	}
	if err != nil {
		sm.StatusCode = "dns_error"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	sm.ResolvedIP = ipStr
	dstIP := net.ParseIP(ipStr)
	dstAddrIP, validDst := netip.AddrFromSlice(dstIP)
	if !validDst {
		sm.StatusCode = "dns_error"
		sm.TimeoutCount = count
		sm.LossPct = 100
		return sm
	}
	dstAddrIP = dstAddrIP.Unmap()
	isV6 := dstAddrIP.Is6()

	udpNet, rawNet, listenAddr := "udp4", "ip4:icmp", "0.0.0.0"
	protoNum := 1
	var reqType icmp.Type = ipv4.ICMPTypeEcho
	var repType icmp.Type = ipv4.ICMPTypeEchoReply
	if isV6 {
		udpNet, rawNet, listenAddr = "udp6", "ip6:ipv6-icmp", "::"
		protoNum = 58
		reqType = ipv6.ICMPTypeEchoRequest
		repType = ipv6.ICMPTypeEchoReply
	}
	if trimmedSrc := strings.TrimSpace(sourceIP); trimmedSrc != "" {
		listenAddr = trimmedSrc
	}

	rawSock, rawAllowed := e.getSharedRawICMPSocket(rawNet, listenAddr, protoNum, repType)
	var udpPC *icmp.PacketConn
	useSharedRaw := rawAllowed && rawSock.hasActiveConn()
	if !useSharedRaw {
		// 非特权 UDP ICMP 套接字由内核按绑定端口独立隔离回包，保持独立 socket 语义；
		// 仅当回退特权 raw ICMP 时按 (network, listenAddr) 复用共享 socket 与单读分发协程。
		if c, err := icmp.ListenPacket(udpNet, listenAddr); err == nil {
			udpPC = c
		} else if rawAllowed {
			if _, _, rerr := rawSock.getOrDial(); rerr == nil {
				useSharedRaw = true
			}
		}
	}
	// 严格遵循 v3.0 实测结论：ICMP 权限受限（如 HKG / 256MiB LXC）诚实上报 icmp_unavailable，绝不画成 100% 丢包！
	if udpPC == nil && !useSharedRaw {
		sm.StatusCode = "icmp_unavailable"
		return sm
	}
	if udpPC != nil {
		defer udpPC.Close()
	}

	if useSharedRaw {
		id := rawSock.nextID()
		seqBase := uint16(randomUint16() & 0x7fff)
		dst := &net.IPAddr{IP: dstIP}
		allMs := make([]float64, 0, count)
		okMs := make([]float64, 0, count)
		for i := 0; i < count; i++ {
			if ctx.Err() != nil {
				sm.StatusCode = "cancelled"
				return sm
			}
			seq := seqBase + uint16(i) + 1
			msg := icmp.Message{
				Type: reqType, Code: 0,
				Body: &icmp.Echo{ID: int(id), Seq: int(seq), Data: []byte("HOSTMOON-PING")},
			}
			wb, err := msg.Marshal(nil)
			if err != nil {
				allMs = append(allMs, -1)
				continue
			}
			ms, got, rerr := rawSock.roundTrip(ctx, dstAddrIP, dst, id, seq, wb, timeout)
			if ctx.Err() != nil || errors.Is(rerr, context.Canceled) {
				sm.StatusCode = "cancelled"
				return sm
			}
			if got {
				allMs = append(allMs, ms)
				okMs = append(okMs, ms)
			} else {
				allMs = append(allMs, -1)
			}
			if i+1 < count {
				select {
				case <-ctx.Done():
					sm.StatusCode = "cancelled"
					return sm
				case <-time.After(model.ProbeGap(model.ProbeICMP, count)):
				}
			}
		}
		if ctx.Err() != nil {
			sm.StatusCode = "cancelled"
			return sm
		}
		return finalizeSample(sm, allMs, okMs)
	}

	// A-10：非特权 udp ping 沿用每轮随机 ID 与随机 Seq 起点
	dst := &net.UDPAddr{IP: dstIP}
	id := randomUint16()
	seqBase := randomUint16() & 0x7fff
	allMs := make([]float64, 0, count)
	okMs := make([]float64, 0, count)
	rb := make([]byte, 1500)

	for i := 0; i < count; i++ {
		if ctx.Err() != nil {
			sm.StatusCode = "cancelled"
			return sm
		}
		seq := (seqBase + i + 1) & 0xffff
		msg := icmp.Message{
			Type: reqType, Code: 0,
			Body: &icmp.Echo{ID: id, Seq: seq, Data: []byte("HOSTMOON-PING")},
		}
		wb, err := msg.Marshal(nil)
		if err != nil {
			allMs = append(allMs, -1)
			continue
		}
		tStart := time.Now()
		_ = udpPC.SetDeadline(time.Now().Add(timeout))
		if _, err := udpPC.WriteTo(wb, dst); err != nil {
			allMs = append(allMs, -1)
			continue
		}
		got := false
		for {
			if ctx.Err() != nil {
				sm.StatusCode = "cancelled"
				return sm
			}
			n, peer, err := udpPC.ReadFrom(rb)
			if err != nil {
				break
			}
			if pip := peerAddrIP(peer); pip != nil && dstIP != nil && !pip.Equal(dstIP) {
				continue
			}
			rm, err := icmp.ParseMessage(protoNum, rb[:n])
			if err == nil && rm.Type == repType {
				if body, ok := rm.Body.(*icmp.Echo); ok && body.Seq == seq {
					ms := float64(time.Since(tStart).Microseconds()) / 1000.0
					allMs = append(allMs, ms)
					okMs = append(okMs, ms)
					got = true
					break
				}
			}
		}
		if !got {
			allMs = append(allMs, -1)
		}
		if i+1 < count {
			select {
			case <-ctx.Done():
				sm.StatusCode = "cancelled"
				return sm
			case <-time.After(model.ProbeGap(model.ProbeICMP, count)):
			}
		}
	}
	if ctx.Err() != nil {
		sm.StatusCode = "cancelled"
		return sm
	}
	return finalizeSample(sm, allMs, okMs)
}

func finalizeSample(sm model.NetProbeSample, allMs, okMs []float64) model.NetProbeSample {
	sm.SentCount = len(allMs)
	sm.SuccessCount = len(okMs)
	sm.TimeoutCount = sm.SentCount - sm.SuccessCount
	if sm.SentCount > 0 {
		sm.LossPct = float64(sm.TimeoutCount) * 100.0 / float64(sm.SentCount)
		sm.AvailPct = float64(sm.SuccessCount) * 100.0 / float64(sm.SentCount)
	}
	sm.RawSamplesBlob = model.EncodeRawSamplesUs(allMs)
	if len(okMs) == 0 {
		sm.StatusCode = "timeout"
		return sm
	}
	sort.Float64s(okMs)
	sm.MinMs = okMs[0]
	sm.MaxMs = okMs[len(okMs)-1]
	var sum float64
	for _, v := range okMs {
		sum += v
	}
	sm.MeanMs = sum / float64(len(okMs))
	var m2 float64
	for _, v := range okMs {
		d := v - sm.MeanMs
		m2 += d * d
	}
	sm.M2 = m2
	sm.StdDevMs = math.Sqrt(m2 / float64(len(okMs)))
	p95Idx := int(math.Ceil(float64(len(okMs))*0.95)) - 1
	if p95Idx < 0 {
		p95Idx = 0
	}
	sm.P95Ms = okMs[p95Idx]
	sm.HistBuckets = model.BuildHistBuckets(okMs)
	if sm.LossPct > 0 {
		sm.StatusCode = "degraded"
	} else {
		sm.StatusCode = "ok"
	}
	return sm
}

type dnsResolver interface {
	LookupIP(ctx context.Context, network, host string) ([]net.IP, error)
	LookupCNAME(ctx context.Context, host string) (string, error)
}

type dnsCacheKey struct {
	family string
	host   string
}

type dnsCacheEntry struct {
	ip        string
	err       error
	expiresAt time.Time
}

type dnsFlightCall struct {
	done chan struct{}
	ip   string
	err  error
}

// probeDNSCache 为周期拨测提供有界正/负 DNS 缓存与同 key singleflight 去重，避免重复查询拖慢探测 worker。
type probeDNSCache struct {
	posTTL     time.Duration
	negTTL     time.Duration
	maxEntries int
	nowFn      func() time.Time

	mu      sync.Mutex
	entries map[dnsCacheKey]dnsCacheEntry
	flights map[dnsCacheKey]*dnsFlightCall
}

func newProbeDNSCache(posTTL, negTTL time.Duration, maxEntries int) *probeDNSCache {
	if maxEntries <= 0 {
		maxEntries = dnsCacheMaxEntries
	}
	return &probeDNSCache{
		posTTL:     posTTL,
		negTTL:     negTTL,
		maxEntries: maxEntries,
		nowFn:      time.Now,
		entries:    make(map[dnsCacheKey]dnsCacheEntry),
		flights:    make(map[dnsCacheKey]*dnsFlightCall),
	}
}

func (c *probeDNSCache) resolve(ctx context.Context, resolver dnsResolver, host, family string, bypass bool) (string, error) {
	trimmed := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(host), "["), "]")
	if trimmed == "" || net.ParseIP(trimmed) != nil || bypass {
		return resolveByFamilyWithResolver(ctx, resolver, trimmed, family)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	normFam := "ipv4"
	if family == "ipv6" {
		normFam = "ipv6"
	}
	key := dnsCacheKey{
		family: normFam,
		host:   strings.ToLower(strings.TrimSuffix(trimmed, ".")),
	}

	now := c.nowFn()
	c.mu.Lock()
	if entry, ok := c.entries[key]; ok {
		if now.Before(entry.expiresAt) {
			c.mu.Unlock()
			return entry.ip, entry.err
		}
		delete(c.entries, key)
	}
	call, inFlight := c.flights[key]
	if !inFlight {
		call = &dnsFlightCall{done: make(chan struct{})}
		c.flights[key] = call
	}
	c.mu.Unlock()

	if !inFlight {
		go func() {
			lookupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dnsFlightTimeout)
			defer cancel()
			var (
				ip  string
				err error
			)
			defer func() {
				if r := recover(); r != nil {
					ip = ""
					err = fmt.Errorf("dns lookup panic: %v", r)
				}
				call.ip = ip
				call.err = err
				doneAt := c.nowFn()
				c.mu.Lock()
				delete(c.flights, key)
				if !errors.Is(err, context.Canceled) {
					ttl := c.posTTL
					if err != nil {
						ttl = c.negTTL
					}
					c.storeLocked(key, dnsCacheEntry{ip: ip, err: err, expiresAt: doneAt.Add(ttl)}, doneAt)
				}
				c.mu.Unlock()
				close(call.done)
			}()
			ip, err = resolveByFamilyWithResolver(lookupCtx, resolver, trimmed, normFam)
		}()
	}

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-call.done:
		return call.ip, call.err
	}
}

func (c *probeDNSCache) storeLocked(key dnsCacheKey, entry dnsCacheEntry, now time.Time) {
	if _, exists := c.entries[key]; !exists && len(c.entries) >= c.maxEntries {
		for k, v := range c.entries {
			if !now.Before(v.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= c.maxEntries {
			var oldestKey dnsCacheKey
			var oldestAt time.Time
			first := true
			for k, v := range c.entries {
				if first || v.expiresAt.Before(oldestAt) {
					oldestKey = k
					oldestAt = v.expiresAt
					first = false
				}
			}
			if !first {
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[key] = entry
}

func isDNSNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

func resolveByFamilyWithResolver(ctx context.Context, resolver dnsResolver, host, family string) (string, error) {
	host = strings.TrimSpace(host)
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	if host == "" {
		return "", errors.New("empty target host")
	}
	if ip := net.ParseIP(host); ip != nil {
		isV4 := ip.To4() != nil
		if family == "ipv6" && isV4 {
			return "", fmt.Errorf("address %s is IPv4, does not match requested ipv6", host)
		}
		if family == "ipv4" && !isV4 {
			return "", fmt.Errorf("address %s is IPv6, does not match requested ipv4", host)
		}
		return ip.String(), nil
	}
	netw := "ip4"
	if family == "ipv6" {
		netw = "ip6"
	}
	pickMatch := func(ips []net.IP) (string, bool) {
		for _, ip := range ips {
			if ip == nil {
				continue
			}
			isV4 := ip.To4() != nil
			if family == "ipv6" && !isV4 {
				return ip.String(), true
			}
			if family != "ipv6" && isV4 {
				return ip.String(), true
			}
		}
		return "", false
	}

	ips, firstErr := resolver.LookupIP(ctx, netw, host)
	if firstErr == nil && len(ips) > 0 {
		if matched, ok := pickMatch(ips); ok {
			return matched, nil
		}
	}
	if isDNSNotFound(firstErr) {
		return "", fmt.Errorf("dns lookup %s (%s) failed: %w", host, netw, firstErr)
	}

	// 显式沿 CNAME 链最多跟踪 8 跳（兜底处理部分精简 stub resolver 无法直接展开跨区多跳 CNAME 的场景）
	cur := strings.TrimSuffix(host, ".")
	visited := map[string]bool{strings.ToLower(cur): true}
	lastErr := firstErr
	for hop := 0; hop < 8; hop++ {
		cname, cerr := resolver.LookupCNAME(ctx, cur)
		if cerr != nil {
			lastErr = cerr
			break
		}
		next := strings.TrimSuffix(strings.TrimSpace(cname), ".")
		if next == "" || strings.EqualFold(next, cur) {
			break
		}
		key := strings.ToLower(next)
		if visited[key] {
			break
		}
		visited[key] = true
		cur = next
		if ips, err := resolver.LookupIP(ctx, netw, cur); err == nil && len(ips) > 0 {
			if matched, ok := pickMatch(ips); ok {
				return matched, nil
			}
		} else if err != nil {
			lastErr = err
			if isDNSNotFound(err) {
				break
			}
		}
	}
	if lastErr != nil {
		return "", fmt.Errorf("dns lookup %s (%s) failed: %v", host, netw, lastErr)
	}
	return "", fmt.Errorf("dns lookup %s (%s) returned no matching %s address", host, netw, family)
}

func networkForFamily(base, family string) string {
	if family == "ipv6" {
		return base + "6"
	}
	return base + "4"
}

func verifyRelayPeerConn(expectedRelayID string) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if err := pki.VerifyPostQuantumTLS(cs); err != nil {
			return err
		}
		if len(cs.PeerCertificates) == 0 {
			return errors.New("relay presented no certificate")
		}
		peer, err := pki.ExtractPeerIdentity(cs.PeerCertificates[0])
		if err != nil {
			return fmt.Errorf("relay peer identity invalid: %w", err)
		}
		if expectedRelayID == "" || peer.HostID != expectedRelayID {
			return fmt.Errorf("relay peer host_id mismatch: got %q want %q", peer.HostID, expectedRelayID)
		}
		return nil
	}
}
