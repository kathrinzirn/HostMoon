package alerting

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

const (
	maxOutboxAttempts = 5
)

// EventEnvelope 为 SSE 实时事件流、持久 Outbox 与 Webhook 推送的统一版本化事件格式。
type EventEnvelope struct {
	EventID   string                  `json:"event_id"`
	Type      string                  `json:"type"` // incident.firing | incident.resolved | task.notified | transfer.progress
	Timestamp time.Time               `json:"timestamp"`
	HostID    string                  `json:"host_id,omitempty"`
	Incident  *model.AlertIncident    `json:"incident,omitempty"`
	Transfer  *model.TransferProgress `json:"transfer,omitempty"`
	// hm:if mcp
	SuggestedMCP []string `json:"suggested_mcp_tools,omitempty"`
	// hm:end
}

// Engine 实现流式实时告警、防抖、静默、持久 Outbox 投递、Telegram 安全推送、HMAC Webhook 与 SSE 回放。
type Engine struct {
	meta    *storage.MetaStore
	metrics *storage.MetricsStore
	nowFn   func() time.Time
	idSeq   atomic.Uint64

	mu         sync.Mutex
	activeKey  map[string]*model.AlertIncident // ruleID|hostID|targetRef -> active incident
	pendingAt  map[string]time.Time            // 防抖起始时间
	lastNotify map[string]time.Time            // 冷却去重
	// hm:if network
	networkState
	// hm:end
	recentBW map[string][]recentBWPoint // 最近 15m 主机入出站带宽滑动窗口（抗瞬时毛刺）

	// SSE 实时事件广播订阅者（回放持久化读取 outbox_events，P0-9）
	sseMu   sync.RWMutex
	sseSubs map[chan EventEnvelope]struct{}

	// 持久化 Outbox 立即唤醒通道
	wakeCh chan struct{}

	// 复用的代理/安全 HTTP 客户端池（消除 O-26 Transport/goroutine 泄漏）
	clientMu    sync.Mutex
	httpClients map[string]*http.Client
}

type recentBWPoint struct {
	tsMs   int64
	rxMbps float64
	txMbps float64
}

func NewEngine(meta *storage.MetaStore, metrics *storage.MetricsStore) *Engine {
	e := &Engine{
		meta:       meta,
		metrics:    metrics,
		nowFn:      time.Now,
		activeKey:  make(map[string]*model.AlertIncident),
		pendingAt:  make(map[string]time.Time),
		lastNotify: make(map[string]time.Time),
		// hm:if network
		networkState: newNetworkState(),
		// hm:end
		recentBW:    make(map[string][]recentBWPoint),
		sseSubs:     make(map[chan EventEnvelope]struct{}),
		wakeCh:      make(chan struct{}, 1),
		httpClients: make(map[string]*http.Client),
	}
	// 仅恢复真正处于 firing 状态的活跃告警（绝不混入 notified 任务通知，O-15）
	if incs, err := meta.FiringIncidents(); err == nil {
		for i := range incs {
			inc := incs[i]
			key := incKey(inc.RuleID, inc.HostID, inc.TargetRef)
			e.activeKey[key] = &inc
		}
	}
	return e
}

