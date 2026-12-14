package agentgw

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

const (
	relayIdleTimeout       = 300 * time.Second // 双向均静默超过 300s 才断开（P0-A，不腰斩 >120s 单向 2.6 GiB 传输）
	relayHalfCloseDrain    = 2 * time.Second   // 半关闭后等待对端回执排空宽限
	relayMaxSessionLife    = 2 * time.Hour
	relayFrameOverhead     = 16 * 1024 * 1024 // 为清单、帧头与状态交互预留 16 MiB 配额余量
	agentStreamReadBufSize = 32 << 10
	bridgeCopyBufSize      = 256 << 10
)

var (
	streamReaderPool = sync.Pool{
		New: func() any {
			return bufio.NewReaderSize(nil, agentStreamReadBufSize)
		},
	}
	bridgeBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, bridgeCopyBufSize)
			return &b
		},
	}
)

type desiredConfigSnapshot struct {
	fleetEpoch int64
	revoked    []string
	// hm:if network
	networkConfigSnapshot
	// hm:end
	sshCfg model.DirectSSHSettings
}

// isStrictPQAuthEnabled 返回控制面是否拒绝未携带 ML-DSA-87 频道绑定证明的旧版 Agent（全网升级完成后开启）。
func isStrictPQAuthEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("HOSTMOON_STRICT_PQ_AUTH")))
	return v == "1" || v == "true" || v == "yes"
}

// EventCallbacks 将网关收到的实时数据回调给上层告警、调度与配置编排模块。
type EventCallbacks struct {
	OnHostMetrics func(hostID string, samples []model.HostMetricSample)
	// hm:if network
	OnNetProbes func(sourceHostID string, samples []model.NetProbeSample)
	// hm:end
	OnHostOnline       func(hostID string)
	OnHostOffline      func(hostID string)
	OnTransferProgress func(hostID string, msg protocol.TransferProgressMsg)
}

// AgentSession 封装单个在线 Agent 的 Yamux 控制会话。
type AgentSession struct {
	HostID         string
	InstallationID string
	CertSerial     string // 当前 mTLS 握手呈现的客户端证书 serial，供安全续签核对（P0-D）
	RemoteIP       string
	ConnectedAt    time.Time
	Session        *yamux.Session
	TLSBinding     []byte // TLS 1.3 (ML-KEM-1024) ExportKeyingMaterial 32B 频道绑定值，用于 ML-DSA-87 双向验证

	mu            sync.Mutex
	lastHeartbeat time.Time
	ingest        *model.AgentIngestStats
	// hm:if network
	traceV4Protocols []string // 绑定当前已校验 Hello，避免重连时误用上一会话能力
	traceV6Protocols []string
	probeSchedule    *model.ProbeSchedule
	traceIPv4        traceIPv4Egress // 与 sessions 一起由 Gateway.mu 保护
	managedEgress    managedEgress   // MCP 另一族出口证明，仅由 Gateway.mu 保护
	// hm:end
	PQAuthVerified    bool
	PQIdentityPubB64  string
	helloVersion      string
	helloModules      []string // 与 helloVersion 一起从同一份已校验 Hello 更新
	unknownLegacyCaps bool
	uninstallReceipts bool
}

// Gateway 是监听在 :18444 上的 HostMoon 原生 mTLS 网关，按 ALPN 分流。
type Gateway struct {
	listenAddr string
	auth       *pki.Authority
	meta       *storage.MetaStore
	metrics    *storage.MetricsStore
	callbacks  EventCallbacks

	mu        sync.RWMutex
	sessions  map[string]*AgentSession // hostID -> active session
	egress    egressIndex              // 与 sessions 同锁，成员变化时失效
	listener  net.Listener
	closeOnce sync.Once

	kickEpoch        atomic.Uint64
	uninstallWaiters sync.Map // request ID -> *UninstallWaiter，独立于已吊销的控制连接

	// 配置摘要缓存与推送防重入（O-11 / O-14）
	fleetEpoch   atomic.Int64
	digestMu     sync.RWMutex
	digestCache  map[string]cachedDigest
	pushInFlight map[string]struct{}

	// via_control 模式大文件数据面会合表：transfer_id -> waiting pair
	dataMu   sync.Mutex
	dataWait map[string]*dataPair

	// 活跃传输 attempt 的服务端状态与按 attemptID 串行化协调器：
	// 统一协调 DB 进度写入、终态提交封口与 SSE 事件发布，保证权威 committed 落库发布后绝无迟到非终态帧入队。
	txMetaMu       sync.Mutex
	txMeta         map[int64]*transferAttemptMeta
	txByTransferID map[string]*transferIDBinding

	// 直连 SSH Outbox 推送防重入表（避免实时推送、重连补推与 20s 周期扫描并发重发同一条目）
	sshRevokeMu       sync.Mutex
	sshRevokeInFlight map[string]struct{}

	// hm:if network
	// 带宽测速中继节点 R 关闭连接前上报的两段 TCP 统计等待表：sessionID -> waiter
	bwRelayMu      sync.Mutex
	bwRelayWaiters map[string]*bwRelayWaiter
	// hm:end
}

const txMetaEvictLimit = 2048

type transferIDBinding struct {
	activeAttemptID int64
	lastTouchedUnix int64
}

type transferAttemptMeta struct {
	mu              sync.Mutex
	hostID          string // 唯一允许上报该传输 attempt 进度的接收端主机 ID（与 step_attempts.host_id / SSE HostID 严格一致）
	runID           string // 归属 TaskRun ID
	transferID      string // 归属 transfer_id
	routeMode       string
	relayName       string
	linkSummary     string
	registered      bool        // 仅经 RegisterAttemptTransfer 显式登记的活跃传输才允许接收 handleTransferProgress
	sealed          atomic.Bool // 原子封口标志，与淘汰扫描并发读取 100% 无 data race
	committedSent   bool        // 仅在 CommitAttemptTransfer 真正落盘成功后置位
	maxFilesDone    int
	maxBytesDone    int64
	maxSubRank      int
	lastTouchedUnix atomic.Int64
}

func transferSubPhaseRank(phase string) int {
	switch strings.ToLower(strings.TrimSpace(phase)) {
	case "connecting", "queued":
		return 0
	case "streaming", "transferring":
		return 1
	case "verifying", "committed", "done", "success":
		return 2
	default:
		return 1
	}
}

type cachedDigest struct {
	version    int64
	fleetEpoch int64
	digest     string
}

type dataPair struct {
	sender    net.Conn
	receiver  net.Conn
	purpose   string
	srcHostID string
	dstHostID string
	maxBytes  int64
	done      chan struct{}
	created   time.Time
}

func NewGateway(listenAddr string, auth *pki.Authority, meta *storage.MetaStore, metrics *storage.MetricsStore, cb EventCallbacks) *Gateway {
	return &Gateway{
		listenAddr:        listenAddr,
		auth:              auth,
		meta:              meta,
		metrics:           metrics,
		callbacks:         cb,
		sessions:          make(map[string]*AgentSession),
		digestCache:       make(map[string]cachedDigest),
		pushInFlight:      make(map[string]struct{}),
		dataWait:          make(map[string]*dataPair),
		txMeta:            make(map[int64]*transferAttemptMeta),
		txByTransferID:    make(map[string]*transferIDBinding),
		sshRevokeInFlight: make(map[string]struct{}),
	}
}

func (g *Gateway) getOrCreateAttemptMeta(attemptID int64) (*transferAttemptMeta, bool) {
	nowUnix := time.Now().UTC().Unix()
	g.txMetaMu.Lock()
	defer g.txMetaMu.Unlock()
	if g.txMeta == nil {
		g.txMeta = make(map[int64]*transferAttemptMeta)
	}
	if st, ok := g.txMeta[attemptID]; ok {
		st.lastTouchedUnix.Store(nowUnix)
		return st, false
	}
	// 有界淘汰超期已封口条目（sealed 与 lastTouchedUnix 均为原子读写，0 data race）
	if len(g.txMeta) > txMetaEvictLimit {
		cutoff := nowUnix - 1800
		for id, st := range g.txMeta {
			if st.sealed.Load() && st.lastTouchedUnix.Load() < cutoff {
				delete(g.txMeta, id)
			}
		}
		// 若极端高吞吐下全部封口条目都未满 30m，仍按封口态有界裁剪防内存膨胀
		if len(g.txMeta) > txMetaEvictLimit*2 {
			for id, st := range g.txMeta {
				if st.sealed.Load() {
					delete(g.txMeta, id)
					if len(g.txMeta) <= txMetaEvictLimit {
						break
					}
				}
			}
		}
	}
	st := &transferAttemptMeta{}
	st.lastTouchedUnix.Store(nowUnix)
	g.txMeta[attemptID] = st
	return st, true
}

func (g *Gateway) discardUnregisteredAttemptMeta(attemptID int64, st *transferAttemptMeta) {
	st.mu.Lock()
	if !st.registered {
		st.sealed.Store(true)
	}
	shouldDelete := !st.registered
	st.mu.Unlock()
	if shouldDelete {
		g.txMetaMu.Lock()
		if g.txMeta[attemptID] == st {
			delete(g.txMeta, attemptID)
		}
		g.txMetaMu.Unlock()
	}
}

