package relay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

const (
	defaultRelayIdleTimeout = 300 * time.Second // 双向均静默超过 300s 才断开，不误杀耗时 >120s 的单向 2.6 GiB 传输（P0-A）
	defaultRelayMaxLife     = 4 * time.Hour
	defaultHalfCloseGrace   = 2 * time.Second
)

// DirectDataHandler 处理通过节点身份校验的直连 mTLS 数据连接。
type DirectDataHandler func(conn net.Conn, peer pki.PeerIdentity)

// VerifyRelayTicket 统一核验中继票据的 Ed25519 签名、Purpose、RelayID、Role、ExpiresAt 及对端 mTLS 身份（边界 2, A-12）。
// 若 expectedRelayID 非空，则强制核验 tk.RelayID == expectedRelayID。
func VerifyRelayTicket(pubKeyB64 string, signed protocol.SignedRelayTicket, peer pki.PeerIdentity, expectedRelayID string, now time.Time) (protocol.RelayTicket, error) {
	return VerifyRelayTicketWithPQ(pubKeyB64, "", signed, peer, expectedRelayID, now)
}

// VerifyRelayTicketWithPQ 在配置了 CNSA 2.0 ML-DSA-87 中继公钥时，强制要求票据通过 NIST FIPS 204 ML-DSA-87 验签。
func VerifyRelayTicketWithPQ(pubKeyB64, pqPubKeyB64 string, signed protocol.SignedRelayTicket, peer pki.PeerIdentity, expectedRelayID string, now time.Time) (protocol.RelayTicket, error) {
	if pubKeyB64 == "" {
		return protocol.RelayTicket{}, errors.New("relay signing public key not configured")
	}
	if !pki.VerifyTicketPayload(pubKeyB64, signed.Payload, signed.SigB64) {
		return protocol.RelayTicket{}, errors.New("invalid relay ticket signature")
	}
	if strings.TrimSpace(pqPubKeyB64) != "" {
		if !pki.VerifyRelayTicketMLDSA87(pqPubKeyB64, signed.Payload, signed.PQSigB64) {
			return protocol.RelayTicket{}, errors.New("invalid CNSA 2.0 ML-DSA-87 relay ticket signature")
		}
	}
	var tk protocol.RelayTicket
	if err := json.Unmarshal(signed.Payload, &tk); err != nil {
		return protocol.RelayTicket{}, fmt.Errorf("malformed relay ticket payload: %w", err)
	}
	if tk.SessionID == "" {
		return protocol.RelayTicket{}, errors.New("relay ticket missing session_id")
	}
	switch tk.Purpose {
	case "transfer", "control_tunnel":
	// hm:if network
	case "tls_probe", "bw_probe":
		// hm:end
	default:
		return protocol.RelayTicket{}, fmt.Errorf("invalid relay ticket purpose: %q", tk.Purpose)
	}
	if tk.Role != "initiator" && tk.Role != "responder" {
		return protocol.RelayTicket{}, fmt.Errorf("invalid relay ticket role: %q", tk.Role)
	}
	if tk.ExpiresAt <= 0 || now.UTC().Unix() > tk.ExpiresAt {
		return protocol.RelayTicket{}, errors.New("relay ticket expired")
	}
	if expectedRelayID != "" && tk.RelayID != expectedRelayID {
		return protocol.RelayTicket{}, fmt.Errorf("relay_host_id mismatch: got %q want %q", tk.RelayID, expectedRelayID)
	}
	if tk.Role == "initiator" {
		if tk.SrcHostID == "" || peer.HostID != tk.SrcHostID {
			return protocol.RelayTicket{}, errors.New("relay initiator identity mismatch")
		}
	} else {
		if tk.DstHostID == "" || peer.HostID != tk.DstHostID {
			return protocol.RelayTicket{}, errors.New("relay responder identity mismatch")
		}
	}
	return tk, nil
}