func (e *Engine) nowUTC() time.Time {
	if e.nowFn != nil {
		return e.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) nextID(prefix string, now time.Time) string {
	return fmt.Sprintf("%s_%d_%d", prefix, now.UnixNano(), e.idSeq.Add(1))
}

// ClearHostActive 在主机被删除或退役时同步清理内存活跃状态，避免残留幽灵告警（O-15）。
func (e *Engine) ClearHostActive(hostID string) {
	if hostID == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, inc := range e.activeKey {
		if inc.HostID == hostID {
			delete(e.activeKey, k)
			delete(e.pendingAt, k)
			delete(e.lastNotify, k)
		}
	}
	// hm:if network
	e.clearNetworkHostLocked(hostID)
	// hm:end
}

// ClearIncidentActive 在人工结案后按 incident ID 同步摘除引擎内存中的活跃/待确认状态。
func (e *Engine) ClearIncidentActive(incidentID string) {
	if e == nil || strings.TrimSpace(incidentID) == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, inc := range e.activeKey {
		if inc != nil && inc.ID == incidentID {
			delete(e.activeKey, k)
			delete(e.pendingAt, k)
		}
	}
}

// ReconcileStaleIncidents 自动收敛不再可能被评估恢复的孤儿活跃告警：
//   - 对应规则已删除或已禁用
//   - 对应主机已删除、退役、进入维护，或不再匹配规则作用域（如加入 exclude_hosts、分组/标签变更）
//
// 仅更新本地状态并向 SSE 推送 incident.resolved，不发送外部重复恢复通知。
func (e *Engine) ReconcileStaleIncidents() int {
	if e == nil || e.meta == nil {
		return 0
	}
	firing, err := e.meta.FiringIncidents()
	if err != nil {
		return 0
	}
	rules, err := e.meta.ListAlertRules()
	if err != nil {
		return 0
	}
	hosts, err := e.meta.ListHosts()
	if err != nil {
		return 0
	}
	ruleMap := make(map[string]model.AlertRule, len(rules))
	for _, r := range rules {
		ruleMap[r.ID] = r
	}
	hostMap := make(map[string]model.Host, len(hosts))
	for _, h := range hosts {
		hostMap[h.ID] = h
	}

	reconciled := make(map[string]string)
	var resolvedEvents []EventEnvelope
	now := e.nowUTC()

	// 1. 锁外执行全部只读判定与 SQLite 写操作，彻底避免持 e.mu 阻塞实时评估。
	for i := range firing {
		inc := firing[i]
		key := incKey(inc.RuleID, inc.HostID, inc.TargetRef)
		stale := false
		reason := ""

		if !stale && inc.RuleID != "" {
			rule, ok := ruleMap[inc.RuleID]
			if !ok {
				stale = true
				reason = "规则已删除"
			} else if !rule.Enabled {
				stale = true
				reason = "规则已禁用"
			} else if inc.HostID != "" {
				h, hok := hostMap[inc.HostID]
				if !hok {
					stale = true
					reason = "主机已删除"
				} else if h.Status == model.HostStatusRetired || h.Status == model.HostStatusMaintenance {
					stale = true
					reason = "主机已退役或进入维护"
				} else if !ruleMatchesHost(rule, h) {
					stale = true
					reason = "主机已移出规则范围"
				}
			}
			// hm:if network
			if !stale && ok && protocolRemoved(rule, inc.TargetRef) {
				stale, reason = true, "协议已移出规则范围"
			}
			// hm:end
		}

		if !stale {
			continue
		}
		inc.State = model.IncidentStateResolved
		inc.Version++
		inc.LastEvalAt = now
		inc.ResolvedAt = &now
		if reason != "" {
			inc.Summary += " [" + reason + "]"
		}
		ev := EventEnvelope{EventID: e.nextID("ev", now), Type: "incident.resolved", Timestamp: now, HostID: inc.HostID, Incident: &inc}
		payload, err := json.Marshal(ev)
		if err != nil {
			log.Printf("[alerting] encode recovery: %v", err)
			continue
		}
		updated, err := e.meta.ResolveIncidentByID(inc.ID, reason, &model.OutboxEvent{
			ID: ev.EventID, Topic: ev.Type, PayloadJSON: string(payload), Status: "done", CreatedAt: now,
		})
		if err != nil {
			log.Printf("[alerting] reconcile stale incident %s: %v", inc.ID, err)
			continue
		}
		reconciled[key] = inc.ID
		if updated {
			resolvedEvents = append(resolvedEvents, ev)
		}
	}

	// 只清除本轮检查的旧事件，不覆盖并发触发的新事件。
	e.mu.Lock()
	for key, id := range reconciled {
		if cur := e.activeKey[key]; cur == nil || cur.ID == id {
			delete(e.activeKey, key)
			delete(e.pendingAt, key)
		}
	}

	// 同步清理内存中已不再匹配任何启用规则的 pendingAt 计时器
	for k := range e.pendingAt {
		parts := strings.SplitN(k, "|", 3)
		if len(parts) < 2 {
			continue
		}
		rid, hid := parts[0], parts[1]
		rule, ok := ruleMap[rid]
		if !ok || !rule.Enabled {
			delete(e.pendingAt, k)
			continue
		}
		if hid != "" {
			h, hok := hostMap[hid]
			if !hok || h.Status == model.HostStatusRetired || h.Status == model.HostStatusMaintenance || !ruleMatchesHost(rule, h) {
				delete(e.pendingAt, k)
			}
		}
	}
	e.mu.Unlock()

	for _, ev := range resolvedEvents {
		e.broadcastLive(ev)
	}
	if len(resolvedEvents) > 0 {
		log.Printf("[alerting] reconciled %d stale firing incident(s)", len(resolvedEvents))
	}
	return len(resolvedEvents)
}

// SubscribeSSE 订阅唤醒与进度。直接订阅者可获取单页历史，跨页回放由 domain.EventFeed 处理。
func (e *Engine) SubscribeSSE(afterEventID string) (chan EventEnvelope, []EventEnvelope) {
	ch := make(chan EventEnvelope, 64)
	e.sseMu.Lock()
	e.sseSubs[ch] = struct{}{}
	e.sseMu.Unlock()
	if afterEventID == "" {
		return ch, nil
	}

	ctx := context.Background()
	start, head, _, err := e.meta.EventBounds(ctx, afterEventID)
	if err != nil {
		return ch, nil
	}
	rows, err := e.meta.EventBatch(ctx, start, head, 200)
	if err != nil {
		return ch, nil
	}
	replay := make([]EventEnvelope, 0, len(rows))
	for _, row := range rows {
		var ev EventEnvelope
		if json.Unmarshal(row.Data, &ev) == nil {
			ev.EventID = row.ID
			replay = append(replay, ev)
		}
	}
	return ch, replay
}

func (e *Engine) UnsubscribeSSE(ch chan EventEnvelope) {
	e.sseMu.Lock()
	delete(e.sseSubs, ch)
	e.sseMu.Unlock()
	close(ch)
}

func (e *Engine) broadcastLive(ev EventEnvelope) {
	e.sseMu.RLock()
	for ch := range e.sseSubs {
		select {
		case ch <- ev:
		default:
		}
	}
	e.sseMu.RUnlock()
}

// BroadcastTransferProgress 实时向 SSE 推送大文件流式传输进度（不落 outbox 表避免写入放大）。
func (e *Engine) BroadcastTransferProgress(hostID string, msg protocol.TransferProgressMsg) {
	prog := msg.Progress
	ev := EventEnvelope{
		EventID:   fmt.Sprintf("prog_%d", e.nowUTC().UnixNano()),
		Type:      "transfer.progress",
		Timestamp: e.nowUTC(),
		HostID:    hostID,
		Transfer:  &prog,
	}
	e.broadcastLive(ev)
}

// StartOfflineWatcher 定时检查主机心跳在线状态、离线告警与证书到期告警（O-13 & cert_expiring_days）。
func (e *Engine) StartOfflineWatcher(ctx context.Context, isOnline func(string) bool) {
	tk := time.NewTicker(15 * time.Second)
	defer tk.Stop()
	certTick := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			e.CheckHostsOffline(isOnline)
			certTick++
			if certTick%40 == 1 { // 约每 10 分钟评估一次证书到期告警
				e.CheckCertsExpiring()
			}
		}
	}
}

