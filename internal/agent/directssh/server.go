package directssh

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

const (
	defaultRenewInterval = 15 * time.Second
	defaultKEXMaxConns   = 32
	defaultKEXPerIPMax   = 6
	defaultHandshakeWait = 15 * time.Second
)

// ControlClient 定义 Agent 直连 SSH 引擎与控制面 Yamux 通道之间的最小 RPC 契约。
// 构造 Server 时必须提供非空实现，否则拒绝启动（杜绝无核销器的 NoClientAuth 裸奔）。
type ControlClient interface {
	ConsumeGrant(ctx context.Context, req protocol.SSHConsumeGrantMsg) (protocol.SSHConsumeGrantRespMsg, error)
	RenewLease(ctx context.Context, req protocol.SSHRenewLeaseMsg) (protocol.SSHRenewLeaseRespMsg, error)
	NotifyClose(msg protocol.SSHCloseNotifyMsg)
}

// ShellStarter 允许在测试中注入替身 Shell；默认生产环境使用 StartShell。
type ShellStarter func(opts ShellStartOptions) (*ShellSession, error)

// Config 描述 DirectSSH 引擎初始化配置。
type Config struct {
	HostID        string
	InstID        string
	HostKey       *HostKey
	Control       ControlClient
	LauncherPath  string // 可选：Linux systemd-run --scope 内部启动器路径
	ShellStarter  ShellStarter
	SFTPStarter   SFTPStarter
	RenewInterval time.Duration // 默认 15s
	B1IdleTimeout time.Duration // 默认 5min
	NowFn         func() time.Time
}

type sessionRunner interface {
	CloseIO()
	TerminateAndReap() bool
}

// RuntimeSettings 描述运行期由 DesiredConfig + LocalPolicy 裁剪后生效的 SSH 策略。
type RuntimeSettings struct {
	Enabled         bool
	Mode            string   // model.SSHModeB2Shared | model.SSHModeB1Dedicated | model.SSHModeDisabled
	AllowedUsers    []string // 经过 LocalPolicy 交集裁剪后的允许登录用户
	MaxLeaseSec     int
	B2ListenAddr    string // B2 复用的实际入站监听地址
	B1ListenAddr    string // B1 独立监听目标地址
	KeepOldB1OnFail bool   // 热切 B1 地址失败时，旧地址仍获本机策略允许才保留
}

type connState uint8

const (
	connConsuming connState = iota
	connAuthenticated
	connActive
)

type activeSSHConn struct {
	mu            sync.Mutex
	connectionID  string
	grantID       string
	sessionRef    string
	targetUser    string
	displayName   string
	targetUID     int
	remoteIP      string
	ctrlGen       uint64
	createdAtUnix int64
	state         connState
	revoked       bool
	revokeReason  string

	leaseMono  time.Time
	sessionExp time.Time
	maxLease   time.Duration

	rawConn    net.Conn
	sshConn    *ssh.ServerConn
	channel    ssh.Channel
	runner     sessionRunner
	extraClose func()

	closedCh   chan struct{}
	closeOnce  sync.Once
	reapDone   chan struct{}
	reapOnce   sync.Once
	reapResult bool
	ioClosed   bool
}

// markIOClosed 按 P1-5 顺序先关底层 rawConn 再关 PTY/SFTP 管道与上层通道，防止对端停读阻塞 ch.Close()。
func (c *activeSSHConn) markIOClosed() {
	c.mu.Lock()
	c.ioClosed = true
	raw := c.rawConn
	sc := c.sshConn
	ch := c.channel
	rn := c.runner
	extra := c.extraClose
	c.mu.Unlock()
	if extra != nil {
		extra()
	}
	if raw != nil {
		_ = raw.Close()
	}
	if rn != nil {
		rn.CloseIO()
	}
	if ch != nil {
		_ = ch.Close()
	}
	if sc != nil {
		_ = sc.Close()
	}
}

// markRevokedAndCloseIO 仅执行强踢第一阶段：标记撤销、立即切断 TCP/PTY/SFTP 传输并唤醒退出信号，不阻塞等待进程回收。
func (c *activeSSHConn) markRevokedAndCloseIO(reason string) {
	c.mu.Lock()
	c.revoked = true
	if c.revokeReason == "" {
		c.revokeReason = reason
	}
	c.mu.Unlock()

	c.markIOClosed()
	c.closeOnce.Do(func() { close(c.closedCh) })
}

func (c *activeSSHConn) ensureReaped() bool {
	c.mu.Lock()
	rn := c.runner
	c.mu.Unlock()
	if rn != nil {
		c.reapOnce.Do(func() {
			c.reapResult = rn.TerminateAndReap()
			close(c.reapDone)
		})
		<-c.reapDone
		return c.reapResult
	}
	c.reapOnce.Do(func() {
		c.reapResult = true
		close(c.reapDone)
	})
	<-c.reapDone
	return c.reapResult
}

func (c *activeSSHConn) forceTerminate(reason string) (ioClosed, procsReaped bool) {
	c.markRevokedAndCloseIO(reason)
	return true, c.ensureReaped()
}

// Server 为 Agent 内置标准 SSH 引擎：
// - 持久化 Ed25519 主机密钥 + 严格现代密码学白名单（免疫 Terrapin）
// - 强制非空 NoClientAuthCallback + 固定槽恒时摘要过滤（0 次控制面放大）
// - 单 session 通道（互斥支持交互 PTY shell 或降权 SFTP 子系统；拒绝 exec/其他 subsystem/转发/X11/env）
// - 15s 租约续期 + 单调截止 + 毫秒级强踢与分离回执
type Server struct {
	hostID        string
	instID        string
	hostKey       *HostKey
	control       ControlClient
	launcherPath  string
	shellStarter  ShellStarter
	sftpStarter   SFTPStarter
	renewInterval time.Duration
	nowFn         func() time.Time

	grants *grantStore
	b1     *b1Manager

	mu              sync.RWMutex
	enabled         bool
	mode            string
	allowedUsers    []string
	maxLeaseSec     int
	b2ListenAddr    string
	draining        bool
	ctrlConnected   bool
	ctrlGen         uint64
	conns           map[string]*activeSSHConn
	revokedSessions map[string]time.Time // sessionRef -> expireAt，拦截核销/重放竞态
	// hm:if webssh
	webrtcSessions      map[string]string // sessionID -> connectionID
	allowWebRTCLoopback bool              // 仅用于本机端到端单测，生产默认 false
	// hm:end

	kexSem     chan struct{}
	kexIPMu    sync.Mutex
	kexIPCount map[string]int
}

