package domain

import (
	"math"
	"sort"

	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

type overviewProjection struct {
	*overviewQuery
	data         *overviewData
	resp         *NetworkOverviewResp
	windowSec    float64
	traces       map[string]cachedTraceSummary
	tracesLoaded bool
	groupMembers []healthGroupMember
	pending      []overviewOnset
}

func (q *overviewQuery) project(data *overviewData, resp *NetworkOverviewResp) {
	p := overviewProjection{
		overviewQuery: q, data: data, resp: resp,
		windowSec:    float64(q.toMs-q.fromMs) / 1000,
		groupMembers: make([]healthGroupMember, 0, len(data.byKey)),
	}
	if p.windowSec <= 0 {
		p.windowSec = 3600
	}
	var global overviewTotals
	regions := make(map[string]*overviewTotals)
	// 暂存排名下标。二次回溯更新健康状态后再复制城市排名，避免两处记录不一致。
	bestByCity := make(map[string]int)
	for _, a := range data.byKey {
		item := p.rank(a)
		unavailable := a.unavailCount > 0 && a.unavailCount == a.rounds
		a.fillStatistics(&item, unavailable)
		p.fillHealth(a, &item, unavailable)
		idx := len(resp.TargetRanking)
		resp.TargetRanking = append(resp.TargetRanking, item)
		if unavailable {
			continue
		}
		global.add(&item)
		if item.City != "" {
			if cur, ok := bestByCity[item.City]; !ok || netRankBetter(item, resp.TargetRanking[cur]) {
				bestByCity[item.City] = idx
			}
		}
		if regions[item.Region] == nil {
			regions[item.Region] = &overviewTotals{}
		}
		regions[item.Region].add(&item)
	}
	p.refineOnsets()
	for _, idx := range bestByCity {
		resp.CityRanking = append(resp.CityRanking, resp.TargetRanking[idx])
	}
	sort.Slice(resp.TargetRanking, func(i, j int) bool { return netRankBetter(resp.TargetRanking[i], resp.TargetRanking[j]) })
	sort.Slice(resp.CityRanking, func(i, j int) bool { return netRankBetter(resp.CityRanking[i], resp.CityRanking[j]) })
	for name, totals := range regions {
		resp.RegionStats = append(resp.RegionStats, totals.region(name))
	}
	sort.Slice(resp.RegionStats, func(i, j int) bool { return resp.RegionStats[i].Region < resp.RegionStats[j].Region })
	resp.TargetCount = len(resp.TargetRanking)
	resp.CityCount = len(resp.CityRanking)
	resp.GlobalAvgMs = global.mean.average()
	resp.GlobalP50Ms = global.p50.average()
	resp.GlobalP95Ms = global.p95.average()
	resp.GlobalMaxMs = global.maxMs
	if !q.opts.skipHealthGroups {
		resp.HealthGroups = BuildNetHealthGroups(p.groupMembers)
		resp.elevatedHealthGroups = buildElevatedNetHealthGroups(p.groupMembers)
		resp.healthGroupMembers = p.groupMembers
	}
}

// rank 确定显示名称、位置和采样覆盖率。镜像使用实际采集端的调度能力。
func (p *overviewProjection) rank(a *overviewAggregate) NetworkTargetRank {
	iata := a.meta.IATA
	region := a.meta.Region
	var lat, lon float64
	city := iata
	displayName := a.lastTargetNm
	if th, ok := p.hosts[a.lastTargetH]; ok {
		if th.Name != "" {
			displayName = th.Name
		}
		if iata == "" {
			iata = th.IATA
		}
		if region == "" {
			region = th.Region
		}
		lat, lon = th.Lat, th.Lon
	} else if a.meta.Name != "" {
		displayName = a.meta.Name
	}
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

	// 计算真实采样覆盖率
	periodSec := float64(a.meta.ReportPeriodSec)
	if a.meta.RouteMode != model.RouteRelay && p.hosts[a.metricsHostID].Capabilities.ScheduledNetProbes {
		periodSec = float64(a.meta.SendIntervalSec)
	}
	if periodSec <= 0 {
		periodSec = 15
	}
	expectedRounds := math.Max(1, math.Floor(p.windowSec/periodSec))
	cov := math.Min(100, float64(a.rounds)*100.0/expectedRounds)
	targetHostID := a.lastTargetH
	if targetHostID == "" {
		targetHostID = a.meta.TargetHostID
	}
	return NetworkTargetRank{
		TargetID:    a.targetID,
		TargetName:  displayName,
		TargetHost:  targetHostID,
		Category:    a.meta.Category,
		Region:      region,
		IATA:        iata,
		City:        city,
		Lat:         lat,
		Lon:         lon,
		Protocol:    a.lastProto,
		Family:      a.lastFamily,
		RouteMode:   a.lastRouteMd,
		RelayHostID: a.lastRelayID,
		Coverage:    round2(cov),
		SampleCount: a.sentSum,
		LastTsMs:    a.lastTsMs,
	}
}

// 先按成功样本数加权，完整原始序列用精确分位数，否则从可合并直方图估算。
func (a *overviewAggregate) fillStatistics(item *NetworkTargetRank, allUnavail bool) {
	p50 := 0.0
	p95 := 0.0
	mean := 0.0
	minV := 0.0
	maxV := 0.0
	stdV := 0.0
	loss := 0.0
	avail := 0.0
	status := a.lastStatus

	if allUnavail {
		status = "icmp_unavailable"
	} else {
		if a.minMs != math.MaxFloat64 {
			minV = a.minMs
		}
		maxV = a.maxMs
		if a.rawComplete && len(a.rawRTTs) > 0 {
			qs := model.ExactPercentiles(a.rawRTTs, 0.50, 0.95)
			p50, p95 = qs[0], qs[1]
		} else {
			p50 = model.QuantileFromHistClamped(a.hist, 0.50, minV, maxV)
			p95 = model.QuantileFromHistClamped(a.hist, 0.95, minV, maxV)
		}
		if a.wMeanDenom > 0 {
			mean = a.wMeanSum / float64(a.wMeanDenom)
			stdV = a.wStdSum / float64(a.wMeanDenom)
		} else if a.roundMeanCnt > 0 {
			mean = a.roundMeanSum / float64(a.roundMeanCnt)
		}
		if p95 == 0 && a.okSum > 0 {
			p95 = a.lastP95
		}
		if p50 == 0 && a.okSum > 0 {
			p50 = mean
		}
		if maxV > 0 && p95 > maxV {
			p95 = maxV
		}
		if minV > 0 && p95 > 0 && p95 < minV {
			p95 = minV
		}
		if p95 > 0 && p50 > p95 {
			p50 = p95
		}
		if maxV > 0 && p50 > maxV {
			p50 = maxV
		}
		if minV > 0 && p50 > 0 && p50 < minV {
			p50 = minV
		}
		if a.sentSum > 0 {
			loss = float64(a.sentSum-a.okSum) * 100.0 / float64(a.sentSum)
			avail = float64(a.okSum) * 100.0 / float64(a.sentSum)
		}
	}

	item.P50Ms = round2(p50)
	item.P95Ms = round2(p95)
	item.MeanMs = round2(mean)
	item.MinMs = round2(minV)
	item.MaxMs = round2(maxV)
	item.StdDevMs = round2(stdV)
	item.LossPct = round2(loss)
	item.AvailPct = round2(avail)
	item.Status = status
}

// 排名中的链路值已经保留两位小数。按百分之一累加避免 map 遍历顺序影响临界值的舍入。
type overviewAverage struct {
	hundredths int64
	count      int
}

func (a *overviewAverage) add(value float64) {
	a.hundredths += int64(math.Round(value * 100))
	a.count++
}

func (a overviewAverage) average() float64 {
	if a.count == 0 {
		return 0
	}
	return math.Round(float64(a.hundredths)/float64(a.count)) / 100
}

type overviewTotals struct {
	p50, p95, mean, loss overviewAverage
	maxMs                float64
}

func (t *overviewTotals) add(item *NetworkTargetRank) {
	if item.P50Ms > 0 {
		t.p50.add(item.P50Ms)
	}
	if item.P95Ms > 0 {
		t.p95.add(item.P95Ms)
	}
	if item.MeanMs > 0 {
		t.mean.add(item.MeanMs)
	}
	if item.MaxMs > t.maxMs {
		t.maxMs = item.MaxMs
	}
	// 区域丢包率保留所有有效链路（含零丢包），分母等于节点数。
	t.loss.add(item.LossPct)
}

func (t *overviewTotals) region(name string) NetworkRegionStat {
	return NetworkRegionStat{
		Region:    name,
		NodeCount: t.loss.count,
		AvgP50Ms:  t.p50.average(),
		AvgP95Ms:  t.p95.average(),
		AvgMeanMs: t.mean.average(),
		AvgMaxMs:  t.maxMs,
		AvgLoss:   t.loss.average(),
	}
}

// netRankBetter 将可达节点按 P95 升序排在前面，完全超时或 icmp_unavailable 沉底（W-18）。
func netRankBetter(a, b NetworkTargetRank) bool {
	aBad := a.Status == "icmp_unavailable" || a.LossPct >= 100 || a.P95Ms <= 0
	bBad := b.Status == "icmp_unavailable" || b.LossPct >= 100 || b.P95Ms <= 0
	if aBad != bBad {
		return !aBad
	}
	if a.P95Ms != b.P95Ms {
		return a.P95Ms < b.P95Ms
	}
	return a.TargetName < b.TargetName
}
