package domain

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"hostmoon/pkg/model"
)

const publicTraceLimit = 20

// 调用前须按游客门户的来源与对端白名单校验目标。镜像行的观测源由游客选择，不能固定为探测任务的源。
func publicGlobalPeerLink(t model.NetProbeTarget, sourceID string, hosts map[string]model.Host) (string, model.GlobalTraceLink, bool) {
	link, ok := model.GlobalTraceLinkForTarget(t)
	if !ok || !globalTraceMember(hosts[link.A]) || !globalTraceMember(hosts[link.B]) {
		return "", link, false
	}
	switch sourceID {
	case link.A:
		return link.B, link, true
	case link.B:
		return link.A, link, true
	}
	return "", link, false
}

func publicGlobalTracePeer(t model.NetProbeTarget, sourceID string, hosts map[string]model.Host, cfg model.GlobalTraceConfig) (string, string, bool) {
	peer, link, ok := publicGlobalPeerLink(t, sourceID, hosts)
	if !ok || !cfg.Contains(link) {
		return "", "", false
	}
	return peer, link.Family, true
}

// 先从当前可公开的直连目标（含反向镜像）选出每个对端、每个地址族的详情入口，
// 再批查历史取交集。某一族在延迟时间窗内没有样本时，另一族的行仍可进入其历史。
func (s *Service) publicGlobalTraceTargets(sourceID string, allowedTargets map[string]model.NetProbeTarget, hosts map[string]model.Host, cfg model.GlobalTraceConfig) map[string]map[string]string {
	if len(cfg.Links) == 0 {
		return nil
	}
	targets := make(map[string]map[string]string)
	var peers []string
	for _, t := range allowedTargets {
		peer, family, ok := publicGlobalTracePeer(t, sourceID, hosts, cfg)
		if !ok {
			continue
		}
		if targets[peer] == nil {
			targets[peer] = make(map[string]string, 2)
			peers = append(peers, peer)
		}
		// 同一主机对、同一族的不同协议与双向任务共用历史。固定入口，避免 map 遍历顺序影响快照。
		id := publicTargetID(t.ID, string(t.RouteMode), t.RelayHostID)
		if prev := targets[peer][family]; prev == "" || id < prev {
			targets[peer][family] = id
		}
	}
	families, err := s.Meta.GlobalTraceFamilies(sourceID, peers)
	if err != nil || len(families) == 0 {
		return nil
	}
	for peer, ids := range targets {
		for family := range ids {
			if !slices.Contains(families[peer], family) {
				delete(ids, family)
			}
		}
		if len(ids) == 0 {
			delete(targets, peer)
		}
	}
	return targets
}

// 四网追踪按城市、运营商、协议族去重，每组只执行当前的 TCP 目标。
type publicChinaTraceTargets map[string]publicChinaTraceTarget

type publicChinaTraceTarget struct {
	tcp      model.NetProbeTarget
	legacyID string
}

func publicChinaTraceKey(t model.NetProbeTarget) string {
	return normFamilyOrV4(strings.ToLower(strings.TrimSpace(t.AddressFamily))) + "|" + strings.ToUpper(strings.TrimSpace(t.IATA)) + "|" + strings.TrimSpace(t.ISP)
}

func indexPublicChinaTraces(targets []model.NetProbeTarget) publicChinaTraceTargets {
	out := make(publicChinaTraceTargets)
	// 旧采集器按创建时间取该组首项为 ID，后来找到 TCP 项时只替换端口。
	// 只有仍在用、完全同址的前置 ICMP 项可以作旧 TCP 追踪别名。当前目标若有歧义则不建立别名。
	first := make(map[string]model.NetProbeTarget)
	for _, t := range targets {
		family := normFamilyOrV4(strings.ToLower(strings.TrimSpace(t.AddressFamily)))
		if t.ID == "" || t.Category != "china_isp" || strings.TrimSpace(t.ISP) == "" ||
			(family != "ipv4" && family != "ipv6") || !model.IsChinaISPTarget(t) ||
			!isPublicTargetAllowed(t, model.PublicPortalConfig{}) || (t.RouteMode != "" && t.RouteMode != model.RouteDirect) {
			continue
		}
		key := publicChinaTraceKey(t)
		earlier, seen := first[key]
		if !seen {
			first[key] = t
		}
		if t.Protocol != model.ProbeTCP {
			continue
		}
		pair := publicChinaTraceTarget{tcp: t}
		if _, dup := out[key]; !dup && seen && earlier.Protocol == model.ProbeICMP && earlier.SourceHostID == t.SourceHostID &&
			strings.TrimSpace(earlier.TargetAddr) == strings.TrimSpace(t.TargetAddr) && !earlier.StoredUpdate.IsZero() && !t.StoredUpdate.IsZero() {
			pair.legacyID = earlier.ID
			if earlier.StoredUpdate.After(pair.tcp.StoredUpdate) {
				pair.tcp.StoredUpdate = earlier.StoredUpdate
			}
		}
		out[key] = pair
	}
	return out
}

