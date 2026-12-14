//go:build linux || darwin

package directssh

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/pion/webrtc/v4"
	"github.com/pkg/sftp"

	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

const (
	maxWebRTCSessions      = 16
	maxWebRTCOfferSDPBytes = 64 << 10
	maxWebRTCSTUNServers   = 4
	webrtcICEGraceTimeout  = 250 * time.Millisecond
	webrtcICEGatherTimeout = 1500 * time.Millisecond
	webrtcConnectTimeout   = 18 * time.Second
	webrtcDisconnectGrace  = 4 * time.Second
	defaultWebRTCMaxLease  = 8 * time.Hour
	hardCapWebRTCMaxLease  = 24 * time.Hour

	rtcMaxChunkBytes   = 32000
	rtcBufLowThreshold = 512 << 10
	rtcBufHighWater    = 1 << 20

	rtcPTYData    byte = 0x00
	rtcPTYControl byte = 0x01
	rtcPTYPing    byte = 0x02

	rtcSFTPReqJSON      byte = 0x10
	rtcSFTPReqChunk     byte = 0x11
	rtcSFTPRespJSON     byte = 0x20
	rtcSFTPRespChunk    byte = 0x21
	rtcSFTPRespJSONPart byte = 0x22

	rtcSFTPMaxRPCWorkers   = 8
	rtcSFTPRPCQueueCap     = 64
	rtcSFTPMaxUploads      = 8
	rtcSFTPUploadQueueCap  = 64
	rtcSFTPMaxListEntries  = 10000
	rtcSFTPDirConcurrency  = 32
	rtcSFTPDefaultReadSize = 512 << 10
	rtcSFTPMaxReadSize     = 2 << 20
	rtcSFTPMaxWriteSize    = 4 << 20
	rtcSFTPMaxDeleteDepth  = 64
	rtcSFTPMaxDeleteNodes  = 50000
)

// webrtcCompositeRunner 统一托管 WebRTC 会话的交互 PTY Shell 与伴随 SFTP 子进程，
// 确保 Revoke / Stop / 断连时一次性切断并回收全部派生进程组或 systemd scope。
type webrtcCompositeRunner struct {
	mu          sync.Mutex
	shell       *ShellSession
	sftp        *SFTPSession
	shellClosed bool
	sftpClosed  bool
}

func (r *webrtcCompositeRunner) SetShell(sh *ShellSession) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shellClosed {
		return false
	}
	r.shell = sh
	return true
}

func (r *webrtcCompositeRunner) SetSFTP(sf *SFTPSession) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sftpClosed {
		return false
	}
	r.sftp = sf
	return true
}

func (r *webrtcCompositeRunner) CloseShellIO() {
	r.mu.Lock()
	r.shellClosed = true
	sh := r.shell
	r.mu.Unlock()
	if sh != nil {
		sh.CloseIO()
	}
}

func (r *webrtcCompositeRunner) CloseSFTPIO() {
	r.mu.Lock()
	r.sftpClosed = true
	sf := r.sftp
	r.mu.Unlock()
	if sf != nil {
		sf.CloseIO()
	}
}

func (r *webrtcCompositeRunner) CloseIO() {
	r.CloseShellIO()
	r.CloseSFTPIO()
}

func (r *webrtcCompositeRunner) TerminateAndReap() bool {
	r.mu.Lock()
	r.shellClosed = true
	r.sftpClosed = true
	sh := r.shell
	sf := r.sftp
	r.mu.Unlock()

	reaped := true
	if sh != nil {
		reaped = sh.TerminateAndReap() && reaped
	}
	if sf != nil {
		reaped = sf.TerminateAndReap() && reaped
	}
	return reaped
}

// rtcDCWriter 序列化单个 DataChannel 的二进制发送并在缓冲区达到高水位时施加背压。
type rtcDCWriter struct {
	dc    *webrtc.DataChannel
	mu    sync.Mutex
	lowCh chan struct{}
}

func newRTCDCWriter(dc *webrtc.DataChannel) *rtcDCWriter {
	w := &rtcDCWriter{
		dc:    dc,
		lowCh: make(chan struct{}, 1),
	}
	dc.SetBufferedAmountLowThreshold(rtcBufLowThreshold)
	dc.OnBufferedAmountLow(func() {
		select {
		case w.lowCh <- struct{}{}:
		default:
		}
	})
	return w
}

func (w *rtcDCWriter) Send(data []byte, done <-chan struct{}) error {
	return sendDCWithBackpressure(w.dc, &w.mu, w.lowCh, data, done)
}

func sendDCWithBackpressure(dc *webrtc.DataChannel, mu *sync.Mutex, lowCh <-chan struct{}, data []byte, done <-chan struct{}) error {
	mu.Lock()
	defer mu.Unlock()
	if dc.BufferedAmount() >= rtcBufHighWater {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for dc.BufferedAmount() >= rtcBufHighWater {
			select {
			case <-done:
				return io.ErrClosedPipe
			case <-lowCh:
			case <-ticker.C:
			}
		}
	}
	select {
	case <-done:
		return io.ErrClosedPipe
	default:
	}
	return dc.Send(data)
}

type rtcUploadItem struct {
	chunk  []byte
	commit bool
	abort  bool
}

type rtcSFTPUpload struct {
	queue    chan rtcUploadItem
	stopCh   chan struct{}
	stopOnce sync.Once
	doneCh   chan struct{}
}

func (u *rtcSFTPUpload) markStopped() {
	u.stopOnce.Do(func() { close(u.stopCh) })
}

type rtcSFTPRPCItem struct {
	reqID   uint32
	payload []byte
}

type webrtcSession struct {
	server     *Server
	ac         *activeSSHConn
	pc         *webrtc.PeerConnection
	runner     *webrtcCompositeRunner
	sessionID  string
	connID     string
	targetUser string
	homeDir    string
	term       string
	cols       uint16
	rows       uint16
	remoteIP   string
	maxLease   time.Duration

	registered    atomic.Bool
	ptyAccepted   atomic.Bool
	sftpAccepted  atomic.Bool
	connectedCh   chan struct{}
	connectedOnce sync.Once
	done          chan struct{}
	closeIOOnce   sync.Once
	emitEndOnce   sync.Once

	stateMu         sync.Mutex
	disconnectGen   uint64
	disconnectTimer *time.Timer
	closeReason     string

	sftpInitMu sync.Mutex
	sftpMu     sync.Mutex
	sftpClient *sftp.Client
	sftpHome   string
	sftpClosed bool

	uploadMu      sync.Mutex
	uploads       map[uint32]*rtcSFTPUpload
	uploadsClosed bool
}