// NewServer 构造 DirectSSH 引擎。缺失 HostKey 或 ControlClient 立即返回错误拒绝启动。
func NewServer(cfg Config) (*Server, error) {
	if cfg.HostKey == nil || cfg.HostKey.Signer == nil {
		return nil, errors.New("directssh: host key is required")
	}
	if cfg.Control == nil {
		return nil, errors.New("directssh: non-nil ControlClient (Grant consumer) is required")
	}
	nowFn := cfg.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	renewIv := cfg.RenewInterval
	if renewIv <= 0 {
		renewIv = defaultRenewInterval
	}
	starter := cfg.ShellStarter
	if starter == nil {
		starter = StartShell
	}
	sftpStarter := cfg.SFTPStarter
	if sftpStarter == nil {
		sftpStarter = StartSFTP
	}

	s := &Server{
		hostID:        cfg.HostID,
		instID:        cfg.InstID,
		hostKey:       cfg.HostKey,
		control:       cfg.Control,
		launcherPath:  cfg.LauncherPath,
		shellStarter:  starter,
		sftpStarter:   sftpStarter,
		renewInterval: renewIv,
		nowFn:         nowFn,
		grants:        newGrantStore(nowFn),
		mode:          model.SSHModeDisabled,
		maxLeaseSec:   model.DefaultSSHLeaseSec,
		ctrlConnected: true,
		ctrlGen:       1,
		conns:         make(map[string]*activeSSHConn),
		// hm:if webssh
		webrtcSessions: make(map[string]string),
		// hm:end
		revokedSessions: make(map[string]time.Time),
		kexSem:          make(chan struct{}, defaultKEXMaxConns),
		kexIPCount:      make(map[string]int),
	}
	s.b1 = newB1Manager(cfg.B1IdleTimeout, func(ctx context.Context, conn net.Conn) {
		s.ServeConn(ctx, conn)
	}, func() bool {
		return s.grants.PendingCount() == 0 && s.ActiveSessionCount() == 0
	})
	return s, nil
}

func (s *Server) HostKey() *HostKey {
	return s.hostKey
}

// ApplySettings 热更新生效的 SSH 模式、用户白名单、租约上限与监听配置。
// P0-2：当禁用 SSH 或收紧允许用户白名单时，立即清空不合规 Prepared 槽并强断所有不再合规的存量活跃连接。
func (s *Server) ApplySettings(st RuntimeSettings) error {
	var kickTargets []*activeSSHConn
	var kickReason string

	s.mu.Lock()
	s.enabled = st.Enabled && st.Mode != model.SSHModeDisabled
	if !s.enabled {
		s.mode = model.SSHModeDisabled
		s.allowedUsers = nil
		s.b2ListenAddr = ""
		s.grants.ClearPrepared()
		kickReason = "ssh_disabled_by_policy"
		for _, ac := range s.conns {
			kickTargets = append(kickTargets, ac)
		}
	} else {
		s.mode = st.Mode
		s.allowedUsers = append([]string(nil), st.AllowedUsers...)
		s.maxLeaseSec = model.ClampSSHLeaseSec(st.MaxLeaseSec)
		s.b2ListenAddr = st.B2ListenAddr
		s.grants.ClearDisallowed(s.allowedUsers)
		kickReason = "user_removed_from_policy"
		for _, ac := range s.conns {
			if !slices.Contains(s.allowedUsers, ac.targetUser) {
				kickTargets = append(kickTargets, ac)
			}
		}
	}
	mode := s.mode
	s.mu.Unlock()

	if len(kickTargets) > 0 {
		s.terminateBatch(kickTargets, kickReason)
	}

	if mode == model.SSHModeB1Dedicated {
		return s.b1.Configure(st.B1ListenAddr, st.KeepOldB1OnFail)
	}
	s.b1.Stop()
	_ = s.b1.Configure("", false)
	return nil
}

// SetControlSession 在控制面连接建立时更新控制代次并恢复准入。
func (s *Server) SetControlSession(gen uint64) {
	s.mu.Lock()
	if gen == 0 {
		s.ctrlGen++
	} else {
		s.ctrlGen = gen
	}
	s.ctrlConnected = true
	s.mu.Unlock()
}

// OnControlDisconnected 控制面断链时立即拒绝新准入并清空未消费 Prepared 槽；
// 存量活跃连接继续依赖上次有效租约剩余时间倒计时，到期自动断连。
func (s *Server) OnControlDisconnected() {
	s.mu.Lock()
	s.ctrlConnected = false
	s.mu.Unlock()
	s.grants.ClearPrepared()
	s.b1.MaybeEnterIdle()
}

// SetDraining 切换升级排空状态：进入 Draining 立即清空未消费 Prepared 槽并拒绝新准入。
func (s *Server) SetDraining(draining bool) {
	s.mu.Lock()
	s.draining = draining
	s.mu.Unlock()
	if draining {
		s.grants.ClearPrepared()
		s.b1.MaybeEnterIdle()
	}
}

func (s *Server) IsDraining() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.draining
}

// ActualModeAndListen 返回当前生效的 SSH 模式及实际监听端点（供 Hello / ReportedConfig 上报）。
func (s *Server) ActualModeAndListen() (mode string, listening string) {
	s.mu.RLock()
	enabled := s.enabled
	mode = s.mode
	b2Addr := s.b2ListenAddr
	s.mu.RUnlock()
	if !enabled || mode == model.SSHModeDisabled {
		return model.SSHModeDisabled, ""
	}
	if mode == model.SSHModeB1Dedicated {
		return model.SSHModeB1Dedicated, s.b1.ActualAddr()
	}
	return model.SSHModeB2Shared, b2Addr
}

// B1State 返回 B1 独立监听状态机当前状态（供测试与诊断）。
func (s *Server) B1State() string {
	return s.b1.StateName()
}

// ActiveSessionCount 返回所有活跃（含 Consuming / Authenticated / Active）直连 SSH 会话数。
func (s *Server) ActiveSessionCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.conns)
}

// CanAcceptSSH 强门控判定：仅当 SSH 已启用 + 未 Drain + 控制面在线 + 存在未过期 Prepared 槽时返回 true。
// 任一条件不满足时，B2/B1 入口必须立即关闭连接且应用层 0 字节响应。
func (s *Server) CanAcceptSSH() bool {
	s.mu.RLock()
	ok := s.enabled && !s.draining && s.ctrlConnected && s.mode != model.SSHModeDisabled
	s.mu.RUnlock()
	if !ok {
		return false
	}
	return s.grants.HasValidPrepared()
}

