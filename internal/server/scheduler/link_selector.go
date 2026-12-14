package scheduler

import (
	"context"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

var (
	linkPrefixCGNAT    = netip.MustParsePrefix("100.64.0.0/10")
	linkPrefixULA      = netip.MustParsePrefix("fc00::/7")
	linkPrefixDoc1     = netip.MustParsePrefix("192.0.2.0/24")
	linkPrefixDoc2     = netip.MustParsePrefix("198.51.100.0/24")
	linkPrefixDoc3     = netip.MustParsePrefix("203.0.113.0/24")
	linkPrefixBench    = netip.MustParsePrefix("198.18.0.0/15")
	linkPrefixReserved = netip.MustParsePrefix("240.0.0.0/4")
	linkPrefixThisNet  = netip.MustParsePrefix("0.0.0.0/8")
	linkPrefixDoc6     = netip.MustParsePrefix("2001:db8::/32")
)

const (
	linkQualityCacheTTL     = 20 * time.Second
	linkQualityQueryTimeout = 5 * time.Second
	linkQualityShortWin     = 30 * time.Minute
	linkQualityLongWin      = 6 * time.Hour
	linkHighConfRounds      = 3
	linkHighConfSent        = 15
	linkHighConfMaxAge      = 10 * time.Minute
	linkDegradedLossPct     = 20.0
	linkScoreTieMargin      = 8.0
)

// TransferLinkDecision 描述某一段连接（直连或中继两段之一）的最终协议与端点决策结果。
type TransferLinkDecision struct {
	Addr         string                 `json:"addr"`                    // 下发给 Agent 拨号的精确端点（ipv4:port / [ipv6]:port / 回退域名:port）
	Family       model.TransferIPFamily `json:"family"`                  // 实际采用的协议族：ipv4 | ipv6 | auto（由拨号端自行解析域名时）
	Policy       model.TransferIPFamily `json:"policy"`                  // 配置策略：auto | ipv4 | ipv6
	Source       string                 `json:"source,omitempty"`        // 地址来源：advertise | dns | nic | dialer_dns
	Reason       string                 `json:"reason,omitempty"`        // 可读决策依据
	HasAlternate bool                   `json:"has_alternate,omitempty"` // 在 Auto 模式下是否存在另一可用备选协议族（供重试精准换栈参考）
	AltFamily    model.TransferIPFamily `json:"alt_family,omitempty"`    // 备选协议族
}

func (d TransferLinkDecision) Summary() string {
	famLabel := strings.ToUpper(string(d.Family))
	if famLabel == "" || d.Family == model.TransferIPAuto {
		famLabel = "AUTO"
	}
	if d.Policy == model.TransferIPAuto || d.Policy == "" {
		if d.Reason != "" {
			return fmt.Sprintf("Auto→%s (%s)", famLabel, d.Reason)
		}
		return fmt.Sprintf("Auto→%s", famLabel)
	}
	if d.Source != "" && d.Source != "advertise" {
		return fmt.Sprintf("固定 %s (%s)", famLabel, d.Source)
	}
	return fmt.Sprintf("固定 %s", famLabel)
}

// LinkSelectOptions 控制单次链路选择的上下文参数（如重试时排除已明确拨号失败的协议族）。
type LinkSelectOptions struct {
	AvoidFamilies map[model.TransferIPFamily]bool
}

type resolvedEndpoint struct {
	addr   string
	source string // advertise | dns | nic
}

type resolvedEndpoints struct {
	v4         resolvedEndpoint
	v6         resolvedEndpoint
	dialerDNS  string // 仅当 AdvertiseHost 为非 IP 域名且控制面未解析出任何可用 IP 时允许交由拨号端解析
	listenPort int
	advHost    string
	listenV4OK bool
	listenV6OK bool
}

// hm:if network
// FixedAddresses 返回按地址族验证后的入站端点。配置预览不为未解析的域名猜测地址族。
func (e resolvedEndpoints) FixedAddresses() (ipv4, ipv6 string) {
	return e.v4.addr, e.v6.addr
}

// hm:end

type linkQualityStat struct {
	hasData     bool
	rounds      int
	sent        int
	success     int
	lossPct     float64
	rttMs       float64
	hasValidRTT bool
	latestTsMs  int64
	score       float64
	note        string
}

func (q linkQualityStat) isHighConfidence(nowMs int64) bool {
	if !q.hasData || q.rounds < linkHighConfRounds || q.sent < linkHighConfSent {
		return false
	}
	if q.latestTsMs > 0 && nowMs-q.latestTsMs > linkHighConfMaxAge.Milliseconds() {
		return false
	}
	return true
}

type pairQualitySnapshot struct {
	fetchedAt time.Time
	queryErr  error

	// 严格分层保存，确保永远在同一证据等级内做 IPv4 vs IPv6 比较（绝不拿 30m 正向 TCP 与 6h 反向 ICMP 混比）
	fwdShortTCPPort4 linkQualityStat
	fwdShortTCPPort6 linkQualityStat
	fwdShortTCPAny4  linkQualityStat
	fwdShortTCPAny6  linkQualityStat
	fwdShortICMP4    linkQualityStat
	fwdShortICMP6    linkQualityStat

	fwdLongTCP4  linkQualityStat
	fwdLongTCP6  linkQualityStat
	fwdLongICMP4 linkQualityStat
	fwdLongICMP6 linkQualityStat

	revShort4 linkQualityStat
	revShort6 linkQualityStat
	revLong4  linkQualityStat
	revLong6  linkQualityStat
}

type qualityFlight struct {
	done chan struct{}
	snap pairQualitySnapshot
}

type linkQualityCache struct {
	mu       sync.Mutex
	entries  map[string]pairQualitySnapshot
	inflight map[string]*qualityFlight
}

func newLinkQualityCache() *linkQualityCache {
	return &linkQualityCache{
		entries:  make(map[string]pairQualitySnapshot),
		inflight: make(map[string]*qualityFlight),
	}
}

func parseLinkAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	if h, _, err := net.SplitHostPort(s); err == nil && h != "" {
		s = h
	}
	s = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	if idx := strings.IndexByte(s, '%'); idx > 0 {
		s = s[:idx]
	}
	if idx := strings.IndexByte(s, '/'); idx > 0 {
		s = s[:idx]
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

func isUnusableAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() {
		return true
	}
	if a.Is4() {
		if linkPrefixThisNet.Contains(a) || linkPrefixDoc1.Contains(a) || linkPrefixDoc2.Contains(a) ||
			linkPrefixDoc3.Contains(a) || linkPrefixBench.Contains(a) || linkPrefixReserved.Contains(a) {
			return true
		}
		return false
	}
	if a.Is6() {
		if linkPrefixDoc6.Contains(a) {
			return true
		}
	}
	return false
}

func isPublicUnicastV4(a netip.Addr) bool {
	a = a.Unmap()
	if !a.Is4() || isUnusableAddr(a) || !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() {
		return false
	}
	if linkPrefixCGNAT.Contains(a) {
		return false
	}
	return true
}

func isPublicUnicastV6(a netip.Addr) bool {
	a = a.Unmap()
	if !a.Is6() || isUnusableAddr(a) || !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() {
		return false
	}
	if linkPrefixULA.Contains(a) {
		return false
	}
	return true
}

func hostHasCapabilitiesInfo(h model.Host) bool {
	c := h.Capabilities
	return c.HasIPv4 || c.HasIPv6 || len(c.IPv4Addrs) > 0 || len(c.IPv6Addrs) > 0 || c.OS != "" || c.AgentVersion != ""
}

// hostCanDialPublicV4 判断拨号端是否具备公网 IPv4 出站能力（NAT 后仅有私网 IPv4 的主机同样具备公网 IPv4 出站能力）。
func hostCanDialPublicV4(h model.Host) bool {
	if !hostHasCapabilitiesInfo(h) {
		return true
	}
	return h.Capabilities.HasIPv4 || len(h.Capabilities.IPv4Addrs) > 0
}

// hostCanDialPublicV6 判断拨号端是否具备公网 IPv6 出站能力（仅有 ULA/link-local 不能证明原生公网 IPv6 出站）。
func hostCanDialPublicV6(h model.Host) bool {
	if !hostHasCapabilitiesInfo(h) {
		return true
	}
	for _, raw := range h.Capabilities.IPv6Addrs {
		if a, ok := parseLinkAddr(raw); ok && isPublicUnicastV6(a) {
			return true
		}
	}
	if h.Capabilities.HasIPv6 && len(h.Capabilities.IPv6Addrs) == 0 {
		return true
	}
	return false
}

// CanDialEndpoint 将预览与实测的出站协议栈判断收口。内网入口可走私网，公网 IPv6 必须有公网出站能力。
func CanDialEndpoint(src model.Host, addr netip.Addr) bool {
	addr = addr.Unmap()
	if addr.Is4() {
		return !isPublicUnicastV4(addr) || hostCanDialPublicV4(src)
	}
	return addr.Is6() && (!isPublicUnicastV6(addr) || hostCanDialPublicV6(src))
}

func parseListenFamilies(actualListen string) (v4OK, v6OK bool) {
	raw := strings.TrimSpace(actualListen)
	if raw == "" {
		return true, true
	}
	host, _, err := net.SplitHostPort(raw)
	if err != nil {
		host = raw
	}
	host = strings.TrimSpace(strings.TrimPrefix(strings.TrimSuffix(host, "]"), "["))
	if host == "" || host == "::" || host == "*" {
		return true, true
	}
	if a, ok := parseLinkAddr(host); ok {
		if a.Is4() {
			return true, false
		}
		if a.Is6() {
			if a.IsUnspecified() {
				return true, true
			}
			return false, true
		}
	}
	return true, true
}

func collectPublicNICAddrs(raws []string, isV6 bool) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, len(raws))
	for _, raw := range raws {
		a, ok := parseLinkAddr(raw)
		if !ok {
			continue
		}
		if isV6 {
			if !isPublicUnicastV6(a) {
				continue
			}
		} else {
			if !isPublicUnicastV4(a) {
				continue
			}
		}
		s := a.String()
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func (s *Scheduler) lookupNetIPs(ctx context.Context, host string) ([]netip.Addr, error) {
	if s.lookupIPFn != nil {
		return s.lookupIPFn(ctx, host)
	}
	lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupNetIP(lctx, "ip", host)
}

// ResolveTransferEndpoints 解析被拨入节点（直连目标或中继节点）合格的 IPv4 / IPv6 入站端点。
// 遵循：显式宣告优先、禁止私网 /24 盲猜、禁止被过滤的 IP 字面量绕过回退、NAT 外网端口改写不盲套异族网卡。
func (s *Scheduler) ResolveTransferEndpoints(ctx context.Context, dialerHost, listenHost model.Host) (resolvedEndpoints, error) {
	advHost := strings.TrimSpace(listenHost.Inbound.AdvertiseHost)
	if advHost == "" {
		advHost = strings.TrimSpace(listenHost.Address)
	}
	advPort := listenHost.Inbound.AdvertisePort
	if advPort <= 0 {
		advPort = listenHost.Inbound.ListenPort
	}
	if !listenHost.Inbound.Enabled || advPort <= 0 {
		return resolvedEndpoints{}, fmt.Errorf("节点 %s 未开启可用入站端口", listenHost.Name)
	}
	if strings.TrimSpace(listenHost.InboundError) != "" && strings.TrimSpace(listenHost.ActualListen) == "" {
		return resolvedEndpoints{}, fmt.Errorf("节点 %s 入站监听异常：%s", listenHost.Name, strings.TrimSpace(listenHost.InboundError))
	}

	portStr := fmt.Sprint(advPort)
	listenV4OK, listenV6OK := parseListenFamilies(listenHost.ActualListen)
	// 若管理员设置了不同于实际监听端口的外网映射端口（如 IPv4 NAT 端口转发），不能将该外部映射端口盲套给另一族网卡 IP
	portRemapped := listenHost.Inbound.AdvertisePort > 0 && listenHost.Inbound.ListenPort > 0 &&
		listenHost.Inbound.AdvertisePort != listenHost.Inbound.ListenPort

	out := resolvedEndpoints{
		listenPort: advPort,
		advHost:    advHost,
		listenV4OK: listenV4OK,
		listenV6OK: listenV6OK,
	}

	var (
		v4IP, v4Src      string
		v6IP, v6Src      string
		explicitLoopback bool
		explicitPrivate  bool
		advIsDomain      bool
		dnsLookupFailed  bool
	)

	if advHost != "" {
		if a, ok := parseLinkAddr(advHost); ok {
			if isUnusableAddr(a) {
				return resolvedEndpoints{}, fmt.Errorf("节点 %s 宣告地址 %q 为不可路由保留地址", listenHost.Name, advHost)
			}
			if a.IsLoopback() {
				explicitLoopback = true
			} else if a.IsPrivate() || (a.Is4() && linkPrefixCGNAT.Contains(a)) || (a.Is6() && linkPrefixULA.Contains(a)) {
				explicitPrivate = true
			}
			if a.Is4() {
				v4IP, v4Src = a.String(), "advertise"
			} else if a.Is6() {
				v6IP, v6Src = a.String(), "advertise"
			}
		} else {
			advIsDomain = true
			addrs, derr := s.lookupNetIPs(ctx, advHost)
			if derr != nil || len(addrs) == 0 {
				dnsLookupFailed = true
			} else {
				var privV4, privV6 string
				for _, a := range addrs {
					a = a.Unmap()
					if isUnusableAddr(a) || a.IsLoopback() {
						continue
					}
					if a.Is4() {
						if isPublicUnicastV4(a) && v4IP == "" {
							v4IP, v4Src = a.String(), "dns"
						} else if privV4 == "" {
							privV4 = a.String()
						}
					} else if a.Is6() {
						if isPublicUnicastV6(a) && v6IP == "" {
							v6IP, v6Src = a.String(), "dns"
						} else if privV6 == "" {
							privV6 = a.String()
						}
					}
				}
				if v4IP == "" && privV4 != "" {
					v4IP, v4Src = privV4, "dns"
				}
				if v6IP == "" && privV6 != "" {
					v6IP, v6Src = privV6, "dns"
				}
			}
		}
	}

	// 有条件从节点网卡公网单播 IP 补齐缺失协议族：
	// - 不适用于显式 loopback / 显式私网入口（避免绕过私网隔离）
	// - 不适用于 NAT 端口改写（避免将 IPv4 外部映射端口错套给原生 IPv6）
	// - 仅当节点不存在入站监听异常且网卡上公网单播地址明确（单地址，或在多地址时仅当该协议族完全无宣告且有确定候选）
	canSupplementNIC := !explicitLoopback && !explicitPrivate && !portRemapped && strings.TrimSpace(listenHost.InboundError) == ""
	if canSupplementNIC {
		if v4IP == "" && listenV4OK {
			pubV4s := collectPublicNICAddrs(listenHost.Capabilities.IPv4Addrs, false)
			if len(pubV4s) == 1 {
				v4IP, v4Src = pubV4s[0], "nic"
			}
		}
		if v6IP == "" && listenV6OK {
			pubV6s := collectPublicNICAddrs(listenHost.Capabilities.IPv6Addrs, true)
			if len(pubV6s) == 1 {
				v6IP, v6Src = pubV6s[0], "nic"
			}
		}
	}

	if v4IP != "" && listenV4OK {
		if a, ok := parseLinkAddr(v4IP); ok {
			if CanDialEndpoint(dialerHost, a) {
				out.v4 = resolvedEndpoint{addr: net.JoinHostPort(v4IP, portStr), source: v4Src}
			}
		}
	}
	if v6IP != "" && listenV6OK {
		if a, ok := parseLinkAddr(v6IP); ok {
			if CanDialEndpoint(dialerHost, a) {
				out.v6 = resolvedEndpoint{addr: net.JoinHostPort(v6IP, portStr), source: v6Src}
			}
		}
	}

	// 严格区分“DNS 解析失败”与“DNS 已返回地址但因监听/能力/保留地址规则被全部排除”：
	// 仅在 DNS 解析失败（无解析结果）且监听未禁用全部栈时，才允许交由拨号端自行解析域名
	if advIsDomain && dnsLookupFailed && out.v4.addr == "" && out.v6.addr == "" && (listenV4OK || listenV6OK) {
		out.dialerDNS = net.JoinHostPort(advHost, portStr)
	}

	if out.v4.addr == "" && out.v6.addr == "" && out.dialerDNS == "" {
		return resolvedEndpoints{}, fmt.Errorf("节点 %s 无可用入站接入端点（已检查监听栈与双端网络能力）", listenHost.Name)
	}
	return out, nil
}

type probeBucket struct {
	rounds     int
	lastTsMs   int64
	latestTsMs int64
	sent       int
	success    int
	rttSum     float64
	rttWeight  int
	p95Max     float64
}

func (b *probeBucket) add(row storage.NetProbeLinkRow) {
	sc := strings.ToLower(strings.TrimSpace(row.StatusCode))
	if sc == "icmp_unavailable" || sc == "cancelled" || sc == "canceled" || sc == "unsupported" {
		return
	}
	// 严格过滤无效行，不再将 sent <= 0 伪造为 1 次发送
	if row.SentCount <= 0 {
		return
	}
	sent := row.SentCount
	okCnt := row.SuccessCount
	if okCnt < 0 {
		okCnt = 0
	}
	if okCnt > sent {
		okCnt = sent
	}
	if row.TimestampMs != b.lastTsMs {
		b.rounds++
		b.lastTsMs = row.TimestampMs
	}
	if row.TimestampMs > b.latestTsMs {
		b.latestTsMs = row.TimestampMs
	}
	b.sent += sent
	b.success += okCnt
	if okCnt > 0 {
		rtt := row.P95Ms
		if rtt <= 0 {
			rtt = row.MeanMs
		}
		if rtt > 0 && !math.IsNaN(rtt) && !math.IsInf(rtt, 0) {
			b.rttSum += rtt * float64(okCnt)
			b.rttWeight += okCnt
			if rtt > b.p95Max {
				b.p95Max = rtt
			}
		}
	}
}

func (b *probeBucket) toStat(prefix string) linkQualityStat {
	if b.sent <= 0 {
		return linkQualityStat{}
	}
	lossPct := float64(b.sent-b.success) * 100.0 / float64(b.sent)
	if lossPct < 0 {
		lossPct = 0
	}
	if b.success == 0 {
		return linkQualityStat{
			hasData:    true,
			rounds:     b.rounds,
			sent:       b.sent,
			success:    0,
			lossPct:    100,
			latestTsMs: b.latestTsMs,
			score:      1e9,
			note:       fmt.Sprintf("%s 100%%失败(%d轮/%d次)", prefix, b.rounds, b.sent),
		}
	}
	var rtt float64
	hasRTT := false
	if b.rttWeight > 0 {
		v := b.rttSum / float64(b.rttWeight)
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			rtt = v
			hasRTT = true
		}
	}
	if !hasRTT && b.p95Max > 0 {
		rtt = b.p95Max
		hasRTT = true
	}
	// 有成功但缺少有效 RTT 时，绝不伪装成 0ms，采用保守延迟估算并明确标注
	effectiveRTT := rtt
	rttDesc := fmt.Sprintf("%.0fms", rtt)
	if !hasRTT {
		effectiveRTT = 250.0
		rttDesc = "无RTT"
	}
	score := lossPct*50.0 + effectiveRTT
	return linkQualityStat{
		hasData:     true,
		rounds:      b.rounds,
		sent:        b.sent,
		success:     b.success,
		lossPct:     lossPct,
		rttMs:       rtt,
		hasValidRTT: hasRTT,
		latestTsMs:  b.latestTsMs,
		score:       score,
		note:        fmt.Sprintf("%s PLR %.1f%%/%s(%d轮)", prefix, lossPct, rttDesc, b.rounds),
	}
}

