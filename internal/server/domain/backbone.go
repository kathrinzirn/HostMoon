package domain

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

type backboneNodeSeed struct {
	ID     string
	Name   string
	IATA   string
	Region string
	Lat    float64
	Lon    float64
}

type backboneSample struct {
	FromID         string
	ToID           string
	Family         string // ipv4 | ipv6
	P50Ms          float64
	P95Ms          float64
	MaxMs          float64
	LossPct        float64
	Status         string
	SampleCount    int
	HasLive        bool
	LiveP50Ms      float64
	LiveLossPct    float64
	LiveJitterMs   float64
	State          model.LinkHealthState
	FlowState      model.LinkHealthState
	Suppressed     bool
	SuppressReason string
	ExpectedRTTMs  float64
	Stretch        float64
}

func isValidRTT(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
}

// BuildBackboneTopology 将全网多源直连互测样本聚合为无源（source-agnostic）全球骨干 Mesh：
// - 每对物理节点 (a, b) 按无向规范键合并双向观测，v4 与 v6 分别统计并合成单 peer 均值；
// - 每个节点计算到所有其他 unique peer 节点的真实平均延迟（绝不因双栈重复加权或把 v4/v6 算作 2 个 peer）。
func BuildBackboneTopology(seeds map[string]backboneNodeSeed, samples []backboneSample) *model.BackboneTopologyDTO {
	if len(samples) == 0 || len(seeds) == 0 {
		return nil
	}

	type statAcc struct {
		p50Sum, p95Sum, maxSum, lossSum float64
		p50Cnt, p95Cnt, maxCnt, lossCnt int
	}
	addStat := func(a *statAcc, p50, p95, maxV, loss float64) {
		if isValidRTT(p50) {
			a.p50Sum += p50
			a.p50Cnt++
		}
		if isValidRTT(p95) {
			a.p95Sum += p95
			a.p95Cnt++
		}
		if isValidRTT(maxV) {
			a.maxSum += maxV
			a.maxCnt++
		}
		if !math.IsNaN(loss) && !math.IsInf(loss, 0) && loss >= 0 {
			a.lossSum += math.Min(100, loss)
			a.lossCnt++
		}
	}
	avgOf := func(sum float64, cnt int) float64 {
		if cnt <= 0 {
			return 0
		}
		return sum / float64(cnt)
	}

	type pairRec struct {
		u, v           string
		v4             statAcc
		v6             statAcc
		any            statAcc
		liveP50Sum     float64
		liveP50Cnt     int
		liveJitSum     float64
		liveJitCnt     int
		liveLossSum    float64
		liveLossCnt    int
		expRTTSum      float64
		expRTTCnt      int
		worstState     model.LinkHealthState
		hasState       bool
		worstFlowState model.LinkHealthState
		hasFlowState   bool
		totalStateCnt  int
		suppressedCnt  int
		suppressReason string
		hasOutage      bool
	}
	pairs := make(map[string]*pairRec)

	for _, sm := range samples {
		a := strings.TrimSpace(sm.FromID)
		b := strings.TrimSpace(sm.ToID)
		if a == "" || b == "" || a == b {
			continue
		}
		sa, okA := seeds[a]
		sb, okB := seeds[b]
		if !okA || !okB {
			continue
		}
		if (sa.Lat == 0 && sa.Lon == 0) || (sb.Lat == 0 && sb.Lon == 0) {
			continue
		}
		hasValidRTT := isValidRTT(sm.P50Ms) || isValidRTT(sm.P95Ms) || isValidRTT(sm.MaxMs)
		isExplicitOutage := sm.State == model.LinkHealthOutage ||
			sm.FlowState == model.LinkHealthOutage ||
			(sm.Status == "timeout" && (sm.SampleCount > 0 || sm.HasLive))
		// 丢弃纯历史 100% 全丢且无有效延迟、无实时/超时状态标记的样本；保留显式 outage/timeout 边以避免从骨干拓扑静默消失
		if !hasValidRTT && !isExplicitOutage && !(sm.HasLive && isValidRTT(sm.LiveP50Ms)) {
			continue
		}
		if sm.LossPct >= 100 && !isExplicitOutage && !(sm.HasLive && isValidRTT(sm.LiveP50Ms)) {
			continue
		}
		u, v := a, b
		if u > v {
			u, v = v, u
		}
		pk := u + "|" + v
		pr, ok := pairs[pk]
		if !ok {
			pr = &pairRec{u: u, v: v}
			pairs[pk] = pr
		}
		if hasValidRTT && sm.LossPct < 100 {
			p50 := sm.P50Ms
			p95 := sm.P95Ms
			maxV := sm.MaxMs
			if !isValidRTT(p50) {
				p50 = p95
			}
			if !isValidRTT(p95) {
				p95 = p50
			}
			if !isValidRTT(maxV) {
				maxV = p95
			}
			fam := strings.ToLower(strings.TrimSpace(sm.Family))
			if fam == "ipv6" {
				addStat(&pr.v6, p50, p95, maxV, sm.LossPct)
			} else {
				addStat(&pr.v4, p50, p95, maxV, sm.LossPct)
			}
			addStat(&pr.any, p50, p95, maxV, sm.LossPct)
		} else if isExplicitOutage {
			pr.hasOutage = true
		}
		if sm.HasLive {
			if isValidRTT(sm.LiveP50Ms) {
				pr.liveP50Sum += sm.LiveP50Ms
				pr.liveP50Cnt++
				if !math.IsNaN(sm.LiveJitterMs) && !math.IsInf(sm.LiveJitterMs, 0) && sm.LiveJitterMs >= 0 {
					pr.liveJitSum += sm.LiveJitterMs
					pr.liveJitCnt++
				}
			}
			if !math.IsNaN(sm.LiveLossPct) && !math.IsInf(sm.LiveLossPct, 0) && sm.LiveLossPct >= 0 {
				pr.liveLossSum += math.Min(100, sm.LiveLossPct)
				pr.liveLossCnt++
			}
		}
		if isValidRTT(sm.ExpectedRTTMs) {
			pr.expRTTSum += sm.ExpectedRTTMs
			pr.expRTTCnt++
		}
		flowSt := sm.FlowState
		if flowSt == "" {
			if sm.State != "" {
				flowSt = sm.State
			} else if isExplicitOutage {
				flowSt = model.LinkHealthOutage
			}
		}
		if flowSt != "" {
			if !pr.hasFlowState || model.LinkHealthSeverity(flowSt) > model.LinkHealthSeverity(pr.worstFlowState) {
				pr.worstFlowState = flowSt
				pr.hasFlowState = true
			}
		}
		st := sm.State
		if st == "" && isExplicitOutage && !sm.Suppressed {
			st = model.LinkHealthOutage
		}
		if st != "" || sm.Suppressed {
			pr.totalStateCnt++
			if sm.Suppressed {
				pr.suppressedCnt++
				if sm.SuppressReason == "scope_filtered" || pr.suppressReason == "" ||
					(sm.SuppressReason == "chronic_unreachable" && pr.suppressReason == "chronic_loss") {
					pr.suppressReason = sm.SuppressReason
				}
			}
			if st != "" && (!pr.hasState || model.LinkHealthSeverity(st) > model.LinkHealthSeverity(pr.worstState)) {
				pr.worstState = st
				pr.hasState = true
			}
		}
	}

	if len(pairs) == 0 {
		return nil
	}

	type nodeAgg struct {
		peers map[string]struct{}
		all   statAcc
		v4    statAcc
		v6    statAcc
	}
	aggs := make(map[string]*nodeAgg)
	getAgg := func(id string) *nodeAgg {
		na, ok := aggs[id]
		if !ok {
			na = &nodeAgg{peers: make(map[string]struct{})}
			aggs[id] = na
		}
		return na
	}

	edges := make([]model.BackboneEdgeDTO, 0, len(pairs))
	for _, pr := range pairs {
		edgeP50 := avgOf(pr.any.p50Sum, pr.any.p50Cnt)
		edgeP95 := avgOf(pr.any.p95Sum, pr.any.p95Cnt)
		edgeMax := avgOf(pr.any.maxSum, pr.any.maxCnt)
		edgeLoss := avgOf(pr.any.lossSum, pr.any.lossCnt)
		liveP50 := avgOf(pr.liveP50Sum, pr.liveP50Cnt)
		liveJit := avgOf(pr.liveJitSum, pr.liveJitCnt)
		liveLoss := avgOf(pr.liveLossSum, pr.liveLossCnt)
		allOutage := edgeP50 <= 0 && edgeP95 <= 0 && liveP50 <= 0
		if allOutage && !pr.hasOutage {
			continue
		}
		if allOutage {
			edgeLoss = 100
			if pr.liveLossCnt == 0 {
				liveLoss = 100
			}
		}
		expRTT := avgOf(pr.expRTTSum, pr.expRTTCnt)
		if expRTT <= 0 {
			su, sv := seeds[pr.u], seeds[pr.v]
			if pathKM, _, ok := geo.ComputePathDistanceKM(su.Lat, su.Lon, sv.Lat, sv.Lon, nil); ok {
				_, expRTT = computeExpectedRTTMs(pathKM)
			}
		}
		stretch := 0.0
		if liveP50 > 0 && expRTT > 0 {
			stretch = liveP50 / expRTT
		}
		edgeFlowState := pr.worstFlowState
		if allOutage && edgeFlowState == "" {
			edgeFlowState = model.LinkHealthOutage
		}
		edgeState := pr.worstState
		allSuppressed := pr.totalStateCnt > 0 && pr.suppressedCnt == pr.totalStateCnt
		if allOutage && edgeState == "" && !allSuppressed {
			edgeState = model.LinkHealthOutage
		}
		edgeSuppressed := false
		edgeSuppressReason := ""
		if allSuppressed {
			if pr.suppressReason == "scope_filtered" {
				edgeState = model.LinkHealthHealthy
				edgeSuppressed = true
				edgeSuppressReason = "scope_filtered"
			} else if edgeState == model.LinkHealthHealthy || edgeState == model.LinkHealthUnknown || edgeState == "" {
				if edgeState == "" {
					edgeState = model.LinkHealthUnknown
				}
				edgeSuppressed = true
				edgeSuppressReason = pr.suppressReason
			}
		}
		edges = append(edges, model.BackboneEdgeDTO{
			FromID:         pr.u,
			ToID:           pr.v,
			P50Ms:          round2(edgeP50),
			P95Ms:          round2(edgeP95),
			MaxMs:          round2(edgeMax),
			LossPct:        round2(edgeLoss),
			LiveP50Ms:      round2(liveP50),
			LiveLossPct:    round2(liveLoss),
			LiveJitterMs:   round2(liveJit),
			State:          edgeState,
			FlowState:      edgeFlowState,
			Suppressed:     edgeSuppressed,
			SuppressReason: edgeSuppressReason,
			ExpectedRTTMs:  round2(expRTT),
			Stretch:        round2(stretch),
		})

		// 对 u 与 v 分别记入唯一 peer 平均值（双栈先在 pair 级别归一，不重复计权）
		v4P50 := avgOf(pr.v4.p50Sum, pr.v4.p50Cnt)
		v4P95 := avgOf(pr.v4.p95Sum, pr.v4.p95Cnt)
		v4Max := avgOf(pr.v4.maxSum, pr.v4.maxCnt)
		v6P50 := avgOf(pr.v6.p50Sum, pr.v6.p50Cnt)
		v6P95 := avgOf(pr.v6.p95Sum, pr.v6.p95Cnt)
		v6Max := avgOf(pr.v6.maxSum, pr.v6.maxCnt)

		for _, pair := range [][2]string{{pr.u, pr.v}, {pr.v, pr.u}} {
			na := getAgg(pair[0])
			na.peers[pair[1]] = struct{}{}
			addStat(&na.all, edgeP50, edgeP95, edgeMax, edgeLoss)
			if pr.v4.p50Cnt > 0 || pr.v4.p95Cnt > 0 {
				addStat(&na.v4, v4P50, v4P95, v4Max, avgOf(pr.v4.lossSum, pr.v4.lossCnt))
			}
			if pr.v6.p50Cnt > 0 || pr.v6.p95Cnt > 0 {
				addStat(&na.v6, v6P50, v6P95, v6Max, avgOf(pr.v6.lossSum, pr.v6.lossCnt))
			}
		}
	}

	if len(edges) == 0 {
		return nil
	}

	sort.Slice(edges, func(i, j int) bool {
		if edges[i].FromID != edges[j].FromID {
			return edges[i].FromID < edges[j].FromID
		}
		return edges[i].ToID < edges[j].ToID
	})

	nodes := make([]model.BackboneNodeDTO, 0, len(aggs))
	for id, na := range aggs {
		sd := seeds[id]
		nodes = append(nodes, model.BackboneNodeDTO{
			ID:         sd.ID,
			Name:       sd.Name,
			IATA:       sd.IATA,
			Region:     sd.Region,
			Lat:        sd.Lat,
			Lon:        sd.Lon,
			PeerCount:  len(na.peers),
			AvgP50Ms:   round2(avgOf(na.all.p50Sum, na.all.p50Cnt)),
			AvgP95Ms:   round2(avgOf(na.all.p95Sum, na.all.p95Cnt)),
			AvgMaxMs:   round2(avgOf(na.all.maxSum, na.all.maxCnt)),
			V4P50Ms:    round2(avgOf(na.v4.p50Sum, na.v4.p50Cnt)),
			V4P95Ms:    round2(avgOf(na.v4.p95Sum, na.v4.p95Cnt)),
			V4MaxMs:    round2(avgOf(na.v4.maxSum, na.v4.maxCnt)),
			V6P50Ms:    round2(avgOf(na.v6.p50Sum, na.v6.p50Cnt)),
			V6P95Ms:    round2(avgOf(na.v6.p95Sum, na.v6.p95Cnt)),
			V6MaxMs:    round2(avgOf(na.v6.maxSum, na.v6.maxCnt)),
			AvgLossPct: round2(avgOf(na.all.lossSum, na.all.lossCnt)),
		})
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].IATA != nodes[j].IATA {
			return nodes[i].IATA < nodes[j].IATA
		}
		return nodes[i].Name < nodes[j].Name
	})

	return &model.BackboneTopologyDTO{
		Nodes: nodes,
		Edges: edges,
	}
}