// InboundServer 在同一端口按 ALPN 分发双出站中继会合和直连文件传输等服务。
type InboundServer struct {
	mu              sync.RWMutex
	listenAddr      string
	tlsCfg          *tls.Config
	localHostID     string
	relaySignPubB64 string
	relayPQPubB64   string // CNSA 2.0 中继票据 ML-DSA-87 公钥
	relayCapable    bool
	revokedInsts    []string
	onDirectData    DirectDataHandler
	// hm:if network
	networkHandlers
	// hm:end
	idleTimeout    time.Duration
	maxSessionLife time.Duration

	listener net.Listener
	cancel   context.CancelFunc
	isMux    bool // Opus P1-d：未开启 B2 SSH 时保持 false（原 tls.Listen 路径一字不动）
	v6Only   bool // 底层 TCP 监听套接字的真实 IPV6_V6ONLY 标志（Astra P0-1）

	sshHandler      B2SSHHandler
	b2SSHActive     bool
	peekTimeout     time.Duration
	peekBudget      *connBudget
	unauthTLSBudget *connBudget

	draining         atomic.Bool
	activeDirectData atomic.Int64

	pairMu   sync.Mutex
	pairs    map[string]*relaySlot
	consumed map[string]int64 // sessionID -> expiresAtUnix，防止已配对票据在有效期内被重放放大带宽（P1-6）
	active   int
}

type relaySlot struct {
	initConn   net.Conn
	respConn   net.Conn
	initTicket protocol.RelayTicket
	respTicket protocol.RelayTicket
	firstAt    time.Time
	done       chan struct{}
	cancelCh   chan struct{}
	cancelOnce sync.Once
}

func (rs *relaySlot) triggerCancel() {
	if rs == nil || rs.cancelCh == nil {
		return
	}
	rs.cancelOnce.Do(func() {
		close(rs.cancelCh)
	})
}

func NewInboundServer(tlsCfg *tls.Config, relaySignPubB64 string, onDirectData DirectDataHandler) *InboundServer {
	s := &InboundServer{
		tlsCfg:          tlsCfg,
		localHostID:     extractHostIDFromTLSConfig(tlsCfg),
		relaySignPubB64: relaySignPubB64,
		onDirectData:    onDirectData,
		idleTimeout:     defaultRelayIdleTimeout,
		maxSessionLife:  defaultRelayMaxLife,
		peekTimeout:     defaultPeekTimeout,
		peekBudget:      newConnBudget(defaultPeekMaxConns, defaultPeekPerIPMax, defaultBudgetBuckets),
		unauthTLSBudget: newConnBudget(defaultTLSMaxConns, defaultTLSPerIPMax, defaultBudgetBuckets),
		pairs:           make(map[string]*relaySlot),
		consumed:        make(map[string]int64),
	}
	return s
}

// SetSSHHandler 注入 B2 同端口首包分流的 SSH 处理器。
func (s *InboundServer) SetSSHHandler(h B2SSHHandler) {
	s.mu.Lock()
	s.sshHandler = h
	s.mu.Unlock()
}

// SetPeekTimeout 调整 B2 首包分类绝对超时（默认 3s，主要供测试加速验证）。
func (s *InboundServer) SetPeekTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	s.mu.Lock()
	s.peekTimeout = d
	s.mu.Unlock()
}

// SetDraining 控制升级排空模式：进入 Draining 后停止新的单边 Relay 与新 SSH 准入，
// 但允许已在等待配对的单边 Relay 完成配对。
func (s *InboundServer) SetDraining(draining bool) {
	s.draining.Store(draining)
}

func (s *InboundServer) IsDraining() bool {
	return s.draining.Load()
}

// IsB2MuxActive 返回当前监听是否处于开启 B2 SSH 复用分流的状态（未启用或关闭 B2 SSH 时为 false）。
func (s *InboundServer) IsB2MuxActive() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.listener != nil && s.isMux && s.b2SSHActive
}

// SetLocalHostID 显式设置本机 host_id（默认已从 mTLS 证书 URI SAN 自动提取）。
func (s *InboundServer) SetLocalHostID(hostID string) {
	s.mu.Lock()
	s.localHostID = hostID
	s.mu.Unlock()
}

// SetRelayPQPubKey 设置控制面下发的 CNSA 2.0 ML-DSA-87 中继票据验签公钥。
func (s *InboundServer) SetRelayPQPubKey(pubB64 string) {
	pub := strings.TrimSpace(pubB64)
	if pub == "" {
		return
	}
	s.mu.Lock()
	s.relayPQPubB64 = pub
	s.mu.Unlock()
}