// CheckHostsOffline 执行一轮主机离线状态更新与告警评估（含从未连上超过 2 分钟的主机，O-13）。
func (e *Engine) CheckHostsOffline(isOnline func(string) bool) {
	hosts, err := e.meta.ListHosts()
	if err != nil {
		return
	}
	rules, _ := e.meta.ListAlertRules()
	now := e.nowUTC()

	for _, h := range hosts {
		if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired || h.Status == model.HostStatusMaintenance {
			continue
		}
		// 刚创建的待安装占位主机（未完成首次 bootstrap 注册）暂不判定离线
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
		newStatus := h.Status
		switch {
		case online && h.LastHeartbeatAt != nil && elapsed <= 45:
			newStatus = model.HostStatusOnline
		case online && h.LastHeartbeatAt == nil:
			newStatus = model.HostStatusOnline
		case !online && h.LastHeartbeatAt == nil && now.Sub(h.CreatedAt) > 2*time.Minute:
			// O-13：从未上报过心跳但已超过 2 分钟，判为 offline
			newStatus = model.HostStatusOffline
		case h.LastHeartbeatAt != nil && (elapsed > 90 || (!online && elapsed > 30)):
			newStatus = model.HostStatusOffline
		case h.LastHeartbeatAt != nil && elapsed > 45:
			newStatus = model.HostStatusDegraded
		}
		if newStatus != h.Status {
			_ = e.meta.UpdateHostRuntime(h.ID, newStatus, 0, nil, nil)
		}
		for _, r := range rules {
			if !r.Enabled || r.Kind != model.AlertHostOffline || !ruleMatchesHost(r, h) {
				continue
			}
			var isBreach bool
			if r.Threshold > 0 {
				isBreach = (!online && elapsed >= r.Threshold) || (newStatus == model.HostStatusOffline && elapsed >= r.Threshold)
			} else {
				isBreach = newStatus == model.HostStatusOffline
			}
			e.evaluateCondition(r, h.ID, h.Name, "heartbeat", isBreach, elapsed,
				fmt.Sprintf("主机 %s 已离线 %.0fs (阈值 %.0fs)", h.Name, elapsed, math.Max(0, r.Threshold)),
				map[string]any{"host_id": h.ID, "status": newStatus, "offline_seconds": elapsed, "threshold_sec": r.Threshold},
				[]string{"host_get", "metric_host_series", "network_diagnose_now"},
			)
		}
	}
}

