package geo

import (
	"cmp"
	"math"
	"slices"
)

type traceVote struct {
	traceCandidate
	count   int
	isDst   bool
	forward bool
}

// 同一城市的样本共享最小有效时延，但独立通过物理校验后才计票。
// 原地压缩为每城一个代表，保留最小和最大有效 RTT，供后续判断终点回落。
func (r *traceRoute) cityVotes(samples []traceVote, before, terminal float64) []traceVote {
	cityMin := make(map[string]float64)
	for _, sample := range samples {
		cityMin[sample.code] = minPositiveRTT(cityMin[sample.code], sample.effRTT)
	}
	votes := samples[:0]
	byCode := make(map[string]int)
	for _, v := range samples {
		v.effRTT = r.effectiveRTT(v, cityMin[v.code], before, terminal)
		if !r.physicallyPossible(v) {
			continue
		}
		v.maxEff = v.effRTT
		if index, ok := byCode[v.code]; ok {
			votes[index].include(v.traceCandidate)
		} else {
			byCode[v.code] = len(votes)
			votes = append(votes, v)
		}
	}
	return votes
}

func (v *traceVote) include(c traceCandidate) {
	v.count++
	eff := minPositiveRTT(v.effRTT, c.effRTT)
	maxEff := max(v.maxEff, c.maxEff)
	if c.manual && !v.manual || c.tag != "" && v.tag == "" || c.rtt > 0 && (v.rtt <= 0 || c.rtt < v.rtt) {
		if c.tag == "" {
			c.tag = v.tag
		}
		c.manual = c.manual || v.manual
		v.traceCandidate = c
	}
	v.effRTT, v.maxEff = eff, maxEff
}

func compareDistance(a, b, ref tracePoint) int {
	da, db := ref.distance(a), ref.distance(b)
	if math.Abs(da-db) > 50 {
		return cmp.Compare(da, db)
	}
	return 0
}

// 人工标定优先，其次按票数、前瞻结果、与上一跳的距离和城市代码择优。
// 前瞻选下一跳时不再递归前瞻，其他排序规则相同。
func pickTraceVote(votes []traceVote, prev tracePoint, hasPrev bool, anchor tracePoint) traceCandidate {
	if len(votes) > 1 {
		slices.SortFunc(votes, func(a, b traceVote) int {
			switch {
			case a.manual != b.manual:
				if a.manual {
					return -1
				}
				return 1
			case a.count != b.count:
				return cmp.Compare(b.count, a.count)
			case a.forward != b.forward:
				if a.forward {
					return -1
				}
				return 1
			}
			if a.forward {
				if d := compareDistance(a.tracePoint, b.tracePoint, anchor); d != 0 {
					return d
				}
			}
			if hasPrev {
				if d := compareDistance(a.tracePoint, b.tracePoint, prev); d != 0 {
					return d
				}
			}
			return cmp.Compare(a.code, b.code)
		})
	}
	return votes[0].traceCandidate
}

func (r *traceRoute) localTopCount(votes []traceVote) int {
	top := 0
	for _, v := range votes {
		if v.manual {
			return 0
		}
		top = max(top, v.count)
	}
	for _, v := range votes {
		if v.count == top && r.src.distance(v.tracePoint) < 95 && v.effRTT < 20 {
			return top
		}
	}
	return 0
}

// 同 TTL 出现源城低时延分支和跨洋分支时，必须同时满足地理顺路、时延连续和光纤物理下限。
func (r *traceRoute) supportsForwardHop(c, next traceCandidate, toNext float64) bool {
	if r.atDestination(c) {
		return false
	}
	fromSrc := r.src.distance(c.tracePoint)
	if fromSrc <= 1000 || c.effRTT <= 0 || c.effRTT < fromSrc/fiberStrictRoundTripKMPerMS {
		return false
	}
	gap := c.distance(next.tracePoint)
	if gap > 2500 || gap >= toNext*0.40 || fromSrc+gap > toNext+1500 {
		return false
	}
	raw := c.rtt
	if raw <= 0 {
		raw = c.effRTT
	}
	return !(c.effRTT < next.effRTT*0.55 || raw > next.effRTT*1.35+20)
}

func (r *traceRoute) preferForwardHop(votes, next []traceVote, prev tracePoint, hasPrev bool) tracePoint {
	top := r.localTopCount(votes)
	if top == 0 {
		return tracePoint{}
	}
	// 前瞻投票不得改变下一组原始顺序或其后续的平票结果。
	if len(next) > 1 {
		next = slices.Clone(next)
	}
	anchor := pickTraceVote(next, prev, hasPrev, tracePoint{})
	toNext := r.src.distance(anchor.tracePoint)
	if r.atDestination(anchor) || !(toNext > 1000 && anchor.effRTT > 0 && anchor.effRTT >= toNext/fiberRoundTripKMPerMS) {
		return tracePoint{}
	}
	for i, v := range votes {
		votes[i].forward = v.count == top && r.supportsForwardHop(v.traceCandidate, anchor, toNext)
	}
	return anchor.tracePoint
}