// GetNetworkBackbone 返回调用方可见范围内的无源全球骨干 Mesh 拓扑（含每节点到其他 peer 的平均延迟）。
func (s *Service) GetNetworkBackbone(caller Caller, proto, family string, fromMs, toMs int64) (*model.BackboneTopologyDTO, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	if toMs <= 0 && (fromMs <= 0 || fromMs >= nowMs) {
		fromMs, toMs = alignRelativeWindow15s(nowMs, 6*3600*1000)
	} else {
		if toMs <= 0 {
			toMs = ceilAlign15s(nowMs)
		}
		if fromMs <= 0 || fromMs >= toMs {
			fromMs = toMs - 6*3600*1000
		} else {
			fromMs, toMs = normalizeNetOverviewWindow(fromMs, toMs, nowMs)
		}
	}
	proto = strings.ToLower(strings.TrimSpace(proto))
	family = strings.ToLower(strings.TrimSpace(family))

	hosts, err := s.Meta.ListHosts()
	if err != nil {
		return nil, err
	}
	hostMap := make(map[string]model.Host, len(hosts))
	seeds := make(map[string]backboneNodeSeed, len(hosts))
	srcHosts := make([]model.Host, 0, len(hosts))
	for _, h := range hosts {
		hostMap[h.ID] = h
		if !caller.CanAccessHost(h) {
			continue
		}
		if h.Lat != 0 || h.Lon != 0 {
			seeds[h.ID] = backboneNodeSeed{
				ID:     h.ID,
				Name:   h.Name,
				IATA:   strings.ToUpper(strings.TrimSpace(h.IATA)),
				Region: h.Region,
				Lat:    h.Lat,
				Lon:    h.Lon,
			}
		}
		if h.Modules.NetProbe && (h.Lat != 0 || h.Lon != 0) {
			srcHosts = append(srcHosts, h)
		}
	}
	if len(srcHosts) == 0 {
		return &model.BackboneTopologyDTO{}, nil
	}

	allTargets, err := s.Meta.ListNetProbeTargets("")
	if err != nil {
		return nil, err
	}

	probeCfg := s.getNetworkProbeSettingsOrDefault()
	anomalyPremiumOnly := probeCfg.AnomalyPremiumThreeISPOnly
	anomalySensitivity := model.NormalizeAnomalySensitivity(probeCfg.AnomalySensitivity)

	// 仅对非 host-scoped 管理员启用 25s 轻量内存缓存（与时间窗 5 分钟桶及 backboneGen 对齐，并经 singleflight 防击穿）
	cacheKey := ""
	var reqGen uint64
	if !caller.IsHostScoped() {
		reqGen = s.backboneGen.Load()
		bucketFrom := fromMs / (5 * 60 * 1000)
		bucketTo := toMs / (5 * 60 * 1000)
		cacheKey = fmt.Sprintf("%d|%s|%s|%d|%d|%v|%s", reqGen, proto, family, bucketFrom, bucketTo, anomalyPremiumOnly, anomalySensitivity)
		s.backboneMu.RLock()
		if ent, ok := s.backboneCache[cacheKey]; ok && time.Since(ent.at) < 25*time.Second {
			s.backboneMu.RUnlock()
			return ent.data, nil
		}
		s.backboneMu.RUnlock()
	}

	compute := func() (*model.BackboneTopologyDTO, error) {
		if cacheKey != "" {
			s.backboneMu.RLock()
			if ent, ok := s.backboneCache[cacheKey]; ok && time.Since(ent.at) < 25*time.Second {
				s.backboneMu.RUnlock()
				return ent.data, nil
			}
			s.backboneMu.RUnlock()
		}

		var mu sync.Mutex
		samples := make([]backboneSample, 0, len(srcHosts)*8)
		opts := networkOverviewOpts{
			targetScope:      netScopePeerOnly,
			skipMirrors:      true,
			skipHealthGroups: true,
		}
		runBounded(len(srcHosts), 4, func(i int) {
			src := srcHosts[i]
			ov, oerr := s.getNetworkOverviewInternalWithOpts(nil, src.ID, proto, family, fromMs, toMs, hostMap, allTargets, opts)
			if oerr != nil || ov == nil {
				return
			}
			local := make([]backboneSample, 0, len(ov.TargetRanking))
			for _, pt := range ov.TargetRanking {
				if pt.TargetHost == "" || pt.TargetHost == src.ID {
					continue
				}
				if pt.RouteMode == model.RouteRelay || pt.RelayHostID != "" {
					continue
				}
				if pt.Status == "icmp_unavailable" {
					continue
				}
				local = append(local, makeBackboneSample(src.ID, pt.TargetHost, pt))
			}
			if len(local) > 0 {
				mu.Lock()
				samples = append(samples, local...)
				mu.Unlock()
			}
		})

		topo := BuildBackboneTopology(seeds, samples)
		if topo == nil {
			topo = &model.BackboneTopologyDTO{}
		} else if anomalyPremiumOnly {
			applyBackboneScopeSuppression(topo)
		}
		if cacheKey != "" && s.backboneGen.Load() == reqGen {
			s.backboneMu.Lock()
			if s.backboneGen.Load() == reqGen {
				if s.backboneCache == nil {
					s.backboneCache = make(map[string]cachedBackbone)
				}
				if len(s.backboneCache) > 24 {
					s.backboneCache = make(map[string]cachedBackbone)
				}
				s.backboneCache[cacheKey] = cachedBackbone{data: topo, at: time.Now()}
			}
			s.backboneMu.Unlock()
		}
		return topo, nil
	}
	if cacheKey != "" {
		return s.backboneFlight.Do(cacheKey, compute)
	}
	return compute()
}

