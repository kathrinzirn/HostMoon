package bandwidth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"sync"
	"time"

	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

const (
	udpProtoVersion byte = 1

	udpKindHello     byte = 1
	udpKindChallenge byte = 2
	udpKindConfirm   byte = 3
	udpKindGo        byte = 4
	udpKindData      byte = 5
	udpKindFin       byte = 6

	udpHeaderSize         = 44 // 1B ver + 1B kind + 1B dir + 1B rsv + 8B sidHash + 8B seq + 8B tsNs + 16B hmac16
	udpPacketBytes        = 1200
	udpPayloadBytes       = udpPacketBytes - udpHeaderSize // 1156B 有效载荷；整包 1200B + 40B IPv6 + 8B UDP = 1248B <= 1280B
	udpNonceSize          = 16
	udpGoPacketBytes      = udpHeaderSize + udpNonceSize // 60B
	udpFinPacketBytes     = udpHeaderSize + 8            // 52B
	udpHandshakeTotalWait = 1500 * time.Millisecond      // 两步握手共用唯一 1.5s 绝对期限（Astra P0-4）
	udpHandshakeRetryGap  = 350 * time.Millisecond
	udpListenWaitTimeout  = 20 * time.Second
	udpDrainAfterFin      = 300 * time.Millisecond
	udpBurstPackets       = 8
)

var allowedUDPTargetMbps = map[int]bool{
	50:   true,
	100:  true,
	200:  true,
	500:  true,
	1000: true,
}

// ValidateUDPTargetMbps 校验 UDP 目标码率是否在安全白名单内。
func ValidateUDPTargetMbps(mbps int) bool {
	return allowedUDPTargetMbps[mbps]
}

func deriveUDPPhaseKey(masterKey []byte, sessionID, phase string) []byte {
	mac := hmac.New(sha256.New, masterKey)
	mac.Write([]byte("hostmoon-bw-udp-v1:"))
	mac.Write([]byte(sessionID))
	mac.Write([]byte(":"))
	mac.Write([]byte(phase))
	return mac.Sum(nil)
}

func sessionIDHash8(sessionID string) [8]byte {
	sum := sha256.Sum256([]byte(sessionID))
	var out [8]byte
	copy(out[:], sum[:8])
	return out
}

func phaseDirByte(phase string) byte {
	if phase == "reverse" {
		return 1
	}
	return 0
}

// sealUDPPacket 构造并签名 UDP 测速包；HMAC-SHA256 覆盖前 28B 全部头部字段与整包载荷，截断为 16B 标签。
func sealUDPPacket(dst []byte, phaseKey []byte, kind, dir byte, sidHash [8]byte, seq uint64, sendTsNs int64, payload []byte) []byte {
	total := udpHeaderSize + len(payload)
	if cap(dst) < total {
		dst = make([]byte, total)
	}
	buf := dst[:total]
	buf[0] = udpProtoVersion
	buf[1] = kind
	buf[2] = dir
	buf[3] = 0
	copy(buf[4:12], sidHash[:])
	binary.BigEndian.PutUint64(buf[12:20], seq)
	binary.BigEndian.PutUint64(buf[20:28], uint64(sendTsNs))
	if len(payload) > 0 {
		copy(buf[udpHeaderSize:], payload)
	}
	mac := hmac.New(sha256.New, phaseKey)
	mac.Write(buf[:28])
	mac.Write(buf[udpHeaderSize:])
	var tag [sha256.Size]byte
	mac.Sum(tag[:0])
	copy(buf[28:44], tag[:16])
	return buf
}

