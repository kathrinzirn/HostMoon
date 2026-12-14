package domain

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hostmoon/pkg/model"
)

// MeshSyncReport 描述全网节点无向去重两两互测（Undirected Full Mesh）同步结果。
type MeshSyncReport struct {
	BudgetSkipped    int `json:"budget_skipped"`
	SourceCount      int `json:"source_count"`
	DestinationCount int `json:"destination_count"`
	Added            int `json:"added"`
	Updated          int `json:"updated"`
	Removed          int `json:"removed"`
	Skipped          int `json:"skipped"`
}

// inboundFamilyProbe 表示单个公网入站节点的三态探活结果：
// Families 列出已证实可用的协议族；Unknown 为 true 表示遭遇 DNS/TCP 子超时或临时解析错误（本轮未知，严禁误删已有目标，G6）。
type inboundFamilyProbe struct {
	Families []string
	Unknown  bool
}

// meshLookupFamilies 允许旧测试替换 DNS/端口可达性检测；生产默认走三态探活 defaultLookupHostFamiliesDetailed。
var meshLookupFamilies = defaultLookupHostFamilies
var meshLookupFamiliesDetailed func(ctx context.Context, host string, port int) inboundFamilyProbe

// 同宿主机 Hairpin NAT 回环探活依赖。
var (
	meshLocalInterfaceAddrs = defaultLocalInterfaceAddrs
	meshResolveIPFunc       = func(ctx context.Context, network, host string) ([]net.IP, error) {
		return net.DefaultResolver.LookupIP(ctx, network, host)
	}
	meshDialTCPFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := net.Dialer{Timeout: 2500 * time.Millisecond}
		return d.DialContext(ctx, network, addr)
	}
)

type detailedFamilyProbe struct {
	v4OK     bool
	v6OK     bool
	v4Unk    bool
	v6Unk    bool
	hasDNSv4 bool
	hasDNSv6 bool
}

func (d detailedFamilyProbe) toInboundProbe(port int) inboundFamilyProbe {
	out := make([]string, 0, 2)
	if d.v4OK {
		out = append(out, "ipv4")
	}
	if d.v6OK {
		out = append(out, "ipv6")
	}
	unk := (d.v4Unk && !d.v4OK) || (d.v6Unk && !d.v6OK)
	if len(out) == 0 && port <= 0 && !d.hasDNSv4 && !d.hasDNSv6 && !unk {
		return inboundFamilyProbe{Families: []string{"ipv4"}}
	}
	return inboundFamilyProbe{Families: out, Unknown: unk}
}

func defaultLocalInterfaceAddrs() ([]netip.Addr, error) {
	ifAddrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(ifAddrs))
	for _, a := range ifAddrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil {
			continue
		}
		addr, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		if !addr.IsValid() || addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
			continue
		}
		out = append(out, addr)
	}
	return out, nil
}

func parseHostCapabilityIP(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	if idx := strings.IndexByte(s, '/'); idx > 0 {
		s = s[:idx]
	}
	s = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	if idx := strings.IndexByte(s, '%'); idx > 0 {
		s = s[:idx]
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return netip.Addr{}, false
	}
	return addr, true
}

// isHostCoLocatedWithServer 判断目标节点是否与控制面运行在同一台宿主机上（比对非回环本地网卡 IP 交集），
// 用于识别 Oracle Cloud 等云主机同机公网 Hairpin NAT 超时场景。
func isHostCoLocatedWithServer(h model.Host) bool {
	if len(h.Capabilities.IPv4Addrs) == 0 && len(h.Capabilities.IPv6Addrs) == 0 {
		return false
	}
	localAddrs, err := meshLocalInterfaceAddrs()
	if err != nil || len(localAddrs) == 0 {
		return false
	}
	localSet := make(map[netip.Addr]struct{}, len(localAddrs))
	for _, a := range localAddrs {
		a = a.Unmap()
		if a.IsValid() && !a.IsLoopback() && !a.IsUnspecified() && !a.IsLinkLocalUnicast() && !a.IsLinkLocalMulticast() {
			localSet[a] = struct{}{}
		}
	}
	if len(localSet) == 0 {
		return false
	}
	for _, raw := range h.Capabilities.IPv4Addrs {
		if a, ok := parseHostCapabilityIP(raw); ok {
			if _, hit := localSet[a]; hit {
				return true
			}
		}
	}
	for _, raw := range h.Capabilities.IPv6Addrs {
		if a, ok := parseHostCapabilityIP(raw); ok {
			if _, hit := localSet[a]; hit {
				return true
			}
		}
	}
	return false
}

// loopbackTargetForFamily 检查节点 ActualListen 是否允许指定协议族，并返回同宿主机本机回环/本机绑定探测端点。
func loopbackTargetForFamily(actualListen string, family string, fallbackPort int) (string, bool) {
	port := fallbackPort
	bindHost := ""
	al := strings.TrimSpace(actualListen)
	if al != "" {
		if h, pStr, err := net.SplitHostPort(al); err == nil {
			bindHost = strings.TrimSpace(h)
			if p, perr := strconv.Atoi(pStr); perr == nil && p > 0 && p <= 65535 {
				port = p
			}
		} else {
			bindHost = strings.TrimPrefix(strings.TrimSuffix(al, "]"), "[")
		}
	}
	if port <= 0 || port > 65535 {
		return "", false
	}
	// 空、双栈通配 "::" 或 "*"：同时允许 IPv4 与 IPv6，分别走 127.0.0.1 / [::1]
	if bindHost == "" || bindHost == "::" || bindHost == "*" {
		if family == "ipv4" {
			return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), true
		}
		if family == "ipv6" {
			return net.JoinHostPort("::1", strconv.Itoa(port)), true
		}
		return "", false
	}
	if bindHost == "0.0.0.0" {
		if family == "ipv4" {
			return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), true
		}
		return "", false
	}
	addr, err := netip.ParseAddr(bindHost)
	if err != nil {
		return "", false
	}
	addr = addr.Unmap()
	if addr.Is4() {
		if family != "ipv4" {
			return "", false
		}
		return net.JoinHostPort(addr.String(), strconv.Itoa(port)), true
	}
	if family != "ipv6" {
		return "", false
	}
	return net.JoinHostPort(addr.String(), strconv.Itoa(port)), true
}

