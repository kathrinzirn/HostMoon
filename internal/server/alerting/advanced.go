package alerting

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

const (
	baselineCacheTTL   = 5 * time.Minute
	targetMetaCacheTTL = 30 * time.Second
	defaultMinBasePts  = 5
)

type cachedBaselineEntry struct {
	stats     storage.NetProbeWindowStats
	expiresAt time.Time
}

type cachedTargetMeta struct {
	byID      map[string]model.NetProbeTarget
	expiresAt time.Time
}

type recentNetPoint struct {
	tsMs    int64
	meanMs  float64
	p95Ms   float64
	stdMs   float64
	sent    int
	success int
	lossPct float64
}

type routeConfirmEntry struct {
	signature string
	label     string
	hits      int
	updatedAt time.Time
}

// ruleMatchesNetSample 校验某条网络探测样本是否命中规则的 NetScope 维度过滤。
func ruleMatchesNetSample(r model.AlertRule, tgt *model.NetProbeTarget, sm model.NetProbeSample) bool {
	ns := r.NetScope
	if ns == nil {
		return true
	}
	if len(ns.TargetIDs) > 0 && !slices.Contains(ns.TargetIDs, sm.TargetID) {
		return false
	}
	if len(ns.TargetHostIDs) > 0 {
		thid := sm.TargetHost
		if thid == "" && tgt != nil {
			thid = tgt.TargetHostID
		}
		if thid == "" || !slices.Contains(ns.TargetHostIDs, thid) {
			return false
		}
	}
	if len(ns.Families) > 0 {
		fam := strings.ToLower(strings.TrimSpace(sm.Family))
		if fam == "" && tgt != nil {
			fam = strings.ToLower(strings.TrimSpace(tgt.AddressFamily))
		}
		if fam == "" {
			fam = "ipv4"
		}
		if !containsFold(ns.Families, fam) {
			return false
		}
	}
	if len(ns.Protocols) > 0 {
		proto := strings.ToLower(strings.TrimSpace(string(sm.Protocol)))
		if proto == "" && tgt != nil {
			proto = strings.ToLower(strings.TrimSpace(string(tgt.Protocol)))
		}
		if !containsFold(ns.Protocols, proto) {
			return false
		}
	}
	if len(ns.Categories) > 0 {
		cat := ""
		if tgt != nil {
			cat = strings.ToLower(strings.TrimSpace(tgt.Category))
		}
		if cat == "" || !containsFold(ns.Categories, cat) {
			return false
		}
	}
	if len(ns.ISPs) > 0 {
		isp := ""
		if tgt != nil {
			isp = strings.TrimSpace(tgt.ISP)
		}
		if isp == "" || !containsFold(ns.ISPs, isp) {
			return false
		}
	}
	if len(ns.IATAs) > 0 {
		iata := ""
		if tgt != nil {
			iata = strings.ToUpper(strings.TrimSpace(tgt.IATA))
		}
		if iata == "" || !containsFold(ns.IATAs, iata) {
			return false
		}
	}
	return true
}

// ruleMatchesRouteRecord 校验某条中国四网路由追踪记录是否命中规则的 NetScope 维度过滤。
func ruleMatchesRouteRecord(r model.AlertRule, rec model.NetTraceRecord) bool {
	ns := r.NetScope
	if ns == nil {
		return true
	}
	if len(ns.ISPs) > 0 && !containsFold(ns.ISPs, rec.ISP) {
		return false
	}
	if len(ns.IATAs) > 0 && !containsFold(ns.IATAs, rec.IATA) {
		return false
	}
	if len(ns.Families) > 0 {
		fam := strings.ToLower(strings.TrimSpace(rec.Family))
		if fam == "" {
			fam = "ipv4"
		}
		if !containsFold(ns.Families, fam) {
			return false
		}
	}
	if len(ns.TargetIDs) > 0 && rec.TargetID != "" && !slices.Contains(ns.TargetIDs, rec.TargetID) {
		return false
	}
	return true
}

func containsFold(list []string, val string) bool {
	v := strings.TrimSpace(val)
	for _, x := range list {
		if strings.EqualFold(strings.TrimSpace(x), v) {
			return true
		}
	}
	return false
}

// loadTargetMetaCached 30s 缓存源主机的网络探测目标元数据，避免每次上报频繁读库。
func (e *Engine) loadTargetMetaCached(sourceHostID string) map[string]model.NetProbeTarget {
	now := e.nowUTC()
	e.mu.Lock()
	if c, ok := e.targetMetaCache[sourceHostID]; ok && now.Before(c.expiresAt) {
		out := c.byID
		e.mu.Unlock()
		return out
	}
	e.mu.Unlock()

	targets, err := e.meta.ListNetProbeTargets(sourceHostID)
	m := make(map[string]model.NetProbeTarget, len(targets))
	if err == nil {
		for _, t := range targets {
			m[t.ID] = t
		}
	}
	e.mu.Lock()
	e.targetMetaCache[sourceHostID] = cachedTargetMeta{
		byID:      m,
		expiresAt: now.Add(targetMetaCacheTTL),
	}
	e.mu.Unlock()
	return m
}

