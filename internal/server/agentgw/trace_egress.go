package agentgw

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

// 旧 Agent 的 Echo 不带请求 ID，但会将 TargetHostID 作为 TLS SNI。
// 仅使用控制面证书已有的两个 SAN，真实拨号地址始终是服务端配置的 PeerAddr。
var traceGatewaySAN = [...]string{"hostmoon-control", "hostmoon-server"}

// 只用于反向追踪，不能替代控制连接 RemoteIP 或参与来源准入。
type traceIPv4Egress struct {
	pending  *traceIPv4Probe
	ip       string
	seenAt   time.Time
	sniUntil [len(traceGatewaySAN)]time.Time
}

// 两种观测只共用传输与回执验证，分属不同 SNI、待处理请求和结果。
type gatewayEcho struct {
	gateway    string
	serverName string
	family     string
	started    time.Time
	ctx        context.Context
	echo       chan string // 一次性回连占用，成功写回 Echo 后才交付地址
}

type traceIPv4Probe struct {
	gatewayEcho
	sni     int
	cancel  context.CancelFunc
	waiters int
	done    chan struct{}
	ip      string
	err     error
}

// RecentTraceIPv4Egress 只读当前控制会话近一分钟的成功观测。
func (g *Gateway) RecentTraceIPv4Egress(hostID string) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	as := g.sessions[hostID]
	if as == nil || as.Session == nil || as.Session.IsClosed() || time.Since(as.traceIPv4.seenAt) >= time.Minute {
		return ""
	}
	return as.traceIPv4.ip
}