// HandleWebRTCOffer 处理经控制面 CNSA 2.0 mTLS 通道鉴权下发的 WebRTC DataChannel 直连 Offer，
// 完成本地策略与目标账户校验、ICE 候选快速收集并登记至活跃连接表，返回 SDP Answer。
func (s *Server) HandleWebRTCOffer(ctx context.Context, req protocol.SSHWebRTCOfferMsg) protocol.SSHWebRTCAnswerMsg {
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.GrantID = strings.TrimSpace(req.GrantID)
	req.SessionRef = strings.TrimSpace(req.SessionRef)
	req.TargetUser = strings.TrimSpace(req.TargetUser)
	remoteIP := cleanAuditVal(req.ClientIP, 64)

	errResp := func(msg string) protocol.SSHWebRTCAnswerMsg {
		return protocol.SSHWebRTCAnswerMsg{
			SessionID: req.SessionID,
			Error:     msg,
		}
	}

	if req.SessionID == "" || req.GrantID == "" || req.OfferSDP == "" {
		return errResp("session_id, grant_id and offer_sdp are required")
	}
	if len(req.OfferSDP) > maxWebRTCOfferSDPBytes {
		return errResp("offer_sdp exceeds maximum allowed size")
	}

	s.mu.RLock()
	enabled := s.enabled
	draining := s.draining
	ctrlOK := s.ctrlConnected
	ctrlGen := s.ctrlGen
	mode := s.mode
	allowedUsers := append([]string(nil), s.allowedUsers...)
	maxLeaseSec := s.maxLeaseSec
	allowLoopback := s.allowWebRTCLoopback
	revoked := s.isSessionRevokedLocked(req.SessionRef) || s.isSessionRevokedLocked(req.GrantID)
	_, replacing := s.webrtcSessions[req.SessionID]
	activeRTC := len(s.webrtcSessions)
	s.mu.RUnlock()

	if !enabled || mode == model.SSHModeDisabled {
		return errResp("direct ssh disabled on this agent")
	}
	if draining {
		return errResp("agent is draining for upgrade")
	}
	if !ctrlOK {
		return errResp("control session disconnected")
	}
	if revoked {
		EmitAudit(AuditEvent{
			Event: "auth_fail", GrantID: req.GrantID, SessionRef: req.SessionRef,
			HostID: s.hostID, InstID: s.instID, TargetUser: req.TargetUser, TargetUID: -1,
			RemoteIP: remoteIP, Reason: "webrtc_session_or_grant_revoked", Priority: 4,
		})
		return errResp("session or grant already revoked")
	}
	if !model.ValidSSHUsername(req.TargetUser) || !slices.Contains(allowedUsers, req.TargetUser) {
		EmitAudit(AuditEvent{
			Event: "auth_fail", GrantID: req.GrantID, SessionRef: req.SessionRef,
			HostID: s.hostID, InstID: s.instID, TargetUser: req.TargetUser, TargetUID: -1,
			RemoteIP: remoteIP, Reason: "webrtc_user_not_allowed", Priority: 4,
		})
		return errResp(fmt.Sprintf("target_user %q is not allowed by local policy", req.TargetUser))
	}
	if !replacing && activeRTC >= maxWebRTCSessions {
		return errResp("too many active webrtc sessions")
	}

	acc, err := resolveTargetAccount(req.TargetUser)
	if err != nil {
		EmitAudit(AuditEvent{
			Event: "auth_fail", GrantID: req.GrantID, SessionRef: req.SessionRef,
			HostID: s.hostID, InstID: s.instID, TargetUser: req.TargetUser, TargetUID: -1,
			RemoteIP: remoteIP, Reason: "webrtc_account_invalid", Priority: 4,
		})
		return errResp(err.Error())
	}

	now := s.nowFn()
	effMaxLease := defaultWebRTCMaxLease
	if req.MaxLeaseSec > 0 {
		effMaxLease = time.Duration(req.MaxLeaseSec) * time.Second
	} else if maxLeaseSec > 0 {
		effMaxLease = time.Duration(maxLeaseSec) * time.Second
	}
	if effMaxLease > hardCapWebRTCMaxLease {
		effMaxLease = hardCapWebRTCMaxLease
	}
	var sessionExp time.Time
	if req.SessionExpMs > 0 {
		sessionExp = time.UnixMilli(req.SessionExpMs)
		remain := sessionExp.Sub(now)
		if remain <= 0 {
			return errResp("web session already expired")
		}
		if remain < effMaxLease {
			effMaxLease = remain
		}
	}

	var se webrtc.SettingEngine
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	se.SetICETimeouts(6*time.Second, 15*time.Second, 2*time.Second)
	se.SetIncludeLoopbackCandidate(allowLoopback)
	if allowLoopback {
		// 本机回环模式只交换本地候选，避免虚拟网卡和外部路由抢占直连。
		se.SetIPFilter(net.IP.IsLoopback)
		se.SetRemoteIPFilter(net.IP.IsLoopback)
	}
	api := webrtc.NewAPI(
		webrtc.WithSettingEngine(se),
		webrtc.WithMediaEngine(&webrtc.MediaEngine{}),
	)
	pc, err := api.NewPeerConnection(webrtc.Configuration{
		ICEServers: filterSTUNServers(req.STUNServers),
	})
	if err != nil {
		return errResp("create peer connection: " + err.Error())
	}

	connID := generateWebRTCConnID()
	homeDir := acc.WorkDir
	if homeDir == "" {
		homeDir = acc.HomeDir
	}
	runner := &webrtcCompositeRunner{}
	ac := &activeSSHConn{
		connectionID:  connID,
		grantID:       req.GrantID,
		sessionRef:    req.SessionRef,
		targetUser:    acc.Username,
		targetUID:     int(acc.UID),
		remoteIP:      remoteIP,
		ctrlGen:       ctrlGen,
		createdAtUnix: now.UTC().Unix(),
		state:         connActive,
		leaseMono:     now.Add(effMaxLease),
		sessionExp:    sessionExp,
		maxLease:      effMaxLease,
		runner:        runner,
		closedCh:      make(chan struct{}),
		reapDone:      make(chan struct{}),
	}
	ws := &webrtcSession{
		server:      s,
		ac:          ac,
		pc:          pc,
		runner:      runner,
		sessionID:   req.SessionID,
		connID:      connID,
		targetUser:  acc.Username,
		homeDir:     homeDir,
		term:        sanitizeTerm(req.Term),
		cols:        clampDim(int(req.Cols), 80, 20, 400),
		rows:        clampDim(int(req.Rows), 24, 8, 200),
		remoteIP:    remoteIP,
		maxLease:    effMaxLease,
		connectedCh: make(chan struct{}),
		done:        make(chan struct{}),
		uploads:     make(map[uint32]*rtcSFTPUpload),
	}
	ac.extraClose = ws.closeIO

	var (
		candCount  atomic.Int32
		gatherDone = make(chan struct{})
		gatherOnce sync.Once
		graceOnce  sync.Once
		graceMu    sync.Mutex
		graceTimer *time.Timer
	)
	finishGather := func() {
		gatherOnce.Do(func() { close(gatherDone) })
	}
	startGrace := func() {
		graceOnce.Do(func() {
			graceMu.Lock()
			defer graceMu.Unlock()
			select {
			case <-gatherDone:
				return
			default:
			}
			graceTimer = time.AfterFunc(webrtcICEGraceTimeout, finishGather)
		})
	}
	defer func() {
		graceMu.Lock()
		if graceTimer != nil {
			graceTimer.Stop()
		}
		graceMu.Unlock()
	}()

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			finishGather()
			return
		}
		candCount.Add(1)
		if c.Typ == webrtc.ICECandidateTypeSrflx {
			startGrace()
			return
		}
		if c.Typ == webrtc.ICECandidateTypeHost && isPublicUnicastHostIP(c.Address) {
			startGrace()
		}
	})
	pc.OnDataChannel(ws.handleDataChannel)
	pc.OnConnectionStateChange(ws.handleConnStateChange)

	offer := webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  req.OfferSDP,
	}
	if err := pc.SetRemoteDescription(offer); err != nil {
		_ = pc.Close()
		return errResp("set remote description: " + err.Error())
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		_ = pc.Close()
		return errResp("create answer: " + err.Error())
	}
	if err := pc.SetLocalDescription(answer); err != nil {
		_ = pc.Close()
		return errResp("set local description: " + err.Error())
	}

	gatherTimer := time.NewTimer(webrtcICEGatherTimeout)
	select {
	case <-gatherDone:
	case <-gatherTimer.C:
	case <-ctx.Done():
		gatherTimer.Stop()
		_ = pc.Close()
		return errResp("webrtc offer canceled")
	}
	gatherTimer.Stop()

	localDesc := pc.LocalDescription()
	if localDesc == nil || localDesc.SDP == "" {
		_ = pc.Close()
		return errResp("failed to produce local sdp answer")
	}

	// 登记前在写锁内二次复核策略、撤销态与并发上限，避免 ICE 收集窗口竞态。
	var oldAC *activeSSHConn
	s.mu.Lock()
	if !s.enabled || s.mode == model.SSHModeDisabled || s.draining || !s.ctrlConnected ||
		!slices.Contains(s.allowedUsers, acc.Username) ||
		s.isSessionRevokedLocked(req.SessionRef) || s.isSessionRevokedLocked(req.GrantID) {
		s.mu.Unlock()
		_ = pc.Close()
		return errResp("webrtc admission closed during negotiation")
	}
	oldConnID, hasOld := s.webrtcSessions[req.SessionID]
	if !hasOld && len(s.webrtcSessions) >= maxWebRTCSessions {
		s.mu.Unlock()
		_ = pc.Close()
		return errResp("too many active webrtc sessions")
	}
	if hasOld {
		oldAC = s.conns[oldConnID]
	}
	s.conns[connID] = ac
	s.webrtcSessions[req.SessionID] = connID
	ws.registered.Store(true)
	s.mu.Unlock()

	if oldAC != nil {
		_, _ = oldAC.forceTerminate("replaced_by_new_offer")
	}

	EmitAudit(AuditEvent{
		Event:        "auth_ok",
		GrantID:      req.GrantID,
		ConnectionID: connID,
		SessionRef:   req.SessionRef,
		HostID:       s.hostID,
		InstID:       s.instID,
		TargetUser:   acc.Username,
		TargetUID:    int(acc.UID),
		RemoteIP:     remoteIP,
		Reason:       "transport=webrtc",
		Priority:     6,
	})

	if st := pc.ConnectionState(); st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
		go ws.terminate("webrtc_closed_before_ready")
	} else {
		go ws.watchLifecycle()
	}

	return protocol.SSHWebRTCAnswerMsg{
		SessionID:      req.SessionID,
		ConnectionID:   connID,
		AnswerSDP:      localDesc.SDP,
		HostKeyFP:      s.hostKey.Fingerprint,
		CandidateCount: int(candCount.Load()),
	}
}