// recordRecentNetSample 记录链路最近 15 分钟滑动窗口样本，用于低开销评估最近 1m/3m/5m 平滑值。
func (e *Engine) recordRecentNetSample(baseKey string, sm model.NetProbeSample, now time.Time) {
	ts := sm.TimestampMs
	if ts <= 0 {
		ts = now.UnixMilli()
	}
	pt := recentNetPoint{
		tsMs:    ts,
		meanMs:  sm.MeanMs,
		p95Ms:   sm.P95Ms,
		stdMs:   sm.StdDevMs,
		sent:    sm.SentCount,
		success: sm.SuccessCount,
		lossPct: sm.LossPct,
	}
	cutoff := now.Add(-recentSampleKeepSpan).UnixMilli()
	e.mu.Lock()
	buf := append(e.recentNet[baseKey], pt)
	drop := 0
	for drop < len(buf) && buf[drop].tsMs < cutoff {
		drop++
	}
	if drop > 0 {
		buf = append([]recentNetPoint(nil), buf[drop:]...)
	}
	if len(buf) > 120 {
		buf = append([]recentNetPoint(nil), buf[len(buf)-120:]...)
	}
	e.recentNet[baseKey] = buf
	e.mu.Unlock()
}

type evalCurrentNet struct {
	latMs      float64
	p95Ms      float64
	lossPct    float64
	validLat   bool
	validLoss  bool
	sampleCnt  int
	windowDesc string
}

// computeEvalCurrentNet 按规则的 EvalWindowSec 和 MetricStat 计算当前评估指标。
func (e *Engine) computeEvalCurrentNet(baseKey string, sm model.NetProbeSample, cond *model.AlertConditionConfig, now time.Time, defaultStat string) evalCurrentNet {
	evalSec := 0
	stat := defaultStat
	if cond != nil {
		if cond.EvalWindowSec > 0 {
			evalSec = cond.EvalWindowSec
		}
		if s := strings.ToLower(strings.TrimSpace(cond.MetricStat)); s == "p50" || s == "mean" || s == "p95" {
			stat = s
		}
	}
	if evalSec <= 0 {
		val := sm.MeanMs
		if stat == "p95" && sm.P95Ms > 0 {
			val = sm.P95Ms
		} else if stat == "p50" && sm.P50Ms > 0 {
			val = sm.P50Ms
		}
		return evalCurrentNet{
			latMs:      val,
			p95Ms:      sm.P95Ms,
			lossPct:    sm.LossPct,
			validLat:   sm.SuccessCount > 0 && val > 0,
			validLoss:  sm.SentCount > 0,
			sampleCnt:  1,
			windowDesc: "当前轮",
		}
	}

	cutoff := now.Add(-time.Duration(evalSec) * time.Second).UnixMilli()
	e.mu.Lock()
	buf := e.recentNet[baseKey]
	var pts []recentNetPoint
	for _, p := range buf {
		if p.tsMs >= cutoff {
			pts = append(pts, p)
		}
	}
	e.mu.Unlock()

	if len(pts) == 0 {
		return evalCurrentNet{
			latMs:      sm.MeanMs,
			p95Ms:      sm.P95Ms,
			lossPct:    sm.LossPct,
			validLat:   sm.SuccessCount > 0 && sm.MeanMs > 0,
			validLoss:  sm.SentCount > 0,
			sampleCnt:  1,
			windowDesc: formatShortWindow(evalSec),
		}
	}

	var latVals []float64
	var latSum float64
	var sentSum, okSum int
	for _, p := range pts {
		sentSum += p.sent
		okSum += p.success
		if p.success > 0 {
			v := p.meanMs
			if stat == "p95" && p.p95Ms > 0 {
				v = p.p95Ms
			}
			if v > 0 {
				latVals = append(latVals, v)
				latSum += v
			}
		}
	}

	out := evalCurrentNet{
		sampleCnt:  len(pts),
		windowDesc: fmt.Sprintf("近 %s", formatShortWindow(evalSec)),
	}
	if len(latVals) > 0 {
		out.validLat = true
		switch stat {
		case "mean":
			out.latMs = latSum / float64(len(latVals))
		case "p95":
			out.latMs = sortedPercentile(latVals, 0.95)
		default:
			out.latMs = sortedPercentile(latVals, 0.50)
		}
		out.p95Ms = sortedPercentile(latVals, 0.95)
	}
	if sentSum > 0 {
		out.validLoss = true
		lost := sentSum - okSum
		if lost < 0 {
			lost = 0
		}
		out.lossPct = float64(lost) * 100.0 / float64(sentSum)
	}
	return out
}

func sortedPercentile(vals []float64, q float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]float64(nil), vals...)
	sort.Float64s(cp)
	if q <= 0 {
		return cp[0]
	}
	if q >= 1 {
		return cp[len(cp)-1]
	}
	idx := int(math.Ceil(float64(len(cp))*q)) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func normalizeBaselineWindow(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1h", "6h", "24h", "3d", "7d", "prev_day_same_hour":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "24h"
	}
}

