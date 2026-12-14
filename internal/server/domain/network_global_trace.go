package domain

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"hostmoon/internal/server/nettrace"
	"hostmoon/internal/server/scheduler"
	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

// GlobalTraceUpdate 替换显式选择集，缺少字段与有意关闭、清空须严格区分。
type GlobalTraceUpdate struct {
	Revision      *int64                  `json:"revision"`
	Enabled       *bool                   `json:"enabled"`
	IntervalHours int                     `json:"interval_hours"`
	Links         []model.GlobalTraceLink `json:"links"`
}

type GlobalTraceEndpoint struct {
	Inbound         string `json:"inbound,omitempty"` // 入口和端口由与实际拨号相同的策略解析
	Egress          string `json:"egress,omitempty"`  // 仅在线控制连接观测到的同族源 IP
	NAT             bool   `json:"nat,omitempty"`
	Mismatch        bool   `json:"mismatch,omitempty"`
	Private         bool   `json:"private,omitempty"`
	NativeIPv6      bool   `json:"native_ipv6,omitempty"`
	Reason          string `json:"reason,omitempty"`
	implicitPrivate bool
}

type GlobalTraceNode struct {
	ID     string              `json:"id"`
	Name   string              `json:"name"`
	IATA   string              `json:"iata,omitempty"`
	Online bool                `json:"online"`
	IPv4   GlobalTraceEndpoint `json:"ipv4"`
	IPv6   GlobalTraceEndpoint `json:"ipv6"`
}

type GlobalTraceCandidate struct {
	model.GlobalTraceLink
	Reason  string `json:"reason,omitempty"`
	Warning string `json:"warning,omitempty"`
}

type GlobalTraceSettings struct {
	Config     model.GlobalTraceConfig `json:"config"`
	Nodes      []GlobalTraceNode       `json:"nodes"`
	Candidates []GlobalTraceCandidate  `json:"candidates"`
}

func globalTraceMember(h model.Host) bool {
	return h.ID != "" && h.Kind == model.HostKindAgent && h.Status != model.HostStatusRetired && h.Profile != model.ProfileOpsLite
}

func globalTraceListenerIssue(h model.Host) string {
	if !h.Inbound.Enabled || (h.PolicyAllowInbound != nil && !*h.PolicyAllowInbound) {
		return "未启用入站，无法作为追踪终点"
	}
	if h.InboundError != "" {
		// Agent 可能换端口失败并保留旧监听。比较的是本地监听端口，外部 NAT 映射端口可不同。
		_, port, err := net.SplitHostPort(h.ActualListen)
		if err != nil || h.Inbound.ListenPort <= 0 || port != strconv.Itoa(h.Inbound.ListenPort) {
			return "入站监听异常，请确认实际监听端口"
		}
	}
	return ""
}

// 一个节点可只登记内网 IPv4，但另有原生 IPv6。仅在没有显式映射时，
// 允许已认证的同一 Agent 控制连接佐证唯一的公网网卡地址和实际监听。
// 不把任意出口当成入口，也不把 IPv4 的 NAT 端口应用到 IPv6。
func traceNativeIPv6(h model.Host, remote string) string {
	if strings.TrimSpace(h.Inbound.AdvertiseHost) != "" || globalTraceListenerIssue(h) != "" || h.InboundError != "" ||
		h.Inbound.ListenPort <= 0 || (h.Inbound.AdvertisePort > 0 && h.Inbound.AdvertisePort != h.Inbound.ListenPort) {
		return ""
	}
	primary, ok := parseAddrClean(h.Address)
	if !ok || !primary.Is4() || !(primary.IsPrivate() || prefixCGNAT.Contains(primary)) {
		return ""
	}
	peer, ok := parseAddrClean(remote)
	if !ok || !isPublicIPv6(peer) {
		return ""
	}
	listener, err := netip.ParseAddrPort(h.ActualListen)
	if err != nil || int(listener.Port()) != h.Inbound.ListenPort || (listener.Addr() != netip.IPv6Unspecified() && listener.Addr() != peer) {
		return ""
	}
	matched := false
	for _, raw := range h.Capabilities.IPv6Addrs {
		addr, ok := parseAddrClean(strings.SplitN(raw, "/", 2)[0])
		if !ok || !isPublicIPv6(addr) {
			continue
		}
		if addr != peer {
			return ""
		}
		matched = true
	}
	if !matched {
		return ""
	}
	return netip.AddrPortFrom(peer, listener.Port()).String()
}

