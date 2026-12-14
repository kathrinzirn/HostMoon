package geo

import "slices"

func (r *traceRoute) selectPath(groups []traceTTL, lastRTT float64) ([]traceCandidate, float64) {
	prev, hasPrev := r.src, r.hasSrc
	path := make([]traceCandidate, 0, len(groups))
	var dstRTT float64
	reached := false
	for i, g := range groups {
		var anchor tracePoint
		if r.hasSrc && !reached && len(g.votes) > 1 && i+1 < len(groups) {
			anchor = r.preferForwardHop(g.votes, groups[i+1].votes, prev, hasPrev)
		}
		c := pickTraceVote(g.votes, prev, hasPrev, anchor)
		switch {
		case r.atDestination(c):
			dstRTT = r.destinationRTT(path, c, dstRTT, reached)
			reached = true
		case reached && !c.manual:
			// 丢弃抵达终点后的自动定位噪声，保留管理员明确标定的跳点。
			continue
		case r.hasSrc && c.distance(r.src) < 95:
			if c.effRTT < 20 {
				// 后续低时延跳仍在本地时，之前的远距网关通常是 GeoIP 错标。
				path = slices.DeleteFunc(path, func(p traceCandidate) bool { return !p.manual })
			}
		case len(path) > 0 && path[len(path)-1].sameCity(c):
			last := &path[len(path)-1]
			if last.tag == "" {
				last.tag = c.tag
			}
			if last.asn == "" {
				last.asn = c.asn
			}
			last.mergeTiming(c)
		default:
			path = append(path, c)
		}
		prev, hasPrev = c.tracePoint, true
	}
	if dstRTT <= 0 {
		dstRTT = lastRTT
	}
	return path, dstRTT
}

func (c traceCandidate) sameCity(next traceCandidate) bool {
	return c.code == next.code || !c.manual && !next.manual && c.distance(next.tracePoint) < 110
}

func (c *traceCandidate) mergeTiming(next traceCandidate) {
	c.ttlCount += next.ttlCount
	c.manual = c.manual || next.manual
	c.rtt = minPositiveRTT(c.rtt, next.rtt)
	c.effRTT = minPositiveRTT(c.effRTT, next.effRTT)
	c.maxEff = max(c.maxEff, next.maxEff)
}

// 终点 TCP 响应绕过先前的回程时，入口时延可能显著高于最后一个样本。前一跳和物理路径必须都能支持这一解释。
func (r *traceRoute) asymmetricDrop(path []traceCandidate, entry, terminal float64) bool {
	if entry <= 0 || terminal <= 0 || len(path) == 0 || !r.hasSrc || !r.hasDst {
		return false
	}
	if !(terminal < entry*0.85 && entry-terminal > 15) {
		return false
	}
	last := path[len(path)-1]
	if max(last.maxEff, last.effRTT) < entry*0.70 {
		return false
	}
	return terminal >= (r.src.distance(last.tracePoint)+last.distance(r.dst)+r.directKM)/fiberOneWayKMPerMS
}

func (r *traceRoute) destinationRTT(path []traceCandidate, c traceCandidate, current float64, reached bool) float64 {
	sample := c.effRTT
	if !reached && c.rtt > 0 && c.rtt > sample && r.asymmetricDrop(path, c.rtt, sample) {
		sample = c.rtt
	}
	if sample > 0 && (current <= 0 || sample < current && !r.asymmetricDrop(path, current, sample)) {
		return sample
	}
	return current
}

// 处于非对称与对称物理下限之间的绕行，需有额外的光纤时延裕量。远距跨洋场景使用原始 RTT，
// 允许后续泛化位置的低 RTT 收紧有效值。常规绕行需要下游时延或相邻多个 TTL 佐证。
func (r *traceRoute) supportedDetour(cur traceCandidate, detour, forward, direct, nextRTT float64) bool {
	fromSrc := r.src.distance(cur.tracePoint)
	if fromSrc <= 0 {
		return false
	}
	support := cur.effRTT
	if support <= 0 {
		support = cur.rtt
	}
	raw := cur.rtt
	if raw <= 0 {
		raw = support
	}
	if support <= 0 || support < fromSrc/fiberRoundTripKMPerMS {
		return false
	}
	symStrict := fromSrc / fiberStrictRoundTripKMPerMS
	directStrict := direct / fiberStrictRoundTripKMPerMS
	asymStrict := (forward + direct) / fiberStrictOneWayKMPerMS
	if detour >= 5000 && directStrict > 0 && nextRTT >= directStrict*2.5 && raw >= symStrict*1.08 {
		return true
	}
	return support >= symStrict*1.15 && (nextRTT >= asymStrict*1.10 || cur.ttlCount >= 2 || directStrict > 0 && nextRTT >= directStrict*2)
}