// verifyUDPPacket 常量时间校验 UDP 测速包的版本、会话哈希、方向与整包 16B HMAC 标签。
func verifyUDPPacket(pkt, phaseKey []byte, wantDir byte, wantSIDHash [8]byte) (kind byte, seq uint64, sendTsNs int64, payload []byte, ok bool) {
	if len(pkt) < udpHeaderSize {
		return 0, 0, 0, nil, false
	}
	if pkt[0] != udpProtoVersion || pkt[2] != wantDir || pkt[3] != 0 {
		return 0, 0, 0, nil, false
	}
	if !bytes.Equal(pkt[4:12], wantSIDHash[:]) {
		return 0, 0, 0, nil, false
	}
	mac := hmac.New(sha256.New, phaseKey)
	mac.Write(pkt[:28])
	mac.Write(pkt[udpHeaderSize:])
	var expected [sha256.Size]byte
	mac.Sum(expected[:0])
	if !hmac.Equal(pkt[28:44], expected[:16]) {
		return 0, 0, 0, nil, false
	}
	kind = pkt[1]
	seq = binary.BigEndian.Uint64(pkt[12:20])
	sendTsNs = int64(binary.BigEndian.Uint64(pkt[20:28]))
	payload = pkt[udpHeaderSize:]
	return kind, seq, sendTsNs, payload, true
}

func (e *Engine) handleUDPPhase(phaseCtx context.Context, req protocol.BandwidthCtrlMsg, durSec int, maxBytes int64, finishCh <-chan struct{}, writer *ctrlWriter) {
	sendFinalError := func(msg string) {
		writer.sendCritical(protocol.BandwidthCtrlMsg{
			Kind:      "final",
			TestID:    req.TestID,
			SessionID: req.SessionID,
			Phase:     req.Phase,
			Protocol:  "udp",
			Error:     msg,
		})
	}

	if req.Role != "listen" && req.Role != "dial" {
		sendFinalError("UDP 带宽测速仅支持直连模式")
		return
	}
	targetMbps := req.TargetMbps
	if targetMbps == 0 {
		targetMbps = 100
	}
	if !ValidateUDPTargetMbps(targetMbps) {
		sendFinalError(fmt.Sprintf("不支持的 UDP 目标码率: %d Mbps", targetMbps))
		return
	}
	masterKey, err := base64.StdEncoding.DecodeString(req.UDPKeyB64)
	if err != nil || len(masterKey) < 32 {
		sendFinalError("缺少有效的 UDP 测速会话密钥")
		return
	}

	phaseKey := deriveUDPPhaseKey(masterKey, req.SessionID, req.Phase)
	sidHash := sessionIDHash8(req.SessionID)
	dirByte := phaseDirByte(req.Phase)

	var (
		pc           net.PacketConn
		peerAddr     net.Addr
		handshakeMs  float64
		firstDataPkt []byte
		confirmEcho  []byte
	)

	if req.Role == "listen" {
		// P0-1：严格基于运行中的 B2 实际监听端点与 policy.json 解析绑定地址，绝不扩大监听网卡范围
		network, bindAddr, rerr := e.resolveUDPBind(req.Family)
		if rerr != nil {
			sendFinalError(rerr.Error())
			return
		}
		pc, err = net.ListenPacket(network, bindAddr)
		if err != nil {
			sendFinalError(fmt.Sprintf("本地 UDP 端口绑定冲突或不可用 (%s): %v", bindAddr, err))
			return
		}
	} else {
		if req.PeerAddr == "" {
			sendFinalError("缺少直连目标 UDP 地址")
			return
		}
		network := "udp4"
		if req.Family == "ipv6" {
			network = "udp6"
		}
		raddr, rerr := net.ResolveUDPAddr(network, req.PeerAddr)
		if rerr != nil {
			sendFinalError(fmt.Sprintf("解析目标 UDP 地址失败: %v", rerr))
			return
		}
		peerAddr = raddr
		pc, err = net.ListenPacket(network, ":0")
		if err != nil {
			sendFinalError(fmt.Sprintf("创建本地 UDP 套接字失败: %v", err))
			return
		}
	}

	defer pc.Close()
	if uc, ok := pc.(*net.UDPConn); ok {
		_ = uc.SetReadBuffer(4 * 1024 * 1024)
		_ = uc.SetWriteBuffer(4 * 1024 * 1024)
	}

	// 取消或超时时立即关闭 UDP 套接字，唤醒阻塞读并立刻释放端口
	var closeOnce sync.Once
	closeSocket := func() {
		closeOnce.Do(func() {
			_ = pc.Close()
		})
	}
	stopWatch := context.AfterFunc(phaseCtx, closeSocket)
	defer stopWatch()

	// 监听端仅在独占绑定 UDP 端口成功后才发送显式 Ready 握手
	if req.Role == "listen" {
		if !writer.sendCritical(protocol.BandwidthCtrlMsg{
			Kind:      "ready",
			TestID:    req.TestID,
			SessionID: req.SessionID,
			Phase:     req.Phase,
			Protocol:  "udp",
		}) {
			return
		}
		peerAddr, confirmEcho, handshakeMs, err = udpHandshakeListen(phaseCtx, pc, phaseKey, dirByte, sidHash)
		if err != nil {
			sendFinalError(err.Error())
			return
		}
	} else {
		firstDataPkt, handshakeMs, err = udpHandshakeDial(phaseCtx, pc, peerAddr, phaseKey, dirByte, sidHash)
		if err != nil {
			sendFinalError(err.Error())
			return
		}
	}

	var finalMsg protocol.BandwidthCtrlMsg
	if req.DataRole == "sender" {
		finalMsg = runUDPSender(phaseCtx, pc, peerAddr, req, phaseKey, dirByte, sidHash, durSec, targetMbps, maxBytes, handshakeMs)
	} else {
		finalMsg = runUDPReceiver(phaseCtx, pc, peerAddr, req, phaseKey, dirByte, sidHash, durSec, maxBytes, handshakeMs, firstDataPkt, confirmEcho, finishCh, writer)
	}

	closeSocket()
	writer.sendCritical(finalMsg)
}

