package agentgw

import (
	"context"
	"log"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"hostmoon/pkg/model"
)

// localhost 是控制面证书已有的 DNS SAN，仅作独立的 TLS SNI。
// Agent 实际拨号地址始终来自服务端 AgentPublicAddr，不接受外部请求指定的目标。
const (
	managedEgressSAN     = "localhost"
	managedEgressTTL     = 90 * time.Second
	managedEgressRefresh = 40 * time.Second
	managedEgressTimeout = 5 * time.Second
	managedEgressWorkers = 4
)

// 仅在本次 mTLS 控制会话内有效。地址只取自网关实际收到的、另一个地址族的独立回连。
// 与路由追踪的缓存、SNI 和在途请求严格分离，所有字段由 Gateway.mu 保护。
type managedEgress struct {
	family   string
	policyAt time.Time
	pending  *gatewayEcho
	addr     netip.Addr
	until    time.Time
	next     time.Time
	failures int
}

var (
	egressGlobalV6 = netip.MustParsePrefix("2000::/3")
	egressDocV6    = netip.MustParsePrefix("2001:db8::/32")
	egressDocV6Alt = netip.MustParsePrefix("3fff::/20")
	egressBenchV6  = netip.MustParsePrefix("2001:2::/48")
)

func publicEchoAddress(addr netip.Addr, family string) bool {
	if addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if family == "ipv4" {
		return model.IsPublicTraceIPv4(addr)
	}
	return family == "ipv6" && egressGlobalV6.Contains(addr) &&
		!egressDocV6.Contains(addr) && !egressDocV6Alt.Contains(addr) && !egressBenchV6.Contains(addr)
}

func oppositeEgressFamily(remote string) string {
	ip, err := netip.ParseAddr(remote)
	if err != nil || ip.Zone() != "" {
		return ""
	}
	if ip.Unmap().Is4() {
		return "ipv6"
	}
	return "ipv4"
}

// 自报能力仅用于避免向不支持该协议或地址族的节点派发探测，不是准入依据。
func (g *Gateway) setEgressCandidate(as *AgentSession, caps model.HostCapabilities) {
	family := oppositeEgressFamily(as.RemoteIP)
	if (len(caps.BuildModules) != 0 && !slices.Contains(caps.BuildModules, "network")) ||
		(len(caps.BuildModules) == 0 && !caps.ScheduledNetProbes) ||
		(family == "ipv4" && !caps.HasIPv4 && len(caps.IPv4Addrs) == 0) ||
		(family == "ipv6" && !caps.HasIPv6 && len(caps.IPv6Addrs) == 0) {
		family = ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessions[as.HostID] == as && as.managedEgress.family != family {
		as.managedEgress = managedEgress{family: family}
		g.egress = nil
	}
}

// RunManagedEgress 只在启用 MCP 纳管出口限制时工作。未认证请求和来源未命中均不会触发网络操作。
func (g *Gateway) RunManagedEgress(ctx context.Context, gateway string) {
	gateway = strings.TrimSpace(gateway)
	host, rawPort, err := net.SplitHostPort(gateway)
	port, portErr := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || host == "" || portErr != nil || port == 0 {
		return
	}
	ip, _ := netip.ParseAddr(host)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			g.managedEgressPass(ctx, gateway, ip)
		}
	}
}

type dueEgress struct {
	session *AgentSession
	family  string
	next    time.Time
}

