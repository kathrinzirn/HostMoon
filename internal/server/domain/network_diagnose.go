package domain

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

type cachedDiagLatency struct {
	meanMs    float64
	family    model.TransferIPFamily
	updatedAt time.Time
}

const diagLatencyCacheTTL = 60 * time.Minute

func diagDirectCacheKey(hostA, hostB string) string {
	a, b := model.CanonicalHostPair(hostA, hostB)
	return "direct|" + a + "|" + b
}

func diagRelayCacheKey(hostA, hostB, relayID string, segA, segB model.TransferIPFamily) string {
	a, b := model.CanonicalHostPair(hostA, hostB)
	fa, fb := segA, segB
	if hostA != a {
		fa, fb = segB, segA
	}
	if nf, ok := model.NormalizeTransferIPFamily(fa); ok {
		fa = nf
	} else {
		fa = model.TransferIPAuto
	}
	if nf, ok := model.NormalizeTransferIPFamily(fb); ok {
		fb = nf
	} else {
		fb = model.TransferIPAuto
	}
	return fmt.Sprintf("relay|%s|%s|%s|%s|%s", a, b, relayID, fa, fb)
}

func (s *Service) recordDiagLatency(hostA, hostB, relayID string, segA, segB model.TransferIPFamily, meanMs float64, fam model.TransferIPFamily) {
	if hostA == "" || hostB == "" || meanMs <= 0 {
		return
	}
	key := diagDirectCacheKey(hostA, hostB)
	if relayID != "" {
		key = diagRelayCacheKey(hostA, hostB, relayID, segA, segB)
	}
	now := time.Now().UTC()
	s.diagLatMu.Lock()
	if s.diagLatCache == nil {
		s.diagLatCache = make(map[string]cachedDiagLatency)
	}
	if _, exists := s.diagLatCache[key]; !exists && len(s.diagLatCache) >= maxDiagLatencyCacheSize {
		for k, ce := range s.diagLatCache {
			if now.Sub(ce.updatedAt) > diagLatencyCacheTTL {
				delete(s.diagLatCache, k)
			}
		}
		for len(s.diagLatCache) >= maxDiagLatencyCacheSize {
			var oldestK string
			var oldestT time.Time
			first := true
			for k, ce := range s.diagLatCache {
				if first || ce.updatedAt.Before(oldestT) {
					oldestK = k
					oldestT = ce.updatedAt
					first = false
				}
			}
			delete(s.diagLatCache, oldestK)
		}
	}
	s.diagLatCache[key] = cachedDiagLatency{
		meanMs:    round2(meanMs),
		family:    fam,
		updatedAt: now,
	}
	s.diagLatMu.Unlock()
}

func (s *Service) getDiagDirectLatency(hostA, hostB string) (float64, model.TransferIPFamily, bool) {
	s.diagLatMu.RLock()
	ce, ok := s.diagLatCache[diagDirectCacheKey(hostA, hostB)]
	s.diagLatMu.RUnlock()
	if !ok || ce.meanMs <= 0 || time.Since(ce.updatedAt) > diagLatencyCacheTTL {
		return 0, "", false
	}
	return ce.meanMs, ce.family, true
}

func (s *Service) getDiagRelayLatency(hostA, hostB, relayID string, segA, segB model.TransferIPFamily) (float64, bool) {
	s.diagLatMu.RLock()
	ce, ok := s.diagLatCache[diagRelayCacheKey(hostA, hostB, relayID, segA, segB)]
	s.diagLatMu.RUnlock()
	if !ok || ce.meanMs <= 0 || time.Since(ce.updatedAt) > diagLatencyCacheTTL {
		return 0, false
	}
	return ce.meanMs, true
}

// DiagnoseRouteOptions 定义即时路由诊断探测的参数（支持直连 auto/ipv4/ipv6 与中继两段独立协议策略）。
type DiagnoseRouteOptions struct {
	SourceHostID   string
	TargetHostID   string
	RelayHostID    string
	Protocol       model.ProbeProtocol
	Family         string
	SegmentAFamily model.TransferIPFamily
	SegmentBFamily model.TransferIPFamily
}