// RegisterAttemptTransfer 登记活跃传输 attempt 的接收端归属（hostID/runID/transferID）与服务端链路摘要。
// 仅当调度器持久化 attemptNum == 1（首次尝试）且 transferID 非空时，才为兼容旧 Agent 独立子流无 AttemptID 帧建立反向绑定；
// attemptNum != 1（如重试或未指定）绝不写入反向绑定并主动清理旧条目，即使缓存经淘汰重建也不会把后续重试误判为首次。
func (g *Gateway) RegisterAttemptTransfer(attemptID int64, attemptNum int, runID, transferID, hostID, routeMode, relayName, linkSummary string) {
	if g == nil || attemptID <= 0 {
		return
	}
	hostID = strings.TrimSpace(hostID)
	runID = strings.TrimSpace(runID)
	transferID = strings.TrimSpace(transferID)

	st, _ := g.getOrCreateAttemptMeta(attemptID)
	nowUnix := time.Now().UTC().Unix()
	st.mu.Lock()
	st.hostID = hostID
	st.runID = runID
	st.transferID = transferID
	st.routeMode = routeMode
	st.relayName = relayName
	st.linkSummary = linkSummary
	st.registered = true
	st.sealed.Store(false)
	st.committedSent = false
	st.maxFilesDone = 0
	st.maxBytesDone = 0
	st.maxSubRank = -1
	st.lastTouchedUnix.Store(nowUnix)
	st.mu.Unlock()

	if transferID != "" {
		g.txMetaMu.Lock()
		if g.txByTransferID == nil {
			g.txByTransferID = make(map[string]*transferIDBinding)
		}
		if len(g.txByTransferID) > txMetaEvictLimit {
			cutoff := nowUnix - 1800
			for tid, bind := range g.txByTransferID {
				owner := g.txMeta[bind.activeAttemptID]
				if bind.activeAttemptID <= 0 || owner == nil || (owner.sealed.Load() && bind.lastTouchedUnix < cutoff) {
					delete(g.txByTransferID, tid)
				}
			}
			if len(g.txByTransferID) > txMetaEvictLimit*2 {
				for tid, bind := range g.txByTransferID {
					owner := g.txMeta[bind.activeAttemptID]
					if bind.activeAttemptID <= 0 || owner == nil || owner.sealed.Load() {
						delete(g.txByTransferID, tid)
						if len(g.txByTransferID) <= txMetaEvictLimit {
							break
						}
					}
				}
			}
		}
		if attemptNum == 1 {
			g.txByTransferID[transferID] = &transferIDBinding{
				activeAttemptID: attemptID,
				lastTouchedUnix: nowUnix,
			}
		} else {
			// 非首次 attempt（重试复用 transfer_id）：明确禁用独立子流无 ID 帧补齐并清除旧绑定
			delete(g.txByTransferID, transferID)
		}
		g.txMetaMu.Unlock()
	}
}

// CommitAttemptTransfer 在按 attemptID 串行化的锁内原子执行：
// 1. 单 SQL 落盘最终进度（committed/100%）、回执与 attempt=success；
// 2. 仅当 SQL UPDATE 实际命中目标行（非 storage.ErrNotFound）时才封口、清绑定并发布唯一权威 committed 终态；
// 3. 若记录已被历史清理删除或写库失败，绝不封口也不广播虚假 committed。
func (g *Gateway) CommitAttemptTransfer(attemptID int64, hostID, transferID, runID string, doneProg model.TransferProgress, receiptJSON string) error {
	if g == nil || attemptID <= 0 {
		return errors.New("invalid attempt id")
	}
	st, created := g.getOrCreateAttemptMeta(attemptID)
	st.mu.Lock()

	if doneProg.LinkSummary == "" && st.linkSummary != "" {
		doneProg.LinkSummary = st.linkSummary
	}
	if doneProg.RouteMode == "" && st.routeMode != "" {
		doneProg.RouteMode = st.routeMode
	}
	if doneProg.RelayHostName == "" && st.relayName != "" {
		doneProg.RelayHostName = st.relayName
	}
	doneBytes, err := json.Marshal(doneProg)
	if err != nil {
		st.mu.Unlock()
		if created {
			g.discardUnregisteredAttemptMeta(attemptID, st)
		}
		return err
	}
	if err := g.meta.FinalizeTransferAttemptSuccess(attemptID, string(doneBytes), receiptJSON); err != nil {
		st.mu.Unlock()
		if created {
			g.discardUnregisteredAttemptMeta(attemptID, st)
		}
		return err
	}

	nowUnix := time.Now().UTC().Unix()
	st.sealed.Store(true)
	st.lastTouchedUnix.Store(nowUnix)
	if doneProg.FilesDone > st.maxFilesDone {
		st.maxFilesDone = doneProg.FilesDone
	}
	if doneProg.BytesDone > st.maxBytesDone {
		st.maxBytesDone = doneProg.BytesDone
	}
	st.maxSubRank = 2
	txID := st.transferID
	if txID == "" {
		txID = strings.TrimSpace(transferID)
	}
	if !st.committedSent {
		st.committedSent = true
		if cb := g.getCallbacks(); cb.OnTransferProgress != nil {
			cb.OnTransferProgress(hostID, protocol.TransferProgressMsg{
				TransferID: transferID,
				RunID:      runID,
				AttemptID:  attemptID,
				Progress:   doneProg,
			})
		}
	}
	st.mu.Unlock()

	if txID != "" {
		g.txMetaMu.Lock()
		if bind := g.txByTransferID[txID]; bind != nil && bind.activeAttemptID == attemptID {
			delete(g.txByTransferID, txID)
		}
		g.txMetaMu.Unlock()
	}
	return nil
}

// UnregisterAttemptTransferMeta 在传输 attempt 结束后封口该 attempt（阻止迟到帧再广播）并清除活跃 transfer_id 反向绑定。
func (g *Gateway) UnregisterAttemptTransferMeta(attemptID int64) {
	if g == nil || attemptID <= 0 {
		return
	}
	g.txMetaMu.Lock()
	st := g.txMeta[attemptID]
	g.txMetaMu.Unlock()
	if st == nil {
		return
	}
	nowUnix := time.Now().UTC().Unix()
	st.mu.Lock()
	st.sealed.Store(true)
	st.lastTouchedUnix.Store(nowUnix)
	txID := st.transferID
	st.mu.Unlock()

	if txID != "" {
		g.txMetaMu.Lock()
		if bind := g.txByTransferID[txID]; bind != nil && bind.activeAttemptID == attemptID {
			delete(g.txByTransferID, txID)
		}
		g.txMetaMu.Unlock()
	}
}

// SetCallbacks 允许在构造完上层依赖（如 scheduler）后补充绑定回调（如重连对账）。
func (g *Gateway) SetCallbacks(cb EventCallbacks) {
	g.mu.Lock()
	g.callbacks = cb
	g.mu.Unlock()
}

func (g *Gateway) getCallbacks() EventCallbacks {
	g.mu.RLock()
	cb := g.callbacks
	g.mu.RUnlock()
	return cb
}

func (g *Gateway) serverTLSConfig() *tls.Config {
	return g.auth.ServerTLSConfig(
		[]string{
			protocol.ALPNControl, protocol.ALPNData, protocol.ALPNBootstrap, protocol.ALPNRelay,
			// hm:if network
			protocol.ALPNProbe,
			// hm:end
		},
		protocol.ALPNBootstrap,
		func(id pki.PeerIdentity) error {
			return g.meta.VerifyInstallationActive(id.HostID, id.InstallationID, id.CertSerial)
		},
	)
}

func (g *Gateway) Start(ctx context.Context) error {
	ln, err := tls.Listen("tcp", g.listenAddr, g.serverTLSConfig())
	if err != nil {
		return fmt.Errorf("agent gateway listen %s: %w", g.listenAddr, err)
	}
	g.listener = ln
	log.Printf("[agentgw] mTLS gateway listening on %s", ln.Addr().String())

	go func() {
		<-ctx.Done()
		g.Close()
	}()
	go g.cleanStaleDataPairs(ctx)
	go g.runSSHRevokeOutboxLoop(ctx)
	go g.runHeartbeatFlushLoop(ctx)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			go g.handleConn(ctx, conn, time.Now())
		}
	}()
	return nil
}

func (g *Gateway) Addr() string {
	if g.listener != nil {
		return g.listener.Addr().String()
	}
	return g.listenAddr
}

func (g *Gateway) runHeartbeatFlushLoop(ctx context.Context) {
	tk := time.NewTicker(60 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			if g.meta != nil {
				_ = g.meta.FlushHostHeartbeats()
			}
			return
		case <-tk.C:
			if g.meta != nil {
				_ = g.meta.FlushHostHeartbeats()
			}
		}
	}
}

func (g *Gateway) Close() {
	g.closeOnce.Do(func() {
		if g.listener != nil {
			_ = g.listener.Close()
		}
		g.mu.Lock()
		oldSessions := g.sessions
		g.sessions = make(map[string]*AgentSession)
		g.egress = nil
		g.mu.Unlock()
		for _, s := range oldSessions {
			if s != nil && s.Session != nil {
				_ = s.Session.Close()
			}
		}
		if g.meta != nil {
			_ = g.meta.FlushHostHeartbeats()
		}
	})
}

func (g *Gateway) AgentIngestStats(id string) *model.AgentIngestStats {
	g.mu.RLock()
	sess := g.sessions[id]
	g.mu.RUnlock()
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.ingest == nil {
		return nil
	}
	stats := *sess.ingest
	return &stats
}

func (g *Gateway) IsOnline(hostID string) bool {
	g.mu.RLock()
	s, ok := g.sessions[hostID]
	g.mu.RUnlock()
	return ok && s != nil && !s.Session.IsClosed()
}

// RemoteIP 返回当前在线 Agent 的 mTLS 连接对端源 IP（用于 NAT/VPC 节点的公网出口 IP 兜底识别）。
func (g *Gateway) RemoteIP(hostID string) string {
	g.mu.RLock()
	s, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || s == nil || s.Session.IsClosed() {
		return ""
	}
	return s.RemoteIP
}

func (g *Gateway) OnlineHostIDs() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]string, 0, len(g.sessions))
	for hid, s := range g.sessions {
		if !s.Session.IsClosed() {
			out = append(out, hid)
		}
	}
	return out
}

// KickHost 吊销证书或下线时立即断开该主机所有存量控制会话。
func (g *Gateway) KickHost(hostID string) {
	g.kickHost(hostID, "")
}

// KickInstallation 仅断开指定安装，避免误踢并发注册的新实例。
func (g *Gateway) KickInstallation(hostID, installID string) {
	if installID != "" {
		g.kickHost(hostID, installID)
	}
}

func (g *Gateway) kickHost(hostID, installID string) {
	g.mu.Lock()
	g.kickEpoch.Add(1)
	s, ok := g.sessions[hostID]
	if installID != "" && (s == nil || s.InstallationID != installID) {
		g.mu.Unlock()
		return
	}
	if ok {
		delete(g.sessions, hostID)
		g.egress = nil
	}
	g.mu.Unlock()
	if ok && s != nil {
		_ = s.Session.Close()
	}
}

// InvalidateHostDigest 使单台主机的期望配置摘要缓存失效。
func (g *Gateway) InvalidateHostDigest(hostID string) {
	g.digestMu.Lock()
	delete(g.digestCache, hostID)
	g.digestMu.Unlock()
}