// runMeshFamilyProbeForHost 执行三态公网协议族探活，并在目标节点与控制面同宿主机遭遇 Hairpin NAT 超时时，
// 结合 ActualListen 协议族约束自动回退到本机回环（127.0.0.1 / ::1）探活，避免同机节点被误判为 probeUnknown 而跳过建靶。
func runMeshFamilyProbeForHost(ctx context.Context, h model.Host, host string, port int) inboundFamilyProbe {
	if meshLookupFamiliesDetailed != nil {
		return meshLookupFamiliesDetailed(ctx, host, port)
	}
	if reflect.ValueOf(meshLookupFamilies).Pointer() != reflect.ValueOf(defaultLookupHostFamilies).Pointer() {
		return inboundFamilyProbe{Families: meshLookupFamilies(ctx, host, port), Unknown: false}
	}
	d := probeHostFamiliesDetailed(ctx, host, port)
	if (d.v4Unk || d.v6Unk) && isHostCoLocatedWithServer(h) {
		localPort := h.Inbound.ListenPort
		if localPort <= 0 {
			localPort = port
		}
		probeLoopback := func(netName, addr string) bool {
			pctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			defer cancel()
			conn, err := meshDialTCPFunc(pctx, netName, addr)
			if err == nil {
				_ = conn.Close()
				return true
			}
			return false
		}
		if d.hasDNSv4 && d.v4Unk && !d.v4OK {
			if addr, ok := loopbackTargetForFamily(h.ActualListen, "ipv4", localPort); ok && probeLoopback("tcp4", addr) {
				d.v4OK = true
				d.v4Unk = false
			}
		}
		if d.hasDNSv6 && d.v6Unk && !d.v6OK {
			if addr, ok := loopbackTargetForFamily(h.ActualListen, "ipv6", localPort); ok && probeLoopback("tcp6", addr) {
				d.v6OK = true
				d.v6Unk = false
			}
		}
	}
	return d.toInboundProbe(port)
}

func isTransientProbeErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && (dnsErr.IsTimeout || dnsErr.IsTemporary) {
		return true
	}
	return false
}

func defaultLookupHostFamilies(ctx context.Context, host string, port int) []string {
	return defaultLookupHostFamiliesDetailed(ctx, host, port).Families
}

func defaultLookupHostFamiliesDetailed(ctx context.Context, host string, port int) inboundFamilyProbe {
	return probeHostFamiliesDetailed(ctx, host, port).toInboundProbe(port)
}

func probeHostFamiliesDetailed(ctx context.Context, host string, port int) detailedFamilyProbe {
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	if h == "" {
		return detailedFamilyProbe{}
	}

	probeFamily := func(netName, ipStr string) (ok bool, unknown bool) {
		if port <= 0 {
			return true, false
		}
		pctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		defer cancel()
		conn, err := meshDialTCPFunc(pctx, netName, net.JoinHostPort(ipStr, strconv.Itoa(port)))
		if err == nil {
			_ = conn.Close()
			return true, false
		}
		// 若主控自身缺少该协议族路由（如仅 IPv4 控制面），保守回退到 DNS 判定，不误杀远端可用协议族
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "network is unreachable") ||
			strings.Contains(msg, "no route to host") ||
			strings.Contains(msg, "cannot assign requested address") {
			return true, false
		}
		// 子超时/取消标记为本轮未知，绝不误判为永久不可用并删目标（G6）
		if isTransientProbeErr(err) || pctx.Err() != nil {
			return false, true
		}
		return false, false
	}

	if ip := net.ParseIP(h); ip != nil {
		if ip.To4() != nil {
			ok, unk := probeFamily("tcp4", ip.String())
			return detailedFamilyProbe{v4OK: ok, v4Unk: unk, hasDNSv4: true}
		}
		ok, unk := probeFamily("tcp6", ip.String())
		return detailedFamilyProbe{v6OK: ok, v6Unk: unk, hasDNSv6: true}
	}

	var (
		wg sync.WaitGroup
		d  detailedFamilyProbe
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		c4, cancel4 := context.WithTimeout(ctx, 4*time.Second)
		defer cancel4()
		ips, err := meshResolveIPFunc(c4, "ip4", h)
		if err != nil {
			if isTransientProbeErr(err) || c4.Err() != nil {
				d.v4Unk = true
			}
			return
		}
		if len(ips) > 0 {
			d.hasDNSv4 = true
			d.v4OK, d.v4Unk = probeFamily("tcp4", ips[0].String())
		}
	}()
	go func() {
		defer wg.Done()
		c6, cancel6 := context.WithTimeout(ctx, 4*time.Second)
		defer cancel6()
		ips, err := meshResolveIPFunc(c6, "ip6", h)
		if err != nil {
			if isTransientProbeErr(err) || c6.Err() != nil {
				d.v6Unk = true
			}
			return
		}
		if len(ips) > 0 {
			d.hasDNSv6 = true
			d.v6OK, d.v6Unk = probeFamily("tcp6", ips[0].String())
		}
	}()
	wg.Wait()
	return d
}

// isMeshManagedTarget 判定受自动节点互测 Mesh 管辖的直连目标：
// 1. 明确带有 category="mesh" 或 id 前缀 "mesh_" 的直连节点互测目标；
// 2. 历史旧版自动互测遗留的 category="global" 直连节点互测 TLS 目标（纳入无向去重并归口为 mesh，根治重复建双份 TLS）。
// 严禁触碰管理员手工创建的 category="custom"/"" 直连目标（G6）。
func isMeshManagedTarget(t model.NetProbeTarget) bool {
	if t.TargetHostID == "" || t.RouteMode == model.RouteRelay || t.RelayHostID != "" {
		return false
	}
	cat := strings.ToLower(strings.TrimSpace(t.Category))
	if cat == "mesh" || strings.HasPrefix(t.ID, "mesh_") {
		return true
	}
	if cat == "global" && t.Protocol == model.ProbeTLS {
		return true
	}
	return false
}

// isCanonicalMeshCategory 判断该目标是否已归口为标准 "mesh" 分类，用于在去重时优先保留规范记录而非历史 "global" 副本。
func isCanonicalMeshCategory(t model.NetProbeTarget) bool {
	return strings.EqualFold(strings.TrimSpace(t.Category), "mesh") || strings.HasPrefix(t.ID, "mesh_")
}

