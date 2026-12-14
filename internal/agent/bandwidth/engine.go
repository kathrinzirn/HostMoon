package bandwidth

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"hostmoon/internal/agent/netprobe"
	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

const (
	bwFrameHello byte = 1 // payload: utf8 session_id (<= 128B)
	bwFrameGo    byte = 2 // payload: empty (sync start of transfer)
	bwFrameData  byte = 3 // payload: raw chunk (1..128 KiB)
	bwFrameEnd   byte = 4 // payload: uint64 total_sent + uint8 budget_reached (9B)
	bwFrameAck   byte = 5 // payload: uint64 recv_bytes + uint64 duration_ms (16B)

	bwChunkSize          = 128 * 1024
	bwMaxFramePayload    = 256 * 1024
	bwHeaderSize         = 5
	bwMaxPendingSlots    = 16
	bwDefaultMaxBytes    = 4 * 1024 * 1024 * 1024  // 4 GiB
	bwHardMaxBytes       = 32 * 1024 * 1024 * 1024 // 32 GiB
	bwBudgetSafetyMargin = 2 * 1024 * 1024         // 留出 2 MiB 给数据帧头与 END/ACK，不触发中继硬切断
	bwWaitAcceptTimeout  = 30 * time.Second
	bwDialTimeout        = 15 * time.Second
	bwDrainTimeout       = 45 * time.Second
	bwAckPeerCloseGrace  = 3 * time.Second
)

// deterministicChunk 预填充确定性不可压缩伪随机载荷（xorshift64*），零运行时分配。
var deterministicChunk = func() []byte {
	buf := make([]byte, bwChunkSize)
	var x uint64 = 0x9e3779b97f4a7c15
	for i := 0; i+8 <= len(buf); i += 8 {
		x ^= x >> 12
		x ^= x << 25
		x ^= x >> 27
		binary.LittleEndian.PutUint64(buf[i:i+8], x*0x2545f4914f6cdd1d)
	}
	return buf
}()

type listenSlot struct {
	sessionID  string
	peerHostID string
	connCh     chan net.Conn
	expiresAt  time.Time
	closed     bool
}

// UDPBindResolver 根据请求的协议族返回允许临时独占绑定的 (network, bindAddr)。
type UDPBindResolver func(family string) (network, bindAddr string, err error)

type activeBWTask struct {
	cancel   context.CancelFunc
	protocol string
}

// Engine 实现内置纯 Go 单线程 Agent TLS / UDP 带宽测量引擎（支持直连 mTLS/UDP 与中继会合）。
type Engine struct {
	getTLSConfig    func() *tls.Config
	udpBindResolver UDPBindResolver

	mu          sync.Mutex
	slots       map[string]*listenSlot
	activeTasks map[string]activeBWTask
}

func NewEngine(getTLSConfig func() *tls.Config) *Engine {
	return &Engine{
		getTLSConfig: getTLSConfig,
		slots:        make(map[string]*listenSlot),
		activeTasks:  make(map[string]activeBWTask),
	}
}

// SetUDPBindResolver 注入基于运行中入站端点与本地策略的 UDP 绑定地址解析器。
func (e *Engine) SetUDPBindResolver(fn UDPBindResolver) {
	e.mu.Lock()
	e.udpBindResolver = fn
	e.mu.Unlock()
}

func (e *Engine) resolveUDPBind(family string) (string, string, error) {
	e.mu.Lock()
	fn := e.udpBindResolver
	e.mu.Unlock()
	if fn == nil {
		return "", "", errors.New("当前节点未开启入站监听，无法启动 UDP 测速")
	}
	return fn(family)
}

// ActiveCount 返回当前正在执行的带宽测速阶段数（供升级排空统计）。
func (e *Engine) ActiveCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.activeTasks)
}

// CancelAll 立即取消当前 Agent 上所有活跃的带宽测速任务（用于控制面断连或升级排空）。
func (e *Engine) CancelAll() {
	e.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(e.activeTasks))
	for _, t := range e.activeTasks {
		cancels = append(cancels, t.cancel)
	}
	e.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// CancelAllUDP 立即取消当前所有活跃的 UDP 带宽测速阶段并关闭关联 UDP 套接字（用于入站策略热收紧或监听变更）。
func (e *Engine) CancelAllUDP() {
	e.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(e.activeTasks))
	for _, t := range e.activeTasks {
		if t.protocol == "udp" {
			cancels = append(cancels, t.cancel)
		}
	}
	e.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// HandleInboundConn 处理来自 InboundServer（ALPNBandwidth）的直连测速入站 mTLS 连接。