// DiagnoseRouteNow 立即触发源节点 A 对目标节点 B 的单次 TLS/TCP/ICMP 诊断探测（向后兼容入口）。
func (s *Service) DiagnoseRouteNow(ctx context.Context, caller Caller, srcHostID, dstHostID, relayHostID string, proto model.ProbeProtocol, family string) (*model.NetProbeSample, error) {
	return s.DiagnoseRoute(ctx, caller, DiagnoseRouteOptions{
		SourceHostID: srcHostID,
		TargetHostID: dstHostID,
		RelayHostID:  relayHostID,
		Protocol:     proto,
		Family:       family,
	})
}

// DiagnoseRoute 立即触发直连或经中继 C 会合的诊断探测，与文件传输共用同一套分段端点与质量决策器，
// 支持中继设置弹窗测试尚未保存的两段协议策略，并返回端到端延迟与各段实际选用链路摘要。
func (s *Service) DiagnoseRoute(ctx context.Context, caller Caller, opt DiagnoseRouteOptions) (*model.NetProbeSample, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly, opt.SourceHostID, opt.TargetHostID, opt.RelayHostID); err != nil {
		return nil, err
	}
	proto := opt.Protocol
	if proto == "" {
		proto = model.ProbeTLS
	}
	if opt.RelayHostID != "" && proto != model.ProbeTLS {
		return nil, errors.New("relay_host_id is only supported for tls protocol")
	}
	src, err := s.Meta.GetHost(opt.SourceHostID)
	if err != nil {
		return nil, fmt.Errorf("source host not found: %w", err)
	}
	dst, err := s.Meta.GetHost(opt.TargetHostID)
	if err != nil {
		return nil, fmt.Errorf("destination host not found: %w", err)
	}

	rawFam := strings.ToLower(strings.TrimSpace(opt.Family))
	if rawFam == "" {
		rawFam = string(model.TransferIPAuto)
	}
	famPolicy, ok := model.NormalizeTransferIPFamily(model.TransferIPFamily(rawFam))
	if !ok {
		return nil, fmt.Errorf("无效的诊断链路协议 %q（仅支持 auto / ipv4 / ipv6）", opt.Family)
	}
	segAPolicy, okA := model.NormalizeTransferIPFamily(model.TransferIPFamily(strings.ToLower(strings.TrimSpace(string(opt.SegmentAFamily)))))
	if !okA {
		return nil, fmt.Errorf("无效的第一段诊断协议 %q（仅支持 auto / ipv4 / ipv6）", opt.SegmentAFamily)
	}
	segBPolicy, okB := model.NormalizeTransferIPFamily(model.TransferIPFamily(strings.ToLower(strings.TrimSpace(string(opt.SegmentBFamily)))))
	if !okB {
		return nil, fmt.Errorf("无效的第二段诊断协议 %q（仅支持 auto / ipv4 / ipv6）", opt.SegmentBFamily)
	}

	diagTargetID := "diag_" + dst.ID + "_direct"
	routeMode := model.RouteDirect
	if opt.RelayHostID != "" {
		diagTargetID = "diag_" + dst.ID + "_relay_" + opt.RelayHostID
		routeMode = model.RouteRelay
	}
	target := model.NetProbeTarget{
		ID:              diagTargetID,
		Name:            dst.Name,
		SourceHostID:    src.ID,
		TargetHostID:    dst.ID,
		TargetAddr:      dst.Address,
		TargetPort:      dst.Inbound.AdvertisePort,
		Protocol:        proto,
		AddressFamily:   string(famPolicy),
		RouteMode:       routeMode,
		RelayHostID:     opt.RelayHostID,
		PacketsPerRound: 5,
		TimeoutMs:       3000,
	}

	// 若未显式指定中继段策略，且已存在全局规则绑定同一中继，则继承全局规则的两段策略（显式传入测试值优先）
	if opt.RelayHostID != "" && opt.SegmentAFamily == "" && opt.SegmentBFamily == "" {
		if rule, ok := s.Meta.FindRelayRouteRule(src.ID, dst.ID); ok && rule.RelayHostID == opt.RelayHostID {
			segAPolicy = rule.FamilyForHost(src.ID)
			segBPolicy = rule.FamilyForHost(dst.ID)
		}
	}

	return s.executeProbeTargetWithPolicies(ctx, target, src, dst, false, famPolicy, segAPolicy, segBPolicy, true)
}