// CloseWebRTCSession 按 session_id 或 grant_id 立即终止匹配的 WebRTC 直连会话并回收关联进程。
func (s *Server) CloseWebRTCSession(msg protocol.SSHWebRTCCloseMsg) bool {
	sid := strings.TrimSpace(msg.SessionID)
	gid := strings.TrimSpace(msg.GrantID)
	if sid == "" && gid == "" {
		return false
	}
	reason := strings.TrimSpace(msg.Reason)
	if reason == "" {
		reason = "closed_by_control"
	}

	seen := make(map[string]struct{}, 2)
	var targets []*activeSSHConn
	s.mu.RLock()
	if sid != "" {
		if cid, ok := s.webrtcSessions[sid]; ok {
			if ac := s.conns[cid]; ac != nil {
				seen[cid] = struct{}{}
				targets = append(targets, ac)
			}
		}
	}
	if gid != "" {
		for cid, ac := range s.conns {
			if !strings.HasPrefix(cid, "wrtc_") || ac.grantID != gid {
				continue
			}
			if _, dup := seen[cid]; dup {
				continue
			}
			seen[cid] = struct{}{}
			targets = append(targets, ac)
		}
	}
	s.mu.RUnlock()

	if len(targets) == 0 {
		return false
	}
	_, _ = s.terminateBatch(targets, reason)
	return true
}

func (ws *webrtcSession) recordCloseReason(reason string) {
	if reason == "" {
		return
	}
	ws.stateMu.Lock()
	if ws.closeReason == "" {
		ws.closeReason = reason
	}
	ws.stateMu.Unlock()
}

func (ws *webrtcSession) cancelDisconnectTimer() {
	ws.stateMu.Lock()
	ws.disconnectGen++
	if ws.disconnectTimer != nil {
		ws.disconnectTimer.Stop()
		ws.disconnectTimer = nil
	}
	ws.stateMu.Unlock()
}

func (ws *webrtcSession) handleConnStateChange(state webrtc.PeerConnectionState) {
	if !ws.registered.Load() {
		return
	}
	switch state {
	case webrtc.PeerConnectionStateConnected:
		ws.connectedOnce.Do(func() { close(ws.connectedCh) })
		ws.cancelDisconnectTimer()
	case webrtc.PeerConnectionStateDisconnected:
		ws.stateMu.Lock()
		ws.disconnectGen++
		gen := ws.disconnectGen
		if ws.disconnectTimer != nil {
			ws.disconnectTimer.Stop()
		}
		ws.disconnectTimer = time.AfterFunc(webrtcDisconnectGrace, func() {
			ws.stateMu.Lock()
			same := ws.disconnectGen == gen
			ws.stateMu.Unlock()
			if !same {
				return
			}
			select {
			case <-ws.done:
				return
			default:
			}
			if ws.pc.ConnectionState() == webrtc.PeerConnectionStateDisconnected {
				ws.terminate("webrtc_disconnected")
			}
		})
		ws.stateMu.Unlock()
	case webrtc.PeerConnectionStateFailed:
		go ws.terminate("webrtc_failed")
	case webrtc.PeerConnectionStateClosed:
		go ws.terminate("webrtc_closed")
	}
}

func (ws *webrtcSession) watchLifecycle() {
	connectTimer := time.NewTimer(webrtcConnectTimeout)
	defer connectTimer.Stop()
	connectCh := connectTimer.C

	leaseTimer := time.NewTimer(ws.maxLease)
	defer leaseTimer.Stop()

	connectedCh := ws.connectedCh
	for {
		select {
		case <-ws.done:
			return
		case <-connectedCh:
			connectTimer.Stop()
			connectCh = nil
			connectedCh = nil
		case <-connectCh:
			ws.terminate("webrtc_connect_timeout")
			return
		case <-leaseTimer.C:
			ws.terminate("lease_expired")
			return
		}
	}
}

// closeIO 挂接在 activeSSHConn.extraClose 上，保证无论由 Revoke、Stop、超时还是对端断连触发，
// 都能同步移出活跃表、切断 PTY/SFTP I/O、尽力清理未提交的临时上传文件并异步关闭 PeerConnection 与补记审计。
func (ws *webrtcSession) closeIO() {
	ws.closeIOOnce.Do(func() {
		ws.recordCloseReason("revoked_or_closed")
		ws.cancelDisconnectTimer()
		ws.server.removeActiveConn(ws.connID)
		close(ws.done)
		ws.runner.CloseShellIO()
		ws.abortAndCleanupUploads(time.Second)
		ws.closeSFTPClient()
		ws.runner.CloseSFTPIO()
		go func() {
			_ = ws.pc.Close()
			reaped := ws.ac.ensureReaped()
			ws.emitSessionEnd(reaped)
		}()
	})
}

func (ws *webrtcSession) terminate(reason string) {
	ws.recordCloseReason(reason)
	_, reaped := ws.ac.forceTerminate(reason)
	ws.emitSessionEnd(reaped)
}

func (ws *webrtcSession) emitSessionEnd(reaped bool) {
	ws.emitEndOnce.Do(func() {
		ws.ac.mu.Lock()
		revReason := ""
		if ws.ac.revoked {
			revReason = ws.ac.revokeReason
		}
		targetUID := ws.ac.targetUID
		ws.ac.mu.Unlock()

		ws.stateMu.Lock()
		reason := ws.closeReason
		ws.stateMu.Unlock()
		if revReason != "" {
			reason = revReason
		}
		if reason == "" {
			reason = "closed"
		}
		EmitAudit(AuditEvent{
			Event:        "session_end",
			GrantID:      ws.ac.grantID,
			ConnectionID: ws.connID,
			SessionRef:   ws.ac.sessionRef,
			HostID:       ws.server.hostID,
			InstID:       ws.server.instID,
			TargetUser:   ws.targetUser,
			TargetUID:    targetUID,
			RemoteIP:     ws.remoteIP,
			Reason:       "webrtc:" + reason,
			IOClosed:     true,
			ProcsReaped:  reaped,
			Priority:     6,
		})
	})
}

func (ws *webrtcSession) handleDataChannel(dc *webrtc.DataChannel) {
	if dc == nil {
		return
	}
	select {
	case <-ws.done:
		_ = dc.Close()
		return
	default:
	}
	switch dc.Label() {
	case "pty":
		if !ws.ptyAccepted.CompareAndSwap(false, true) {
			_ = dc.Close()
			return
		}
		ws.attachPTYChannel(dc)
	case "sftp":
		if !ws.sftpAccepted.CompareAndSwap(false, true) {
			_ = dc.Close()
			return
		}
		ws.attachSFTPChannel(dc)
	default:
		_ = dc.Close()
	}
}