// BroadcastConfigRefresh 在主机删除、证书吊销、入站端口或中继能力变化时全网递增配置版本并推送 DesiredConfig（O-14 / P0-4b）。
func (g *Gateway) BroadcastConfigRefresh() {
	epoch := g.fleetEpoch.Add(1)
	g.digestMu.Lock()
	g.digestCache = make(map[string]cachedDigest)
	g.digestMu.Unlock()

	hosts, err := g.meta.ListHosts()
	if err != nil {
		return
	}
	type pushTarget struct {
		id   string
		host *model.Host
	}
	var targets []pushTarget
	for i := range hosts {
		h := &hosts[i]
		if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired {
			continue
		}
		if newV, berr := g.meta.BumpHostDesiredConfig(h.ID); berr == nil {
			h.DesiredConfigV = newV
			if g.IsOnline(h.ID) {
				hc := *h
				targets = append(targets, pushTarget{id: h.ID, host: &hc})
			}
		} else if g.IsOnline(h.ID) {
			targets = append(targets, pushTarget{id: h.ID})
		}
	}
	if len(targets) == 0 {
		return
	}
	snap := g.loadDesiredConfigSnapshot(hosts, epoch)
	sem := make(chan struct{}, 8)
	for _, target := range targets {
		sem <- struct{}{}
		go func(t pushTarget) {
			defer func() { <-sem }()
			_ = g.pushDesiredConfigWithSnapshot(t.id, t.host, snap)
		}(target)
	}
}

func (g *Gateway) handleConn(ctx context.Context, raw net.Conn, acceptedAt time.Time) {
	beforeHandshake := g.kickEpoch.Load()
	tc, ok := raw.(*tls.Conn)
	if !ok {
		_ = raw.Close()
		return
	}
	_ = tc.SetDeadline(time.Now().Add(15 * time.Second))
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = tc.Close()
		return
	}
	_ = tc.SetDeadline(time.Time{})

	cs := tc.ConnectionState()
	if err := pki.VerifyPostQuantumTLS(cs); err != nil {
		_ = tc.Close()
		return
	}
	switch cs.NegotiatedProtocol {
	case protocol.ALPNBootstrap:
		g.handleBootstrap(tc)
	// hm:if network
	case protocol.ALPNProbe:
		g.handleGatewayEcho(tc, cs, acceptedAt)
	// hm:end
	case protocol.ALPNControl:
		if len(cs.PeerCertificates) == 0 {
			_ = tc.Close()
			return
		}
		peer, err := pki.ExtractPeerIdentity(cs.PeerCertificates[0])
		if err != nil {
			_ = tc.Close()
			return
		}
		binding, err := pki.ExportTLSChannelBinding(cs)
		if err != nil {
			_ = tc.Close()
			return
		}
		g.handleControlWithBinding(ctx, tc, peer, binding, beforeHandshake)
	case protocol.ALPNData:
		if len(cs.PeerCertificates) == 0 {
			_ = tc.Close()
			return
		}
		peer, err := pki.ExtractPeerIdentity(cs.PeerCertificates[0])
		if err != nil {
			_ = tc.Close()
			return
		}
		g.handleDataConn(tc, peer)
	default:
		_ = tc.Close()
	}
}

// handleBootstrap 处理一键安装时的首次 CA-Pin 换证注册（支持同公钥安全重试）。
func (g *Gateway) handleBootstrap(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))

	typ, payload, err := protocol.ReadFrame(conn)
	if err == nil && typ == protocol.MsgUninstallReceipt {
		g.recordUninstallReceipt(payload)
		return
	}
	if err != nil || typ != protocol.MsgBootstrapReq {
		return
	}
	var req protocol.BootstrapReq
	if err := json.Unmarshal(payload, &req); err != nil {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgBootstrapResp, protocol.BootstrapResp{OK: false, Error: "invalid bootstrap request"})
		return
	}

	bt, err := g.meta.LookupBootstrapToken(req.Token)
	if err != nil {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgBootstrapResp, protocol.BootstrapResp{OK: false, Error: "invalid bootstrap token"})
		return
	}
	if time.Now().UTC().After(bt.ExpiresAt) {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgBootstrapResp, protocol.BootstrapResp{OK: false, Error: "bootstrap token expired"})
		return
	}
	host, err := g.meta.GetHost(bt.HostID)
	if err != nil {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgBootstrapResp, protocol.BootstrapResp{OK: false, Error: "host not found"})
		return
	}

	extraHosts := filterBootstrapExtraHosts(req.ExtraHosts, host)

	instID := "inst_" + fmt.Sprintf("%x", time.Now().UTC().UnixNano())
	certPEM, serial, pubSHA, expAt, err := g.auth.SignAgentCSR([]byte(req.CSRPEM), host.ID, instID, extraHosts, 90)
	if err != nil {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgBootstrapResp, protocol.BootstrapResp{OK: false, Error: err.Error()})
		return
	}

	// 同公钥安全重试：如果已消费但公钥一致，原样返回之前签发的证书；换公钥则拒绝！
	if bt.ConsumedAt != nil {
		if bt.BoundPubKey == pubSHA && bt.IssuedCert != "" {
			_ = protocol.WriteJSONFrame(conn, protocol.MsgBootstrapResp, protocol.BootstrapResp{
				OK:              true,
				HostID:          host.ID,
				InstallationID:  bt.IssuedInstID,
				CertChainPEM:    bt.IssuedCert,
				CABundlePEM:     string(g.auth.CABundlePEM()),
				RelaySignPubB64: g.auth.RelaySignPublicKeyBase64(),
				ReleaseSignPub:  g.auth.ReleaseSignPublicKeyBase64(),
				ControlPQPubB64: g.auth.ControlPQPublicKeyBase64(),
				RelayPQPubB64:   g.auth.RelayPQPublicKeyBase64(),
				ReleasePQPubB64: g.auth.ReleasePQPublicKeyBase64(),
				Profile:         host.Profile,
				Modules:         host.Modules.ForBuild(),
				Inbound:         host.Inbound,
			})
			return
		}
		_ = protocol.WriteJSONFrame(conn, protocol.MsgBootstrapResp, protocol.BootstrapResp{OK: false, Error: "bootstrap token already consumed"})
		return
	}

	remoteIP, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
	inst := &model.AgentInstallation{
		ID:           instID,
		HostID:       host.ID,
		CertSerial:   serial,
		PubKeySHA256: pubSHA,
		Status:       "active",
		IssuedAt:     time.Now().UTC(),
		ExpiresAt:    expAt,
		AgentVersion: req.AgentVersion,
		LastRemoteIP: remoteIP,
	}
	if err := g.meta.ConsumeBootstrapTokenAndBind(bt.TokenHash, inst, string(certPEM)); err != nil {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgBootstrapResp, protocol.BootstrapResp{OK: false, Error: err.Error()})
		return
	}
	g.KickHost(host.ID) // 踢掉旧安装会话
	g.meta.WriteAudit("bootstrap:"+bt.ID, remoteIP, "agent.enroll", host.ID, "inst="+instID+" arch="+req.OS+"/"+req.Arch, "ok")
	// 若节点被重装替换旧安装，异步全网广播吊销 superseded 实例（O-14）
	go g.BroadcastConfigRefresh()

	_ = protocol.WriteJSONFrame(conn, protocol.MsgBootstrapResp, protocol.BootstrapResp{
		OK:              true,
		HostID:          host.ID,
		InstallationID:  instID,
		CertChainPEM:    string(certPEM),
		CABundlePEM:     string(g.auth.CABundlePEM()),
		RelaySignPubB64: g.auth.RelaySignPublicKeyBase64(),
		ReleaseSignPub:  g.auth.ReleaseSignPublicKeyBase64(),
		ControlPQPubB64: g.auth.ControlPQPublicKeyBase64(),
		RelayPQPubB64:   g.auth.RelayPQPublicKeyBase64(),
		ReleasePQPubB64: g.auth.ReleasePQPublicKeyBase64(),
		Profile:         host.Profile,
		Modules:         host.Modules.ForBuild(),
		Inbound:         host.Inbound,
	})
}

func (g *Gateway) handleControl(ctx context.Context, conn net.Conn, peer pki.PeerIdentity) {
	g.handleControlWithBinding(ctx, conn, peer, nil, g.kickEpoch.Load())
}

func (g *Gateway) handleControlWithBinding(ctx context.Context, conn net.Conn, peer pki.PeerIdentity, tlsBinding []byte, verifiedEpoch uint64) {
	ycfg := yamux.DefaultConfig()
	ycfg.MaxStreamWindowSize = 4 << 20
	ycfg.EnableKeepAlive = true
	ycfg.KeepAliveInterval = 15 * time.Second
	ycfg.ConnectionWriteTimeout = 20 * time.Second
	ycfg.LogOutput = io.Discard

	sess, err := yamux.Server(conn, ycfg)
	if err != nil {
		_ = conn.Close()
		return
	}
	remoteIP, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
	now := time.Now().UTC()
	as := &AgentSession{
		HostID:         peer.HostID,
		InstallationID: peer.InstallationID,
		CertSerial:     peer.CertSerial,
		RemoteIP:       remoteIP,
		ConnectedAt:    now,
		Session:        sess,
		TLSBinding:     tlsBinding,
		lastHeartbeat:  now,
	}

	g.mu.Lock()
	// 握手已通过但会话尚未登记时，吊销方可能已执行完 KickInstallation。
	// 仅在发生过并发下线时复核，且查询期间不占用全局会话锁。
	for verifiedEpoch != g.kickEpoch.Load() {
		verifiedEpoch = g.kickEpoch.Load()
		g.mu.Unlock()
		if err := g.meta.VerifyInstallationActive(peer.HostID, peer.InstallationID, peer.CertSerial); err != nil {
			_ = sess.Close()
			return
		}
		g.mu.Lock()
	}
	old, hasOld := g.sessions[peer.HostID]
	g.sessions[peer.HostID] = as
	g.egress = nil
	g.mu.Unlock()
	if hasOld && old != nil {
		// O-30：检测同证书多实例互踢，给出明确排查日志
		if !old.Session.IsClosed() && now.Sub(old.ConnectedAt) < 30*time.Second && old.RemoteIP != remoteIP {
			log.Printf("[agentgw] WARN: duplicate agent session detected for host=%s inst=%s (old_ip=%s new_ip=%s); possible cloned VM/LXC",
				peer.HostID, peer.InstallationID, old.RemoteIP, remoteIP)
		}
		_ = old.Session.Close()
	}

	_ = g.meta.UpdateHostRuntime(peer.HostID, model.HostStatusOnline, 0, nil, &now)
	if cb := g.getCallbacks(); cb.OnHostOnline != nil {
		go cb.OnHostOnline(peer.HostID)
	}
	tlsCurve := "unknown"
	if tc, ok := conn.(*tls.Conn); ok {
		tlsCurve = tc.ConnectionState().CurveID.String()
	}
	log.Printf("[agentgw] host online: %s (inst=%s ip=%s tls_curve=%s)", peer.HostID, peer.InstallationID, remoteIP, tlsCurve)

	// 上线即下发最新声明式配置，并自动补推离线期间累积的直连 SSH 撤销 Outbox
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = g.PushDesiredConfig(peer.HostID)
		g.FlushPendingSSHRevokes(peer.HostID, peer.InstallationID)
	}()

	defer func() {
		replaced := false
		g.mu.Lock()
		if cur, ok := g.sessions[peer.HostID]; ok && cur == as {
			delete(g.sessions, peer.HostID)
			g.egress = nil
		} else {
			replaced = true
		}
		g.mu.Unlock()
		_ = sess.Close()
		log.Printf("[agentgw] host disconnected: %s (replaced=%v)", peer.HostID, replaced)
		if !replaced {
			if cb := g.getCallbacks(); cb.OnHostOffline != nil {
				go cb.OnHostOffline(peer.HostID)
			}
		}
	}()

	for {
		stream, err := sess.Accept()
		if err != nil {
			return
		}
		go g.handleAgentStream(ctx, as, stream)
	}
}