// UpdateTLSConfig 在证书自动续签后平滑更新入站 mTLS 证书，无需中断已有监听端口。
func (s *InboundServer) UpdateTLSConfig(tlsCfg *tls.Config) {
	if tlsCfg == nil {
		return
	}
	s.mu.Lock()
	s.tlsCfg = tlsCfg
	if hid := extractHostIDFromTLSConfig(tlsCfg); hid != "" {
		s.localHostID = hid
	}
	s.mu.Unlock()
}

func extractHostIDFromTLSConfig(tlsCfg *tls.Config) string {
	if tlsCfg == nil || len(tlsCfg.Certificates) == 0 {
		return ""
	}
	cert := tlsCfg.Certificates[0]
	leaf := cert.Leaf
	if leaf == nil && len(cert.Certificate) > 0 {
		if parsed, err := x509.ParseCertificate(cert.Certificate[0]); err == nil {
			leaf = parsed
		}
	}
	if leaf == nil {
		return ""
	}
	id, err := pki.ExtractPeerIdentity(leaf)
	if err != nil {
		return ""
	}
	return id.HostID
}

func (s *InboundServer) ActiveRelays() int {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	return s.active
}

// PendingRelays 返回正在等待对端配对的单边 Relay 数量（用于升级排空）。
func (s *InboundServer) PendingRelays() int {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	return len(s.pairs)
}

// TotalRelays 返回活跃桥接 + 等待配对的 Relay 总数（用于升级排空）。
func (s *InboundServer) TotalRelays() int {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	return s.active + len(s.pairs)
}

// ActiveDirectData 返回当前正在处理的直连文件数据连接数。
func (s *InboundServer) ActiveDirectData() int {
	return int(s.activeDirectData.Load())
}

func (s *InboundServer) ActualListenAddr() string {
	addr, _ := s.ActualListenEndpoint()
	return addr
}

// ActualListenEndpoint 原子返回运行中的入站监听实际端点及底层套接字的 IPV6_V6ONLY 标志（Astra P0-1）。
func (s *InboundServer) ActualListenEndpoint() (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.listener == nil {
		return "", true
	}
	addr := s.listener.Addr().String()
	host, _, err := net.SplitHostPort(addr)
	if err == nil {
		if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() && ip.To4() == nil {
			// 对于 [::]:port，必须读取真实底层套接字的 IPV6_V6ONLY；若为纯 tls.Listen（非 mux）需使用底层 tcpListener
			return addr, s.v6Only
		}
	}
	return addr, false
}

// Reconfigure 支持安装前自定义端口以及运行期“先试绑定成功再热切换，失败保旧”的安全端口更新（保持纯 tls.Listen）。
func (s *InboundServer) Reconfigure(enabled, relayCapable bool, listenAddr, relaySignPub string, revokedInsts []string) error {
	return s.ReconfigureWithSSH(enabled, relayCapable, listenAddr, relaySignPub, revokedInsts, false, true)
}

