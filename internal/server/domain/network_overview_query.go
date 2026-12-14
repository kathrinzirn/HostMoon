package domain

import (
	"strings"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

// 每次总览请求只计算一次扫描边界，主源、镜像和历史窗口的实时补查共用同一时钟。
type overviewQuery struct {
	svc                             *Service
	sourceID                        string
	source                          *model.Host
	hosts                           map[string]model.Host
	protocol, family                string
	chinaICMPEnabled                bool
	opts                            networkOverviewOpts
	fromMs, toMs, nowMs             int64
	liveLoMs, liveRawLoMs, liveHiMs int64
	scanFromMs, scanToMs            int64
	inlineLive                      bool
}

func (q *overviewQuery) setScanWindow() {
	q.liveLoMs = q.nowMs - linkRecentCaptureMs
	q.liveRawLoMs = q.nowMs - linkRawRTTCaptureMs
	q.liveHiMs = q.nowMs + 5000
	q.inlineLive = q.toMs-q.fromMs <= 48*3600*1000 && q.toMs >= q.nowMs-30_000
	q.scanFromMs, q.scanToMs = q.fromMs, q.toMs
	if q.inlineLive {
		q.scanFromMs = min(q.fromMs, q.liveLoMs)
		q.scanToMs = max(q.toMs, q.nowMs)
	}
}

type overviewTargets struct {
	configured    map[string]*model.NetProbeTarget
	scopedIDs     []string
	incoming      []model.NetProbeTarget
	incomingPeers map[peerProtoFamKey]struct{}
	skipPrimary   bool
}

func (q *overviewQuery) matches(t model.NetProbeTarget) bool {
	return (q.protocol == "" || strings.EqualFold(string(t.Protocol), q.protocol)) &&
		(q.family == "" || strings.EqualFold(normFamilyOrV4(t.AddressFamily), q.family))
}

func (q *overviewQuery) includeConfigured(t model.NetProbeTarget) bool {
	if !q.matches(t) {
		return false
	}
	switch q.opts.targetScope {
	case netScopePeerOnly:
		return t.TargetHostID != "" && t.TargetHostID != q.sourceID && t.RouteMode != model.RouteRelay && t.RelayHostID == ""
	case netScopeChinaOnly:
		return model.IsChinaISPTarget(t) && (q.chinaICMPEnabled || t.Protocol != model.ProbeICMP)
	default:
		return false
	}
}

func (q *overviewQuery) selectTargets(all []model.NetProbeTarget, caller *Caller, scoped bool) *overviewTargets {
	targets := &overviewTargets{configured: make(map[string]*model.NetProbeTarget), incomingPeers: make(map[peerProtoFamKey]struct{})}
	filtered := q.opts.targetScope == netScopePeerOnly || q.opts.targetScope == netScopeChinaOnly
	for i := range all {
		t := all[i]
		if t.SourceHostID == q.sourceID {
			targets.configured[t.ID] = &all[i]
			if filtered && q.includeConfigured(t) {
				targets.scopedIDs = append(targets.scopedIDs, t.ID)
			}
			continue
		}
		if q.opts.targetScope == netScopeChinaOnly || t.TargetHostID != q.sourceID ||
			t.SourceHostID == "" || !t.Enabled || t.RouteMode == model.RouteRelay ||
			t.RelayHostID != "" || !q.matches(t) {
			continue
		}
		if scoped {
			peer, ok := q.hosts[t.SourceHostID]
			if !ok || !caller.CanAccessHost(peer) {
				continue
			}
		}
		key := peerProtoFamKey{hostID: t.SourceHostID, proto: t.Protocol, family: normFamilyOrV4(t.AddressFamily)}
		targets.incomingPeers[key] = struct{}{}
		if !q.opts.skipMirrors {
			targets.incoming = append(targets.incoming, t)
		}
	}
	targets.skipPrimary = filtered && len(targets.scopedIDs) == 0
	return targets
}

func (q *overviewQuery) primaryTarget(targets *overviewTargets, sm *storage.NetProbeAggRow) (*model.NetProbeTarget, bool) {
	meta, hasMeta := targets.configured[sm.TargetID]
	switch q.opts.targetScope {
	case netScopeChinaOnly:
		if !hasMeta || !model.IsChinaISPTarget(*meta) {
			return meta, false
		}
	case netScopePeerOnly:
		peer := sm.TargetHost
		if peer == "" && hasMeta {
			peer = meta.TargetHostID
		}
		if peer == "" || peer == q.sourceID || sm.RouteMode == model.RouteRelay || sm.RelayHostID != "" {
			return meta, false
		}
	}
	if !q.chinaICMPEnabled && sm.Protocol == model.ProbeICMP && hasMeta && model.IsChinaISPTarget(*meta) {
		return meta, false
	}
	// 已清理的旧正向目标存在同协议、同地址族的反向目标时，不能重复展示残余样本。
	if !hasMeta && sm.TargetHost != "" {
		key := peerProtoFamKey{hostID: sm.TargetHost, proto: sm.Protocol, family: normFamilyOrV4(sm.Family)}
		if _, hasMirror := targets.incomingPeers[key]; hasMirror {
			return meta, false
		}
	}
	return meta, true
}

type overviewData struct {
	overviewSamples
	baselines map[string]*cachedHostBaselines
}

func (q *overviewQuery) load(targets *overviewTargets) (*overviewData, error) {
	data := &overviewData{
		overviewSamples: newOverviewSamples(len(targets.configured) + len(targets.incoming)),
		baselines:       make(map[string]*cachedHostBaselines, 4),
	}
	direct := make(map[peerProtoFamKey]struct{})
	if !targets.skipPrimary {
		hb := q.svc.getHostBaselines(q.sourceID, q.nowMs)
		data.baselines[q.sourceID] = hb
		err := q.stream(q.sourceID, targets.scopedIDs, "", func(sm storage.NetProbeAggRow) {
			meta, ok := q.primaryTarget(targets, &sm)
			if !ok {
				return
			}
			if q.record(&data.overviewSamples, hb, &sm, meta, q.sourceID) && sm.TargetHost != "" {
				direct[peerProtoFamKey{hostID: sm.TargetHost, proto: sm.Protocol, family: normFamilyOrV4(sm.Family)}] = struct{}{}
			}
		})
		if err != nil {
			return nil, err
		}
	}
	mirrors := q.groupMirrors(targets.incoming, direct)
	q.loadMirrors(data, mirrors)
	if !q.inlineLive && len(data.byKey) > 0 {
		q.loadLiveTail(data, targets, mirrors)
	}
	return data, nil
}

// 大窗口使用完整 5 分钟汇总桶，边缘和实时诊断所需的近 16 分钟读取原始样本。
func (q *overviewQuery) stream(hostID string, targetIDs []string, routeMode string, fn func(storage.NetProbeAggRow)) error {
	s := q.svc
	protocolFilter, family := q.protocol, q.family
	fromMs, toMs := q.fromMs, q.toMs
	scanFromMs, scanToMs := q.scanFromMs, q.scanToMs
	liveLoMs, inlineLive := q.liveLoMs, q.inlineLive
	spanMs := toMs - fromMs
	if spanMs >= netOverviewHybridMinSpanMs &&
		spanMs <= 48*3600*1000 &&
		s.Metrics.IsNetRollupReady(hostID) {
		tailAnchor := toMs - linkRecentCaptureMs
		if inlineLive && liveLoMs < tailAnchor {
			tailAnchor = liveLoMs
		}
		splitMs := (tailAnchor / netOverviewRollup5mMs) * netOverviewRollup5mMs
		firstFullBucket := ((fromMs + netOverviewRollup5mMs - 1) / netOverviewRollup5mMs) * netOverviewRollup5mMs
		if splitMs > firstFullBucket {
			// 先读完整桶，使已有汇总数据的链路直接累加直方图，新链路仍可从原始值计算精确分位数。
			if _, err := s.Metrics.StreamNetRollup5m(hostID, targetIDs, protocolFilter, family, routeMode, true, firstFullBucket, splitMs-1, func(sm storage.NetProbeAggRow) {
				if sm.TimestampMs < firstFullBucket || sm.TimestampMs >= splitMs {
					return
				}
				fn(sm)
			}); err != nil {
				return err
			}
			// 头部不足 5m 残段（[fromMs, firstFullBucket-1]）走 raw 保持边界精确（仅影响可交换聚合统计，不进入近 16m Live）
			if fromMs < firstFullBucket {
				if err := s.Metrics.StreamNetProbeRaw(hostID, targetIDs, protocolFilter, family, routeMode, true, fromMs, firstFullBucket-1, fn); err != nil {
					return err
				}
			}
			// 尾部高频原始段（[splitMs, scanToMs]）走 raw，同时喂入主体聚合与近 16m 实时 Live
			return s.Metrics.StreamNetProbeRaw(hostID, targetIDs, protocolFilter, family, routeMode, true, splitMs, scanToMs, fn)
		}
	}
	return s.Metrics.StreamNetProbeRaw(hostID, targetIDs, protocolFilter, family, routeMode, true, scanFromMs, scanToMs, fn)
}

type overviewMirror struct {
	peer      model.Host
	targetIDs []string
	metaByID  map[string]model.NetProbeTarget
}

func (q *overviewQuery) groupMirrors(incoming []model.NetProbeTarget, direct map[peerProtoFamKey]struct{}) map[string]*overviewMirror {
	if len(incoming) == 0 {
		return nil
	}
	groups := make(map[string]*overviewMirror)
	for _, t := range incoming {
		pk := peerProtoFamKey{hostID: t.SourceHostID, proto: t.Protocol, family: normFamilyOrV4(t.AddressFamily)}
		if _, already := direct[pk]; already {
			continue
		}
		peer, ok := q.hosts[t.SourceHostID]
		if !ok {
			continue
		}
		g := groups[t.SourceHostID]
		if g == nil {
			g = &overviewMirror{peer: peer, metaByID: make(map[string]model.NetProbeTarget)}
			groups[t.SourceHostID] = g
		}
		t.SourceHostID = q.sourceID
		t.TargetHostID = peer.ID
		t.Name, t.Region, t.IATA = peer.Name, peer.Region, peer.IATA
		g.targetIDs = append(g.targetIDs, t.ID)
		g.metaByID[t.ID] = t
	}
	return groups
}

// 每个对端独立采集，等待所有并发查询完成后再合并，读行时无需持有共享锁。
func (q *overviewQuery) loadMirrors(data *overviewData, groups map[string]*overviewMirror) {
	type slot struct {
		peerID    string
		group     *overviewMirror
		baselines *cachedHostBaselines
		overviewSamples
	}
	slots := make([]slot, 0, len(groups))
	for id, g := range groups {
		slots = append(slots, slot{peerID: id, group: g, overviewSamples: newOverviewSamples(len(g.targetIDs))})
	}
	runBounded(len(slots), 8, func(i int) {
		item := &slots[i]
		g := item.group
		item.baselines = q.svc.getHostBaselines(item.peerID, q.nowMs)
		_ = q.stream(item.peerID, g.targetIDs, string(model.RouteDirect), func(sm storage.NetProbeAggRow) {
			meta, ok := g.metaByID[sm.TargetID]
			if !ok {
				return
			}
			sm.TargetHost, sm.TargetName = g.peer.ID, g.peer.Name
			q.record(&item.overviewSamples, item.baselines, &sm, &meta, item.peerID)
		})
	})
	for _, item := range slots {
		data.baselines[item.peerID] = item.baselines
		for key, agg := range item.byKey {
			data.byKey[key] = agg
		}
		for key, live := range item.liveByKey {
			data.liveByKey[key] = live
		}
	}
}

// 长跨度或历史固定窗口的实时诊断另读近 16 分钟原始样本，仅查询本轮实际出现的链路。
func (q *overviewQuery) loadLiveTail(data *overviewData, targets *overviewTargets, mirrors map[string]*overviewMirror) {
	type tailTask struct {
		hostID    string
		targetIDs []string
		routeMode string
		live      map[linkKey]*overviewLive
	}
	tasks := make([]tailTask, 0, 1+len(mirrors))
	if !targets.skipPrimary {
		tasks = append(tasks, tailTask{hostID: q.sourceID, targetIDs: targets.scopedIDs})
	}
	for peerID, g := range mirrors {
		tasks = append(tasks, tailTask{hostID: peerID, targetIDs: g.targetIDs, routeMode: string(model.RouteDirect)})
	}
	runBounded(len(tasks), 8, func(i int) {
		tk := &tasks[i]
		localLive := make(map[linkKey]*overviewLive)
		_ = q.svc.Metrics.StreamNetProbeRaw(tk.hostID, tk.targetIDs, q.protocol, q.family, tk.routeMode, true, q.liveLoMs, q.liveHiMs, func(sm storage.NetProbeAggRow) {
			key := makeLinkKey(sm.TargetID, sm.Protocol, sm.Family, sm.RouteMode, sm.RelayHostID)
			if _, exists := data.byKey[key]; !exists {
				return
			}
			q.recordLive(localLive, key, &sm, nil, false)
		})
		tk.live = localLive
	})
	for i := range tasks {
		for k, v := range tasks[i].live {
			if cur, exists := data.liveByKey[k]; exists {
				cur.rounds = append(cur.rounds, v.rounds...)
				if v.lastAnyTs > cur.lastAnyTs {
					cur.lastAnyTs = v.lastAnyTs
				}
			} else {
				data.liveByKey[k] = v
			}
		}
	}
}