// CheckCertsExpiring 检查全部在管 Agent 活跃安装证书剩余有效期并评估 cert_expiring_days 规则。
func (e *Engine) CheckCertsExpiring() {
	rules, err := e.meta.ListAlertRules()
	if err != nil {
		return
	}
	var certRules []model.AlertRule
	for _, r := range rules {
		if r.Enabled && r.Kind == model.AlertCertExpiring {
			certRules = append(certRules, r)
		}
	}
	if len(certRules) == 0 {
		return
	}
	hosts, err := e.meta.ListHosts()
	if err != nil {
		return
	}
	now := e.nowUTC()
	for _, h := range hosts {
		if h.Kind != model.HostKindAgent || h.ActiveInstallID == "" || h.Status == model.HostStatusRetired || h.Status == model.HostStatusMaintenance {
			continue
		}
		inst, err := e.meta.GetInstallation(h.ActiveInstallID)
		if err != nil || inst.ExpiresAt.IsZero() {
			continue
		}
		daysLeft := inst.ExpiresAt.Sub(now).Hours() / 24.0
		for _, r := range certRules {
			if !ruleMatchesHost(r, h) {
				continue
			}
			thr := r.Threshold
			if thr <= 0 {
				thr = 14
			}
			breach := daysLeft <= thr
			e.evaluateCondition(r, h.ID, h.Name, "cert:"+inst.ID, breach, daysLeft,
				fmt.Sprintf("主机 %s 节点证书剩余 %.1f 天到期 (阈值 %.0f 天)", h.Name, daysLeft, thr),
				map[string]any{"host_id": h.ID, "installation_id": inst.ID, "days_left": daysLeft, "expires_at": inst.ExpiresAt},
				[]string{"host_get", "host_install_cmd"},
			)
		}
	}
}

// recordRecentBWSamples 记录主机近期带宽采样（保留 15 分钟），供入站异常告警平滑窗口计算。
func (e *Engine) recordRecentBWSamples(hostID string, samples []model.HostMetricSample, now time.Time) int64 {
	var refMs int64
	e.mu.Lock()
	buf := e.recentBW[hostID]
	for _, s := range samples {
		ts := s.TimestampMs
		if ts <= 0 {
			ts = now.UnixMilli()
		}
		if ts > refMs {
			refMs = ts
		}
		buf = append(buf, recentBWPoint{
			tsMs:   ts,
			rxMbps: s.NetRxBps / 1e6,
			txMbps: s.NetTxBps / 1e6,
		})
	}
	if refMs <= 0 {
		refMs = now.UnixMilli()
	}
	cutoff := refMs - int64(recentSampleKeepSpan/time.Millisecond)
	drop := 0
	for drop < len(buf) && buf[drop].tsMs < cutoff {
		drop++
	}
	if drop > 0 {
		buf = append([]recentBWPoint(nil), buf[drop:]...)
	}
	if len(buf) > 360 {
		buf = append([]recentBWPoint(nil), buf[len(buf)-360:]...)
	}
	e.recentBW[hostID] = buf
	e.mu.Unlock()
	return refMs
}

// computeEvalCurrentBW 按规则 EvalWindowSec 计算当前评估入站/出站均值速率（0 表示单点实时，>0 表示窗口均值抗毛刺）。
func (e *Engine) computeEvalCurrentBW(hostID string, latestRx, latestTx float64, cond *model.AlertConditionConfig, refMs int64) (evalRx, evalTx float64, sampleCnt int, winDesc string) {
	evalSec := 0
	if cond != nil && cond.EvalWindowSec > 0 {
		evalSec = cond.EvalWindowSec
	}
	if evalSec <= 0 {
		return latestRx, latestTx, 1, "实时"
	}
	cutoff := refMs - int64(evalSec)*1000
	e.mu.Lock()
	buf := e.recentBW[hostID]
	var sumRx, sumTx float64
	for _, p := range buf {
		if p.tsMs >= cutoff {
			sumRx += p.rxMbps
			sumTx += p.txMbps
			sampleCnt++
		}
	}
	e.mu.Unlock()
	if sampleCnt == 0 {
		return latestRx, latestTx, 1, fmt.Sprintf("近 %s 均值", formatShortWindow(evalSec))
	}
	return sumRx / float64(sampleCnt), sumTx / float64(sampleCnt), sampleCnt, fmt.Sprintf("近 %s 均值", formatShortWindow(evalSec))
}

