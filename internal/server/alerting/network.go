package alerting

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"

	"hostmoon/pkg/model"
)

type networkState struct {
	netBase         map[string]*netBaselineState   // 网络探测延迟与丢包滚动基线（EWMA 内存兜底）
	baseCache       map[string]cachedBaselineEntry // SQLite 历史窗口基线 5m 缓存
	recentNet       map[string][]recentNetPoint    // 最近 15m 滑动窗口样本（支持 1m/3m/5m 平滑评估）
	targetMetaCache map[string]cachedTargetMeta    // 源主机探测目标元数据 30s 缓存
	routeConfirm    map[string]routeConfirmEntry   // 路由变动连续确认缓冲（ConfirmRuns=2）
	// 网络健康分组只读试算回调（由 domain.Service 注入以复用 GetNetworkOverview 缓存）
	previewMu          sync.RWMutex
	netHealthPreviewFn func(hostID, protocol string) ([]model.NetHealthGroupDTO, bool, error)
}

func newNetworkState() networkState {
	return networkState{
		netBase:         make(map[string]*netBaselineState),
		baseCache:       make(map[string]cachedBaselineEntry),
		recentNet:       make(map[string][]recentNetPoint),
		targetMetaCache: make(map[string]cachedTargetMeta),
		routeConfirm:    make(map[string]routeConfirmEntry),
	}
}

type netBaselineState struct {
	meanMs  float64
	lossPct float64
	count   int
}

func (e *Engine) clearNetworkHostLocked(hostID string) {
	prefix := hostID + "|"
	for k := range e.netBase {
		if strings.HasPrefix(k, prefix) {
			delete(e.netBase, k)
		}
	}
	for k := range e.baseCache {
		if strings.HasPrefix(k, prefix) {
			delete(e.baseCache, k)
		}
	}
	for k := range e.recentNet {
		if strings.HasPrefix(k, prefix) {
			delete(e.recentNet, k)
		}
	}
	delete(e.targetMetaCache, hostID)
	for k := range e.routeConfirm {
		if strings.Contains(k, "|"+hostID+"|") {
			delete(e.routeConfirm, k)
		}
	}
}

func protocolRemoved(rule model.AlertRule, ref string) bool {
	if rule.Kind != model.AlertNetHealthDegraded || rule.NetScope == nil || len(rule.NetScope.Protocols) == 0 || !strings.HasPrefix(ref, netHealthRefPrefix) {
		return false
	}
	proto := strings.ToLower(strings.TrimSpace(ref[strings.LastIndexByte(ref, ':')+1:]))
	return proto != "" && proto != "all" && !containsFold(rule.NetScope.Protocols, proto)
}

