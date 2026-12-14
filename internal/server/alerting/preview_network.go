package alerting

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

func (e *Engine) previewNetworkRule(ctx context.Context, rule model.AlertRule, scopedHosts []model.Host, isOnline func(string) bool,
	now time.Time, out *model.AlertRulePreviewResult, addCand func(model.AlertRulePreviewMatch, float64)) {
	switch rule.Kind {
	case model.AlertNetLatency, model.AlertNetLoss, model.AlertNetLossRise, model.AlertNetJitter:
		evalSec := 180
		winName := "24h"
		needBaseline := rule.Kind == model.AlertNetLossRise || rule.Kind == model.AlertNetJitter ||
			(rule.Condition != nil && (rule.Condition.CompareMode == "rise_pct" || rule.Condition.CompareMode == "rise_abs"))
		if rule.Condition != nil {
			if rule.Condition.EvalWindowSec > 0 {
				evalSec = rule.Condition.EvalWindowSec
			}
			if rule.Condition.BaselineWindow != "" {
				winName = normalizeBaselineWindow(rule.Condition.BaselineWindow)
			}
		}
		curFromMs := now.Add(-time.Duration(max(evalSec, 180)) * time.Second).UnixMilli()
		curToMs := now.UnixMilli()
		baseFromMs, baseToMs := resolveBaselineBounds(winName, evalSec, now)

		for _, h := range scopedHosts {
			if h.Kind != model.HostKindAgent || e.metrics == nil {
				continue
			}
			tgtMap := e.loadTargetMetaCached(h.ID)
			curBatch, err := e.metrics.QueryHostNetProbeWindowStatsBatch(ctx, h.ID, curFromMs, curToMs)
			if err != nil {
				continue
			}
			var baseBatch map[string]storage.NetProbeWindowStats
			if needBaseline {
				baseBatch, _ = e.metrics.QueryHostNetProbeWindowStatsBatch(ctx, h.ID, baseFromMs, baseToMs)
			}
			for key, curSt := range curBatch {
				if curSt.Count == 0 {
					continue
				}
				var tgtPtr *model.NetProbeTarget
				if t, ok := tgtMap[curSt.TargetID]; ok {
					cp := t
					tgtPtr = &cp
				}
				sm := model.NetProbeSample{
					TargetID:     curSt.TargetID,
					TargetName:   curSt.TargetName,
					Protocol:     model.ProbeProtocol(curSt.Protocol),
					Family:       curSt.Family,
					RouteMode:    model.ProbeRouteMode(curSt.RouteMode),
					SentCount:    int(curSt.SentTotal),
					SuccessCount: int(curSt.SuccessTotal),
					LossPct:      curSt.LatestLoss,
					MeanMs:       curSt.LatestMeanMs,
					P95Ms:        curSt.LatestP95Ms,
					StdDevMs:     curSt.LatestStdMs,
				}
				if sm.TargetName == "" && tgtPtr != nil {
					sm.TargetName = tgtPtr.Name
				}
				if !ruleMatchesNetSample(rule, tgtPtr, sm) {
					continue
				}
				out.CoveredTargets++

				curEval := evalCurrentNet{
					latMs:      curSt.MedianMs,
					p95Ms:      curSt.P95Ms,
					lossPct:    curSt.AvgLossPct,
					validLat:   curSt.LatCount > 0 && curSt.MedianMs > 0,
					validLoss:  curSt.SentTotal > 0,
					sampleCnt:  curSt.Count,
					windowDesc: fmt.Sprintf("近 %s", formatShortWindow(max(evalSec, 180))),
				}
				if rule.Condition != nil && rule.Condition.MetricStat == "mean" {
					curEval.latMs = curSt.MeanMs
				} else if rule.Condition != nil && rule.Condition.MetricStat == "p95" && curSt.P95Ms > 0 {
					curEval.latMs = curSt.P95Ms
				}
				baseSt := baseBatch[key]
				baseMs := baseSt.MedianMs
				if baseMs <= 0 {
					baseMs = baseSt.MeanMs
				}
				basePts := baseSt.Count

				var res netEvalOutcome
				switch rule.Kind {
				case model.AlertNetLatency:
					res = evalNetLatencyPure(rule, h.ID, h.Name, sm, curEval, baseMs, basePts)
				case model.AlertNetLoss, model.AlertNetLossRise:
					res = evalNetLossPure(rule, h.ID, h.Name, sm, curEval, baseSt.AvgLossPct, basePts)
				case model.AlertNetJitter:
					drift := 0.0
					if basePts >= 3 && curEval.validLat && baseMs > 0 {
						drift = math.Abs(curEval.latMs - baseMs)
					}
					jit := math.Max(curSt.LatestStdMs, drift)
					breach := curEval.validLat && jit >= rule.Threshold
					res = netEvalOutcome{
						breach: breach, value: jit, baselineValue: baseMs, deltaValue: drift, unit: "ms",
						summary: fmt.Sprintf("%s -> %s (%s/%s) 延迟波动 %.1f ms（σ %.1f ms，偏离基线 %.1f ms，阈值 %.0f ms）",
							h.Name, sm.TargetName, strings.ToUpper(curSt.Protocol), strings.ToUpper(curSt.Family), jit, curSt.LatestStdMs, drift, rule.Threshold),
					}
				}
				score := res.value / math.Max(1, rule.Threshold)
				if res.breach {
					score += 100
				}
				addCand(model.AlertRulePreviewMatch{
					HostID:        h.ID,
					HostName:      h.Name,
					TargetRef:     key,
					TargetLabel:   fmt.Sprintf("%s (%s/%s)", sm.TargetName, strings.ToUpper(curSt.Protocol), strings.ToUpper(curSt.Family)),
					CurrentValue:  math.Round(res.value*10) / 10,
					BaselineValue: math.Round(res.baselineValue*10) / 10,
					DeltaValue:    math.Round(res.deltaValue*10) / 10,
					DeltaPct:      math.Round(res.deltaPct*10) / 10,
					Unit:          res.unit,
					Breached:      res.breach,
					Summary:       res.summary,
				}, score)
			}
		}

	case model.AlertNetRouteChange:
		latestAll, _ := e.meta.ListLatestNetTraceSummaries("")
		allowedMap := make(map[string]model.Host, len(scopedHosts))
		for _, h := range scopedHosts {
			allowedMap[h.ID] = h
		}
		type grpKey struct {
			hostID string
			isp    string
			family string
		}
		groups := make(map[grpKey][]model.NetTraceRecord)
		for _, rec := range latestAll {
			if !rec.Success {
				continue
			}
			if _, ok := allowedMap[rec.SourceHostID]; !ok {
				continue
			}
			if !ruleMatchesRouteRecord(rule, rec) {
				continue
			}
			out.CoveredTargets++
			k := grpKey{hostID: rec.SourceHostID, isp: rec.ISP, family: strings.ToLower(rec.Family)}
			groups[k] = append(groups[k], rec)
		}
		aggMode := "host_isp_all"
		changeType := "label_only"
		minCities := 2
		minRatioPct := 100.0
		if rule.RoutePolicy != nil {
			if rule.RoutePolicy.AggregateMode != "" {
				aggMode = rule.RoutePolicy.AggregateMode
			}
			if rule.RoutePolicy.ChangeType != "" {
				changeType = rule.RoutePolicy.ChangeType
			}
			if rule.RoutePolicy.MinCities > 0 {
				minCities = rule.RoutePolicy.MinCities
			}
			if rule.RoutePolicy.MinRatioPct > 0 {
				minRatioPct = rule.RoutePolicy.MinRatioPct
			}
		}
		for k, recs := range groups {
			h := allowedMap[k.hostID]
			changed := 0
			lbls := make([]string, 0, len(recs))
			for _, rec := range recs {
				c := isMeaningfulRouteLabelChange(rec.ChangedFrom, rec.RouteLabel)
				if changeType == "downgrade_only" && c {
					c = rec.RouteTier != "premium"
				}
				if c {
					changed++
					lbls = append(lbls, fmt.Sprintf("%s(%s→%s)", rec.IATA, rec.ChangedFrom, rec.RouteLabel))
				}
			}
			ratio := 0.0
			if len(recs) > 0 {
				ratio = float64(changed) * 100.0 / float64(len(recs))
			}
			breach := false
			switch aggMode {
			case "single":
				breach = changed > 0
			case "host_isp_min":
				breach = changed > 0 && ((rule.RoutePolicy != nil && rule.RoutePolicy.MinCities > 0 && changed >= minCities) ||
					(rule.RoutePolicy != nil && rule.RoutePolicy.MinRatioPct > 0 && ratio >= minRatioPct))
			default:
				breach = len(recs) > 0 && changed == len(recs)
			}
			desc := fmt.Sprintf("%s · %s (%s)：最新一轮 %d/%d 城市有路由变动", h.Name, k.isp, strings.ToUpper(k.family), changed, len(recs))
			if len(lbls) > 0 {
				desc += "：" + strings.Join(lbls, "、")
			}
			score := ratio / 100.0
			if breach {
				score += 10
			}
			addCand(model.AlertRulePreviewMatch{
				HostID: h.ID, HostName: h.Name,
				TargetRef:    fmt.Sprintf("%s:%s", k.isp, k.family),
				TargetLabel:  fmt.Sprintf("%s %s", k.isp, strings.ToUpper(k.family)),
				CurrentValue: float64(changed), BaselineValue: float64(len(recs)),
				Unit: "城", Breached: breach, Summary: desc,
			}, score)
		}
		out.Note = "路由试算基于各节点最新一轮 NextTrace 留存记录统计"

	case model.AlertNetHealthDegraded:
		previewFn := e.getNetHealthPreviewFn()
		minLevel := NetHealthMinLevel(rule.Threshold)
		protos := NetHealthRuleProtocols(rule)
		upperProtos := make([]string, 0, len(protos))
		for _, p := range protos {
			upperProtos = append(upperProtos, strings.ToUpper(p))
		}
		if previewFn == nil {
			out.Note = fmt.Sprintf("网络健康预览回调尚未装配（最低触发档位：%s，协议：%s）",
				netHealthLevelLabel(minLevel), strings.Join(upperProtos, "/"))
			break
		}
		onlineProbeHosts := 0
		premiumKnown := false
		premiumOnly := true
		for _, h := range scopedHosts {
			if ctx.Err() != nil {
				break
			}
			if !h.Modules.NetProbe {
				continue
			}
			if isOnline != nil && !isOnline(h.ID) {
				continue
			}
			onlineProbeHosts++
			var targetMap map[string]model.NetProbeTarget
			for _, proto := range protos {
				if ctx.Err() != nil {
					break
				}
				groups, pOnly, err := previewFn(h.ID, proto)
				if err != nil {
					continue
				}
				if !premiumKnown {
					premiumKnown = true
					premiumOnly = pOnly
				}
				bestByRef := make(map[string]scoredCandidate, len(groups))
				for _, g := range groups {
					gProto, ok := resolveNetHealthGroupProtocol(proto, g.Protocol)
					if !ok {
						continue
					}
					if !e.ruleMatchesNetHealthGroup(rule, h.ID, g, gProto, &targetMap) {
						continue
					}
					ref := netHealthTargetRef(g, gProto)
					level := NetHealthStateLevel(g.State)
					breach := level >= minLevel
					ratio := float64(g.AffectedCount) / math.Max(1, float64(g.MemberTotal))
					score := float64(level)*10 + ratio
					if g.State == model.LinkHealthRecovering {
						score = 2 + ratio
					}
					if breach {
						score += 100
					}
					cand := scoredCandidate{
						match: model.AlertRulePreviewMatch{
							HostID:        h.ID,
							HostName:      h.Name,
							TargetRef:     ref,
							TargetLabel:   formatNetHealthDisplayLabel(g, gProto),
							CurrentValue:  float64(level),
							BaselineValue: float64(minLevel),
							Unit:          "级",
							Breached:      breach,
							Summary:       formatNetHealthPreviewSummary(h.Name, g, gProto, minLevel),
						},
						score: score,
					}
					if prev, exists := bestByRef[ref]; !exists || cand.score > prev.score {
						bestByRef[ref] = cand
					}
				}
				for _, sc := range bestByRef {
					out.CoveredTargets++
					addCand(sc.match, sc.score)
				}
			}
		}
		if !premiumKnown && e.meta != nil {
			if probeCfg, err := e.meta.GetNetworkProbeSettings(); err == nil {
				premiumKnown = true
				premiumOnly = probeCfg.AnomalyPremiumThreeISPOnly
			} else {
				premiumKnown = true
				premiumOnly = true
			}
		}
		scopeNote := "已开启（仅关注中国电信/联通/移动高级与直连线路）"
		if premiumKnown && !premiumOnly {
			scopeNote = "已关闭（覆盖全部启用网络探测链路）"
		}
		if onlineProbeHosts == 0 {
			out.Note = fmt.Sprintf("当前范围内无在线且启用网络探测的主机；最低触发档位：%s，协议：%s；全局「网络异常只关注三网高级线路」开关：%s",
				netHealthLevelLabel(minLevel), strings.Join(upperProtos, "/"), scopeNote)
		} else {
			out.Note = fmt.Sprintf("已试算 %d 台在线探测主机（协议：%s，最低触发档位：%s）；全局「网络异常只关注三网高级线路」开关：%s",
				onlineProbeHosts, strings.Join(upperProtos, "/"), netHealthLevelLabel(minLevel), scopeNote)
		}

	}
}
