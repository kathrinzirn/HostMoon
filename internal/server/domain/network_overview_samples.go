package domain

import (
	"encoding/json"
	"math"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

// 总览窗口的统计量与近 16 分钟的实时诊断分开存储，历史查询仍显示当前健康状态。
type overviewSamples struct {
	byKey     map[linkKey]*overviewAggregate
	liveByKey map[linkKey]*overviewLive
}

func newOverviewSamples(n int) overviewSamples {
	return overviewSamples{
		byKey:     make(map[linkKey]*overviewAggregate, n),
		liveByKey: make(map[linkKey]*overviewLive, n),
	}
}

type overviewBucket struct {
	bucketMs int64
	rounds   int
	sent     int
	ok       int
	minMs    float64
	maxMs    float64
	mwSum    float64
	mwCnt    int
	stdSum   float64
	p95Sum   float64
	p95Cnt   int
	hist     []uint32
}

type overviewLive struct {
	rounds    []linkRoundSample
	lastAnyTs int64
}

type overviewAggregate struct {
	key           linkKey
	metricsHostID string
	targetID      string
	meta          model.NetProbeTarget
	lastTsMs      int64
	lastTargetNm  string
	lastTargetH   string
	lastStatus    string
	lastP95       float64
	lastProto     model.ProbeProtocol
	lastFamily    string
	lastRouteMd   model.ProbeRouteMode
	lastRelayID   string
	hist          []uint32
	rawRTTs       []float64
	rawComplete   bool
	sentSum       int
	okSum         int
	wMeanSum      float64 // 按成功样本数加权的延迟总和，确保跨轮合并均值数学准确（G4）
	wMeanDenom    int
	roundMeanSum  float64
	roundMeanCnt  int
	minMs         float64
	maxMs         float64
	wStdSum       float64
	rounds        int
	unavailCount  int
	useFallback   bool
	raw5m         map[int64]*overviewBucket
}

const maxExactRawRTTs = 50000

// record 返回样本是否落在用户查询窗口内。主源和镜像用同一套统计规则。
func (q *overviewQuery) record(dst *overviewSamples, hb *cachedHostBaselines, sm *storage.NetProbeAggRow, meta *model.NetProbeTarget, metricsHostID string) bool {
	key := makeLinkKey(sm.TargetID, sm.Protocol, sm.Family, sm.RouteMode, sm.RelayHostID)
	inWindow := sm.TimestampMs >= q.fromMs && sm.TimestampMs <= q.toMs
	var raw []float64
	var decoded bool
	if inWindow {
		a := dst.byKey[key]
		if a == nil {
			a = &overviewAggregate{
				key:           key,
				metricsHostID: metricsHostID,
				targetID:      sm.TargetID,
				hist:          make([]uint32, len(model.HistBoundsMs)),
				rawComplete:   true,
				minMs:         math.MaxFloat64,
				lastProto:     sm.Protocol,
				lastFamily:    sm.Family,
				lastRouteMd:   sm.RouteMode,
				lastRelayID:   sm.RelayHostID,
				useFallback:   q.toMs-q.fromMs <= 48*3600*1000 && needOverviewFallback(hb, key),
			}
			if meta != nil {
				a.meta = *meta
			}
			dst.byKey[key] = a
		}
		raw, decoded = a.ingest(sm)
	}
	if q.inlineLive && sm.TimestampMs >= q.liveLoMs {
		q.recordLive(dst.liveByKey, key, sm, raw, decoded)
	}
	return inWindow
}

func needOverviewFallback(hb *cachedHostBaselines, key linkKey) bool {
	if hb == nil {
		return true
	}
	clb, ok := hb.byKey[key]
	return !ok || clb.baseline.Source == "insufficient" || len(clb.buckets) == 0
}

func (q *overviewQuery) recordLive(dstLive map[linkKey]*overviewLive, key linkKey, sm *storage.NetProbeAggRow, decodedRaw []float64, hasDecoded bool) {
	if sm.TimestampMs < q.liveLoMs || sm.TimestampMs > q.liveHiMs {
		return
	}
	lc, ok := dstLive[key]
	if !ok {
		lc = &overviewLive{rounds: make([]linkRoundSample, 0, 32)}
		dstLive[key] = lc
	}
	if sm.TimestampMs > lc.lastAnyTs {
		lc.lastAnyTs = sm.TimestampMs
	}
	if sm.StatusCode == "icmp_unavailable" {
		return
	}
	roundInc := sm.Rounds
	if roundInc <= 0 {
		roundInc = 1
	}
	var succRaw []float64
	if sm.SuccessCount > 0 && sm.TimestampMs >= q.liveRawLoMs && len(sm.RawBlob) > 0 {
		if !hasDecoded {
			decodedRaw = model.DecodeRawSamplesMs(sm.RawBlob)
			hasDecoded = true
		}
		if len(decodedRaw) > 0 {
			succRaw = make([]float64, 0, len(decodedRaw))
			for _, rv := range decodedRaw {
				if rv >= 0 && !math.IsNaN(rv) && !math.IsInf(rv, 0) {
					succRaw = append(succRaw, rv)
				}
			}
		}
	}
	p50 := 0.0
	if len(succRaw) > 0 {
		p50 = model.ExactPercentile(succRaw, 0.50)
	} else if sm.SuccessCount > 0 {
		if len(sm.HistBuckets) > 0 {
			p50 = model.QuantileFromHistClamped(sm.HistBuckets, 0.50, sm.MinMs, sm.MaxMs)
		} else if len(sm.RawBlob) > 0 {
			rawVals := decodedRaw
			if !hasDecoded {
				rawVals = model.DecodeRawSamplesMs(sm.RawBlob)
			}
			if len(rawVals) > 0 {
				p50 = model.ExactPercentile(rawVals, 0.50)
			}
		}
		if p50 <= 0 {
			p50 = sm.MeanMs
		}
	}
	lc.rounds = append(lc.rounds, linkRoundSample{
		TimestampMs:  sm.TimestampMs,
		SentCount:    sm.SentCount,
		SuccessCount: sm.SuccessCount,
		StatusCode:   sm.StatusCode,
		P50Ms:        p50,
		P95Ms:        sm.P95Ms,
		StdDevMs:     sm.StdDevMs,
		Rounds:       roundInc,
		RawRTTs:      succRaw,
	})
}

func (a *overviewAggregate) ingest(sm *storage.NetProbeAggRow) ([]float64, bool) {
	if sm.TimestampMs >= a.lastTsMs {
		a.lastTsMs = sm.TimestampMs
		a.lastTargetNm = sm.TargetName
		a.lastTargetH = sm.TargetHost
		a.lastStatus = sm.StatusCode
		a.lastP95 = sm.P95Ms
		a.lastProto = sm.Protocol
		a.lastFamily = sm.Family
		a.lastRouteMd = sm.RouteMode
		a.lastRelayID = sm.RelayHostID
	}
	roundInc := sm.Rounds
	if roundInc <= 0 {
		roundInc = 1
	}
	a.rounds += roundInc
	if sm.StatusCode == "icmp_unavailable" {
		a.unavailCount += roundInc
		return nil, false
	}
	a.sentSum += sm.SentCount
	a.okSum += sm.SuccessCount
	if sm.SuccessCount > 0 && sm.MeanMs > 0 {
		a.wMeanSum += sm.MeanMs * float64(sm.SuccessCount)
		a.wMeanDenom += sm.SuccessCount
		a.roundMeanSum += sm.MeanMs * float64(roundInc)
		a.roundMeanCnt += roundInc
		if sm.MinMs > 0 && sm.MinMs < a.minMs {
			a.minMs = sm.MinMs
		}
		if sm.MaxMs > a.maxMs {
			a.maxMs = sm.MaxMs
		}
		a.wStdSum += sm.StdDevMs * float64(sm.SuccessCount)
	}

	raw, decoded, hist := a.distribution(sm)
	if a.useFallback {
		a.addBucket(sm, roundInc, raw, hist)
	}
	return raw, decoded
}

func (a *overviewAggregate) addHistogram(hist []uint32) {
	for i, count := range hist {
		if i >= len(a.hist) {
			break
		}
		a.hist[i] += count
	}
}

// 全量直方图从首轮开始累积。超过精确样本上限或遇到旧版聚合行时，仍保留前序轮次。
func (a *overviewAggregate) distribution(sm *storage.NetProbeAggRow) ([]float64, bool, []uint32) {
	if sm.SuccessCount <= 0 {
		return nil, false, nil
	}
	if !a.rawComplete && len(sm.HistBuckets) > 0 {
		a.addHistogram(sm.HistBuckets)
		return nil, false, sm.HistBuckets
	}
	var rawVals []float64
	decoded := len(sm.RawBlob) > 0
	if decoded {
		rawVals = model.DecodeRawSamplesMs(sm.RawBlob)
	}
	validRaw := 0
	for _, rv := range rawVals {
		if rv < 0 {
			continue
		}
		validRaw++
		if rv > 0 && rv < a.minMs {
			a.minMs = rv
		}
		if rv > 0 && rv > a.maxMs {
			a.maxMs = rv
		}
		model.AddSampleToHist(a.hist, rv)
		if a.rawComplete {
			if len(a.rawRTTs) < maxExactRawRTTs {
				a.rawRTTs = append(a.rawRTTs, rv)
			} else {
				a.rawComplete = false
				a.rawRTTs = nil
			}
		}
	}

	if validRaw > 0 {
		return rawVals, decoded, nil
	}
	a.rawComplete = false
	a.rawRTTs = nil
	hist := sm.HistBuckets
	if len(hist) == 0 && sm.HistJSON != "" {
		hist = nil
		if json.Unmarshal([]byte(sm.HistJSON), &hist) != nil {
			hist = nil
		}
	}
	a.addHistogram(hist)
	return rawVals, decoded, hist
}

// 仅在 24h 缓存基线缺失或不足时构造窗口内 5 分钟桶。
func (a *overviewAggregate) addBucket(sm *storage.NetProbeAggRow, roundInc int, rawVals []float64, parsedHist []uint32) {
	const b5Ms int64 = 5 * 60 * 1000
	bms := (sm.TimestampMs / b5Ms) * b5Ms
	if a.raw5m == nil {
		a.raw5m = make(map[int64]*overviewBucket, 72)
	}
	rb, exists := a.raw5m[bms]
	if !exists {
		rb = &overviewBucket{bucketMs: bms, minMs: math.MaxFloat64}
		a.raw5m[bms] = rb
	}
	rb.rounds += roundInc
	rb.sent += sm.SentCount
	rb.ok += sm.SuccessCount
	if sm.SuccessCount > 0 {
		if sm.MinMs > 0 && sm.MinMs < rb.minMs {
			rb.minMs = sm.MinMs
		}
		if sm.MaxMs > rb.maxMs {
			rb.maxMs = sm.MaxMs
		}
		if sm.MeanMs > 0 {
			rb.mwSum += sm.MeanMs * float64(sm.SuccessCount)
			rb.mwCnt += sm.SuccessCount
			if sm.StdDevMs > 0 {
				rb.stdSum += sm.StdDevMs * float64(sm.SuccessCount)
			}
		}
		if sm.P95Ms > 0 {
			rb.p95Sum += sm.P95Ms
			rb.p95Cnt++
		}
		if len(rawVals) > 0 {
			if rb.hist == nil {
				rb.hist = make([]uint32, len(model.HistBoundsMs))
			}
			for _, rv := range rawVals {
				if rv >= 0 {
					model.AddSampleToHist(rb.hist, rv)
				}
			}
		} else if len(parsedHist) > 0 {
			rb.hist = model.MergeHistBuckets(rb.hist, parsedHist)
		}
	}
}