// ReconfigureWithSSH 在完整保留既有 tls.Listen 路径（Opus P1-d）的基础上支持 B2 同端口首包分流与策略校验保旧：
// - b2SSHEnabled=false 且尚未切换过 mux：严格走原 tls.Listen 路径一字不动；
// - b2SSHEnabled=true：使用 net.Listen + B2 首包分流；后续在同地址开关 SSH 仅原子更新标志不重绑 socket；
// - 切换地址时先试绑新地址；若失败，仅当 keepOldOnFail=true（旧地址仍获策略允许）时保留旧监听。
func (s *InboundServer) ReconfigureWithSSH(enabled, relayCapable bool, listenAddr, relaySignPub string, revokedInsts []string, b2SSHEnabled, keepOldOnFail bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if relaySignPub != "" {
		s.relaySignPubB64 = relaySignPub
	}
	s.relayCapable = relayCapable
	s.revokedInsts = append([]string(nil), revokedInsts...)

	if !enabled || listenAddr == "" {
		s.stopListenerLocked()
		s.b2SSHActive = false
		return nil
	}

	// 地址未变化时的热更新分支（兼容配置串一致或与当前实际绑定端点一致）
	if s.listener != nil && (s.listenAddr == listenAddr || s.listener.Addr().String() == listenAddr) {
		s.listenAddr = listenAddr
		if !b2SSHEnabled && !s.isMux {
			// 未开启 SSH 的节点保持原 tls.Listen 路径一字不动
			s.b2SSHActive = false
			return nil
		}
		if s.isMux {
			// 已处于 B2 mux 监听，开关 SSH 不重绑原 socket
			s.b2SSHActive = b2SSHEnabled
			return nil
		}
		// 首次从纯 tls.Listen 切换到同端口 B2 mux：关闭旧 tls listener 后重绑裸 TCP，失败时回滚 tls.Listen
		s.stopListenerLocked()
		rawLn, err := net.Listen("tcp", listenAddr)
		if err != nil {
			if keepOldOnFail {
				if rbRaw, rerr := net.Listen("tcp", listenAddr); rerr == nil {
					rbV6Only := listenerIPV6Only(rbRaw)
					s.startListenerLocked(tls.NewListener(rbRaw, s.buildListenerTLSConfigLocked()), listenAddr, false, false, rbV6Only)
				}
			}
			return fmt.Errorf("upgrade inbound %s to b2 mux failed: %w", listenAddr, err)
		}
		v6Only := listenerIPV6Only(rawLn)
		s.startListenerLocked(rawLn, listenAddr, true, true, v6Only)
		log.Printf("[inbound] B2 mux listener active on %s (relay=%v ssh=true)", rawLn.Addr().String(), relayCapable)
		return nil
	}

	// 地址发生变化或首次监听：先试绑新端口，成功后再关闭旧监听
	rawNewLn, err := net.Listen("tcp", listenAddr)
	if err != nil {
		if !keepOldOnFail {
			s.stopListenerLocked()
			s.b2SSHActive = false
		}
		return fmt.Errorf("bind inbound %s failed (kept_old=%v): %w", listenAddr, keepOldOnFail && s.listener != nil, err)
	}
	v6Only := listenerIPV6Only(rawNewLn)
	var newLn net.Listener = rawNewLn
	if !b2SSHEnabled {
		newLn = tls.NewListener(rawNewLn, s.buildListenerTLSConfigLocked())
	}

	s.stopListenerLocked()
	s.startListenerLocked(newLn, listenAddr, b2SSHEnabled, b2SSHEnabled, v6Only)
	if b2SSHEnabled {
		log.Printf("[inbound] B2 mux listener active on %s (relay=%v ssh=true)", newLn.Addr().String(), relayCapable)
	} else {
		log.Printf("[inbound] mTLS listener active on %s (relay=%v)", newLn.Addr().String(), relayCapable)
	}
	return nil
}

func (s *InboundServer) stopListenerLocked() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if s.listener != nil {
		_ = s.listener.Close()
		s.listener = nil
		s.listenAddr = ""
		s.isMux = false
		s.v6Only = true
	}
}

func (s *InboundServer) startListenerLocked(ln net.Listener, listenAddr string, isMux, b2SSHActive, v6Only bool) {
	ctx, cancel := context.WithCancel(context.Background())
	s.listener = ln
	s.listenAddr = listenAddr
	s.cancel = cancel
	s.isMux = isMux
	s.b2SSHActive = b2SSHActive
	s.v6Only = v6Only
	if isMux {
		go s.acceptMuxLoop(ctx, ln)
	} else {
		go s.acceptLoop(ctx, ln)
	}
}

func (s *InboundServer) buildListenerTLSConfigLocked() *tls.Config {
	base := pki.EnforcePostQuantumTLS(s.tlsCfg.Clone())
	base.NextProtos = []string{
		protocol.ALPNRelay,
		// hm:if network
		protocol.ALPNProbe,
		// hm:end
		protocol.ALPNData,
		// hm:if network
		protocol.ALPNBandwidth,
		// hm:end
	}
	base.ClientAuth = tls.RequireAndVerifyClientCert
	// 动态获取最新本地证书，证书续签后无需重启监听即可向新连接出示新证书，并始终强制后量子 TLS 1.3
	base.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		s.mu.RLock()
		cur := s.tlsCfg
		s.mu.RUnlock()
		if cur == nil {
			return nil, errors.New("inbound tls config unavailable")
		}
		c := pki.EnforcePostQuantumTLS(cur.Clone())
		c.NextProtos = base.NextProtos
		c.ClientAuth = tls.RequireAndVerifyClientCert
		return c, nil
	}
	return base
}