// detectSourceIPv4Capable 判定源节点是否具备 IPv4 出站能力；仅在明确上报纯 IPv6-only（无 IPv4 网卡且入站无 IPv4）时返回 false。
func detectSourceIPv4Capable(h model.Host, inboundHasV4 bool) bool {
	if inboundHasV4 {
		return true
	}
	if h.Capabilities.OS != "" && !h.Capabilities.HasIPv4 && len(h.Capabilities.IPv4Addrs) == 0 &&
		(h.Capabilities.HasIPv6 || len(h.Capabilities.IPv6Addrs) > 0) {
		return false
	}
	return true
}

// WaitMeshSync 等待当前正在执行的异步互测同步 goroutine 完成（用于优雅关闭）。
func (s *Service) WaitMeshSync() {
	s.configSyncWg.Wait()
}

// detectSourceIPv6Capable 结合 Agent 上报的本机网卡能力、近 6 小时真实探测样本与节点自身入站双栈探测结果，
// 判定该源节点是否具备公网 IPv6 出站能力，避免纯 IPv4 节点（如未开 IPv6 带宽的云机或纯 IPv4 NAT 机）生成 100% 丢包死靶。
func (s *Service) detectSourceIPv6Capable(h model.Host, inboundChecked bool, inboundHasV6 bool) bool {
	// 1. Agent 已上线且明确上报本机无 IPv6 网卡，直接判定不支持 IPv6 出站
	if h.Capabilities.OS != "" && !h.Capabilities.HasIPv6 {
		return false
	}
	if s.Metrics != nil {
		nowMs := time.Now().UTC().UnixMilli()
		samples, err := s.Metrics.QueryNetProbeSeries(h.ID, "", "", "ipv6", "", nowMs-6*3600*1000, nowMs, 500)
		if err == nil && len(samples) > 0 {
			seenV6Targets := make(map[string]struct{})
			anyV6Success := false
			for _, sm := range samples {
				if !strings.EqualFold(sm.Family, "ipv6") {
					continue
				}
				seenV6Targets[sm.TargetID] = struct{}{}
				if sm.SuccessCount > 0 {
					anyV6Success = true
					break
				}
			}
			if anyV6Success {
				return true
			}
			// 至少观测到 2 个不同 IPv6 目标且 0 成功，说明该源节点明确没有可用 IPv6 出口
			if len(seenV6Targets) >= 2 {
				return false
			}
		}
	}
	// 无足够样本时：若节点自身开了公网入站且实测不含 IPv6（纯 IPv4 机），默认不建 IPv6 互测；
	// 其余节点（双栈入站或无入站 NAT 新节点）默认开启双栈。
	if inboundChecked && !inboundHasV6 {
		return false
	}
	return true
}

// SyncMeshProbeTargets 为全网节点自动建立无向去重两两互测（Agent TLS + 可选 TCPing，按目标与源的实际双栈能力生成）：
// 1. 任意一对节点 {A, B} 仅保留单一方向的探测（测了 A->B 就不测 B->A），节省 50% 探测与存储开销；
// 2. 历史同时存在 A->B 与 B->A 的重复目标、或目标关闭入站/失效协议族的死靶会自动清理；
// 3. 若仅一端具备公网入站，则自动选择 无入站端 -> 入站端 作为唯一方向；
// 4. 同步刷新所有互测目标的最新规范名称、地址与端口并热推送至受影响 Agent。
func (s *Service) SyncMeshProbeTargets(ctx context.Context, caller Caller, includeTCP bool) (*MeshSyncReport, error) {
	return s.SyncMesh(ctx, caller, MeshSyncOptions{IncludeTCP: includeTCP})
}