func baselineWindowLabel(win string) string {
	switch normalizeBaselineWindow(win) {
	case "1h":
		return "过去 1 小时"
	case "6h":
		return "过去 6 小时"
	case "24h":
		return "过去 24 小时"
	case "3d":
		return "过去 3 天"
	case "7d":
		return "过去 7 天"
	case "prev_day_same_hour":
		return "昨日同时段"
	default:
		return "过去 24 小时"
	}
}

// resolveBaselineBounds 返回历史基线查询的 [fromMs, toMs]（自动排除当前评估隔离窗，防正在恶化的数据污染基线）。
func resolveBaselineBounds(winName string, evalSec int, now time.Time) (int64, int64) {
	gap := time.Duration(evalSec) * time.Second
	if gap < 2*time.Minute {
		gap = 2 * time.Minute
	}
	win := normalizeBaselineWindow(winName)
	if win == "prev_day_same_hour" {
		center := now.Add(-24 * time.Hour)
		return center.Add(-30 * time.Minute).UnixMilli(), center.Add(30 * time.Minute).UnixMilli()
	}
	var span time.Duration
	switch win {
	case "1h":
		span = time.Hour
	case "6h":
		span = 6 * time.Hour
	case "3d":
		span = 72 * time.Hour
	case "7d":
		span = 168 * time.Hour
	default:
		span = 24 * time.Hour
	}
	to := now.Add(-gap)
	return to.Add(-span).UnixMilli(), to.UnixMilli()
}

// getHistoricalBaseline 读取指定链路与历史窗口的基线统计（5 分钟 TTL 缓存，持久化 SQLite 优先、内存 EWMA 回落）。
func (e *Engine) getHistoricalBaseline(ctx context.Context, sourceHostID string, sm model.NetProbeSample, baseKey, winName string, evalSec int, now time.Time, fallbackEWMA netBaselineState) (baseMs, baseLoss float64, basePts int, fromSQLite bool) {
	win := normalizeBaselineWindow(winName)
	cacheKey := baseKey + "|" + win
	e.mu.Lock()
	if ent, ok := e.baseCache[cacheKey]; ok && now.Before(ent.expiresAt) {
		st := ent.stats
		e.mu.Unlock()
		if st.Count > 0 {
			lat := st.MedianMs
			if lat <= 0 {
				lat = st.MeanMs
			}
			return lat, st.AvgLossPct, st.Count, true
		}
		return fallbackEWMA.meanMs, fallbackEWMA.lossPct, fallbackEWMA.count, false
	}
	e.mu.Unlock()

	if e.metrics != nil {
		fromMs, toMs := resolveBaselineBounds(win, evalSec, now)
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
		}
		if st, err := e.metrics.QueryNetProbeWindowStats(ctx, sourceHostID, sm.TargetID, string(sm.Protocol), sm.Family, string(sm.RouteMode), fromMs, toMs); err == nil {
			e.mu.Lock()
			e.baseCache[cacheKey] = cachedBaselineEntry{
				stats:     st,
				expiresAt: now.Add(baselineCacheTTL),
			}
			e.mu.Unlock()
			if st.Count > 0 {
				lat := st.MedianMs
				if lat <= 0 {
					lat = st.MeanMs
				}
				return lat, st.AvgLossPct, st.Count, true
			}
		}
	}
	return fallbackEWMA.meanMs, fallbackEWMA.lossPct, fallbackEWMA.count, false
}

type netEvalOutcome struct {
	breach        bool
	value         float64
	baselineValue float64
	deltaValue    float64
	deltaPct      float64
	unit          string
	summary       string
	ctxObj        map[string]any
}