func (s *Scheduler) getPairQualitySnapshot(ctx context.Context, dialerID, listenID string, listenPort int, advHost string) pairQualitySnapshot {
	if s.metrics == nil || s.meta == nil || dialerID == "" || listenID == "" {
		return pairQualitySnapshot{}
	}
	cache := s.qualityCache
	if cache == nil {
		qCtx, cancel := context.WithTimeout(ctx, linkQualityQueryTimeout)
		defer cancel()
		return s.computePairQualitySnapshot(qCtx, dialerID, listenID, listenPort)
	}

	key := fmt.Sprintf("%s|%s|%s|%d", dialerID, listenID, advHost, listenPort)
	now := time.Now()

	cache.mu.Lock()
	if ent, ok := cache.entries[key]; ok && now.Sub(ent.fetchedAt) < linkQualityCacheTTL {
		cache.mu.Unlock()
		return ent
	}
	if fl, busy := cache.inflight[key]; busy {
		cache.mu.Unlock()
		select {
		case <-fl.done:
			return fl.snap
		case <-ctx.Done():
			return pairQualitySnapshot{queryErr: ctx.Err()}
		}
	}
	fl := &qualityFlight{done: make(chan struct{})}
	cache.inflight[key] = fl
	cache.mu.Unlock()

	// 强制独立短超时（5s）：严防监控库慢查或锁争用复用数小时的任务 ctx，阻塞文件传输启动
	qCtx, cancel := context.WithTimeout(ctx, linkQualityQueryTimeout)
	snap := s.computePairQualitySnapshot(qCtx, dialerID, listenID, listenPort)
	cancel()
	snap.fetchedAt = time.Now()
	fl.snap = snap

	cache.mu.Lock()
	delete(cache.inflight, key)
	// 查询失败不写入长效缓存，避免短暂错误污染后续重试
	if snap.queryErr == nil {
		if len(cache.entries) > 512 {
			cache.entries = make(map[string]pairQualitySnapshot)
		}
		cache.entries[key] = snap
	}
	close(fl.done)
	cache.mu.Unlock()
	return snap
}