func (s *InboundServer) Stop() {
	_ = s.Reconfigure(false, false, "", "", nil)
	s.CancelAllPendingRelays()
}

// CancelPendingRelay 立即撤销指定 SessionID 的单边待配对中继槽并关闭其连接。
func (s *InboundServer) CancelPendingRelay(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	s.pairMu.Lock()
	slot, ok := s.pairs[sessionID]
	if ok {
		delete(s.pairs, sessionID)
	}
	s.pairMu.Unlock()
	if !ok || slot == nil {
		return false
	}
	slot.triggerCancel()
	if slot.initConn != nil {
		_ = slot.initConn.Close()
	}
	if slot.respConn != nil {
		_ = slot.respConn.Close()
	}
	return true
}

// CancelAllPendingRelays 在停止监听或强制排空时立即撤销所有尚未配对的单边中继槽。
func (s *InboundServer) CancelAllPendingRelays() {
	s.pairMu.Lock()
	pending := make([]*relaySlot, 0, len(s.pairs))
	for sid, slot := range s.pairs {
		pending = append(pending, slot)
		delete(s.pairs, sid)
	}
	s.pairMu.Unlock()
	for _, slot := range pending {
		if slot == nil {
			continue
		}
		slot.triggerCancel()
		if slot.initConn != nil {
			_ = slot.initConn.Close()
		}
		if slot.respConn != nil {
			_ = slot.respConn.Close()
		}
	}
}

func (s *InboundServer) acceptLoop(ctx context.Context, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *InboundServer) acceptMuxLoop(ctx context.Context, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		// P1-8：B2 SSH 关闭后，新连接直接走原 TLS 握手，不再经过 3s Peek 与 peekBudget
		s.mu.RLock()
		sshActive := s.b2SSHActive
		var tlsCfg *tls.Config
		if !sshActive {
			tlsCfg = s.buildListenerTLSConfigLocked()
		}
		s.mu.RUnlock()
		if !sshActive {
			go s.handleTLSConn(ctx, tls.Server(conn, tlsCfg), nil)
			continue
		}
		go s.handleB2RawConn(ctx, conn)
	}
}

func (s *InboundServer) handleConn(ctx context.Context, raw net.Conn) {
	tc, ok := raw.(*tls.Conn)
	if !ok {
		_ = raw.Close()
		return
	}
	s.handleTLSConn(ctx, tc, nil)
}

func (s *InboundServer) handleTLSConn(ctx context.Context, tc *tls.Conn, releaseHandshakeBudget func()) {
	_ = tc.SetDeadline(time.Now().Add(15 * time.Second))
	err := tc.HandshakeContext(ctx)
	if releaseHandshakeBudget != nil {
		releaseHandshakeBudget()
	}
	if err != nil {
		_ = tc.Close()
		return
	}
	_ = tc.SetDeadline(time.Time{})

	cs := tc.ConnectionState()
	if err := pki.VerifyPostQuantumTLS(cs); err != nil {
		_ = tc.Close()
		return
	}
	if len(cs.PeerCertificates) == 0 {
		_ = tc.Close()
		return
	}
	peer, err := pki.ExtractPeerIdentity(cs.PeerCertificates[0])
	if err != nil {
		_ = tc.Close()
		return
	}
	s.mu.RLock()
	revoked := slices.Contains(s.revokedInsts, peer.InstallationID)
	s.mu.RUnlock()
	if revoked {
		_ = tc.Close()
		return
	}

	switch cs.NegotiatedProtocol {
	case protocol.ALPNRelay:
		s.handleRelayJoin(tc, peer)
	case protocol.ALPNData:
		s.mu.RLock()
		dh := s.onDirectData
		s.mu.RUnlock()
		s.handleDirectConn(tc, peer, dh)
	// hm:if network
	case protocol.ALPNProbe, protocol.ALPNBandwidth:
		s.handleNetworkConn(cs.NegotiatedProtocol, tc, peer)
		// hm:end
	default:
		_ = tc.Close()
	}
}

