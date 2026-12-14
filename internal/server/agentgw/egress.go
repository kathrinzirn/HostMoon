package agentgw

import (
	"net/netip"
	"strings"
	"time"
)

type egressCandidate struct {
	session      *AgentSession
	supplemental bool
}

// 按需建立只读反向索引，连接变化后由下一次查询重建。未命中的来源无需查库或逐台解析。
type egressIndex map[netip.Addr][]egressCandidate

func (g *Gateway) egressSessions(addr netip.Addr) []egressCandidate {
	g.mu.RLock()
	index := g.egress
	g.mu.RUnlock()
	if index == nil {
		g.mu.Lock()
		if g.egress == nil {
			g.egress = make(egressIndex, len(g.sessions))
			for _, sess := range g.sessions {
				if sess == nil || sess.Session == nil {
					continue
				}
				if ip, err := netip.ParseAddr(sess.RemoteIP); err == nil {
					ip = ip.Unmap()
					g.egress[ip] = append(g.egress[ip], egressCandidate{session: sess})
				}
				// hm:if network
				if ip := sess.managedEgress.addr; ip.IsValid() {
					g.egress[ip] = append(g.egress[ip], egressCandidate{session: sess, supplemental: true})
				}
				// hm:end
			}
		}
		index = g.egress
		g.mu.Unlock()
	}
	return index[addr]
}

// 反向索引只给出候选会话。元库查询期间可能重连、换址或到期，查询前后均按当前值复核。
func (g *Gateway) matchesEgress(candidate egressCandidate, addr netip.Addr, policyAt time.Time) bool {
	sess := candidate.session
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.sessions[sess.HostID] != sess || sess.Session.IsClosed() {
		return false
	}
	if !candidate.supplemental {
		return true // RemoteIP 在该控制会话的整个生命周期内不变。
	}
	// hm:if network
	if m := &sess.managedEgress; m.addr == addr && m.policyAt.Equal(policyAt) && time.Now().Before(m.until) {
		return true
	}
	// hm:end
	return false
}

// HasManagedEgressIP 只接受网关从当前控制连接或独立认证回连实际观测到的源 IP。
// 网卡、Host.Address、历史 IP、普通路由追踪和 DNS 均不能证明当前出口。
func (g *Gateway) HasManagedEgressIP(source string) (bool, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(source))
	if err != nil || addr.Zone() != "" || !addr.Unmap().IsGlobalUnicast() {
		return false, nil
	}
	addr = addr.Unmap()
	// 同一 NAT 可以有多个合法节点。只查命中的安装实例，绝不持网关锁访问元库。
	for _, candidate := range g.egressSessions(addr) {
		sess := candidate.session
		var policyAt time.Time
		// hm:if network
		// 关闭策略立即撤回补充证明，无须等待后台下一轮清理。原控制出口仍能供管理员预检。
		if candidate.supplemental {
			pol, err := g.meta.GetAccessPolicyImmutable()
			if err != nil {
				return false, err
			}
			if !pol.Policy.MCPManagedEgressOnly {
				continue
			}
			policyAt = pol.Policy.UpdatedAt
		}
		// hm:end
		if !g.matchesEgress(candidate, addr, policyAt) {
			continue
		}
		active, err := g.meta.ActiveAgentBinding(sess.HostID, sess.InstallationID, sess.CertSerial)
		if err != nil {
			return false, err
		}
		if active && g.matchesEgress(candidate, addr, policyAt) {
			return true, nil
		}
	}
	return false, nil
}