func (ws *webrtcSession) attachPTYChannel(dc *webrtc.DataChannel) {
	writer := newRTCDCWriter(dc)
	var (
		shellMu  sync.RWMutex
		shell    *ShellSession
		openOnce sync.Once
	)

	startPTY := func() {
		select {
		case <-ws.done:
			_ = dc.Close()
			return
		default:
		}
		sh, err := ws.server.shellStarter(ShellStartOptions{
			ConnectionID: ws.connID,
			TargetUser:   ws.targetUser,
			Term:         ws.term,
			Cols:         ws.cols,
			Rows:         ws.rows,
			LauncherPath: ws.server.launcherPath,
		})
		if err != nil {
			EmitAudit(AuditEvent{
				Event:        "session_start",
				GrantID:      ws.ac.grantID,
				ConnectionID: ws.connID,
				SessionRef:   ws.ac.sessionRef,
				HostID:       ws.server.hostID,
				InstID:       ws.server.instID,
				TargetUser:   ws.targetUser,
				TargetUID:    -1,
				RemoteIP:     ws.remoteIP,
				Reason:       "webrtc_pty:" + err.Error(),
				Priority:     4,
			})
			_ = sendPTYControl(writer, map[string]any{
				"type":      "exit",
				"exit_code": 1,
				"reason":    "shell_start_failed",
			}, ws.done)
			select {
			case <-ws.done:
			case <-time.After(80 * time.Millisecond):
			}
			ws.terminate("shell_start_failed")
			return
		}
		if !ws.runner.SetShell(sh) {
			_ = sh.TerminateAndReap()
			return
		}
		ws.ac.mu.Lock()
		ws.ac.targetUID = int(sh.TargetUID)
		ws.ac.mu.Unlock()
		shellMu.Lock()
		shell = sh
		shellMu.Unlock()

		EmitAudit(AuditEvent{
			Event:          "session_start",
			GrantID:        ws.ac.grantID,
			ConnectionID:   ws.connID,
			SessionRef:     ws.ac.sessionRef,
			HostID:         ws.server.hostID,
			InstID:         ws.server.instID,
			TargetUser:     sh.TargetUser,
			TargetUID:      int(sh.TargetUID),
			RemoteIP:       ws.remoteIP,
			Reason:         "transport=webrtc",
			LoginUIDStatus: sh.LoginUIDStatus,
			Priority:       6,
		})

		if err := sendPTYControl(writer, map[string]any{
			"type":          "ready",
			"transport":     "webrtc",
			"host_key_fp":   ws.server.hostKey.Fingerprint,
			"connection_id": ws.connID,
		}, ws.done); err != nil {
			ws.terminate("pty_ready_send_failed")
			return
		}

		go func(sess *ShellSession) {
			frame := make([]byte, 9+rtcMaxChunkBytes)
			frame[0] = rtcPTYData
			var seq uint64
			for {
				n, rerr := sess.PTY.Master.Read(frame[9:])
				if n > 0 {
					seq += uint64(n)
					binary.BigEndian.PutUint64(frame[1:9], seq)
					if serr := writer.Send(frame[:9+n], ws.done); serr != nil {
						return
					}
				}
				if rerr != nil {
					break
				}
			}
			select {
			case <-ws.done:
				return
			default:
			}
			code, _ := sess.Wait()
			reason := "normal_exit"
			ws.ac.mu.Lock()
			if ws.ac.revoked && ws.ac.revokeReason != "" {
				reason = ws.ac.revokeReason
			}
			ws.ac.mu.Unlock()
			_ = sendPTYControl(writer, map[string]any{
				"type":      "exit",
				"exit_code": code,
				"reason":    reason,
			}, ws.done)
			select {
			case <-ws.done:
			case <-time.After(120 * time.Millisecond):
			}
			ws.terminate(reason)
		}(sh)
	}

	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		data := msg.Data
		if len(data) == 0 {
			return
		}
		switch data[0] {
		case rtcPTYData:
			if len(data) <= 1 {
				return
			}
			shellMu.RLock()
			sh := shell
			shellMu.RUnlock()
			if sh != nil && sh.PTY != nil && sh.PTY.Master != nil {
				_, _ = sh.PTY.Master.Write(data[1:])
			}
		case rtcPTYControl:
			var ctrl struct {
				Type string `json:"type"`
				Cols int    `json:"cols"`
				Rows int    `json:"rows"`
			}
			if json.Unmarshal(data[1:], &ctrl) != nil || ctrl.Type != "resize" {
				return
			}
			cols := clampDim(ctrl.Cols, 80, 20, 400)
			rows := clampDim(ctrl.Rows, 24, 8, 200)
			shellMu.RLock()
			sh := shell
			shellMu.RUnlock()
			if sh != nil {
				_ = sh.SetWinSize(cols, rows)
			}
		case rtcPTYPing:
			pong := map[string]any{
				"type": "pong",
				"ts":   time.Now().UnixMilli(),
			}
			if len(data) >= 9 {
				pong["echo_ts"] = binary.BigEndian.Uint64(data[1:9])
			}
			go func() {
				_ = sendPTYControl(writer, pong, ws.done)
			}()
		}
	})
	dc.OnClose(func() {
		go ws.terminate("pty_channel_closed")
	})
	dc.OnOpen(func() {
		openOnce.Do(startPTY)
	})
	if dc.ReadyState() == webrtc.DataChannelStateOpen {
		go openOnce.Do(startPTY)
	}
}

func sendPTYControl(writer *rtcDCWriter, payload any, done <-chan struct{}) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	frame := make([]byte, 1+len(raw))
	frame[0] = rtcPTYControl
	copy(frame[1:], raw)
	return writer.Send(frame, done)
}

func (ws *webrtcSession) ensureSFTP() (*sftp.Client, string, error) {
	ws.sftpMu.Lock()
	if ws.sftpClosed {
		ws.sftpMu.Unlock()
		return nil, "", errors.New("session closed")
	}
	if ws.sftpClient != nil {
		cli, home := ws.sftpClient, ws.sftpHome
		ws.sftpMu.Unlock()
		return cli, home, nil
	}
	ws.sftpMu.Unlock()

	ws.sftpInitMu.Lock()
	defer ws.sftpInitMu.Unlock()

	ws.sftpMu.Lock()
	if ws.sftpClosed {
		ws.sftpMu.Unlock()
		return nil, "", errors.New("session closed")
	}
	if ws.sftpClient != nil {
		cli, home := ws.sftpClient, ws.sftpHome
		ws.sftpMu.Unlock()
		return cli, home, nil
	}
	ws.sftpMu.Unlock()

	sess, err := ws.server.sftpStarter(SFTPStartOptions{
		ConnectionID: ws.connID,
		TargetUser:   ws.targetUser,
		LauncherPath: ws.server.launcherPath,
	})
	if err != nil {
		return nil, "", err
	}
	if !ws.runner.SetSFTP(sess) {
		_ = sess.TerminateAndReap()
		return nil, "", errors.New("session closed")
	}
	cli, err := sftp.NewClientPipe(
		sess.Stdout,
		sess.Stdin,
		sftp.UseConcurrentWrites(true),
		sftp.UseConcurrentReads(true),
		sftp.UseFstat(true),
		sftp.MaxConcurrentRequestsPerFile(64),
		sftp.MaxPacketUnchecked(128<<10),
	)
	if err != nil {
		_ = sess.TerminateAndReap()
		return nil, "", err
	}
	homeDir, err := cli.Getwd()
	if err != nil || !strings.HasPrefix(homeDir, "/") {
		if strings.HasPrefix(ws.homeDir, "/") {
			homeDir = path.Clean(ws.homeDir)
		} else {
			homeDir = "/"
		}
	} else {
		homeDir = path.Clean(homeDir)
	}

	ws.sftpMu.Lock()
	if ws.sftpClosed {
		ws.sftpMu.Unlock()
		_ = cli.Close()
		_ = sess.TerminateAndReap()
		return nil, "", errors.New("session closed")
	}
	ws.sftpClient = cli
	ws.sftpHome = homeDir
	ws.sftpMu.Unlock()
	return cli, homeDir, nil
}

func (ws *webrtcSession) closeSFTPClient() {
	ws.sftpMu.Lock()
	ws.sftpClosed = true
	cli := ws.sftpClient
	ws.sftpClient = nil
	ws.sftpMu.Unlock()
	if cli != nil {
		_ = cli.Close()
	}
}

func (ws *webrtcSession) deleteUpload(reqID uint32, target *rtcSFTPUpload) {
	ws.uploadMu.Lock()
	if cur, ok := ws.uploads[reqID]; ok && cur == target {
		delete(ws.uploads, reqID)
	}
	ws.uploadMu.Unlock()
}

func (ws *webrtcSession) abortAndCleanupUploads(timeout time.Duration) {
	ws.uploadMu.Lock()
	ws.uploadsClosed = true
	active := make([]*rtcSFTPUpload, 0, len(ws.uploads))
	for _, up := range ws.uploads {
		active = append(active, up)
	}
	clear(ws.uploads)
	ws.uploadMu.Unlock()

	if len(active) == 0 {
		return
	}
	for _, up := range active {
		up.markStopped()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for _, up := range active {
		select {
		case <-up.doneCh:
		case <-timer.C:
			return
		}
	}
}

func parseRTCSFTPOp(payload []byte) (string, error) {
	var head struct {
		Op     string `json:"op"`
		Method string `json:"method"`
	}
	if err := json.Unmarshal(payload, &head); err != nil {
		return "", fmt.Errorf("invalid request json: %w", err)
	}
	if head.Op != "" {
		return head.Op, nil
	}
	return head.Method, nil
}

func (ws *webrtcSession) attachSFTPChannel(dc *webrtc.DataChannel) {
	writer := newRTCDCWriter(dc)
	chDone := make(chan struct{})
	var chDoneOnce sync.Once
	dc.OnClose(func() {
		chDoneOnce.Do(func() { close(chDone) })
		ws.sftpAccepted.Store(false)
	})
	rpcQueue := make(chan rtcSFTPRPCItem, rtcSFTPRPCQueueCap)
	for i := 0; i < rtcSFTPMaxRPCWorkers; i++ {
		go func() {
			for {
				select {
				case <-ws.done:
					return
				case <-chDone:
					return
				case item := <-rpcQueue:
					ws.handleSFTPRPC(writer, item.reqID, item.payload)
				}
			}
		}()
	}

	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		data := msg.Data
		if len(data) < 5 {
			return
		}
		kind := data[0]
		reqID := binary.BigEndian.Uint32(data[1:5])
		payload := append([]byte(nil), data[5:]...)

		switch kind {
		case rtcSFTPReqChunk:
			ws.uploadMu.Lock()
			up := ws.uploads[reqID]
			ws.uploadMu.Unlock()
			if up == nil {
				return
			}
			select {
			case up.queue <- rtcUploadItem{chunk: payload}:
			case <-up.stopCh:
			case <-ws.done:
			}
		case rtcSFTPReqJSON:
			op, err := parseRTCSFTPOp(payload)
			if err != nil {
				go func() {
					_ = sendSFTPErr(writer, reqID, err, ws.done)
				}()
				return
			}
			switch op {
			case "upload_begin":
				ws.startUpload(writer, reqID, payload)
			case "upload_commit":
				ws.enqueueUploadCtrl(writer, reqID, rtcUploadItem{commit: true}, false)
			case "upload_abort":
				ws.enqueueUploadCtrl(writer, reqID, rtcUploadItem{abort: true}, true)
			default:
				select {
				case rpcQueue <- rtcSFTPRPCItem{reqID: reqID, payload: payload}:
				case <-ws.done:
				default:
					go func() {
						_ = sendSFTPErr(writer, reqID, errors.New("too many concurrent sftp requests"), ws.done)
					}()
				}
			}
		}
	})
}