// evalNetLatencyPure 纯数学计算延迟告警（同时服务流式评估与试算预览，确保逻辑 100% 一致）。
func evalNetLatencyPure(r model.AlertRule, hostID, hostName string, sm model.NetProbeSample, cur evalCurrentNet, baseMs float64, basePts int) netEvalOutcome {
	mode := "absolute"
	winName := "24h"
	minAbsDelta := 0.0
	minPts := defaultMinBasePts
	if r.Condition != nil {
		if m := strings.ToLower(strings.TrimSpace(r.Condition.CompareMode)); m != "" {
			mode = m
		}
		if r.Condition.BaselineWindow != "" {
			winName = normalizeBaselineWindow(r.Condition.BaselineWindow)
		}
		if r.Condition.MinAbsDelta > 0 {
			minAbsDelta = r.Condition.MinAbsDelta
		}
		if r.Condition.MinBaselinePts > 0 {
			minPts = r.Condition.MinBaselinePts
		}
	}
	famLabel := strings.ToUpper(sm.Family)
	if famLabel == "" {
		famLabel = "IPV4"
	}
	protoLabel := strings.ToUpper(string(sm.Protocol))

	switch mode {
	case "rise_pct":
		deltaMs := cur.latMs - baseMs
		pct := 0.0
		if baseMs > 0 {
			pct = deltaMs * 100.0 / baseMs
		}
		breach := cur.validLat && basePts >= minPts && baseMs > 0 && pct >= r.Threshold && deltaMs >= minAbsDelta
		condText := fmt.Sprintf("阈值 ≥+%.0f%%", r.Threshold)
		if minAbsDelta > 0 {
			condText += fmt.Sprintf(" 且 ≥+%.0fms", minAbsDelta)
		}
		summary := fmt.Sprintf("%s -> %s (%s/%s) 延迟较%s基线上升 %+.1f%%（%s %.1fms vs 基线 %.1fms，%+.1fms，%s）",
			hostName, sm.TargetName, protoLabel, famLabel, baselineWindowLabel(winName), pct, cur.windowDesc, cur.latMs, baseMs, deltaMs, condText)
		if basePts < minPts {
			summary = fmt.Sprintf("%s -> %s (%s/%s) %s基线样本不足（%d/%d），当前 %.1fms",
				hostName, sm.TargetName, protoLabel, famLabel, baselineWindowLabel(winName), basePts, minPts, cur.latMs)
		}
		return netEvalOutcome{
			breach:        breach,
			value:         pct,
			baselineValue: baseMs,
			deltaValue:    deltaMs,
			deltaPct:      pct,
			unit:          "%",
			summary:       summary,
			ctxObj: map[string]any{
				"source_host_id":  hostID,
				"target_id":       sm.TargetID,
				"target_name":     sm.TargetName,
				"protocol":        sm.Protocol,
				"family":          sm.Family,
				"route_mode":      sm.RouteMode,
				"compare_mode":    mode,
				"baseline_window": winName,
				"current_ms":      cur.latMs,
				"baseline_ms":     baseMs,
				"delta_ms":        deltaMs,
				"delta_pct":       pct,
				"min_abs_delta":   minAbsDelta,
			},
		}

	case "rise_abs":
		deltaMs := cur.latMs - baseMs
		pct := 0.0
		if baseMs > 0 {
			pct = deltaMs * 100.0 / baseMs
		}
		breach := cur.validLat && basePts >= minPts && baseMs > 0 && deltaMs >= r.Threshold
		summary := fmt.Sprintf("%s -> %s (%s/%s) 延迟较%s基线上升 %+.1fms（%s %.1fms vs 基线 %.1fms，阈值 ≥+%.0fms）",
			hostName, sm.TargetName, protoLabel, famLabel, baselineWindowLabel(winName), deltaMs, cur.windowDesc, cur.latMs, baseMs, r.Threshold)
		if basePts < minPts {
			summary = fmt.Sprintf("%s -> %s (%s/%s) %s基线样本不足（%d/%d），当前 %.1fms",
				hostName, sm.TargetName, protoLabel, famLabel, baselineWindowLabel(winName), basePts, minPts, cur.latMs)
		}
		return netEvalOutcome{
			breach:        breach,
			value:         deltaMs,
			baselineValue: baseMs,
			deltaValue:    deltaMs,
			deltaPct:      pct,
			unit:          "ms",
			summary:       summary,
			ctxObj: map[string]any{
				"source_host_id":  hostID,
				"target_id":       sm.TargetID,
				"target_name":     sm.TargetName,
				"protocol":        sm.Protocol,
				"family":          sm.Family,
				"route_mode":      sm.RouteMode,
				"compare_mode":    mode,
				"baseline_window": winName,
				"current_ms":      cur.latMs,
				"baseline_ms":     baseMs,
				"delta_ms":        deltaMs,
				"delta_pct":       pct,
			},
		}

	default:
		val := cur.latMs
		if r.Condition == nil && cur.p95Ms > 0 {
			val = cur.p95Ms
		}
		breach := cur.validLat && val >= r.Threshold
		summary := fmt.Sprintf("%s -> %s (%s/%s) 延迟 %.1fms（%s，阈值 %.0fms）",
			hostName, sm.TargetName, protoLabel, famLabel, val, cur.windowDesc, r.Threshold)
		return netEvalOutcome{
			breach:  breach,
			value:   val,
			unit:    "ms",
			summary: summary,
			ctxObj: map[string]any{
				"source_host_id": hostID,
				"target_id":      sm.TargetID,
				"target_name":    sm.TargetName,
				"protocol":       sm.Protocol,
				"family":         sm.Family,
				"route_mode":     sm.RouteMode,
				"compare_mode":   "absolute",
				"p95_ms":         val,
			},
		}
	}
}

