package domain

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

// stripPublicNetworkAlertsHealth 在管理员关闭「游客页展示网络状态告警」时，剥离一切异常告警态与诊断原因，仅保留中性延迟基线供图表虚线参考。
func stripPublicNetworkAlertsHealth(h *model.NetLinkHealthDTO) *model.NetLinkHealthDTO {
	if h == nil {
		return nil
	}
	st := model.LinkHealthHealthy
	if h.State == model.LinkHealthUnknown || h.State == "" {
		st = h.State
	}
	return &model.NetLinkHealthDTO{
		State:          st,
		FlowState:      st,
		Suppressed:     true,
		SuppressReason: "public_alerts_hidden",
		BaselineP50Ms:  h.BaselineP50Ms,
		BaselineMADMs:  h.BaselineMADMs,
	}
}

// stripBackbonePublicAlerts 在关闭游客页网络状态告警时清除全球骨干拓扑全部异常状态（保留物理延迟数值）。
func stripBackbonePublicAlerts(bb *model.BackboneTopologyDTO) {
	if bb == nil {
		return
	}
	for i := range bb.Edges {
		if bb.Edges[i].State != "" && bb.Edges[i].State != model.LinkHealthUnknown {
			bb.Edges[i].State = model.LinkHealthHealthy
		}
		if bb.Edges[i].FlowState != "" && bb.Edges[i].FlowState != model.LinkHealthUnknown {
			bb.Edges[i].FlowState = model.LinkHealthHealthy
		}
		bb.Edges[i].Suppressed = true
		bb.Edges[i].SuppressReason = "public_alerts_hidden"
		bb.Edges[i].Stretch = 0
	}
}

// compactPublicHealth 精简游客端健康/被范围抑制链路的非异常诊断细节字段（返回新副本，绝不修改共享缓存指针）。
func compactPublicHealth(h *model.NetLinkHealthDTO) *model.NetLinkHealthDTO {
	if h == nil {
		return nil
	}
	if h.SuppressReason == "scope_filtered" {
		cp := &model.NetLinkHealthDTO{
			State:          h.State,
			FlowState:      h.FlowState,
			Suppressed:     h.Suppressed,
			SuppressReason: h.SuppressReason,
		}
		return cp
	}
	if h.State == model.LinkHealthHealthy && !h.Suppressed && len(h.Reasons) == 0 &&
		(h.FlowState == "" || h.FlowState == model.LinkHealthHealthy) {
		return &model.NetLinkHealthDTO{
			State:         h.State,
			BaselineP50Ms: h.BaselineP50Ms,
			Ratio:         h.Ratio,
		}
	}
	cp := *h
	if len(h.Reasons) > 0 {
		cp.Reasons = append([]string(nil), h.Reasons...)
	}
	return &cp
}

// isPublicSourceHostAllowed 统一判定观测源主机是否具备游客公开资格（目录、快照、单源与 series 共用，G2）。
func isPublicSourceHostAllowed(h model.Host) bool {
	return strings.TrimSpace(h.ID) != "" && h.Status != model.HostStatusRetired
}