func (s *Scheduler) computePairQualitySnapshot(ctx context.Context, dialerID, listenID string, listenPort int) pairQualitySnapshot {
	var snap pairQualitySnapshot

	// 仅利用 source_host_id 索引分别拉取 dialer 与 listen 两个源主机的目标，杜绝全表 JSON 扫描
	fwdTargets, err := s.meta.ListNetProbeTargets(dialerID)
	if err != nil {
		snap.queryErr = err
		return snap
	}
	revTargets, err := s.meta.ListNetProbeTargets(listenID)
	if err != nil {
		snap.queryErr = err
		return snap
	}

	fwdPortMatch := make(map[string]bool)
	var fwdIDs []string
	for _, t := range fwdTargets {
		if !t.Enabled || t.RouteMode == model.RouteRelay || t.RelayHostID != "" {
			continue
		}
		if t.TargetHostID == listenID {
			fwdIDs = append(fwdIDs, t.ID)
			if listenPort > 0 && t.TargetPort == listenPort {
				fwdPortMatch[t.ID] = true
			}
		}
	}
	var revIDs []string
	for _, t := range revTargets {
		if !t.Enabled || t.RouteMode == model.RouteRelay || t.RelayHostID != "" {
			continue
		}
		if t.TargetHostID == dialerID {
			revIDs = append(revIDs, t.ID)
		}
	}
	if len(fwdIDs) == 0 && len(revIDs) == 0 {
		return snap
	}

	nowMs := time.Now().UTC().UnixMilli()
	shortFromMs := nowMs - linkQualityShortWin.Milliseconds()
	longFromMs := nowMs - linkQualityLongWin.Milliseconds()

	// 正向：单次纯标量扫描 6h 窗口，同时在内存分桶 30m 与 6h（不读取 raw_blob / hist_json）
	if len(fwdIDs) > 0 {
		var (
			sPortTCP4, sPortTCP6 probeBucket
			sAnyTCP4, sAnyTCP6   probeBucket
			sICMP4, sICMP6       probeBucket
			lTCP4, lTCP6         probeBucket
			lICMP4, lICMP6       probeBucket
		)
		if qerr := s.metrics.QueryNetProbeLinkRows(ctx, dialerID, fwdIDs, longFromMs, nowMs, func(row storage.NetProbeLinkRow) {
			fam := strings.ToLower(strings.TrimSpace(row.Family))
			if fam == "" {
				fam = "ipv4"
			}
			isTransport := row.Protocol == model.ProbeTLS || row.Protocol == model.ProbeTCP
			inShort := row.TimestampMs >= shortFromMs
			matchPort := fwdPortMatch[row.TargetID]

			if fam == "ipv6" {
				if isTransport {
					lTCP6.add(row)
					if inShort {
						sAnyTCP6.add(row)
						if matchPort {
							sPortTCP6.add(row)
						}
					}
				} else {
					lICMP6.add(row)
					if inShort {
						sICMP6.add(row)
					}
				}
			} else {
				if isTransport {
					lTCP4.add(row)
					if inShort {
						sAnyTCP4.add(row)
						if matchPort {
							sPortTCP4.add(row)
						}
					}
				} else {
					lICMP4.add(row)
					if inShort {
						sICMP4.add(row)
					}
				}
			}
		}); qerr != nil {
			snap.queryErr = qerr
			return snap
		}
		snap.fwdShortTCPPort4 = sPortTCP4.toStat("近30m正向同端口TCP/TLS")
		snap.fwdShortTCPPort6 = sPortTCP6.toStat("近30m正向同端口TCP/TLS")
		snap.fwdShortTCPAny4 = sAnyTCP4.toStat("近30m正向TCP/TLS")
		snap.fwdShortTCPAny6 = sAnyTCP6.toStat("近30m正向TCP/TLS")
		snap.fwdShortICMP4 = sICMP4.toStat("近30m正向ICMP")
		snap.fwdShortICMP6 = sICMP6.toStat("近30m正向ICMP")
		snap.fwdLongTCP4 = lTCP4.toStat("近6h历史TCP/TLS")
		snap.fwdLongTCP6 = lTCP6.toStat("近6h历史TCP/TLS")
		snap.fwdLongICMP4 = lICMP4.toStat("近6h历史ICMP")
		snap.fwdLongICMP6 = lICMP6.toStat("近6h历史ICMP")
	}

	// 若正向短窗双栈已具备高置信传输样本，则完全免查反向，进一步减少 SQL
	if snap.fwdShortTCPPort4.isHighConfidence(nowMs) && snap.fwdShortTCPPort6.isHighConfidence(nowMs) {
		return snap
	}
	if snap.fwdShortTCPAny4.isHighConfidence(nowMs) && snap.fwdShortTCPAny6.isHighConfidence(nowMs) {
		return snap
	}

	if len(revIDs) > 0 {
		var rsTCP4, rsTCP6, rsICMP4, rsICMP6 probeBucket
		var rlTCP4, rlTCP6, rlICMP4, rlICMP6 probeBucket
		if qerr := s.metrics.QueryNetProbeLinkRows(ctx, listenID, revIDs, longFromMs, nowMs, func(row storage.NetProbeLinkRow) {
			fam := strings.ToLower(strings.TrimSpace(row.Family))
			if fam == "" {
				fam = "ipv4"
			}
			isTransport := row.Protocol == model.ProbeTLS || row.Protocol == model.ProbeTCP
			inShort := row.TimestampMs >= shortFromMs
			if fam == "ipv6" {
				if isTransport {
					rlTCP6.add(row)
					if inShort {
						rsTCP6.add(row)
					}
				} else {
					rlICMP6.add(row)
					if inShort {
						rsICMP6.add(row)
					}
				}
			} else {
				if isTransport {
					rlTCP4.add(row)
					if inShort {
						rsTCP4.add(row)
					}
				} else {
					rlICMP4.add(row)
					if inShort {
						rsICMP4.add(row)
					}
				}
			}
		}); qerr != nil {
			// 正向已成功时不因反向查询错误丢弃正向结果
			if !snap.fwdShortTCPAny4.hasData && !snap.fwdShortTCPAny6.hasData && !snap.fwdShortICMP4.hasData && !snap.fwdShortICMP6.hasData {
				snap.queryErr = qerr
			}
			return snap
		}
		if rsTCP4.sent > 0 {
			snap.revShort4 = rsTCP4.toStat("近30m反向TCP/TLS参考")
		} else {
			snap.revShort4 = rsICMP4.toStat("近30m反向ICMP参考")
		}
		if rsTCP6.sent > 0 {
			snap.revShort6 = rsTCP6.toStat("近30m反向TCP/TLS参考")
		} else {
			snap.revShort6 = rsICMP6.toStat("近30m反向ICMP参考")
		}
		if rlTCP4.sent > 0 {
			snap.revLong4 = rlTCP4.toStat("近6h反向TCP/TLS参考")
		} else {
			snap.revLong4 = rlICMP4.toStat("近6h反向ICMP参考")
		}
		if rlTCP6.sent > 0 {
			snap.revLong6 = rlTCP6.toStat("近6h反向TCP/TLS参考")
		} else {
			snap.revLong6 = rlICMP6.toStat("近6h反向ICMP参考")
		}
	}
	return snap
}