// evalNetLossPure 纯数学计算丢包告警（同时支持固定丢包率与相对历史基线上升）。
func evalNetLossPure(r model.AlertRule, hostID, hostName string, sm model.NetProbeSample, cur evalCurrentNet, baseLoss float64, basePts int) netEvalOutcome {
	mode := "absolute"
	if r.Kind == model.AlertNetLossRise {
		mode = "rise_abs"
	}
	winName := "24h"
	minPts := defaultMinBasePts
	if r.Kind == model.AlertNetLossRise && r.Condition == nil {
		// 兼容旧版内存基线行为（>=3 样本即触发）
		minPts = 3
	}
	if r.Condition != nil {
		if m := strings.ToLower(strings.TrimSpace(r.Condition.CompareMode)); m != "" {
			mode = m
		}
		if r.Condition.BaselineWindow != "" {
			winName = normalizeBaselineWindow(r.Condition.BaselineWindow)
		}
		if r.Condition.MinBaselinePts > 0 {
			minPts = r.Condition.MinBaselinePts
		}
	}
	famLabel := strings.ToUpper(sm.Family)
	if famLabel == "" {
		famLabel = "IPV4"
	}
	protoLabel := strings.ToUpper(string(sm.Protocol))

	if mode == "rise_abs" || mode == "rise_pct" {
		delta := cur.lossPct - baseLoss
		breach := cur.validLoss && basePts >= minPts && cur.lossPct > 0 && delta >= r.Threshold
		summary := fmt.Sprintf("%s -> %s (%s/%s) 丢包率较%s基线上升 +%.1f%%（%s %.1f%% vs 基线 %.1f%%，阈值 +%.0f%%）",
			hostName, sm.TargetName, protoLabel, famLabel, baselineWindowLabel(winName), delta, cur.windowDesc, cur.lossPct, baseLoss, r.Threshold)
		if basePts < minPts {
			summary = fmt.Sprintf("%s -> %s (%s/%s) %s基线样本不足（%d/%d），当前丢包 %.1f%%",
				hostName, sm.TargetName, protoLabel, famLabel, baselineWindowLabel(winName), basePts, minPts, cur.lossPct)
		}
		return netEvalOutcome{
			breach:        breach,
			value:         delta,
			baselineValue: baseLoss,
			deltaValue:    delta,
			unit:          "%",
			summary:       summary,
			ctxObj: map[string]any{
				"source_host_id":    hostID,
				"target_id":         sm.TargetID,
				"target_name":       sm.TargetName,
				"protocol":          sm.Protocol,
				"family":            sm.Family,
				"route_mode":        sm.RouteMode,
				"compare_mode":      mode,
				"baseline_window":   winName,
				"loss_pct":          cur.lossPct,
				"baseline_loss_pct": baseLoss,
				"loss_rise_pct":     delta,
			},
		}
	}

	breach := cur.validLoss && cur.lossPct >= r.Threshold
	summary := fmt.Sprintf("%s -> %s (%s/%s) 丢包率 %.1f%%（%s，阈值 %.0f%%）",
		hostName, sm.TargetName, protoLabel, famLabel, cur.lossPct, cur.windowDesc, r.Threshold)
	return netEvalOutcome{
		breach:  breach,
		value:   cur.lossPct,
		unit:    "%",
		summary: summary,
		ctxObj: map[string]any{
			"source_host_id": hostID,
			"target_id":      sm.TargetID,
			"target_name":    sm.TargetName,
			"protocol":       sm.Protocol,
			"family":         sm.Family,
			"route_mode":     sm.RouteMode,
			"compare_mode":   "absolute",
			"loss_pct":       cur.lossPct,
		},
	}
}

func routeTierRank(tier string) int {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "premium":
		return 3
	case "direct":
		return 2
	case "normal":
		return 1
	case "transit":
		return 0
	default:
		return 1
	}
}

// isMeaningfulRouteLabelChange 判断持久化追踪记录中的 ChangedFrom 是否代表真实的线路主标注变更（排除 "4837 → 4837" 等未变动记录）。
func isMeaningfulRouteLabelChange(changedFrom, routeLabel string) bool {
	from := strings.TrimSpace(changedFrom)
	if from == "" {
		return false
	}
	curr := strings.TrimSpace(routeLabel)
	if curr == "" {
		return true
	}
	return !strings.EqualFold(from, curr)
}

// routeItemQualifies 判断单条路由追踪变更是否满足规则的变动类型（any / label_only / downgrade_only）。
func routeItemQualifies(item model.RouteBatchItem, changeType string) bool {
	if !item.RouteChanged || item.Prev == nil || !item.Curr.Success {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(changeType)) {
	case "label_only":
		return item.Prev.RouteLabel != "" && item.Curr.RouteLabel != "" && item.Prev.RouteLabel != item.Curr.RouteLabel
	case "downgrade_only":
		if item.Prev.RouteLabel == item.Curr.RouteLabel && item.Prev.RouteTier == item.Curr.RouteTier {
			return false
		}
		return routeTierRank(item.Curr.RouteTier) < routeTierRank(item.Prev.RouteTier)
	default:
		return true
	}
}