func dedupeHostIDs(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		id := strings.TrimSpace(item)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// NormalizePublicPortalConfig 清洗并规范化游客门户的中国四网与全球网络观测节点独立白名单与默认开关。
func NormalizePublicPortalConfig(pub *model.PublicPortalConfig) {
	if pub == nil {
		return
	}
	pub.PublicChinaSourceHostIDs = dedupeHostIDs(pub.PublicChinaSourceHostIDs)
	pub.PublicGlobalSourceHostIDs = dedupeHostIDs(pub.PublicGlobalSourceHostIDs)
	pub.NetworkSourcesSplit = true
	defaultNetworkAlerts(pub)
}

// resolvePublicNetworkSourceSets 解析中国四网与全球网络各自授权公开的观测节点集合及保序并集。
func resolvePublicNetworkSourceSets(pubCfg model.PublicPortalConfig) (orderedUnion []string, chinaSet map[string]bool, globalSet map[string]bool) {
	chinaSet = make(map[string]bool)
	globalSet = make(map[string]bool)
	chinaIDs := dedupeHostIDs(pubCfg.PublicChinaSourceHostIDs)
	globalIDs := dedupeHostIDs(pubCfg.PublicGlobalSourceHostIDs)
	for _, id := range chinaIDs {
		chinaSet[id] = true
	}
	for _, id := range globalIDs {
		globalSet[id] = true
	}
	combined := make([]string, 0, len(chinaIDs)+len(globalIDs))
	combined = append(combined, chinaIDs...)
	combined = append(combined, globalIDs...)
	orderedUnion = dedupeHostIDs(combined)
	return orderedUnion, chinaSet, globalSet
}

// The legacy global view is capped at 24 sources. Include every explicitly published China return source.
func publicNetworkSourceHosts(ordered []string, chinaSet map[string]bool, hostMap map[string]model.Host) []model.Host {
	sources := make([]model.Host, 0, len(ordered))
	for _, id := range ordered {
		host, ok := hostMap[id]
		if !ok || !isPublicSourceHostAllowed(host) || (len(sources) >= 24 && !chinaSet[id]) {
			continue
		}
		sources = append(sources, host)
	}
	return sources
}

func isMeshTarget(t model.NetProbeTarget) bool {
	return strings.EqualFold(strings.TrimSpace(t.Category), "mesh") || strings.TrimSpace(t.TargetHostID) != ""
}

// isPublicTargetAllowed 统一判定探测目标本身是否满足游客门户发布基础条件（P1-11 / G2）。
func isPublicTargetAllowed(t model.NetProbeTarget, pubCfg model.PublicPortalConfig) bool {
	if !t.Enabled {
		return false
	}
	if t.RouteMode == model.RouteRelay || t.RelayHostID != "" {
		return false
	}
	if model.IsChinaISPTarget(t) {
		if _, ok := geo.ChinaProbeCityByIATA(t.IATA); !ok || geo.ChinaProbeASN(inferChinaISP(t)) == "" {
			return false
		}
		if strings.TrimSpace(t.TargetAddr) == "" || (t.Protocol != model.ProbeICMP && (t.TargetPort < 1 || t.TargetPort > 65535)) {
			return false
		}
	}
	if isMeshTarget(t) && !pubCfg.ShowMeshInPublic {
		return false
	}
	return true
}

// isPublicMeshPeerAllowed 统一判定某台纳管主机是否允许作为游客「全球网络」节点互测的对端展示。
// 始终排除 ops-lite 与已退役主机；若开启 GlobalMeshOnlySelected，严格限定在全球网络白名单内；
// 否则放行已公开展示（public.visible=true）或在独立模式下被管理员显式勾选进全球网络白名单的主机（均经 safePublicHostAlias 脱敏）。
func isPublicMeshPeerAllowed(peerHost model.Host, pubCfg model.PublicPortalConfig, globalSet map[string]bool) bool {
	if strings.TrimSpace(peerHost.ID) == "" ||
		peerHost.Profile == model.ProfileOpsLite ||
		peerHost.Status == model.HostStatusRetired {
		return false
	}
	inGlobal := globalSet != nil && globalSet[peerHost.ID]
	if pubCfg.GlobalMeshOnlySelected {
		return inGlobal
	}
	split := pubCfg.NetworkSourcesSplit || len(pubCfg.PublicChinaSourceHostIDs) > 0 || len(pubCfg.PublicGlobalSourceHostIDs) > 0
	return peerHost.Public.Visible || (split && inGlobal)
}

// isPublicTargetAllowedForSource 在基础条件之上，对节点互测（Mesh / 指向纳管主机）目标严格核验对端主机
// 满足 isPublicMeshPeerAllowed（防止未公开且未列入全球白名单的内部/家用节点泄露）。
func isPublicTargetAllowedForSource(t model.NetProbeTarget, srcID string, pubCfg model.PublicPortalConfig, hostMap map[string]model.Host, globalSet map[string]bool) bool {
	if !isPublicTargetAllowed(t, pubCfg) {
		return false
	}
	if !isMeshTarget(t) {
		return true
	}
	var peerID string
	switch {
	case t.SourceHostID == srcID:
		peerID = strings.TrimSpace(t.TargetHostID)
	case t.TargetHostID == srcID:
		peerID = strings.TrimSpace(t.SourceHostID)
	default:
		return false
	}
	if peerID == "" {
		return false
	}
	peerHost, ok := hostMap[peerID]
	if !ok || !isPublicMeshPeerAllowed(peerHost, pubCfg, globalSet) {
		return false
	}
	return true
}

func publicTargetID(targetID, routeMode, relayID string) string {
	return "ptgt_" + storage.SHA256Hex("target|" + targetID + "|" + routeMode + "|" + relayID)[:10]
}

// 非纳管目标以当前配置的公开名称为准。管理端未填写名称时会用地址代填，
// 此时不要把域名或历史样本中记录的旧名称公开给游客。
func publicProbeTargetName(t model.NetProbeTarget) string {
	name := strings.TrimSpace(t.Name)
	addr := strings.TrimSuffix(strings.TrimSpace(t.TargetAddr), ".")
	if strings.EqualFold(strings.TrimSuffix(name, "."), addr) || (strings.Contains(addr, ".") && strings.Contains(strings.ToLower(name), strings.ToLower(addr))) {
		name = ""
	}
	if name != "" && !containsSensitiveIdentifier(name) {
		return name
	}
	if model.IsChinaISPTarget(t) {
		if city, ok := geo.ChinaProbeCityByIATA(t.IATA); ok {
			return city.Name + inferChinaISP(t)
		}
	}
	if loc, ok := geo.Lookup(t.IATA); ok {
		return loc.IATA
	}
	return "Node"
}

func buildMirroredPeerRank(peer model.Host, t model.NetProbeTarget, pt NetworkTargetRank) NetworkTargetRank {
	m := pt
	m.TargetHost = peer.ID
	m.TargetName = peer.Name
	iata := peer.IATA
	region := peer.Region
	lat, lon := peer.Lat, peer.Lon
	city := iata
	if loc, ok := geo.Lookup(iata); ok {
		city = loc.Flag + " " + loc.City + " (" + loc.IATA + ")"
		if lat == 0 && lon == 0 {
			lat, lon = loc.Lat, loc.Lon
		}
		if region == "" {
			region = string(loc.Region)
		}
	}
	if region == "" {
		region = "OTHER"
	}
	m.Category = t.Category
	m.IATA = iata
	m.Region = region
	m.City = city
	m.Lat = lat
	m.Lon = lon
	return m
}

// projectPublicNetwork 仅按门户授权的观测源生成脱敏目录及曲线反查索引。
func (s *Service) projectPublicNetwork(proj *model.PublicProjectionV1, idx *publicProjectionIndex, pubCfg model.PublicPortalConfig, hosts []model.Host, globalTraces model.GlobalTraceConfig) {
	if !pubCfg.ShowNetworkTab {
		return
	}
	orderedUnionIDs, chinaSrcSet, globalSrcSet := resolvePublicNetworkSourceSets(pubCfg)
	if len(orderedUnionIDs) == 0 {
		return
	}
	now := proj.GeneratedAt
	showNetAlerts := proj.Config.ShowNetworkAlerts
	hostMap := make(map[string]model.Host, len(hosts))
	for _, h := range hosts {
		hostMap[h.ID] = h
	}

	orderedSrcs := publicNetworkSourceHosts(orderedUnionIDs, chinaSrcSet, hostMap)

	probeSettings := s.getNetworkProbeSettingsOrDefault()
	chinaICMPEnabled := probeSettings.ChinaISPICMPEnabled
	anomalyPremiumOnly := probeSettings.AnomalyPremiumThreeISPOnly
	anomalySensitivity := model.NormalizeAnomalySensitivity(probeSettings.AnomalySensitivity)
	idx.chinaICMPEnabled = chinaICMPEnabled

	allTargets, _ := s.Meta.ListNetProbeTargets("")
	targetsBySrc := make(map[string][]model.NetProbeTarget, len(orderedSrcs))
	incomingByDst := make(map[string][]model.NetProbeTarget, len(orderedSrcs))
	for _, t := range allTargets {
		targetsBySrc[t.SourceHostID] = append(targetsBySrc[t.SourceHostID], t)
		if t.SourceHostID != "" && t.TargetHostID != "" && t.SourceHostID != t.TargetHostID {
			incomingByDst[t.TargetHostID] = append(incomingByDst[t.TargetHostID], t)
		}
	}

	fromMs, toMs := alignRelativeWindow15s(now.UnixMilli(), 6*3600*1000)
	slots := make([]*model.PublicNetworkDTO, len(orderedSrcs))
	var bbMu sync.Mutex
	var idxMu sync.Mutex
	bbSeeds := make(map[string]backboneNodeSeed, len(orderedSrcs))
	bbSamples := make([]backboneSample, 0, len(orderedSrcs)*8)
	for _, h := range hosts {
		if !globalSrcSet[h.ID] && !h.Public.Visible {
			continue
		}
		if h.Lat != 0 || h.Lon != 0 {
			pid := publicHostID(h.ID)
			bbSeeds[pid] = backboneNodeSeed{
				ID:     pid,
				Name:   safePublicHostAlias(h, pid),
				IATA:   strings.ToUpper(strings.TrimSpace(h.IATA)),
				Region: h.Region,
				Lat:    h.Lat,
				Lon:    h.Lon,
			}
		}
	}
	// 第一阶段：每公开源仅扫自身出向数据一次（纯四网源走 netScopeChinaOnly，所有源 skipMirrors & skipHealthGroups），消除 O(N²) 镜像回扫。
	ovSlots := make([]*NetworkOverviewResp, len(orderedSrcs))
	scannedGlobalSet := make(map[string]struct{}, len(orderedSrcs))
	for _, sh := range orderedSrcs {
		if globalSrcSet[sh.ID] {
			scannedGlobalSet[sh.ID] = struct{}{}
		}
	}
	runBounded(len(orderedSrcs), 4, func(i int) {
		srcHost := orderedSrcs[i]
		allowChina := chinaSrcSet[srcHost.ID]
		allowGlobal := globalSrcSet[srcHost.ID]
		opts := networkOverviewOpts{
			skipMirrors:      true,
			skipHealthGroups: true,
		}
		if allowChina && !allowGlobal {
			opts.targetScope = netScopeChinaOnly
		}
		ov, err := s.getNetworkOverviewInternalWithOpts(nil, srcHost.ID, "", "", fromMs, toMs, hostMap, allTargets, opts)
		if err == nil && ov != nil {
			ovSlots[i] = ov
		}
	})

	// 第二阶段：若存在未包含于 scannedGlobalSet 中但允许镜像的外部/纯四网源，每个外部对端源仅以 netScopePeerOnly 补扫一次。
	peerOvBySrcID := make(map[string]*NetworkOverviewResp, len(orderedSrcs))
	for i, sh := range orderedSrcs {
		if globalSrcSet[sh.ID] && ovSlots[i] != nil {
			peerOvBySrcID[sh.ID] = ovSlots[i]
		}
	}
	if pubCfg.ShowMeshInPublic {
		extSeen := make(map[string]struct{})
		var extPeerIDs []string
		for _, sh := range orderedSrcs {
			if !globalSrcSet[sh.ID] {
				continue
			}
			for _, t := range incomingByDst[sh.ID] {
				if !t.Enabled || t.RouteMode == model.RouteRelay || t.RelayHostID != "" {
					continue
				}
				if _, scanned := scannedGlobalSet[t.SourceHostID]; scanned {
					continue
				}
				if _, exists := hostMap[t.SourceHostID]; !exists {
					continue
				}
				if !isPublicTargetAllowedForSource(t, sh.ID, pubCfg, hostMap, globalSrcSet) {
					continue
				}
				if _, dup := extSeen[t.SourceHostID]; !dup {
					extSeen[t.SourceHostID] = struct{}{}
					extPeerIDs = append(extPeerIDs, t.SourceHostID)
				}
			}
		}
		if len(extPeerIDs) > 0 {
			extSlots := make([]*NetworkOverviewResp, len(extPeerIDs))
			peerOpts := networkOverviewOpts{
				targetScope:      netScopePeerOnly,
				skipMirrors:      true,
				skipHealthGroups: true,
			}
			runBounded(len(extPeerIDs), 4, func(i int) {
				ov, err := s.getNetworkOverviewInternalWithOpts(nil, extPeerIDs[i], "", "", fromMs, toMs, hostMap, allTargets, peerOpts)
				if err == nil && ov != nil {
					extSlots[i] = ov
				}
			})
			for i, pid := range extPeerIDs {
				if extSlots[i] != nil {
					peerOvBySrcID[pid] = extSlots[i]
				}
			}
		}
	}

	// 预索引已扫描对端源的直连出向 peer 排行，供第三阶段 O(1) 内存拼补反向镜像。
	type peerTargetKey struct {
		srcID    string
		targetID string
	}
	outgoingDirectByTarget := make(map[peerTargetKey][]NetworkTargetRank)
	for peerID, pov := range peerOvBySrcID {
		for _, pt := range pov.TargetRanking {
			if pt.TargetHost == "" || pt.RouteMode == model.RouteRelay || pt.RelayHostID != "" {
				continue
			}
			pk := peerTargetKey{srcID: peerID, targetID: pt.TargetID}
			outgoingDirectByTarget[pk] = append(outgoingDirectByTarget[pk], pt)
		}
	}

	runBounded(len(orderedSrcs), 4, func(i int) {
		srcHost := orderedSrcs[i]
		netOv := ovSlots[i]
		if netOv == nil {
			return
		}
		srcID := srcHost.ID
		allowChina := chinaSrcSet[srcID]
		allowGlobal := globalSrcSet[srcID]
		targets := targetsBySrc[srcID]
		allowedTargets := make(map[string]model.NetProbeTarget, len(targets))
		for _, t := range targets {
			isChina := model.IsChinaISPTarget(t)
			if isChina && (!allowChina || !srcHost.Modules.NetProbe) {
				continue
			}
			if !isChina && !allowGlobal {
				continue
			}
			if isPublicTargetAllowedForSource(t, srcID, pubCfg, hostMap, globalSrcSet) {
				allowedTargets[t.ID] = t
			}
		}
		targetRanking := netOv.TargetRanking
		if allowGlobal && pubCfg.ShowMeshInPublic {
			inList := incomingByDst[srcID]
			if len(inList) > 0 {
				directKeys := make(map[peerProtoFamKey]struct{}, len(netOv.TargetRanking))
				for _, pt := range netOv.TargetRanking {
					if pt.TargetHost != "" {
						directKeys[peerProtoFamKey{hostID: pt.TargetHost, proto: pt.Protocol, family: normFamilyOrV4(pt.Family)}] = struct{}{}
					}
				}
				var mirrored []NetworkTargetRank
				for _, t := range inList {
					if !isPublicTargetAllowedForSource(t, srcID, pubCfg, hostMap, globalSrcSet) {
						continue
					}
					allowedTargets[t.ID] = t
					if !t.Enabled || t.RouteMode == model.RouteRelay || t.RelayHostID != "" {
						continue
					}
					pk := peerProtoFamKey{hostID: t.SourceHostID, proto: t.Protocol, family: normFamilyOrV4(t.AddressFamily)}
					if _, already := directKeys[pk]; already {
						continue
					}
					peer, ok := hostMap[t.SourceHostID]
					if !ok {
						continue
					}
					for _, pt := range outgoingDirectByTarget[peerTargetKey{srcID: t.SourceHostID, targetID: t.ID}] {
						if pt.TargetHost != srcID {
							continue
						}
						if pt.RouteMode != "" && pt.RouteMode != model.RouteDirect {
							continue
						}
						mirrored = append(mirrored, buildMirroredPeerRank(peer, t, pt))
					}
				}
				if len(mirrored) > 0 {
					mergedRanks := make([]NetworkTargetRank, 0, len(netOv.TargetRanking)+len(mirrored))
					mergedRanks = append(mergedRanks, netOv.TargetRanking...)
					mergedRanks = append(mergedRanks, mirrored...)
					sort.Slice(mergedRanks, func(a, b int) bool { return netRankBetter(mergedRanks[a], mergedRanks[b]) })
					targetRanking = mergedRanks
				}
			}
		}
		srcPubID := publicHostID(srcHost.ID)
		if len(allowedTargets) > 0 || allowChina || allowGlobal {
			idxMu.Lock()
			idx.allowedSourcePubIDs[srcPubID] = struct{}{}
			for _, t := range allowedTargets {
				if !chinaICMPEnabled && model.IsChinaISPICMPTarget(t) {
					continue
				}
				ptID := publicTargetID(t.ID, string(t.RouteMode), t.RelayHostID)
				rk := srcPubID + "|" + ptID
				idx.seriesTargets[rk] = append(idx.seriesTargets[rk], t)
			}
			idxMu.Unlock()
		}

		// 复用 5m TTL + TraceGen 脱敏途经点缓存（与管理端共享 0 IO，严禁含 IP / 主机名）
		var traceByKey map[string]cachedTraceSummary
		if allowChina {
			traceByKey = s.getHostTraceSummaries(srcHost)
		}

		pubNet := model.PublicNetworkDTO{
			SourcePublicID:             srcPubID,
			SourceAlias:                safePublicHostAlias(srcHost, srcPubID),
			SourceIATA:                 srcHost.IATA,
			SourceRegion:               srcHost.Region,
			SourceLat:                  srcHost.Lat,
			SourceLon:                  srcHost.Lon,
			AllowChinaISP:              allowChina,
			AllowGlobalNet:             allowGlobal,
			AnomalyPremiumThreeISPOnly: anomalyPremiumOnly,
			AnomalySensitivity:         anomalySensitivity,
			Protocol:                   netOv.Protocol,
			Family:                     netOv.Family,
			ChinaISP:                   make([]model.PublicChinaISPCellDTO, 0),
			RegionStats:                make([]model.PublicRegionStatDTO, 0),
			CityRanking:                make([]model.PublicNetPointDTO, 0, len(netOv.CityRanking)),
			TargetRanking:              make([]model.PublicNetPointDTO, 0, len(netOv.TargetRanking)),
		}

		rankByComposite := make(map[string]NetworkTargetRank, len(targetRanking))
		rankByTargetID := make(map[string]NetworkTargetRank, len(targetRanking))
		for _, pt := range targetRanking {
			if _, ok := allowedTargets[pt.TargetID]; !ok {
				continue
			}
			ck := pt.TargetID + "|" + string(pt.Protocol) + "|" + pt.Family
			rankByComposite[ck] = pt
			if _, ok := rankByTargetID[pt.TargetID]; !ok {
				rankByTargetID[pt.TargetID] = pt
			}
		}

		// 组装中国四网（已配置城市 × 运营商 × IPv4/IPv6 × TCP/ICMP）脱敏格子（仅当 allowChina=true）
		if allowChina && srcHost.Modules.NetProbe {
			traceTargets := indexPublicChinaTraces(targets)
			for _, t := range targets {
				if _, allowed := allowedTargets[t.ID]; !allowed || !model.IsChinaISPTarget(t) {
					continue
				}
				if !chinaICMPEnabled && model.IsChinaISPICMPTarget(t) {
					continue
				}
				city, ok := geo.ChinaProbeCityByIATA(t.IATA)
				if !ok {
					continue
				}
				iata := city.IATA
				isp := inferChinaISP(t)
				fam := strings.ToLower(strings.TrimSpace(t.AddressFamily))
				if fam != "ipv6" {
					fam = "ipv4"
				}
				ck := t.ID + "|" + string(t.Protocol) + "|" + fam
				rk, hasRk := rankByComposite[ck]
				if !hasRk {
					rk, hasRk = rankByTargetID[t.ID]
				}
				cityName := city.Name
				cell := model.PublicChinaISPCellDTO{
					PublicTargetID: publicTargetID(t.ID, string(t.RouteMode), t.RelayHostID),
					Name:           fmt.Sprintf("%s%s (%s)", cityName, isp, strings.ToUpper(fam)),
					City:           cityName,
					IATA:           iata,
					ISP:            isp,
					Protocol:       t.Protocol,
					Family:         fam,
					Port:           t.TargetPort,
				}
				if hasRk {
					cell.MeanMs = rk.MeanMs
					cell.P50Ms = rk.P50Ms
					cell.P95Ms = rk.P95Ms
					cell.MinMs = rk.MinMs
					cell.MaxMs = rk.MaxMs
					cell.StdDevMs = rk.StdDevMs
					cell.LossPct = rk.LossPct
					cell.AvailPct = rk.AvailPct
					cell.SampleCount = rk.SampleCount
					cell.Status = rk.Status
					cell.LastTsMs = rk.LastTsMs
					cell.Live = rk.Live
					cell.Health = rk.Health
				}
				if pair, matched := traceTargets.match(t, chinaICMPEnabled); matched {
					cell.TraceEnabled = pubCfg.ShowChinaTraces && globalTraceMember(srcHost)
					if tr, ok := traceByKey[fam+"|"+iata+"|"+isp]; ok && tr.public.matches(pair, tr.CollectedAt) {
						cell.RouteLabel = tr.public.label
						cell.RoutePath = tr.public.path
						cell.RouteDetail = tr.public.detail
						cell.RouteTier = tr.public.tier
						cell.HopCount = tr.HopCount
						cell.RouteWaypoints = tr.public.waypoints
					}
				}
				pubNet.ChinaISP = append(pubNet.ChinaISP, cell)
				pubNet.HasChinaISP = true
			}
		}

		var globalTraceTargets map[string]map[string]string
		if allowGlobal && pubCfg.ShowGlobalTraces && pubCfg.ShowMeshInPublic && len(targetRanking) > 0 {
			globalTraceTargets = s.publicGlobalTraceTargets(srcID, allowedTargets, hostMap, globalTraces)
		}
		mapPoint := func(pt NetworkTargetRank) (model.PublicNetPointDTO, bool) {
			tgt, allowed := allowedTargets[pt.TargetID]
			if !allowed {
				return model.PublicNetPointDTO{}, false
			}
			cat := tgt.Category
			isp := tgt.ISP
			if cat == "" && pt.TargetHost != "" {
				cat = "mesh"
			}
			ptPubID := publicTargetID(pt.TargetID, string(pt.RouteMode), pt.RelayHostID)
			var name, peerPublicID string
			var traceTargets map[string]string
			traceEnabled := false
			if pt.TargetHost != "" {
				th, ok := hostMap[pt.TargetHost]
				if !ok || !isPublicMeshPeerAllowed(th, pubCfg, globalSrcSet) {
					return model.PublicNetPointDTO{}, false
				}
				pubID := publicHostID(th.ID)
				name = safePublicHostAlias(th, pubID)
				if peer, link, ok := publicGlobalPeerLink(tgt, srcID, hostMap); ok && peer == pt.TargetHost &&
					(pt.RouteMode == "" || pt.RouteMode == model.RouteDirect) && pt.RelayHostID == "" {
					peerPublicID = pubID
					traceTargets = globalTraceTargets[peer]
					traceEnabled = link.Family == normFamilyOrV4(pt.Family) && pt.Protocol == tgt.Protocol &&
						pt.RouteMode == tgt.RouteMode && globalTraces.Contains(link)
				}
			} else {
				name = publicProbeTargetName(tgt)
			}
			return model.PublicNetPointDTO{
				PublicTargetID: ptPubID,
				PeerPublicID:   peerPublicID,
				TraceTargets:   traceTargets,
				TraceEnabled:   traceEnabled,
				TargetName:     name,
				Category:       cat,
				Region:         pt.Region,
				IATA:           pt.IATA,
				City:           pt.City,
				ISP:            isp,
				Lat:            pt.Lat,
				Lon:            pt.Lon,
				Protocol:       pt.Protocol,
				Family:         pt.Family,
				RouteMode:      pt.RouteMode,
				ViaRelay:       pt.RouteMode == model.RouteRelay || pt.RelayHostID != "",
				P50Ms:          pt.P50Ms,
				P95Ms:          pt.P95Ms,
				MeanMs:         pt.MeanMs,
				MinMs:          pt.MinMs,
				MaxMs:          pt.MaxMs,
				StdDevMs:       pt.StdDevMs,
				LossPct:        pt.LossPct,
				AvailPct:       pt.AvailPct,
				Coverage:       pt.Coverage,
				SampleCount:    pt.SampleCount,
				Status:         pt.Status,
				LastTsMs:       pt.LastTsMs,
				Live:           pt.Live,
				Health:         pt.Health,
			}, true
		}
		if allowGlobal {
			localBB := make([]backboneSample, 0, len(targetRanking))
			for _, pt := range targetRanking {
				if mapped, ok := mapPoint(pt); ok {
					pubNet.TargetRanking = append(pubNet.TargetRanking, mapped)
					if pt.TargetHost != "" && pt.TargetHost != srcID &&
						pt.RouteMode != model.RouteRelay && pt.RelayHostID == "" &&
						pt.Status != "icmp_unavailable" {
						dstPubID := publicHostID(pt.TargetHost)
						localBB = append(localBB, makeBackboneSample(srcPubID, dstPubID, pt))
					}
				}
			}
			if len(localBB) > 0 {
				bbMu.Lock()
				bbSamples = append(bbSamples, localBB...)
				bbMu.Unlock()
			}
		}
		pubNet.HasGlobalNet = allowGlobal && len(pubNet.TargetRanking) > 0
		// 仅基于当前允许发布的目标集合重算 CityRanking、RegionStats 与全局摘要，确保与过滤后的目标完全一致（G2）
		type pubRegAcc struct {
			cnt     int
			p50Sum  float64
			p50Cnt  int
			p95Sum  float64
			p95Cnt  int
			lossSum float64
		}
		pubRegions := make(map[string]*pubRegAcc)
		pubCitySeen := make(map[string]struct{})
		pubCityBest := make(map[string]model.PublicNetPointDTO)
		var gAvgSum, gP50Sum float64
		var gAvgCnt, gP50Cnt int
		for _, item := range pubNet.TargetRanking {
			if item.Status == "icmp_unavailable" {
				continue
			}
			if item.MeanMs > 0 {
				gAvgSum += item.MeanMs
				gAvgCnt++
			}
			if item.P50Ms > 0 {
				gP50Sum += item.P50Ms
				gP50Cnt++
			}
			if item.City != "" {
				pubCitySeen[item.City] = struct{}{}
				if _, exists := pubCityBest[item.City]; !exists {
					// TargetRanking 已按 netRankBetter 排序，首个即为该城市最佳点
					pubCityBest[item.City] = item
				}
			}
			reg := item.Region
			if reg == "" {
				reg = "OTHER"
			}
			ra, ok := pubRegions[reg]
			if !ok {
				ra = &pubRegAcc{}
				pubRegions[reg] = ra
			}
			ra.cnt++
			if item.P50Ms > 0 {
				ra.p50Sum += item.P50Ms
				ra.p50Cnt++
			}
			if item.P95Ms > 0 {
				ra.p95Sum += item.P95Ms
				ra.p95Cnt++
			}
			ra.lossSum += item.LossPct
		}
		for _, item := range pubNet.TargetRanking {
			if item.City != "" {
				if best, ok := pubCityBest[item.City]; ok && best.PublicTargetID == item.PublicTargetID {
					// 对端标识和路由入口只随目标排行发布，城市排行也省略重复的 Live / Health。
					best.PeerPublicID = ""
					best.TraceTargets = nil
					best.Live = nil
					best.Health = nil
					pubNet.CityRanking = append(pubNet.CityRanking, best)
					delete(pubCityBest, item.City)
				}
			}
		}
		for reg, ra := range pubRegions {
			avgP50 := 0.0
			if ra.p50Cnt > 0 {
				avgP50 = ra.p50Sum / float64(ra.p50Cnt)
			}
			avgP95 := 0.0
			if ra.p95Cnt > 0 {
				avgP95 = ra.p95Sum / float64(ra.p95Cnt)
			}
			pubNet.RegionStats = append(pubNet.RegionStats, model.PublicRegionStatDTO{
				Region:     reg,
				NodeCount:  ra.cnt,
				AvgP50Ms:   round2(avgP50),
				AvgP95Ms:   round2(avgP95),
				AvgLossPct: round2(ra.lossSum / float64(ra.cnt)),
			})
		}
		sort.Slice(pubNet.RegionStats, func(i, j int) bool { return pubNet.RegionStats[i].Region < pubNet.RegionStats[j].Region })
		pubNet.TargetCount = len(pubNet.TargetRanking)
		pubNet.CityCount = len(pubCitySeen)
		if gAvgCnt > 0 {
			pubNet.GlobalAvgMs = round2(gAvgSum / float64(gAvgCnt))
		}
		if gP50Cnt > 0 {
			pubNet.GlobalP50Ms = round2(gP50Sum / float64(gP50Cnt))
		}
		if showNetAlerts {
			pubNet.HealthGroups = buildPublicHealthGroups(pubNet)
			// 先完成 HealthGroups 聚合，再对 healthy / scope_filtered 链路精简非异常诊断细节字段（不改原共享指针）
			for ci := range pubNet.ChinaISP {
				pubNet.ChinaISP[ci].Health = compactPublicHealth(pubNet.ChinaISP[ci].Health)
			}
			for ti := range pubNet.TargetRanking {
				pubNet.TargetRanking[ti].Health = compactPublicHealth(pubNet.TargetRanking[ti].Health)
			}
		} else {
			pubNet.HealthGroups = nil
			for ci := range pubNet.ChinaISP {
				pubNet.ChinaISP[ci].Health = stripPublicNetworkAlertsHealth(pubNet.ChinaISP[ci].Health)
			}
			for ti := range pubNet.TargetRanking {
				pubNet.TargetRanking[ti].Health = stripPublicNetworkAlertsHealth(pubNet.TargetRanking[ti].Health)
			}
		}
		slots[i] = &pubNet
	})

	pubBackbone := BuildBackboneTopology(bbSeeds, bbSamples)
	if !showNetAlerts {
		stripBackbonePublicAlerts(pubBackbone)
	} else if anomalyPremiumOnly {
		applyBackboneScopeSuppression(pubBackbone)
	}
	proj.Backbone = pubBackbone
	networks := make([]model.PublicNetworkDTO, 0, len(orderedSrcs))
	for _, slot := range slots {
		if slot != nil {
			// 顶层 proj.Backbone 保存唯一一份骨干拓扑，各 networks[i].Backbone 默认省略（消除 N 份重复）
			slot.Backbone = nil
			networks = append(networks, *slot)
		}
	}
	if len(networks) > 0 {
		proj.Networks = networks
		defaultIdx := -1
		cfgDefID := strings.TrimSpace(probeSettings.DefaultSourceHostID)
		if cfgDefID != "" && globalSrcSet[cfgDefID] {
			wantPub := publicHostID(cfgDefID)
			for i, n := range networks {
				if n.AllowGlobalNet && n.SourcePublicID == wantPub {
					defaultIdx = i
					break
				}
			}
		}
		// 未配置或配置源不在游客全球白名单时，默认优先选择 IATA=PEK（非 HOME 优先）
		if defaultIdx < 0 {
			for i, n := range networks {
				if n.AllowGlobalNet && strings.EqualFold(strings.TrimSpace(n.SourceIATA), "PEK") && !strings.EqualFold(strings.TrimSpace(n.SourceRegion), "HOME") {
					defaultIdx = i
					break
				}
			}
		}
		if defaultIdx < 0 {
			for i, n := range networks {
				if n.AllowGlobalNet && strings.EqualFold(strings.TrimSpace(n.SourceIATA), "PEK") {
					defaultIdx = i
					break
				}
			}
		}
		if defaultIdx >= 0 {
			proj.Config.DefaultSourcePublicID = networks[defaultIdx].SourcePublicID
			chosen := networks[defaultIdx]
			proj.Network = &chosen
		} else {
			first := networks[0]
			proj.Network = &first
		}
	}
}

func summarizePublicSourceHealth(netDTO model.PublicNetworkDTO) (int, model.LinkHealthState) {
	seen := make(map[string]struct{}, len(netDTO.ChinaISP)+len(netDTO.TargetRanking))
	alerts := 0
	var worst model.LinkHealthState
	consider := func(key string, h *model.NetLinkHealthDTO) {
		if h == nil || h.State == "" || h.State == model.LinkHealthUnknown {
			return
		}
		if h.SuppressReason == "scope_filtered" || h.SuppressReason == "chronic_unreachable" {
			return
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		if model.LinkHealthSeverity(h.State) >= model.LinkHealthSeverity(model.LinkHealthDegraded) {
			alerts++
		}
		if worst == "" || model.LinkHealthSeverity(h.State) > model.LinkHealthSeverity(worst) {
			worst = h.State
		}
	}
	for _, c := range netDTO.ChinaISP {
		consider(c.PublicTargetID+"|"+string(c.Protocol)+"|"+c.Family, c.Health)
	}
	for _, p := range netDTO.TargetRanking {
		consider(p.PublicTargetID+"|"+string(p.Protocol)+"|"+p.Family, p.Health)
	}
	return alerts, worst
}

func buildPublicHealthGroups(pubNet model.PublicNetworkDTO) []model.NetHealthGroupDTO {
	seen := make(map[string]struct{}, len(pubNet.ChinaISP)+len(pubNet.TargetRanking))
	members := make([]healthGroupMember, 0, len(pubNet.ChinaISP)+len(pubNet.TargetRanking))
	for _, c := range pubNet.ChinaISP {
		if c.Health == nil || c.Status == "icmp_unavailable" {
			continue
		}
		if c.Health.SuppressReason == "scope_filtered" || c.Health.SuppressReason == "chronic_unreachable" {
			continue
		}
		ck := c.PublicTargetID + "|" + string(c.Protocol) + "|" + c.Family
		seen[ck] = struct{}{}
		var liveP50, jit, loss float64
		if c.Live != nil {
			liveP50 = c.Live.P50Ms
			jit = c.Live.JitterMs
			loss = c.Live.LossPct
		}
		fallback := strings.TrimSpace(c.IATA + " " + c.ISP)
		members = append(members, healthGroupMember{
			MemberID:      c.PublicTargetID,
			Label:         sanitizePublicLabel(c.Name, fallback),
			IsChinaISP:    true,
			Family:        c.Family,
			Protocol:      c.Protocol,
			ISP:           sanitizePublicLabel(c.ISP, ""),
			IATA:          c.IATA,
			Region:        "CN",
			RouteLabel:    sanitizePublicLabel(c.RouteLabel, ""),
			RouteTier:     c.RouteTier,
			State:         c.Health.State,
			LiveP50Ms:     liveP50,
			BaselineP50Ms: c.Health.BaselineP50Ms,
			Ratio:         c.Health.Ratio,
			JitterMs:      jit,
			LossPct:       loss,
			StartedAtMs:   c.Health.StartedAtMs,
			RecoveredAtMs: c.Health.RecoveredAtMs,
		})
	}
	for _, p := range pubNet.TargetRanking {
		if p.Health == nil || p.Status == "icmp_unavailable" {
			continue
		}
		if p.Health.SuppressReason == "scope_filtered" || p.Health.SuppressReason == "chronic_unreachable" {
			continue
		}
		ck := p.PublicTargetID + "|" + string(p.Protocol) + "|" + p.Family
		if _, dup := seen[ck]; dup {
			continue
		}
		seen[ck] = struct{}{}
		var liveP50, jit, loss float64
		if p.Live != nil {
			liveP50 = p.Live.P50Ms
			jit = p.Live.JitterMs
			loss = p.Live.LossPct
		}
		fb := strings.TrimSpace(p.Region + " " + p.IATA)
		if fb == "" {
			fb = "Node"
		}
		members = append(members, healthGroupMember{
			MemberID:      p.PublicTargetID,
			Label:         sanitizePublicLabel(p.TargetName, fb),
			IsChinaISP:    false,
			Family:        p.Family,
			Protocol:      p.Protocol,
			ISP:           sanitizePublicLabel(p.ISP, ""),
			IATA:          p.IATA,
			Region:        p.Region,
			State:         p.Health.State,
			LiveP50Ms:     liveP50,
			BaselineP50Ms: p.Health.BaselineP50Ms,
			Ratio:         p.Health.Ratio,
			JitterMs:      jit,
			LossPct:       loss,
			StartedAtMs:   p.Health.StartedAtMs,
			RecoveredAtMs: p.Health.RecoveredAtMs,
		})
	}
	groups := BuildNetHealthGroups(members)
	for i := range groups {
		groups[i].Label = sanitizePublicLabel(groups[i].Label, groups[i].Key)
	}
	return groups
}