// CanAcceptB2SSH 供 InboundServer B2 分流门控调用，额外要求当前处于 b2_shared 模式。
func (s *Server) CanAcceptB2SSH() bool {
	s.mu.RLock()
	ok := s.enabled && !s.draining && s.ctrlConnected && s.mode == model.SSHModeB2Shared
	s.mu.RUnlock()
	if !ok {
		return false
	}
	return s.grants.HasValidPrepared()
}

// PrepareGrant 处理控制面 MsgSSHPrepareGrant：复核策略、模式、目标账户，B1 模式下先实际 bind 成功，
// 再登记内存 Prepared 槽并返回端点与 Ed25519 HostKey。
func (s *Server) PrepareGrant(req protocol.SSHPrepareGrantMsg) protocol.SSHPrepareGrantRespMsg {
	s.mu.RLock()
	enabled := s.enabled
	draining := s.draining
	ctrlOK := s.ctrlConnected
	mode := s.mode
	allowedUsers := append([]string(nil), s.allowedUsers...)
	maxLease := s.maxLeaseSec
	b2Addr := s.b2ListenAddr
	ctrlGen := s.ctrlGen
	s.mu.RUnlock()

	resp := protocol.SSHPrepareGrantRespMsg{
		SSHHostPubKey: s.hostKey.PubKeyBlob,
		SSHHostKeyFP:  s.hostKey.Fingerprint,
		Mode:          mode,
	}
	if !enabled || mode == model.SSHModeDisabled {
		resp.Error = "direct ssh disabled on this agent"
		return resp
	}
	if draining {
		resp.Error = "agent is draining for upgrade"
		return resp
	}
	if !ctrlOK {
		resp.Error = "control session disconnected"
		return resp
	}
	if req.HostID != "" && s.hostID != "" && req.HostID != s.hostID {
		resp.Error = "host_id mismatch"
		return resp
	}
	if req.InstID != "" && s.instID != "" && req.InstID != s.instID {
		resp.Error = "installation_id mismatch"
		return resp
	}
	if !model.ValidSSHUsername(req.TargetUser) || !slices.Contains(allowedUsers, req.TargetUser) {
		resp.Error = fmt.Sprintf("target_user %q is not allowed by local policy", req.TargetUser)
		return resp
	}
	if s.isSessionRevoked(req.SessionRef) {
		resp.Error = "web session already revoked"
		return resp
	}

	// 裁剪租约不超过本机允许上限
	if req.MaxLeaseSec <= 0 || req.MaxLeaseSec > maxLease {
		req.MaxLeaseSec = maxLease
	}

	var listenAddr string
	var listenPort int
	switch mode {
	case model.SSHModeB1Dedicated:
		var err error
		listenAddr, listenPort, err = s.b1.EnsureListening()
		if err != nil {
			resp.Error = err.Error()
			return resp
		}
	case model.SSHModeB2Shared:
		if b2Addr == "" {
			resp.Error = "b2 inbound listener is not active"
			return resp
		}
		listenAddr = b2Addr
		_, pStr, err := net.SplitHostPort(b2Addr)
		if err == nil {
			listenPort, _ = strconv.Atoi(pStr)
		}
	default:
		resp.Error = "unsupported ssh mode"
		return resp
	}

	if err := s.grants.Prepare(req, ctrlGen); err != nil {
		s.b1.MaybeEnterIdle()
		resp.Error = err.Error()
		return resp
	}

	resp.OK = true
	resp.ListenAddr = listenAddr
	resp.ListenPort = listenPort
	resp.Mode = mode
	return resp
}

// ServeConn 接管已通过入口首包分流或 B1 accept 的 TCP 连接，执行严格门控、SSH KEX、零放大核销、
// 单 session/PTY/shell、租约续期与回收。
func (s *Server) ServeConn(ctx context.Context, rawConn net.Conn) {
	if rawConn == nil {
		return
	}
	// 强门控：无有效 Prepared 槽或禁用/排空时直接关闭连接，应用层 0 字节响应
	if !s.CanAcceptSSH() {
		_ = rawConn.Close()
		return
	}

	remoteIP := extractRemoteIP(rawConn.RemoteAddr())
	if !s.acquireKEXBudget(remoteIP) {
		_ = rawConn.Close()
		return
	}

	_ = rawConn.SetDeadline(time.Now().Add(defaultHandshakeWait))
	var registeredConnID atomic.Pointer[string]
	sshCfg, err := s.buildSSHServerConfig(&registeredConnID)
	if err != nil {
		s.releaseKEXBudget(remoteIP)
		_ = rawConn.Close()
		return
	}

	sshConn, chans, reqs, err := ssh.NewServerConn(rawConn, sshCfg)
	s.releaseKEXBudget(remoteIP)
	if err != nil {
		// P1-7：若核销回调已登记 s.conns 但后续握手写回失败，立刻注销防永久残留卡死 Drain
		if p := registeredConnID.Load(); p != nil {
			s.removeActiveConn(*p)
		}
		_ = rawConn.Close()
		return
	}
	_ = rawConn.SetDeadline(time.Time{})

	connID := ""
	if sshConn.Permissions != nil {
		connID = sshConn.Permissions.Extensions["hm_conn_id"]
	}
	ac := s.getActiveConn(connID)
	if ac == nil {
		if p := registeredConnID.Load(); p != nil {
			s.removeActiveConn(*p)
		}
		_ = sshConn.Close()
		return
	}

	ac.mu.Lock()
	if ac.revoked {
		ac.mu.Unlock()
		_ = sshConn.Close()
		s.removeActiveConn(connID)
		return
	}
	ac.rawConn = rawConn
	ac.sshConn = sshConn
	ac.state = connActive
	ac.mu.Unlock()

	defer func() {
		ac.markIOClosed()
		ac.closeOnce.Do(func() { close(ac.closedCh) })
		s.removeActiveConn(connID)
	}()

	// 拒绝全部全局请求（含 tcpip-forward），及时回复避免阻塞 SSH 循环
	go func() {
		for req := range reqs {
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}()

	// 启动 15s 租约续期与单调截止监控协程
	leaseDone := make(chan struct{})
	go s.leaseMonitorLoop(ctx, ac, leaseDone)
	defer close(leaseDone)

	// 仅允许单 session channel，拒绝端口转发及第二个 session
	var sessionOpened atomic.Bool
	var wg sync.WaitGroup
	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(ssh.Prohibited, "forwarding and non-session channels are disabled")
			continue
		}
		if !sessionOpened.CompareAndSwap(false, true) {
			_ = newChan.Reject(ssh.Prohibited, "only one session channel is allowed per connection")
			continue
		}
		ch, chReqs, err := newChan.Accept()
		if err != nil {
			continue
		}
		ac.mu.Lock()
		if ac.revoked {
			ac.mu.Unlock()
			_ = ch.Close()
			continue
		}
		ac.channel = ch
		ac.mu.Unlock()

		wg.Add(1)
		go func(channel ssh.Channel, inReqs <-chan *ssh.Request) {
			defer wg.Done()
			s.handleSessionChannel(ac, channel, inReqs)
		}(ch, chReqs)
	}
	wg.Wait()
}