// resolveHostAddrForFamily 按请求的协议族解析目标节点地址：
// 当请求 ipv6 且登记的 Address/AdvertiseHost 是纯 IPv4 字面量时，自动回退选用节点上报的公网全局 IPv6 地址。
func resolveHostAddrForFamily(h *model.Host, preferredHost, family string) string {
	addr := strings.TrimSpace(preferredHost)
	if addr == "" && h != nil {
		addr = strings.TrimSpace(h.Address)
	}
	if h == nil || family != "ipv6" {
		return addr
	}
	if ip := net.ParseIP(addr); ip != nil && ip.To4() != nil {
		for _, cand := range h.Capabilities.IPv6Addrs {
			c := strings.TrimSpace(cand)
			if idx := strings.IndexByte(c, '/'); idx > 0 {
				c = c[:idx]
			}
			parsed := net.ParseIP(c)
			if parsed != nil && parsed.To4() == nil && parsed.IsGlobalUnicast() && !parsed.IsPrivate() {
				return parsed.String()
			}
		}
	}
	return addr
}

// resolveDiagnoseAutoFamily 为手工 Auto 诊断中绕过 SelectTransferLink 的入口（如 ICMP 或目标未开启 HostMoon 入站的 TCP）
// 统一解析真实协议族：IP 字面量直接采用其真实族（如 ::1 -> ipv6），域名经控制面 DNS 解析；无法确定族时明确报错而非静默退化为 ipv4。
func resolveDiagnoseAutoFamily(ctx context.Context, src, dst *model.Host, rawAddr string) (addr, family string, err error) {
	cand := strings.TrimSpace(rawAddr)
	if cand == "" && dst != nil {
		if h := strings.TrimSpace(dst.Inbound.AdvertiseHost); h != "" {
			cand = h
		} else {
			cand = strings.TrimSpace(dst.Address)
		}
	}
	if cand != "" {
		hostPart := cand
		if h, _, splitErr := net.SplitHostPort(cand); splitErr == nil && h != "" {
			hostPart = h
		}
		hostPart = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(hostPart), "]"), "[")
		if idx := strings.IndexByte(hostPart, '%'); idx > 0 {
			hostPart = hostPart[:idx]
		}
		if ip, perr := netip.ParseAddr(hostPart); perr == nil {
			ip = ip.Unmap()
			if ip.Is6() {
				return ip.String(), "ipv6", nil
			}
			return ip.String(), "ipv4", nil
		}

		// 非 IP 字面量（域名）：通过控制面 DNS 解析确定协议族
		lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		ips, derr := net.DefaultResolver.LookupNetIP(lctx, "ip", hostPart)
		if derr != nil || len(ips) == 0 {
			return "", "", fmt.Errorf("控制面无法解析 %s 的可用 A/AAAA 记录，当前 Agent 诊断暂不支持按未知协议族（Auto）执行等价双栈探测，请显式指定 IPv4/IPv6 或检查 DNS 配置", hostPart)
		}
		var v4, v6 string
		for _, ip := range ips {
			ip = ip.Unmap()
			if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
				continue
			}
			if ip.Is4() && v4 == "" {
				v4 = ip.String()
			} else if ip.Is6() && v6 == "" {
				v6 = ip.String()
			}
		}
		srcHasV4 := src == nil || (!src.Capabilities.HasIPv4 && !src.Capabilities.HasIPv6 && len(src.Capabilities.IPv4Addrs) == 0 && len(src.Capabilities.IPv6Addrs) == 0) || src.Capabilities.HasIPv4 || len(src.Capabilities.IPv4Addrs) > 0
		srcHasV6 := src == nil || (!src.Capabilities.HasIPv4 && !src.Capabilities.HasIPv6 && len(src.Capabilities.IPv4Addrs) == 0 && len(src.Capabilities.IPv6Addrs) == 0) || src.Capabilities.HasIPv6 || len(src.Capabilities.IPv6Addrs) > 0
		if v4 != "" && srcHasV4 {
			return v4, "ipv4", nil
		}
		if v6 != "" && srcHasV6 {
			return v6, "ipv6", nil
		}
		return "", "", fmt.Errorf("控制面解析 %s 得到的地址与源端网络栈不兼容，请显式指定 IPv4/IPv6", hostPart)
	}

	if dst != nil {
		for _, raw := range dst.Capabilities.IPv4Addrs {
			if ip, perr := netip.ParseAddr(strings.Split(strings.TrimSpace(raw), "/")[0]); perr == nil && ip.Unmap().Is4() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return ip.Unmap().String(), "ipv4", nil
			}
		}
		for _, raw := range dst.Capabilities.IPv6Addrs {
			if ip, perr := netip.ParseAddr(strings.Split(strings.TrimSpace(raw), "/")[0]); perr == nil && ip.Unmap().Is6() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return ip.Unmap().String(), "ipv6", nil
			}
		}
	}
	return "", "", errors.New("目标节点缺少可用地址，无法自动确定诊断协议族")
}