// EvaluateHostMetrics 流式评估每次上报的主机指标（CPU / 内存 / 磁盘 / 入站带宽异常 / 账单配额）。
func (e *Engine) EvaluateHostMetrics(hostID string, samples []model.HostMetricSample) {
	if len(samples) == 0 {
		return
	}
	host, err := e.meta.GetHost(hostID)
	if err != nil || host.Status == model.HostStatusMaintenance || host.Status == model.HostStatusRetired {
		return
	}
	rules, err := e.meta.ListAlertRules()
	if err != nil {
		return
	}
	now := e.nowUTC()
	refMs := e.recordRecentBWSamples(hostID, samples, now)
	last := samples[len(samples)-1]
	rxMbps := last.NetRxBps / 1e6
	txMbps := last.NetTxBps / 1e6
	var diskPct float64
	if last.DiskTotalBytes > 0 {
		diskPct = float64(last.DiskUsedBytes) * 100.0 / float64(last.DiskTotalBytes)
	}

	for _, r := range rules {
		if !r.Enabled || !ruleMatchesHost(r, *host) {
			continue
		}
		switch r.Kind {
		case model.AlertInboundAnomaly:
			ratio := r.SecondaryVal
			if ratio <= 0 {
				ratio = 0.8
			}
			evalRx, evalTx, sampleCnt, winDesc := e.computeEvalCurrentBW(host.ID, rxMbps, txMbps, r.Condition, refMs)
			breach := evalRx >= r.Threshold && evalTx < evalRx*ratio
			evalSec := 0
			if r.Condition != nil && r.Condition.EvalWindowSec > 0 {
				evalSec = r.Condition.EvalWindowSec
			}
			summary := fmt.Sprintf("%s 入站速率 %.1f Mbps (出站 %.1f Mbps)", host.Name, evalRx, evalTx)
			if evalSec > 0 {
				summary = fmt.Sprintf("%s %s入站 %.1f Mbps / 出站 %.1f Mbps（当前 %.1f Mbps，阈值 ≥%.0f Mbps）",
					host.Name, winDesc, evalRx, evalTx, rxMbps, r.Threshold)
			}
			e.evaluateCondition(r, host.ID, host.Name, "inbound_bw", breach, evalRx,
				summary,
				map[string]any{
					"rx_mbps":         evalRx,
					"tx_mbps":         evalTx,
					"latest_rx_mbps":  rxMbps,
					"latest_tx_mbps":  txMbps,
					"eval_window_sec": evalSec,
					"sample_count":    sampleCnt,
					"cpu_pct":         last.CPUUsedPct,
					"tcp_estab":       last.TCPEstab,
				},
				[]string{"host_get", "metric_host_series", "exec_command"},
			)
		case model.AlertCPUPct:
			e.evaluateCondition(r, host.ID, host.Name, "cpu", last.CPUUsedPct >= r.Threshold, last.CPUUsedPct,
				fmt.Sprintf("%s CPU 使用率 %.1f%% (阈值 %.0f%%)", host.Name, last.CPUUsedPct, r.Threshold),
				map[string]any{"cpu_pct": last.CPUUsedPct, "load5": last.Load5},
				[]string{"host_get", "exec_command"},
			)
		case model.AlertMemPct:
			e.evaluateCondition(r, host.ID, host.Name, "mem", last.MemUsedPct >= r.Threshold, last.MemUsedPct,
				fmt.Sprintf("%s 内存使用率 %.1f%% (阈值 %.0f%%)", host.Name, last.MemUsedPct, r.Threshold),
				map[string]any{"mem_pct": last.MemUsedPct, "mem_avail_bytes": last.MemAvailBytes},
				[]string{"host_get", "exec_command"},
			)
		case model.AlertDiskPct:
			e.evaluateCondition(r, host.ID, host.Name, "disk", diskPct >= r.Threshold, diskPct,
				fmt.Sprintf("%s 磁盘使用率 %.1f%% (阈值 %.0f%%)", host.Name, diskPct, r.Threshold),
				map[string]any{"disk_pct": diskPct, "disk_avail_bytes": last.DiskAvailBytes},
				[]string{"host_get", "exec_command"},
			)
		case model.AlertBillingQuota:
			if host.Billing.QuotaGB > 0 && e.metrics != nil {
				bill := e.metrics.ComputeBillingSummary(*host, e.nowUTC())
				e.evaluateCondition(r, host.ID, host.Name, "billing", bill.QuotaUsedPct >= r.Threshold, bill.QuotaUsedPct,
					fmt.Sprintf("%s 账单流量已达配额 %.1f%% (阈值 %.0f%%)", host.Name, bill.QuotaUsedPct, r.Threshold),
					map[string]any{"quota_used_pct": bill.QuotaUsedPct, "billed_bytes": bill.BilledBytes, "coverage_pct": bill.CoveragePct},
					[]string{"host_get", "metric_host_series"},
				)
			}
		}
	}
}