func globalTraceEndpoint(h model.Host, inbound, remote string, v6 bool) GlobalTraceEndpoint {
	ep := GlobalTraceEndpoint{Inbound: inbound}
	if v6 && inbound == "" {
		inbound = traceNativeIPv6(h, remote)
		ep.Inbound, ep.NativeIPv6 = inbound, inbound != ""
	}
	if entry, ok := parseAddrClean(inbound); ok && (entry.IsPrivate() || prefixCGNAT.Contains(entry)) {
		ep.Private = true
		ep.implicitPrivate = strings.TrimSpace(h.Inbound.AdvertiseHost) == ""
	}
	// 比较已解析地址，避免把域名、IPv4 映射写法、异族或离线误判成出入口不同。
	if addr, ok := parseAddrClean(remote); ok && addr.Is6() == v6 {
		ep.Egress = addr.String()
		if entry, ok := parseAddrClean(inbound); ok && entry.Is6() == v6 {
			ep.Mismatch = entry != addr
		}
	}
	ep.NAT = ep.Mismatch || (inbound != "" && h.Inbound.AdvertisePort > 0 && h.Inbound.ListenPort > 0 &&
		h.Inbound.AdvertisePort != h.Inbound.ListenPort)
	if !v6 && len(h.Capabilities.IPv4Addrs) > 0 && !slices.ContainsFunc(h.Capabilities.IPv4Addrs, func(raw string) bool {
		a, ok := parseAddrClean(strings.SplitN(raw, "/", 2)[0])
		return ok && isPublicIPv4(a)
	}) {
		ep.NAT = true
	}
	ep.Reason = globalTraceListenerIssue(h)
	switch {
	case ep.Reason != "":
		ep.Inbound = ""
	case inbound == "":
		ep.Reason = "无此地址族的可用入口，请检查宣告地址与映射端口"
	default:
		if addr, err := netip.ParseAddrPort(inbound); err != nil || addr.Port() == 0 || addr.Addr().IsLoopback() {
			ep.Inbound = ""
			ep.Reason = "入口地址或端口不可用"
		}
	}
	return ep
}

func (s *Service) globalTraceNode(ctx context.Context, h model.Host) GlobalTraceNode {
	var remote string
	if s.GW != nil {
		remote = s.GW.RemoteIP(h.ID)
	}
	// 每个目的节点只解析一次，再由 globalTraceDirectionIssue 对各方向分别校验源端。
	sched := s.Sched
	if sched == nil {
		sched = &scheduler.Scheduler{}
	}
	endpoints, _ := sched.ResolveTransferEndpoints(ctx, model.Host{}, h)
	v4, v6 := endpoints.FixedAddresses()
	return GlobalTraceNode{
		ID: h.ID, Name: h.Name, IATA: h.IATA, Online: s.Traces.TraceAgentOnline(h.ID),
		IPv4: globalTraceEndpoint(h, v4, remote, false),
		IPv6: globalTraceEndpoint(h, v6, remote, true),
	}
}

func (n GlobalTraceNode) endpoint(family string) GlobalTraceEndpoint {
	if family == "ipv6" {
		return n.IPv6
	}
	return n.IPv4
}

func globalTraceDirectionIssue(src model.Host, dst GlobalTraceNode, family string, configured bool) string {
	if err := nettrace.GlobalTraceCapabilityError(src, family); err != nil {
		return src.Name + " · " + err.Error()
	}
	ep := dst.endpoint(family)
	if ep.Reason != "" {
		return dst.Name + " · " + ep.Reason
	}
	if ep.implicitPrivate && !configured {
		return dst.Name + " · 仅登记了内网地址，缺少反向入口"
	}
	if ap, err := netip.ParseAddrPort(ep.Inbound); err != nil || !scheduler.CanDialEndpoint(src, ap.Addr()) {
		return src.Name + " · 缺少到该入口的出站协议栈"
	}
	return ""
}

func globalTraceCandidate(l model.GlobalTraceLink, a, b model.Host, na, nb GlobalTraceNode, origins traceOrigins) GlobalTraceCandidate {
	c := GlobalTraceCandidate{GlobalTraceLink: l}
	fwd := globalTraceDirectionIssue(a, nb, l.Family, origins.fromA)
	rev := globalTraceDirectionIssue(b, na, l.Family, origins.fromB)
	switch {
	case fwd != "" && rev != "":
		c.Reason = fwd + "。" + rev
	case fwd != "":
		c.Warning = "仅 " + b.Name + " → " + a.Name + " · " + strings.TrimPrefix(fwd, b.Name+" · ")
	case rev != "":
		c.Warning = "仅 " + a.Name + " → " + b.Name + " · " + strings.TrimPrefix(rev, a.Name+" · ")
	}
	return c
}