// ProbeTraceIPv4Egress 仅由服务端指定 Agent 网关地址。同一会话共享一次探测，
// 最后一个调用方取消时立即撤销等待，不让独立请求互相取消。
func (g *Gateway) ProbeTraceIPv4Egress(ctx context.Context, hostID, gatewayAddr string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	gatewayAddr = strings.TrimSpace(gatewayAddr)
	host, rawPort, err := net.SplitHostPort(gatewayAddr)
	port, portErr := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || host == "" || portErr != nil || port == 0 {
		return "", errors.New("Agent 网关地址或端口无效")
	}
	g.mu.Lock()
	as := g.sessions[hostID]
	if as == nil || as.Session == nil || as.Session.IsClosed() {
		g.mu.Unlock()
		return "", errors.New("Agent 控制会话离线")
	}
	p := as.traceIPv4.pending
	if p == nil || p.ctx.Err() != nil {
		// 取消控制流不会打断旧 Agent 正在进行的 DNS/TCP。未收到回执的名字
		// 保留到该轮原截止时间，重试优先选取另一个名字，拒绝迟到回连。
		now, slot := time.Now(), 0
		if as.traceIPv4.sniUntil[1].Before(as.traceIPv4.sniUntil[0]) {
			slot = 1
		}
		if as.traceIPv4.sniUntil[slot].After(now) {
			g.mu.Unlock()
			return "", errors.New("上一轮 IPv4 出口探测仍可能回连，请稍后重试")
		}
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		as.traceIPv4.sniUntil[slot], _ = probeCtx.Deadline()
		p = &traceIPv4Probe{
			gatewayEcho: gatewayEcho{gateway: gatewayAddr, serverName: traceGatewaySAN[slot], family: "ipv4", started: now, ctx: probeCtx},
			sni:         slot, cancel: cancel, done: make(chan struct{}),
		}
		as.traceIPv4.pending = p
		go g.runTraceIPv4Probe(as, p)
	} else if p.gateway != gatewayAddr {
		g.mu.Unlock()
		return "", errors.New("探测期间 Agent 网关地址已变更")
	}
	p.waiters++
	g.mu.Unlock()

	select {
	case <-ctx.Done():
	case <-p.ctx.Done():
	case <-as.Session.CloseChan():
	case <-p.done:
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	p.waiters--
	if p.waiters == 0 {
		if as.traceIPv4.pending == p {
			as.traceIPv4.pending = nil
		}
		defer p.cancel()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := p.ctx.Err(); err != nil {
		return "", err
	}
	if g.sessions[hostID] != as || as.Session.IsClosed() {
		return "", errors.New("Agent 控制会话已变更")
	}
	return p.ip, p.err
}

func (g *Gateway) requestGatewayEcho(as *AgentSession, p *gatewayEcho) (string, bool, error) {
	id := "diag_" + rand.Text()
	req := protocol.ProbeNowReq{
		RequestID: id, PeerAddr: p.gateway,
		Target: model.NetProbeTarget{
			ID: id, SourceHostID: as.HostID, TargetHostID: p.serverName,
			Protocol: model.ProbeTLS, AddressFamily: p.family, RouteMode: model.RouteDirect,
			PacketsPerRound: 1, TimeoutMs: 2000,
		},
	}
	resp, err := g.triggerProbeNow(p.ctx, as, req)
	received := err == nil && resp.RequestID == id
	sm := resp.Sample
	if err == nil && (!received || resp.Error != "" || sm.TargetID != id ||
		sm.SourceID != as.HostID || sm.TargetHost != req.Target.TargetHostID ||
		sm.Protocol != model.ProbeTLS || sm.Family != p.family || sm.RouteMode != model.RouteDirect ||
		sm.StatusCode != "ok" || sm.SentCount != 1 || sm.SuccessCount != 1) {
		err = errors.New("Agent 出口探测未成功或回执不匹配")
	}
	g.mu.RLock()
	echo := p.echo
	g.mu.RUnlock()
	var ip string
	if err == nil && echo != nil {
		select {
		case ip = <-echo:
		case <-p.ctx.Done():
			err = p.ctx.Err()
		}
	}
	if err == nil && ip == "" {
		err = errors.New("未观测到 Agent 的公网回连")
	}
	return ip, received, err
}

func (g *Gateway) runTraceIPv4Probe(as *AgentSession, p *traceIPv4Probe) {
	ip, received, err := g.requestGatewayEcho(as, &p.gatewayEcho)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err == nil {
		err = p.ctx.Err()
	}
	if as.traceIPv4.pending == p {
		as.traceIPv4.pending = nil
		if received {
			as.traceIPv4.sniUntil[p.sni] = time.Time{}
		}
		if err == nil && g.sessions[as.HostID] == as && !as.Session.IsClosed() {
			as.traceIPv4.ip, as.traceIPv4.seenAt = ip, p.started
		}
	}
	p.ip, p.err = ip, err
	close(p.done)
}

// 必须持有 Gateway.mu。按用途匹配待处理请求，追踪回连永远不能充当准入证明。
func (as *AgentSession) pendingGatewayEcho(serverName string) *gatewayEcho {
	if serverName == managedEgressSAN {
		return as.managedEgress.pending
	}
	if p := as.traceIPv4.pending; p != nil && serverName == p.serverName {
		return &p.gatewayEcho
	}
	return nil
}

// 仅接收探测开始后新建的一个同证书、同 SNI、同族连接。
// 地址只取网关所见 TCP 对端，控制流的同 ID 成功回执由 requestGatewayEcho 核对。
func (g *Gateway) handleGatewayEcho(conn *tls.Conn, cs tls.ConnectionState, acceptedAt time.Time) {
	defer conn.Close()
	remote, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok || len(cs.PeerCertificates) == 0 {
		return
	}
	addr := remote.AddrPort().Addr().Unmap()
	peer, err := pki.ExtractPeerIdentity(cs.PeerCertificates[0])
	if err != nil {
		return
	}
	g.mu.Lock()
	as := g.sessions[peer.HostID]
	if as == nil || as.Session == nil || as.Session.IsClosed() || as.HostID != peer.HostID ||
		as.InstallationID != peer.InstallationID || as.CertSerial != peer.CertSerial {
		g.mu.Unlock()
		return
	}
	p := as.pendingGatewayEcho(cs.ServerName)
	if p == nil || p.ctx.Err() != nil || acceptedAt.Before(p.started) || p.echo != nil || !publicEchoAddress(addr, p.family) {
		g.mu.Unlock()
		return
	}
	p.echo = make(chan string, 1)
	g.mu.Unlock()
	defer close(p.echo)

	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	stop := context.AfterFunc(p.ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()
	typ, raw, err := protocol.ReadFrame(conn)
	var req protocol.ProbeEchoReq
	if err != nil || typ != protocol.MsgProbeEchoReq || json.Unmarshal(raw, &req) != nil || req.Seq != 1 {
		return
	}
	g.mu.RLock()
	active := g.sessions[peer.HostID] == as && as.pendingGatewayEcho(cs.ServerName) == p && !as.Session.IsClosed() && p.ctx.Err() == nil
	g.mu.RUnlock()
	if active && protocol.WriteJSONFrame(conn, protocol.MsgProbeEchoResp, protocol.ProbeEchoResp{Seq: req.Seq}) == nil {
		p.echo <- addr.String()
	}
}