// 该方法必须校验一次性预登记槽位与对端证书 HostID，校验不通过立即关闭连接。
func (e *Engine) HandleInboundConn(conn net.Conn, peer pki.PeerIdentity) {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	kind, payload, err := readSmallFrame(conn, 256)
	if err != nil || kind != bwFrameHello || len(payload) == 0 || len(payload) > 128 {
		_ = conn.Close()
		return
	}
	sessionID := string(payload)

	now := time.Now()
	e.mu.Lock()
	e.gcExpiredSlotsLocked(now)
	slot, ok := e.slots[sessionID]
	if !ok || slot.closed || slot.peerHostID != peer.HostID {
		e.mu.Unlock()
		_ = conn.Close()
		return
	}
	// 在同一把锁下完成一次性消费、关闭槽并原子投递，彻底消除交接与清理竞态导致的 FD 泄漏
	slot.closed = true
	delete(e.slots, sessionID)
	_ = conn.SetDeadline(time.Time{})
	delivered := false
	select {
	case slot.connCh <- conn:
		delivered = true
	default:
	}
	e.mu.Unlock()
	if !delivered {
		_ = conn.Close()
	}
}

func (e *Engine) gcExpiredSlotsLocked(now time.Time) {
	for sid, sl := range e.slots {
		if now.After(sl.expiresAt) {
			sl.closed = true
			delete(e.slots, sid)
		}
	}
}

func (e *Engine) registerSlot(sessionID, peerHostID string, ttl time.Duration) (*listenSlot, error) {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.gcExpiredSlotsLocked(now)
	if len(e.slots) >= bwMaxPendingSlots {
		return nil, errors.New("too many pending bandwidth test slots")
	}
	if _, exists := e.slots[sessionID]; exists {
		return nil, errors.New("duplicate bandwidth session_id")
	}
	sl := &listenSlot{
		sessionID:  sessionID,
		peerHostID: peerHostID,
		connCh:     make(chan net.Conn, 1),
		expiresAt:  now.Add(ttl),
	}
	e.slots[sessionID] = sl
	return sl, nil
}

func (e *Engine) cleanupSlot(sessionID string, sl *listenSlot) {
	var leftover net.Conn
	e.mu.Lock()
	sl.closed = true
	if cur, ok := e.slots[sessionID]; ok && cur == sl {
		delete(e.slots, sessionID)
	}
	select {
	case leftover = <-sl.connCh:
	default:
	}
	e.mu.Unlock()
	if leftover != nil {
		_ = leftover.Close()
	}
}