func (g *Gateway) handleAgentStream(_ context.Context, as *AgentSession, stream net.Conn) {
	defer stream.Close()
	// 控制 RPC 入站分支均仅消费 ReadFrame 解出的载荷并向 stream 写回执，不直接读裸 stream；
	// 复用 32 KiB bufio.Reader 合并帧头与载荷读取系统调用。
	br := streamReaderPool.Get().(*bufio.Reader)
	br.Reset(stream)
	defer func() {
		br.Reset(nil)
		streamReaderPool.Put(br)
	}()
	for {
		typ, payload, err := protocol.ReadFrame(br)
		if err != nil {
			return
		}
		switch typ {
		case protocol.MsgHello:
			var hello protocol.HelloMsg
			if json.Unmarshal(payload, &hello) == nil {
				// CNSA 2.0 双向 ML-DSA-87 隧道频道绑定校验
				if hello.PQBindingSigB64 != "" || hello.PQIdentityPubB64 != "" {
					agentMsg := pki.BuildChannelBindingPayload("agent", as.HostID, as.InstallationID, as.TLSBinding)
					if len(as.TLSBinding) == 0 || !pki.VerifyMLDSA87Base64(hello.PQIdentityPubB64, pki.MLDSA87CtxChannelBinding, agentMsg, hello.PQBindingSigB64) {
						log.Printf("[agentgw] REJECT host=%s inst=%s: invalid ML-DSA-87 channel binding", as.HostID, as.InstallationID)
						_ = protocol.WriteJSONFrame(stream, protocol.MsgHelloAck, protocol.HelloAckMsg{
							OK:    false,
							Error: "ML-DSA-87 channel binding verification failed",
						})
						_ = as.Session.Close()
						return
					}
					ctrlSig, serr := g.auth.SignControlChannelBinding(as.HostID, as.InstallationID, as.TLSBinding)
					if serr != nil {
						_ = protocol.WriteJSONFrame(stream, protocol.MsgHelloAck, protocol.HelloAckMsg{
							OK:    false,
							Error: "control ML-DSA-87 signing failed",
						})
						_ = as.Session.Close()
						return
					}
					as.mu.Lock()
					as.PQAuthVerified = true
					as.PQIdentityPubB64 = hello.PQIdentityPubB64
					as.mu.Unlock()
					_ = protocol.WriteJSONFrame(stream, protocol.MsgHelloAck, protocol.HelloAckMsg{
						OK:                     true,
						ControlPQPubB64:        g.auth.ControlPQPublicKeyBase64(),
						ControlPQBindingSigB64: ctrlSig,
						RelayPQPubB64:          g.auth.RelayPQPublicKeyBase64(),
						ReleasePQPubB64:        g.auth.ReleasePQPublicKeyBase64(),
					})
					log.Printf("[agentgw] CNSA 2.0 ML-DSA-87 mutual channel binding verified: host=%s inst=%s", as.HostID, as.InstallationID)
				} else if isStrictPQAuthEnabled() {
					log.Printf("[agentgw] REJECT host=%s inst=%s: legacy agent without ML-DSA-87 channel binding (strict mode)", as.HostID, as.InstallationID)
					_ = as.Session.Close()
					return
				}
				if !g.currentSession(as) {
					return
				}
				version := strings.TrimSpace(hello.AgentVersion)
				if version == "" {
					version = strings.TrimSpace(hello.Capabilities.AgentVersion)
				}
				if hello.HostID != as.HostID || hello.InstallationID != as.InstallationID ||
					(hello.Capabilities.AgentVersion != "" && strings.TrimSpace(hello.Capabilities.AgentVersion) != version) {
					return
				}
				hello.Capabilities.AgentVersion = version
				now := time.Now().UTC()
				if err := g.meta.UpdateHostRuntime(as.HostID, model.HostStatusOnline, hello.AppliedConfigV, &hello.Capabilities, &now); err != nil {
					log.Printf("[agentgw] persist capabilities host=%s inst=%s: %v", as.HostID, as.InstallationID, err)
					return
				}
				build := protocol.NormalizeBuildModules(hello.Capabilities.BuildModules)
				unknown := len(build) == 0 && hasUnknownLegacyCapabilities(payload)
				as.mu.Lock()
				as.helloVersion, as.helloModules = version, build
				// hm:if network
				as.traceV4Protocols = slices.Clone(hello.Capabilities.TraceV4Protocols)
				as.traceV6Protocols = slices.Clone(hello.Capabilities.TraceV6Protocols)
				// hm:end
				as.unknownLegacyCaps = unknown
				as.uninstallReceipts = hello.UninstallReceipts && as.PQAuthVerified
				as.mu.Unlock()
				// hm:if network
				g.setEgressCandidate(as, hello.Capabilities)
				// hm:end
				g.recordHostSSHState(as.HostID, as.InstallationID, as.RemoteIP,
					hello.SSHHostPubKey, hello.SSHListening, hello.SSHActualMode, hello.SSHError,
					hello.PolicyAllowInbound, hello.PolicyAllowOps, hello.PolicySource)
			}

		case protocol.MsgHeartbeat:
			var hb protocol.HeartbeatMsg
			if json.Unmarshal(payload, &hb) == nil {
				now := time.Now().UTC()
				as.mu.Lock()
				as.lastHeartbeat = now
				as.ingest = hb.Ingest
				// hm:if network
				as.probeSchedule = hb.ProbeSchedule
				// hm:end
				as.mu.Unlock()

				// 仅在状态、配置版本、配置摘要或显著时钟偏移（>=5s）变化时立即落盘；
				// 稳态心跳仅更新 MetaStore 内存心跳表（GetHost/ListHosts 实时合并），由 60s 后台单事务批量 FlushHostHeartbeats 落盘。
				needImmediate := true
				skipMemHB := false
				var offset int64
				hasOffset := hb.TimestampMs > 0
				if hasOffset {
					offset = hb.TimestampMs - now.UnixMilli()
				}
				host, hostErr := g.meta.GetHost(as.HostID)
				if hostErr == nil && host != nil {
					if host.Status == model.HostStatusRetired || host.Status == model.HostStatusMaintenance {
						needImmediate = false
						skipMemHB = true
					} else {
						statusChanged := host.Status != model.HostStatusOnline
						verChanged := hb.AppliedConfigV > 0 && host.AppliedConfigV != hb.AppliedConfigV
						digestChanged := hb.AppliedDigest != "" && host.AppliedDigest != hb.AppliedDigest
						clockChanged := false
						if hasOffset {
							diff := offset - host.ClockOffsetMs
							if diff < 0 {
								diff = -diff
							}
							if (host.ClockOffsetMs == 0 && diff >= 1000) || diff >= 5000 {
								clockChanged = true
							}
						}
						needImmediate = statusChanged || verChanged || digestChanged || clockChanged
					}
				}
				if needImmediate {
					u := storage.HostRuntimeUpdate{
						Status:         model.HostStatusOnline,
						AppliedConfigV: hb.AppliedConfigV,
						HeartbeatAt:    &now,
					}
					if hb.AppliedDigest != "" {
						d := hb.AppliedDigest
						u.AppliedDigest = &d
					}
					if hasOffset {
						off := offset
						u.ClockOffsetMs = &off
					}
					_ = g.meta.UpdateHostRuntimeFields(as.HostID, u)
				} else if !skipMemHB {
					g.meta.RecordHostHeartbeat(as.HostID, now)
				}

				var desiredV int64
				var desiredDigest string
				if hostErr == nil && host != nil {
					desiredV, desiredDigest = g.desiredVersionAndDigestForHost(host, nil)
				}
				_ = protocol.WriteJSONFrame(stream, protocol.MsgHeartbeatAck, protocol.HeartbeatAck{
					ServerTimeMs:   now.UnixMilli(),
					DesiredConfigV: desiredV,
					DesiredDigest:  desiredDigest,
				})
				// O-11：版本落后或摘要不一致时主动触发配置自愈推送
				needPush := desiredV > hb.AppliedConfigV ||
					(hb.AppliedDigest != "" && desiredDigest != "" && hb.AppliedDigest != desiredDigest)
				if needPush {
					go func(hid string) { _ = g.PushDesiredConfig(hid) }(as.HostID)
				}
			}

		case protocol.MsgMetricBatch:
			var batch protocol.MetricBatchMsg
			if json.Unmarshal(payload, &batch) == nil {
				h, err := g.meta.GetHost(as.HostID)
				if err != nil {
					return
				}
				if h.Modules.Metrics && h.Status != model.HostStatusRetired {
					if err := g.metrics.WriteHostMetrics(as.HostID, batch.Samples); err == nil {
						_ = protocol.WriteJSONFrame(stream, protocol.MsgBatchAck, protocol.BatchAck{StreamID: batch.StreamID, Seq: batch.Seq})
						if cb := g.getCallbacks(); cb.OnHostMetrics != nil {
							cb.OnHostMetrics(as.HostID, batch.Samples)
						}
					}
				} else {
					// ops-lite 或已退役节点：直接 ACK 丢弃，不建时序分片
					_ = protocol.WriteJSONFrame(stream, protocol.MsgBatchAck, protocol.BatchAck{StreamID: batch.StreamID, Seq: batch.Seq})
				}
			}

			// hm:if network
		case protocol.MsgNetProbeBatch:
			if err := g.handleNetProbeBatch(stream, as, payload); err != nil {
				return
			}
		case protocol.MsgRelayBWMetrics:
			var msg protocol.RelayBWMetricsMsg
			if json.Unmarshal(payload, &msg) == nil {
				g.deliverRelayBWMetrics(as.HostID, msg)
			}
			// hm:end

		case protocol.MsgTransferProgress:
			var prog protocol.TransferProgressMsg
			if json.Unmarshal(payload, &prog) == nil {
				g.handleTransferProgress(as.HostID, prog)
			}

		case protocol.MsgReportedConfig:
			var rep protocol.ReportedConfigMsg
			if json.Unmarshal(payload, &rep) == nil && g.currentSession(as) {
				g.recordReportedConfig(as.HostID, as.InstallationID, as.RemoteIP, rep)
				// #16 配置自愈：Agent 主动上报 MsgReportedConfig 且摘要与期望不一致时立即触发补推
				desiredV, desiredDigest := g.desiredVersionAndDigest(as.HostID)
				if desiredV > rep.AppliedVersion || (desiredDigest != "" && rep.AppliedDigest != desiredDigest) {
					go func(hid string) { _ = g.PushDesiredConfig(hid) }(as.HostID)
				}
			}

		case protocol.MsgRotateCertReq:
			var req protocol.RotateCertReq
			if json.Unmarshal(payload, &req) == nil {
				g.handleRotateCert(stream, as, req)
			}

		case protocol.MsgSSHConsumeGrant:
			g.handleSSHConsumeGrant(stream, as, payload)

		case protocol.MsgSSHRenewLease:
			g.handleSSHRenewLease(stream, as, payload)

		case protocol.MsgSSHCloseNotify:
			g.handleSSHCloseNotify(as, payload)

		}
	}
}