type traceNeighbor struct {
	tracePoint
	rtt float64
}

func (c traceCandidate) neighbor() traceNeighbor {
	return traceNeighbor{c.tracePoint, c.effRTT}
}

// 物理绕行校验。首跳和中间跳的绕行阈值分别为 400 和 800 km。
// 去程累计路径给出对称下限，加上直连回程再除以单程光速给出非对称下限。
func (r *traceRoute) impossibleDetour(prev, next traceNeighbor, cur traceCandidate, first bool, cumulative float64) bool {
	if cur.manual || next.rtt <= 0 || first && !r.hasSrc {
		return false
	}
	d1, d2 := prev.distance(cur.tracePoint), cur.distance(next.tracePoint)
	detour := d1 + d2 - prev.distance(next.tracePoint)
	smallDelta := prev.rtt >= 0 && next.rtt-prev.rtt < (d1+d2)/112.0*0.72
	if !r.hasSrc {
		return detour > 800 && smallDelta
	}
	threshold := 800.0
	if first {
		threshold = 400
	}
	forward := cumulative + d1 + d2
	if !(detour > threshold && next.rtt < forward/fiberRoundTripKMPerMS) {
		return false
	}
	direct := next.distance(r.src)
	if next.rtt < (forward+direct)/fiberOneWayKMPerMS {
		return true
	}
	return (first || smallDelta) && !r.supportedDetour(cur, detour, forward, direct, next.rtt)
}

// 删除一个跳点可能让前后两城相邻。每轮只向左压缩，未处理的下一跳始终取自本轮原序列。
func (r *traceRoute) removeDetours(path []traceCandidate, dstRTT float64) []traceCandidate {
	for pass := 0; pass < 8 && len(path) > 0; pass++ {
		kept := path[:0]
		cumulative := 0.0
		for i, cur := range path {
			prev := traceNeighbor{tracePoint: r.src}
			if len(kept) > 0 {
				prev = kept[len(kept)-1].neighbor()
			}
			var next traceNeighbor
			if i+1 < len(path) {
				next = path[i+1].neighbor()
			} else if r.hasDst {
				next = traceNeighbor{r.dst, dstRTT}
			}
			if r.impossibleDetour(prev, next, cur, len(kept) == 0, cumulative) {
				continue
			}
			if len(kept) > 0 && kept[len(kept)-1].sameCity(cur) {
				kept[len(kept)-1].mergeTiming(cur)
				continue
			}
			if len(kept) > 0 || r.hasSrc {
				cumulative += prev.distance(cur.tracePoint)
			}
			kept = append(kept, cur)
		}
		if len(kept) == len(path) {
			break
		}
		path = kept
	}
	return path
}

// A -> B -> A 的单跳回弹通常来自定位漂移。保留人工标定以及有明确时延台阶支撑的远距绕行。
func isTraceBounce(prev, cur, next traceCandidate) bool {
	if cur.manual || !(prev.code == next.code || prev.distance(next.tracePoint) < 150) {
		return false
	}
	distance := prev.distance(cur.tracePoint)
	return !(distance > 1200 && cur.effRTT > 0 && prev.effRTT > 0 && cur.effRTT-prev.effRTT >= distance/112.0)
}

func removeBounces(path []traceCandidate) []traceCandidate {
	kept := path[:0]
	for i, cur := range path {
		if len(kept) > 0 {
			prev := &kept[len(kept)-1]
			if i+1 < len(path) && isTraceBounce(*prev, cur, path[i+1]) {
				continue
			}
			if prev.sameCity(cur) {
				prev.manual = prev.manual || cur.manual
				continue
			}
		}
		kept = append(kept, cur)
	}
	return kept
}