func (s *Service) SyncMesh(ctx context.Context, caller Caller, options MeshSyncOptions) (*MeshSyncReport, error) {
	if err := s.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
		return nil, err
	}

	// 锁外拉取节点快照并执行限并发 DNS/TCP 入站探活与 IPv6 出站检测，避免长时间阻塞 meshSyncMu。
	snapHosts, err := s.Meta.ListHosts()
	if err != nil {
		return nil, err
	}
	sort.Slice(snapHosts, func(i, j int) bool { return snapHosts[i].ID < snapHosts[j].ID })

	if _, err := options.policy(snapHosts); err != nil {
		return nil, err
	}
	resolveSyncInbound := func(h model.Host) (string, int) {
		if !h.Inbound.Enabled {
			return "", 0
		}
		advHost := strings.TrimSpace(h.Inbound.AdvertiseHost)
		if advHost == "" {
			advHost = strings.TrimSpace(h.Address)
		}
		advPort := h.Inbound.AdvertisePort
		if advPort <= 0 {
			advPort = h.Inbound.ListenPort
		}
		if advHost == "" || advPort <= 0 {
			return "", 0
		}
		return advHost, advPort
	}

	type inboundProbeJob struct {
		hostObj model.Host
		advHost string
		advPort int
	}
	type inboundProbeRes struct {
		hostID  string
		advHost string
		advPort int
		fams    []string
		unknown bool
	}
	inboundJobs := make([]inboundProbeJob, 0, len(snapHosts))
	for _, h := range snapHosts {
		if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired {
			continue
		}
		if ah, ap := resolveSyncInbound(h); ah != "" && ap > 0 {
			inboundJobs = append(inboundJobs, inboundProbeJob{hostObj: h, advHost: ah, advPort: ap})
		}
	}
	probeOut := make([]inboundProbeRes, len(inboundJobs))
	runBounded(len(inboundJobs), 16, func(i int) {
		job := inboundJobs[i]
		pr := runMeshFamilyProbeForHost(ctx, job.hostObj, job.advHost, job.advPort)
		probeOut[i] = inboundProbeRes{
			hostID:  job.hostObj.ID,
			advHost: job.advHost,
			advPort: job.advPort,
			fams:    pr.Families,
			unknown: pr.Unknown,
		}
	})

	// 若在并发探活期间上下文已取消/超时，中止提交以防因不完整探测结果误删有效拓扑（P1-12）
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("mesh sync aborted before commit: %w", err)
	}

	inboundResults := make(map[string]inboundProbeRes, len(probeOut))
	for _, res := range probeOut {
		inboundResults[res.hostID] = res
	}

	type srcV6Job struct {
		host           model.Host
		inboundChecked bool
		inboundHasV6   bool
	}
	v6Jobs := make([]srcV6Job, 0, len(snapHosts))
	for _, h := range snapHosts {
		if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired || !h.Modules.NetProbe {
			continue
		}
		inbRes, inbChecked := inboundResults[h.ID]
		v6Jobs = append(v6Jobs, srcV6Job{
			host:           h,
			inboundChecked: inbChecked && len(inbRes.fams) > 0 && !inbRes.unknown,
			inboundHasV6:   containsString(inbRes.fams, "ipv6"),
		})
	}
	v6Out := make([]bool, len(v6Jobs))
	runBounded(len(v6Jobs), 16, func(i int) {
		job := v6Jobs[i]
		v6Out[i] = s.detectSourceIPv6Capable(job.host, job.inboundChecked, job.inboundHasV6)
	})
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("mesh sync aborted before commit: %w", err)
	}
	srcV6Results := make(map[string]bool, len(v6Jobs))
	for i, job := range v6Jobs {
		srcV6Results[job.host.ID] = v6Out[i]
	}

	// 仅在配置比对与落库阶段持有 meshSyncMu，并重新加载最新节点与目标视图保证幂等与并发安全。
	s.meshSyncMu.Lock()
	defer s.meshSyncMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("mesh sync aborted before commit: %w", err)
	}

	hosts, err := s.Meta.ListHosts()
	if err != nil {
		return nil, err
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].ID < hosts[j].ID })

	policy, err := options.policy(hosts)
	if err != nil {
		return nil, err
	}
	type hostCaps struct {
		host         model.Host
		canSrc       bool
		canDst       bool
		probeUnknown bool // 本轮单节点入站探活遭遇子超时/临时解析失败，严禁据此删除已有目标（G6）
		advHost      string
		advPort      int
		families     []string // 入站公网实际可达协议族
		srcFamilies  []string // 出站可用协议族
	}
	capMap := make(map[string]*hostCaps, len(hosts))
	var agents []*hostCaps
	srcCnt := 0
	dstCnt := 0

	for _, h := range hosts {
		if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired {
			continue
		}
		hc := &hostCaps{
			host:   h,
			canSrc: h.Modules.NetProbe,
		}
		ah, ap := resolveSyncInbound(h)
		inbRes, inbExists := inboundResults[h.ID]
		inbChecked := ah != "" && ap > 0 && inbExists && inbRes.advHost == ah && inbRes.advPort == ap
		if ah != "" && ap > 0 {
			if inbChecked {
				hc.probeUnknown = inbRes.unknown
				if len(inbRes.fams) > 0 {
					hc.canDst = true
					hc.advHost = inbRes.advHost
					hc.advPort = inbRes.advPort
					hc.families = inbRes.fams
				}
			} else {
				// 锁外探活期间新启用入站或变更了宣告地址：保守标记 unknown，避免误删既有目标
				hc.probeUnknown = true
			}
		}
		if hc.canSrc {
			if detectSourceIPv4Capable(h, inbChecked && containsString(inbRes.fams, "ipv4")) {
				hc.srcFamilies = append(hc.srcFamilies, "ipv4")
			}
			v6Cap, hasV6 := srcV6Results[h.ID]
			if hasV6 {
				if h.Capabilities.OS != "" && !h.Capabilities.HasIPv6 {
					v6Cap = false
				}
			} else {
				// 探活期间新加入的源节点仅做无 IO 保守推导
				v6Cap = !(h.Capabilities.OS != "" && !h.Capabilities.HasIPv6) &&
					!(inbChecked && len(inbRes.fams) > 0 && !inbRes.unknown && !containsString(inbRes.fams, "ipv6"))
			}
			if v6Cap {
				hc.srcFamilies = append(hc.srcFamilies, "ipv6")
			}
			srcCnt++
		}
		if hc.canDst {
			dstCnt++
		}
		if hc.canSrc || hc.canDst || hc.probeUnknown {
			capMap[h.ID] = hc
		}
		if hc.canSrc || hc.canDst {
			agents = append(agents, hc)
		}
	}

	allTargets, err := s.Meta.ListNetProbeTargets("")
	if err != nil {
		return nil, err
	}

	// 索引现有带明确 Mesh 所有权的直连节点间探测目标：不触碰管理员手工创建的非 Mesh 目标（G6）
	type dirKey struct {
		src, dst, proto, fam string
	}
	type pairKey struct {
		a, b, proto, fam string
	}
	existingByDir := make(map[dirKey]model.NetProbeTarget)
	manualUndirected := make(map[pairKey]struct{})
	changedHosts := make(map[string]struct{})
	defer func() {
		if len(changedHosts) > 0 {
			s.InvalidatePublicCache()
			for hid := range changedHosts {
				s.invalidateHostBaselineCache(hid)
			}
		}
		for hid := range changedHosts {
			s.pushHostConfigAsync(hid)
		}
	}()
	rep := &MeshSyncReport{
		SourceCount:      srcCnt,
		DestinationCount: dstCnt,
	}

	// Count manual direct work against the same source budget. Existing owned targets
	// retain their direction. Explicit reconciliation prefers older records.
	load := make(map[string]int)
	for _, t := range allTargets {
		if t.Enabled && t.RouteMode != model.RouteRelay && !isMeshManagedTarget(t) {
			load[t.SourceHostID]++
		}
	}
	for _, t := range allTargets {
		fam := t.AddressFamily
		if fam == "" {
			fam = "ipv4"
		}
		if !isMeshManagedTarget(t) {
			// 记录管理员手工创建的直连节点互测（只读，绝不删改，但防止 Mesh 再给同节点对建第二条重复目标）
			if t.TargetHostID != "" && t.RouteMode != model.RouteRelay && t.RelayHostID == "" {
				pa, pb := model.CanonicalHostPair(t.SourceHostID, t.TargetHostID)
				manualUndirected[pairKey{a: pa, b: pb, proto: string(t.Protocol), fam: fam}] = struct{}{}
			}
			continue
		}
		k := dirKey{src: t.SourceHostID, dst: t.TargetHostID, proto: string(t.Protocol), fam: fam}
		if prev, dup := existingByDir[k]; dup {
			// 同方向同协议同协议族历史重复记录直接清理；若其一为规范 mesh 分类而另一为历史 global，优先保留规范 mesh
			delTarget := t
			if !isCanonicalMeshCategory(prev) && isCanonicalMeshCategory(t) {
				delTarget = prev
				if t.Enabled && !prev.Enabled {
					load[t.SourceHostID]++
				} else if !t.Enabled && prev.Enabled {
					load[t.SourceHostID]--
				}
				existingByDir[k] = t
			}
			if err := s.Meta.DeleteNetProbeTarget(delTarget.ID); err != nil {
				return nil, err
			}
			rep.Removed++
			changedHosts[delTarget.SourceHostID] = struct{}{}
			continue
		}
		srcCap := capMap[t.SourceHostID]
		dstCap := capMap[t.TargetHostID]
		// 若目标节点本轮探活遭遇子超时/解析异常（Unknown），保留已有目标绝不误删（G6）
		if dstCap != nil && dstCap.probeUnknown && srcCap != nil && srcCap.canSrc {
			existingByDir[k] = t
			if t.Enabled {
				load[t.SourceHostID]++
			}
			rep.Skipped++
			continue
		}
		if options.Reconcile && srcCap != nil && dstCap != nil && !srcCap.probeUnknown && !dstCap.probeUnknown &&
			(!policy.allows(srcCap.host, dstCap.host) || (t.Enabled && options.MaxPerSource > 0 && load[t.SourceHostID] >= options.MaxPerSource)) {
			if err := s.Meta.DeleteNetProbeTarget(t.ID); err != nil {
				return nil, err
			}
			rep.Removed++
			changedHosts[t.SourceHostID] = struct{}{}
			continue
		}
		// 仅在确认源/目标主机已不支持该方向或协议族（如关闭入站或明确无公网 IPv6）时删除失效互测目标
		if srcCap == nil || !srcCap.canSrc || !containsString(srcCap.srcFamilies, fam) ||
			dstCap == nil || !dstCap.canDst || !containsString(dstCap.families, fam) {
			if err := s.Meta.DeleteNetProbeTarget(t.ID); err != nil {
				return nil, err
			}
			rep.Removed++
			changedHosts[t.SourceHostID] = struct{}{}
			continue
		}
		existingByDir[k] = t
		if t.Enabled {
			load[t.SourceHostID]++
		}
	}

	protos := []model.ProbeProtocol{model.ProbeTLS}
	if options.IncludeTCP {
		protos = append(protos, model.ProbeTCP)
	}

	// 遍历全部无向主机对 {A, B} (i < j，保证 A.ID < B.ID)
	for i := 0; i < len(agents); i++ {
		for j := i + 1; j < len(agents); j++ {
			a := agents[i]
			b := agents[j]
			// G6：任一端本轮入站探活遭遇子超时/解析异常（Unknown），保留该节点对的既有方向与目标，绝不删旧翻转
			if a.probeUnknown || b.probeUnknown || !policy.allows(a.host, b.host) {
				continue
			}
			canAB := a.canSrc && b.canDst
			canBA := b.canSrc && a.canDst
			if !canAB && !canBA {
				continue
			}

			for _, proto := range protos {
				// 汇总该对节点在当前协议下真实两端都支持的协议族
				famSet := make(map[string]struct{}, 2)
				if canAB {
					for _, f := range b.families {
						if containsString(a.srcFamilies, f) {
							famSet[f] = struct{}{}
						}
					}
				}
				if canBA {
					for _, f := range a.families {
						if containsString(b.srcFamilies, f) {
							famSet[f] = struct{}{}
						}
					}
				}
				fams := make([]string, 0, len(famSet))
				for f := range famSet {
					fams = append(fams, f)
				}
				sort.Strings(fams)

				for _, fam := range fams {
					abAllowed := canAB && containsString(a.srcFamilies, fam) && containsString(b.families, fam)
					baAllowed := canBA && containsString(b.srcFamilies, fam) && containsString(a.families, fam)
					if !abAllowed && !baAllowed {
						continue
					}

					kAB := dirKey{src: a.host.ID, dst: b.host.ID, proto: string(proto), fam: fam}
					kBA := dirKey{src: b.host.ID, dst: a.host.ID, proto: string(proto), fam: fam}
					tAB, hasAB := existingByDir[kAB]
					tBA, hasBA := existingByDir[kBA]

					// 决定本无向对唯一保留的方向：
					// - 仅单向可行时选唯一可行方向；
					// - 双向均可行时：若历史只存在 B->A，复用 B->A 保持历史曲线连续；
					//   若双向都存在，保留规范方向 A->B 并删除多余的 B->A；
					//   若都不存在，新建规范方向 A->B。
					var chosenSrc, chosenDst *hostCaps
					var existing model.NetProbeTarget
					var hasExisting bool

					switch {
					case abAllowed && !baAllowed:
						chosenSrc, chosenDst = a, b
						existing, hasExisting = tAB, hasAB
						if hasBA {
							if err := s.Meta.DeleteNetProbeTarget(tBA.ID); err != nil {
								return nil, err
							}
							if tBA.Enabled {
								load[tBA.SourceHostID]--
							}
							rep.Removed++
							changedHosts[b.host.ID] = struct{}{}
						}
					case !abAllowed && baAllowed:
						chosenSrc, chosenDst = b, a
						existing, hasExisting = tBA, hasBA
						if hasAB {
							if err := s.Meta.DeleteNetProbeTarget(tAB.ID); err != nil {
								return nil, err
							}
							if tAB.Enabled {
								load[tAB.SourceHostID]--
							}
							rep.Removed++
							changedHosts[a.host.ID] = struct{}{}
						}
					default: // abAllowed && baAllowed
						if !hasAB && !hasBA && load[b.host.ID] < load[a.host.ID] {
							chosenSrc, chosenDst = b, a
						} else if hasBA && !hasAB {
							chosenSrc, chosenDst = b, a
							existing, hasExisting = tBA, true
						} else if hasAB && hasBA && !isCanonicalMeshCategory(tAB) && isCanonicalMeshCategory(tBA) {
							// 双向同时存在时，若 B->A 为规范 mesh 分类而 A->B 为历史 global 副本，优先保留 B->A 并清理历史副本
							chosenSrc, chosenDst = b, a
							existing, hasExisting = tBA, true
							if err := s.Meta.DeleteNetProbeTarget(tAB.ID); err != nil {
								return nil, err
							}
							if tAB.Enabled {
								load[tAB.SourceHostID]--
							}
							rep.Removed++
							changedHosts[a.host.ID] = struct{}{}
						} else {
							chosenSrc, chosenDst = a, b
							existing, hasExisting = tAB, hasAB
							if hasBA {
								if err := s.Meta.DeleteNetProbeTarget(tBA.ID); err != nil {
									return nil, err
								}
								if tBA.Enabled {
									load[tBA.SourceHostID]--
								}
								rep.Removed++
								changedHosts[b.host.ID] = struct{}{}
							}
						}
					}

					if hasExisting {
						// 保留管理员显式禁用的手工意图，不强制将 Enabled=false 改回 true（P1-12）
						needUpdate := existing.Name != chosenDst.host.Name ||
							existing.TargetAddr != chosenDst.advHost ||
							existing.TargetPort != chosenDst.advPort ||
							existing.Region != chosenDst.host.Region ||
							existing.IATA != chosenDst.host.IATA ||
							!strings.EqualFold(strings.TrimSpace(existing.Category), "mesh")
						if needUpdate {
							existing.Name = chosenDst.host.Name
							existing.TargetAddr = chosenDst.advHost
							existing.TargetPort = chosenDst.advPort
							existing.Region = chosenDst.host.Region
							existing.IATA = chosenDst.host.IATA
							existing.Category = "mesh"
							if err := s.Meta.SaveNetProbeTarget(&existing); err != nil {
								return nil, err
							}
							rep.Updated++
							changedHosts[chosenSrc.host.ID] = struct{}{}
						} else {
							rep.Skipped++
						}
						continue
					}

					// 若管理员已手工为该无向节点对创建同协议+协议族的直连目标，跳过自动新建以避免重复（G6）
					pa, pb := model.CanonicalHostPair(a.host.ID, b.host.ID)
					if _, hasManual := manualUndirected[pairKey{a: pa, b: pb, proto: string(proto), fam: fam}]; hasManual {
						rep.Skipped++
						continue
					}

					if options.MaxPerSource > 0 && load[chosenSrc.host.ID] >= options.MaxPerSource {
						rep.BudgetSkipped++
						continue
					}
					pkts := 5
					tmo := 2500
					if proto == model.ProbeTCP {
						pkts = 10
						tmo = 900
					}
					np := &model.NetProbeTarget{
						Name:            chosenDst.host.Name,
						SourceHostID:    chosenSrc.host.ID,
						TargetHostID:    chosenDst.host.ID,
						TargetAddr:      chosenDst.advHost,
						TargetPort:      chosenDst.advPort,
						Protocol:        proto,
						AddressFamily:   fam,
						RouteMode:       model.RouteDirect,
						Category:        "mesh",
						Region:          chosenDst.host.Region,
						IATA:            chosenDst.host.IATA,
						SendIntervalSec: 15,
						ReportPeriodSec: 30,
						PacketsPerRound: pkts,
						TimeoutMs:       tmo,
						Enabled:         true,
					}
					if err := s.Meta.SaveNetProbeTarget(np); err != nil {
						return nil, err
					}
					rep.Added++
					load[chosenSrc.host.ID]++
					changedHosts[chosenSrc.host.ID] = struct{}{}
				}
			}
		}
	}

	s.Meta.WriteAudit(
		caller.Actor,
		caller.SourceIP,
		"netprobe.sync_mesh",
		"fleet",
		fmt.Sprintf("sources=%d dsts=%d include_tcp=%v added=%d updated=%d removed=%d skipped=%d",
			rep.SourceCount, rep.DestinationCount, options.IncludeTCP, rep.Added, rep.Updated, rep.Removed, rep.Skipped),
		"ok",
	)
	return rep, nil
}