func (s *Server) buildSSHServerConfig(registeredConnID *atomic.Pointer[string]) (*ssh.ServerConfig, error) {
	if s.control == nil {
		return nil, errors.New("directssh: missing control client")
	}
	cfg := &ssh.ServerConfig{
		Config: ssh.Config{
			// 强制后量子混合密钥交换 mlkem768x25519-sha256（OpenSSH 10.5 最高 PQ KEX）+ 严格 CNSA 2.0 AES-256-GCM
			KeyExchanges: []string{ssh.KeyExchangeMLKEM768X25519},
			Ciphers:      []string{"aes256-gcm@openssh.com"},
		},
		ServerVersion: "SSH-2.0-HostMoon",
		MaxAuthTries:  1,
		NoClientAuth:  true,
		NoClientAuthCallback: func(conn ssh.ConnMetadata) (*ssh.Permissions, error) {
			return s.noClientAuthCallback(conn, registeredConnID)
		},
	}
	cfg.AddHostKey(s.hostKey.Signer)
	return cfg, nil
}

// noClientAuthCallback 执行零放大前置过滤与原子单次在线核销：
// 1. 格式校验 ^hm_[a-z2-7]{32}$ -> 失败 0 RPC；
// 2. 32 槽恒时摘要比对 + 原子 Prepared->Consuming -> 未命中 0 RPC；
// 3. 命中后唯一一次调用控制面 MsgSSHConsumeGrant，无论成败立即烧毁槽位；
// 4. 严禁在任何日志/审计中输出 conn.User()。
func (s *Server) noClientAuthCallback(conn ssh.ConnMetadata, registeredConnID *atomic.Pointer[string]) (*ssh.Permissions, error) {
	if s.control == nil {
		return nil, errors.New("consumer unavailable")
	}
	remoteIP := extractRemoteIP(conn.RemoteAddr())

	s.mu.RLock()
	enabled := s.enabled
	draining := s.draining
	ctrlOK := s.ctrlConnected
	ctrlGen := s.ctrlGen
	allowedUsers := append([]string(nil), s.allowedUsers...)
	maxLeaseSec := s.maxLeaseSec
	s.mu.RUnlock()

	if !enabled || draining || !ctrlOK {
		return nil, errors.New("ssh admission closed")
	}

	token, ok := model.ParseSSHGrantLogin(conn.User())
	if !ok {
		EmitAudit(AuditEvent{
			Event: "auth_fail", HostID: s.hostID, InstID: s.instID,
			RemoteIP: remoteIP, TargetUID: -1, Reason: "invalid_grant_format", Priority: 5,
		})
		return nil, errors.New("authentication failed")
	}

	digest := model.HashSSHGrantToken(token)
	slot, slotIdx, claimed := s.grants.Claim(digest, s.hostID, s.instID, ctrlGen)
	if !claimed {
		EmitAudit(AuditEvent{
			Event: "auth_fail", HostID: s.hostID, InstID: s.instID,
			RemoteIP: remoteIP, TargetUID: -1, Reason: "grant_not_found_or_expired", Priority: 5,
		})
		return nil, errors.New("authentication failed")
	}

	// 无论核销结果如何，返回前必烧毁 Prepared 槽并触发 B1 空闲检查
	defer func() {
		s.grants.Burn(slotIdx, slot.grantID)
		s.b1.MaybeEnterIdle()
	}()

	if !slices.Contains(allowedUsers, slot.targetUser) || s.isSessionRevoked(slot.sessionRef) {
		EmitAudit(AuditEvent{
			Event: "auth_fail", GrantID: slot.grantID, SessionRef: slot.sessionRef,
			HostID: s.hostID, InstID: s.instID, TargetUser: slot.targetUser, TargetUID: -1,
			RemoteIP: remoteIP, Reason: "policy_or_session_revoked", Priority: 4,
		})
		return nil, errors.New("authentication failed")
	}

	connID := generateConnectionID()
	ac := &activeSSHConn{
		connectionID:  connID,
		grantID:       slot.grantID,
		sessionRef:    slot.sessionRef,
		targetUser:    slot.targetUser,
		displayName:   slot.displayName,
		targetUID:     -1,
		remoteIP:      remoteIP,
		ctrlGen:       ctrlGen,
		createdAtUnix: s.nowFn().UTC().Unix(),
		state:         connConsuming,
		closedCh:      make(chan struct{}),
		reapDone:      make(chan struct{}),
	}

	// 核销前即纳入撤销索引，并在同一锁内复核策略允许白名单，杜绝核销并发窗口漏踢或越权
	s.mu.Lock()
	if s.draining || !s.enabled || !s.ctrlConnected || !slices.Contains(s.allowedUsers, slot.targetUser) || s.isSessionRevokedLocked(slot.sessionRef) {
		s.mu.Unlock()
		return nil, errors.New("authentication failed")
	}
	s.conns[connID] = ac
	s.mu.Unlock()
	if registeredConnID != nil {
		idCopy := connID
		registeredConnID.Store(&idCopy)
	}

	consumeCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	resp, err := s.control.ConsumeGrant(consumeCtx, protocol.SSHConsumeGrantMsg{
		GrantID:       slot.grantID,
		TokenSHA256:   digest,
		ConnectionID:  connID,
		RemoteIP:      remoteIP,
		TargetUser:    slot.targetUser,
		ClientVersion: cleanAuditVal(string(conn.ClientVersion()), 128),
	})
	if err != nil || !resp.OK {
		s.removeActiveConn(connID)
		reason := "consume_rpc_failed"
		if err == nil && resp.Error != "" {
			reason = resp.Error
		}
		EmitAudit(AuditEvent{
			Event: "auth_fail", GrantID: slot.grantID, ConnectionID: connID, SessionRef: slot.sessionRef,
			HostID: s.hostID, InstID: s.instID, TargetUser: slot.targetUser, TargetUID: -1,
			RemoteIP: remoteIP, Reason: reason, Priority: 4,
		})
		return nil, errors.New("authentication failed")
	}

	// 计算有效单调租约截止与 Web Session 绝对截止（取最严格值）
	now := s.nowFn()
	effMaxLease := maxLeaseSec
	if slot.maxLeaseSec > 0 && slot.maxLeaseSec < effMaxLease {
		effMaxLease = slot.maxLeaseSec
	}
	leaseDur := computeMonotonicLease(now, resp.LeaseSec, resp.LeaseUntil, resp.SessionTTLSec, resp.SessionExpiresAt, effMaxLease)
	if leaseDur <= 0 {
		s.removeActiveConn(connID)
		return nil, errors.New("lease expired")
	}

	ac.mu.Lock()
	if ac.revoked {
		ac.mu.Unlock()
		s.removeActiveConn(connID)
		return nil, errors.New("revoked during consume")
	}
	ac.leaseMono = now.Add(leaseDur)
	ac.maxLease = time.Duration(effMaxLease) * time.Second
	if resp.SessionExpiresAt > 0 {
		ac.sessionExp = time.Unix(resp.SessionExpiresAt, 0)
	}
	ac.state = connAuthenticated
	ac.mu.Unlock()

	EmitAudit(AuditEvent{
		Event: "auth_ok", GrantID: slot.grantID, ConnectionID: connID, SessionRef: slot.sessionRef,
		HostID: s.hostID, InstID: s.instID, TargetUser: slot.targetUser, TargetUID: -1,
		RemoteIP: remoteIP, Priority: 6,
	})

	return &ssh.Permissions{
		Extensions: map[string]string{
			"hm_conn_id": connID,
		},
	}, nil
}

