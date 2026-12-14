package alerting

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"hostmoon/pkg/model"
)

type scoredCandidate struct {
	match model.AlertRulePreviewMatch
	score float64 // 越大越接近或越超出阈值
}

// PreviewRule 使用当前指标和可用的历史数据对草稿告警规则执行只读试算（不落库、不发通知）。
func (e *Engine) PreviewRule(ctx context.Context, rule model.AlertRule, hosts []model.Host, isOnline func(string) bool) model.AlertRulePreviewResult {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	now := e.nowUTC()
	out := model.AlertRulePreviewResult{
		Matches: []model.AlertRulePreviewMatch{},
		TopNear: []model.AlertRulePreviewMatch{},
	}

	scopedHosts := make([]model.Host, 0, len(hosts))
	for _, h := range hosts {
		if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired || h.Status == model.HostStatusMaintenance {
			continue
		}
		if ruleMatchesHost(rule, h) {
			scopedHosts = append(scopedHosts, h)
		}
	}
	out.CoveredHosts = len(scopedHosts)

	all := make([]scoredCandidate, 0)
	addCand := func(m model.AlertRulePreviewMatch, score float64) {
		all = append(all, scoredCandidate{match: m, score: score})
	}

	switch rule.Kind {
	case model.AlertHostOffline:
		thr := rule.Threshold
		if thr <= 0 {
			thr = 90
		}
		for _, h := range scopedHosts {
			if h.Status == model.HostStatusPending && h.ActiveInstallID == "" {
				continue
			}
			online := isOnline != nil && isOnline(h.ID)
			var elapsed float64
			if h.LastHeartbeatAt != nil {
				elapsed = now.Sub(*h.LastHeartbeatAt).Seconds()
			} else {
				elapsed = now.Sub(h.CreatedAt).Seconds()
			}
			breach := !online && elapsed >= thr
			if elapsed >= thr && h.Status == model.HostStatusOffline {
				breach = true
			}
			addCand(model.AlertRulePreviewMatch{
				HostID:       h.ID,
				HostName:     h.Name,
				TargetRef:    "heartbeat",
				TargetLabel:  "心跳状态",
				CurrentValue: math.Round(elapsed*10) / 10,
				Unit:         "s",
				Breached:     breach,
				Summary:      fmt.Sprintf("%s：%s（距上次心跳 %.0fs，阈值 ≥%.0fs）", h.Name, map[bool]string{true: "在线", false: "离线"}[online], elapsed, thr),
			}, elapsed/math.Max(1, thr))
		}
		out.CoveredTargets = len(all)

	case model.AlertCPUPct, model.AlertMemPct, model.AlertDiskPct, model.AlertInboundAnomaly, model.AlertBillingQuota:
		for _, h := range scopedHosts {
			if !h.Modules.Metrics || e.metrics == nil {
				continue
			}
			if rule.Kind == model.AlertBillingQuota {
				if h.Billing.QuotaGB <= 0 {
					continue
				}
				bill := e.metrics.ComputeBillingSummary(h, now)
				breach := bill.QuotaUsedPct >= rule.Threshold
				addCand(model.AlertRulePreviewMatch{
					HostID:       h.ID,
					HostName:     h.Name,
					TargetRef:    "billing",
					TargetLabel:  "账单流量配额",
					CurrentValue: math.Round(bill.QuotaUsedPct*10) / 10,
					Unit:         "%",
					Breached:     breach,
					Summary:      fmt.Sprintf("%s：周期配额已用 %.1f%%（阈值 ≥%.0f%%）", h.Name, bill.QuotaUsedPct, rule.Threshold),
				}, bill.QuotaUsedPct/math.Max(1, rule.Threshold))
				continue
			}
			last, ok := e.metrics.GetLatestHostMetric(h.ID)
			if !ok {
				continue
			}
			switch rule.Kind {
			case model.AlertCPUPct:
				breach := last.CPUUsedPct >= rule.Threshold
				addCand(model.AlertRulePreviewMatch{
					HostID: h.ID, HostName: h.Name, TargetRef: "cpu", TargetLabel: "CPU",
					CurrentValue: math.Round(last.CPUUsedPct*10) / 10, Unit: "%", Breached: breach,
					Summary: fmt.Sprintf("%s：CPU %.1f%%（阈值 ≥%.0f%%）", h.Name, last.CPUUsedPct, rule.Threshold),
				}, last.CPUUsedPct/math.Max(1, rule.Threshold))
			case model.AlertMemPct:
				breach := last.MemUsedPct >= rule.Threshold
				addCand(model.AlertRulePreviewMatch{
					HostID: h.ID, HostName: h.Name, TargetRef: "mem", TargetLabel: "内存",
					CurrentValue: math.Round(last.MemUsedPct*10) / 10, Unit: "%", Breached: breach,
					Summary: fmt.Sprintf("%s：内存 %.1f%%（阈值 ≥%.0f%%）", h.Name, last.MemUsedPct, rule.Threshold),
				}, last.MemUsedPct/math.Max(1, rule.Threshold))
			case model.AlertDiskPct:
				var diskPct float64
				if last.DiskTotalBytes > 0 {
					diskPct = float64(last.DiskUsedBytes) * 100.0 / float64(last.DiskTotalBytes)
				}
				breach := diskPct >= rule.Threshold
				addCand(model.AlertRulePreviewMatch{
					HostID: h.ID, HostName: h.Name, TargetRef: "disk", TargetLabel: "磁盘",
					CurrentValue: math.Round(diskPct*10) / 10, Unit: "%", Breached: breach,
					Summary: fmt.Sprintf("%s：磁盘 %.1f%%（阈值 ≥%.0f%%）", h.Name, diskPct, rule.Threshold),
				}, diskPct/math.Max(1, rule.Threshold))
			case model.AlertInboundAnomaly:
				ratio := rule.SecondaryVal
				if ratio <= 0 {
					ratio = 0.8
				}
				rxMbps := last.NetRxBps / 1e6
				txMbps := last.NetTxBps / 1e6
				winDesc := "实时"
				if rule.Condition != nil && rule.Condition.EvalWindowSec > 0 && e.metrics != nil {
					evalSec := rule.Condition.EvalWindowSec
					fromMs := now.Add(-time.Duration(evalSec) * time.Second).UnixMilli()
					if series, err := e.metrics.QueryHostSeries(h.ID, fromMs, now.UnixMilli(), 120); err == nil && len(series) > 0 {
						var sumRx, sumTx float64
						for _, pt := range series {
							sumRx += pt.NetRxBps / 1e6
							sumTx += pt.NetTxBps / 1e6
						}
						rxMbps = sumRx / float64(len(series))
						txMbps = sumTx / float64(len(series))
						winDesc = fmt.Sprintf("近 %s 均值", formatShortWindow(evalSec))
					}
				}
				breach := rxMbps >= rule.Threshold && txMbps < rxMbps*ratio
				addCand(model.AlertRulePreviewMatch{
					HostID: h.ID, HostName: h.Name, TargetRef: "inbound_bw", TargetLabel: "入站速率",
					CurrentValue: math.Round(rxMbps*10) / 10, Unit: "Mbps", Breached: breach,
					Summary: fmt.Sprintf("%s：%s入站 %.1f Mbps / 出站 %.1f Mbps（阈值 ≥%.0f Mbps 且出/入<%.2f）", h.Name, winDesc, rxMbps, txMbps, rule.Threshold, ratio),
				}, rxMbps/math.Max(1, rule.Threshold))
			}
		}
		out.CoveredTargets = len(all)

	// hm:if network
	case model.AlertNetLatency, model.AlertNetLoss, model.AlertNetLossRise, model.AlertNetJitter, model.AlertNetRouteChange, model.AlertNetHealthDegraded:
		e.previewNetworkRule(ctx, rule, scopedHosts, isOnline, now, &out, addCand)
		// hm:end

	case model.AlertCertExpiring:
		thr := rule.Threshold
		if thr <= 0 {
			thr = 14
		}
		for _, h := range scopedHosts {
			if h.ActiveInstallID == "" {
				continue
			}
			inst, err := e.meta.GetInstallation(h.ActiveInstallID)
			if err != nil || inst.ExpiresAt.IsZero() {
				continue
			}
			daysLeft := inst.ExpiresAt.Sub(now).Hours() / 24.0
			breach := daysLeft <= thr
			addCand(model.AlertRulePreviewMatch{
				HostID: h.ID, HostName: h.Name, TargetRef: inst.ID, TargetLabel: "节点 mTLS 证书",
				CurrentValue: math.Round(daysLeft*10) / 10, Unit: "天", Breached: breach,
				Summary: fmt.Sprintf("%s：证书剩余 %.1f 天（阈值 ≤%.0f 天）", h.Name, daysLeft, thr),
			}, thr/math.Max(0.1, daysLeft))
		}
		out.CoveredTargets = len(all)

	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].match.Breached != all[j].match.Breached {
			return all[i].match.Breached
		}
		return all[i].score > all[j].score
	})

	for _, sc := range all {
		if sc.match.Breached {
			out.MatchedCount++
			if len(out.Matches) < 20 {
				out.Matches = append(out.Matches, sc.match)
			}
		} else if len(out.TopNear) < 5 {
			out.TopNear = append(out.TopNear, sc.match)
		}
	}
	return out
}