func (targets publicChinaTraceTargets) match(t model.NetProbeTarget, icmpEnabled bool) (publicChinaTraceTarget, bool) {
	pair, ok := targets[publicChinaTraceKey(t)]
	tcp := pair.tcp
	if !ok || t.Category != "china_isp" || t.SourceHostID != tcp.SourceHostID || (t.RouteMode != "" && t.RouteMode != model.RouteDirect) ||
		strings.TrimSpace(t.TargetAddr) != strings.TrimSpace(tcp.TargetAddr) {
		return publicChinaTraceTarget{}, false
	}
	return pair, (t.Protocol == model.ProbeTCP && t.ID == tcp.ID) || (t.Protocol == model.ProbeICMP && icmpEnabled)
}

// PublicNetworkTraces 重新核对已发布的公开 ID 与当前目标，不依赖可能尚未刷新的游客概览或曲线快照。
func (s *Service) PublicNetworkTraces(sourcePublicID, publicTargetID string) (model.PublicNetworkTraceDTO, error) {
	var out model.PublicNetworkTraceDTO
	sourcePublicID, publicTargetID = strings.TrimSpace(sourcePublicID), strings.TrimSpace(publicTargetID)
	if sourcePublicID == "" || publicTargetID == "" {
		return out, fmt.Errorf("%w: source_public_id 和 public_target_id 不能为空", ErrBadRequest)
	}
	s.markPublicAccess()
	gen := s.projGen.Load()
	env := s.newPublicNetworkResolveEnv()
	if !env.pubCfg.Enabled || !env.pubCfg.ShowNetworkTab || (!env.pubCfg.ShowChinaTraces && !env.pubCfg.ShowGlobalTraces) {
		return out, ErrForbidden
	}
	// 沿用目录的全球观测源数量上限，同时支持独立发布的全部四网观测源。
	var sourceID string
	hosts := s.ensurePublicEnvHosts(env)
	for _, host := range publicNetworkSourceHosts(env.orderedUnionIDs, env.chinaSrcSet, hosts) {
		if publicHostID(host.ID) == sourcePublicID && globalTraceMember(host) {
			sourceID = host.ID
			break
		}
	}
	if sourceID == "" {
		return out, ErrForbidden
	}
	t, err := s.resolveCurrentPublicTarget(env, sourceID, publicTargetID, "", "")
	if err != nil || t == nil {
		return out, ErrForbidden
	}
	if model.IsChinaISPTarget(*t) {
		if !env.pubCfg.ShowChinaTraces || !env.chinaSrcSet[sourceID] || !env.hostMap[sourceID].Modules.NetProbe {
			return out, ErrForbidden
		}
		target, ok := indexPublicChinaTraces(env.targetsBySrc[sourceID]).match(*t, env.probeSettings.ChinaISPICMPEnabled)
		if !ok {
			return out, ErrForbidden
		}
		out.Items, err = s.publicChinaTraceHistory(target)
	} else {
		if !env.pubCfg.ShowGlobalTraces || !env.globalSrcSet[sourceID] || !env.pubCfg.ShowMeshInPublic {
			return out, ErrForbidden
		}
		cfg, cfgErr := s.Meta.GetGlobalTraceConfig()
		if cfgErr != nil {
			return out, errors.New("无法读取公开路由配置")
		}
		peer, family, ok := publicGlobalTracePeer(*t, sourceID, env.hostMap, cfg)
		if !ok {
			return out, ErrForbidden
		}
		out.Items, err = s.publicGlobalTraceHistory(sourceID, peer, family)
	}
	if s.projGen.Load() != gen {
		return model.PublicNetworkTraceDTO{}, ErrForbidden
	}
	if err != nil {
		return model.PublicNetworkTraceDTO{}, errors.New("无法读取公开路由历史")
	}
	return out, nil
}