type qualityTier struct {
	q4         linkQualityStat
	q6         linkQualityStat
	tierLabel  string
	isDirect   bool // 是否为正向同向证据
	isHighConf bool // 是否满足高置信门槛
}

func pickComparableTier(snap pairQualitySnapshot, nowMs int64) (qualityTier, bool) {
	// 1. 最高等级：近 30m 正向同端口 TCP/TLS，双方均高置信
	if snap.fwdShortTCPPort4.isHighConfidence(nowMs) && snap.fwdShortTCPPort6.isHighConfidence(nowMs) {
		return qualityTier{q4: snap.fwdShortTCPPort4, q6: snap.fwdShortTCPPort6, tierLabel: "正向同端口TCP", isDirect: true, isHighConf: true}, true
	}
	// 2. 近 30m 正向任意端口 TCP/TLS，双方均高置信
	if snap.fwdShortTCPAny4.isHighConfidence(nowMs) && snap.fwdShortTCPAny6.isHighConfidence(nowMs) {
		return qualityTier{q4: snap.fwdShortTCPAny4, q6: snap.fwdShortTCPAny6, tierLabel: "正向TCP", isDirect: true, isHighConf: true}, true
	}
	// 3. 近 30m 正向同端口 TCP/TLS（至少一方高置信或双方均有样本）
	if snap.fwdShortTCPPort4.hasData || snap.fwdShortTCPPort6.hasData {
		hc := snap.fwdShortTCPPort4.isHighConfidence(nowMs) || snap.fwdShortTCPPort6.isHighConfidence(nowMs)
		return qualityTier{q4: snap.fwdShortTCPPort4, q6: snap.fwdShortTCPPort6, tierLabel: "正向同端口TCP", isDirect: true, isHighConf: hc}, true
	}
	// 4. 近 30m 正向 TCP/TLS
	if snap.fwdShortTCPAny4.hasData || snap.fwdShortTCPAny6.hasData {
		hc := snap.fwdShortTCPAny4.isHighConfidence(nowMs) || snap.fwdShortTCPAny6.isHighConfidence(nowMs)
		return qualityTier{q4: snap.fwdShortTCPAny4, q6: snap.fwdShortTCPAny6, tierLabel: "正向TCP", isDirect: true, isHighConf: hc}, true
	}
	// 5. 近 30m 正向 ICMP（同向同协议对比）
	if snap.fwdShortICMP4.hasData || snap.fwdShortICMP6.hasData {
		return qualityTier{q4: snap.fwdShortICMP4, q6: snap.fwdShortICMP6, tierLabel: "正向ICMP参考", isDirect: true, isHighConf: false}, true
	}
	// 6. 近 6h 正向历史 TCP/TLS
	if snap.fwdLongTCP4.hasData || snap.fwdLongTCP6.hasData {
		return qualityTier{q4: snap.fwdLongTCP4, q6: snap.fwdLongTCP6, tierLabel: "历史TCP参考", isDirect: true, isHighConf: false}, true
	}
	// 7. 近 30m 反向镜像参考（仅佐证）
	if snap.revShort4.hasData || snap.revShort6.hasData {
		return qualityTier{q4: snap.revShort4, q6: snap.revShort6, tierLabel: "反向参考", isDirect: false, isHighConf: false}, true
	}
	// 8. 近 6h 正向 ICMP 或反向历史（低置信参考）
	if snap.fwdLongICMP4.hasData || snap.fwdLongICMP6.hasData {
		return qualityTier{q4: snap.fwdLongICMP4, q6: snap.fwdLongICMP6, tierLabel: "历史ICMP参考", isDirect: true, isHighConf: false}, true
	}
	if snap.revLong4.hasData || snap.revLong6.hasData {
		return qualityTier{q4: snap.revLong4, q6: snap.revLong6, tierLabel: "历史反向参考", isDirect: false, isHighConf: false}, true
	}
	return qualityTier{}, false
}