// HandleControlStream 在独立的 Yamux 控制子流上执行单个带宽测量阶段（forward 或 reverse）。
// 参数 parentCtx 仅用于控制会话断开级联取消；每个阶段拥有独立的 phaseCtx、单写者与主动关 socket 取消路径。
func (e *Engine) HandleControlStream(parentCtx context.Context, stream io.ReadWriteCloser, firstReq protocol.BandwidthCtrlMsg) {
	defer stream.Close()

	// 严格单写者：controlCh 承载 ready/final，progressSlot 承载非阻塞最新进度快照
	writer := newCtrlWriter(stream)
	defer writer.close()

	proto := firstReq.Protocol
	if proto == "" {
		proto = "tcp"
	}
	sendFinalError := func(req protocol.BandwidthCtrlMsg, msg string) {
		writer.sendCritical(protocol.BandwidthCtrlMsg{
			Kind:      "final",
			TestID:    req.TestID,
			SessionID: req.SessionID,
			Phase:     req.Phase,
			Protocol:  proto,
			Error:     msg,
		})
	}

	if firstReq.Kind != "prepare" {
		sendFinalError(firstReq, fmt.Sprintf("unexpected initial bandwidth ctrl kind: %q", firstReq.Kind))
		return
	}
	if proto != "tcp" && proto != "udp" {
		sendFinalError(firstReq, fmt.Sprintf("unsupported bandwidth protocol: %q", firstReq.Protocol))
		return
	}
	if firstReq.SessionID == "" || (firstReq.DataRole != "sender" && firstReq.DataRole != "receiver") {
		sendFinalError(firstReq, "invalid bandwidth prepare request")
		return
	}
	durSec := firstReq.DurationSec
	if durSec == 0 {
		durSec = 10
	}
	validDur := durSec == 10 || durSec == 30 || durSec == 60
	if !validDur {
		sendFinalError(firstReq, fmt.Sprintf("不支持的测速时长: %ds（仅允许 10s / 30s / 60s）", durSec))
		return
	}
	maxBytes := firstReq.MaxBytes
	if maxBytes <= 0 {
		maxBytes = bwDefaultMaxBytes
	}
	if maxBytes > bwHardMaxBytes {
		maxBytes = bwHardMaxBytes
	}

	// 单阶段硬截止：发数时长 + 建连/会合/排空预算（容纳低速高缓冲跨洋链路 45s 排空）
	hardTimeout := time.Duration(durSec)*time.Second + 70*time.Second
	phaseCtx, phaseCancel := context.WithTimeout(parentCtx, hardTimeout)
	defer phaseCancel()

	// 本地原子互斥：单台 Agent 同一时刻只允许运行一个带宽测速阶段，防止重叠任务挤爆带宽或端口冲突
	taskKey := firstReq.TestID + ":" + firstReq.SessionID
	e.mu.Lock()
	if len(e.activeTasks) > 0 {
		e.mu.Unlock()
		sendFinalError(firstReq, "当前节点已有进行中的带宽测速任务，请稍候")
		return
	}
	e.activeTasks[taskKey] = activeBWTask{cancel: phaseCancel, protocol: proto}
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.activeTasks, taskKey)
		e.mu.Unlock()
	}()

	// 追踪当前活跃数据连接，取消时立即 Close 唤醒阻塞中的拨号/会合/读写
	var connMu sync.Mutex
	var activeConn net.Conn
	setActiveConn := func(c net.Conn) {
		connMu.Lock()
		activeConn = c
		cancelled := phaseCtx.Err() != nil
		connMu.Unlock()
		if cancelled && c != nil {
			_ = c.Close()
		}
	}
	closeActiveConn := func() {
		connMu.Lock()
		c := activeConn
		activeConn = nil
		connMu.Unlock()
		if c != nil {
			_ = c.Close()
		}
	}
	defer closeActiveConn()

	// phaseCtx 终止时立即关闭底层数据 socket
	stopWatch := context.AfterFunc(phaseCtx, closeActiveConn)
	defer stopWatch()

	// 控制流独立读协程：监听控制面发来的 finish / cancel 帧或流 EOF
	finishCh := make(chan struct{}, 1)
	go func() {
		for {
			typ, payload, err := protocol.ReadFrame(stream)
			if err != nil {
				// 对端关闭控制流（EOF 或断流），立刻取消阶段
				phaseCancel()
				return
			}
			if typ != protocol.MsgBandwidthCtrl {
				continue
			}
			var ctrl protocol.BandwidthCtrlMsg
			if err := json.Unmarshal(payload, &ctrl); err != nil {
				continue
			}
			// 严格校验控制帧归属的 TestID / SessionID / Phase / Protocol（Astra P0-5）
			if ctrl.TestID != firstReq.TestID || ctrl.SessionID != firstReq.SessionID {
				continue
			}
			if ctrl.Phase != "" && ctrl.Phase != firstReq.Phase {
				continue
			}
			if ctrl.Protocol != "" && !strings.EqualFold(strings.TrimSpace(ctrl.Protocol), proto) {
				continue
			}
			switch ctrl.Kind {
			case "finish":
				select {
				case finishCh <- struct{}{}:
				default:
				}
			case "cancel":
				phaseCancel()
				return
			}
		}
	}()

	// 若选择直连 UDP 模式，复用本控制流、取消、原子互斥与单写者基础设施进入三步握手与 Pacing 数据面
	if proto == "udp" {
		e.handleUDPPhase(phaseCtx, firstReq, durSec, maxBytes, finishCh, writer)
		return
	}

	// 1. 建立 TCP/mTLS 数据连接（直连监听 / 直连拨号 / 中继会合）
	var (
		dataConn    net.Conn
		handshakeMs float64
		err         error
	)

	switch firstReq.Role {
	case "listen":
		if firstReq.PeerHostID == "" {
			sendFinalError(firstReq, "missing peer_host_id for listen role")
			return
		}
		slot, rerr := e.registerSlot(firstReq.SessionID, firstReq.PeerHostID, bwWaitAcceptTimeout+10*time.Second)
		if rerr != nil {
			sendFinalError(firstReq, rerr.Error())
			return
		}
		defer e.cleanupSlot(firstReq.SessionID, slot)

		// 显式 Ready 握手：告知控制面监听槽已就绪，允许拨号方启动（明确携带协议标识）
		if !writer.sendCritical(protocol.BandwidthCtrlMsg{
			Kind:      "ready",
			TestID:    firstReq.TestID,
			SessionID: firstReq.SessionID,
			Phase:     firstReq.Phase,
			Protocol:  "tcp",
		}) {
			return
		}

		waitTimer := time.NewTimer(bwWaitAcceptTimeout)
		select {
		case dataConn = <-slot.connCh:
			waitTimer.Stop()
		case <-waitTimer.C:
			sendFinalError(firstReq, "等待对端建立测速连接超时")
			return
		case <-phaseCtx.Done():
			waitTimer.Stop()
			sendFinalError(firstReq, cancelReason(phaseCtx))
			return
		}
		setActiveConn(dataConn)
		// 发送 GO 同步双方起跑点
		if err = writeControlFrame(dataConn, bwFrameGo, nil); err != nil {
			sendFinalError(firstReq, fmt.Sprintf("发送测速起跑同步帧失败: %v", err))
			return
		}

	case "dial":
		if firstReq.PeerHostID == "" || firstReq.PeerAddr == "" {
			sendFinalError(firstReq, "missing peer_host_id or peer_addr for dial role")
			return
		}
		t0 := time.Now()
		dataConn, err = e.dialDirect(phaseCtx, firstReq.Family, firstReq.PeerAddr, firstReq.PeerHostID)
		if err != nil {
			sendFinalError(firstReq, fmt.Sprintf("直连测速建连失败: %v", err))
			return
		}
		setActiveConn(dataConn)
		if err = writeControlFrame(dataConn, bwFrameHello, []byte(firstReq.SessionID)); err != nil {
			sendFinalError(firstReq, fmt.Sprintf("发送测速会话握手失败: %v", err))
			return
		}
		_ = dataConn.SetReadDeadline(time.Now().Add(10 * time.Second))
		kind, _, rerr := readSmallFrame(dataConn, 64)
		_ = dataConn.SetReadDeadline(time.Time{})
		if rerr != nil || kind != bwFrameGo {
			sendFinalError(firstReq, fmt.Sprintf("等待对端测速就绪确认失败: %v", rerr))
			return
		}
		handshakeMs = float64(time.Since(t0).Microseconds()) / 1000.0

	case "relay_init", "relay_resp":
		if firstReq.RelayHostID == "" || firstReq.RelayAddr == "" || firstReq.RelayTicket == nil {
			sendFinalError(firstReq, "missing relay info or ticket")
			return
		}
		t0 := time.Now()
		dataConn, err = e.dialRelay(phaseCtx, firstReq.Family, firstReq.RelayAddr, firstReq.RelayHostID, *firstReq.RelayTicket, setActiveConn)
		if err != nil {
			sendFinalError(firstReq, fmt.Sprintf("中继测速建连失败: %v", err))
			return
		}
		// 会合成功后由 relay_init 发 HELLO，relay_resp 校验后回 GO，精准对齐数据阶段起点
		if firstReq.Role == "relay_init" {
			if err = writeControlFrame(dataConn, bwFrameHello, []byte(firstReq.SessionID)); err != nil {
				sendFinalError(firstReq, fmt.Sprintf("中继测速握手发送失败: %v", err))
				return
			}
			_ = dataConn.SetReadDeadline(time.Now().Add(15 * time.Second))
			kind, _, rerr := readSmallFrame(dataConn, 64)
			_ = dataConn.SetReadDeadline(time.Time{})
			if rerr != nil || kind != bwFrameGo {
				sendFinalError(firstReq, fmt.Sprintf("等待中继对端同步失败: %v", rerr))
				return
			}
		} else {
			_ = dataConn.SetReadDeadline(time.Now().Add(15 * time.Second))
			kind, payload, rerr := readSmallFrame(dataConn, 256)
			_ = dataConn.SetReadDeadline(time.Time{})
			if rerr != nil || kind != bwFrameHello || string(payload) != firstReq.SessionID {
				sendFinalError(firstReq, fmt.Sprintf("中继对端会话校验失败: %v", rerr))
				return
			}
			if err = writeControlFrame(dataConn, bwFrameGo, nil); err != nil {
				sendFinalError(firstReq, fmt.Sprintf("发送中继同步帧失败: %v", err))
				return
			}
		}
		handshakeMs = float64(time.Since(t0).Microseconds()) / 1000.0

	default:
		sendFinalError(firstReq, fmt.Sprintf("unsupported bandwidth role: %q", firstReq.Role))
		return
	}

	// 2. 执行单向数据发送或接收（零分配热路径）
	var finalMsg protocol.BandwidthCtrlMsg
	if firstReq.DataRole == "sender" {
		finalMsg = e.runSender(phaseCtx, dataConn, firstReq, durSec, maxBytes, handshakeMs)
	} else {
		finalMsg = e.runReceiver(phaseCtx, dataConn, firstReq, durSec, maxBytes, handshakeMs, writer)
	}

	// 3. 关闭数据连接并发送唯一终态帧
	closeActiveConn()
	writer.sendCritical(finalMsg)
}