func (s *InboundServer) handleDirectConn(conn net.Conn, peer pki.PeerIdentity, handler DirectDataHandler) {
	if handler == nil {
		_ = conn.Close()
		return
	}
	s.activeDirectData.Add(1)
	defer s.activeDirectData.Add(-1)
	handler(conn, peer)
}

func (s *InboundServer) handleRelayJoin(conn *tls.Conn, peer pki.PeerIdentity) {
	s.mu.RLock()
	capable := s.relayCapable
	pubKey := s.relaySignPubB64
	pqPubKey := s.relayPQPubB64
	localHostID := s.localHostID
	idleTimeout := s.idleTimeout
	maxLife := s.maxSessionLife
	// hm:if network
	handlers := s.networkHandlers
	// hm:end
	s.mu.RUnlock()
	if !capable {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: "relay disabled on this node"})
		_ = conn.Close()
		return
	}
	if localHostID == "" {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: "relay local host identity unavailable"})
		_ = conn.Close()
		return
	}

	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	typ, payload, err := protocol.ReadFrame(conn)
	if err != nil || typ != protocol.MsgRelayJoin {
		_ = conn.Close()
		return
	}
	var join protocol.RelayJoinMsg
	if err := json.Unmarshal(payload, &join); err != nil {
		_ = conn.Close()
		return
	}
	tk, err := VerifyRelayTicketWithPQ(pubKey, pqPubKey, join.Ticket, peer, localHostID, time.Now())
	if err != nil {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: err.Error()})
		_ = conn.Close()
		return
	}
	// hm:if network
	if tk.Purpose == "bw_probe" && handlers.onBWProbeAllowed != nil && !handlers.onBWProbeAllowed() {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: "bandwidth relay disabled by local policy"})
		_ = conn.Close()
		return
	}
	// hm:end
	_ = conn.SetDeadline(time.Time{})

	now := time.Now()
	nowUnix := now.UTC().Unix()
	s.pairMu.Lock()
	// 清理已过期的已消费会话记录，拒绝已配对过的票据重放（P1-6）
	for sid, exp := range s.consumed {
		if nowUnix > exp {
			delete(s.consumed, sid)
		}
	}
	if _, replay := s.consumed[tk.SessionID]; replay {
		s.pairMu.Unlock()
		_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: "relay session already consumed"})
		_ = conn.Close()
		return
	}

	slot, exists := s.pairs[tk.SessionID]
	if !exists {
		// 升级排空期：拒绝新的单边 Relay 准入，但允许已有等待中的单边 Relay 完成配对
		if s.IsDraining() {
			s.pairMu.Unlock()
			_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: "relay draining for upgrade"})
			_ = conn.Close()
			return
		}
		slot = &relaySlot{firstAt: now, done: make(chan struct{}), cancelCh: make(chan struct{})}
		s.pairs[tk.SessionID] = slot
	} else {
		// 核对先到者与后到者的会话上下文一致（Purpose/SrcHostID/DstHostID）
		var existingTk protocol.RelayTicket
		if slot.initConn != nil {
			existingTk = slot.initTicket
		} else if slot.respConn != nil {
			existingTk = slot.respTicket
		}
		if existingTk.SessionID != "" && (existingTk.Purpose != tk.Purpose || existingTk.SrcHostID != tk.SrcHostID || existingTk.DstHostID != tk.DstHostID) {
			s.pairMu.Unlock()
			_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: "relay session context mismatch"})
			_ = conn.Close()
			return
		}
	}

	// A-12：同一 SessionID 相同 Role 重复 Join 直接拒绝并关闭新连接，绝不覆盖旧槽防 FD 泄漏
	if tk.Role == "initiator" {
		if slot.initConn != nil {
			s.pairMu.Unlock()
			_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: "duplicate initiator role for session"})
			_ = conn.Close()
			return
		}
		slot.initConn = conn
		slot.initTicket = tk
	} else {
		if slot.respConn != nil {
			s.pairMu.Unlock()
			_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: "duplicate responder role for session"})
			_ = conn.Close()
			return
		}
		slot.respConn = conn
		slot.respTicket = tk
	}
	ready := slot.initConn != nil && slot.respConn != nil
	if ready {
		delete(s.pairs, tk.SessionID)
		maxExp := tk.ExpiresAt
		if slot.initTicket.ExpiresAt > maxExp {
			maxExp = slot.initTicket.ExpiresAt
		}
		if slot.respTicket.ExpiresAt > maxExp {
			maxExp = slot.respTicket.ExpiresAt
		}
		s.consumed[tk.SessionID] = maxExp
		s.active++
	}
	s.pairMu.Unlock()

	if !ready {
		waitLimit := 45 * time.Second
		// hm:if network
		if tk.Purpose == "bw_probe" {
			waitLimit = 15 * time.Second
		}
		// hm:end
		if tk.ExpiresAt > 0 {
			remain := time.Until(time.Unix(tk.ExpiresAt, 0))
			if remain < waitLimit {
				waitLimit = remain
			}
		}
		if waitLimit < time.Second {
			waitLimit = time.Second
		}
		timer := time.NewTimer(waitLimit)
		defer timer.Stop()
		select {
		case <-slot.done:
		case <-slot.cancelCh:
			_ = conn.Close()
		case <-timer.C:
			s.pairMu.Lock()
			if cur, ok := s.pairs[tk.SessionID]; ok && cur == slot {
				delete(s.pairs, tk.SessionID)
				_ = conn.Close()
			}
			s.pairMu.Unlock()
		}
		return
	}

	defer func() {
		s.pairMu.Lock()
		s.active--
		s.pairMu.Unlock()
		close(slot.done)
	}()

	queueMs := float64(time.Since(slot.firstAt).Microseconds()) / 1000.0
	if err := protocol.WriteJSONFrame(slot.initConn, protocol.MsgRelayPaired, protocol.RelayPairedMsg{
		SessionID: tk.SessionID, PeerHostID: tk.DstHostID, RelayQueueMs: queueMs,
	}); err != nil {
		_ = slot.initConn.Close()
		_ = slot.respConn.Close()
		return
	}
	if err := protocol.WriteJSONFrame(slot.respConn, protocol.MsgRelayPaired, protocol.RelayPairedMsg{
		SessionID: tk.SessionID, PeerHostID: tk.SrcHostID, RelayQueueMs: queueMs,
	}); err != nil {
		_ = slot.initConn.Close()
		_ = slot.respConn.Close()
		return
	}

	// 计算会话绝对生命周期 deadline 与有效字节上限
	minExp := tk.ExpiresAt
	if slot.initTicket.ExpiresAt > 0 && slot.initTicket.ExpiresAt < minExp {
		minExp = slot.initTicket.ExpiresAt
	}
	if slot.respTicket.ExpiresAt > 0 && slot.respTicket.ExpiresAt < minExp {
		minExp = slot.respTicket.ExpiresAt
	}
	absDeadline := time.Unix(minExp, 0)
	if capDeadline := time.Now().Add(maxLife); absDeadline.After(capDeadline) {
		absDeadline = capDeadline
	}
	byteLimit := effectiveRelayByteLimit(slot.initTicket.MaxBytes, slot.respTicket.MaxBytes)

	var beforeClose func(toRespBytes, toInitBytes int64)
	// hm:if network
	if tk.Purpose == "bw_probe" {
		beforeClose = handlers.measureRelay(slot, tk.SessionID, localHostID)
	}
	// hm:end

	bridgeConns(slot.initConn, slot.respConn, idleTimeout, absDeadline, byteLimit, beforeClose)
}