// EvaluateRouteBatch 按规则聚合策略统一评估单主机本轮（或单条）中国四网路由追踪结果，支持同主机同运营商全城/多数变动合并推送与跨主机集体变动。
func (e *Engine) EvaluateRouteBatch(host model.Host, items []model.RouteBatchItem) {
	if len(items) == 0 || host.Status == model.HostStatusMaintenance || host.Status == model.HostStatusRetired {
		return
	}
	rules, err := e.meta.ListAlertRules()
	if err != nil {
		return
	}
	now := e.nowUTC()

	for _, r := range rules {
		if !r.Enabled || r.Kind != model.AlertNetRouteChange || !ruleMatchesHost(r, host) {
			continue
		}
		if r.SilencedUntil != nil && now.Before(*r.SilencedUntil) {
			continue
		}
		quiet := isRuleInQuietHours(r, now)

		pol := r.RoutePolicy
		aggMode := "single" // 历史未配 RoutePolicy 的旧规则保持向后兼容（单条即触发）
		changeType := "any"
		minCities := 2
		minRatioPct := 100.0
		confirmRuns := 1
		if pol != nil {
			if m := strings.ToLower(strings.TrimSpace(pol.AggregateMode)); m != "" {
				aggMode = m
			}
			if ct := strings.ToLower(strings.TrimSpace(pol.ChangeType)); ct != "" {
				changeType = ct
			}
			if pol.MinCities > 0 {
				minCities = pol.MinCities
			}
			if pol.MinRatioPct > 0 {
				minRatioPct = pol.MinRatioPct
			}
			if pol.ConfirmRuns >= 2 {
				confirmRuns = 2
			}
		}

		// 过滤命中 NetScope 的有效项并执行连续确认判定
		filtered := make([]routeEvalItem, 0, len(items))
		for _, it := range items {
			if !it.Curr.Success || !ruleMatchesRouteRecord(r, it.Curr) {
				continue
			}
			q := routeItemQualifies(it, changeType)
			if confirmRuns >= 2 {
				q = e.checkRouteConfirm(r.ID, host.ID, it, q, now)
			}
			filtered = append(filtered, routeEvalItem{item: it, qualified: q})
		}
		if len(filtered) == 0 {
			continue
		}

		// 1. 单条触发模式
		if aggMode == "single" {
			for _, ei := range filtered {
				if !ei.qualified || ei.item.Prev == nil {
					continue
				}
				e.emitSingleRouteIncident(r, host, *ei.item.Prev, ei.item.Curr, now, quiet)
			}
			continue
		}

		// 2. 按 (isp, family) 分组（供 host_isp_all / host_isp_min / scope_isp_all 使用）
		type ispFamKey struct {
			isp    string
			family string
		}
		groups := make(map[ispFamKey][]routeEvalItem)
		for _, ei := range filtered {
			k := ispFamKey{isp: ei.item.Curr.ISP, family: strings.ToLower(ei.item.Curr.Family)}
			groups[k] = append(groups[k], ei)
		}

		// 单条追踪兜底：如果本批次对某 (isp, family) 只有 1 个城市，补齐数据库里同一主机该运营商近 24h 内其他城市的最新追踪结果
		var hostLatest []model.NetTraceRecord
		loadedHostLatest := false
		for k, list := range groups {
			hasChanged := false
			for _, x := range list {
				if x.qualified {
					hasChanged = true
					break
				}
			}
			if !hasChanged {
				continue
			}

			// 补齐同主机同 (isp, family) 的其他城市快照（当手动单条重测时）
			if len(list) == 1 && (aggMode == "host_isp_all" || aggMode == "host_isp_min") {
				if !loadedHostLatest {
					hostLatest, _ = e.meta.ListLatestNetTraceSummaries(host.ID)
					loadedHostLatest = true
				}
				seenIATA := map[string]bool{list[0].item.Curr.IATA: true}
				for _, rec := range hostLatest {
					if !rec.Success || rec.ISP != k.isp || !strings.EqualFold(rec.Family, k.family) || seenIATA[rec.IATA] {
						continue
					}
					if now.Sub(rec.CollectedAt) > 36*time.Hour {
						continue
					}
					seenIATA[rec.IATA] = true
					otherChanged := isMeaningfulRouteLabelChange(rec.ChangedFrom, rec.RouteLabel)
					if changeType == "downgrade_only" && otherChanged {
						otherChanged = rec.RouteTier != "premium"
					}
					list = append(list, routeEvalItem{
						item:      model.RouteBatchItem{Curr: rec, RouteChanged: otherChanged},
						qualified: otherChanged,
					})
				}
			}

			total := len(list)
			changedList := make([]routeEvalItem, 0, total)
			for _, x := range list {
				if x.qualified {
					changedList = append(changedList, x)
				}
			}
			changed := len(changedList)
			if total == 0 || changed == 0 {
				continue
			}

			switch aggMode {
			case "host_isp_all":
				if changed == total {
					e.emitAggregatedHostRouteIncident(r, host, k.isp, k.family, total, changedList, now, quiet)
				}
			case "host_isp_min":
				ratio := float64(changed) * 100.0 / float64(total)
				hitByCount := pol != nil && pol.MinCities > 0 && changed >= minCities
				hitByRatio := pol != nil && pol.MinRatioPct > 0 && ratio >= minRatioPct
				if (pol == nil || (pol.MinCities <= 0 && pol.MinRatioPct <= 0)) && changed >= minCities {
					hitByCount = true
				}
				if hitByCount || hitByRatio {
					e.emitAggregatedHostRouteIncident(r, host, k.isp, k.family, total, changedList, now, quiet)
				}
			case "scope_isp_all":
				// 要求当前主机该运营商全部城市变动后，再核查规则范围内全部在线主机的该运营商最新记录是否也普遍变动
				if changed < total {
					continue
				}
				e.evaluateScopeISPRouteAggregate(r, host, k.isp, k.family, minRatioPct, changeType, now, quiet)
			}
		}
	}
}

