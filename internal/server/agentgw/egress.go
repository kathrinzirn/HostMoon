package agentgw

import (
	"net/netip"
	"strings"
)

// 按需建立只读反向索引，连接变化后由下一次查询重建。未命中的来源无需查库或逐台解析。
type egressIndex map[netip.Addr][]*AgentSession

func (g *Gateway) egressSessions(addr netip.Addr) []*AgentSession {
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
					g.egress[ip] = append(g.egress[ip], sess)
				}
			}
		}
		index = g.egress
		g.mu.Unlock()
	}
	return index[addr]
}

// HasManagedEgressIP 只接受服务端在已认证控制通道上实际看到的源 IP。
// 网卡、Host.Address、注册时的历史 IP 和 DNS 均不能证明当前出口。
func (g *Gateway) HasManagedEgressIP(source string) (bool, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(source))
	if err != nil || addr.Zone() != "" || !addr.Unmap().IsGlobalUnicast() {
		return false, nil
	}
	// 同一 NAT 可以有多个合法节点。只查命中的安装实例，绝不持网关锁访问元库。
	for _, sess := range g.egressSessions(addr.Unmap()) {
		if sess.Session.IsClosed() {
			continue
		}
		active, err := g.meta.ActiveAgentBinding(sess.HostID, sess.InstallationID, sess.CertSerial)
		if err != nil {
			return false, err
		}
		if active {
			// 元库查询期间若发生换址、重连或踢除，旧连接不再是有效凭据。
			g.mu.RLock()
			current := g.sessions[sess.HostID] == sess && !sess.Session.IsClosed()
			g.mu.RUnlock()
			if current {
				return true, nil
			}
		}
	}
	return false, nil
}
