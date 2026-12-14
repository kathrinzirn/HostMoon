package domain

import (
	"math"
	"sort"
	"strings"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

type overviewPath struct {
	info                               linkPathInfo
	family, isp, routeLabel, routeTier string
	china, inScope                     bool
}

func (p *overviewProjection) route(a *overviewAggregate, item *NetworkTargetRank) overviewPath {
	path := overviewPath{family: "ipv4", china: model.IsChinaISPTarget(a.meta)}
	if strings.EqualFold(strings.TrimSpace(a.lastFamily), "ipv6") {
		path.family = "ipv6"
	}
	var waypoints []geo.TraceWaypoint
	if path.china {
		path.isp = inferChinaISP(a.meta)
		if item.IATA != "" && path.isp != "" {
			if !p.tracesLoaded {
				p.traces = p.svc.getHostTraceSummaries(*p.source)
				p.tracesLoaded = true
			}
			key := path.family + "|" + strings.ToUpper(strings.TrimSpace(item.IATA)) + "|" + path.isp
			if tr, ok := p.traces[key]; ok {
				path.routeLabel, path.routeTier, waypoints = tr.RouteLabel, tr.RouteTier, tr.Waypoints
			}
		}
	}
	path.info = computeLinkPathInfo(p.source.Lat, p.source.Lon, item.Lat, item.Lon, waypoints)
	path.inScope = !p.resp.AnomalyPremiumThreeISPOnly || (path.china && IsPremiumThreeISPLink(a.meta.Category, item.Region, path.isp, path.routeTier))
	return path
}

func (p *overviewProjection) fillHealth(a *overviewAggregate, item *NetworkTargetRank, unavailable bool) {
	path := p.route(a, item)
	if unavailable {
		item.Health = path.unknownHealth()
		return
	}
	base, buckets := p.baseline(a)
	var recent []linkRoundSample
	last := a.lastTsMs
	if lc := p.data.liveByKey[a.key]; lc != nil {
		recent = lc.rounds
		last = max(last, lc.lastAnyTs)
	}

	// 先记录需要回溯的 [lo, hi]。全部链路完成初评后再按采集端合批查询。
	var reqLo, reqHi int64
	needNarrow := false
	probeRange := func(lo, hi int64) []linkRoundSample {
		if !needNarrow || lo < reqLo {
			reqLo = lo
		}
		if !needNarrow || hi > reqHi {
			reqHi = hi
		}
		needNarrow = true
		return nil
	}
	item.Live, item.Health = evaluateLinkLiveAndHealthWithSensitivity(recent, last, base, p.nowMs, path.info, buckets, probeRange, p.resp.AnomalySensitivity)
	if !path.inScope {
		applyScopeSuppression(item.Health)
	}
	groupIdx := p.addGroupMember(item, path)
	if needNarrow {
		p.pending = append(p.pending, overviewOnset{
			rankIdx: len(p.resp.TargetRanking), groupIdx: groupIdx,
			mHost: a.metricsHostID, excludeRelay: a.lastRouteMd != model.RouteRelay && a.lastRelayID == "",
			key: a.key, targetID: a.targetID, lo: reqLo, hi: reqHi,
			recentRounds: recent, lastLiveTs: last, base: base, pathInfo: path.info,
			rollupBuckets: buckets, inScope: path.inScope,
		})
	}
}

func (path overviewPath) unknownHealth() *model.NetLinkHealthDTO {
	healthDTO := &model.NetLinkHealthDTO{
		State:          model.LinkHealthUnknown,
		FlowState:      model.LinkHealthUnknown,
		Reasons:        []string{"insufficient_samples"},
		BaselineSource: "insufficient",
	}
	if !path.inScope {
		applyScopeSuppression(healthDTO)
	}
	if path.info.Valid {
		fib, exp := computeExpectedRTTMs(path.info.PathDistanceKM)
		healthDTO.PathDistanceKM = round1(path.info.PathDistanceKM)
		healthDTO.DirectDistanceKM = round1(path.info.DirectDistanceKM)
		healthDTO.FiberRTTMs = round2(fib)
		healthDTO.ExpectedRTTMs = round2(exp)
	}

	return healthDTO
}

func (p *overviewProjection) addGroupMember(item *NetworkTargetRank, path overviewPath) int {
	if !path.inScope || item.Health.SuppressReason == "chronic_unreachable" || item.RouteMode == model.RouteRelay || item.RelayHostID != "" {
		return -1
	}
	idx := len(p.groupMembers)
	p.groupMembers = append(p.groupMembers, healthGroupMember{
		MemberID:      item.TargetID,
		Label:         item.TargetName,
		IsChinaISP:    path.china,
		Family:        path.family,
		Protocol:      item.Protocol,
		ISP:           path.isp,
		IATA:          item.IATA,
		Region:        item.Region,
		RouteLabel:    path.routeLabel,
		RouteTier:     path.routeTier,
		State:         item.Health.State,
		LiveP50Ms:     item.Live.P50Ms,
		BaselineP50Ms: item.Health.BaselineP50Ms,
		Ratio:         item.Health.Ratio,
		JitterMs:      item.Live.JitterMs,
		LossPct:       item.Live.LossPct,
		StartedAtMs:   item.Health.StartedAtMs,
		RecoveredAtMs: item.Health.RecoveredAtMs,
	})

	return idx
}

func (p *overviewProjection) baseline(a *overviewAggregate) (linkBaseline, []storage.NetRollup5mBucket) {
	hb, loaded := p.data.baselines[a.metricsHostID]
	if !loaded {
		hb = p.svc.getHostBaselines(a.metricsHostID, p.nowMs)
		p.data.baselines[a.metricsHostID] = hb
	}
	base, rollupBuckets := lookupHostBaselineFromCache(hb, a.targetID, string(a.lastProto), a.lastFamily, string(a.lastRouteMd), a.lastRelayID)

	if base.Source != "insufficient" || len(a.raw5m) < 6 {
		return base, rollupBuckets
	}
	keys := make([]int64, 0, len(a.raw5m))
	for key := range a.raw5m {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	fallback := make([]storage.NetRollup5mBucket, 0, len(keys))
	for _, k := range keys {
		fallback = append(fallback, a.fallbackBucket(a.raw5m[k]))
	}
	if fb := ComputeLinkBaseline(fallback, p.nowMs); fb.Source != "insufficient" || (fb.ChronicUnreachable && !base.ChronicUnreachable) {
		base = fb
	}
	if len(rollupBuckets) == 0 {
		rollupBuckets = fallback
	}
	return base, rollupBuckets
}

func (a *overviewAggregate) fallbackBucket(rb *overviewBucket) storage.NetRollup5mBucket {
	mn := rb.minMs
	if mn == math.MaxFloat64 {
		mn = 0
	}
	b := storage.NetRollup5mBucket{
		BucketMs:     rb.bucketMs,
		TargetID:     a.targetID,
		Protocol:     a.lastProto,
		Family:       a.lastFamily,
		RouteMode:    a.lastRouteMd,
		RelayHostID:  a.lastRelayID,
		Rounds:       rb.rounds,
		SentCount:    rb.sent,
		SuccessCount: rb.ok,
		MinMs:        mn,
		MaxMs:        rb.maxMs,
		StatusCode:   "ok",
	}
	if rb.sent > 0 {
		lost := rb.sent - rb.ok
		if lost < 0 {
			lost = 0
		}
		b.LossPct = float64(lost) * 100.0 / float64(rb.sent)
		if rb.ok == 0 {
			b.StatusCode = "timeout"
		}
	}
	if rb.mwCnt > 0 {
		b.MeanMs = rb.mwSum / float64(rb.mwCnt)
		b.StdDevMs = rb.stdSum / float64(rb.mwCnt)
	}
	if len(rb.hist) > 0 && rb.ok > 0 {
		b.P50Ms = model.QuantileFromHistClamped(rb.hist, 0.50, mn, rb.maxMs)
		b.P95Ms = model.QuantileFromHistClamped(rb.hist, 0.95, mn, rb.maxMs)
	} else {
		b.P50Ms = b.MeanMs
		if rb.p95Cnt > 0 {
			b.P95Ms = rb.p95Sum / float64(rb.p95Cnt)
		} else {
			b.P95Ms = b.MeanMs
		}
	}

	return b
}