// udpHandshakeListen 实现 RFC 9000 §8.2 三步防放大地址验证 + 双向 1200B MTU 验证：
// 1. 仅接受严格 1200B 且 HMAC 合法的 HELLO；
// 2. 回复等长 1200B CHALLENGE（1.00x <= 1x 无放大，同时验证反向 1200B MTU）；
// 3. 仅当从同一源地址收到严格 1200B 且匹配 serverNonce 的 CONFIRM 后，锁定对端并回 60B GO；
// 未通过 CONFIRM 前严格零数据发送。
func udpHandshakeListen(
	ctx context.Context,
	pc net.PacketConn,
	phaseKey []byte,
	dirByte byte,
	sidHash [8]byte,
) (net.Addr, []byte, float64, error) {
	type pendingChallenge struct {
		clientNonce [udpNonceSize]byte
		serverNonce [udpNonceSize]byte
	}
	challenges := make(map[string]pendingChallenge)
	buf := make([]byte, 2048)
	challPayload := make([]byte, udpPayloadBytes)
	challBuf := make([]byte, udpPacketBytes)
	goBuf := make([]byte, udpGoPacketBytes)
	waitStart := time.Now()
	deadline := waitStart.Add(udpListenWaitTimeout)

	for {
		if ctx.Err() != nil {
			return nil, nil, 0, errors.New(cancelReason(ctx))
		}
		if time.Now().After(deadline) {
			return nil, nil, 0, errors.New("等待对端 UDP 握手超时")
		}
		_ = pc.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			if ctx.Err() != nil {
				return nil, nil, 0, errors.New(cancelReason(ctx))
			}
			return nil, nil, 0, fmt.Errorf("UDP 握手读取失败: %w", err)
		}
		kind, _, _, payload, ok := verifyUDPPacket(buf[:n], phaseKey, dirByte, sidHash)
		if !ok {
			continue
		}
		addrKey := addr.String()

		switch kind {
		case udpKindHello:
			// 严格校验整包必须恰为 1200B，保证响应 1200B 放大倍数恒为 1.00x（<=1x）
			if n != udpPacketBytes || len(payload) != udpPayloadBytes {
				continue
			}
			ch, exists := challenges[addrKey]
			if !exists {
				if len(challenges) >= 16 {
					continue
				}
				copy(ch.clientNonce[:], payload[:udpNonceSize])
				_, _ = rand.Read(ch.serverNonce[:])
				challenges[addrKey] = ch
			} else {
				copy(ch.clientNonce[:], payload[:udpNonceSize])
				challenges[addrKey] = ch
			}
			clear(challPayload)
			copy(challPayload[:udpNonceSize], ch.clientNonce[:])
			copy(challPayload[udpNonceSize:udpNonceSize*2], ch.serverNonce[:])
			pkt := sealUDPPacket(challBuf, phaseKey, udpKindChallenge, dirByte, sidHash, 0, 0, challPayload)
			_, _ = pc.WriteTo(pkt, addr)

		case udpKindConfirm:
			if n != udpPacketBytes || len(payload) != udpPayloadBytes {
				continue
			}
			ch, exists := challenges[addrKey]
			if !exists {
				continue
			}
			if !bytes.Equal(payload[:udpNonceSize], ch.clientNonce[:]) ||
				!bytes.Equal(payload[udpNonceSize:udpNonceSize*2], ch.serverNonce[:]) {
				continue
			}
			goPkt := sealUDPPacket(goBuf, phaseKey, udpKindGo, dirByte, sidHash, 0, 0, ch.serverNonce[:])
			_, _ = pc.WriteTo(goPkt, addr)
			time.Sleep(10 * time.Millisecond)
			_, _ = pc.WriteTo(goPkt, addr)

			nonceCopy := make([]byte, udpNonceSize)
			copy(nonceCopy, ch.serverNonce[:])
			hsMs := float64(time.Since(waitStart).Microseconds()) / 1000.0
			return addr, nonceCopy, hsMs, nil
		}
	}
}