func (s *Service) publicChinaTraceHistory(target publicChinaTraceTarget) ([]model.PublicTraceRoundDTO, error) {
	records, err := s.Meta.ListNetTraceHistoryForTarget(target.tcp, target.legacyID, publicTraceLimit)
	if err != nil {
		return nil, err
	}
	items := make([]model.PublicTraceRoundDTO, 0, len(records))
	for _, rec := range records {
		status := "failed"
		if rec.Success {
			status = "observed"
			if len(rec.Hops) > 0 && !slices.ContainsFunc(rec.Hops, func(h model.TraceHop) bool { return !h.Timeout }) {
				status = "timeout"
			}
		}
		items = append(items, model.PublicTraceRoundDTO{
			CollectedAt: rec.CollectedAt,
			Forward:     publicTraceDirection(status, rec.HopCount, rec.FinalRTTMs, rec.Hops),
		})
	}
	return items, nil
}

func (s *Service) publicGlobalTraceHistory(sourceID, peerID, family string) ([]model.PublicTraceRoundDTO, error) {
	rounds, err := s.Meta.ListGlobalTraces(sourceID, peerID, family, publicTraceLimit)
	if err != nil {
		return nil, err
	}
	items := make([]model.PublicTraceRoundDTO, 0, len(rounds))
	for _, round := range rounds {
		reverse := publicGlobalTraceDirection(round.Reverse)
		items = append(items, model.PublicTraceRoundDTO{
			CollectedAt: round.CollectedAt,
			Forward:     publicGlobalTraceDirection(round.Forward),
			Reverse:     &reverse,
		})
	}
	return items, nil
}

func publicGlobalTraceDirection(d model.GlobalTraceDirection) model.PublicTraceDirectionDTO {
	status := d.Status
	switch status {
	case "reached", "partial", "timeout", "failed", "unavailable":
	default:
		status = "unavailable"
	}
	out := publicTraceDirection(status, d.HopCount, d.FinalRTTMs, d.Hops)
	// 脱敏视图只允许枚举值，不把历史自由文本或端口回传给游客。
	switch d.Protocol {
	case "udp", "icmp":
		out.Protocol = d.Protocol
	}
	out.UsedPublicEgress = d.UsedPublicEgress
	return out
}

func publicTraceDirection(status string, count int, finalRTT float64, hops []model.TraceHop) model.PublicTraceDirectionDTO {
	out := model.PublicTraceDirectionDTO{
		Protocol: "tcp", Status: status, HopCount: count, FinalRTTMs: finalRTT,
		Hops: make([]model.PublicTraceHopDTO, len(hops)),
	}
	for i, h := range hops {
		hop := model.PublicTraceHopDTO{TTL: h.TTL, RTTMs: h.RTTMs, LossPct: h.LossPct, Timeout: h.Timeout}
		if !h.Timeout {
			hop.IP = publicTraceIP(h.IP)
			if hop.IP != "" {
				hop.ASN = publicTraceASN(h.ASN)
			}
		}
		out.Hops[i] = hop
	}
	return out
}

func publicTraceASN(raw string) string {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "AS"))
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || n == 0 {
		return ""
	}
	return strconv.FormatUint(n, 10)
}

func publicTraceIP(raw string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || prefixCGNAT.Contains(addr) || prefixBench.Contains(addr) {
		return ""
	}
	if addr.Is4() {
		b := addr.As4()
		if b[0] == 0 || b[0] >= 240 {
			return ""
		}
		return fmt.Sprintf("%d.%d.*.*", b[0], b[1])
	}
	b := addr.As16()
	return fmt.Sprintf("%x:%x:*:*:*:*:*:*", uint16(b[0])<<8|uint16(b[1]), uint16(b[2])<<8|uint16(b[3]))
}