func (s *Service) executeProbeTarget(ctx context.Context, target model.NetProbeTarget, dst *model.Host, persist bool) (*model.NetProbeSample, error) {
	var src *model.Host
	if target.SourceHostID != "" {
		if h, err := s.Meta.GetHost(target.SourceHostID); err == nil {
			src = h
		}
	}
	// 周期性监控探针（及未显式覆盖的通用探测）必须严格遵守目标自身配置的 AddressFamily，
	// 绝不从全局传输规则改测另一协议族，避免 IPv6 监控目标实际拨 IPv4 导致故障失明。
	fam := strings.ToLower(strings.TrimSpace(target.AddressFamily))
	var fixedPolicy model.TransferIPFamily
	switch fam {
	case "ipv6":
		fixedPolicy = model.TransferIPv6
	case "ipv4":
		fixedPolicy = model.TransferIPv4
	default:
		fixedPolicy = model.TransferIPv4
		target.AddressFamily = "ipv4"
	}
	return s.executeProbeTargetWithPolicies(ctx, target, src, dst, persist, fixedPolicy, fixedPolicy, fixedPolicy, false)
}

func (s *Service) executeProbeTargetWithPolicies(
	ctx context.Context,
	target model.NetProbeTarget,
	src, dst *model.Host,
	persist bool,
	directPolicy, segAPolicy, segBPolicy model.TransferIPFamily,
	allowOverrideFamily bool,
) (*model.NetProbeSample, error) {
	origSrc, origDst := src, dst
	// 直连 mTLS 诊断时，若目标无公网入站但源端具备入站（例如公网视角点击家宽节点），自动翻转拨号方向测端到端对称 RTT
	if target.RelayHostID == "" && target.Protocol == model.ProbeTLS && src != nil && dst != nil && !dst.Inbound.Enabled {
		if src.Inbound.Enabled {
			src, dst = dst, src
			target.SourceHostID = src.ID
			target.TargetHostID = dst.ID
			target.TargetAddr = dst.Address
			target.TargetPort = dst.Inbound.AdvertisePort
		} else {
			return nil, errors.New("两端均未开启入站，无法直连")
		}
	}

	if target.TargetPort <= 0 && dst != nil {
		target.TargetPort = dst.Inbound.AdvertisePort
		if target.TargetPort <= 0 {
			target.TargetPort = dst.Inbound.ListenPort
		}
	}

	linkSummary := ""
	peerAddr := ""

	// 仅对直连探测解析目标节点 B 的入站/目标地址；中继探测由 A、B 各自主动外连中继 C，完全不依赖 B 自身域名解析或入站配置（P1）
	if target.RelayHostID == "" {
		if src != nil && dst != nil && s.Sched != nil && (target.Protocol == model.ProbeTLS || target.Protocol == model.ProbeTCP) && dst.Inbound.Enabled {
			dec, derr := s.Sched.SelectTransferLink(ctx, *src, *dst, directPolicy)
			// 直连 mTLS 即时诊断在两端均开启入站时，若默认目标无可用公网/显式入站端点（例如家宽节点仅开了内网入站），
			// 自动评估反向并翻转拨号方向测端到端对称 RTT。
			if !persist && target.Protocol == model.ProbeTLS && src.Inbound.Enabled {
				fwdValid := derr == nil && (dec.Family == model.TransferIPv4 || dec.Family == model.TransferIPv6)
				fwdRank := -1
				if fwdValid {
					fwdRank = directEndpointRank(dst, dec.Addr, dec.Source)
				}
				if !fwdValid || fwdRank < maxDirectEndpointRank {
					revDec, revErr := s.Sched.SelectTransferLink(ctx, *dst, *src, directPolicy)
					revValid := revErr == nil && (revDec.Family == model.TransferIPv4 || revDec.Family == model.TransferIPv6)
					if revValid && (!fwdValid || directEndpointRank(src, revDec.Addr, revDec.Source) > fwdRank) {
						src, dst = dst, src
						target.SourceHostID = src.ID
						target.TargetHostID = dst.ID
						target.TargetPort = dst.Inbound.AdvertisePort
						if target.TargetPort <= 0 {
							target.TargetPort = dst.Inbound.ListenPort
						}
						dec, derr = revDec, nil
					} else if derr != nil && revErr != nil {
						return nil, fmt.Errorf("直连链路决策失败: %w（反向尝试亦失败: %v）", derr, revErr)
					}
				}
			}
			if derr != nil {
				return nil, fmt.Errorf("直连链路决策失败: %w", derr)
			}
			if dec.Family != model.TransferIPv4 && dec.Family != model.TransferIPv6 {
				return nil, fmt.Errorf("控制面无法解析 %s 的可用 A/AAAA 记录，当前 Agent 诊断暂不支持按未知协议族（Auto）执行等价双栈探测，请显式指定 IPv4/IPv6 或检查 DNS 配置", dec.Addr)
			}
			peerAddr = dec.Addr
			if h, _, splitErr := net.SplitHostPort(dec.Addr); splitErr == nil && h != "" {
				target.TargetAddr = h
			}
			if allowOverrideFamily {
				target.AddressFamily = string(dec.Family)
			}
			linkSummary = fmt.Sprintf("直连 · %s", dec.Summary())
		} else {
			if allowOverrideFamily && (target.AddressFamily == "" || target.AddressFamily == string(model.TransferIPAuto)) {
				resolvedAddr, resolvedFam, rerr := resolveDiagnoseAutoFamily(ctx, src, dst, target.TargetAddr)
				if rerr != nil {
					return nil, rerr
				}
				target.TargetAddr = resolvedAddr
				target.AddressFamily = resolvedFam
				linkSummary = fmt.Sprintf("直连 · Auto→%s", strings.ToUpper(resolvedFam))
			} else {
				if target.AddressFamily == "" || target.AddressFamily == string(model.TransferIPAuto) {
					target.AddressFamily = "ipv4"
				}
				if dst != nil {
					target.TargetAddr = resolveHostAddrForFamily(dst, target.TargetAddr, target.AddressFamily)
				}
			}
			if dst != nil && dst.Inbound.Enabled {
				advHost := resolveHostAddrForFamily(dst, dst.Inbound.AdvertiseHost, target.AddressFamily)
				if advHost != "" && target.TargetPort > 0 {
					peerAddr = net.JoinHostPort(advHost, fmt.Sprint(target.TargetPort))
				}
			}
		}
	}

	reqID := fmt.Sprintf("diag_%d", time.Now().UTC().UnixNano())
	req := protocol.ProbeNowReq{
		RequestID: reqID,
		Target:    target,
		PeerAddr:  peerAddr,
	}

	var respErrCh chan error
	if target.RelayHostID != "" {
		rh, err := s.Meta.GetHost(target.RelayHostID)
		if err != nil || !rh.Inbound.Enabled || !rh.Inbound.RelayCapable {
			return nil, errors.New("relay host unavailable or not relay-capable")
		}
		var srcRelayAddr, dstRelayAddr string
		var seg2Fam string
		if src != nil && dst != nil && s.Sched != nil {
			seg1, err := s.Sched.SelectTransferLink(ctx, *src, *rh, segAPolicy)
			if err != nil {
				return nil, fmt.Errorf("中继第一段（%s -> %s）链路决策失败: %w", src.Name, rh.Name, err)
			}
			if seg1.Family != model.TransferIPv4 && seg1.Family != model.TransferIPv6 {
				return nil, fmt.Errorf("中继第一段（%s -> %s）控制面无法解析 %s 的可用 A/AAAA 记录，当前 Agent 诊断暂不支持按未知协议族（Auto）执行等价双栈探测", src.Name, rh.Name, seg1.Addr)
			}
			seg2, err := s.Sched.SelectTransferLink(ctx, *dst, *rh, segBPolicy)
			if err != nil {
				return nil, fmt.Errorf("中继第二段（%s -> %s）链路决策失败: %w", dst.Name, rh.Name, err)
			}
			if seg2.Family != model.TransferIPv4 && seg2.Family != model.TransferIPv6 {
				return nil, fmt.Errorf("中继第二段（%s -> %s）控制面无法解析 %s 的可用 A/AAAA 记录，当前 Agent 诊断暂不支持按未知协议族（Auto）执行等价双栈探测", dst.Name, rh.Name, seg2.Addr)
			}
			srcRelayAddr = seg1.Addr
			dstRelayAddr = seg2.Addr
			seg2Fam = string(seg2.Family)
			if allowOverrideFamily {
				target.AddressFamily = string(seg1.Family)
			}
			linkSummary = fmt.Sprintf("段1 %s · 段2 %s", strings.ToUpper(string(seg1.Family)), strings.ToUpper(string(seg2.Family)))
		} else {
			advHost := rh.Inbound.AdvertiseHost
			if advHost == "" {
				advHost = rh.Address
			}
			advPort := rh.Inbound.AdvertisePort
			if advPort <= 0 {
				advPort = rh.Inbound.ListenPort
			}
			fallbackAddr := net.JoinHostPort(advHost, fmt.Sprint(advPort))
			srcRelayAddr = fallbackAddr
			dstRelayAddr = fallbackAddr
		}
		exp := time.Now().UTC().Add(2 * time.Minute).Unix()

		pA, sigA, pqSigA, err := s.authSignRelay(reqID, "tls_probe", "initiator", target.SourceHostID, dst.ID, rh.ID, exp)
		if err != nil {
			return nil, err
		}
		pB, sigB, pqSigB, err := s.authSignRelay(reqID, "tls_probe", "responder", target.SourceHostID, dst.ID, rh.ID, exp)
		if err != nil {
			return nil, err
		}

		target.RouteMode = model.RouteRelay
		req.Target = target
		req.RelayAddr = srcRelayAddr
		req.RelayTicket = &protocol.SignedRelayTicket{Payload: pA, SigB64: sigA, PQSigB64: pqSigA}

		// 异步唤醒目标节点 B 主动连入中继 C 作为 responder（按段 2 独立地址拨入，穿透 NAT）
		if s.GW == nil {
			return nil, errors.New("agent gateway unavailable")
		}
		respErrCh = make(chan error, 1)
		go func() {
			rResp, rErr := s.GW.TriggerProbeNow(ctx, dst.ID, protocol.ProbeNowReq{
				RequestID: reqID,
				Target: model.NetProbeTarget{
					ID:            "responder",
					Protocol:      model.ProbeTLS,
					AddressFamily: seg2Fam,
					RouteMode:     model.RouteRelay,
				},
				RelayAddr:   dstRelayAddr,
				RelayTicket: &protocol.SignedRelayTicket{Payload: pB, SigB64: sigB, PQSigB64: pqSigB},
			})
			if rErr != nil {
				respErrCh <- rErr
			} else if rResp.Error != "" {
				respErrCh <- errors.New(rResp.Error)
			} else {
				respErrCh <- nil
			}
		}()
		time.Sleep(120 * time.Millisecond)
	}

	if s.GW == nil {
		return nil, errors.New("agent gateway unavailable")
	}
	resp, err := s.GW.TriggerProbeNow(ctx, target.SourceHostID, req)
	if err != nil {
		return nil, err
	}
	if resp.Error != "" {
		resp.Sample.LinkSummary = linkSummary
		return &resp.Sample, errors.New(resp.Error)
	}
	if respErrCh != nil && (resp.Sample.StatusCode == "relay_pair_failed" || resp.Sample.LossPct >= 100) {
		select {
		case rErr := <-respErrCh:
			if rErr != nil {
				resp.Sample.LinkSummary = linkSummary
				return &resp.Sample, fmt.Errorf("对端响应失败: %w", rErr)
			}
		case <-time.After(250 * time.Millisecond):
		}
	}
	resp.Sample.TargetID = target.ID
	if origSrc != nil {
		resp.Sample.SourceID = origSrc.ID
	} else {
		resp.Sample.SourceID = target.SourceHostID
	}
	resp.Sample.RouteMode = target.RouteMode
	resp.Sample.RelayHostID = target.RelayHostID
	resp.Sample.LinkSummary = linkSummary
	if !allowOverrideFamily && target.AddressFamily != "" {
		resp.Sample.Family = target.AddressFamily
	}
	if origDst != nil {
		resp.Sample.TargetHost = origDst.ID
		if resp.Sample.TargetName == "" {
			resp.Sample.TargetName = origDst.Name
		}
	}
	if origSrc != nil && origDst != nil && resp.Sample.LossPct < 100 && resp.Sample.MeanMs > 0 {
		if target.RelayHostID != "" {
			s.recordDiagLatency(origSrc.ID, origDst.ID, target.RelayHostID, segAPolicy, segBPolicy, resp.Sample.MeanMs, "")
		} else {
			s.recordDiagLatency(origSrc.ID, origDst.ID, "", "", "", resp.Sample.MeanMs, model.TransferIPFamily(resp.Sample.Family))
		}
	}
	if persist {
		if s.Metrics != nil {
			_ = s.Metrics.WriteNetProbeSamples(target.SourceHostID, []model.NetProbeSample{resp.Sample})
		}
		if s.Alerts != nil {
			s.Alerts.EvaluateNetProbes(target.SourceHostID, []model.NetProbeSample{resp.Sample})
		}
	}
	return &resp.Sample, nil
}