// NotifyCustomEvent 发送一次性系统通知事件（例如 ACME 证书签发/分发失败），写入告警记录与 Outbox。
func (e *Engine) NotifyCustomEvent(targetRef, ruleName, severity, summary string) {
	if e == nil || e.meta == nil {
		return
	}
	now := e.nowUTC()
	if severity == "" {
		severity = "warning"
	}
	inc := model.AlertIncident{
		ID:          e.nextID("inc_evt", now),
		RuleID:      "system_event",
		RuleName:    ruleName,
		RuleKind:    model.AlertCertExpiring,
		TargetRef:   targetRef,
		Severity:    severity,
		State:       model.IncidentStateNotified,
		Version:     1,
		Summary:     summary,
		CausationID: "evt:" + targetRef,
		StartedAt:   now,
		LastEvalAt:  now,
		ResolvedAt:  &now,
	}
	e.enqueueIncidentOutbox(inc, nil, nil, true)
}

func cloneIncidentValue(inc *model.AlertIncident) model.AlertIncident {
	cp := *inc
	if inc.AckAt != nil {
		t := *inc.AckAt
		cp.AckAt = &t
	}
	if inc.ResolvedAt != nil {
		t := *inc.ResolvedAt
		cp.ResolvedAt = &t
	}
	return cp
}

func (e *Engine) evaluateCondition(rule model.AlertRule, hostID, hostName, targetRef string, breach bool, value float64, summary string, ctxObj map[string]any, suggestedTools []string) {
	now := e.nowUTC()
	if rule.SilencedUntil != nil && now.Before(*rule.SilencedUntil) {
		return
	}
	inQuiet := isRuleInQuietHours(rule, now)
	key := incKey(rule.ID, hostID, targetRef)

	e.mu.Lock()
	defer e.mu.Unlock()
	if breach {
		if _, ok := e.pendingAt[key]; !ok {
			e.pendingAt[key] = now
		}
		if e.activeKey[key] == nil && rule.ForSeconds > 0 && now.Sub(e.pendingAt[key]).Seconds() < float64(rule.ForSeconds) {
			return
		}
		if existing, ok := e.activeKey[key]; ok {
			snap := cloneIncidentValue(existing)
			snap.Value = value
			snap.LastEvalAt = now
			if err := e.meta.SaveIncident(&snap); err != nil {
				log.Printf("[alerting] refresh incident: %v", err)
				return
			}
			e.activeKey[key] = &snap
			return
		}
		// O-27：冷却期内复发时依然创建并落库事件，仅抑制重复外部通知
		inCooldown := false
		if last, ok := e.lastNotify[key]; ok && rule.CooldownSec > 0 && now.Sub(last).Seconds() < float64(rule.CooldownSec) {
			inCooldown = true
		}
		ctxBytes, _ := json.Marshal(ctxObj)
		inc := &model.AlertIncident{
			ID:          e.nextID("inc", now),
			RuleID:      rule.ID,
			RuleName:    rule.Name,
			RuleKind:    rule.Kind,
			HostID:      hostID,
			HostName:    hostName,
			TargetRef:   targetRef,
			Severity:    rule.Severity,
			State:       model.IncidentStateFiring,
			Version:     1,
			Value:       value,
			Summary:     summary,
			ContextJSON: string(ctxBytes),
			StartedAt:   now,
			LastEvalAt:  now,
		}
		notify := !inCooldown && !inQuiet
		if e.enqueueIncidentOutbox(*inc, rule.ChannelIDs, suggestedTools, notify) {
			e.activeKey[key] = inc
			if notify {
				e.lastNotify[key] = now
			}
		}
		return
	}
	delete(e.pendingAt, key)
	if existing, ok := e.activeKey[key]; ok {
		snap := cloneIncidentValue(existing)
		snap.State = model.IncidentStateResolved
		snap.Version++
		snap.LastEvalAt = now
		snap.ResolvedAt = &now
		snap.Summary = "已恢复: " + summary
		if e.enqueueIncidentOutbox(snap, rule.ChannelIDs, suggestedTools, shouldNotifyRecovery(rule) && !inQuiet) {
			delete(e.activeKey, key)
		}
	}
}