func (ws *webrtcSession) startUpload(writer *rtcDCWriter, reqID uint32, payload []byte) {
	up := &rtcSFTPUpload{
		queue:  make(chan rtcUploadItem, rtcSFTPUploadQueueCap),
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	ws.uploadMu.Lock()
	if ws.uploadsClosed {
		ws.uploadMu.Unlock()
		go func() { _ = sendSFTPErr(writer, reqID, errors.New("session closed"), ws.done) }()
		return
	}
	if _, dup := ws.uploads[reqID]; dup {
		ws.uploadMu.Unlock()
		go func() { _ = sendSFTPErr(writer, reqID, errors.New("duplicate upload request id"), ws.done) }()
		return
	}
	if len(ws.uploads) >= rtcSFTPMaxUploads {
		ws.uploadMu.Unlock()
		go func() { _ = sendSFTPErr(writer, reqID, errors.New("too many concurrent uploads"), ws.done) }()
		return
	}
	ws.uploads[reqID] = up
	ws.uploadMu.Unlock()

	go ws.runUpload(writer, reqID, payload, up)
}

func (ws *webrtcSession) enqueueUploadCtrl(writer *rtcDCWriter, reqID uint32, item rtcUploadItem, okIfMissing bool) {
	ws.uploadMu.Lock()
	up := ws.uploads[reqID]
	ws.uploadMu.Unlock()
	if up == nil {
		go func() {
			if okIfMissing {
				_ = sendSFTPOK(writer, reqID, nil, ws.done)
			} else {
				_ = sendSFTPErr(writer, reqID, errors.New("upload session not found"), ws.done)
			}
		}()
		return
	}
	select {
	case up.queue <- item:
	case <-up.stopCh:
		go func() {
			if okIfMissing {
				_ = sendSFTPOK(writer, reqID, nil, ws.done)
			} else {
				_ = sendSFTPErr(writer, reqID, errors.New("upload session already ended"), ws.done)
			}
		}()
	case <-ws.done:
	}
}

func (ws *webrtcSession) runUpload(writer *rtcDCWriter, reqID uint32, payload []byte, up *rtcSFTPUpload) {
	var (
		cli     *sftp.Client
		file    *sftp.File
		tmpPath string
	)
	defer func() {
		up.markStopped()
		if file != nil {
			_ = file.Close()
		}
		if tmpPath != "" && cli != nil {
			_ = cli.Remove(tmpPath)
		}
		// 移出列表后撤销流程就可能关闭 SFTP，所以要先完成文件清理。
		ws.deleteUpload(reqID, up)
		close(up.doneCh)
	}()

	var req struct {
		Path          string `json:"path"`
		Mode          string `json:"mode"`
		CreateParents bool   `json:"create_parents"`
		Mkdir         bool   `json:"mkdir"`
		Size          int64  `json:"size"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		_ = sendSFTPErr(writer, reqID, fmt.Errorf("invalid upload_begin: %w", err), ws.done)
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		_ = sendSFTPErr(writer, reqID, errors.New("path is required"), ws.done)
		return
	}
	if req.Size < 0 {
		_ = sendSFTPErr(writer, reqID, errors.New("size must be >= 0"), ws.done)
		return
	}
	var explicitMode *os.FileMode
	if strings.TrimSpace(req.Mode) != "" {
		m, err := parseRTCSFTPMode(req.Mode)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		explicitMode = &m
	}

	c, home, err := ws.ensureSFTP()
	if err != nil {
		_ = sendSFTPErr(writer, reqID, err, ws.done)
		return
	}
	cli = c
	target, err := cleanRTCSFTPPath(req.Path, home)
	if err != nil {
		_ = sendSFTPErr(writer, reqID, err, ws.done)
		return
	}
	if target == "/" {
		_ = sendSFTPErr(writer, reqID, errors.New("cannot write to root directory"), ws.done)
		return
	}
	dir := path.Dir(target)
	if (req.CreateParents || req.Mkdir) && dir != "" && dir != "/" && dir != "." {
		if err := cli.MkdirAll(dir); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
	}
	appliedMode := os.FileMode(0o644)
	if explicitMode != nil {
		appliedMode = *explicitMode
	} else if fi, serr := cli.Stat(target); serr == nil {
		if fi.IsDir() {
			_ = sendSFTPErr(writer, reqID, errors.New("target path is a directory"), ws.done)
			return
		}
		appliedMode = fi.Mode().Perm()
	}

	tmpPath = path.Join(dir, ".hm_upload_"+randomHexBytes(6)+".tmp")
	f, err := cli.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		tmpPath = ""
		_ = sendSFTPErr(writer, reqID, err, ws.done)
		return
	}
	file = f

	if err := sendSFTPOK(writer, reqID, map[string]any{"ready": true}, ws.done); err != nil {
		return
	}

	hasher := sha256.New()
	var written int64
	var writeErr error
	for {
		select {
		case <-ws.done:
			return
		case <-up.stopCh:
			return
		case item := <-up.queue:
			select {
			case <-ws.done:
				return
			default:
			}
			if item.abort {
				_ = file.Close()
				file = nil
				if err := cli.Remove(tmpPath); err != nil && !os.IsNotExist(err) {
					_ = sendSFTPErr(writer, reqID, err, ws.done)
					return
				}
				tmpPath = ""
				_ = sendSFTPOK(writer, reqID, nil, ws.done)
				return
			}
			if item.commit {
				closeErr := file.Close()
				file = nil
				if writeErr != nil {
					_ = sendSFTPErr(writer, reqID, writeErr, ws.done)
					return
				}
				if closeErr != nil {
					_ = sendSFTPErr(writer, reqID, closeErr, ws.done)
					return
				}
				if err := cli.Chmod(tmpPath, appliedMode); err != nil && explicitMode != nil {
					_ = sendSFTPErr(writer, reqID, err, ws.done)
					return
				}
				if err := cli.PosixRename(tmpPath, target); err != nil {
					if err2 := cli.Rename(tmpPath, target); err2 != nil {
						_ = sendSFTPErr(writer, reqID, err2, ws.done)
						return
					}
				}
				tmpPath = ""
				_ = sendSFTPOK(writer, reqID, rtcSFTPWriteResp{
					Path:      target,
					Written:   written,
					Offset:    0,
					Size:      written,
					ModeOctal: fmt.Sprintf("%04o", appliedMode.Perm()),
					SHA256:    hex.EncodeToString(hasher.Sum(nil)),
				}, ws.done)
				return
			}
			if len(item.chunk) > 0 && writeErr == nil {
				n, werr := writeAllBytes(file, item.chunk)
				written += n
				_, _ = hasher.Write(item.chunk[:n])
				if werr != nil {
					writeErr = werr
				}
			}
		}
	}
}

type rtcSFTPResp struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

type rtcSFTPEntry struct {
	Name       string  `json:"name"`
	Path       string  `json:"path"`
	IsDir      bool    `json:"is_dir"`
	IsSymlink  bool    `json:"is_symlink"`
	LinkTarget string  `json:"link_target,omitempty"`
	Size       int64   `json:"size"`
	Mode       string  `json:"mode"`
	ModeOctal  string  `json:"mode_octal"`
	ModTime    string  `json:"mod_time"`
	UID        *uint32 `json:"uid,omitempty"`
	GID        *uint32 `json:"gid,omitempty"`
}

type rtcSFTPListResp struct {
	CWD       string         `json:"cwd"`
	HomeDir   string         `json:"home_dir"`
	Parent    string         `json:"parent,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
	Entries   []rtcSFTPEntry `json:"entries"`
}

type rtcSFTPReadResp struct {
	Path          string `json:"path"`
	Name          string `json:"name"`
	Size          int64  `json:"size"`
	Offset        int64  `json:"offset"`
	BytesRead     int    `json:"bytes_read"`
	EOF           bool   `json:"eof"`
	Truncated     bool   `json:"truncated"`
	IsBinary      bool   `json:"is_binary"`
	Encoding      string `json:"encoding"`
	Content       string `json:"content,omitempty"`
	ContentBase64 string `json:"content_base64,omitempty"`
	ModeOctal     string `json:"mode_octal"`
	ModTime       string `json:"mod_time"`
	SHA256        string `json:"sha256,omitempty"`
}

type rtcSFTPWriteResp struct {
	Path      string `json:"path"`
	Written   int64  `json:"written"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	ModeOctal string `json:"mode_octal"`
	SHA256    string `json:"sha256"`
}

func (ws *webrtcSession) handleSFTPRPC(writer *rtcDCWriter, reqID uint32, payload []byte) {
	op, err := parseRTCSFTPOp(payload)
	if err != nil {
		_ = sendSFTPErr(writer, reqID, err, ws.done)
		return
	}
	cli, home, err := ws.ensureSFTP()
	if err != nil {
		_ = sendSFTPErr(writer, reqID, err, ws.done)
		return
	}
	switch op {
	case "list":
		var req struct {
			Path       string `json:"path"`
			ShowHidden *bool  `json:"show_hidden"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		showHidden := true
		if req.ShowHidden != nil {
			showHidden = *req.ShowHidden
		}
		resp, err := rtcSFTPList(cli, home, req.Path, showHidden, ws.done)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		_ = sendSFTPOK(writer, reqID, resp, ws.done)

	case "stat":
		var req struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		target, err := cleanRTCSFTPPath(req.Path, home)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		fi, err := cli.Lstat(target)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		ent := baseRTCSFTPEntry(target, fi)
		if ent.IsSymlink {
			resolveRTCSFTPSymlink(cli, &ent)
		}
		_ = sendSFTPOK(writer, reqID, ent, ws.done)

	case "read":
		var req struct {
			Path     string `json:"path"`
			Offset   int64  `json:"offset"`
			MaxBytes int    `json:"max_bytes"`
			Encoding string `json:"encoding"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		resp, err := rtcSFTPRead(cli, home, req.Path, req.Offset, req.MaxBytes, req.Encoding)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		_ = sendSFTPOK(writer, reqID, resp, ws.done)

	case "write":
		var req struct {
			Path          string  `json:"path"`
			Content       string  `json:"content"`
			ContentBase64 *string `json:"content_base64"`
			Offset        int64   `json:"offset"`
			Truncate      *bool   `json:"truncate"`
			Mode          string  `json:"mode"`
			CreateParents bool    `json:"create_parents"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		resp, err := rtcSFTPWrite(cli, home, req.Path, req.Content, req.ContentBase64, req.Offset, req.Truncate, req.Mode, req.CreateParents)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		_ = sendSFTPOK(writer, reqID, resp, ws.done)

	case "mkdir":
		var req struct {
			Path      string `json:"path"`
			Parents   bool   `json:"parents"`
			Recursive bool   `json:"recursive"`
			Mode      string `json:"mode"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		if strings.TrimSpace(req.Path) == "" {
			_ = sendSFTPErr(writer, reqID, errors.New("path is required"), ws.done)
			return
		}
		var explicitMode *os.FileMode
		if strings.TrimSpace(req.Mode) != "" {
			m, err := parseRTCSFTPMode(req.Mode)
			if err != nil {
				_ = sendSFTPErr(writer, reqID, err, ws.done)
				return
			}
			explicitMode = &m
		}
		target, err := cleanRTCSFTPPath(req.Path, home)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		if target == "/" {
			_ = sendSFTPErr(writer, reqID, errors.New("directory already exists"), ws.done)
			return
		}
		if req.Parents || req.Recursive {
			err = cli.MkdirAll(target)
		} else {
			err = cli.Mkdir(target)
		}
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		if explicitMode != nil {
			if err := cli.Chmod(target, *explicitMode); err != nil {
				_ = sendSFTPErr(writer, reqID, err, ws.done)
				return
			}
		}
		_ = sendSFTPOK(writer, reqID, map[string]any{"path": target}, ws.done)

	case "rename":
		var req struct {
			OldPath string `json:"old_path"`
			NewPath string `json:"new_path"`
			From    string `json:"from"`
			To      string `json:"to"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		rawOld := req.OldPath
		if strings.TrimSpace(rawOld) == "" {
			rawOld = req.From
		}
		rawNew := req.NewPath
		if strings.TrimSpace(rawNew) == "" {
			rawNew = req.To
		}
		if strings.TrimSpace(rawOld) == "" || strings.TrimSpace(rawNew) == "" {
			_ = sendSFTPErr(writer, reqID, errors.New("old_path and new_path are required"), ws.done)
			return
		}
		oldPath, err := cleanRTCSFTPPath(rawOld, home)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		newPath, err := cleanRTCSFTPPath(rawNew, home)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		if oldPath == "/" || newPath == "/" {
			_ = sendSFTPErr(writer, reqID, errors.New("cannot rename root directory"), ws.done)
			return
		}
		if oldPath != newPath {
			if err := cli.PosixRename(oldPath, newPath); err != nil {
				if err2 := cli.Rename(oldPath, newPath); err2 != nil {
					_ = sendSFTPErr(writer, reqID, err2, ws.done)
					return
				}
			}
		}
		_ = sendSFTPOK(writer, reqID, map[string]any{
			"old_path": oldPath,
			"new_path": newPath,
			"from":     oldPath,
			"to":       newPath,
		}, ws.done)

	case "delete":
		var req struct {
			Path      string `json:"path"`
			Recursive bool   `json:"recursive"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		rawTrim := strings.TrimSpace(req.Path)
		if rawTrim == "" {
			_ = sendSFTPErr(writer, reqID, errors.New("path is required"), ws.done)
			return
		}
		if rawTrim == "/" || rawTrim == "." || rawTrim == ".." {
			_ = sendSFTPErr(writer, reqID, errors.New("refusing to delete root or relative dot directory"), ws.done)
			return
		}
		target, err := cleanRTCSFTPPath(rawTrim, home)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		if target == "/" || target == "." || target == ".." {
			_ = sendSFTPErr(writer, reqID, errors.New("refusing to delete root or relative dot directory"), ws.done)
			return
		}
		fi, err := cli.Lstat(target)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			err = cli.Remove(target)
		} else if !req.Recursive {
			err = cli.RemoveDirectory(target)
		} else {
			var count atomic.Int64
			err = rtcSFTPRemoveRecursive(cli, target, fi, 0, &count, ws.done)
		}
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		_ = sendSFTPOK(writer, reqID, map[string]any{"path": target, "deleted": true}, ws.done)

	case "chmod":
		var req struct {
			Path string `json:"path"`
			Mode string `json:"mode"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		if strings.TrimSpace(req.Path) == "" {
			_ = sendSFTPErr(writer, reqID, errors.New("path is required"), ws.done)
			return
		}
		mode, err := parseRTCSFTPMode(req.Mode)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		target, err := cleanRTCSFTPPath(req.Path, home)
		if err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		if target == "/" {
			_ = sendSFTPErr(writer, reqID, errors.New("refusing to chmod root directory"), ws.done)
			return
		}
		if err := cli.Chmod(target, mode); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		_ = sendSFTPOK(writer, reqID, map[string]any{
			"path":       target,
			"mode_octal": fmt.Sprintf("%04o", mode),
		}, ws.done)

	case "download":
		var req struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = sendSFTPErr(writer, reqID, err, ws.done)
			return
		}
		ws.handleSFTPDownload(writer, cli, home, reqID, req.Path)

	default:
		_ = sendSFTPErr(writer, reqID, fmt.Errorf("unsupported sftp op: %q", op), ws.done)
	}
}

func (ws *webrtcSession) handleSFTPDownload(writer *rtcDCWriter, cli *sftp.Client, home string, reqID uint32, rawPath string) {
	if strings.TrimSpace(rawPath) == "" {
		_ = sendSFTPErr(writer, reqID, errors.New("path is required"), ws.done)
		return
	}
	target, err := cleanRTCSFTPPath(rawPath, home)
	if err != nil {
		_ = sendSFTPErr(writer, reqID, err, ws.done)
		return
	}
	fi, err := cli.Stat(target)
	if err != nil {
		_ = sendSFTPErr(writer, reqID, err, ws.done)
		return
	}
	if fi.IsDir() {
		_ = sendSFTPErr(writer, reqID, errors.New("cannot download a directory directly"), ws.done)
		return
	}
	f, err := cli.Open(target)
	if err != nil {
		_ = sendSFTPErr(writer, reqID, err, ws.done)
		return
	}
	defer f.Close()

	if err := sendSFTPOK(writer, reqID, map[string]any{
		"name":      path.Base(target),
		"size":      fi.Size(),
		"streaming": true,
	}, ws.done); err != nil {
		return
	}

	frame := make([]byte, 5+rtcMaxChunkBytes)
	frame[0] = rtcSFTPRespChunk
	binary.BigEndian.PutUint32(frame[1:5], reqID)
	hasher := sha256.New()
	var total int64
	for {
		select {
		case <-ws.done:
			return
		default:
		}
		n, rerr := f.Read(frame[5:])
		if n > 0 {
			total += int64(n)
			_, _ = hasher.Write(frame[5 : 5+n])
			if serr := writer.Send(frame[:5+n], ws.done); serr != nil {
				return
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			_ = sendSFTPErr(writer, reqID, rerr, ws.done)
			return
		}
	}
	_ = sendSFTPOK(writer, reqID, map[string]any{
		"eof":    true,
		"size":   total,
		"sha256": hex.EncodeToString(hasher.Sum(nil)),
	}, ws.done)
}

func rtcSFTPList(cli *sftp.Client, home, rawPath string, showHidden bool, done <-chan struct{}) (rtcSFTPListResp, error) {
	target, err := cleanRTCSFTPPath(rawPath, home)
	if err != nil {
		return rtcSFTPListResp{}, err
	}
	infos, err := cli.ReadDir(target)
	if err != nil {
		return rtcSFTPListResp{}, err
	}
	filtered := infos
	if !showHidden {
		filtered = make([]os.FileInfo, 0, len(infos))
		for _, fi := range infos {
			if !strings.HasPrefix(fi.Name(), ".") {
				filtered = append(filtered, fi)
			}
		}
	}
	truncated := false
	if len(filtered) > rtcSFTPMaxListEntries {
		filtered = filtered[:rtcSFTPMaxListEntries]
		truncated = true
	}
	entries := make([]rtcSFTPEntry, len(filtered))
	var symlinkIdxs []int
	for i, fi := range filtered {
		entries[i] = baseRTCSFTPEntry(path.Join(target, fi.Name()), fi)
		if entries[i].IsSymlink {
			symlinkIdxs = append(symlinkIdxs, i)
		}
	}
	if len(symlinkIdxs) > 0 {
		workers := min(len(symlinkIdxs), rtcSFTPDirConcurrency)
		jobs := make(chan int, len(symlinkIdxs))
		for _, idx := range symlinkIdxs {
			jobs <- idx
		}
		close(jobs)
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobs {
					select {
					case <-done:
						return
					default:
					}
					resolveRTCSFTPSymlink(cli, &entries[idx])
				}
			}()
		}
		wg.Wait()
	}
	type sortItem struct {
		entry rtcSFTPEntry
		lower string
	}
	decorated := make([]sortItem, len(entries))
	for i := range entries {
		decorated[i] = sortItem{entry: entries[i], lower: strings.ToLower(entries[i].Name)}
	}
	sort.Slice(decorated, func(i, j int) bool {
		if decorated[i].entry.IsDir != decorated[j].entry.IsDir {
			return decorated[i].entry.IsDir
		}
		if decorated[i].lower != decorated[j].lower {
			return decorated[i].lower < decorated[j].lower
		}
		return decorated[i].entry.Name < decorated[j].entry.Name
	})
	for i := range decorated {
		entries[i] = decorated[i].entry
	}
	parent := ""
	if target != "/" {
		parent = path.Dir(target)
	}
	return rtcSFTPListResp{
		CWD:       target,
		HomeDir:   home,
		Parent:    parent,
		Truncated: truncated,
		Entries:   entries,
	}, nil
}

func rtcSFTPRead(cli *sftp.Client, home, rawPath string, offset int64, maxBytes int, reqEncoding string) (rtcSFTPReadResp, error) {
	if offset < 0 {
		return rtcSFTPReadResp{}, errors.New("offset must be >= 0")
	}
	if maxBytes <= 0 {
		maxBytes = rtcSFTPDefaultReadSize
	}
	if maxBytes > rtcSFTPMaxReadSize {
		maxBytes = rtcSFTPMaxReadSize
	}
	forceBase64 := strings.EqualFold(strings.TrimSpace(reqEncoding), "base64")
	target, err := cleanRTCSFTPPath(rawPath, home)
	if err != nil {
		return rtcSFTPReadResp{}, err
	}
	fi, err := cli.Stat(target)
	if err != nil {
		return rtcSFTPReadResp{}, err
	}
	if fi.IsDir() {
		return rtcSFTPReadResp{}, errors.New("path is a directory")
	}
	f, err := cli.Open(target)
	if err != nil {
		return rtcSFTPReadResp{}, err
	}
	defer f.Close()

	want := int64(maxBytes) + 1
	if fi.Size() > 0 {
		remain := fi.Size() - offset
		if remain <= 0 {
			want = 0
		} else if remain < want {
			want = remain
		}
	}
	var (
		data []byte
		rerr error
	)
	if want > 0 {
		buf := make([]byte, want)
		var n int
		n, rerr = f.ReadAt(buf, offset)
		if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			return rtcSFTPReadResp{}, rerr
		}
		data = buf[:n]
	}
	truncated := len(data) > maxBytes
	if truncated {
		data = data[:maxBytes]
	}
	eof := !truncated && (offset+int64(len(data)) >= fi.Size() || errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF))
	isBinary := isBinaryBytes(data, truncated)
	sum := sha256.Sum256(data)
	resp := rtcSFTPReadResp{
		Path:      target,
		Name:      path.Base(target),
		Size:      fi.Size(),
		Offset:    offset,
		BytesRead: len(data),
		EOF:       eof,
		Truncated: truncated,
		IsBinary:  isBinary,
		ModeOctal: fmt.Sprintf("%04o", fi.Mode().Perm()),
		ModTime:   fi.ModTime().UTC().Format(time.RFC3339),
		SHA256:    hex.EncodeToString(sum[:]),
	}
	if isBinary || forceBase64 {
		resp.Encoding = "base64"
		resp.ContentBase64 = base64.StdEncoding.EncodeToString(data)
	} else {
		resp.Encoding = "utf-8"
		resp.Content = string(data)
	}
	return resp, nil
}