func (s *Server) handleSessionChannel(ac *activeSSHConn, ch ssh.Channel, inReqs <-chan *ssh.Request) {
	defer ch.Close()

	var (
		ptyRequested   bool
		sessionStarted bool
		term           = "xterm-256color"
		cols           = uint16(80)
		rows           = uint16(24)
		shell          *ShellSession
		runner         sessionRunner
		closeReason    = "normal_exit"
		exitCode       atomic.Int32
		procsReaped    = true
	)

	defer func() {
		if runner != nil {
			procsReaped = ac.ensureReaped()
		}
		ac.mu.Lock()
		if ac.revoked && ac.revokeReason != "" {
			closeReason = ac.revokeReason
		}
		targetUID := ac.targetUID
		ac.mu.Unlock()

		EmitAudit(AuditEvent{
			Event: "session_end", GrantID: ac.grantID, ConnectionID: ac.connectionID, SessionRef: ac.sessionRef,
			HostID: s.hostID, InstID: s.instID, TargetUser: ac.targetUser, TargetUID: targetUID,
			RemoteIP: ac.remoteIP, Reason: closeReason, IOClosed: true, ProcsReaped: procsReaped, Priority: 6,
		})
		s.control.NotifyClose(protocol.SSHCloseNotifyMsg{
			ConnectionID: ac.connectionID,
			GrantID:      ac.grantID,
			Reason:       closeReason,
			ExitCode:     int(exitCode.Load()),
			ProcsReaped:  procsReaped,
			ClosedAt:     s.nowFn().UTC().Unix(),
		})
	}()

	shellDone := make(chan struct{})
	var shellDoneOnce sync.Once
	markShellDone := func() {
		shellDoneOnce.Do(func() { close(shellDone) })
	}

	for {
		select {
		case <-ac.closedCh:
			closeReason = "revoked_or_expired"
			return
		case <-shellDone:
			return
		case req, ok := <-inReqs:
			if !ok {
				if runner != nil {
					select {
					case <-shellDone:
					case <-time.After(300 * time.Millisecond):
					}
				}
				return
			}
			switch req.Type {
			case "pty-req":
				if ptyRequested || sessionStarted {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					continue
				}
				t, c, r, ok := parsePTYReq(req.Payload)
				if !ok {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					continue
				}
				ptyRequested = true
				term, cols, rows = t, c, r
				if req.WantReply {
					_ = req.Reply(true, nil)
				}

			case "window-change":
				c, r, ok := parseWindowChange(req.Payload)
				if ok {
					cols, rows = c, r
					if shell != nil {
						_ = shell.SetWinSize(cols, rows)
					}
				}
				if req.WantReply {
					_ = req.Reply(ok, nil)
				}

			case "shell":
				if sessionStarted || !ptyRequested {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					continue
				}
				ac.mu.Lock()
				revoked := ac.revoked
				ac.mu.Unlock()
				if revoked {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					closeReason = "revoked_before_shell"
					return
				}

				sh, err := s.shellStarter(ShellStartOptions{
					ConnectionID: ac.connectionID,
					TargetUser:   ac.targetUser,
					Term:         term,
					Cols:         cols,
					Rows:         rows,
					LauncherPath: s.launcherPath,
				})
				if err != nil {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					closeReason = "shell_start_failed"
					EmitAudit(AuditEvent{
						Event: "session_start", GrantID: ac.grantID, ConnectionID: ac.connectionID, SessionRef: ac.sessionRef,
						HostID: s.hostID, InstID: s.instID, TargetUser: ac.targetUser, TargetUID: -1,
						RemoteIP: ac.remoteIP, Reason: err.Error(), Priority: 4,
					})
					return
				}

				ac.mu.Lock()
				if ac.revoked {
					ac.mu.Unlock()
					_ = sh.TerminateAndReap()
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					closeReason = "revoked_during_shell_start"
					return
				}
				ac.runner = sh
				ac.targetUID = int(sh.TargetUID)
				ac.mu.Unlock()

				shell = sh
				runner = sh
				sessionStarted = true
				if req.WantReply {
					_ = req.Reply(true, nil)
				}

				EmitAudit(AuditEvent{
					Event: "session_start", GrantID: ac.grantID, ConnectionID: ac.connectionID, SessionRef: ac.sessionRef,
					HostID: s.hostID, InstID: s.instID, TargetUser: sh.TargetUser, TargetUID: int(sh.TargetUID),
					RemoteIP: ac.remoteIP, LoginUIDStatus: sh.LoginUIDStatus, Priority: 6,
				})

				// 启动 PTY <-> SSH Channel 双向流桥接，Shell 退出后回报 exit-status 并收口
				go func(sess *ShellSession) {
					defer markShellDone()

					var (
						outWriter io.Writer = ch
						inWriter  io.Writer = sess.PTY.Master
						cwdStop   chan struct{}
						cwdWg     sync.WaitGroup
					)
					if ac.displayName != "" {
						tw := newTitleRewriteWriter(ch, ac.displayName, sess.HomeDir)
						tw.EmitInitial(readShellForegroundCWD(sess))
						outWriter = tw

						cwdHintCh := make(chan struct{}, 1)
						inWriter = &newlineHintWriter{dst: sess.PTY.Master, hintCh: cwdHintCh}
						cwdStop = make(chan struct{})
						cwdWg.Add(1)
						go func() {
							defer cwdWg.Done()
							tk := time.NewTicker(1500 * time.Millisecond)
							defer tk.Stop()
							for {
								select {
								case <-cwdStop:
									return
								case <-ac.closedCh:
									return
								case <-cwdHintCh:
									// 给刚敲下的 cd 等命令留 120ms 生效窗口，再同步最新工作目录
									timer := time.NewTimer(120 * time.Millisecond)
									select {
									case <-cwdStop:
										timer.Stop()
										return
									case <-ac.closedCh:
										timer.Stop()
										return
									case <-timer.C:
										tw.UpdateCWD(readShellForegroundCWD(sess))
									}
								case <-tk.C:
									tw.UpdateCWD(readShellForegroundCWD(sess))
								}
							}
						}()
					}

					var ioWg sync.WaitGroup
					ioWg.Add(1)
					go func() {
						defer ioWg.Done()
						_, _ = io.Copy(outWriter, sess.PTY.Master)
					}()
					go func() {
						_, _ = io.Copy(inWriter, ch)
						// 客户端主动断流时关闭 PTY 通知子进程 SIGHUP
						sess.CloseIO()
					}()

					code, _ := sess.Wait()
					exitCode.Store(int32(code))
					if cwdStop != nil {
						close(cwdStop)
						cwdWg.Wait()
					}
					// 留极短窗口让 PTY 尾输出刷完到 SSH Channel
					ioDone := make(chan struct{})
					go func() {
						ioWg.Wait()
						close(ioDone)
					}()
					select {
					case <-ioDone:
					case <-time.After(150 * time.Millisecond):
					}
					var statusBuf [4]byte
					binary.BigEndian.PutUint32(statusBuf[:], uint32(code))
					_, _ = ch.SendRequest("exit-status", false, statusBuf[:])
					_ = ch.CloseWrite()
					_ = ch.Close()
					ac.markIOClosed()
				}(sh)

			case "subsystem":
				name, ok := parseSubsystemReq(req.Payload)
				if !ok || name != "sftp" || sessionStarted || ptyRequested {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					continue
				}
				ac.mu.Lock()
				revoked := ac.revoked
				ac.mu.Unlock()
				if revoked {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					closeReason = "revoked_before_sftp"
					return
				}

				sftpSess, err := s.sftpStarter(SFTPStartOptions{
					ConnectionID: ac.connectionID,
					TargetUser:   ac.targetUser,
					LauncherPath: s.launcherPath,
				})
				if err != nil {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					closeReason = "sftp_start_failed"
					EmitAudit(AuditEvent{
						Event: "session_start", GrantID: ac.grantID, ConnectionID: ac.connectionID, SessionRef: ac.sessionRef,
						HostID: s.hostID, InstID: s.instID, TargetUser: ac.targetUser, TargetUID: -1,
						RemoteIP: ac.remoteIP, Reason: "sftp:" + err.Error(), Priority: 4,
					})
					return
				}

				ac.mu.Lock()
				if ac.revoked {
					ac.mu.Unlock()
					_ = sftpSess.TerminateAndReap()
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					closeReason = "revoked_during_sftp_start"
					return
				}
				ac.runner = sftpSess
				ac.targetUID = int(sftpSess.TargetUID)
				ac.mu.Unlock()

				runner = sftpSess
				sessionStarted = true
				if req.WantReply {
					_ = req.Reply(true, nil)
				}

				EmitAudit(AuditEvent{
					Event: "session_start", GrantID: ac.grantID, ConnectionID: ac.connectionID, SessionRef: ac.sessionRef,
					HostID: s.hostID, InstID: s.instID, TargetUser: sftpSess.TargetUser, TargetUID: int(sftpSess.TargetUID),
					RemoteIP: ac.remoteIP, Reason: "subsystem=sftp", LoginUIDStatus: sftpSess.LoginUIDStatus, Priority: 6,
				})

				// 启动 SFTP 子进程 stdio <-> SSH Channel 双向纯二进制桥接
				go func(sess *SFTPSession) {
					defer markShellDone()
					var ioWg sync.WaitGroup
					ioWg.Add(1)
					go func() {
						defer ioWg.Done()
						_, _ = io.Copy(ch, sess.Stdout)
					}()
					go func() {
						_, _ = io.Copy(sess.Stdin, ch)
						_ = sess.Stdin.Close()
					}()

					code, _ := sess.Wait()
					exitCode.Store(int32(code))
					ioDone := make(chan struct{})
					go func() {
						ioWg.Wait()
						close(ioDone)
					}()
					select {
					case <-ioDone:
					case <-time.After(150 * time.Millisecond):
					}
					var statusBuf [4]byte
					binary.BigEndian.PutUint32(statusBuf[:], uint32(code))
					_, _ = ch.SendRequest("exit-status", false, statusBuf[:])
					_ = ch.CloseWrite()
					_ = ch.Close()
					ac.markIOClosed()
				}(sftpSess)

			default:
				// 显式拒绝 exec / 非 sftp subsystem / env / auth-agent-req / x11-req 等所有非白名单请求
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
			}
		}
	}
}