// HostTCPMeshReport 描述为单个节点开启节点间 TCPing 互测的结果。
type HostTCPMeshReport struct {
	HostID  string `json:"host_id"`
	Added   int    `json:"added"`
	Skipped int    `json:"skipped"`
}

func resolveHostInboundAddr(h model.Host) (string, int) {
	if !h.Inbound.Enabled {
		return "", 0
	}
	advHost := strings.TrimSpace(h.Inbound.AdvertiseHost)
	if advHost == "" {
		advHost = strings.TrimSpace(h.Address)
	}
	advPort := h.Inbound.AdvertisePort
	if advPort <= 0 {
		advPort = h.Inbound.ListenPort
	}
	if advHost == "" || advPort <= 0 {
		return "", 0
	}
	return advHost, advPort
}

// lookupConfiguredHostFamilies 用于新创建尚未启动 Agent 监听的节点（pending 态），
// 通过 IP 字面量或 DNS A/AAAA 解析确定目标协议族，避免因尚未安装 Agent 而跳过建靶。
func lookupConfiguredHostFamilies(ctx context.Context, host string, port int) []string {
	if meshLookupFamiliesDetailed != nil {
		return meshLookupFamiliesDetailed(ctx, host, port).Families
	}
	if reflect.ValueOf(meshLookupFamilies).Pointer() != reflect.ValueOf(defaultLookupHostFamilies).Pointer() {
		return meshLookupFamilies(ctx, host, port)
	}
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	if h == "" {
		return nil
	}
	if ip := net.ParseIP(h); ip != nil {
		if ip.To4() != nil {
			return []string{"ipv4"}
		}
		return []string{"ipv6"}
	}
	var wg sync.WaitGroup
	var hasV4, hasV6 bool
	wg.Add(2)
	go func() {
		defer wg.Done()
		c4, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		defer cancel()
		if ips, err := net.DefaultResolver.LookupIP(c4, "ip4", h); err == nil && len(ips) > 0 {
			hasV4 = true
		}
	}()
	go func() {
		defer wg.Done()
		c6, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		defer cancel()
		if ips, err := net.DefaultResolver.LookupIP(c6, "ip6", h); err == nil && len(ips) > 0 {
			hasV6 = true
		}
	}()
	wg.Wait()
	out := make([]string, 0, 2)
	if hasV4 {
		out = append(out, "ipv4")
	}
	if hasV6 {
		out = append(out, "ipv6")
	}
	if len(out) == 0 {
		return []string{"ipv4"}
	}
	return out
}