// udpHandshakeDial 执行拨号方三步握手，两步重试共用唯一 1.5s 绝对期限并验证双向 1200B 路径可达。
func udpHandshakeDial(
	ctx context.Context,
	pc net.PacketConn,
	peerAddr net.Addr,
	phaseKey []byte,
	dirByte byte,
	sidHash [8]byte,
) (firstData []byte, handshakeMs float64, err error) {
	var clientNonce [udpNonceSize]byte
	_, _ = rand.Read(clientNonce[:])

	helloPayload := make([]byte, udpPayloadBytes)
	copy(helloPayload[:udpNonceSize], clientNonce[:])
	helloPkt := sealUDPPacket(nil, phaseKey, udpKindHello, dirByte, sidHash, 0, 0, helloPayload)

	buf := make([]byte, 2048)
	t0 := time.Now()
	overallDeadline := t0.Add(udpHandshakeTotalWait)
	// 读写均受 1.5s 总绝对期限约束，防阻塞 WriteTo 突破握手窗口
	_ = pc.SetDeadline(overallDeadline)
	defer func() { _ = pc.SetDeadline(time.Time{}) }()

	// Step 1 & 2: HELLO(1200B) -> CHALLENGE(1200B)，最多重试 3 次且共用 1.5s 总期限
	var serverNonce [udpNonceSize]byte
	gotChallenge := false
	for attempt := 0; !gotChallenge && attempt < 3 && time.Now().Before(overallDeadline); attempt++ {
		if ctx.Err() != nil {
			return nil, 0, errors.New(cancelReason(ctx))
		}
		_ = pc.SetWriteDeadline(overallDeadline)
		if _, werr := pc.WriteTo(helloPkt, peerAddr); werr != nil {
			return nil, 0, fmt.Errorf("发送 UDP 握手包失败: %w", werr)
		}
		stepEnd := time.Now().Add(udpHandshakeRetryGap)
		if overallDeadline.Before(stepEnd) {
			stepEnd = overallDeadline
		}
		for time.Now().Before(stepEnd) {
			_ = pc.SetReadDeadline(stepEnd)
			n, from, rerr := pc.ReadFrom(buf)
			if rerr != nil {
				if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
					break
				}
				if ctx.Err() != nil {
					return nil, 0, errors.New(cancelReason(ctx))
				}
				return nil, 0, fmt.Errorf("UDP 握手等待响应失败: %w", rerr)
			}
			if !sameUDPAddr(from, peerAddr) || n != udpPacketBytes {
				continue
			}
			kind, _, _, payload, ok := verifyUDPPacket(buf[:n], phaseKey, dirByte, sidHash)
			if !ok {
				continue
			}
			if kind == udpKindChallenge && len(payload) == udpPayloadBytes && bytes.Equal(payload[:udpNonceSize], clientNonce[:]) {
				copy(serverNonce[:], payload[udpNonceSize:udpNonceSize*2])
				gotChallenge = true
				break
			}
		}
	}
	if !gotChallenge {
		return nil, 0, errors.New("UDP 握手超时（目标入站 UDP 端口可能未放行防火墙或 NAT，请检查放行策略或改用 TCP）")
	}

	// Step 3 & 4: CONFIRM(1200B) -> GO(60B)（与前两步共享同一 1.5s 总期限，最多重试 3 次）
	confirmPayload := make([]byte, udpPayloadBytes)
	copy(confirmPayload[:udpNonceSize], clientNonce[:])
	copy(confirmPayload[udpNonceSize:udpNonceSize*2], serverNonce[:])
	confirmPkt := sealUDPPacket(nil, phaseKey, udpKindConfirm, dirByte, sidHash, 0, 0, confirmPayload)

	for attempt := 0; attempt < 3 && time.Now().Before(overallDeadline); attempt++ {
		if ctx.Err() != nil {
			return nil, 0, errors.New(cancelReason(ctx))
		}
		_ = pc.SetWriteDeadline(overallDeadline)
		if _, werr := pc.WriteTo(confirmPkt, peerAddr); werr != nil {
			return nil, 0, fmt.Errorf("发送 UDP 确认包失败: %w", werr)
		}
		stepEnd := time.Now().Add(udpHandshakeRetryGap)
		if overallDeadline.Before(stepEnd) {
			stepEnd = overallDeadline
		}
		for time.Now().Before(stepEnd) {
			_ = pc.SetReadDeadline(stepEnd)
			n, from, rerr := pc.ReadFrom(buf)
			if rerr != nil {
				if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
					break
				}
				if ctx.Err() != nil {
					return nil, 0, errors.New(cancelReason(ctx))
				}
				return nil, 0, fmt.Errorf("UDP 确认等待失败: %w", rerr)
			}
			if !sameUDPAddr(from, peerAddr) {
				continue
			}
			kind, _, _, payload, ok := verifyUDPPacket(buf[:n], phaseKey, dirByte, sidHash)
			if !ok {
				continue
			}
			if kind == udpKindGo && n == udpGoPacketBytes && len(payload) == udpNonceSize && bytes.Equal(payload[:udpNonceSize], serverNonce[:]) {
				return nil, float64(time.Since(t0).Microseconds()) / 1000.0, nil
			}
			if kind == udpKindData && n == udpPacketBytes {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				return cp, float64(time.Since(t0).Microseconds()) / 1000.0, nil
			}
		}
	}
	return nil, 0, errors.New("UDP 握手超时（双向 1200B UDP 路径不可达或被限流）")
}