func (e *Engine) dialDirect(ctx context.Context, family, addr, peerHostID string) (*tls.Conn, error) {
	return e.dialTLS(ctx, family, addr, peerHostID, protocol.ALPNBandwidth)
}

func (e *Engine) dialRelay(ctx context.Context, family, addr, relayHostID string, ticket protocol.SignedRelayTicket, onConn func(net.Conn)) (*tls.Conn, error) {
	tc, err := e.dialTLS(ctx, family, addr, relayHostID, protocol.ALPNRelay)
	if err != nil {
		return nil, err
	}
	// TLS 建成后立即绑定到任务取消句柄，等待中继配对期间收到取消可毫秒级关闭 socket 唤醒
	if onConn != nil {
		onConn(tc)
	}
	_ = tc.SetDeadline(time.Now().Add(20 * time.Second))
	if err := protocol.WriteJSONFrame(tc, protocol.MsgRelayJoin, protocol.RelayJoinMsg{Ticket: ticket}); err != nil {
		_ = tc.Close()
		return nil, err
	}
	typ, payload, err := protocol.ReadFrame(tc)
	if err != nil {
		_ = tc.Close()
		return nil, fmt.Errorf("read relay pair response: %w", err)
	}
	if typ == protocol.MsgRelayError {
		var rerr protocol.RelayErrorMsg
		_ = json.Unmarshal(payload, &rerr)
		_ = tc.Close()
		return nil, fmt.Errorf("relay rejected: %s", rerr.Error)
	}
	if typ != protocol.MsgRelayPaired {
		_ = tc.Close()
		return nil, fmt.Errorf("unexpected relay response type %d", typ)
	}
	_ = tc.SetDeadline(time.Time{})
	return tc, nil
}