func (e *Engine) enqueueIncidentOutbox(inc model.AlertIncident, channelIDs []string, suggestedTools []string, deliverExternal bool) bool {
	evType := "incident.firing"
	switch inc.State {
	case model.IncidentStateResolved:
		evType = "incident.resolved"
	case model.IncidentStateNotified:
		evType = "task.notified"
	}
	now := e.nowUTC()
	cp := inc
	env := EventEnvelope{
		EventID:   e.nextID("ev", now),
		Type:      evType,
		Timestamp: now,
		HostID:    cp.HostID,
		Incident:  &cp,
		// hm:if mcp
		SuggestedMCP: suggestedTools,
		// hm:end
	}
	return e.enqueueEnvelopeOutbox(env, channelIDs, deliverExternal)
}

func (e *Engine) enqueueEnvelopeOutbox(env EventEnvelope, channelIDs []string, deliverExternal bool) bool {
	rawPayload, err := json.Marshal(env)
	if err != nil {
		log.Printf("[alerting] encode event: %v", err)
		return false
	}
	events := []*model.OutboxEvent{{ID: env.EventID, Topic: env.Type, PayloadJSON: string(rawPayload),
		Status: "done", NextTryAt: env.Timestamp, CreatedAt: env.Timestamp}}
	var channels []model.AlertChannel
	if deliverExternal {
		channels, err = e.meta.ListAlertChannels()
		if err != nil {
			log.Printf("[alerting] list channels: %v", err)
			return false
		}
	}
	for _, ch := range channels {
		if !ch.Enabled {
			continue
		}
		if len(channelIDs) > 0 && !slices.Contains(channelIDs, ch.ID) {
			continue
		}
		ob := &model.OutboxEvent{
			ID:          fmt.Sprintf("%s_%s", env.EventID, ch.ID),
			Topic:       env.Type,
			ChannelID:   ch.ID,
			PayloadJSON: string(rawPayload),
			Status:      "pending",
			NextTryAt:   env.Timestamp,
			CreatedAt:   env.Timestamp,
		}
		events = append(events, ob)
	}
	if err := e.meta.CommitAlertEvent(env.Incident, events); err != nil {
		log.Printf("[alerting] commit %s: %v", env.Type, err)
		return false
	}
	e.broadcastLive(env)
	if len(events) > 1 {
		e.wakeOutbox()
	}
	return true
}