// SelectTransferLink 根据策略（auto/ipv4/ipv6）、双端能力与同质监控证据选出最佳连接端点（调度器与诊断共用）。
func (s *Scheduler) SelectTransferLink(ctx context.Context, dialerHost, listenHost model.Host, rawPolicy model.TransferIPFamily, opts ...LinkSelectOptions) (TransferLinkDecision, error) {
	policy, ok := model.NormalizeTransferIPFamily(model.TransferIPFamily(strings.ToLower(strings.TrimSpace(string(rawPolicy)))))
	if !ok {
		return TransferLinkDecision{}, fmt.Errorf("无效的链路协议策略 %q（仅支持 auto / ipv4 / ipv6）", rawPolicy)
	}
	ep, err := s.ResolveTransferEndpoints(ctx, dialerHost, listenHost)
	if err != nil {
		return TransferLinkDecision{}, err
	}

	// 手动固定协议族：严格锁定，跳过质量库查询，永不跨族切换
	switch policy {
	case model.TransferIPv4:
		if ep.v4.addr == "" {
			return TransferLinkDecision{}, fmt.Errorf("%s -> %s 已固定使用 IPv4，但目标无可用 IPv4 入站端点或源端不支持 IPv4", dialerHost.Name, listenHost.Name)
		}
		return TransferLinkDecision{Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source, Reason: "手动固定 IPv4"}, nil
	case model.TransferIPv6:
		if ep.v6.addr == "" {
			return TransferLinkDecision{}, fmt.Errorf("%s -> %s 已固定使用 IPv6，但目标无可用 IPv6 入站端点或源端无公网 IPv6", dialerHost.Name, listenHost.Name)
		}
		return TransferLinkDecision{Addr: ep.v6.addr, Family: model.TransferIPv6, Policy: policy, Source: ep.v6.source, Reason: "手动固定 IPv6"}, nil
	}

	// Auto 智能模式：处理重试规避（仅当存在其他合格备选时才避开已失败协议族）
	var avoid map[model.TransferIPFamily]bool
	if len(opts) > 0 {
		avoid = opts[0].AvoidFamilies
	}
	hasV4 := ep.v4.addr != ""
	hasV6 := ep.v6.addr != ""

	if !hasV4 && !hasV6 {
		if ep.dialerDNS != "" {
			return TransferLinkDecision{
				Addr:   ep.dialerDNS,
				Family: model.TransferIPAuto,
				Policy: policy,
				Source: "dialer_dns",
				Reason: "由拨号端解析域名(族未知)",
			}, nil
		}
		return TransferLinkDecision{}, fmt.Errorf("%s -> %s 无可用接入端点", dialerHost.Name, listenHost.Name)
	}
	if hasV4 && !hasV6 {
		return TransferLinkDecision{Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source, Reason: "仅 IPv4 可达"}, nil
	}
	if hasV6 && !hasV4 {
		return TransferLinkDecision{Addr: ep.v6.addr, Family: model.TransferIPv6, Policy: policy, Source: ep.v6.source, Reason: "仅 IPv6 可达"}, nil
	}

	// 双栈均可达：若重试已证实某一栈拨号失败，优先切换至另一合格备选栈
	if avoid != nil {
		if avoid[model.TransferIPv4] && !avoid[model.TransferIPv6] {
			return TransferLinkDecision{
				Addr: ep.v6.addr, Family: model.TransferIPv6, Policy: policy, Source: ep.v6.source,
				Reason: "重试换栈避开失败 IPv4", HasAlternate: false,
			}, nil
		}
		if avoid[model.TransferIPv6] && !avoid[model.TransferIPv4] {
			return TransferLinkDecision{
				Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source,
				Reason: "重试换栈避开失败 IPv6", HasAlternate: false,
			}, nil
		}
	}

	// 双栈均可达且未被规避：拉取同质监控质量快照（带 20s 缓存与并发合并）
	snap := s.getPairQualitySnapshot(ctx, dialerHost.ID, listenHost.ID, ep.listenPort, ep.advHost)
	if snap.queryErr != nil {
		return TransferLinkDecision{
			Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source,
			Reason: "监控库查询降级·默认v4", HasAlternate: true, AltFamily: model.TransferIPv6,
		}, nil
	}

	nowMs := time.Now().UTC().UnixMilli()
	tier, hasTier := pickComparableTier(snap, nowMs)
	if !hasTier {
		return TransferLinkDecision{
			Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source,
			Reason: "双栈可达·暂无探测样本默认v4", HasAlternate: true, AltFamily: model.TransferIPv6,
		}, nil
	}

	q4, q6 := tier.q4, tier.q6
	switch {
	case q4.hasData && q6.hasData:
		// 两栈均 100% 探测失败：诚实标注降级，不伪装成某栈“更优”
		if q4.success == 0 && q6.success == 0 {
			return TransferLinkDecision{
				Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source,
				Reason: fmt.Sprintf("双栈探测均异常(%s)·降级尝试v4", tier.tierLabel), HasAlternate: true, AltFamily: model.TransferIPv6,
			}, nil
		}
		if q6.score+linkScoreTieMargin < q4.score || (q4.lossPct >= 1.0 && q6.score < q4.score) {
			return TransferLinkDecision{
				Addr: ep.v6.addr, Family: model.TransferIPv6, Policy: policy, Source: ep.v6.source,
				Reason: fmt.Sprintf("%s 优于 v4(%s)", q6.note, q4.note), HasAlternate: true, AltFamily: model.TransferIPv4,
			}, nil
		}
		return TransferLinkDecision{
			Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source,
			Reason: fmt.Sprintf("%s 优于 v6(%s)", q4.note, q6.note), HasAlternate: true, AltFamily: model.TransferIPv6,
		}, nil

	case q6.hasData && !q4.hasData:
		if q6.lossPct >= linkDegradedLossPct || q6.success == 0 {
			return TransferLinkDecision{
				Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source,
				Reason: fmt.Sprintf("v6已知降级(%s)·切备选v4", q6.note), HasAlternate: true, AltFamily: model.TransferIPv6,
			}, nil
		}
		if tier.isDirect && q6.success > 0 {
			state := "已验证健康"
			if q6.lossPct >= 5.0 {
				state = "已验证可用"
			}
			return TransferLinkDecision{
				Addr: ep.v6.addr, Family: model.TransferIPv6, Policy: policy, Source: ep.v6.source,
				Reason: fmt.Sprintf("v6%s(%s)·v4未知", state, q6.note), HasAlternate: true, AltFamily: model.TransferIPv4,
			}, nil
		}
		return TransferLinkDecision{
			Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source,
			Reason: fmt.Sprintf("正向证据不足(%s)·默认v4", q6.note), HasAlternate: true, AltFamily: model.TransferIPv6,
		}, nil

	case q4.hasData && !q6.hasData:
		if q4.lossPct >= linkDegradedLossPct || q4.success == 0 {
			return TransferLinkDecision{
				Addr: ep.v6.addr, Family: model.TransferIPv6, Policy: policy, Source: ep.v6.source,
				Reason: fmt.Sprintf("v4已知降级(%s)·切备选v6", q4.note), HasAlternate: true, AltFamily: model.TransferIPv4,
			}, nil
		}
		state := "已验证健康"
		if q4.lossPct >= 5.0 {
			state = "已验证可用"
		}
		return TransferLinkDecision{
			Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source,
			Reason: fmt.Sprintf("v4%s(%s)·v6未知", state, q4.note), HasAlternate: true, AltFamily: model.TransferIPv6,
		}, nil

	default:
		return TransferLinkDecision{
			Addr: ep.v4.addr, Family: model.TransferIPv4, Policy: policy, Source: ep.v4.source,
			Reason: "双栈可达·证据不足默认v4", HasAlternate: true, AltFamily: model.TransferIPv6,
		}, nil
	}
}