func (e *Engine) dialTLS(ctx context.Context, family, addr, expectedHostID, alpn string) (*tls.Conn, error) {
	baseCfg := e.getTLSConfig()
	if baseCfg == nil {
		return nil, errors.New("agent tls config unavailable")
	}
	network := "tcp"
	switch family {
	case "ipv4":
		network = "tcp4"
	case "ipv6":
		network = "tcp6"
	}
	dialCtx, cancel := context.WithTimeout(ctx, bwDialTimeout)
	defer cancel()

	var d net.Dialer
	rawConn, err := d.DialContext(dialCtx, network, addr)
	if err != nil {
		return nil, err
	}
	if tc, ok := rawConn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	tlsCfg := pki.EnforcePostQuantumTLS(baseCfg.Clone())
	tlsCfg.ServerName = expectedHostID
	tlsCfg.NextProtos = []string{alpn}

	tc := tls.Client(rawConn, tlsCfg)
	if err := tc.HandshakeContext(dialCtx); err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	cs := tc.ConnectionState()
	if err := pki.VerifyPostQuantumTLS(cs); err != nil {
		_ = tc.Close()
		return nil, err
	}
	if len(cs.PeerCertificates) == 0 {
		_ = tc.Close()
		return nil, errors.New("peer presented no certificate")
	}
	peer, err := pki.ExtractPeerIdentity(cs.PeerCertificates[0])
	if err != nil || peer.HostID != expectedHostID {
		_ = tc.Close()
		return nil, fmt.Errorf("peer certificate identity mismatch: expected %s", expectedHostID)
	}
	return tc, nil
}