func (g *Gateway) handleTransferProgress(hostID string, msg protocol.TransferProgressMsg) {
	hostID = strings.TrimSpace(hostID)
	if g == nil || hostID == "" {
		return
	}
	msgTxID := strings.TrimSpace(msg.TransferID)
	progTxID := strings.TrimSpace(msg.Progress.TransferID)
	if msgTxID != "" && progTxID != "" && msgTxID != progTxID {
		return
	}
	effectiveTxID := msgTxID
	if effectiveTxID == "" {
		effectiveTxID = progTxID
	}

	attemptID := msg.AttemptID
	if attemptID <= 0 {
		if effectiveTxID != "" {
			g.txMetaMu.Lock()
			if bind := g.txByTransferID[effectiveTxID]; bind != nil && bind.activeAttemptID > 0 {
				attemptID = bind.activeAttemptID
			}
			g.txMetaMu.Unlock()
		}
	}
	// 缺少 AttemptID 且无法唯一归属到首次活跃传输 attempt 的帧一律丢弃，绝不污染新 attempt 或绕过检查广播
	if attemptID <= 0 {
		return
	}
	msg.AttemptID = attemptID

	// 严格只接受已显式登记的活跃传输 attempt，绝不为未登记的任意 AttemptID 新建状态或更新数据库
	g.txMetaMu.Lock()
	st := g.txMeta[attemptID]
	g.txMetaMu.Unlock()
	if st == nil {
		return
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	if !st.registered || st.sealed.Load() {
		return
	}
	// 强制校验认证会话主机归属（必须等于已登记的接收端主机 ID），保障 DB 记录与 SSE 事件可见范围严格一致
	if st.hostID == "" || hostID != st.hostID {
		return
	}
	// 校验 RunID / TransferID 归属：登记值非空时严格拦截不匹配帧
	msgRunID := strings.TrimSpace(msg.RunID)
	if st.runID != "" {
		if msgRunID != "" && msgRunID != st.runID {
			return
		}
		msg.RunID = st.runID
	}
	if st.transferID != "" {
		if effectiveTxID != st.transferID {
			return
		}
		msg.TransferID = st.transferID
		msg.Progress.TransferID = st.transferID
	}

	// Agent 进度帧中的 committed 仅代表远端完成，控制面回执落库前绝不提前发布权威 committed 终态或置 committedSent；
	// 统一保留为 verifying 中间态，由 CommitAttemptTransfer 在回执真正落库后发布唯一的 committed/100% 并封口。
	rawPhase := strings.ToLower(strings.TrimSpace(msg.Progress.Phase))
	if rawPhase == "committed" || rawPhase == "done" || rawPhase == "success" {
		msg.Progress.Phase = "verifying"
	}

	// 多文件传输单调进度判定：允许前一个文件 verifying 后进入下一个文件 streaming（累计 FilesDone 或 BytesDone 推进即放行），
	// 仅拦截累计进度倒退或同字节阶段倒退的乱序旧帧。
	subRank := transferSubPhaseRank(msg.Progress.Phase)
	if msg.Progress.FilesDone < st.maxFilesDone {
		return
	}
	if msg.Progress.FilesDone == st.maxFilesDone {
		if msg.Progress.BytesDone < st.maxBytesDone {
			return
		}
		if msg.Progress.BytesDone == st.maxBytesDone && subRank < st.maxSubRank {
			return
		}
	}

	if msg.Progress.LinkSummary == "" && st.linkSummary != "" {
		msg.Progress.LinkSummary = st.linkSummary
	}
	if msg.Progress.RouteMode == "" && st.routeMode != "" {
		msg.Progress.RouteMode = st.routeMode
	}
	if msg.Progress.RelayHostName == "" && st.relayName != "" {
		msg.Progress.RelayHostName = st.relayName
	}

	b, err := json.Marshal(msg.Progress)
	if err != nil {
		return
	}
	updated, err := g.meta.UpdateStepAttemptProgressIfRunning(attemptID, string(b))
	if err != nil || !updated {
		if err == nil && !updated {
			st.sealed.Store(true)
		}
		return
	}
	if msg.Progress.FilesDone > st.maxFilesDone || msg.Progress.BytesDone > st.maxBytesDone {
		st.maxFilesDone = msg.Progress.FilesDone
		st.maxBytesDone = msg.Progress.BytesDone
		st.maxSubRank = subRank
	} else if subRank > st.maxSubRank {
		st.maxSubRank = subRank
	}
	st.lastTouchedUnix.Store(time.Now().UTC().Unix())

	if cb := g.getCallbacks(); cb.OnTransferProgress != nil {
		cb.OnTransferProgress(hostID, msg)
	}
}

func (g *Gateway) recordReportedConfig(hostID, installationID, remoteIP string, rep protocol.ReportedConfigMsg) {
	now := time.Now().UTC()
	isResyncHint := !rep.OK && rep.Error == "digest_mismatch_resync_requested" && rep.InboundError == ""
	u := storage.HostRuntimeUpdate{
		Status:      model.HostStatusOnline,
		HeartbeatAt: &now,
	}
	if !isResyncHint {
		inboundErr := rep.InboundError
		if !rep.OK && inboundErr == "" {
			inboundErr = rep.Error
		}
		u.InboundError = &inboundErr
	}
	if rep.OK {
		u.AppliedConfigV = rep.AppliedVersion
		if rep.AppliedDigest != "" {
			d := rep.AppliedDigest
			u.AppliedDigest = &d
		}
	}
	if rep.ActualListen != "" || rep.OK {
		al := rep.ActualListen
		u.ActualListen = &al
	}
	if rep.ClockOffsetMs != 0 {
		co := rep.ClockOffsetMs
		u.ClockOffsetMs = &co
	}
	_ = g.meta.UpdateHostRuntimeFields(hostID, u)
	g.recordHostSSHState(hostID, installationID, remoteIP,
		rep.SSHHostPubKey, rep.SSHListening, rep.SSHActualMode, rep.SSHError,
		rep.PolicyAllowInbound, rep.PolicyAllowOps, rep.PolicySource)
}

// handleRotateCert 签发新 90 天证书并持久化到 agent_installations（保留旧 serial 24h 宽限期，O-04）。
func (g *Gateway) handleRotateCert(stream net.Conn, as *AgentSession, req protocol.RotateCertReq) {
	host, err := g.meta.GetHost(as.HostID)
	if err != nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgRotateCertRes, protocol.RotateCertResp{OK: false, Error: err.Error()})
		return
	}
	if host.Status == model.HostStatusRetired {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgRotateCertRes, protocol.RotateCertResp{OK: false, Error: "host retired"})
		return
	}
	if err := g.meta.VerifyInstallationActive(host.ID, as.InstallationID, as.CertSerial); err != nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgRotateCertRes, protocol.RotateCertResp{OK: false, Error: err.Error()})
		return
	}
	var extras []string
	if host.Inbound.AdvertiseHost != "" {
		extras = append(extras, host.Inbound.AdvertiseHost)
	}
	if host.Address != "" {
		extras = append(extras, host.Address)
	}
	chain, serial, pubSHA, expAt, err := g.auth.SignAgentCSR([]byte(req.CSRPEM), host.ID, as.InstallationID, extras, 90)
	if err != nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgRotateCertRes, protocol.RotateCertResp{OK: false, Error: err.Error()})
		return
	}
	if err := g.meta.RotateInstallationCertChecked(host.ID, as.InstallationID, as.CertSerial, serial, pubSHA, expAt); err != nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgRotateCertRes, protocol.RotateCertResp{OK: false, Error: err.Error()})
		return
	}
	g.meta.WriteAudit("agent:"+host.ID, as.RemoteIP, "agent.cert_rotate", host.ID, "inst="+as.InstallationID+" serial="+serial, "ok")
	_ = protocol.WriteJSONFrame(stream, protocol.MsgRotateCertRes, protocol.RotateCertResp{OK: true, CertChainPEM: string(chain)})
}

func (g *Gateway) desiredVersionAndDigest(hostID string) (int64, string) {
	host, err := g.meta.GetHost(hostID)
	if err != nil {
		return 0, ""
	}
	return g.desiredVersionAndDigestForHost(host, nil)
}

func (g *Gateway) desiredVersionAndDigestForHost(host *model.Host, snap *desiredConfigSnapshot) (int64, string) {
	if host == nil {
		return 0, ""
	}
	epoch := g.fleetEpoch.Load()
	g.digestMu.RLock()
	cached, ok := g.digestCache[host.ID]
	g.digestMu.RUnlock()
	if ok && cached.version == host.DesiredConfigV && cached.fleetEpoch == epoch && cached.digest != "" {
		return host.DesiredConfigV, cached.digest
	}
	cfg, _, err := g.buildDesiredConfigForHost(host.ID, host, snap)
	if err != nil {
		return host.DesiredConfigV, ""
	}
	return cfg.Version, cfg.Digest
}