// leaseMonitorLoop 将硬截止检查与异步续租解耦（P1-5）：
// - 主循环绝不执行阻塞网络 I/O，确保单调租约到期或 Web Session 绝对截止时立即切断 raw TCP；
// - 异步单飞续租收到迟到回复时，若连接已撤销或已过期绝不复活租约。
func (s *Server) leaseMonitorLoop(ctx context.Context, ac *activeSSHConn, stopCh <-chan struct{}) {
	renewTicker := time.NewTicker(s.renewInterval)
	defer renewTicker.Stop()

	checkIv := 100 * time.Millisecond
	if s.renewInterval < checkIv {
		checkIv = s.renewInterval / 2
		if checkIv < 20*time.Millisecond {
			checkIv = 20 * time.Millisecond
		}
	}
	checkTicker := time.NewTicker(checkIv)
	defer checkTicker.Stop()

	var seq atomic.Uint64
	var renewInFlight atomic.Bool

	for {
		select {
		case <-stopCh:
			return
		case <-ac.closedCh:
			return
		case <-ctx.Done():
			ac.forceTerminate("server_shutdown")
			return
		case <-checkTicker.C:
			now := s.nowFn()
			ac.mu.Lock()
			expired := now.After(ac.leaseMono) || (!ac.sessionExp.IsZero() && now.After(ac.sessionExp))
			targetUID := ac.targetUID
			ac.mu.Unlock()
			if expired {
				ioClosed, reaped := ac.forceTerminate("lease_expired")
				EmitAudit(AuditEvent{
					Event: "lease_expired", GrantID: ac.grantID, ConnectionID: ac.connectionID, SessionRef: ac.sessionRef,
					HostID: s.hostID, InstID: s.instID, TargetUser: ac.targetUser, TargetUID: targetUID,
					RemoteIP: ac.remoteIP, Reason: "lease_expired", IOClosed: ioClosed, ProcsReaped: reaped, Priority: 5,
				})
				return
			}
		case <-renewTicker.C:
			s.mu.RLock()
			ctrlOK := s.ctrlConnected
			curGen := s.ctrlGen
			s.mu.RUnlock()
			if !ctrlOK {
				// 断链绝不续租，静待上次有效租约自然到期
				continue
			}
			if !renewInFlight.CompareAndSwap(false, true) {
				// 上一轮续租仍在途，不堆积不阻塞硬截止检查
				continue
			}
			curSeq := seq.Add(1)
			go func(gen, rseq uint64) {
				defer renewInFlight.Store(false)
				rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				resp, err := s.control.RenewLease(rpcCtx, protocol.SSHRenewLeaseMsg{
					ConnectionID: ac.connectionID,
					GrantID:      ac.grantID,
					Seq:          rseq,
				})
				cancel()
				if err != nil {
					return
				}
				if resp.Revoked {
					reason := resp.Reason
					if reason == "" {
						reason = "revoked_by_control"
					}
					ioClosed, reaped := ac.forceTerminate(reason)
					ac.mu.Lock()
					targetUID := ac.targetUID
					ac.mu.Unlock()
					EmitAudit(AuditEvent{
						Event: "session_revoke", GrantID: ac.grantID, ConnectionID: ac.connectionID, SessionRef: ac.sessionRef,
						HostID: s.hostID, InstID: s.instID, TargetUser: ac.targetUser, TargetUID: targetUID,
						RemoteIP: ac.remoteIP, Reason: reason, IOClosed: ioClosed, ProcsReaped: reaped, Priority: 5,
					})
					return
				}
				if !resp.OK {
					return
				}

				// 复核控制代次未在 RPC 期间断连切换，且目标账户仍获当前策略允许
				s.mu.RLock()
				stillValid := s.ctrlConnected && s.ctrlGen == gen && s.enabled && slices.Contains(s.allowedUsers, ac.targetUser)
				s.mu.RUnlock()
				if !stillValid {
					return
				}

				now := s.nowFn()
				ac.mu.Lock()
				// P1-5：迟到回复绝不复活已撤销或已过期的租约
				if ac.revoked || now.After(ac.leaseMono) || (!ac.sessionExp.IsZero() && now.After(ac.sessionExp)) {
					ac.mu.Unlock()
					return
				}
				capSec := int(ac.maxLease.Seconds())
				if capSec <= 0 {
					capSec = model.DefaultSSHLeaseSec
				}
				var sessExpUnix int64
				if !ac.sessionExp.IsZero() {
					sessExpUnix = ac.sessionExp.Unix()
				}
				extDur := computeMonotonicLease(now, resp.LeaseSec, resp.LeaseUntil, 0, sessExpUnix, capSec)
				if extDur > 0 {
					newDeadline := now.Add(extDur)
					if newDeadline.After(ac.leaseMono) {
						ac.leaseMono = newDeadline
					}
				}
				ac.mu.Unlock()
			}(curGen, curSeq)
		}
	}
}