func (e *Engine) checkRouteConfirm(ruleID, hostID string, it model.RouteBatchItem, qualified bool, now time.Time) bool {
	cKey := fmt.Sprintf("%s|%s|%s|%s|%s", ruleID, hostID, it.Curr.IATA, it.Curr.ISP, it.Curr.Family)
	e.mu.Lock()
	defer e.mu.Unlock()
	if !qualified {
		// 若当前保持在先前待确认的新路由上，记为第 2 次确认命中！
		if st, ok := e.routeConfirm[cKey]; ok && now.Sub(st.updatedAt) <= 48*time.Hour {
			if st.signature == it.Curr.RouteSignature || (st.label != "" && st.label == it.Curr.RouteLabel) {
				delete(e.routeConfirm, cKey)
				return true
			}
		}
		delete(e.routeConfirm, cKey)
		return false
	}
	// 首次检测到变更：暂存待下一轮确认
	e.routeConfirm[cKey] = routeConfirmEntry{
		signature: it.Curr.RouteSignature,
		label:     it.Curr.RouteLabel,
		hits:      1,
		updatedAt: now,
	}
	return false
}

func (e *Engine) emitSingleRouteIncident(r model.AlertRule, host model.Host, prev, cur model.NetTraceRecord, now time.Time, quiet bool) {
	targetRef := fmt.Sprintf("net_route:%s:%s:%s", cur.IATA, cur.ISP, cur.Family)
	asnStr := strings.Join(cur.ASNPath, " → ")
	if asnStr == "" {
		asnStr = "—"
	}
	fromDesc := prev.RouteLabel
	toDesc := cur.RouteLabel
	if strings.EqualFold(strings.TrimSpace(prev.RouteLabel), strings.TrimSpace(cur.RouteLabel)) &&
		prev.RouteSignature != "" && cur.RouteSignature != "" && prev.RouteSignature != cur.RouteSignature {
		fromDesc = prev.RouteSignature
		toDesc = cur.RouteSignature
	}
	summary := fmt.Sprintf("%s -> %s (%s %s %s) 路由发生变动：%s → %s (ASN: %s)",
		host.Name, cur.TargetName, cur.IATA, cur.ISP, strings.ToUpper(cur.Family),
		fromDesc, toDesc, asnStr)
	ctxObj := map[string]any{
		"source_host_id":   host.ID,
		"source_host_name": host.Name,
		"iata":             cur.IATA,
		"isp":              cur.ISP,
		"family":           cur.Family,
		"prev_route":       prev.RouteLabel,
		"curr_route":       cur.RouteLabel,
		"prev_signature":   prev.RouteSignature,
		"curr_signature":   cur.RouteSignature,
		"prev_asn_path":    prev.ASNPath,
		"curr_asn_path":    cur.ASNPath,
		"prev_trace_id":    prev.ID,
		"curr_trace_id":    cur.ID,
	}
	e.saveAndEnqueueRouteIncident(r, host.ID, host.Name, targetRef, cur.FinalRTTMs, summary, ctxObj, now, quiet)
}

type routeEvalItem struct {
	item      model.RouteBatchItem
	qualified bool
}

func (e *Engine) emitAggregatedHostRouteIncident(r model.AlertRule, host model.Host, isp, family string, total int, changed []routeEvalItem, now time.Time, quiet bool) {
	sort.Slice(changed, func(i, j int) bool {
		return changed[i].item.Curr.IATA < changed[j].item.Curr.IATA
	})
	details := make([]string, 0, len(changed))
	cityRecords := make([]map[string]any, 0, len(changed))
	var sumRTT float64
	for _, x := range changed {
		cur := x.item.Curr
		prevLbl := cur.ChangedFrom
		if x.item.Prev != nil && x.item.Prev.RouteLabel != "" {
			prevLbl = x.item.Prev.RouteLabel
		}
		currLbl := cur.RouteLabel
		if prevLbl == "" {
			prevLbl = "原线路"
		} else if x.item.Prev != nil &&
			strings.EqualFold(strings.TrimSpace(prevLbl), strings.TrimSpace(currLbl)) &&
			x.item.Prev.RouteSignature != "" && cur.RouteSignature != "" && x.item.Prev.RouteSignature != cur.RouteSignature {
			prevLbl = x.item.Prev.RouteSignature
			currLbl = cur.RouteSignature
		}
		details = append(details, fmt.Sprintf("%s(%s→%s)", cur.IATA, prevLbl, currLbl))
		cityRecords = append(cityRecords, map[string]any{
			"iata":       cur.IATA,
			"prev_route": prevLbl,
			"curr_route": cur.RouteLabel,
			"asn_path":   cur.ASNPath,
			"rtt_ms":     cur.FinalRTTMs,
		})
		sumRTT += cur.FinalRTTMs
	}
	avgRTT := 0.0
	if len(changed) > 0 {
		avgRTT = sumRTT / float64(len(changed))
	}
	targetRef := fmt.Sprintf("net_route_agg:%s:%s", isp, family)
	summary := fmt.Sprintf("%s %s (%s) %d/%d 个探测点路由变动：%s",
		host.Name, isp, strings.ToUpper(family), len(changed), total, strings.Join(details, "、"))
	ctxObj := map[string]any{
		"aggregate_mode":   "host_isp",
		"source_host_id":   host.ID,
		"source_host_name": host.Name,
		"isp":              isp,
		"family":           family,
		"changed_cities":   len(changed),
		"total_cities":     total,
		"cities":           cityRecords,
	}
	e.saveAndEnqueueRouteIncident(r, host.ID, host.Name, targetRef, avgRTT, summary, ctxObj, now, quiet)
}