// refreshExistingMeshTargetsForHostAsync 当已有节点修改名称、地址、入站端口或关闭探测时，
// 仅同步更新或清理该节点已存在的 mesh 目标，绝不为未开启互测的节点新建目标。
func (s *Service) refreshExistingMeshTargetsForHostAsync(hostID string) {
	if s.GW == nil || strings.TrimSpace(hostID) == "" {
		return
	}
	s.configSyncWg.Add(1)
	go func() {
		defer s.configSyncWg.Done()
		s.refreshExistingMeshTargetsForHost(hostID)
	}()
}

func (s *Service) refreshExistingMeshTargetsForHost(hostID string) {
	s.meshSyncMu.Lock()
	defer s.meshSyncMu.Unlock()

	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return
	}
	allTargets, err := s.Meta.ListNetProbeTargets("")
	if err != nil {
		return
	}
	advHost, advPort := resolveHostInboundAddr(*h)
	changedHosts := make(map[string]struct{})
	for _, t := range allTargets {
		if !isMeshManagedTarget(t) {
			continue
		}
		if t.SourceHostID == hostID {
			if !h.Modules.NetProbe || h.Status == model.HostStatusRetired {
				if err := s.Meta.DeleteNetProbeTarget(t.ID); err == nil {
					changedHosts[t.SourceHostID] = struct{}{}
				}
			}
			continue
		}
		if t.TargetHostID == hostID {
			if advHost == "" || advPort <= 0 || h.Status == model.HostStatusRetired {
				if err := s.Meta.DeleteNetProbeTarget(t.ID); err == nil {
					changedHosts[t.SourceHostID] = struct{}{}
				}
				continue
			}
			if t.Name != h.Name || t.TargetAddr != advHost || t.TargetPort != advPort || t.Region != h.Region || t.IATA != h.IATA {
				t.Name = h.Name
				t.TargetAddr = advHost
				t.TargetPort = advPort
				t.Region = h.Region
				t.IATA = h.IATA
				if err := s.Meta.SaveNetProbeTarget(&t); err == nil {
					changedHosts[t.SourceHostID] = struct{}{}
				}
			}
		}
	}
	if len(changedHosts) > 0 {
		s.InvalidatePublicCache()
		for hid := range changedHosts {
			s.invalidateHostBaselineCache(hid)
		}
	}
	for hid := range changedHosts {
		s.pushHostConfigAsync(hid)
	}
}