// terminateBatch 两阶段批量强踢（P1-5）：先全量切断全部目标的 TCP 与 PTY I/O，再逐个回收进程，
// 确保第一条慢回收连接绝不推迟后续连接的网络断流。
func (s *Server) terminateBatch(targets []*activeSSHConn, reason string) (ioClosedAll, procsReapedAll bool) {
	if len(targets) == 0 {
		return true, true
	}
	for _, ac := range targets {
		ac.markRevokedAndCloseIO(reason)
	}
	ioClosedAll = true
	procsReapedAll = true
	for _, ac := range targets {
		reapedOK := ac.ensureReaped()
		if !reapedOK {
			procsReapedAll = false
		}
		ac.mu.Lock()
		targetUID := ac.targetUID
		ac.mu.Unlock()
		EmitAudit(AuditEvent{
			Event: "session_revoke", GrantID: ac.grantID, ConnectionID: ac.connectionID, SessionRef: ac.sessionRef,
			HostID: s.hostID, InstID: s.instID, TargetUser: ac.targetUser, TargetUID: targetUID,
			RemoteIP: ac.remoteIP, Reason: reason, IOClosed: true, ProcsReaped: reapedOK, Priority: 5,
		})
	}
	return ioClosedAll, procsReapedAll
}

// Revoke 处理控制面 MsgSSHRevoke：支持按 connection / session / all 毫秒级切断 TCP、PTY 与进程，
// 清空匹配 Prepared 槽并返回分离回执（io_closed / procs_reaped / remaining_conns）。
func (s *Server) Revoke(msg protocol.SSHRevokeMsg) protocol.SSHRevokeAckMsg {
	reason := strings.TrimSpace(msg.Reason)
	if reason == "" {
		reason = "revoked_by_admin"
	}

	switch msg.Scope {
	case model.SSHRevokeScopeAll:
		// P1-6：支持按 IssuedBeforeUnix 限定范围，防止迟到的全量撤销重放误清重置后的新 Grant
		s.grants.ClearPreparedBefore(msg.IssuedBeforeUnix)
	case model.SSHRevokeScopeSession:
		if msg.SessionRef != "" {
			s.markSessionRevoked(msg.SessionRef)
			s.grants.RevokeBySession(msg.SessionRef)
		}
	}

	matchesConn := func(ac *activeSSHConn) bool {
		switch msg.Scope {
		case model.SSHRevokeScopeAll:
			if msg.IssuedBeforeUnix > 0 {
				return ac.createdAtUnix <= msg.IssuedBeforeUnix
			}
			return true
		case model.SSHRevokeScopeSession:
			return msg.SessionRef != "" && (ac.sessionRef == msg.SessionRef || ac.grantID == msg.SessionRef)
		case model.SSHRevokeScopeConnection:
			return msg.ConnectionID != "" && (ac.connectionID == msg.ConnectionID || ac.grantID == msg.ConnectionID)
		default:
			return false
		}
	}

	var targets []*activeSSHConn
	s.mu.RLock()
	for _, ac := range s.conns {
		if matchesConn(ac) {
			targets = append(targets, ac)
		}
	}
	s.mu.RUnlock()

	ioClosedAll, procsReapedAll := s.terminateBatch(targets, reason)

	s.b1.MaybeEnterIdle()

	// 统计撤销后仍匹配目标的残余连接数
	remaining := 0
	s.mu.RLock()
	for _, ac := range s.conns {
		ac.mu.Lock()
		alive := !ac.revoked
		ac.mu.Unlock()
		if alive && matchesConn(ac) {
			remaining++
		}
	}
	s.mu.RUnlock()

	return protocol.SSHRevokeAckMsg{
		RevokeID:       msg.RevokeID,
		OK:             true,
		IOClosed:       ioClosedAll,
		ProcsReaped:    procsReapedAll,
		RemainingConns: remaining,
	}
}