// runUDPSender 使用无积压令牌桶按 targetMbps 平滑发送 1200B 已认证 UDP 数据报。
func runUDPSender(
	ctx context.Context,
	pc net.PacketConn,
	peerAddr net.Addr,
	req protocol.BandwidthCtrlMsg,
	phaseKey []byte,
	dirByte byte,
	sidHash [8]byte,
	durSec, targetMbps int,
	maxBytes int64,
	handshakeMs float64,
) protocol.BandwidthCtrlMsg {
	res := protocol.BandwidthCtrlMsg{
		Kind:        "final",
		TestID:      req.TestID,
		SessionID:   req.SessionID,
		Phase:       req.Phase,
		Protocol:    "udp",
		HandshakeMs: handshakeMs,
	}

	bytesPerSec := float64(targetMbps) * 1_000_000.0 / 8.0
	burstBytes := float64(udpBurstPackets * udpPacketBytes)
	tokens := float64(udpPacketBytes)

	pktBuf := make([]byte, udpPacketBytes)
	payloadSrc := deterministicChunk[:udpPayloadBytes]

	duration := time.Duration(durSec) * time.Second
	start := time.Now()
	lastRefill := start

	var (
		seq           uint64
		sentPackets   int64
		sentWireBytes int64
		consecErrors  int
		budgetReached bool
	)

	for {
		if ctx.Err() != nil {
			res.Error = cancelReason(ctx)
			break
		}
		now := time.Now()
		if now.Sub(start) >= duration {
			break
		}
		if maxBytes > 0 && sentWireBytes+udpPacketBytes > maxBytes {
			budgetReached = true
			break
		}

		// 补充令牌并严格夹紧在 burstBytes 内（OS 调度停顿后绝不追发积压）
		dt := now.Sub(lastRefill).Seconds()
		if dt > 0 {
			tokens += dt * bytesPerSec
			if tokens > burstBytes {
				tokens = burstBytes
			}
			lastRefill = now
		}

		if tokens < udpPacketBytes {
			needSec := (float64(udpPacketBytes) - tokens) / bytesPerSec
			sleepDur := time.Duration(needSec * float64(time.Second))
			if sleepDur > 5*time.Millisecond {
				sleepDur = 5 * time.Millisecond
			}
			if sleepDur < 100*time.Microsecond {
				sleepDur = 100 * time.Microsecond
			}
			timer := time.NewTimer(sleepDur)
			select {
			case <-ctx.Done():
				timer.Stop()
				res.Error = cancelReason(ctx)
			case <-timer.C:
			}
			if res.Error != "" {
				break
			}
			continue
		}

		seq++
		sendTsNs := time.Since(start).Nanoseconds()
		pkt := sealUDPPacket(pktBuf, phaseKey, udpKindData, dirByte, sidHash, seq, sendTsNs, payloadSrc)
		if _, err := pc.WriteTo(pkt, peerAddr); err != nil {
			if ctx.Err() != nil {
				res.Error = cancelReason(ctx)
				break
			}
			consecErrors++
			if consecErrors >= 20 {
				res.Error = fmt.Sprintf("UDP 发送连续受阻（可能触发对端不可达或限流）: %v", err)
				break
			}
			time.Sleep(5 * time.Millisecond)
			continue
		}
		consecErrors = 0
		tokens -= udpPacketBytes
		sentPackets++
		sentWireBytes += udpPacketBytes
	}

	elapsed := time.Since(start)

	if res.Error == "" {
		var finPayload [8]byte
		binary.BigEndian.PutUint64(finPayload[:], uint64(sentPackets))
		finPkt := sealUDPPacket(nil, phaseKey, udpKindFin, dirByte, sidHash, seq, elapsed.Nanoseconds(), finPayload[:])
		for i := 0; i < 3; i++ {
			_, _ = pc.WriteTo(finPkt, peerAddr)
			if i < 2 {
				time.Sleep(40 * time.Millisecond)
			}
		}
	}

	res.Bytes = sentWireBytes // 实际发出的 UDP 整包载荷（含 44B 自定义头）
	res.SentPackets = sentPackets
	res.DurationMs = elapsed.Milliseconds()
	res.BudgetReached = budgetReached
	if elapsed > 0 && sentWireBytes > 0 {
		res.SendMbps = float64(sentWireBytes) * 8.0 / elapsed.Seconds() / 1_000_000.0
	}
	return res
}