// SendTestChannel 立即同步投递测试消息以验证通知渠道连通性。
func (e *Engine) SendTestChannel(ch model.AlertChannel) error {
	now := e.nowUTC()
	env := EventEnvelope{
		EventID:   fmt.Sprintf("ev_test_%d", now.UnixNano()),
		Type:      "incident.test",
		Timestamp: now,
		Incident: &model.AlertIncident{
			ID: "inc_test", RuleName: "HostMoon 通道连通性测试", Severity: "info",
			State: model.IncidentStateNotified, HostName: "HostMoon Control Plane", Summary: "这是一条来自 HostMoon 告警引擎的测试消息。",
			StartedAt: now, LastEvalAt: now,
		},
		// hm:if mcp
		SuggestedMCP: []string{"fleet_overview"},
		// hm:end
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return e.deliverOnce(ctx, ch, env)
}

func (e *Engine) deliverOnce(ctx context.Context, ch model.AlertChannel, env EventEnvelope) error {
	proxyURL, _ := ch.Config["proxy_url"].(string)
	allowPrivate, _ := ch.Config["allow_private_net"].(bool)
	allowHTTP, _ := ch.Config["allow_insecure_http"].(bool)

	switch ch.Kind {
	case "telegram":
		return e.sendTelegram(ctx, ch, env)
	case model.WebhookChannelKind():
		targetURL, _ := ch.Config["url"].(string)
		secret, _ := ch.Config["hmac_secret"].(string)
		if targetURL == "" {
			return fmt.Errorf("missing webhook url")
		}
		if err := ValidateWebhookURL(targetURL, allowHTTP, allowPrivate); err != nil {
			return err
		}
		client := e.httpClientFor(proxyURL, allowPrivate)
		raw, _ := json.Marshal(env)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(raw))
		if err != nil {
			return errors.New(sanitizeError(err, secret))
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-HostMoon-Event", env.Type)
		req.Header.Set("X-HostMoon-Event-ID", env.EventID)
		if secret != "" {
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write(raw)
			req.Header.Set("X-HostMoon-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		}
		resp, err := client.Do(req)
		if err != nil {
			return errors.New(sanitizeError(err, secret))
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("webhook status %d", resp.StatusCode)
		}
		return nil

	default:
		return fmt.Errorf("unsupported channel kind: %s", ch.Kind)
	}
}

// httpClientFor 复用带连接超时的代理 HTTP Client 池并禁用重定向与私网 SSRF（O-07 / O-26）。
func (e *Engine) httpClientFor(proxyURL string, allowPrivate bool) *http.Client {
	key := strings.TrimSpace(proxyURL) + "|" + strconv.FormatBool(allowPrivate)
	e.clientMu.Lock()
	defer e.clientMu.Unlock()
	if c, ok := e.httpClients[key]; ok {
		return c
	}

	dialer := &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   8 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if allowPrivate {
				return dialer.DialContext(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, ipAddr := range ips {
				if isBlockedSSRFIP(ipAddr.IP) {
					return nil, fmt.Errorf("blocked private or loopback destination IP %s", ipAddr.IP.String())
				}
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no IP resolved for %s", host)
			}
			// 直接拨号已校验的安全 IP，阻断 DNS Rebinding
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	}
	if p := strings.TrimSpace(proxyURL); p != "" {
		if pu, err := url.Parse(p); err == nil {
			tr.Proxy = http.ProxyURL(pu)
		}
	}
	c := &http.Client{
		Timeout:   12 * time.Second,
		Transport: tr,
		// O-07：严格禁止自动跟随重定向防 SSRF 绕过
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	e.httpClients[key] = c
	return c
}

// ValidateWebhookURL 校验 Webhook 目标 URL 合法性，默认仅允许 https 并拒绝 loopback/link-local/私网（O-07）。
func ValidateWebhookURL(rawURL string, allowInsecureHTTP, allowPrivate bool) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid webhook url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(allowInsecureHTTP && scheme == "http") {
		return errors.New("webhook url must use https")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("webhook url missing host")
	}
	if !allowPrivate {
		if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".local") {
			return errors.New("webhook url cannot target loopback/local host")
		}
		if ip := net.ParseIP(host); ip != nil && isBlockedSSRFIP(ip) {
			return fmt.Errorf("webhook url cannot target private/loopback IP %s", host)
		}
	}
	return nil
}

func isBlockedSSRFIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	// 100.64.0.0/10 (CGNAT / Tailnet) 默认视为内网
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true
	}
	return false
}

func configString(cfg map[string]any, key string) string {
	if cfg == nil {
		return ""
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case json.Number:
		return strings.TrimSpace(x.String())
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

// sanitizeError 剥离 url.Error 中携带的敏感路径（如 Telegram Bot Token）并替换所有已知密钥（O-05）。
func sanitizeError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	var msg string
	var ue *url.Error
	if errors.As(err, &ue) {
		op := ue.Op
		if op == "" {
			op = "HTTP"
		}
		if ue.Err != nil {
			msg = fmt.Sprintf("%s request failed: %v", op, ue.Err)
		} else {
			msg = fmt.Sprintf("%s request failed", op)
		}
	} else {
		msg = err.Error()
	}
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if s != "" && s != storage.SecretPlaceholder {
			msg = strings.ReplaceAll(msg, s, "[REDACTED]")
		}
	}
	return msg
}

func secretStringsFromChannel(ch model.AlertChannel) []string {
	if ch.Config == nil {
		return nil
	}
	var out []string
	for _, k := range []string{"bot_token", "hmac_secret", "proxy_url"} {
		if v, ok := ch.Config[k].(string); ok && strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

// RuleMatchesHost 判断告警规则的主机/分组/标签/排除列表是否覆盖指定主机。
func RuleMatchesHost(r model.AlertRule, h model.Host) bool {
	return ruleMatchesHost(r, h)
}

func ruleMatchesHost(r model.AlertRule, h model.Host) bool {
	if slices.Contains(r.ExcludeHosts, h.ID) {
		return false
	}
	hasScope := len(r.ScopeHostIDs) > 0 || len(r.ScopeFolderIDs) > 0 || len(r.ScopeTags) > 0
	if !hasScope {
		return true
	}
	if len(r.ScopeHostIDs) > 0 && slices.Contains(r.ScopeHostIDs, h.ID) {
		return true
	}
	if len(r.ScopeFolderIDs) > 0 && h.FolderID != "" && slices.Contains(r.ScopeFolderIDs, h.FolderID) {
		return true
	}
	if len(r.ScopeTags) > 0 {
		for _, tg := range r.ScopeTags {
			if slices.Contains(h.Tags, tg) {
				return true
			}
		}
	}
	return false
}

func incKey(ruleID, hostID, ref string) string {
	return ruleID + "|" + hostID + "|" + ref
}

func escapeHTML(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}