func rtcSFTPWrite(cli *sftp.Client, home, rawPath, content string, contentBase64 *string, offset int64, truncatePtr *bool, rawMode string, createParents bool) (rtcSFTPWriteResp, error) {
	if strings.TrimSpace(rawPath) == "" {
		return rtcSFTPWriteResp{}, errors.New("path is required")
	}
	if offset < 0 {
		return rtcSFTPWriteResp{}, errors.New("offset must be >= 0")
	}
	var payload []byte
	if contentBase64 != nil {
		dec, err := base64.StdEncoding.DecodeString(*contentBase64)
		if err != nil {
			return rtcSFTPWriteResp{}, errors.New("invalid content_base64")
		}
		payload = dec
	} else {
		payload = []byte(content)
	}
	if len(payload) > rtcSFTPMaxWriteSize {
		return rtcSFTPWriteResp{}, fmt.Errorf("payload exceeds max size %d bytes", rtcSFTPMaxWriteSize)
	}
	var explicitMode *os.FileMode
	if strings.TrimSpace(rawMode) != "" {
		m, err := parseRTCSFTPMode(rawMode)
		if err != nil {
			return rtcSFTPWriteResp{}, err
		}
		explicitMode = &m
	}
	truncate := offset == 0
	if truncatePtr != nil {
		truncate = *truncatePtr
	}
	target, err := cleanRTCSFTPPath(rawPath, home)
	if err != nil {
		return rtcSFTPWriteResp{}, err
	}
	if target == "/" {
		return rtcSFTPWriteResp{}, errors.New("cannot write to root directory")
	}
	if createParents {
		if dir := path.Dir(target); dir != "" && dir != "/" && dir != "." {
			if err := cli.MkdirAll(dir); err != nil {
				return rtcSFTPWriteResp{}, err
			}
		}
	}
	var prevMode *os.FileMode
	if fi, serr := cli.Stat(target); serr == nil {
		if fi.IsDir() {
			return rtcSFTPWriteResp{}, errors.New("target path is a directory")
		}
		m := fi.Mode().Perm()
		prevMode = &m
	}
	flags := os.O_WRONLY | os.O_CREATE
	if truncate {
		flags |= os.O_TRUNC
	}
	f, err := cli.OpenFile(target, flags)
	if err != nil {
		return rtcSFTPWriteResp{}, err
	}
	defer f.Close()
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return rtcSFTPWriteResp{}, err
		}
	}
	var written int64
	if len(payload) > 0 {
		written, err = writeAllBytes(f, payload)
		if err != nil {
			return rtcSFTPWriteResp{}, err
		}
	}
	appliedMode := os.FileMode(0o644)
	if explicitMode != nil {
		if err := cli.Chmod(target, *explicitMode); err != nil {
			return rtcSFTPWriteResp{}, err
		}
		appliedMode = *explicitMode
	} else if prevMode != nil {
		appliedMode = *prevMode
	} else if truncate {
		_ = cli.Chmod(target, 0o644)
	}
	size := offset + written
	if fi, serr := f.Stat(); serr == nil {
		size = fi.Size()
		appliedMode = fi.Mode().Perm()
	}
	sum := sha256.Sum256(payload)
	return rtcSFTPWriteResp{
		Path:      target,
		Written:   written,
		Offset:    offset,
		Size:      size,
		ModeOctal: fmt.Sprintf("%04o", appliedMode.Perm()),
		SHA256:    hex.EncodeToString(sum[:]),
	}, nil
}