// EnableHostTCPMesh 仅为指定节点开启与其他已纳管 Agent 节点之间的单向去重 TCPing 互测，
// 绝不修改其他节点对的既有配置，也不额外开启 TLS。
func (s *Service) EnableHostTCPMesh(ctx context.Context, caller Caller, hostID string) (*HostTCPMeshReport, error) {
	if err := model.SafeHostID(hostID); err != nil {
		return nil, err
	}
	if err := s.Authorize(caller, model.ScopeOpsStandard, hostID); err != nil {
		return nil, err
	}

	// 锁外拉取节点快照并执行限并发入站探活与 IPv6 出站检测，避免长时间占用 meshSyncMu。
	snapTarget, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, err
	}
	if snapTarget.Kind != model.HostKindAgent || snapTarget.Status == model.HostStatusRetired {
		return nil, errors.New("仅支持为有效的 Agent 节点开启节点间 TCP 互测")
	}
	snapHosts, err := s.Meta.ListHosts()
	if err != nil {
		return nil, err
	}
	sort.Slice(snapHosts, func(i, j int) bool { return snapHosts[i].ID < snapHosts[j].ID })

	type peerInboundJob struct {
		hostObj model.Host
		advHost string
		advPort int
	}
	type peerInboundRes struct {
		hostID  string
		advHost string
		advPort int
		fams    []string
	}
	probeJobs := make([]peerInboundJob, 0, len(snapHosts))
	for _, h := range snapHosts {
		if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired {
			continue
		}
		ah, ap := resolveHostInboundAddr(h)
		if ah == "" || ap <= 0 {
			continue
		}
		probeJobs = append(probeJobs, peerInboundJob{hostObj: h, advHost: ah, advPort: ap})
	}
	probeOut := make([]peerInboundRes, len(probeJobs))
	runBounded(len(probeJobs), 16, func(i int) {
		job := probeJobs[i]
		var fams []string
		if job.hostObj.Status == model.HostStatusPending {
			fams = lookupConfiguredHostFamilies(ctx, job.advHost, job.advPort)
		} else {
			fams = runMeshFamilyProbeForHost(ctx, job.hostObj, job.advHost, job.advPort).Families
		}
		probeOut[i] = peerInboundRes{hostID: job.hostObj.ID, advHost: job.advHost, advPort: job.advPort, fams: fams}
	})
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("enable host tcp mesh aborted: %w", err)
	}
	peerInbound := make(map[string]peerInboundRes, len(probeOut))
	for _, res := range probeOut {
		peerInbound[res.hostID] = res
	}

	snapTargetInb := peerInbound[snapTarget.ID]
	snapTargetCanDst := len(snapTargetInb.fams) > 0
	type tcpV6Job struct {
		host   model.Host
		canDst bool
		hasV6  bool
	}
	v6Jobs := make([]tcpV6Job, 0, len(snapHosts))
	if snapTarget.Modules.NetProbe {
		v6Jobs = append(v6Jobs, tcpV6Job{
			host:   *snapTarget,
			canDst: snapTargetCanDst,
			hasV6:  containsString(snapTargetInb.fams, "ipv6"),
		})
	}
	if snapTargetCanDst {
		for _, peer := range snapHosts {
			if peer.ID == snapTarget.ID || peer.Kind != model.HostKindAgent || peer.Status == model.HostStatusRetired || !peer.Modules.NetProbe {
				continue
			}
			pInb := peerInbound[peer.ID]
			v6Jobs = append(v6Jobs, tcpV6Job{
				host:   peer,
				canDst: len(pInb.fams) > 0,
				hasV6:  containsString(pInb.fams, "ipv6"),
			})
		}
	}
	v6Out := make([]bool, len(v6Jobs))
	runBounded(len(v6Jobs), 16, func(i int) {
		job := v6Jobs[i]
		v6Out[i] = s.detectSourceIPv6Capable(job.host, job.canDst, job.hasV6)
	})
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("enable host tcp mesh aborted: %w", err)
	}
	srcV6Results := make(map[string]bool, len(v6Jobs))
	for i, job := range v6Jobs {
		srcV6Results[job.host.ID] = v6Out[i]
	}

	// 持锁仅基于最新 DB 状态做配置比对与去重落库写入。
	s.meshSyncMu.Lock()
	defer s.meshSyncMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("enable host tcp mesh aborted: %w", err)
	}
	targetHost, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, err
	}
	if targetHost.Kind != model.HostKindAgent || targetHost.Status == model.HostStatusRetired {
		return nil, errors.New("仅支持为有效的 Agent 节点开启节点间 TCP 互测")
	}
	hosts, err := s.Meta.ListHosts()
	if err != nil {
		return nil, err
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].ID < hosts[j].ID })

	allTargets, err := s.Meta.ListNetProbeTargets("")
	if err != nil {
		return nil, err
	}

	// 记录已存在的无向节点对 TCP 探测（无论方向，防止重复建双向目标）
	existingTCPPairs := make(map[string]struct{})
	for _, t := range allTargets {
		if t.TargetHostID == "" || t.RouteMode == model.RouteRelay || t.RelayHostID != "" || t.Protocol != model.ProbeTCP {
			continue
		}
		fam := t.AddressFamily
		if fam == "" {
			fam = "ipv4"
		}
		a, b := model.CanonicalHostPair(t.SourceHostID, t.TargetHostID)
		existingTCPPairs[a+"|"+b+"|"+fam] = struct{}{}
	}

	targetAdvHost, targetAdvPort := resolveHostInboundAddr(*targetHost)
	var targetInboundFams []string
	if res, ok := peerInbound[targetHost.ID]; ok && targetAdvHost != "" && targetAdvPort > 0 && res.advHost == targetAdvHost && res.advPort == targetAdvPort {
		targetInboundFams = res.fams
	}
	targetCanSrc := targetHost.Modules.NetProbe
	targetCanDst := len(targetInboundFams) > 0
	resolveV6 := func(h model.Host, canDst bool, inbFams []string) bool {
		if h.Capabilities.OS != "" && !h.Capabilities.HasIPv6 {
			return false
		}
		if v, ok := srcV6Results[h.ID]; ok {
			return v
		}
		return !(canDst && !containsString(inbFams, "ipv6"))
	}
	var targetSrcFams []string
	if targetCanSrc {
		if detectSourceIPv4Capable(*targetHost, containsString(targetInboundFams, "ipv4")) {
			targetSrcFams = append(targetSrcFams, "ipv4")
		}
		if resolveV6(*targetHost, targetCanDst, targetInboundFams) {
			targetSrcFams = append(targetSrcFams, "ipv6")
		}
	}

	rep := &HostTCPMeshReport{HostID: targetHost.ID}
	changedHosts := make(map[string]struct{})

	for _, peer := range hosts {
		if peer.ID == targetHost.ID || peer.Kind != model.HostKindAgent || peer.Status == model.HostStatusRetired {
			continue
		}
		pah, pap := resolveHostInboundAddr(peer)
		pInb, hasPInb := peerInbound[peer.ID]
		if !hasPInb || pah == "" || pap <= 0 || pInb.advHost != pah || pInb.advPort != pap {
			pInb = peerInboundRes{}
			hasPInb = false
		}
		peerCanDst := hasPInb && len(pInb.fams) > 0
		peerCanSrc := peer.Modules.NetProbe

		canOut := targetCanSrc && peerCanDst
		canIn := peerCanSrc && targetCanDst
		if !canOut && !canIn {
			continue
		}

		var peerSrcFams []string
		if canIn {
			if detectSourceIPv4Capable(peer, containsString(pInb.fams, "ipv4")) {
				peerSrcFams = append(peerSrcFams, "ipv4")
			}
			if resolveV6(peer, peerCanDst, pInb.fams) {
				peerSrcFams = append(peerSrcFams, "ipv6")
			}
		}

		// 优先 target -> peer（单向去重）；若仅 peer -> target 可行（例如 peer 为无入站家宽节点），则建立 peer -> target
		for _, fam := range []string{"ipv4", "ipv6"} {
			outOK := canOut && containsString(targetSrcFams, fam) && containsString(pInb.fams, fam)
			inOK := canIn && containsString(peerSrcFams, fam) && containsString(targetInboundFams, fam)
			if !outOK && !inOK {
				continue
			}

			a, b := model.CanonicalHostPair(targetHost.ID, peer.ID)
			pairKey := a + "|" + b + "|" + fam
			if _, exists := existingTCPPairs[pairKey]; exists {
				rep.Skipped++
				continue
			}

			var srcH, dstH model.Host
			var dstAddr string
			var dstPort int
			if outOK {
				srcH, dstH = *targetHost, peer
				dstAddr, dstPort = pInb.advHost, pInb.advPort
			} else {
				srcH, dstH = peer, *targetHost
				dstAddr, dstPort = targetAdvHost, targetAdvPort
			}

			np := &model.NetProbeTarget{
				Name:            dstH.Name,
				SourceHostID:    srcH.ID,
				TargetHostID:    dstH.ID,
				TargetAddr:      dstAddr,
				TargetPort:      dstPort,
				Protocol:        model.ProbeTCP,
				AddressFamily:   fam,
				RouteMode:       model.RouteDirect,
				Category:        "mesh",
				Region:          dstH.Region,
				IATA:            dstH.IATA,
				SendIntervalSec: 15,
				ReportPeriodSec: 30,
				PacketsPerRound: 10,
				TimeoutMs:       900,
				Enabled:         true,
			}
			if err := s.Meta.SaveNetProbeTarget(np); err == nil {
				existingTCPPairs[pairKey] = struct{}{}
				rep.Added++
				changedHosts[srcH.ID] = struct{}{}
			}
		}
	}

	if len(changedHosts) > 0 {
		s.InvalidatePublicCache()
		for hid := range changedHosts {
			s.invalidateHostBaselineCache(hid)
		}
	}
	for hid := range changedHosts {
		s.pushHostConfigAsync(hid)
	}
	s.Meta.WriteAudit(
		caller.Actor,
		caller.SourceIP,
		"netprobe.enable_host_tcp_mesh",
		targetHost.ID,
		fmt.Sprintf("added=%d skipped=%d", rep.Added, rep.Skipped),
		"ok",
	)
	return rep, nil
}

func containsString(slice []string, v string) bool {
	for _, s := range slice {
		if s == v {
			return true
		}
	}
	return false
}