func (e *Engine) evaluateScopeISPRouteAggregate(r model.AlertRule, triggerHost model.Host, isp, family string, minRatioPct float64, changeType string, now time.Time, quiet bool) {
	hosts, err := e.meta.ListHosts()
	if err != nil {
		return
	}
	latestAll, err := e.meta.ListLatestNetTraceSummaries("")
	if err != nil {
		return
	}
	byHost := make(map[string][]model.NetTraceRecord)
	for _, rec := range latestAll {
		if !rec.Success || rec.ISP != isp || !strings.EqualFold(rec.Family, family) {
			continue
		}
		if now.Sub(rec.CollectedAt) > 36*time.Hour {
			continue
		}
		byHost[rec.SourceHostID] = append(byHost[rec.SourceHostID], rec)
	}

	totalHosts := 0
	changedHostNames := make([]string, 0)
	for _, h := range hosts {
		if h.Kind != model.HostKindAgent || h.Status == model.HostStatusMaintenance || h.Status == model.HostStatusRetired {
			continue
		}
		if !ruleMatchesHost(r, h) {
			continue
		}
		recs := byHost[h.ID]
		if len(recs) == 0 {
			continue
		}
		totalHosts++
		allChanged := true
		for _, rec := range recs {
			c := isMeaningfulRouteLabelChange(rec.ChangedFrom, rec.RouteLabel)
			if changeType == "downgrade_only" && c {
				c = rec.RouteTier != "premium"
			}
			if !c {
				allChanged = false
				break
			}
		}
		if allChanged {
			changedHostNames = append(changedHostNames, h.Name)
		}
	}
	if totalHosts == 0 {
		return
	}
	if minRatioPct <= 0 {
		minRatioPct = 100
	}
	ratio := float64(len(changedHostNames)) * 100.0 / float64(totalHosts)
	if ratio < minRatioPct {
		return
	}
	sort.Strings(changedHostNames)
	targetRef := fmt.Sprintf("net_route_fleet:%s:%s", isp, family)
	summary := fmt.Sprintf("全集群范围 %s (%s) 集体路由变动：%d/%d 台节点全部变动（%s）",
		isp, strings.ToUpper(family), len(changedHostNames), totalHosts, strings.Join(changedHostNames, "、"))
	ctxObj := map[string]any{
		"aggregate_mode": "scope_isp",
		"trigger_host":   triggerHost.Name,
		"isp":            isp,
		"family":         family,
		"changed_hosts":  len(changedHostNames),
		"total_hosts":    totalHosts,
		"hosts":          changedHostNames,
	}
	e.saveAndEnqueueRouteIncident(r, "", "全范围节点", targetRef, ratio, summary, ctxObj, now, quiet)
}

func (e *Engine) saveAndEnqueueRouteIncident(r model.AlertRule, hostID, hostName, targetRef string, val float64, summary string, ctxObj map[string]any, now time.Time, quiet bool) {
	key := incKey(r.ID, hostID, targetRef)
	e.mu.Lock()
	inCooldown := false
	if last, ok := e.lastNotify[key]; ok && r.CooldownSec > 0 && now.Sub(last).Seconds() < float64(r.CooldownSec) {
		inCooldown = true
	}
	defer e.mu.Unlock()

	ctxBytes, _ := json.Marshal(ctxObj)
	inc := model.AlertIncident{
		ID:          e.nextID("inc_route", now),
		RuleID:      r.ID,
		RuleName:    r.Name,
		RuleKind:    r.Kind,
		HostID:      hostID,
		HostName:    hostName,
		TargetRef:   targetRef,
		Severity:    r.Severity,
		State:       model.IncidentStateNotified,
		Version:     1,
		Value:       val,
		Summary:     summary,
		ContextJSON: string(ctxBytes),
		StartedAt:   now,
		LastEvalAt:  now,
		ResolvedAt:  &now,
	}
	if e.enqueueIncidentOutbox(inc, r.ChannelIDs, []string{"network_overview", "network_diagnose_now"}, !inCooldown && !quiet) && !inCooldown && !quiet {
		e.lastNotify[key] = now
	}
}