func (g *Gateway) loadDesiredConfigSnapshot(hosts []model.Host, epoch int64) *desiredConfigSnapshot {
	// P0-4b：全量未过期吊销实例（不限 200 条）
	revoked, _ := g.meta.ListActiveRevokedInstallations(time.Now().UTC())
	sshCfg, _ := g.meta.GetDirectSSHSettings()
	return &desiredConfigSnapshot{
		fleetEpoch: epoch,
		revoked:    revoked,
		// hm:if network
		networkConfigSnapshot: g.loadNetworkConfigSnapshot(hosts),
		// hm:end
		sshCfg: sshCfg,
	}
}

func marshalDesiredConfigWithDigest(cfg *protocol.DesiredConfigMsg) (string, []byte) {
	b, _ := json.Marshal(cfg)
	rawSum := sha256.Sum256(b)
	sum := hex.EncodeToString(rawSum[:])
	cfg.Digest = sum
	cfg.ConfigDigest = sum

	// DesiredConfigMsg 按声明顺序以 {"version":<v>,"digest":"" 开头；直接注入摘要避免二次反射 Marshal。
	var prefixBuf [64]byte
	prefix := append(prefixBuf[:0], `{"version":`...)
	prefix = strconv.AppendInt(prefix, cfg.Version, 10)
	prefix = append(prefix, `,"digest":""`...)
	if bytes.HasPrefix(b, prefix) {
		wire := make([]byte, 0, len(b)+len(sum)*2+len(`,"config_digest":""`))
		wire = append(wire, prefix[:len(prefix)-1]...)
		wire = append(wire, sum...)
		wire = append(wire, `","config_digest":"`...)
		wire = append(wire, sum...)
		wire = append(wire, '"')
		wire = append(wire, b[len(prefix):]...)
		return sum, wire
	}
	wire, _ := json.Marshal(cfg)
	return sum, wire
}

// BuildDesiredConfig 按主机合成配置并附加全量未过期的吊销名单。
func (g *Gateway) BuildDesiredConfig(hostID string) (*protocol.DesiredConfigMsg, error) {
	cfg, _, err := g.buildDesiredConfigWithSnapshot(hostID, nil)
	return cfg, err
}

func (g *Gateway) buildDesiredConfigWithSnapshot(hostID string, snap *desiredConfigSnapshot) (*protocol.DesiredConfigMsg, []byte, error) {
	return g.buildDesiredConfigForHost(hostID, nil, snap)
}

func (g *Gateway) buildDesiredConfigForHost(hostID string, host *model.Host, snap *desiredConfigSnapshot) (*protocol.DesiredConfigMsg, []byte, error) {
	if host == nil {
		var err error
		host, err = g.meta.GetHost(hostID)
		if err != nil {
			return nil, nil, err
		}
	}
	if snap == nil {
		snap = g.loadDesiredConfigSnapshot(nil, g.fleetEpoch.Load())
	}
	cfg := &protocol.DesiredConfigMsg{
		Version:            host.DesiredConfigV,
		Profile:            host.Profile,
		Modules:            host.Modules.ForBuild(),
		Inbound:            host.Inbound,
		MetricsIntervalSec: 5,
		IncludeNICs:        host.Billing.IncludeNICs,
		RelaySignPubB64:    g.auth.RelaySignPublicKeyBase64(),
		RelayPQPubB64:      g.auth.RelayPQPublicKeyBase64(),
		ReleasePQPubB64:    g.auth.ReleasePQPublicKeyBase64(),
		RevokedInstIDs:     snap.revoked,
		DefaultSSHUser:     snap.sshCfg.DefaultSSHTargetUser,
	}
	// hm:if network
	g.configureNetwork(hostID, snap.networkConfigSnapshot, cfg)
	// hm:end
	sum, cfgBytes := marshalDesiredConfigWithDigest(cfg)

	g.digestMu.Lock()
	if g.fleetEpoch.Load() == snap.fleetEpoch {
		g.digestCache[hostID] = cachedDigest{
			version:    host.DesiredConfigV,
			fleetEpoch: snap.fleetEpoch,
			digest:     sum,
		}
	}
	g.digestMu.Unlock()
	return cfg, cfgBytes, nil
}

// PushDesiredConfig 主动向在线 Agent 推送配置热更新（带 per-host 防重入避免风暴）。
func (g *Gateway) PushDesiredConfig(hostID string) error {
	return g.pushDesiredConfigWithSnapshot(hostID, nil, nil)
}

func (g *Gateway) pushDesiredConfigWithSnapshot(hostID string, host *model.Host, snap *desiredConfigSnapshot) error {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return nil
	}

	g.digestMu.Lock()
	if _, busy := g.pushInFlight[hostID]; busy {
		g.digestMu.Unlock()
		return nil
	}
	g.pushInFlight[hostID] = struct{}{}
	g.digestMu.Unlock()
	defer func() {
		g.digestMu.Lock()
		delete(g.pushInFlight, hostID)
		g.digestMu.Unlock()
	}()

	_, cfgBytes, err := g.buildDesiredConfigForHost(hostID, host, snap)
	if err != nil {
		return err
	}
	stream, err := as.Session.Open()
	if err != nil {
		return err
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(15 * time.Second))
	if err := protocol.WriteRawFrame(stream, protocol.MsgDesiredConfig, cfgBytes); err != nil {
		return err
	}
	typ, payload, err := protocol.ReadFrame(stream)
	if err == nil && typ == protocol.MsgReportedConfig {
		var rep protocol.ReportedConfigMsg
		if json.Unmarshal(payload, &rep) == nil && g.currentSession(as) {
			g.recordReportedConfig(hostID, as.InstallationID, as.RemoteIP, rep)
		}
	}
	return nil
}

// ExecOnHost 通过 Agent mTLS 控制流远程执行 shell/python，支持实时流式输出与取消传播。
func (g *Gateway) ExecOnHost(ctx context.Context, hostID string, req protocol.ExecReqMsg, onOut func(stream, data string)) (protocol.ExecResultMsg, error) {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return protocol.ExecResultMsg{RunID: req.RunID, AttemptID: req.AttemptID, ExitCode: -1, Error: "agent offline"}, errors.New("agent offline")
	}

	stream, err := as.Session.Open()
	if err != nil {
		return protocol.ExecResultMsg{RunID: req.RunID, AttemptID: req.AttemptID, ExitCode: -1, Error: err.Error()}, err
	}
	defer stream.Close()

	if err := protocol.WriteJSONFrame(stream, protocol.MsgExecReq, req); err != nil {
		return protocol.ExecResultMsg{RunID: req.RunID, AttemptID: req.AttemptID, ExitCode: -1, Error: err.Error()}, err
	}

	// 取消信号监听：ctx 取消时经独立控制子流立刻发 MsgExecCancel 通知 Agent 杀进程组
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = g.SendCancelExec(hostID, req.RunID, req.AttemptID)
		case <-done:
		}
	}()

	for {
		typ, payload, err := protocol.ReadFrame(stream)
		if err != nil {
			return protocol.ExecResultMsg{RunID: req.RunID, AttemptID: req.AttemptID, ExitCode: -1, Error: "link_lost: " + err.Error()}, err
		}
		switch typ {
		case protocol.MsgExecOutput:
			var out protocol.ExecOutputMsg
			if json.Unmarshal(payload, &out) == nil && onOut != nil {
				onOut(out.Stream, out.Data)
			}
		case protocol.MsgExecResult:
			var res protocol.ExecResultMsg
			if err := json.Unmarshal(payload, &res); err != nil {
				return protocol.ExecResultMsg{RunID: req.RunID, AttemptID: req.AttemptID, ExitCode: -1, Error: err.Error()}, err
			}
			return res, nil
		}
	}
}

// SendCancelExec 向在线 Agent 发送立即终止执行进程组信号。
func (g *Gateway) SendCancelExec(hostID, runID string, attemptID int64) error {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return nil
	}
	stream, err := as.Session.Open()
	if err != nil {
		return err
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(5 * time.Second))
	return protocol.WriteJSONFrame(stream, protocol.MsgExecCancel, protocol.ExecCancelMsg{RunID: runID, AttemptID: attemptID})
}

// SendExecQuery 在 Agent 重连后查询其本地执行账本，补收断连期间已完结的执行结果（O-03）。
func (g *Gateway) SendExecQuery(ctx context.Context, hostID, runID string, attemptID int64) (protocol.ExecQueryRespMsg, error) {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return protocol.ExecQueryRespMsg{}, errors.New("agent offline")
	}
	stream, err := as.Session.Open()
	if err != nil {
		return protocol.ExecQueryRespMsg{}, err
	}
	defer stream.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(dl)
	} else {
		_ = stream.SetDeadline(time.Now().Add(10 * time.Second))
	}
	if err := protocol.WriteJSONFrame(stream, protocol.MsgExecQuery, protocol.ExecQueryMsg{
		RunID:     runID,
		AttemptID: attemptID,
	}); err != nil {
		return protocol.ExecQueryRespMsg{}, err
	}
	typ, payload, err := protocol.ReadFrame(stream)
	if err != nil {
		return protocol.ExecQueryRespMsg{}, err
	}
	if typ != protocol.MsgExecQueryResp {
		return protocol.ExecQueryRespMsg{}, fmt.Errorf("unexpected exec query response frame: %d", typ)
	}
	var resp protocol.ExecQueryRespMsg
	if err := json.Unmarshal(payload, &resp); err != nil {
		return protocol.ExecQueryRespMsg{}, err
	}
	return resp, nil
}