func effectiveRelayByteLimit(a, b int64) int64 {
	var base int64
	switch {
	case a > 0 && b > 0:
		base = min(a, b)
	case a > 0:
		base = a
	case b > 0:
		base = b
	default:
		return 0
	}
	// 预留 10 MiB 给协议帧头与回执元数据
	return base + 10*1024*1024
}

const relayCopyBufSize = 128 * 1024

var relayCopyBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, relayCopyBufSize)
		return &buf
	},
}

// bridgeConns 在两条标准 mTLS 连接间执行零落盘透明内存桥接（修复 P0-A）：
// - 双向共享 lastActivity 原子时间戳：任一方向读写到任意字节即刷新，绝不腰斩持续 >120s 的单向 2.6 GiB 传输；
// - 独立 watchdog 定期检查（默认每 10s），仅当双向同时静默超过 idleTimeout（默认 300s）或到达票据绝对 deadline 时断开；
// - 任一端出错或超出字节上限立即关闭两端；正常 EOF 时执行 CloseWrite 并留出 2s 排空窗口收口，防止半开 FD 泄漏。
func bridgeConns(c1, c2 net.Conn, idleTimeout time.Duration, absDeadline time.Time, byteLimit int64, beforeClose func(toRespBytes, toInitBytes int64)) {
	if idleTimeout <= 0 {
		idleTimeout = defaultRelayIdleTimeout
	}
	var toRespBytes, toInitBytes atomic.Int64
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			if beforeClose != nil {
				beforeClose(toRespBytes.Load(), toInitBytes.Load())
			}
			_ = c1.Close()
			_ = c2.Close()
		})
	}
	defer closeBoth()

	lifeLeft := time.Until(absDeadline)
	if lifeLeft <= 0 {
		return
	}
	lifeTimer := time.AfterFunc(lifeLeft, closeBoth)
	defer lifeTimer.Stop()

	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	tickInterval := 10 * time.Second
	if sub := idleTimeout / 4; sub < tickInterval {
		tickInterval = sub
	}
	if tickInterval < 20*time.Millisecond {
		tickInterval = 20 * time.Millisecond
	}
	go func() {
		tk := time.NewTicker(tickInterval)
		defer tk.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case now := <-tk.C:
				last := time.Unix(0, lastActivity.Load())
				if now.Sub(last) >= idleTimeout {
					closeBoth()
					return
				}
			}
		}
	}()

	// 读超时统一绑定到票据绝对 deadline，空闲回收交由双向共享的 watchdog 判定
	_ = c1.SetReadDeadline(absDeadline)
	_ = c2.SetReadDeadline(absDeadline)

	updateInterval := time.Second
	if sub := idleTimeout / 4; sub < updateInterval {
		updateInterval = sub
	}
	updateIntervalNs := updateInterval.Nanoseconds()

	var wg sync.WaitGroup
	wg.Add(2)
	copyDir := func(dst, src net.Conn, counter *atomic.Int64) {
		defer wg.Done()
		bufPtr := relayCopyBufPool.Get().(*[]byte)
		defer relayCopyBufPool.Put(bufPtr)
		buf := *bufPtr
		var copied int64
		var lastTouchNs int64
		var lastWriteDLNs int64
		for {
			n, rerr := src.Read(buf)
			if n > 0 {
				now := time.Now()
				nowNs := now.UnixNano()
				if lastTouchNs == 0 || nowNs-lastTouchNs >= updateIntervalNs {
					lastActivity.Store(nowNs)
					lastTouchNs = nowNs
				}
				copied += int64(n)
				if byteLimit > 0 && copied > byteLimit {
					closeBoth()
					return
				}
				if lastWriteDLNs == 0 || nowNs-lastWriteDLNs >= updateIntervalNs {
					wdl := now.Add(idleTimeout)
					if absDeadline.Before(wdl) {
						wdl = absDeadline
					}
					_ = dst.SetWriteDeadline(wdl)
					lastWriteDLNs = nowNs
				}
				if _, werr := dst.Write(buf[:n]); werr != nil {
					closeBoth()
					return
				}
				counter.Add(int64(n))
				if afterNs := time.Now().UnixNano(); afterNs-lastTouchNs >= updateIntervalNs {
					lastActivity.Store(afterNs)
					lastTouchNs = afterNs
				}
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					if tc, ok := dst.(*tls.Conn); ok {
						_ = tc.CloseWrite()
					}
					// 给对向留极短窗口发送尾帧/回执，随后强制收口防止半开悬挂
					_ = dst.SetReadDeadline(time.Now().Add(defaultHalfCloseGrace))
					return
				}
				closeBoth()
				return
			}
		}
	}
	go copyDir(c2, c1, &toRespBytes)
	go copyDir(c1, c2, &toInitBytes)
	wg.Wait()
}
