package domain

import (
	"sort"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

type overviewOnset struct {
	rankIdx       int
	groupIdx      int
	mHost         string
	excludeRelay  bool
	key           linkKey
	targetID      string
	lo            int64
	hi            int64
	recentRounds  []linkRoundSample
	lastLiveTs    int64
	base          linkBaseline
	pathInfo      linkPathInfo
	rollupBuckets []storage.NetRollup5mBucket
	inScope       bool
}

type overviewClusterKey struct {
	mHost        string
	excludeRelay bool
}

type overviewCluster struct {
	mHost        string
	excludeRelay bool
	lo           int64
	hi           int64
	reqIndices   []int
	targetSet    map[string]struct{}
	wantedKeys   map[linkKey]struct{}
	rowsByKey    map[linkKey][]linkRoundSample
}

// 对同一采集端且中继过滤一致的请求合批，单簇跨度上限一小时。
func clusterOverviewOnsets(pending []overviewOnset) []*overviewCluster {
	groups := make(map[overviewClusterKey][]int)
	for i, req := range pending {
		k := overviewClusterKey{mHost: req.mHost, excludeRelay: req.excludeRelay}
		groups[k] = append(groups[k], i)
	}
	var clusters []*overviewCluster
	const maxSpanMs int64 = 3600 * 1000
	for key, indices := range groups {
		sort.Slice(indices, func(i, j int) bool {
			a, b := pending[indices[i]], pending[indices[j]]
			if a.lo != b.lo {
				return a.lo < b.lo
			}
			return a.hi < b.hi
		})
		var current *overviewCluster
		for _, i := range indices {
			req := pending[i]
			if current == nil || max(current.hi, req.hi)-current.lo > maxSpanMs {
				current = &overviewCluster{mHost: key.mHost, excludeRelay: key.excludeRelay, lo: req.lo, hi: req.hi,
					targetSet: make(map[string]struct{}), wantedKeys: make(map[linkKey]struct{})}
				clusters = append(clusters, current)
			}
			current.hi = max(current.hi, req.hi)
			current.targetSet[req.targetID] = struct{}{}
			current.wantedKeys[req.key] = struct{}{}
			current.reqIndices = append(current.reqIndices, i)
		}
	}
	return clusters
}

func (cl *overviewCluster) load(s *Service) {
	tids := make([]string, 0, len(cl.targetSet))
	for tid := range cl.targetSet {
		tids = append(tids, tid)
	}
	rowsByKey := make(map[linkKey][]linkRoundSample, len(cl.wantedKeys))
	_ = s.Metrics.StreamNetProbeRaw(cl.mHost, tids, "", "", "", cl.excludeRelay, cl.lo, cl.hi, func(sm storage.NetProbeAggRow) {
		if sm.StatusCode == "icmp_unavailable" {
			return
		}
		k := makeLinkKey(sm.TargetID, sm.Protocol, sm.Family, sm.RouteMode, sm.RelayHostID)
		if _, want := cl.wantedKeys[k]; !want {
			return
		}
		rp50 := sm.MeanMs
		if sm.SuccessCount > 0 && len(sm.RawBlob) > 0 {
			if dec := model.DecodeRawSamplesMs(sm.RawBlob); len(dec) > 0 {
				if v := model.ExactPercentile(dec, 0.50); v > 0 {
					rp50 = v
				}
			}
		} else if sm.SuccessCount > 0 && len(sm.HistBuckets) > 0 {
			if v := model.QuantileFromHistClamped(sm.HistBuckets, 0.50, sm.MinMs, sm.MaxMs); v > 0 {
				rp50 = v
			}
		}
		rowsByKey[k] = append(rowsByKey[k], linkRoundSample{
			TimestampMs:  sm.TimestampMs,
			SentCount:    sm.SentCount,
			SuccessCount: sm.SuccessCount,
			StatusCode:   sm.StatusCode,
			P50Ms:        rp50,
			P95Ms:        sm.P95Ms,
			StdDevMs:     sm.StdDevMs,
			Rounds:       1,
		})
	})
	cl.rowsByKey = rowsByKey
}

func (p *overviewProjection) refineOnsets() {
	if len(p.pending) == 0 {
		return
	}
	clusters := clusterOverviewOnsets(p.pending)
	runBounded(len(clusters), 6, func(i int) { clusters[i].load(p.svc) })
	for _, cl := range clusters {
		for _, idx := range cl.reqIndices {
			po := &p.pending[idx]
			p.refineOneOnset(po, cl.rowsByKey[po.key])
		}
	}
}

func (p *overviewProjection) refineOneOnset(po *overviewOnset, allRows []linkRoundSample) {
	rawRangeFn := func(lo, hi int64) []linkRoundSample {
		if len(allRows) == 0 {
			return nil
		}
		var narrow []linkRoundSample
		for _, r := range allRows {
			if r.TimestampMs >= lo && r.TimestampMs <= hi {
				narrow = append(narrow, r)
			}
		}
		return narrow
	}
	lDTO, hDTO := evaluateLinkLiveAndHealthWithSensitivity(po.recentRounds, po.lastLiveTs, po.base, p.nowMs, po.pathInfo, po.rollupBuckets, rawRangeFn, p.resp.AnomalySensitivity)
	if !po.inScope {
		applyScopeSuppression(hDTO)
	}
	p.resp.TargetRanking[po.rankIdx].Live = lDTO
	p.resp.TargetRanking[po.rankIdx].Health = hDTO
	if po.groupIdx >= 0 {
		p.groupMembers[po.groupIdx].StartedAtMs = hDTO.StartedAtMs
	}
}