// TriggerTransferOnHost 向发送端或接收端下发文件传输指令并等待终态回执（兼容流内进度帧）。
func (g *Gateway) TriggerTransferOnHost(ctx context.Context, hostID string, initMsg protocol.TransferInitMsg) (protocol.TransferReceiptMsg, error) {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return protocol.TransferReceiptMsg{TransferID: initMsg.TransferID, OK: false, Error: "agent offline"}, errors.New("agent offline")
	}
	stream, err := as.Session.Open()
	if err != nil {
		return protocol.TransferReceiptMsg{TransferID: initMsg.TransferID, OK: false, Error: err.Error()}, err
	}
	defer stream.Close()

	// 仅负责在 ctx 取消时关闭本地 Yamux stream 解阻塞 ReadFrame，并在返回前同步等待退出，避免悬空 goroutine；
	// 显式 MsgTransferCancel 帧统一由调度器负责发送，避免网关与调度器重复并发发取消导致迟到帧误杀续传。
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-ctx.Done():
			_ = stream.Close()
		case <-done:
		}
	}()
	defer func() {
		close(done)
		<-exited
	}()

	if err := protocol.WriteJSONFrame(stream, protocol.MsgTransferInit, initMsg); err != nil {
		return protocol.TransferReceiptMsg{TransferID: initMsg.TransferID, OK: false, Error: err.Error()}, err
	}
	for {
		typ, payload, err := protocol.ReadFrame(stream)
		if err != nil {
			return protocol.TransferReceiptMsg{TransferID: initMsg.TransferID, OK: false, Error: err.Error()}, err
		}
		switch typ {
		case protocol.MsgTransferProgress:
			var prog protocol.TransferProgressMsg
			if json.Unmarshal(payload, &prog) == nil {
				if initMsg.Role != "" && initMsg.Role != "receiver" {
					continue
				}
				// 有关联 init 的子流始终以服务端权威 initMsg 覆写归属字段，绝不信任被控端自填值
				prog.AttemptID = initMsg.AttemptID
				prog.TransferID = initMsg.TransferID
				prog.RunID = initMsg.RunID
				prog.Progress.TransferID = initMsg.TransferID
				g.handleTransferProgress(hostID, prog)
			}
		case protocol.MsgTransferReceipt:
			var rec protocol.TransferReceiptMsg
			if err := json.Unmarshal(payload, &rec); err != nil {
				return protocol.TransferReceiptMsg{TransferID: initMsg.TransferID, OK: false, Error: err.Error()}, err
			}
			return rec, nil
		default:
			return protocol.TransferReceiptMsg{TransferID: initMsg.TransferID, OK: false, Error: "unexpected frame"}, errors.New("unexpected frame")
		}
	}
}

// SendTransferCancel 向源或目标节点发送显式取消传输指令，立即停写并关闭数据连接（P0-5）。
func (g *Gateway) SendTransferCancel(hostID, transferID, runID, reason string) error {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return nil
	}
	stream, err := as.Session.Open()
	if err != nil {
		return err
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(5 * time.Second))
	return protocol.WriteJSONFrame(stream, protocol.MsgTransferCancel, protocol.TransferCancelMsg{
		TransferID: transferID,
		RunID:      runID,
		Reason:     reason,
	})
}

// SendTransferQuery 向接收端查询某 transfer_id 的断点续传/回执状态（5.4）。
func (g *Gateway) SendTransferQuery(ctx context.Context, hostID, transferID string) (protocol.TransferQueryRespMsg, error) {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return protocol.TransferQueryRespMsg{}, errors.New("agent offline")
	}
	stream, err := as.Session.Open()
	if err != nil {
		return protocol.TransferQueryRespMsg{}, err
	}
	defer stream.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(dl)
	} else {
		_ = stream.SetDeadline(time.Now().Add(10 * time.Second))
	}
	if err := protocol.WriteJSONFrame(stream, protocol.MsgTransferQuery, protocol.TransferQueryMsg{
		TransferID: transferID,
	}); err != nil {
		return protocol.TransferQueryRespMsg{}, err
	}
	typ, payload, err := protocol.ReadFrame(stream)
	if err != nil {
		return protocol.TransferQueryRespMsg{}, err
	}
	if typ != protocol.MsgTransferQueryResp {
		return protocol.TransferQueryRespMsg{}, fmt.Errorf("unexpected transfer query response frame: %d", typ)
	}
	var resp protocol.TransferQueryRespMsg
	if err := json.Unmarshal(payload, &resp); err != nil {
		return protocol.TransferQueryRespMsg{}, err
	}
	return resp, nil
}

func (g *Gateway) currentSession(as *AgentSession) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return as != nil && as.Session != nil && g.sessions[as.HostID] == as && !as.Session.IsClosed()
}

// Yamux 在待确认的子流过多时，Open 本身也可能阻塞。
func openLifecycleStream(ctx context.Context, as *AgentSession) (net.Conn, error) {
	type result struct {
		conn net.Conn
		err  error
	}
	opened := make(chan result)
	go func() {
		conn, err := as.Session.Open()
		select {
		case opened <- result{conn, err}:
		case <-ctx.Done():
			if conn != nil {
				_ = conn.Close()
			}
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-opened:
		if r.err != nil {
			return nil, r.err
		}
		if err := ctx.Err(); err != nil {
			_ = r.conn.Close()
			return nil, err
		}
		if deadline, ok := ctx.Deadline(); ok {
			_ = r.conn.SetDeadline(deadline)
		}
		return r.conn, nil
	}
}

// 旧 Agent 没有构建清单，普通反序列化会静默忽略当前版本不认识的能力。
// 严格检查仅用于决定能否自动升级，不影响旧节点建立连接或使用已有功能。
func hasUnknownLegacyCapabilities(payload []byte) bool {
	var hello struct {
		Capabilities json.RawMessage `json:"capabilities"`
	}
	if err := json.Unmarshal(payload, &hello); err != nil || len(hello.Capabilities) == 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(hello.Capabilities))
	dec.DisallowUnknownFields()
	var caps model.HostCapabilities
	return dec.Decode(&caps) != nil
}

// SendAgentUpgrade 返回安装回执和新版本上线核实结果。收到 OK 只表示
// 已替换文件，即使强制重装同版本，也必须等原安装的新会话上报目标版本和指定的构建清单。
func (g *Gateway) SendAgentUpgrade(ctx context.Context, hostID string, req protocol.UpgradeReqMsg) (protocol.UpgradeRespMsg, error) {
	return g.SendAgentUpgradeForInstallation(ctx, hostID, "", req)
}

func (g *Gateway) SendAgentUpgradeForInstallation(ctx context.Context, hostID, install string, req protocol.UpgradeReqMsg) (protocol.UpgradeRespMsg, error) {
	if err := ctx.Err(); err != nil {
		return protocol.UpgradeRespMsg{}, err
	}
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return protocol.UpgradeRespMsg{}, errors.New("agent offline")
	}
	if install != "" && as.InstallationID != install {
		return protocol.UpgradeRespMsg{}, errors.New("目标安装实例已更换，未下发升级")
	}
	as.mu.Lock()
	version, unknown := as.helloVersion, as.unknownLegacyCaps
	as.mu.Unlock()
	if unknown {
		return protocol.UpgradeRespMsg{
			MigrationRequired: true,
			PreviousVersion:   version,
			TargetVersion:     req.TargetVersion,
			Error:             "旧 Agent 上报了当前构建无法识别的能力，请先用原模块组合升级并完成迁移",
		}, nil
	}
	if len(req.TargetModules) > 0 && version == "" {
		return protocol.UpgradeRespMsg{}, errors.New("本次 Agent 会话尚未上报版本和能力，未下发升级")
	}
	if len(req.TargetModules) > 0 && !slices.Contains(protocol.NormalizeBuildModules(req.TargetModules), "core") {
		return protocol.UpgradeRespMsg{}, errors.New("目标 Agent 模块清单缺少 core，未下发升级")
	}
	resp, err := sendUpgradeRequest(ctx, as, req)
	if err != nil || !resp.OK || resp.Deferred || resp.Draining {
		return resp, err
	}
	if resp.TargetVersion != "" && resp.TargetVersion != req.TargetVersion {
		return resp, errors.New("收到的 Agent 安装回执与目标版本不一致")
	}
	confirmCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return resp, g.waitUpgradeOnline(confirmCtx, as, req.TargetVersion, req.TargetModules...)
}

func sendUpgradeRequest(ctx context.Context, as *AgentSession, req protocol.UpgradeReqMsg) (protocol.UpgradeRespMsg, error) {
	ctx, cancel := context.WithTimeout(ctx, 95*time.Second)
	defer cancel()
	stream, err := openLifecycleStream(ctx, as)
	if err != nil {
		return protocol.UpgradeRespMsg{}, err
	}
	defer stream.Close()
	stop := context.AfterFunc(ctx, func() { _ = stream.SetDeadline(time.Now()) })
	defer stop()
	if err := protocol.WriteJSONFrame(stream, protocol.MsgUpgradeReq, req); err != nil {
		return protocol.UpgradeRespMsg{}, err
	}
	typ, payload, err := protocol.ReadFrame(stream)
	if err != nil {
		return protocol.UpgradeRespMsg{}, err
	}
	if typ != protocol.MsgUpgradeResp {
		return protocol.UpgradeRespMsg{}, fmt.Errorf("unexpected upgrade response frame type %d", typ)
	}
	var resp protocol.UpgradeRespMsg
	if err := json.Unmarshal(payload, &resp); err != nil {
		return protocol.UpgradeRespMsg{}, err
	}
	return resp, nil
}