// GetGlobalTraceSettings 不创建互测目标，也不触发 TCP 探测。离线节点可预配置，上线后再采集。
func (s *Service) GetGlobalTraceSettings(ctx context.Context, caller Caller) (GlobalTraceSettings, error) {
	var out GlobalTraceSettings
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return out, err
	}
	cfg, err := s.Meta.GetGlobalTraceConfig()
	if err != nil {
		return out, err
	}
	hosts, err := s.Meta.ListHosts()
	if err != nil {
		return out, err
	}
	links, err := s.activeGlobalLinks()
	if err != nil {
		return out, err
	}
	out.Config = cfg
	out.Candidates = []GlobalTraceCandidate{}
	members := make([]model.Host, 0, len(hosts))
	index := make(map[string]int, len(hosts))
	for _, h := range hosts {
		if globalTraceMember(h) {
			index[h.ID] = len(members)
			members = append(members, h)
		}
	}
	out.Nodes = make([]GlobalTraceNode, len(members))
	runBounded(len(members), 8, func(i int) {
		if ctx.Err() == nil {
			out.Nodes[i] = s.globalTraceNode(ctx, members[i])
		}
	})
	if ctx.Err() != nil {
		return GlobalTraceSettings{}, ctx.Err()
	}
	for l, origins := range links {
		i, okA := index[l.A]
		j, okB := index[l.B]
		if !okA || !okB {
			continue
		}
		out.Candidates = append(out.Candidates, globalTraceCandidate(l, members[i], members[j], out.Nodes[i], out.Nodes[j], origins))
	}
	slices.SortFunc(out.Candidates, func(a, b GlobalTraceCandidate) int {
		return model.CompareGlobalTraceLinks(a.GlobalTraceLink, b.GlobalTraceLink)
	})
	return out, nil
}

func (s *Service) UpdateGlobalTraceSettings(ctx context.Context, caller Caller, req GlobalTraceUpdate) (GlobalTraceSettings, error) {
	var zero GlobalTraceSettings
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return zero, err
	}
	if req.Revision == nil || *req.Revision < 0 || req.Enabled == nil || req.Links == nil || req.IntervalHours < 1 || req.IntervalHours > 168 {
		return zero, fmt.Errorf("%w: 需提供 revision、enabled、interval_hours（1–168）与 links，清空请传 []", ErrBadRequest)
	}
	view, err := s.GetGlobalTraceSettings(ctx, caller)
	if err != nil {
		return zero, err
	}
	if *req.Revision != view.Config.Revision {
		return zero, fmt.Errorf("%w: %v", ErrConflict, storage.ErrGlobalTraceConflict)
	}
	// 保留暂时下线或缺失目标的原有选择，允许管理员批量移除。调度和手动执行均再次验证。
	allowed := make(map[model.GlobalTraceLink]bool, len(view.Candidates))
	for _, c := range view.Candidates {
		allowed[c.GlobalTraceLink] = c.Reason == ""
	}
	for _, l := range view.Config.Links {
		allowed[l] = true
	}
	cfg := model.GlobalTraceConfig{Revision: *req.Revision, Enabled: *req.Enabled, IntervalHours: req.IntervalHours,
		Links: make([]model.GlobalTraceLink, 0, len(req.Links))}
	for _, raw := range req.Links {
		l := model.NewGlobalTraceLink(raw.A, raw.B, raw.Family)
		if !l.Valid() || !allowed[l] {
			return zero, fmt.Errorf("%w: 请选择两端已纳管、启用直连且具备追踪能力的链路与地址族", ErrBadRequest)
		}
		cfg.Links = append(cfg.Links, l)
	}
	slices.SortFunc(cfg.Links, model.CompareGlobalTraceLinks)
	cfg.Links = slices.Compact(cfg.Links)
	if cfg.Enabled && len(cfg.Links) == 0 {
		return zero, fmt.Errorf("%w: 开启定时追踪前请至少选择一条链路", ErrBadRequest)
	}
	s.globalTraces.mu.Lock()
	view.Config, err = s.Meta.SaveGlobalTraceConfig(cfg)
	if err == nil {
		for l, job := range s.globalTraces.running {
			if (job.scheduled && !cfg.Enabled) || !cfg.Contains(l) {
				job.cancel()
			}
		}
	}
	s.globalTraces.mu.Unlock()
	if err != nil {
		if errors.Is(err, storage.ErrGlobalTraceConflict) {
			return zero, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return zero, err
	}
	s.InvalidatePublicProjectionOnly()
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "settings.global_trace", "global_trace",
		fmt.Sprintf("revision=%d enabled=%v interval_hours=%d links=%d", view.Config.Revision, cfg.Enabled, cfg.IntervalHours, len(cfg.Links)), "ok")
	return view, nil
}
