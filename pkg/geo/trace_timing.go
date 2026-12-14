package geo

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

// 单模石英光纤理论往返光速约 102 km/ms，放宽约 6% 以容纳抖动与大圆距离误差。
const (
	fiberStrictRoundTripKMPerMS = 102.0
	fiberRoundTripKMPerMS       = 108.0
	fiberOneWayKMPerMS          = 2 * fiberRoundTripKMPerMS
	fiberStrictOneWayKMPerMS    = 2 * fiberStrictRoundTripKMPerMS
)

type traceTTL struct {
	ttl    int
	minRTT float64
	votes  []traceVote
}

func minPositiveRTT(current, sample float64) float64 {
	if sample > 0 && (current <= 0 || sample < current) {
		return sample
	}
	return current
}

// 按 TTL 排序索引，不改调用方切片。保留同 TTL 原顺序，因为同城选代表时会优先使用先收到的标签。
func traceOrder(hops []RawTraceHop) []int {
	order := make([]int, 0, len(hops))
	sorted := true
	for i, h := range hops {
		if h.Timeout {
			continue
		}
		if len(order) > 0 && hops[order[len(order)-1]].TTL > h.TTL {
			sorted = false
		}
		order = append(order, i)
	}
	if !sorted {
		slices.SortStableFunc(order, func(i, j int) int { return cmp.Compare(hops[i].TTL, hops[j].TTL) })
	}
	return order
}

// 无法定位到具体城市的有效 RTT 仍影响后缀最小值和终点回落判断。
func (r *traceRoute) groupHops(hops []RawTraceHop) []traceTTL {
	order := traceOrder(hops)
	groups := make([]traceTTL, 0, len(order))
	samples := make([]traceVote, 0, len(order))
	for len(order) > 0 {
		g := traceTTL{ttl: hops[order[0]].TTL}
		start := len(samples)
		for len(order) > 0 && hops[order[0]].TTL == g.ttl {
			h := hops[order[0]]
			order = order[1:]
			var validRTT float64
			if h.RTTMs > 0 && !math.IsInf(h.RTTMs, 0) {
				validRTT = h.RTTMs
				g.minRTT = minPositiveRTT(g.minRTT, validRTT)
			}
			c, ok := parseTraceCandidate(h)
			if ok {
				c.effRTT = validRTT
				samples = append(samples, traceVote{traceCandidate: c, count: 1, isDst: r.atDestination(c)})
			}
		}
		g.votes = samples[start:len(samples):len(samples)]
		groups = append(groups, g)
	}
	return groups
}

func parseTraceCandidate(h RawTraceHop) (traceCandidate, bool) {
	label, code, lat, lon, manual := resolveManualTraceHop(h)
	if !manual {
		var ok bool
		label, code, lat, lon, ok = ResolveTraceLocation(h.Location)
		if !ok {
			return traceCandidate{}, false
		}
	}
	c := traceCandidate{tracePoint: tracePoint{lat, lon}, label: label, code: code,
		tag: strings.TrimSpace(h.Tag), asn: strings.TrimSpace(h.ASN), manual: manual,
		rtt: h.RTTMs, ttlCount: 1}
	return c, true
}

// 目标城市需要至少与其他城市平票，而且从源城到此的物理距离要能由后缀 RTT 支撑。
// 人工标定的终点不受多数票和时延限制。
func (r *traceRoute) credibleDestination(g traceTTL, suffixMin float64) bool {
	dst, other := 0, 0
	for _, v := range g.votes {
		if !v.isDst {
			other++
			continue
		}
		if v.manual {
			return true
		}
		if !r.hasSrc || r.directKM <= 500 || suffixMin <= 0 || suffixMin >= r.directKM/fiberRoundTripKMPerMS {
			dst++
		}
	}
	return dst > 0 && dst >= other
}

func (r *traceRoute) destinationCut(groups []traceTTL) (cut int, lastRTT float64) {
	var lastTTL int
	var suffixMin, previous float64
	for i := len(groups) - 1; i >= 0; i-- {
		g := groups[i]
		if g.minRTT > 0 {
			suffixMin = minPositiveRTT(suffixMin, g.minRTT)
			if lastRTT == 0 {
				lastTTL, lastRTT = g.ttl, g.minRTT
			} else if previous == 0 {
				previous = g.minRTT
			}
		}
		if r.credibleDestination(g, suffixMin) {
			cut = g.ttl
		}
	}
	// 缺少目标城市时，用最后有效 TTL 的显著时延回落识别非对称返回的终点响应。
	if cut == 0 && lastRTT >= 60 && previous-lastRTT >= 20 && lastRTT < previous*0.85 {
		cut = lastTTL
	}
	return cut, lastRTT
}

// 逆序维护两段后缀最小 RTT。只在本 TTL 处理完后纳入它的样本，防止同 TTL 的本地分支压低跨洋分支。
func (r *traceRoute) filterByRTT(groups []traceTTL) ([]traceTTL, float64) {
	cut, lastRTT := r.destinationCut(groups)
	var before, terminal float64
	for i := len(groups) - 1; i >= 0; i-- {
		g := &groups[i]
		g.votes = r.cityVotes(g.votes, before, terminal)
		if cut <= 0 || g.ttl < cut {
			before = minPositiveRTT(before, g.minRTT)
		}
		if cut != 0 && g.ttl >= cut {
			terminal = minPositiveRTT(terminal, g.minRTT)
		}
	}
	// 只有实际存在候选城市的 TTL 才能作为下一跳投票依据。
	return slices.DeleteFunc(groups, func(g traceTTL) bool { return len(g.votes) == 0 }), lastRTT
}

// 终点低延迟能由绕远去程加直连回程解释时，保留远距中转本身的有效时延。
func (r *traceRoute) allowAsymmetricReturn(v traceVote, effective, terminal float64) bool {
	if v.isDst || !r.hasSrc || !r.hasDst {
		return false
	}
	fromSrc := r.src.distance(v.tracePoint)
	if fromSrc > 500 && effective >= fromSrc/fiberRoundTripKMPerMS && fromSrc > r.directKM+500 {
		return terminal >= (fromSrc+v.distance(r.dst)+r.directKM)/fiberOneWayKMPerMS
	}
	return false
}

// 同城多样本和后续非终点 TTL 可消除路由器 ICMP 限速造成的高延迟毛刺。
func (r *traceRoute) effectiveRTT(v traceVote, cityMin, before, terminal float64) float64 {
	eff := minPositiveRTT(v.effRTT, cityMin)
	eff = minPositiveRTT(eff, before)
	if terminal > 0 && (eff <= 0 || terminal < eff && !r.allowAsymmetricReturn(v, eff, terminal)) {
		return terminal
	}
	return eff
}

func (r *traceRoute) physicallyPossible(v traceVote) bool {
	if v.manual || !r.hasSrc || v.effRTT <= 0 {
		return true
	}
	d := r.src.distance(v.tracePoint)
	return !(d > 500 && v.effRTT < d/fiberRoundTripKMPerMS)
}