// 一轮先取出到期队列，再在锁外按最早到期顺序执行。四个并发槽完成一个即补一个。
func (g *Gateway) managedEgressPass(ctx context.Context, gateway string, literal netip.Addr) {
	pol, err := g.meta.GetAccessPolicyImmutable()
	enabled := err == nil && pol.Policy.MCPManagedEgressOnly
	now := time.Now()
	var due []dueEgress
	g.mu.Lock()
	for _, as := range g.sessions {
		if as == nil || as.Session == nil || as.Session.IsClosed() {
			continue
		}
		m := &as.managedEgress
		if !enabled || !m.policyAt.Equal(pol.Policy.UpdatedAt) {
			if m.addr.IsValid() {
				g.egress = nil
			}
			*m = managedEgress{family: m.family}
			if !enabled {
				continue
			}
			m.policyAt = pol.Policy.UpdatedAt
		}
		if m.family == "" || m.pending != nil || now.Before(m.next) {
			continue
		}
		// 网关若只配置了字面地址，不能用它验证不同地址族。
		if literal.IsValid() && (m.family == "ipv4") != literal.Unmap().Is4() {
			continue
		}
		due = append(due, dueEgress{as, m.family, m.next})
		m.next = now.Add(managedEgressRefresh)
	}
	g.mu.Unlock()
	slices.SortFunc(due, func(a, b dueEgress) int { return a.next.Compare(b.next) })
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, managedEgressWorkers)
	for _, d := range due {
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-slots }()
			g.refreshManagedEgress(ctx, d.session, gateway, d.family)
		})
	}
}

func (g *Gateway) refreshManagedEgress(ctx context.Context, as *AgentSession, gateway, family string) {
	if ctx.Err() != nil || family == "" || family != oppositeEgressFamily(as.RemoteIP) {
		return
	}
	pol, err := g.meta.GetAccessPolicyImmutable()
	if err != nil || !pol.Policy.MCPManagedEgressOnly {
		return
	}
	host, err := g.meta.GetHost(as.HostID)
	if err != nil || (!host.Modules.NetProbe && !host.Modules.Ops) {
		return
	}
	if ok, err := g.meta.ActiveAgentBinding(as.HostID, as.InstallationID, as.CertSerial); err != nil || !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, managedEgressTimeout)
	defer cancel()
	p := &gatewayEcho{ctx: ctx, started: time.Now(), gateway: gateway, serverName: managedEgressSAN, family: family}
	g.mu.Lock()
	m := &as.managedEgress
	if g.sessions[as.HostID] != as || as.Session == nil || as.Session.IsClosed() || m.pending != nil || m.family != family {
		g.mu.Unlock()
		return
	}
	if !m.policyAt.Equal(pol.Policy.UpdatedAt) {
		*m = managedEgress{family: family, policyAt: pol.Policy.UpdatedAt}
		g.egress = nil
	}
	m.pending = p
	g.mu.Unlock()

	raw, _, probeErr := g.requestGatewayEcho(as, p)
	addr, parseErr := netip.ParseAddr(raw)
	current, policyErr := g.meta.GetAccessPolicyImmutable()
	active, bindingErr := g.meta.ActiveAgentBinding(as.HostID, as.InstallationID, as.CertSerial)
	g.mu.Lock()
	changed := false
	defer func() {
		g.mu.Unlock()
		if changed {
			log.Printf("[agentgw] verified managed egress host=%s family=%s", as.HostID, family)
		}
	}()
	if m.pending != p {
		return
	}
	m.pending = nil
	if g.sessions[as.HostID] != as || as.Session.IsClosed() {
		return
	}
	if policyErr != nil || !current.Policy.MCPManagedEgressOnly ||
		!current.Policy.UpdatedAt.Equal(m.policyAt) || bindingErr != nil || !active {
		*m = managedEgress{family: m.family}
		g.egress = nil
		return
	}
	if probeErr != nil || ctx.Err() != nil || parseErr != nil || !publicEchoAddress(addr, family) {
		// 短暂断网时允许在已有证明失效前重试，但任何失败都不能延长证明。
		m.next = time.Now().Add(10 * time.Second << min(m.failures, 5))
		m.failures++
		return
	}
	changed = m.addr != addr
	if changed {
		g.egress = nil
	}
	m.addr, m.until = addr, p.started.Add(managedEgressTTL)
	m.next, m.failures = p.started.Add(managedEgressRefresh), 0
}