func rtcSFTPRemoveRecursive(cli *sftp.Client, target string, fi os.FileInfo, depth int, count *atomic.Int64, done <-chan struct{}) error {
	select {
	case <-done:
		return errors.New("session closed")
	default:
	}
	if depth > rtcSFTPMaxDeleteDepth {
		return errors.New("recursive delete exceeded maximum directory depth")
	}
	if count.Add(1) > rtcSFTPMaxDeleteNodes {
		return errors.New("recursive delete exceeded maximum node count limit")
	}
	if fi == nil {
		var err error
		fi, err = cli.Lstat(target)
		if err != nil {
			return err
		}
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return cli.Remove(target)
	}
	entries, err := cli.ReadDir(target)
	if err != nil {
		return err
	}
	var leafPaths []string
	var subDirs []os.FileInfo
	for _, ent := range entries {
		name := ent.Name()
		if name == "." || name == ".." {
			continue
		}
		if ent.Mode()&os.ModeSymlink != 0 || !ent.IsDir() {
			if count.Add(1) > rtcSFTPMaxDeleteNodes {
				return errors.New("recursive delete exceeded maximum node count limit")
			}
			leafPaths = append(leafPaths, path.Join(target, name))
		} else {
			subDirs = append(subDirs, ent)
		}
	}
	if len(leafPaths) > 0 {
		workers := min(len(leafPaths), rtcSFTPDirConcurrency)
		jobs := make(chan string, len(leafPaths))
		for _, lp := range leafPaths {
			jobs <- lp
		}
		close(jobs)
		var (
			firstErr error
			errOnce  sync.Once
			wg       sync.WaitGroup
		)
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for lp := range jobs {
					select {
					case <-done:
						return
					default:
					}
					if rerr := cli.Remove(lp); rerr != nil {
						errOnce.Do(func() { firstErr = rerr })
					}
				}
			}()
		}
		wg.Wait()
		select {
		case <-done:
			return errors.New("session closed")
		default:
		}
		if firstErr != nil {
			return firstErr
		}
	}
	for _, sub := range subDirs {
		if err := rtcSFTPRemoveRecursive(cli, path.Join(target, sub.Name()), sub, depth+1, count, done); err != nil {
			return err
		}
	}
	return cli.RemoveDirectory(target)
}

