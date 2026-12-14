package domain

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"hostmoon/pkg/model"
)

const (
	hostDNSCacheTTL       = 5 * time.Minute
	hostDNSNegCacheTTL    = 1 * time.Minute
	hostDNSResolveTimeout = 2 * time.Second
	hostDNSBatchSyncWait  = 300 * time.Millisecond
)

var (
	prefixCGNAT = netip.MustParsePrefix("100.64.0.0/10")
	prefixDoc1  = netip.MustParsePrefix("192.0.2.0/24")
	prefixDoc2  = netip.MustParsePrefix("198.51.100.0/24")
	prefixDoc3  = netip.MustParsePrefix("203.0.113.0/24")
	prefixBench = netip.MustParsePrefix("198.18.0.0/15")
	prefixULA   = netip.MustParsePrefix("fc00::/7")
	prefixDoc6  = netip.MustParsePrefix("2001:db8::/32")
)

type hostDNSEntry struct {
	ipv4       string
	ipv6       string
	expiresAt  time.Time
	refreshing bool
}

type hostPublicIPResolver struct {
	mu       sync.Mutex
	cache    map[string]*hostDNSEntry
	lookupFn func(ctx context.Context, host string) ([]netip.Addr, error)
}

func newHostPublicIPResolver() *hostPublicIPResolver {
	return &hostPublicIPResolver{
		cache: make(map[string]*hostDNSEntry),
		lookupFn: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
	}
}

func parseAddrClean(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	// 兼容可能带端口或括号的地址（如 [2001:db8::1]:443 或 1.2.3.4:18445）
	if h, _, err := net.SplitHostPort(s); err == nil && h != "" {
		s = h
	}
	s = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	if idx := strings.IndexByte(s, '%'); idx > 0 {
		s = s[:idx]
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// isPublicIPv4 严格判定给定地址是否为公网可路由单播 IPv4（排除私网、CGNAT 100.64/10、回环、链路本地、保留段）。
func isPublicIPv4(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.Is4() || !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	if prefixCGNAT.Contains(addr) || prefixDoc1.Contains(addr) || prefixDoc2.Contains(addr) || prefixDoc3.Contains(addr) || prefixBench.Contains(addr) {
		return false
	}
	return true
}

// isPublicIPv6 严格判定给定地址是否为公网可路由单播 IPv6（排除 ULA fc00::/7、链路本地 fe80::/10、回环 ::1、文档段）。
func isPublicIPv6(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.Is6() || !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	if prefixULA.Contains(addr) || prefixDoc6.Contains(addr) {
		return false
	}
	return true
}

func extractDomainCandidate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(s); err == nil && h != "" {
		s = h
	}
	s = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	if _, err := netip.ParseAddr(s); err == nil {
		return ""
	}
	if strings.ContainsAny(s, " /\\:@?") || !strings.Contains(s, ".") {
		return ""
	}
	return strings.ToLower(s)
}

func (r *hostPublicIPResolver) refreshDomain(domain string) (string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), hostDNSResolveTimeout)
	defer cancel()
	addrs, err := r.lookupFn(ctx, domain)
	var v4, v6 string
	if err == nil {
		for _, a := range addrs {
			a = a.Unmap()
			if v4 == "" && isPublicIPv4(a) {
				v4 = a.String()
			} else if v6 == "" && isPublicIPv6(a) {
				v6 = a.String()
			}
			if v4 != "" && v6 != "" {
				break
			}
		}
	}
	ttl := hostDNSCacheTTL
	if err != nil || (v4 == "" && v6 == "") {
		ttl = hostDNSNegCacheTTL
	}
	r.mu.Lock()
	r.cache[domain] = &hostDNSEntry{
		ipv4:       v4,
		ipv6:       v6,
		expiresAt:  time.Now().Add(ttl),
		refreshing: false,
	}
	r.mu.Unlock()
	return v4, v6
}

// lookupDomainBatch 并发预热未命中缓存的域名（短时限等待避免拖慢首页，过期缓存走后台 SWR 无阻塞刷新）。
func (r *hostPublicIPResolver) lookupDomainBatch(domains []string) {
	now := time.Now()
	needSync := make([]string, 0)
	r.mu.Lock()
	for _, d := range domains {
		ent, ok := r.cache[d]
		if !ok {
			ent = &hostDNSEntry{refreshing: true}
			r.cache[d] = ent
			needSync = append(needSync, d)
		} else if now.After(ent.expiresAt) && !ent.refreshing {
			ent.refreshing = true
			go r.refreshDomain(d)
		}
	}
	r.mu.Unlock()

	if len(needSync) == 0 {
		return
	}
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, d := range needSync {
			wg.Add(1)
			go func(dom string) {
				defer wg.Done()
				r.refreshDomain(dom)
			}(d)
		}
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(hostDNSBatchSyncWait):
	}
}