// runUDPReceiver 严格按 1156B 有效载荷计算接收有效吞吐，按 1200B 执行预算上限；
// 支持 UDP_FIN 与控制面可靠 finish 信号触发 300ms 短排空，均值分母严格以发流结束点为准。
func runUDPReceiver(
	ctx context.Context,
	pc net.PacketConn,
	peerAddr net.Addr,
	req protocol.BandwidthCtrlMsg,
	phaseKey []byte,
	dirByte byte,
	sidHash [8]byte,
	durSec int,
	maxBytes int64,
	handshakeMs float64,
	firstDataPkt []byte,
	confirmEcho []byte,
	finishCh <-chan struct{},
	writer *ctrlWriter,
) protocol.BandwidthCtrlMsg {
	res := protocol.BandwidthCtrlMsg{
		Kind:        "final",
		TestID:      req.TestID,
		SessionID:   req.SessionID,
		Phase:       req.Phase,
		Protocol:    "udp",
		HandshakeMs: handshakeMs,
	}

	maxSeqCap := uint64(maxBytes/udpPacketBytes) + 65536
	if maxSeqCap < 100000 {
		maxSeqCap = 100000
	}
	if maxSeqCap > 25_000_000 {
		maxSeqCap = 25_000_000
	}
	seenBits := make([]uint64, (maxSeqCap>>6)+2)
	recvWireCap := maxBytes

	start := time.Now()
	lastTick := start
	hardStop := start.Add(time.Duration(durSec)*time.Second + 3*time.Second)

	var (
		totalPayloadBytes int64
		totalWireBytes    int64
		lastPayloadBytes  int64
		recvPackets       int64
		lastPkts          int64
		dupPackets        int64
		outOfOrder        int64
		maxSeq            uint64
		lastMaxSeq        uint64
		hasJitterBase     bool
		prevTransit       int64
		jitterNs          float64
		seqCtrl           uint64
		secIdx            int
		peakMbps          float64
		intervals         []model.BandwidthIntervalPoint
		finSeen           bool
		finAt             time.Time
		drainUntil        time.Time
		lastDataAt        time.Time
		goRespBuf         = make([]byte, udpGoPacketBytes)
	)

	processData := func(seq uint64, sendTsNs int64, pktLen int, now time.Time) bool {
		if pktLen != udpPacketBytes || seq == 0 || seq > maxSeqCap {
			return true
		}
		// 先按真实收到的数据报字节严格执行流量预算（包含重复包，与发端统一口径，无额外放宽）
		totalWireBytes += int64(pktLen)
		lastDataAt = now
		if maxBytes > 0 && totalWireBytes > recvWireCap {
			res.Error = "超出阶段安全流量上限"
			return false
		}
		wordIdx := seq >> 6
		bitMask := uint64(1) << (seq & 63)
		if (seenBits[wordIdx] & bitMask) != 0 {
			dupPackets++
			return true
		}
		seenBits[wordIdx] |= bitMask
		recvPackets++
		totalPayloadBytes += int64(udpPayloadBytes)
		if seq < maxSeq {
			outOfOrder++
		} else {
			maxSeq = seq
		}

		// RFC 3550 §6.4.1：按到达顺序用相邻包传输时间差计算 1/16 平滑抖动
		recvRelNs := now.Sub(start).Nanoseconds()
		transit := recvRelNs - sendTsNs
		if !hasJitterBase {
			prevTransit = transit
			hasJitterBase = true
		} else {
			d := math.Abs(float64(transit - prevTransit))
			jitterNs += (d - jitterNs) / 16.0
			prevTransit = transit
		}
		return true
	}

	if len(firstDataPkt) == udpPacketBytes {
		if kind, seq, sendTsNs, _, ok := verifyUDPPacket(firstDataPkt, phaseKey, dirByte, sidHash); ok && kind == udpKindData {
			processData(seq, sendTsNs, len(firstDataPkt), time.Now())
		}
	}

	emitTick := func(now time.Time, forceTail bool) {
		elapsed := now.Sub(lastTick)
		if !forceTail && elapsed < time.Second {
			return
		}
		if forceTail && ((totalPayloadBytes <= lastPayloadBytes && len(intervals) > 0) || elapsed < 150*time.Millisecond) {
			if len(intervals) > 0 || totalPayloadBytes == 0 || elapsed <= 0 {
				return
			}
		}
		secIdx++
		deltaBytes := totalPayloadBytes - lastPayloadBytes
		mbps := float64(deltaBytes) * 8.0 / elapsed.Seconds() / 1_000_000.0
		if mbps > peakMbps {
			peakMbps = mbps
		}
		var lossPtr *float64
		deltaPkts := recvPackets - lastPkts
		expectedPkts := int64(maxSeq - lastMaxSeq)
		if expectedPkts > 0 {
			lost := expectedPkts - deltaPkts
			if lost < 0 {
				lost = 0
			}
			lp := math.Round(float64(lost)*10000.0/float64(expectedPkts)) / 100.0
			lossPtr = &lp
		}

		pt := model.BandwidthIntervalPoint{
			Second:     secIdx,
			ElapsedMs:  elapsed.Milliseconds(),
			Bytes:      deltaBytes,
			Mbps:       mbps,
			LossPct:    lossPtr,
			TotalBytes: totalPayloadBytes,
		}
		intervals = append(intervals, pt)
		lastTick = now
		lastBytes := totalPayloadBytes
		lastPayloadBytes = lastBytes
		lastPkts = recvPackets
		lastMaxSeq = maxSeq

		if !forceTail {
			seqCtrl++
			ptCopy := pt
			totalElapsed := now.Sub(start)
			avgNow := 0.0
			if totalElapsed > 0 {
				avgNow = float64(totalPayloadBytes) * 8.0 / totalElapsed.Seconds() / 1_000_000.0
			}
			writer.sendProgress(protocol.BandwidthCtrlMsg{
				Kind:        "progress",
				TestID:      req.TestID,
				SessionID:   req.SessionID,
				Phase:       req.Phase,
				Protocol:    "udp",
				Seq:         seqCtrl,
				Bytes:       totalPayloadBytes,
				RecvPackets: recvPackets,
				DurationMs:  totalElapsed.Milliseconds(),
				AvgMbps:     avgNow,
				PeakMbps:    peakMbps,
				Interval:    &ptCopy,
			})
		}
	}

	markFin := func(at time.Time) {
		if !finSeen {
			finSeen = true
			finAt = at
			drainUntil = at.Add(udpDrainAfterFin)
		}
	}

	buf := make([]byte, 2048)
receive:
	for {
		if ctx.Err() != nil {
			res.Error = cancelReason(ctx)
			break
		}
		if finishCh != nil && !finSeen {
			select {
			case <-finishCh:
				markFin(time.Now())
			default:
			}
		}

		now := time.Now()
		emitTick(now, false)

		if finSeen && now.After(drainUntil) {
			break
		}
		if now.After(hardStop) {
			break
		}

		readDL := now.Add(80 * time.Millisecond)
		if finSeen && drainUntil.Before(readDL) {
			readDL = drainUntil
		}
		_ = pc.SetReadDeadline(readDL)
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			if ctx.Err() != nil {
				res.Error = cancelReason(ctx)
			} else {
				res.Error = fmt.Sprintf("UDP 接收中断: %v", err)
			}
			break
		}
		if !sameUDPAddr(from, peerAddr) {
			continue
		}
		recvNow := time.Now()
		kind, seq, sendTsNs, _, ok := verifyUDPPacket(buf[:n], phaseKey, dirByte, sidHash)
		if !ok {
			continue
		}
		switch kind {
		case udpKindData:
			if !processData(seq, sendTsNs, n, recvNow) {
				break receive
			}
		case udpKindConfirm:
			if n == udpPacketBytes && len(confirmEcho) == udpNonceSize {
				goPkt := sealUDPPacket(goRespBuf, phaseKey, udpKindGo, dirByte, sidHash, 0, 0, confirmEcho)
				_, _ = pc.WriteTo(goPkt, peerAddr)
			}
		case udpKindFin:
			if n == udpFinPacketBytes {
				markFin(recvNow)
			}
		}
		if res.Error != "" {
			break
		}
	}

	// 结算有效传输时长：有 FIN/控制面结束信号则取 finAt；否则若收到过包取 lastDataAt，绝不把 3s 超时死等算进分母
	effectiveEnd := time.Now()
	if finSeen {
		effectiveEnd = finAt
	} else if !lastDataAt.IsZero() && lastDataAt.After(start) {
		effectiveEnd = lastDataAt
	}
	emitTick(effectiveEnd, true)

	totalElapsed := effectiveEnd.Sub(start)
	if totalElapsed <= 0 {
		totalElapsed = time.Since(start)
	}
	res.Bytes = totalPayloadBytes
	res.RecvPackets = recvPackets
	res.OutOfOrder = outOfOrder
	res.DuplicatePackets = dupPackets
	res.DurationMs = totalElapsed.Milliseconds()
	if totalElapsed > 0 && totalPayloadBytes > 0 {
		res.AvgMbps = float64(totalPayloadBytes) * 8.0 / totalElapsed.Seconds() / 1_000_000.0
	}
	if peakMbps < res.AvgMbps {
		peakMbps = res.AvgMbps
	}
	res.PeakMbps = peakMbps
	if hasJitterBase {
		jm := math.Round((jitterNs/1_000_000.0)*100.0) / 100.0
		res.JitterMs = &jm
	}
	res.Intervals = intervals
	return res
}

func sameUDPAddr(a, b net.Addr) bool {
	if a == nil || b == nil {
		return false
	}
	ua, okA := a.(*net.UDPAddr)
	ub, okB := b.(*net.UDPAddr)
	if !okA || !okB {
		return a.String() == b.String()
	}
	return ua.Port == ub.Port && ua.IP.Equal(ub.IP)
}