// EvaluateNetProbes 评估网络探测丢包、高延迟（支持动态历史基线百分比/绝对上升）、延迟波动与丢包上升告警规则（跳过 icmp_unavailable）。
func (e *Engine) EvaluateNetProbes(sourceHostID string, samples []model.NetProbeSample) {
	if len(samples) == 0 {
		return
	}
	host, err := e.meta.GetHost(sourceHostID)
	if err != nil || host.Status == model.HostStatusMaintenance || host.Status == model.HostStatusRetired {
		return
	}
	rules, err := e.meta.ListAlertRules()
	if err != nil {
		return
	}
	now := e.nowUTC()
	targetMap := e.loadTargetMetaCached(sourceHostID)

	for _, sm := range samples {
		if sm.StatusCode == "icmp_unavailable" {
			continue
		}
		targetRef := fmt.Sprintf("%s:%s:%s:%s", sm.TargetID, sm.Protocol, sm.Family, sm.RouteMode)
		baseKey := host.ID + "|" + targetRef

		// 记录近期滑动窗口，用于平滑当前评估（1m/3m/5m）
		e.recordRecentNetSample(baseKey, sm, now)

		// 读取当前内存滚动基线快照（评估后再更新，避免本次异常提前污染基线）
		e.mu.Lock()
		var baseSnap netBaselineState
		if st, ok := e.netBase[baseKey]; ok && st != nil {
			baseSnap = *st
		}
		e.mu.Unlock()

		var tgtPtr *model.NetProbeTarget
		if t, ok := targetMap[sm.TargetID]; ok {
			cp := t
			tgtPtr = &cp
		}

		baselineDrift := 0.0
		if baseSnap.count >= 3 && sm.SuccessCount > 0 {
			baselineDrift = math.Abs(sm.MeanMs - baseSnap.meanMs)
		}
		jitterMs := math.Max(sm.StdDevMs, baselineDrift)

		for _, r := range rules {
			if !r.Enabled || !ruleMatchesHost(r, *host) || !ruleMatchesNetSample(r, tgtPtr, sm) {
				continue
			}
			switch r.Kind {
			case model.AlertNetLoss, model.AlertNetLossRise:
				cur := e.computeEvalCurrentNet(baseKey, sm, r.Condition, now, "mean")
				mode := "absolute"
				if r.Kind == model.AlertNetLossRise {
					mode = "rise_abs"
				}
				winName := "24h"
				evalSec := 0
				if r.Condition != nil {
					if m := strings.ToLower(strings.TrimSpace(r.Condition.CompareMode)); m != "" {
						mode = m
					}
					if r.Condition.BaselineWindow != "" {
						winName = r.Condition.BaselineWindow
					}
					evalSec = r.Condition.EvalWindowSec
				}
				baseLoss, basePts := baseSnap.lossPct, baseSnap.count
				if mode == "rise_abs" || mode == "rise_pct" {
					_, bl, bp, _ := e.getHistoricalBaseline(context.Background(), sourceHostID, sm, baseKey, winName, evalSec, now, baseSnap)
					baseLoss, basePts = bl, bp
				}
				res := evalNetLossPure(r, host.ID, host.Name, sm, cur, baseLoss, basePts)
				refPrefix := "net_loss:"
				if r.Kind == model.AlertNetLossRise {
					refPrefix = "net_loss_rise:"
				}
				e.evaluateCondition(r, host.ID, host.Name, refPrefix+targetRef, res.breach, res.value,
					res.summary, res.ctxObj, []string{"network_overview", "network_diagnose_now"},
				)

			case model.AlertNetLatency:
				defStat := "p95"
				if r.Condition != nil && (r.Condition.CompareMode == "rise_pct" || r.Condition.CompareMode == "rise_abs") {
					defStat = "p50"
				}
				cur := e.computeEvalCurrentNet(baseKey, sm, r.Condition, now, defStat)
				mode := "absolute"
				winName := "24h"
				evalSec := 0
				if r.Condition != nil {
					if m := strings.ToLower(strings.TrimSpace(r.Condition.CompareMode)); m != "" {
						mode = m
					}
					if r.Condition.BaselineWindow != "" {
						winName = r.Condition.BaselineWindow
					}
					evalSec = r.Condition.EvalWindowSec
				}
				baseMs, basePts := baseSnap.meanMs, baseSnap.count
				if mode == "rise_pct" || mode == "rise_abs" {
					bm, _, bp, _ := e.getHistoricalBaseline(context.Background(), sourceHostID, sm, baseKey, winName, evalSec, now, baseSnap)
					baseMs, basePts = bm, bp
				}
				res := evalNetLatencyPure(r, host.ID, host.Name, sm, cur, baseMs, basePts)
				e.evaluateCondition(r, host.ID, host.Name, "net_lat:"+targetRef, res.breach, res.value,
					res.summary, res.ctxObj, []string{"network_overview", "network_diagnose_now"},
				)

			case model.AlertNetJitter:
				breach := sm.SuccessCount > 0 && jitterMs >= r.Threshold
				e.evaluateCondition(r, host.ID, host.Name, "net_jitter:"+targetRef, breach, jitterMs,
					fmt.Sprintf("%s -> %s (%s/%s) 延迟波动 %.1f ms (标准差 %.1f ms，偏离基线 %.1f ms，阈值 %.0f ms)", host.Name, sm.TargetName, sm.Protocol, sm.RouteMode, jitterMs, sm.StdDevMs, baselineDrift, r.Threshold),
					map[string]any{
						"source_host_id": host.ID, "target_id": sm.TargetID, "target_name": sm.TargetName,
						"protocol": sm.Protocol, "route_mode": sm.RouteMode,
						"jitter_ms": jitterMs, "stddev_ms": sm.StdDevMs, "mean_ms": sm.MeanMs,
						"baseline_mean_ms": baseSnap.meanMs, "baseline_drift_ms": baselineDrift,
					},
					[]string{"network_overview", "network_diagnose_now"},
				)
			}
		}

		// 防污染更新 EWMA 滚动基线：异常突增时降低学习率，防止持续异常过快拉高基线导致提前消警
		e.mu.Lock()
		st, ok := e.netBase[baseKey]
		if !ok {
			if sm.SuccessCount > 0 || sm.SentCount > 0 {
				e.netBase[baseKey] = &netBaselineState{
					meanMs:  sm.MeanMs,
					lossPct: sm.LossPct,
					count:   1,
				}
			}
		} else {
			if sm.SuccessCount > 0 {
				alphaLat := 0.2
				if st.count >= 3 && math.Abs(sm.MeanMs-st.meanMs) > math.Max(15, st.meanMs*0.35) {
					alphaLat = 0.05
				}
				if st.meanMs == 0 {
					st.meanMs = sm.MeanMs
				} else {
					st.meanMs = st.meanMs*(1-alphaLat) + sm.MeanMs*alphaLat
				}
			}
			if sm.SentCount > 0 {
				alphaLoss := 0.2
				if st.count >= 3 && (sm.LossPct-st.lossPct) >= 5 {
					alphaLoss = 0.04
				}
				st.lossPct = st.lossPct*(1-alphaLoss) + sm.LossPct*alphaLoss
			}
			st.count++
		}
		e.mu.Unlock()
	}
}

// EvaluateRouteChange 在中国四网 NextTrace 检测到单条路由变动时委托至批量聚合评估引擎（保持向后兼容）。
func (e *Engine) EvaluateRouteChange(host model.Host, prev, cur model.NetTraceRecord) {
	if !cur.Success && cur.Error == "" && (cur.RouteLabel != "" || cur.RouteSignature != "") {
		cur.Success = true
	}
	p := prev
	e.EvaluateRouteBatch(host, []model.RouteBatchItem{{Prev: &p, Curr: cur, RouteChanged: true}})
}