type cachedBackbone struct {
	data *model.BackboneTopologyDTO
	at   time.Time
}

// makeBackboneSample 从单条探测排行项构造骨干拓扑输入样本（保留 timeout 边并透传 live/health 诊断字段）。
func makeBackboneSample(fromID, toID string, pt NetworkTargetRank) backboneSample {
	p50 := pt.P50Ms
	if p50 <= 0 {
		p50 = pt.MeanMs
	}
	sm := backboneSample{
		FromID:      fromID,
		ToID:        toID,
		Family:      pt.Family,
		P50Ms:       p50,
		P95Ms:       pt.P95Ms,
		MaxMs:       pt.MaxMs,
		LossPct:     pt.LossPct,
		Status:      pt.Status,
		SampleCount: pt.SampleCount,
	}
	if pt.Live != nil && pt.Live.Rounds > 0 {
		sm.HasLive = true
		sm.LiveP50Ms = pt.Live.P50Ms
		sm.LiveLossPct = pt.Live.LossPct
		sm.LiveJitterMs = pt.Live.JitterMs
	}
	if pt.Health != nil {
		sm.State = pt.Health.State
		sm.FlowState = pt.Health.FlowState
		sm.Suppressed = pt.Health.Suppressed
		sm.SuppressReason = pt.Health.SuppressReason
		sm.ExpectedRTTMs = pt.Health.ExpectedRTTMs
		sm.Stretch = pt.Health.Stretch
	}
	if pt.Status == "timeout" {
		if sm.FlowState == "" || sm.FlowState == model.LinkHealthUnknown {
			sm.FlowState = model.LinkHealthOutage
		}
		if !sm.Suppressed && (sm.State == "" || sm.State == model.LinkHealthUnknown) {
			sm.State = model.LinkHealthOutage
		}
	}
	return sm
}

// applyBackboneScopeSuppression 在开启「仅关注三网高级线路」时压制全球骨干边告警态为 healthy，
// 同时完整保留 flow_state 供 3D 地球渲染真实物理流态动画。
func applyBackboneScopeSuppression(topo *model.BackboneTopologyDTO) {
	if topo == nil {
		return
	}
	for i := range topo.Edges {
		e := &topo.Edges[i]
		if e.FlowState == "" {
			e.FlowState = e.State
		}
		e.State = model.LinkHealthHealthy
		e.Suppressed = true
		e.SuppressReason = "scope_filtered"
	}
}