// StartRelayProbeScheduler 后台周期性编排所有 RouteRelay 目标的经 C 中继 TLS 探测（P1-②）。
func (s *Service) StartRelayProbeScheduler(ctx context.Context) {
	tk := time.NewTicker(15 * time.Second)
	defer tk.Stop()
	lastRun := make(map[string]time.Time)
	sem := make(chan struct{}, 4)

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tk.C:
			if s.GW == nil {
				continue
			}
			targets, err := s.getCachedRelayTLSTargets()
			if err != nil || len(targets) == 0 {
				continue
			}
			for _, t := range targets {
				period := time.Duration(t.ReportPeriodSec) * time.Second
				if period < 15*time.Second {
					period = 30 * time.Second
				}
				if prev, ok := lastRun[t.ID]; ok && now.Sub(prev) < period {
					continue
				}
				if !s.GW.IsOnline(t.SourceHostID) || !s.GW.IsOnline(t.TargetHostID) || !s.GW.IsOnline(t.RelayHostID) {
					continue
				}
				lastRun[t.ID] = now
				target := t
				sem <- struct{}{}
				go func() {
					defer func() { <-sem }()
					dst, err := s.Meta.GetHost(target.TargetHostID)
					if err != nil {
						return
					}
					pCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
					defer cancel()
					_, _ = s.executeProbeTarget(pCtx, target, dst, true)
				}()
			}
		}
	}
}

func (s *Service) authSignRelay(sessID, purpose, role, srcID, dstID, relayID string, exp int64) ([]byte, string, string, error) {
	return s.Auth.SignTicketPayloadWithPQ(protocol.RelayTicket{
		SessionID: sessID, Purpose: purpose, Role: role,
		SrcHostID: srcID, DstHostID: dstID, RelayID: relayID,
		MaxBytes: 1024 * 1024, ExpiresAt: exp,
	})
}