func (g *Gateway) waitUpgradeOnline(ctx context.Context, previous *AgentSession, target string, modules ...string) error {
	expected := protocol.NormalizeBuildModules(modules)
	var moduleMismatch bool
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			if moduleMismatch {
				return fmt.Errorf("已收到安装回执，新会话上报了目标版本 %s，但未确认目标模块清单 %s: %w", target, strings.Join(expected, ","), err)
			}
			return fmt.Errorf("已收到安装回执，未确认目标版本 %s 重新上线，请检查 Agent 或手动重启: %w", target, err)
		}
		g.mu.RLock()
		current := g.sessions[previous.HostID]
		confirmed := current != nil && current != previous && current.InstallationID == previous.InstallationID &&
			current.Session != previous.Session && !current.Session.IsClosed()
		if confirmed {
			current.mu.Lock()
			confirmed = current.helloVersion != "" && current.helloVersion == target
			if confirmed && len(modules) > 0 && !slices.Equal(current.helloModules, expected) {
				moduleMismatch = true
				confirmed = false
			}
			current.mu.Unlock()
		}
		g.mu.RUnlock()
		if confirmed {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// VerifyRelayTicket 统一校验 via_control / relay 票据的签名、用途、角色、中继 ID、对端身份与有效期（A-12）。
func VerifyRelayTicket(pubKeyB64 string, signed protocol.SignedRelayTicket, expectedRelayID, peerHostID string, now time.Time) (protocol.RelayTicket, error) {
	return VerifyRelayTicketWithPQ(pubKeyB64, "", signed, expectedRelayID, peerHostID, now)
}

// VerifyRelayTicketWithPQ 在提供 ML-DSA-87 公钥时强制要求票据携带有效的 NIST FIPS 204 ML-DSA-87 签名（CNSA 2.0）。
func VerifyRelayTicketWithPQ(pubKeyB64, pqPubKeyB64 string, signed protocol.SignedRelayTicket, expectedRelayID, peerHostID string, now time.Time) (protocol.RelayTicket, error) {
	if !pki.VerifyTicketPayload(pubKeyB64, signed.Payload, signed.SigB64) {
		return protocol.RelayTicket{}, errors.New("invalid ticket signature")
	}
	if strings.TrimSpace(pqPubKeyB64) != "" {
		if !pki.VerifyRelayTicketMLDSA87(pqPubKeyB64, signed.Payload, signed.PQSigB64) {
			return protocol.RelayTicket{}, errors.New("invalid CNSA 2.0 ML-DSA-87 ticket signature")
		}
	}
	var tk protocol.RelayTicket
	if err := json.Unmarshal(signed.Payload, &tk); err != nil {
		return protocol.RelayTicket{}, errors.New("invalid ticket payload")
	}
	if strings.TrimSpace(tk.SessionID) == "" {
		return protocol.RelayTicket{}, errors.New("missing ticket session_id")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if now.UTC().Unix() > tk.ExpiresAt {
		return protocol.RelayTicket{}, errors.New("ticket expired")
	}
	switch tk.Purpose {
	case "transfer", "control_tunnel":
	// hm:if network
	case "tls_probe":
	// hm:end
	default:
		return protocol.RelayTicket{}, fmt.Errorf("invalid ticket purpose: %s", tk.Purpose)
	}
	if tk.Role != "initiator" && tk.Role != "responder" {
		return protocol.RelayTicket{}, fmt.Errorf("invalid ticket role: %s", tk.Role)
	}
	if tk.RelayID != expectedRelayID {
		return protocol.RelayTicket{}, fmt.Errorf("ticket relay_id mismatch: got %q want %q", tk.RelayID, expectedRelayID)
	}
	if (tk.Role == "initiator" && peerHostID != tk.SrcHostID) || (tk.Role == "responder" && peerHostID != tk.DstHostID) {
		return protocol.RelayTicket{}, errors.New("peer identity mismatch")
	}
	return tk, nil
}

// handleDataConn 处理 via_control 模式的独立大流量数据面连接，原子配对 sender 和 receiver 并流式零落盘桥接。
func (g *Gateway) handleDataConn(conn net.Conn, peer pki.PeerIdentity) {
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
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
	tk, err := VerifyRelayTicketWithPQ(g.auth.RelaySignPublicKeyBase64(), g.auth.RelayPQPublicKeyBase64(), join.Ticket, "", peer.HostID, time.Now().UTC())
	if err != nil {
		_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: err.Error()})
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})

	g.dataMu.Lock()
	dp, exists := g.dataWait[tk.SessionID]
	if !exists {
		dp = &dataPair{
			purpose:   tk.Purpose,
			srcHostID: tk.SrcHostID,
			dstHostID: tk.DstHostID,
			maxBytes:  tk.MaxBytes,
			done:      make(chan struct{}),
			created:   time.Now(),
		}
		g.dataWait[tk.SessionID] = dp
	} else {
		// 校验双方票据上下文一致性，并严防同角色重复 Join 覆盖连接造成 FD 泄漏（A-12）
		if dp.purpose != tk.Purpose || dp.srcHostID != tk.SrcHostID || dp.dstHostID != tk.DstHostID {
			g.dataMu.Unlock()
			_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: "session metadata mismatch"})
			_ = conn.Close()
			return
		}
		if (tk.Role == "initiator" && dp.sender != nil) || (tk.Role == "responder" && dp.receiver != nil) {
			g.dataMu.Unlock()
			_ = protocol.WriteJSONFrame(conn, protocol.MsgRelayError, protocol.RelayErrorMsg{Error: "duplicate role join rejected"})
			_ = conn.Close()
			return
		}
	}
	if tk.Role == "initiator" {
		dp.sender = conn
	} else {
		dp.receiver = conn
	}
	ready := dp.sender != nil && dp.receiver != nil
	if ready {
		delete(g.dataWait, tk.SessionID)
	}
	g.dataMu.Unlock()

	if !ready {
		select {
		case <-dp.done:
		case <-time.After(60 * time.Second):
			g.dataMu.Lock()
			if cur, ok := g.dataWait[tk.SessionID]; ok && cur == dp {
				delete(g.dataWait, tk.SessionID)
				_ = conn.Close()
			}
			g.dataMu.Unlock()
		}
		return
	}

	// 双方已会合：通知配对成功并在两条标准 mTLS 数据流间零落盘桥接（双向共享活跃度 + 半关闭排空，P0-A）
	_ = protocol.WriteJSONFrame(dp.sender, protocol.MsgRelayPaired, protocol.RelayPairedMsg{SessionID: tk.SessionID, PeerHostID: tk.DstHostID})
	_ = protocol.WriteJSONFrame(dp.receiver, protocol.MsgRelayPaired, protocol.RelayPairedMsg{SessionID: tk.SessionID, PeerHostID: tk.SrcHostID})

	absDeadline := time.Now().Add(relayMaxSessionLife)
	if tk.ExpiresAt > 0 {
		if tkExp := time.Unix(tk.ExpiresAt, 0).Add(5 * time.Minute); tkExp.Before(absDeadline) {
			absDeadline = tkExp
		}
	}
	var maxQuota int64
	if dp.maxBytes > 0 {
		maxQuota = dp.maxBytes + relayFrameOverhead
	}
	bridgeDataPair(dp.sender, dp.receiver, absDeadline, relayIdleTimeout, relayHalfCloseDrain, maxQuota)
	close(dp.done)
}

// filterBootstrapExtraHosts 严格过滤客户端自报的 ExtraHosts（P0-C）：
// 仅保留合法非环回单播 IP 及管理员在数据库为本主机配置的 Address / AdvertiseHost，
// 严禁普通节点申请控制面域名、其他节点 ID 或通配符 SAN。
func filterBootstrapExtraHosts(clientExtra []string, host *model.Host) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		h := pki.ParseHostSAN(raw)
		if h == "" || strings.Contains(h, "*") {
			return
		}
		key := strings.ToLower(h)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, h)
	}
	if host != nil {
		if host.Inbound.AdvertiseHost != "" {
			add(host.Inbound.AdvertiseHost)
		}
		if host.Address != "" {
			add(host.Address)
		}
	}
	for _, raw := range clientExtra {
		h := pki.ParseHostSAN(raw)
		if h == "" {
			continue
		}
		// 客户端自报项仅接受非环回、非链路本地、非未指定的纯单播 IP（域名必须由管理员在主机记录中配置）
		if ip := net.ParseIP(h); ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsMulticast() && !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() {
			add(ip.String())
		}
	}
	return out
}

type closeWriter interface {
	CloseWrite() error
}

// bridgeDataPair 在两条连接间执行双向零落盘桥接：
// - 双向共享 lastActivity：任一方向读写到任意字节即刷新活跃度，绝不腰斩耗时 >120s 的单向大文件流（P0-A）；
// - 任一端正常 EOF 时仅半关闭对端写方向并留出 drainTimeout 排空回执，避免破坏 via_control 终态回执。
func bridgeDataPair(sender, receiver net.Conn, absDeadline time.Time, idleTimeout, drainTimeout time.Duration, maxQuota int64) {
	var totalForwarded atomic.Int64
	var lastActivity atomic.Int64
	startNs := time.Now().UnixNano()
	lastActivity.Store(startNs)
	useSecGranularity := idleTimeout <= 0 || idleTimeout >= 4*time.Second
	var subSecStepNs int64
	if !useSecGranularity {
		subSecStepNs = (idleTimeout / 8).Nanoseconds()
		if subSecStepNs < int64(time.Millisecond) {
			subSecStepNs = int64(time.Millisecond)
		}
	}

	var closeBothOnce sync.Once
	closeBoth := func() {
		closeBothOnce.Do(func() {
			_ = sender.Close()
			_ = receiver.Close()
		})
	}

	watchDone := make(chan struct{})
	go func() {
		interval := 10 * time.Second
		if idleTimeout > 0 && idleTimeout/4 < interval {
			interval = idleTimeout / 4
			if interval < 20*time.Millisecond {
				interval = 20 * time.Millisecond
			}
		}
		tk := time.NewTicker(interval)
		defer tk.Stop()
		for {
			select {
			case <-watchDone:
				return
			case now := <-tk.C:
				if !absDeadline.IsZero() && now.After(absDeadline) {
					closeBoth()
					return
				}
				if idleTimeout > 0 && now.Sub(time.Unix(0, lastActivity.Load())) > idleTimeout {
					closeBoth()
					return
				}
			}
		}
	}()

	var halfClosed atomic.Bool
	var wg sync.WaitGroup
	wg.Add(2)
	bridge := func(dst, src net.Conn) {
		defer wg.Done()
		bp := bridgeBufPool.Get().(*[]byte)
		buf := *bp
		defer bridgeBufPool.Put(bp)
		prevNs := startNs
		prevSec := startNs / int64(time.Second)
		var pendingBytes int64
		for {
			n, rerr := src.Read(buf)
			if n > 0 {
				if maxQuota > 0 && totalForwarded.Add(int64(n)) > maxQuota {
					closeBoth()
					return
				}
				if _, werr := dst.Write(buf[:n]); werr != nil {
					closeBoth()
					return
				}
				pendingBytes += int64(n)
				nowNs := time.Now().UnixNano()
				if useSecGranularity {
					nowSec := nowNs / int64(time.Second)
					if nowSec != prevSec || pendingBytes >= bridgeCopyBufSize {
						lastActivity.Store(nowNs)
						prevSec = nowSec
						pendingBytes = 0
					}
				} else if nowNs-prevNs >= subSecStepNs || pendingBytes >= bridgeCopyBufSize {
					lastActivity.Store(nowNs)
					prevNs = nowNs
					pendingBytes = 0
				}
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					if cw, ok := dst.(closeWriter); ok {
						_ = cw.CloseWrite()
					}
					if halfClosed.CompareAndSwap(false, true) && drainTimeout > 0 {
						// 给另一方向留出排空最终回执的时间，避免半开永久悬挂
						go func() {
							t := time.NewTimer(drainTimeout)
							defer t.Stop()
							select {
							case <-t.C:
								closeBoth()
							case <-watchDone:
							}
						}()
					}
					return
				}
				closeBoth()
				return
			}
		}
	}
	go bridge(receiver, sender)
	go bridge(sender, receiver)
	wg.Wait()
	close(watchDone)
	closeBoth()
}

func (g *Gateway) cleanStaleDataPairs(ctx context.Context) {
	tk := time.NewTicker(30 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			now := time.Now()
			g.dataMu.Lock()
			for id, dp := range g.dataWait {
				if now.Sub(dp.created) > 90*time.Second {
					if dp.sender != nil {
						_ = dp.sender.Close()
					}
					if dp.receiver != nil {
						_ = dp.receiver.Close()
					}
					delete(g.dataWait, id)
				}
			}
			g.dataMu.Unlock()
		}
	}
}