func (r *hostPublicIPResolver) getCached(domain string) (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ent, ok := r.cache[domain]; ok && ent != nil {
		return ent.ipv4, ent.ipv6
	}
	return "", ""
}

// ResolveHostPublicIPs 推导管理端展示用的真实公网 IPv4 / IPv6：
// 1. 优先节点网卡已上报的公网单播 IP（自动剔除 Docker/VPC/CGNAT/ULA 私网地址）；
// 2. 其次解析 host.Address（公网 IP 字面量或域名 DNS A/AAAA 缓存，适配 Oracle/阿里云等 EIP 节点）；
// 3. 最后兜底采用在线 Agent 连接控制面的真实公网 mTLS RemoteIP（适配家庭宽带 NAT 节点）。
// 注：该结果仅用于管理端鉴权视图，严禁进入任何游客公开投影。
func (s *Service) resolveFleetPublicIPs(hosts []model.Host) map[string][2]string {
	s.publicIPOnce.Do(func() {
		if s.publicIPRes == nil {
			s.publicIPRes = newHostPublicIPResolver()
		}
	})

	// 收集需要域名解析的 host.Address（仅当该节点缺少网卡公网 IPv4 或 IPv6 时才查 DNS）
	domainsToLookup := make([]string, 0)
	seenDom := make(map[string]struct{})
	directV4 := make(map[string]string, len(hosts))
	directV6 := make(map[string]string, len(hosts))
	hostDom := make(map[string]string, len(hosts))

	for _, h := range hosts {
		var v4, v6 string
		for _, raw := range h.Capabilities.IPv4Addrs {
			if a, ok := parseAddrClean(raw); ok && isPublicIPv4(a) {
				v4 = a.String()
				break
			}
		}
		for _, raw := range h.Capabilities.IPv6Addrs {
			if a, ok := parseAddrClean(raw); ok && isPublicIPv6(a) {
				v6 = a.String()
				break
			}
		}
		if a, ok := parseAddrClean(h.Address); ok {
			if v4 == "" && isPublicIPv4(a) {
				v4 = a.String()
			} else if v6 == "" && isPublicIPv6(a) {
				v6 = a.String()
			}
		} else if dom := extractDomainCandidate(h.Address); dom != "" && (v4 == "" || v6 == "") {
			hostDom[h.ID] = dom
			if _, dup := seenDom[dom]; !dup {
				seenDom[dom] = struct{}{}
				domainsToLookup = append(domainsToLookup, dom)
			}
		}
		directV4[h.ID] = v4
		directV6[h.ID] = v6
	}

	if len(domainsToLookup) > 0 {
		s.publicIPRes.lookupDomainBatch(domainsToLookup)
	}

	res := make(map[string][2]string, len(hosts))
	for _, h := range hosts {
		v4 := directV4[h.ID]
		v6 := directV6[h.ID]
		if dom := hostDom[h.ID]; dom != "" && (v4 == "" || v6 == "") {
			dv4, dv6 := s.publicIPRes.getCached(dom)
			if v4 == "" && dv4 != "" {
				v4 = dv4
			}
			if v6 == "" && dv6 != "" {
				v6 = dv6
			}
		}
		if (v4 == "" || v6 == "") && s.GW != nil {
			if rem := s.GW.RemoteIP(h.ID); rem != "" {
				if a, ok := parseAddrClean(rem); ok {
					if v4 == "" && isPublicIPv4(a) {
						v4 = a.String()
					} else if v6 == "" && isPublicIPv6(a) {
						v6 = a.String()
					}
				}
			}
		}
		res[h.ID] = [2]string{v4, v6}
	}
	return res
}

// ResolveHostPublicIPs 解析单台纳管主机的公网 IPv4 / IPv6（供管理端主机详情页等鉴权接口使用）。
func (s *Service) ResolveHostPublicIPs(h model.Host) (string, string) {
	ips := s.resolveFleetPublicIPs([]model.Host{h})[h.ID]
	return ips[0], ips[1]
}