// Stop 关闭 B1 监听并断开全部活跃 SSH 会话。
func (s *Server) Stop() {
	s.SetDraining(true)
	s.b1.Stop()
	_ = s.Revoke(protocol.SSHRevokeMsg{Scope: model.SSHRevokeScopeAll, Reason: "agent_shutdown"})
	// hm:if webssh
	s.mu.Lock()
	clear(s.webrtcSessions)
	s.mu.Unlock()
	// hm:end
}

func (s *Server) getActiveConn(connID string) *activeSSHConn {
	if connID == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.conns[connID]
}

func (s *Server) removeActiveConn(connID string) {
	if connID == "" {
		return
	}
	s.mu.Lock()
	delete(s.conns, connID)
	// hm:if webssh
	for sid, cid := range s.webrtcSessions {
		if cid == connID {
			delete(s.webrtcSessions, sid)
		}
	}
	// hm:end
	s.mu.Unlock()
	s.b1.MaybeEnterIdle()
}

func (s *Server) markSessionRevoked(sessionRef string) {
	now := s.nowFn()
	s.mu.Lock()
	for k, exp := range s.revokedSessions {
		if now.After(exp) {
			delete(s.revokedSessions, k)
		}
	}
	s.revokedSessions[sessionRef] = now.Add(15 * time.Minute)
	s.mu.Unlock()
}

func (s *Server) isSessionRevoked(sessionRef string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.isSessionRevokedLocked(sessionRef)
}

func (s *Server) isSessionRevokedLocked(sessionRef string) bool {
	if sessionRef == "" {
		return false
	}
	exp, ok := s.revokedSessions[sessionRef]
	return ok && s.nowFn().Before(exp)
}

func (s *Server) acquireKEXBudget(ip string) bool {
	select {
	case s.kexSem <- struct{}{}:
	default:
		return false
	}
	s.kexIPMu.Lock()
	defer s.kexIPMu.Unlock()
	if s.kexIPCount[ip] >= defaultKEXPerIPMax {
		<-s.kexSem
		return false
	}
	if len(s.kexIPCount) >= 1024 && s.kexIPCount[ip] == 0 {
		<-s.kexSem
		return false
	}
	s.kexIPCount[ip]++
	return true
}

func (s *Server) releaseKEXBudget(ip string) {
	s.kexIPMu.Lock()
	if n := s.kexIPCount[ip]; n <= 1 {
		delete(s.kexIPCount, ip)
	} else {
		s.kexIPCount[ip] = n - 1
	}
	s.kexIPMu.Unlock()
	<-s.kexSem
}

func computeMonotonicLease(now time.Time, leaseSec int, leaseUntilUnix int64, sessTTLSec int, sessExpUnix int64, maxLeaseSec int) time.Duration {
	if maxLeaseSec <= 0 {
		maxLeaseSec = model.DefaultSSHLeaseSec
	}
	dur := time.Duration(maxLeaseSec) * time.Second
	if leaseSec > 0 {
		if d := time.Duration(leaseSec) * time.Second; d < dur {
			dur = d
		}
	} else if leaseUntilUnix > 0 {
		d := time.Unix(leaseUntilUnix, 0).Sub(now)
		if d < dur {
			dur = d
		}
	}
	if sessTTLSec > 0 {
		if d := time.Duration(sessTTLSec) * time.Second; d < dur {
			dur = d
		}
	} else if sessExpUnix > 0 {
		d := time.Unix(sessExpUnix, 0).Sub(now)
		if d < dur {
			dur = d
		}
	}
	return dur
}

func parsePTYReq(payload []byte) (term string, cols, rows uint16, ok bool) {
	if len(payload) < 4 {
		return "", 0, 0, false
	}
	tLen := int(binary.BigEndian.Uint32(payload[0:4]))
	if tLen < 0 || len(payload) < 4+tLen+8 {
		return "", 0, 0, false
	}
	term = sanitizeTerm(string(payload[4 : 4+tLen]))
	c := binary.BigEndian.Uint32(payload[4+tLen : 8+tLen])
	r := binary.BigEndian.Uint32(payload[8+tLen : 12+tLen])
	return term, clampWinDim(c, 80), clampWinDim(r, 24), true
}

func parseSubsystemReq(payload []byte) (string, bool) {
	if len(payload) < 4 {
		return "", false
	}
	n := int(binary.BigEndian.Uint32(payload[0:4]))
	if n <= 0 || n > 64 || len(payload) != 4+n {
		return "", false
	}
	return string(payload[4 : 4+n]), true
}

func parseWindowChange(payload []byte) (cols, rows uint16, ok bool) {
	if len(payload) < 8 {
		return 0, 0, false
	}
	c := binary.BigEndian.Uint32(payload[0:4])
	r := binary.BigEndian.Uint32(payload[4:8])
	return clampWinDim(c, 80), clampWinDim(r, 24), true
}

func clampWinDim(v uint32, fallback uint16) uint16 {
	if v == 0 {
		return fallback
	}
	if v > 500 {
		return 500
	}
	return uint16(v)
}

func extractRemoteIP(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}

func generateConnectionID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "conn_" + hex.EncodeToString(b[:])
}