func baseRTCSFTPEntry(fullPath string, fi os.FileInfo) rtcSFTPEntry {
	mode := fi.Mode()
	ent := rtcSFTPEntry{
		Name:      fi.Name(),
		Path:      fullPath,
		IsDir:     fi.IsDir(),
		IsSymlink: mode&os.ModeSymlink != 0,
		Size:      fi.Size(),
		Mode:      mode.String(),
		ModeOctal: fmt.Sprintf("%04o", mode.Perm()),
		ModTime:   fi.ModTime().UTC().Format(time.RFC3339),
	}
	if st, ok := fi.Sys().(*sftp.FileStat); ok && st != nil {
		uid, gid := st.UID, st.GID
		ent.UID = &uid
		ent.GID = &gid
	}
	return ent
}

func resolveRTCSFTPSymlink(cli *sftp.Client, ent *rtcSFTPEntry) {
	if target, err := cli.ReadLink(ent.Path); err == nil {
		ent.LinkTarget = target
	}
	if resolved, err := cli.Stat(ent.Path); err == nil {
		ent.IsDir = resolved.IsDir()
		if !ent.IsDir {
			ent.Size = resolved.Size()
		}
	}
}

func sendSFTPOK(writer *rtcDCWriter, reqID uint32, data any, done <-chan struct{}) error {
	return sendSFTPJSON(writer, reqID, rtcSFTPResp{OK: true, Data: data}, done)
}

func sendSFTPErr(writer *rtcDCWriter, reqID uint32, err error, done <-chan struct{}) error {
	return sendSFTPJSON(writer, reqID, rtcSFTPResp{OK: false, Error: err.Error()}, done)
}

func sendSFTPJSON(writer *rtcDCWriter, reqID uint32, obj rtcSFTPResp, done <-chan struct{}) error {
	raw, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	if len(raw) <= rtcMaxChunkBytes {
		frame := make([]byte, 5+len(raw))
		frame[0] = rtcSFTPRespJSON
		binary.BigEndian.PutUint32(frame[1:5], reqID)
		copy(frame[5:], raw)
		return writer.Send(frame, done)
	}
	// 大目录 list 或大文件 read 响应按 32000 B 分片发送（0x22 中间片 + 0x20 尾片），兼容 iOS Safari SCTP 单消息上限
	for off := 0; off < len(raw); off += rtcMaxChunkBytes {
		end := off + rtcMaxChunkBytes
		kind := rtcSFTPRespJSONPart
		if end >= len(raw) {
			end = len(raw)
			kind = rtcSFTPRespJSON
		}
		chunk := raw[off:end]
		pkt := make([]byte, 5+len(chunk))
		pkt[0] = kind
		binary.BigEndian.PutUint32(pkt[1:5], reqID)
		copy(pkt[5:], chunk)
		if err := writer.Send(pkt, done); err != nil {
			return err
		}
	}
	return nil
}

func cleanRTCSFTPPath(raw, homeDir string) (string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", errors.New("remote path contains null byte")
	}
	if homeDir == "" || !strings.HasPrefix(homeDir, "/") {
		homeDir = "/"
	}
	p := strings.TrimSpace(raw)
	switch {
	case p == "", p == ".", p == "~":
		return path.Clean(homeDir), nil
	case strings.HasPrefix(p, "~/"):
		return path.Clean(path.Join(homeDir, p[2:])), nil
	case strings.HasPrefix(p, "/"):
		return path.Clean(p), nil
	default:
		return path.Clean(path.Join(homeDir, p)), nil
	}
}

func parseRTCSFTPMode(raw string) (os.FileMode, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "0o")
	s = strings.TrimPrefix(s, "0O")
	if len(s) < 3 || len(s) > 4 {
		return 0, errors.New("mode must be 3 or 4 octal digits (e.g. 0644, 0755)")
	}
	v, err := strconv.ParseUint(s, 8, 32)
	if err != nil || v > 0o7777 {
		return 0, fmt.Errorf("invalid octal file mode %q", raw)
	}
	return os.FileMode(v), nil
}

func isBinaryBytes(data []byte, truncated bool) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	check := data
	if truncated && len(check) > 0 {
		start := len(check) - 1
		limit := max(0, len(check)-4)
		for start > limit && (check[start]&0xC0) == 0x80 {
			start--
		}
		if !utf8.FullRune(check[start:]) {
			check = check[:start]
		}
	}
	return !utf8.Valid(check)
}

func writeAllBytes(w io.Writer, data []byte) (int64, error) {
	var total int64
	for len(data) > 0 {
		n, err := w.Write(data)
		total += int64(n)
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
		data = data[n:]
	}
	return total, nil
}

func filterSTUNServers(raw []string) []webrtc.ICEServer {
	urls := make([]string, 0, min(len(raw), maxWebRTCSTUNServers))
	for _, item := range raw {
		u := strings.TrimSpace(item)
		if u == "" || len(u) > 256 {
			continue
		}
		lower := strings.ToLower(u)
		if !strings.HasPrefix(lower, "stun:") && !strings.HasPrefix(lower, "stuns:") {
			continue
		}
		urls = append(urls, u)
		if len(urls) >= maxWebRTCSTUNServers {
			break
		}
	}
	if len(urls) == 0 {
		return nil
	}
	return []webrtc.ICEServer{{URLs: urls}}
}

func isPublicUnicastHostIP(raw string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !addr.IsLoopback() && !addr.IsLinkLocalUnicast()
}

func clampDim(v, fallback, minVal, maxVal int) uint16 {
	if v <= 0 {
		return uint16(fallback)
	}
	if v < minVal {
		return uint16(minVal)
	}
	if v > maxVal {
		return uint16(maxVal)
	}
	return uint16(v)
}

func randomHexBytes(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func generateWebRTCConnID() string {
	return "wrtc_" + randomHexBytes(12)
}