// runSender 按单调时钟发满 durSec 秒或触及 maxBytes 后发送 END 并等待接收端 ACK。
// 绝不使用短 WriteDeadline 停发，避免 Go crypto/tls 写超时置 corrupt 损坏后续 END 帧。
func (e *Engine) runSender(ctx context.Context, conn net.Conn, req protocol.BandwidthCtrlMsg, durSec int, maxBytes int64, handshakeMs float64) protocol.BandwidthCtrlMsg {
	res := protocol.BandwidthCtrlMsg{
		Kind:        "final",
		TestID:      req.TestID,
		SessionID:   req.SessionID,
		Phase:       req.Phase,
		Protocol:    "tcp",
		HandshakeMs: handshakeMs,
	}

	// 握手与同步完成后采发送端初始内核统计
	startStats := netprobe.ReadTCPConnStats(conn)
	prevRetrans := startStats.TotalRetrans

	// 留出 2 MiB 给帧头、END 和 ACK，确保在中继限流预算内有序停发
	payloadLimit := maxBytes
	if payloadLimit > bwBudgetSafetyMargin*2 {
		payloadLimit -= bwBudgetSafetyMargin
	} else if payloadLimit > 0 {
		payloadLimit = payloadLimit * 9 / 10
		if payloadLimit < 64*1024 {
			payloadLimit = 64 * 1024
		}
	}

	frameBuf := make([]byte, bwHeaderSize+bwChunkSize)
	frameBuf[0] = bwFrameData
	copy(frameBuf[bwHeaderSize:], deterministicChunk)

	duration := time.Duration(durSec) * time.Second
	start := time.Now()
	lastRetrTick := start
	var (
		totalSent     int64
		budgetReached bool
		retrPerSec    []model.BandwidthIntervalPoint
		secIdx        int
	)

	for {
		if ctx.Err() != nil {
			res.Error = cancelReason(ctx)
			fillSenderStats(&res, conn, startStats)
			res.Bytes = totalSent
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
		now := time.Now()
		if now.Sub(start) >= duration {
			break
		}
		chunk := int64(bwChunkSize)
		if payloadLimit > 0 {
			remain := payloadLimit - totalSent
			if remain <= 0 {
				budgetReached = true
				break
			}
			if remain < chunk {
				chunk = remain
			}
		}
		binary.BigEndian.PutUint32(frameBuf[1:5], uint32(chunk))
		if err := writeAll(conn, frameBuf[:bwHeaderSize+chunk]); err != nil {
			if ctx.Err() != nil {
				res.Error = cancelReason(ctx)
			} else {
				res.Error = fmt.Sprintf("发送数据中断: %v", err)
			}
			fillSenderStats(&res, conn, startStats)
			res.Bytes = totalSent
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
		totalSent += chunk

		// 每秒在内存中顺手采样一次本秒重传增量（不阻塞、不走网络）
		if after := time.Now(); after.Sub(lastRetrTick) >= time.Second {
			secIdx++
			st := netprobe.ReadTCPConnStats(conn)
			var deltaPtr *int64
			if startStats.HasRetrans && st.HasRetrans {
				var d int64
				if st.TotalRetrans >= prevRetrans {
					d = int64(st.TotalRetrans - prevRetrans)
				}
				prevRetrans = st.TotalRetrans
				deltaPtr = &d
			}
			retrPerSec = append(retrPerSec, model.BandwidthIntervalPoint{
				Second:      secIdx,
				Retransmits: deltaPtr,
			})
			lastRetrTick = after
		}
	}

	// 发送 END(totalSent, budgetReached)，由接收端排空后回复 ACK
	var endPayload [9]byte
	binary.BigEndian.PutUint64(endPayload[0:8], uint64(totalSent))
	if budgetReached {
		endPayload[8] = 1
	}
	if err := writeControlFrame(conn, bwFrameEnd, endPayload[:]); err != nil {
		res.Error = fmt.Sprintf("发送结束帧失败: %v", err)
		fillSenderStats(&res, conn, startStats)
		res.Bytes = totalSent
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	// 等待接收端排空并回 ACK（期间单调计时直到 ACK 到达，绝不早关连接以免丢失重传尾数）
	_ = conn.SetReadDeadline(time.Now().Add(bwDrainTimeout))
	kind, ackPayload, err := readSmallFrame(conn, 64)
	_ = conn.SetReadDeadline(time.Time{})

	elapsed := time.Since(start)
	// 在关闭 socket 前精确读取发送端最终 TCP_INFO.Total_retrans 与 TCP_CONGESTION
	fillSenderStats(&res, conn, startStats)
	res.Bytes = totalSent
	res.DurationMs = elapsed.Milliseconds()
	res.BudgetReached = budgetReached
	res.Intervals = retrPerSec
	if elapsed > 0 && totalSent > 0 {
		res.AvgMbps = float64(totalSent) * 8.0 / elapsed.Seconds() / 1_000_000.0
	}

	if err != nil || kind != bwFrameAck || len(ackPayload) != 16 {
		if ctx.Err() != nil {
			res.Error = cancelReason(ctx)
		} else {
			res.Error = fmt.Sprintf("等待接收端结算确认失败: %v", err)
		}
		return res
	}
	ackedBytes := int64(binary.BigEndian.Uint64(ackPayload[0:8]))
	if ackedBytes != totalSent {
		res.Error = fmt.Sprintf("对端确认字节(%d)与发送字节(%d)不一致", ackedBytes, totalSent)
		return res
	}
	return res
}

func fillSenderStats(res *protocol.BandwidthCtrlMsg, conn net.Conn, start netprobe.TCPConnStats) {
	end := netprobe.ReadTCPConnStats(conn)
	if end.CCAlgo != "" {
		res.CCAlgo = end.CCAlgo
	} else {
		res.CCAlgo = start.CCAlgo
	}
	if start.HasRetrans && end.HasRetrans {
		var delta int64
		if end.TotalRetrans >= start.TotalRetrans {
			delta = int64(end.TotalRetrans - start.TotalRetrans)
		}
		res.Retransmits = &delta
	}
}

// runReceiver 接收有效载荷，以本机单调时钟统计每秒区间速率与最终有效吞吐。
func (e *Engine) runReceiver(ctx context.Context, conn net.Conn, req protocol.BandwidthCtrlMsg, durSec int, maxBytes int64, handshakeMs float64, writer *ctrlWriter) protocol.BandwidthCtrlMsg {
	res := protocol.BandwidthCtrlMsg{
		Kind:        "final",
		TestID:      req.TestID,
		SessionID:   req.SessionID,
		Phase:       req.Phase,
		Protocol:    "tcp",
		HandshakeMs: handshakeMs,
	}

	var hdr [bwHeaderSize]byte
	recvBuf := make([]byte, bwMaxFramePayload)

	start := time.Now()
	lastTick := start
	var (
		totalBytes    int64
		lastBytes     int64
		seq           uint64
		secIdx        int
		peakMbps      float64
		budgetReached bool
		intervals     []model.BandwidthIntervalPoint
	)

	// 接收上限允许略大于发送端预算（容纳协议收尾），防恶意发端无限刷流量
	recvCap := maxBytes + 8*1024*1024

	for {
		if ctx.Err() != nil {
			res.Error = cancelReason(ctx)
			break
		}
		if _, err := io.ReadFull(conn, hdr[:]); err != nil {
			if ctx.Err() != nil {
				res.Error = cancelReason(ctx)
			} else {
				res.Error = fmt.Sprintf("接收数据中断: %v", err)
			}
			break
		}
		kind := hdr[0]
		length := int(binary.BigEndian.Uint32(hdr[1:5]))
		if length > len(recvBuf) {
			res.Error = fmt.Sprintf("收到非法数据帧长度: %d", length)
			break
		}
		if length > 0 {
			if _, err := io.ReadFull(conn, recvBuf[:length]); err != nil {
				if ctx.Err() != nil {
					res.Error = cancelReason(ctx)
				} else {
					res.Error = fmt.Sprintf("读取数据帧载荷中断: %v", err)
				}
				break
			}
		}

		switch kind {
		case bwFrameData:
			totalBytes += int64(length)
			if maxBytes > 0 && totalBytes > recvCap {
				res.Error = "超出阶段安全流量上限"
				break
			}
			now := time.Now()
			if elapsed := now.Sub(lastTick); elapsed >= time.Second {
				secIdx++
				deltaBytes := totalBytes - lastBytes
				mbps := float64(deltaBytes) * 8.0 / elapsed.Seconds() / 1_000_000.0
				if mbps > peakMbps {
					peakMbps = mbps
				}
				pt := model.BandwidthIntervalPoint{
					Second:     secIdx,
					ElapsedMs:  elapsed.Milliseconds(),
					Bytes:      deltaBytes,
					Mbps:       mbps,
					TotalBytes: totalBytes,
				}
				intervals = append(intervals, pt)
				lastTick = now
				lastBytes = totalBytes

				seq++
				ptCopy := pt
				totalElapsed := now.Sub(start)
				avgNow := 0.0
				if totalElapsed > 0 {
					avgNow = float64(totalBytes) * 8.0 / totalElapsed.Seconds() / 1_000_000.0
				}
				writer.sendProgress(protocol.BandwidthCtrlMsg{
					Kind:       "progress",
					TestID:     req.TestID,
					SessionID:  req.SessionID,
					Phase:      req.Phase,
					Protocol:   "tcp",
					Seq:        seq,
					Bytes:      totalBytes,
					DurationMs: totalElapsed.Milliseconds(),
					AvgMbps:    avgNow,
					PeakMbps:   peakMbps,
					Interval:   &ptCopy,
				})
			}

		case bwFrameEnd:
			if length != 9 {
				res.Error = fmt.Sprintf("收到非法结束帧长度: %d", length)
				break
			}
			declaredSent := int64(binary.BigEndian.Uint64(recvBuf[0:8]))
			if declaredSent != totalBytes {
				res.Error = fmt.Sprintf("接收有效载荷字节(%d)与发送声明(%d)不一致", totalBytes, declaredSent)
				break
			}
			if recvBuf[8] == 1 {
				budgetReached = true
			}
			now := time.Now()
			totalElapsed := now.Sub(start)
			// 补齐末尾非完整秒的残余数据点（若有效时长 >= 150ms 或尚无任何区间点）
			if tailElapsed := now.Sub(lastTick); (totalBytes > lastBytes && tailElapsed >= 150*time.Millisecond) || (len(intervals) == 0 && totalBytes > 0 && tailElapsed > 0) {
				secIdx++
				deltaBytes := totalBytes - lastBytes
				mbps := float64(deltaBytes) * 8.0 / tailElapsed.Seconds() / 1_000_000.0
				if mbps > peakMbps {
					peakMbps = mbps
				}
				intervals = append(intervals, model.BandwidthIntervalPoint{
					Second:     secIdx,
					ElapsedMs:  tailElapsed.Milliseconds(),
					Bytes:      deltaBytes,
					Mbps:       mbps,
					TotalBytes: totalBytes,
				})
			}

			var ack [16]byte
			binary.BigEndian.PutUint64(ack[0:8], uint64(totalBytes))
			binary.BigEndian.PutUint64(ack[8:16], uint64(maxInt64(totalElapsed.Milliseconds(), 1)))
			if werr := writeControlFrame(conn, bwFrameAck, ack[:]); werr != nil {
				res.Error = fmt.Sprintf("写出结算确认回执失败: %v", werr)
				break
			}
			// 等待发送端收到 ACK 并采样完 TCP_INFO 后主动关闭连接，避免过早 Close 引发 RST 冲掉 ACK
			_ = conn.SetReadDeadline(time.Now().Add(bwAckPeerCloseGrace))
			var drain [1]byte
			_, _ = conn.Read(drain[:])

			res.Bytes = totalBytes
			res.DurationMs = totalElapsed.Milliseconds()
			if totalElapsed > 0 {
				res.AvgMbps = float64(totalBytes) * 8.0 / totalElapsed.Seconds() / 1_000_000.0
			}
			if peakMbps < res.AvgMbps {
				peakMbps = res.AvgMbps
			}
			res.PeakMbps = peakMbps
			res.BudgetReached = budgetReached
			res.Intervals = intervals
			return res

		default:
			res.Error = fmt.Sprintf("收到未知数据帧类型: %d", kind)
		}

		if res.Error != "" {
			break
		}
	}

	totalElapsed := time.Since(start)
	res.Bytes = totalBytes
	res.DurationMs = totalElapsed.Milliseconds()
	if totalElapsed > 0 && totalBytes > 0 {
		res.AvgMbps = float64(totalBytes) * 8.0 / totalElapsed.Seconds() / 1_000_000.0
	}
	res.PeakMbps = peakMbps
	res.Intervals = intervals
	return res
}

// --- 严格单写者（防止并发写 Yamux 流导致帧头与载荷交错，进度慢读自动合并） ---

type ctrlWriter struct {
	w          io.Writer
	criticalCh chan protocol.BandwidthCtrlMsg
	progMu     sync.Mutex
	latestProg *protocol.BandwidthCtrlMsg
	progNotify chan struct{}
	stopCh     chan struct{}
	doneCh     chan struct{}
	closeOnce  sync.Once
}

func newCtrlWriter(w io.Writer) *ctrlWriter {
	cw := &ctrlWriter{
		w:          w,
		criticalCh: make(chan protocol.BandwidthCtrlMsg, 4),
		progNotify: make(chan struct{}, 1),
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
	}
	go cw.loop()
	return cw
}

func (cw *ctrlWriter) writeFrame(msg protocol.BandwidthCtrlMsg) error {
	if dl, ok := cw.w.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = dl.SetWriteDeadline(time.Now().Add(5 * time.Second))
		defer func() { _ = dl.SetWriteDeadline(time.Time{}) }()
	}
	return protocol.WriteJSONFrame(cw.w, protocol.MsgBandwidthCtrl, msg)
}

func (cw *ctrlWriter) loop() {
	defer close(cw.doneCh)
	for {
		// 优先发送 critical 帧（ready / final）
		select {
		case msg := <-cw.criticalCh:
			if err := cw.writeFrame(msg); err != nil {
				return
			}
			continue
		default:
		}

		select {
		case msg := <-cw.criticalCh:
			if err := cw.writeFrame(msg); err != nil {
				return
			}
		case <-cw.progNotify:
			cw.progMu.Lock()
			msg := cw.latestProg
			cw.latestProg = nil
			cw.progMu.Unlock()
			if msg != nil {
				if err := cw.writeFrame(*msg); err != nil {
					return
				}
			}
		case <-cw.stopCh:
			// 排空尚未写出的 critical 帧（如 final）
			for {
				select {
				case msg := <-cw.criticalCh:
					if err := cw.writeFrame(msg); err != nil {
						return
					}
				default:
					return
				}
			}
		}
	}
}

func (cw *ctrlWriter) sendCritical(msg protocol.BandwidthCtrlMsg) bool {
	select {
	case <-cw.doneCh:
		return false
	case cw.criticalCh <- msg:
		return true
	}
}

// sendProgress 非阻塞写入最新进度快照，若写协程繁忙则直接覆盖旧快照，绝不拖慢数据面。
func (cw *ctrlWriter) sendProgress(msg protocol.BandwidthCtrlMsg) {
	cw.progMu.Lock()
	m := msg
	cw.latestProg = &m
	cw.progMu.Unlock()
	select {
	case cw.progNotify <- struct{}{}:
	default:
	}
}

func (cw *ctrlWriter) close() {
	cw.closeOnce.Do(func() {
		close(cw.stopCh)
	})
	<-cw.doneCh
}

// --- 底层帧读写辅助 ---

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

func writeControlFrame(w io.Writer, kind byte, payload []byte) error {
	buf := make([]byte, bwHeaderSize+len(payload))
	buf[0] = kind
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(payload)))
	copy(buf[bwHeaderSize:], payload)
	return writeAll(w, buf)
}

func readSmallFrame(r io.Reader, maxLen int) (byte, []byte, error) {
	var hdr [bwHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	length := int(binary.BigEndian.Uint32(hdr[1:5]))
	if length < 0 || length > maxLen {
		return 0, nil, fmt.Errorf("control frame too large: %d", length)
	}
	if length == 0 {
		return hdr[0], nil, nil
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return hdr[0], buf, nil
}

func cancelReason(ctx context.Context) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "带宽测速阶段超时"
	}
	return "测速已取消"
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