// EstimatePairRTTMs 复用 20s 同质监控质量缓存，估算两节点在指定协议族下的近期参考往返延迟（毫秒）。
func (s *Scheduler) EstimatePairRTTMs(ctx context.Context, hostA, hostB model.Host, preferredFamily model.TransferIPFamily) (float64, bool) {
	if s == nil || s.metrics == nil || hostA.ID == "" || hostB.ID == "" {
		return 0, false
	}
	dialer, listener := hostA, hostB
	if !listener.Inbound.Enabled && dialer.Inbound.Enabled {
		dialer, listener = hostB, hostA
	}
	listenPort := listener.Inbound.AdvertisePort
	if listenPort <= 0 {
		listenPort = listener.Inbound.ListenPort
	}
	advHost := strings.TrimSpace(listener.Inbound.AdvertiseHost)
	if advHost == "" {
		advHost = strings.TrimSpace(listener.Address)
	}
	snap := s.getPairQualitySnapshot(ctx, dialer.ID, listener.ID, listenPort, advHost)
	if snap.queryErr != nil {
		return 0, false
	}
	tier, ok := pickComparableTier(snap, time.Now().UTC().UnixMilli())
	if !ok {
		return 0, false
	}
	q4, q6 := tier.q4, tier.q6
	v4OK := q4.hasData && q4.hasValidRTT && q4.rttMs > 0 && q4.success > 0
	v6OK := q6.hasData && q6.hasValidRTT && q6.rttMs > 0 && q6.success > 0

	var chosen float64
	switch preferredFamily {
	case model.TransferIPv4:
		if v4OK {
			chosen = q4.rttMs
		}
	case model.TransferIPv6:
		if v6OK {
			chosen = q6.rttMs
		}
	default:
		switch {
		case v4OK && v6OK:
			if q6.score+linkScoreTieMargin < q4.score || (q4.lossPct >= 1.0 && q6.score < q4.score) {
				chosen = q6.rttMs
			} else {
				chosen = q4.rttMs
			}
		case v4OK:
			chosen = q4.rttMs
		case v6OK:
			chosen = q6.rttMs
		}
	}
	if chosen <= 0 {
		return 0, false
	}
	return math.Round(chosen*100) / 100, true
}
