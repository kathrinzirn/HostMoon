package domain

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"hostmoon/internal/agent/bandwidth"
	"hostmoon/internal/server/agentgw"
	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

const (
	bwMaxRetainedTasks = 64
	bwTaskRetentionTTL = 30 * time.Minute
	bwReadyWaitTimeout = 15 * time.Second
	bwRelayMetricWait  = 2500 * time.Millisecond
	bwCancelGraceWait  = 3 * time.Second
)

var (
	bwUDPWatchInterval   = 1 * time.Second
	bwUDPNoDataTimeout   = 4 * time.Second
	bwUDPNoGrowthTimeout = 3 * time.Second
	bwCancelGraceWaitVar = bwCancelGraceWait
)

// StartBandwidthTestReq 启动双向单线程 Agent TLS / UDP 带宽测量的请求参数。
type StartBandwidthTestReq struct {
	SourceHostID   string                 `json:"source_host_id"`
	TargetHostID   string                 `json:"target_host_id"`
	Protocol       string                 `json:"protocol,omitempty"`    // tcp(默认) | udp
	TargetMbps     int                    `json:"target_mbps,omitempty"` // UDP 目标码率：50 | 100(默认) | 200 | 500 | 1000
	RouteMode      string                 `json:"route_mode"`            // direct | relay
	RelayHostID    string                 `json:"relay_host_id,omitempty"`
	DirectFamily   model.TransferIPFamily `json:"direct_family,omitempty"`
	SegmentAFamily model.TransferIPFamily `json:"segment_a_family,omitempty"`
	SegmentBFamily model.TransferIPFamily `json:"segment_b_family,omitempty"`
	DurationSec    int                    `json:"duration_sec"` // 10 | 30 | 60
}

type bandwidthRoutePlan struct {
	protocol   string // tcp | udp
	targetMbps int
	routeMode  string // direct | relay

	// 直连固定端点与物理拨号角色（拨号方与发数方解耦）
	dialHostID   string
	listenHostID string
	peerAddr     string
	directFamily string

	// 中继固定两端端点与协议族
	relayHostID string
	addrAR      string
	famAR       string
	addrBR      string
	famBR       string
}

type bandwidthTask struct {
	mu                sync.RWMutex
	result            model.BandwidthTestResult
	sealed            bool
	cancelReq         bool
	cancelFn          context.CancelFunc
	onCancelRelay     func(relayHostID, sessionID string)
	activeStreams     []*agentgw.BandwidthStream
	activeSession     string
	activePhase       string
	activeProto       string
	activeRelayHostID string
	fwdLastSeq        uint64
	revLastSeq        uint64
}

func (t *bandwidthTask) snapshot() model.BandwidthTestResult {
	t.mu.RLock()
	defer t.mu.RUnlock()
	cp := t.result
	if t.result.Forward != nil {
		f := cloneDirectionResult(t.result.Forward)
		cp.Forward = &f
	}
	if t.result.Reverse != nil {
		r := cloneDirectionResult(t.result.Reverse)
		cp.Reverse = &r
	}
	if t.result.FinishedAt != nil {
		ft := *t.result.FinishedAt
		cp.FinishedAt = &ft
	}
	return cp
}

func cloneDirectionResult(src *model.BandwidthDirectionResult) model.BandwidthDirectionResult {
	cp := *src
	if src.Retransmits != nil {
		v := *src.Retransmits
		cp.Retransmits = &v
	}
	if src.LossPct != nil {
		v := *src.LossPct
		cp.LossPct = &v
	}
	if src.JitterMs != nil {
		v := *src.JitterMs
		cp.JitterMs = &v
	}
	if len(src.Segments) > 0 {
		cp.Segments = make([]model.BandwidthSegmentTCPStats, len(src.Segments))
		for i, seg := range src.Segments {
			cp.Segments[i] = seg
			if seg.Retransmits != nil {
				v := *seg.Retransmits
				cp.Segments[i].Retransmits = &v
			}
		}
	}
	if len(src.Intervals) > 0 {
		cp.Intervals = make([]model.BandwidthIntervalPoint, len(src.Intervals))
		for i, pt := range src.Intervals {
			cp.Intervals[i] = pt
			if pt.Retransmits != nil {
				v := *pt.Retransmits
				cp.Intervals[i].Retransmits = &v
			}
			if pt.LossPct != nil {
				v := *pt.LossPct
				cp.Intervals[i].LossPct = &v
			}
		}
	}
	return cp
}

func (t *bandwidthTask) setActiveStreams(sessionID, phase, proto, relayHostID string, streams ...*agentgw.BandwidthStream) {
	t.mu.Lock()
	t.activeSession = sessionID
	t.activePhase = phase
	t.activeProto = proto
	t.activeRelayHostID = relayHostID
	t.activeStreams = append([]*agentgw.BandwidthStream(nil), streams...)
	cancelAlready := t.cancelReq
	onCancelRelay := t.onCancelRelay
	testID := t.result.TestID
	t.mu.Unlock()
	if cancelAlready {
		for _, st := range streams {
			if st != nil {
				_ = st.SendCancel(testID, sessionID, phase, proto)
			}
		}
		if relayHostID != "" && onCancelRelay != nil {
			go onCancelRelay(relayHostID, sessionID)
		}
	}
}

func (t *bandwidthTask) clearActiveStreams() {
	t.mu.Lock()
	t.activeStreams = nil
	t.activeSession = ""
	t.activePhase = ""
	t.activeProto = ""
	t.activeRelayHostID = ""
	t.mu.Unlock()
}

func (t *bandwidthTask) requestCancel() {
	t.mu.Lock()
	if t.sealed {
		t.mu.Unlock()
		return
	}
	t.cancelReq = true
	cancelFn := t.cancelFn
	onCancelRelay := t.onCancelRelay
	streams := append([]*agentgw.BandwidthStream(nil), t.activeStreams...)
	testID := t.result.TestID
	sid := t.activeSession
	phase := t.activePhase
	proto := t.activeProto
	relayID := t.activeRelayHostID
	t.mu.Unlock()

	for _, st := range streams {
		if st != nil {
			_ = st.SendCancel(testID, sid, phase, proto)
		}
	}
	if relayID != "" && sid != "" && onCancelRelay != nil {
		go onCancelRelay(relayID, sid)
	}
	if cancelFn != nil {
		cancelFn()
	}
}

func (t *bandwidthTask) isCancelRequested() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.cancelReq
}

// sealCompletedIfNotCancelled 在同一把锁内决定终态：若已收到取消请求则封口为 cancelled，消除最后一毫秒竞态。
func (t *bandwidthTask) sealCompletedIfNotCancelled() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sealed {
		return
	}
	if t.cancelReq {
		t.sealLocked("cancelled", "测速已取消")
		return
	}
	t.sealLocked("completed", "")
}

// seal 仅允许任务状态向终态转换一次，防止迟到进度或终态帧覆盖已取消结果。
func (t *bandwidthTask) seal(status, errMsg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sealed {
		return
	}
	t.sealLocked(status, errMsg)
}

func (t *bandwidthTask) sealLocked(status, errMsg string) {
	t.sealed = true
	now := time.Now().UTC()
	t.result.Status = status
	t.result.CurrentPhase = "done"
	t.result.FinishedAt = &now
	if errMsg != "" {
		t.result.Error = errMsg
	}
	if t.result.Forward != nil && (t.result.Forward.Status == "running" || t.result.Forward.Status == "pending") {
		if status == "cancelled" {
			t.result.Forward.Status = "cancelled"
		} else {
			t.result.Forward.Status = "failed"
		}
	}
	if t.result.Reverse != nil && (t.result.Reverse.Status == "running" || t.result.Reverse.Status == "pending") {
		if status == "cancelled" {
			t.result.Reverse.Status = "cancelled"
		} else {
			t.result.Reverse.Status = "failed"
		}
	}
	t.recomputeTotalsLocked()
}

func (t *bandwidthTask) recomputeTotalsLocked() {
	var totalBytes, relayBytes int64
	isUDP := t.result.Protocol == "udp"
	dirTotal := func(d *model.BandwidthDirectionResult) int64 {
		if d == nil {
			return 0
		}
		if isUDP && d.SentBytes > d.Bytes {
			return d.SentBytes
		}
		return d.Bytes
	}
	if t.result.Forward != nil {
		totalBytes += dirTotal(t.result.Forward)
		for _, seg := range t.result.Forward.Segments {
			relayBytes += seg.BytesSent
		}
	}
	if t.result.Reverse != nil {
		totalBytes += dirTotal(t.result.Reverse)
		for _, seg := range t.result.Reverse.Segments {
			relayBytes += seg.BytesSent
		}
	}
	t.result.TotalBytes = totalBytes
	t.result.RelayBytes = relayBytes
}

type busyHostLease struct {
	testID    string
	hardUntil time.Time
}

type bandwidthManager struct {
	mu        sync.Mutex
	tasks     map[string]*bandwidthTask
	busyHosts map[string]busyHostLease // hostID -> lease（未收到退出确认的节点保留占用至硬租约到期）
}

func (s *Service) getBandwidthManager() *bandwidthManager {
	s.bwMgrOnce.Do(func() {
		s.bwMgr = &bandwidthManager{
			tasks:     make(map[string]*bandwidthTask),
			busyHosts: make(map[string]busyHostLease),
		}
	})
	return s.bwMgr
}

func (m *bandwidthManager) evictLocked(now time.Time) {
	for id, t := range m.tasks {
		t.mu.RLock()
		sealed := t.sealed
		fin := t.result.FinishedAt
		t.mu.RUnlock()
		if sealed && fin != nil && now.Sub(*fin) > bwTaskRetentionTTL {
			delete(m.tasks, id)
		}
	}
	for len(m.tasks) >= bwMaxRetainedTasks {
		var oldestID string
		var oldestTime time.Time
		for id, t := range m.tasks {
			t.mu.RLock()
			sealed := t.sealed
			st := t.result.StartedAt
			t.mu.RUnlock()
			if !sealed {
				continue
			}
			if oldestID == "" || st.Before(oldestTime) {
				oldestID = id
				oldestTime = st
			}
		}
		if oldestID == "" {
			break
		}
		delete(m.tasks, oldestID)
	}
}

func bwBudgetForDuration(durSec int) int64 {
	switch durSec {
	case 30:
		return 12 * 1024 * 1024 * 1024 // 12 GiB / 方向
	case 60:
		return 24 * 1024 * 1024 * 1024 // 24 GiB / 方向
	default:
		return 4 * 1024 * 1024 * 1024 // 4 GiB / 方向
	}
}

// StartBandwidthTest 启动一次异步双向单线程 Agent TLS 带宽测量，原子占用参与节点并立即返回任务快照。
func (s *Service) StartBandwidthTest(ctx context.Context, caller Caller, req StartBandwidthTestReq) (*model.BandwidthTestResult, error) {
	if !caller.CanOps() {
		return nil, fmt.Errorf("%w: 带宽测量需要 ops_standard 及以上权限", ErrForbidden)
	}
	if s.GW == nil {
		return nil, errors.New("agent gateway unavailable")
	}

	srcID := strings.TrimSpace(req.SourceHostID)
	dstID := strings.TrimSpace(req.TargetHostID)
	if srcID == "" || dstID == "" || srcID == dstID {
		return nil, errors.New("请选择两个不同的已纳管节点")
	}
	srcHost, err := s.Meta.GetHost(srcID)
	if err != nil {
		return nil, errors.New("源节点不存在或非已纳管节点")
	}
	dstHost, err := s.Meta.GetHost(dstID)
	if err != nil {
		return nil, errors.New("目标节点不存在或非已纳管节点")
	}
	if !caller.CanAccessHost(*srcHost) || !caller.CanAccessHost(*dstHost) {
		return nil, fmt.Errorf("%w: 无权访问源节点或目标节点", ErrForbidden)
	}

	durSec := req.DurationSec
	if durSec == 0 {
		durSec = 10
	}
	if durSec != 10 && durSec != 30 && durSec != 60 {
		return nil, errors.New("测量时长仅支持 10s / 30s / 60s")
	}

	proto := strings.ToLower(strings.TrimSpace(req.Protocol))
	if proto == "" {
		proto = "tcp"
	}
	if proto != "tcp" && proto != "udp" {
		return nil, fmt.Errorf("不支持的测速协议: %q（仅支持 tcp / udp）", req.Protocol)
	}
	targetMbps := 0
	if proto == "udp" {
		targetMbps = req.TargetMbps
		if targetMbps == 0 {
			targetMbps = 100
		}
		if !bandwidth.ValidateUDPTargetMbps(targetMbps) {
			return nil, errors.New("UDP 目标码率仅支持 50 / 100 / 200 / 500 / 1000 Mbps")
		}
	}

	routeMode := strings.ToLower(strings.TrimSpace(req.RouteMode))
	relayID := strings.TrimSpace(req.RelayHostID)
	if routeMode == "" {
		if relayID != "" {
			routeMode = "relay"
		} else {
			routeMode = "direct"
		}
	}
	if routeMode != "direct" && routeMode != "relay" {
		return nil, fmt.Errorf("无效的路径模式: %q", req.RouteMode)
	}
	// 首版 UDP 仅支持纳管节点直连，中继模式强制使用 TCP/mTLS
	if proto == "udp" && routeMode == "relay" {
		return nil, errors.New("UDP 带宽测速仅支持直连模式，中继路径请使用 TCP")
	}

	segAPolicy := req.SegmentAFamily
	segBPolicy := req.SegmentBFamily
	var relayHost *model.Host
	if routeMode == "relay" {
		// 若未显式指定中继节点，自动读取该节点对当前已生效的全局中继规则
		if relayID == "" {
			rule, ok := s.Meta.FindRelayRouteRule(srcHost.ID, dstHost.ID)
			if !ok || rule == nil || rule.RelayHostID == "" {
				return nil, errors.New("未指定中继节点，且该链路尚未配置全局中继")
			}
			relayID = rule.RelayHostID
			if segAPolicy == "" {
				segAPolicy = rule.FamilyForHost(srcHost.ID)
			}
			if segBPolicy == "" {
				segBPolicy = rule.FamilyForHost(dstHost.ID)
			}
		}
		if relayID == srcHost.ID || relayID == dstHost.ID {
			return nil, errors.New("中继节点不能与源节点或目标节点相同")
		}
		rh, rerr := s.Meta.GetHost(relayID)
		if rerr != nil {
			return nil, errors.New("中继节点不存在")
		}
		if !caller.CanAccessHost(*rh) {
			return nil, fmt.Errorf("%w: 无权访问中继节点", ErrForbidden)
		}
		if !rh.Inbound.Enabled || !rh.Inbound.RelayCapable {
			return nil, fmt.Errorf("中继节点 %s 未开启入站中继转发能力", rh.Name)
		}
		relayHost = rh
	}

	// 在线状态与内置带宽能力前置校验（旧 Agent 明确提示升级）
	if !s.GW.IsOnline(srcHost.ID) {
		return nil, fmt.Errorf("节点 %s 当前离线", srcHost.Name)
	}
	if !s.GW.IsOnline(dstHost.ID) {
		return nil, fmt.Errorf("节点 %s 当前离线", dstHost.Name)
	}
	if !srcHost.Capabilities.BandwidthOK {
		return nil, fmt.Errorf("节点 %s 的 Agent 暂不支持内置带宽测速，请先升级 Agent", srcHost.Name)
	}
	if !dstHost.Capabilities.BandwidthOK {
		return nil, fmt.Errorf("节点 %s 的 Agent 暂不支持内置带宽测速，请先升级 Agent", dstHost.Name)
	}
	if proto == "udp" {
		if !srcHost.Capabilities.BandwidthUDPOK {
			return nil, fmt.Errorf("节点 %s 的 Agent 暂不支持直连 UDP 带宽测速，请先升级 Agent", srcHost.Name)
		}
		if !dstHost.Capabilities.BandwidthUDPOK {
			return nil, fmt.Errorf("节点 %s 的 Agent 暂不支持直连 UDP 带宽测速，请先升级 Agent", dstHost.Name)
		}
	}
	if relayHost != nil {
		if !s.GW.IsOnline(relayHost.ID) {
			return nil, fmt.Errorf("中继节点 %s 当前离线", relayHost.Name)
		}
		if !relayHost.Capabilities.BandwidthOK {
			return nil, fmt.Errorf("中继节点 %s 的 Agent 暂不支持带宽测速中继转发，请先升级 Agent", relayHost.Name)
		}
	}

	// 启动前固定路由、物理拨号方和实际地址族（确保正反向一致，双 NAT 选直连直接报错绝不静默改走中继）
	plan, err := s.planBandwidthRoute(ctx, srcHost, dstHost, relayHost, routeMode, req.DirectFamily, segAPolicy, segBPolicy)
	if err != nil {
		return nil, err
	}
	plan.protocol = proto
	plan.targetMbps = targetMbps

	// 原子占用 A、B（及可选 R），冲突返回 ErrConflict (HTTP 409)
	mgr := s.getBandwidthManager()
	now := time.Now().UTC()
	testID := randomHexID("bw")

	participating := []struct {
		id   string
		name string
	}{
		{srcHost.ID, srcHost.Name},
		{dstHost.ID, dstHost.Name},
	}
	if relayHost != nil {
		participating = append(participating, struct {
			id   string
			name string
		}{relayHost.ID, relayHost.Name})
	}

	taskCtx, taskCancel := context.WithTimeout(context.Background(), time.Duration(durSec*2)*time.Second+200*time.Second)

	res := model.BandwidthTestResult{
		TestID:         testID,
		SourceHostID:   srcHost.ID,
		SourceHostName: srcHost.Name,
		TargetHostID:   dstHost.ID,
		TargetHostName: dstHost.Name,
		Protocol:       proto,
		TargetMbps:     targetMbps,
		RouteMode:      plan.routeMode,
		DirectFamily:   plan.directFamily,
		SegmentAFamily: plan.famAR,
		SegmentBFamily: plan.famBR,
		DurationSec:    durSec,
		Status:         "running",
		CurrentPhase:   "forward",
		StartedAt:      now,
		Forward: &model.BandwidthDirectionResult{
			Direction:      "forward",
			SenderHostID:   srcHost.ID,
			SenderName:     srcHost.Name,
			ReceiverHostID: dstHost.ID,
			ReceiverName:   dstHost.Name,
			Status:         "pending",
		},
		Reverse: &model.BandwidthDirectionResult{
			Direction:      "reverse",
			SenderHostID:   dstHost.ID,
			SenderName:     dstHost.Name,
			ReceiverHostID: srcHost.ID,
			ReceiverName:   srcHost.Name,
			Status:         "pending",
		},
	}
	if relayHost != nil {
		res.RelayHostID = relayHost.ID
		res.RelayHostName = relayHost.Name
		res.RelayIATA = relayHost.IATA
	}

	task := &bandwidthTask{
		result:   res,
		cancelFn: taskCancel,
		onCancelRelay: func(relayHostID, sessionID string) {
			if s.GW != nil {
				s.GW.CancelPendingRelay(relayHostID, sessionID)
			}
		},
	}

	taskHardLease := now.Add(time.Duration(durSec*2)*time.Second + 200*time.Second)

	mgr.mu.Lock()
	mgr.evictLocked(now)
	for hid, lease := range mgr.busyHosts {
		if !lease.hardUntil.IsZero() && now.After(lease.hardUntil) {
			delete(mgr.busyHosts, hid)
		}
	}
	for _, p := range participating {
		if lease, busy := mgr.busyHosts[p.id]; busy {
			mgr.mu.Unlock()
			taskCancel()
			return nil, fmt.Errorf("%w: 节点 %s 正在执行带宽测速（%s），请稍后再试", ErrConflict, p.name, lease.testID)
		}
	}
	for _, p := range participating {
		mgr.busyHosts[p.id] = busyHostLease{testID: testID, hardUntil: taskHardLease}
	}
	mgr.tasks[testID] = task
	mgr.mu.Unlock()

	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "network.bandwidth.start",
		fmt.Sprintf("%s->%s", srcHost.ID, dstHost.ID),
		fmt.Sprintf("test_id=%s proto=%s target_mbps=%d mode=%s relay=%s dur=%ds", testID, proto, targetMbps, plan.routeMode, plan.relayHostID, durSec),
		"started")

	go s.runBandwidthTask(taskCtx, task, srcHost, dstHost, relayHost, plan, durSec, func(unconfirmed map[string]time.Time) {
		mgr.mu.Lock()
		for _, p := range participating {
			cur, ok := mgr.busyHosts[p.id]
			if !ok || cur.testID != testID {
				continue
			}
			if until, keep := unconfirmed[p.id]; keep && until.After(time.Now().UTC()) {
				// 未收到停止确认的节点保留占用至 Agent 硬租约届满，避免下一单与上一单尾流重叠（Astra P0-2）
				mgr.busyHosts[p.id] = busyHostLease{testID: testID, hardUntil: until}
			} else {
				delete(mgr.busyHosts, p.id)
			}
		}
		mgr.mu.Unlock()
		taskCancel()
	})

	snap := task.snapshot()
	return &snap, nil
}

// GetBandwidthTest 查询带宽测量任务进度与结果，严格校验 ops_standard 权限及 A/B/R 主机访问范围。
func (s *Service) GetBandwidthTest(caller Caller, testID string) (*model.BandwidthTestResult, error) {
	if !caller.CanOps() {
		return nil, fmt.Errorf("%w: 查询带宽测速需要 ops_standard 及以上权限", ErrForbidden)
	}
	task, err := s.lookupAuthorizedBandwidthTask(caller, testID)
	if err != nil {
		return nil, err
	}
	snap := task.snapshot()
	return &snap, nil
}

// CancelBandwidthTest 取消正在运行的带宽测量任务，严格校验 ops_standard 权限及 A/B/R 主机访问范围。
func (s *Service) CancelBandwidthTest(caller Caller, testID string) (*model.BandwidthTestResult, error) {
	if !caller.CanOps() {
		return nil, fmt.Errorf("%w: 取消带宽测速需要 ops_standard 及以上权限", ErrForbidden)
	}
	task, err := s.lookupAuthorizedBandwidthTask(caller, testID)
	if err != nil {
		return nil, err
	}
	task.requestCancel()
	snap := task.snapshot()
	return &snap, nil
}

func (s *Service) lookupAuthorizedBandwidthTask(caller Caller, testID string) (*bandwidthTask, error) {
	testID = strings.TrimSpace(testID)
	if testID == "" {
		return nil, fmt.Errorf("%w: invalid test_id", ErrNotFound)
	}
	mgr := s.getBandwidthManager()
	mgr.mu.Lock()
	task := mgr.tasks[testID]
	mgr.mu.Unlock()
	if task == nil {
		return nil, fmt.Errorf("%w: 带宽测速任务不存在或已过期", ErrNotFound)
	}
	snap := task.snapshot()
	for _, hid := range []string{snap.SourceHostID, snap.TargetHostID, snap.RelayHostID} {
		if hid == "" {
			continue
		}
		h, err := s.Meta.GetHost(hid)
		if err != nil || !caller.CanAccessHost(*h) {
			return nil, fmt.Errorf("%w: 无权访问该测速任务关联节点", ErrForbidden)
		}
	}
	return task, nil
}

const maxDirectEndpointRank = 5

// directEndpointRank 评估直连入站端点的可达优先级，供双向对称链路（带宽测速、直连 mTLS 诊断）
// 在两端均开启 Inbound.Enabled 时优先选择显式宣告的公网入站端作为监听方，避免外网节点误拨家宽内网私网地址。
// 同级时调用方保持默认正向（src -> dst）。
func directEndpointRank(listenHost *model.Host, addr, source string) int {
	hasExplicitAdv := listenHost != nil && strings.TrimSpace(listenHost.Inbound.AdvertiseHost) != ""
	ip, ok := parseAddrClean(addr)
	if !ok {
		// 非 IP 字面量（仅无调度器单测或回退域名）
		if hasExplicitAdv {
			return maxDirectEndpointRank
		}
		return 4
	}
	if isPublicIPv4(ip) || isPublicIPv6(ip) {
		if source == "nic" {
			return 3
		}
		if hasExplicitAdv {
			return maxDirectEndpointRank
		}
		return 4
	}
	if ip.IsLoopback() {
		return 0
	}
	// 私网 / CGNAT / ULA 等内网地址
	if hasExplicitAdv {
		return 2
	}
	return 1
}

func (s *Service) planBandwidthRoute(
	ctx context.Context,
	srcHost, dstHost, relayHost *model.Host,
	routeMode string,
	directPolicy, segAPolicy, segBPolicy model.TransferIPFamily,
) (bandwidthRoutePlan, error) {
	if directPolicy == "" {
		directPolicy = model.TransferIPAuto
	}
	if segAPolicy == "" {
		segAPolicy = model.TransferIPAuto
	}
	if segBPolicy == "" {
		segBPolicy = model.TransferIPAuto
	}

	if routeMode == "direct" {
		if !dstHost.Inbound.Enabled && !srcHost.Inbound.Enabled {
			return bandwidthRoutePlan{}, errors.New("两端均未开启入站，直连不可用")
		}
		type directCandidate struct {
			dialHost   *model.Host
			listenHost *model.Host
			addr       string
			family     string
			rank       int
			err        error
		}
		tryDir := func(dialH, listenH *model.Host) directCandidate {
			addr, fam, src, err := s.selectFixedEndpoint(ctx, dialH, listenH, directPolicy)
			if err != nil {
				return directCandidate{dialHost: dialH, listenHost: listenH, err: err}
			}
			return directCandidate{
				dialHost:   dialH,
				listenHost: listenH,
				addr:       addr,
				family:     fam,
				rank:       directEndpointRank(listenH, addr, src),
			}
		}

		// 带宽测速底层已将物理拨号方（dial/listen）与数据发送方（sender/receiver）彻底解耦：
		// 当两端均开启入站时，若默认正向（src -> dst）解析失败或仅命中内网/非显式宣告端点，
		// 自动评估反向（dst -> src）并择优，解决公网节点测速家宽 NAT/防火墙后节点时误选私网或 IPv6 报错的问题。
		var chosen directCandidate
		switch {
		case dstHost.Inbound.Enabled && srcHost.Inbound.Enabled:
			fwd := tryDir(srcHost, dstHost)
			if fwd.err == nil && fwd.rank >= maxDirectEndpointRank {
				chosen = fwd
			} else {
				rev := tryDir(dstHost, srcHost)
				switch {
				case fwd.err == nil && rev.err == nil:
					if rev.rank > fwd.rank {
						chosen = rev
					} else {
						chosen = fwd
					}
				case fwd.err == nil:
					chosen = fwd
				case rev.err == nil:
					chosen = rev
				default:
					return bandwidthRoutePlan{}, fmt.Errorf("直连链路解析失败: %w（反向尝试亦失败: %v）", fwd.err, rev.err)
				}
			}
		case dstHost.Inbound.Enabled:
			chosen = tryDir(srcHost, dstHost)
			if chosen.err != nil {
				return bandwidthRoutePlan{}, fmt.Errorf("直连链路解析失败: %w", chosen.err)
			}
		default:
			chosen = tryDir(dstHost, srcHost)
			if chosen.err != nil {
				return bandwidthRoutePlan{}, fmt.Errorf("直连链路解析失败: %w", chosen.err)
			}
		}
		return bandwidthRoutePlan{
			routeMode:    "direct",
			dialHostID:   chosen.dialHost.ID,
			listenHostID: chosen.listenHost.ID,
			peerAddr:     chosen.addr,
			directFamily: chosen.family,
		}, nil
	}

	// 中继模式：固定 A->R 和 B->R 两段端点和协议族
	addrAR, famAR, _, err := s.selectFixedEndpoint(ctx, srcHost, relayHost, segAPolicy)
	if err != nil {
		return bandwidthRoutePlan{}, fmt.Errorf("中继第一段（%s -> %s）链路解析失败: %w", srcHost.Name, relayHost.Name, err)
	}
	addrBR, famBR, _, err := s.selectFixedEndpoint(ctx, dstHost, relayHost, segBPolicy)
	if err != nil {
		return bandwidthRoutePlan{}, fmt.Errorf("中继第二段（%s -> %s）链路解析失败: %w", dstHost.Name, relayHost.Name, err)
	}
	return bandwidthRoutePlan{
		routeMode:   "relay",
		relayHostID: relayHost.ID,
		addrAR:      addrAR,
		famAR:       famAR,
		addrBR:      addrBR,
		famBR:       famBR,
	}, nil
}

func (s *Service) selectFixedEndpoint(ctx context.Context, dialHost, listenHost *model.Host, policy model.TransferIPFamily) (string, string, string, error) {
	if s.Sched != nil {
		dec, err := s.Sched.SelectTransferLink(ctx, *dialHost, *listenHost, policy)
		if err != nil {
			return "", "", "", err
		}
		if dec.Family != model.TransferIPv4 && dec.Family != model.TransferIPv6 {
			return "", "", "", fmt.Errorf("无法解析 %s 的可用 IPv4/IPv6 地址，请检查节点入站配置", dec.Addr)
		}
		return dec.Addr, string(dec.Family), dec.Source, nil
	}
	// 无调度器时直接取入站广告地址或节点地址
	advHost := strings.TrimSpace(listenHost.Inbound.AdvertiseHost)
	source := "advertise"
	if advHost == "" {
		advHost = strings.TrimSpace(listenHost.Address)
		source = ""
	}
	port := listenHost.Inbound.AdvertisePort
	if port <= 0 {
		port = listenHost.Inbound.ListenPort
	}
	if advHost == "" || port <= 0 {
		return "", "", "", errors.New("目标节点缺少可用入站地址与端口")
	}
	fam := "ipv4"
	if policy == model.TransferIPv6 {
		fam = "ipv6"
	} else if ip := net.ParseIP(advHost); ip != nil && ip.To4() == nil {
		fam = "ipv6"
	}
	return net.JoinHostPort(advHost, fmt.Sprint(port)), fam, source, nil
}

func validateBWCtrlFrame(msg protocol.BandwidthCtrlMsg, testID, sessionID, phase, expectedProto string) error {
	if msg.TestID != testID || msg.SessionID != sessionID || msg.Phase != phase {
		return fmt.Errorf("测速控制帧身份不匹配 (got test=%q sess=%q phase=%q)", msg.TestID, msg.SessionID, msg.Phase)
	}
	if expectedProto == "udp" {
		if msg.Protocol != "udp" {
			return fmt.Errorf("节点返回协议不匹配: 期望 udp，实际 %q（请确认节点 Agent 已升级）", msg.Protocol)
		}
	} else if msg.Protocol != "" && msg.Protocol != "tcp" {
		return fmt.Errorf("节点返回协议不匹配: 期望 tcp，实际 %q", msg.Protocol)
	}
	return nil
}

func (s *Service) runBandwidthTask(
	ctx context.Context,
	task *bandwidthTask,
	srcHost, dstHost, relayHost *model.Host,
	plan bandwidthRoutePlan,
	durSec int,
	release func(unconfirmed map[string]time.Time),
) {
	unconfirmed := make(map[string]time.Time)
	defer func() {
		release(unconfirmed)
	}()

	maxBytes := bwBudgetForDuration(durSec)

	// Phase 1: 去程 forward (Source -> Target)
	if err := s.runBandwidthPhase(ctx, task, "forward", srcHost, dstHost, relayHost, plan, durSec, maxBytes, unconfirmed); err != nil {
		if task.isCancelRequested() || errors.Is(ctx.Err(), context.Canceled) {
			task.seal("cancelled", "测速已取消")
		} else {
			task.seal("failed", err.Error())
		}
		return
	}
	if task.isCancelRequested() || ctx.Err() != nil {
		task.seal("cancelled", "测速已取消")
		return
	}

	// Phase 2: 回程 reverse (Target -> Source)，使用全新连接与独立 session_id
	if err := s.runBandwidthPhase(ctx, task, "reverse", dstHost, srcHost, relayHost, plan, durSec, maxBytes, unconfirmed); err != nil {
		if task.isCancelRequested() || errors.Is(ctx.Err(), context.Canceled) {
			task.seal("cancelled", "测速已取消")
		} else {
			task.seal("failed", err.Error())
		}
		return
	}
	// 在同一把锁内原子决定终态，杜绝最后一毫秒取消被覆盖为 completed
	task.sealCompletedIfNotCancelled()
}

func (s *Service) runBandwidthPhase(
	ctx context.Context,
	task *bandwidthTask,
	phase string,
	sender, receiver, relayHost *model.Host,
	plan bandwidthRoutePlan,
	durSec int,
	maxBytes int64,
	unconfirmed map[string]time.Time,
) error {
	sessionID := fmt.Sprintf("%s_%s", task.result.TestID, phase)
	phaseTimeoutDur := time.Duration(durSec)*time.Second + 75*time.Second
	// Agent 收到 Prepare 后硬超时为 durSec+70s，控制面预留传输/就绪缓冲，硬租约按 durSec+95s 覆盖最晚结束时刻（Astra P0-2）
	agentLeaseDur := time.Duration(durSec)*time.Second + 95*time.Second
	agentHardLease := time.Now().UTC().Add(agentLeaseDur)
	phaseCtx, phaseCancel := context.WithTimeout(ctx, phaseTimeoutDur)
	defer phaseCancel()

	// 登记某参与端占用（仅当未来收到该端匹配身份的合法 final 帧才允许提前释放，Astra P0-2）
	markUnconfirmed := func(hostID string, until time.Time) {
		if hostID == "" {
			return
		}
		if prev, ok := unconfirmed[hostID]; !ok || until.After(prev) {
			unconfirmed[hostID] = until
		}
	}
	confirmStopped := func(hostID string) {
		if hostID != "" {
			delete(unconfirmed, hostID)
		}
	}

	task.mu.Lock()
	if !task.sealed {
		task.result.CurrentPhase = phase
		task.result.CurrentSecond = 0
		dir := task.result.Forward
		if phase == "reverse" {
			dir = task.result.Reverse
		}
		if dir != nil {
			dir.Status = "running"
		}
	}
	task.mu.Unlock()

	var (
		senderStream   *agentgw.BandwidthStream
		receiverStream *agentgw.BandwidthStream
		relayMetricsCh <-chan protocol.RelayBWMetricsMsg
		relayCleanup   func()
	)

	defer func() {
		task.clearActiveStreams()
		if senderStream != nil {
			_ = senderStream.Close()
		}
		if receiverStream != nil {
			_ = receiverStream.Close()
		}
		if relayCleanup != nil {
			relayCleanup()
		}
	}()

	if plan.routeMode == "direct" {
		// 拨号方与发送方解耦：先打开监听方并等待显式 ready 握手，再启动拨号方
		listenDataRole := "receiver"
		dialDataRole := "sender"
		listenHost, dialHost := receiver, sender
		if plan.listenHostID == sender.ID {
			listenDataRole = "sender"
			dialDataRole = "receiver"
			listenHost, dialHost = sender, receiver
		}

		var udpKeyB64 string
		if plan.protocol == "udp" {
			var rawKey [32]byte
			if _, kerr := rand.Read(rawKey[:]); kerr != nil {
				return fmt.Errorf("生成 UDP 会话密钥失败: %w", kerr)
			}
			udpKeyB64 = base64.StdEncoding.EncodeToString(rawKey[:])
		}

		// Prepare 可能送达监听端前即登记硬租约，仅收到其匹配 final 时清除（Astra P0-2）
		markUnconfirmed(listenHost.ID, agentHardLease)
		listenStream, lerr := s.GW.OpenBandwidthStream(phaseCtx, listenHost.ID, protocol.BandwidthCtrlMsg{
			Kind:        "prepare",
			TestID:      task.result.TestID,
			SessionID:   sessionID,
			Phase:       phase,
			Protocol:    plan.protocol,
			Role:        "listen",
			DataRole:    listenDataRole,
			PeerHostID:  dialHost.ID,
			Family:      plan.directFamily,
			UDPKeyB64:   udpKeyB64,
			TargetMbps:  plan.targetMbps,
			DurationSec: durSec,
			MaxBytes:    maxBytes,
		})
		if lerr != nil {
			return fmt.Errorf("连接监听节点 %s 失败: %w", listenHost.Name, lerr)
		}
		task.setActiveStreams(sessionID, phase, plan.protocol, "", listenStream)

		// 等待监听方显式 ready 并严格核验帧身份与协议（Astra P0-5）
		readyCtx, readyCancel := context.WithTimeout(phaseCtx, bwReadyWaitTimeout)
		readyMsg, rerr := listenStream.Recv(readyCtx)
		readyCancel()
		if rerr != nil {
			_ = listenStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
			_ = listenStream.Close()
			return fmt.Errorf("等待监听节点 %s 就绪失败: %w", listenHost.Name, rerr)
		}
		if verr := validateBWCtrlFrame(readyMsg, task.result.TestID, sessionID, phase, plan.protocol); verr != nil {
			_ = listenStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
			_ = listenStream.Close()
			return fmt.Errorf("监听节点 %s: %w", listenHost.Name, verr)
		}
		if readyMsg.Kind == "final" && readyMsg.Error != "" {
			// 监听方已明确返回匹配身份的 final 终态，安全释放其硬租约
			confirmStopped(listenHost.ID)
			_ = listenStream.Close()
			return errors.New(readyMsg.Error)
		}
		if readyMsg.Kind != "ready" {
			_ = listenStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
			_ = listenStream.Close()
			return fmt.Errorf("监听节点 %s 返回异常状态: %s", listenHost.Name, readyMsg.Kind)
		}

		markUnconfirmed(dialHost.ID, agentHardLease)
		dialStream, derr := s.GW.OpenBandwidthStream(phaseCtx, dialHost.ID, protocol.BandwidthCtrlMsg{
			Kind:        "prepare",
			TestID:      task.result.TestID,
			SessionID:   sessionID,
			Phase:       phase,
			Protocol:    plan.protocol,
			Role:        "dial",
			DataRole:    dialDataRole,
			PeerHostID:  listenHost.ID,
			PeerAddr:    plan.peerAddr,
			Family:      plan.directFamily,
			UDPKeyB64:   udpKeyB64,
			TargetMbps:  plan.targetMbps,
			DurationSec: durSec,
			MaxBytes:    maxBytes,
		})
		if derr != nil {
			_ = listenStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
			_ = listenStream.Close()
			return fmt.Errorf("连接拨号节点 %s 失败: %w", dialHost.Name, derr)
		}

		if listenDataRole == "sender" {
			senderStream, receiverStream = listenStream, dialStream
		} else {
			senderStream, receiverStream = dialStream, listenStream
		}
		task.setActiveStreams(sessionID, phase, plan.protocol, "", senderStream, receiverStream)
	} else {
		// 中继模式：固定 A 为 initiator，B 为 responder（每阶段独立 session_id 与两张 bw_probe 票据）
		relayMetricsCh, relayCleanup = s.GW.RegisterRelayBWMetricsWaiter(sessionID, relayHost.ID)

		relayTicketExp := time.Now().UTC().Add(time.Duration(durSec)*time.Second + 90*time.Second)
		relayHardLease := relayTicketExp.Add(5 * time.Second)
		exp := relayTicketExp.Unix()
		pInit, sigInit, pqSigInit, serr := s.signBandwidthRelayTicket(sessionID, "initiator", task.result.SourceHostID, task.result.TargetHostID, relayHost.ID, maxBytes, exp)
		if serr != nil {
			return fmt.Errorf("签发中继票据失败: %w", serr)
		}
		pResp, sigResp, pqSigResp, serr := s.signBandwidthRelayTicket(sessionID, "responder", task.result.SourceHostID, task.result.TargetHostID, relayHost.ID, maxBytes, exp)
		if serr != nil {
			return fmt.Errorf("签发中继票据失败: %w", serr)
		}

		initDataRole := "sender"
		respDataRole := "receiver"
		if phase == "reverse" {
			initDataRole = "receiver"
			respDataRole = "sender"
		}

		markUnconfirmed(relayHost.ID, relayHardLease)
		markUnconfirmed(task.result.SourceHostID, agentHardLease)
		initStream, ierr := s.GW.OpenBandwidthStream(phaseCtx, task.result.SourceHostID, protocol.BandwidthCtrlMsg{
			Kind:        "prepare",
			TestID:      task.result.TestID,
			SessionID:   sessionID,
			Phase:       phase,
			Protocol:    "tcp",
			Role:        "relay_init",
			DataRole:    initDataRole,
			PeerHostID:  task.result.TargetHostID,
			RelayHostID: relayHost.ID,
			RelayAddr:   plan.addrAR,
			Family:      plan.famAR,
			RelayTicket: &protocol.SignedRelayTicket{Payload: pInit, SigB64: sigInit, PQSigB64: pqSigInit},
			DurationSec: durSec,
			MaxBytes:    maxBytes,
		})
		if ierr != nil {
			s.GW.CancelPendingRelay(relayHost.ID, sessionID)
			return fmt.Errorf("启动节点 %s 中继测速失败: %w", task.result.SourceHostName, ierr)
		}
		markUnconfirmed(task.result.TargetHostID, agentHardLease)
		respStream, rerr := s.GW.OpenBandwidthStream(phaseCtx, task.result.TargetHostID, protocol.BandwidthCtrlMsg{
			Kind:        "prepare",
			TestID:      task.result.TestID,
			SessionID:   sessionID,
			Phase:       phase,
			Protocol:    "tcp",
			Role:        "relay_resp",
			DataRole:    respDataRole,
			PeerHostID:  task.result.SourceHostID,
			RelayHostID: relayHost.ID,
			RelayAddr:   plan.addrBR,
			Family:      plan.famBR,
			RelayTicket: &protocol.SignedRelayTicket{Payload: pResp, SigB64: sigResp, PQSigB64: pqSigResp},
			DurationSec: durSec,
			MaxBytes:    maxBytes,
		})
		if rerr != nil {
			_ = initStream.SendCancel(task.result.TestID, sessionID, phase, "tcp")
			_ = initStream.Close()
			s.GW.CancelPendingRelay(relayHost.ID, sessionID)
			return fmt.Errorf("启动节点 %s 中继测速失败: %w", task.result.TargetHostName, rerr)
		}

		if initDataRole == "sender" {
			senderStream, receiverStream = initStream, respStream
		} else {
			senderStream, receiverStream = respStream, initStream
		}
		task.setActiveStreams(sessionID, phase, "tcp", relayHost.ID, senderStream, receiverStream)
	}

	// 并发消费接收方（progress + final）与发送方（final）：
	// 使用独立的 drainCtx 读取控制流，显式区分 receivedFinal / err / timeout，绝不把缺失 final 的零值当作成功。
	drainCtx, drainCancel := context.WithCancel(context.Background())
	defer drainCancel()

	type endOutcome struct {
		receivedFinal bool // 仅当收到通过身份与协议校验的合法 final 帧才为 true（Astra P0-2）
		msg           protocol.BandwidthCtrlMsg
		err           error
	}
	sendDone := make(chan endOutcome, 1)
	recvDone := make(chan endOutcome, 1)

	// UDP 接收反馈存活与拥塞熔断状态（仅消费通过严格顺序与边界校验的进度采样，Astra P0-3 / P1-5）
	var udpWatchMu sync.Mutex
	udpPhaseStart := time.Now()
	udpLastRecvBytes := int64(0)
	udpLastGrowthAt := udpPhaseStart
	udpSevereLossStreak := 0

	go func() {
		for {
			msg, rerr := senderStream.Recv(drainCtx)
			if rerr != nil {
				sendDone <- endOutcome{err: rerr}
				return
			}
			if verr := validateBWCtrlFrame(msg, task.result.TestID, sessionID, phase, plan.protocol); verr != nil {
				sendDone <- endOutcome{err: verr}
				return
			}
			if msg.Kind == "final" {
				sendDone <- endOutcome{receivedFinal: true, msg: msg}
				return
			}
		}
	}()

	go func() {
		for {
			msg, rerr := receiverStream.Recv(drainCtx)
			if rerr != nil {
				recvDone <- endOutcome{err: rerr}
				return
			}
			if verr := validateBWCtrlFrame(msg, task.result.TestID, sessionID, phase, plan.protocol); verr != nil {
				recvDone <- endOutcome{err: verr}
				return
			}
			switch msg.Kind {
			case "progress":
				accepted, curBytes, isNewSec, lossPct := task.applyReceiverProgress(phase, durSec, msg)
				if accepted && plan.protocol == "udp" {
					now := time.Now()
					udpWatchMu.Lock()
					if curBytes > udpLastRecvBytes {
						udpLastRecvBytes = curBytes
						udpLastGrowthAt = now
					}
					if isNewSec {
						if lossPct != nil && *lossPct >= 95.0 {
							udpSevereLossStreak++
						} else {
							udpSevereLossStreak = 0
						}
					}
					udpWatchMu.Unlock()
				}
			case "final":
				recvDone <- endOutcome{receivedFinal: true, msg: msg}
				return
			}
		}
	}()

	// UDP 模式下每秒检查接收反馈活性与严重拥塞，触发熔断后立刻停发双方（Astra P0-3）
	var udpWatchTick <-chan time.Time
	var udpTicker *time.Ticker
	if plan.protocol == "udp" {
		udpTicker = time.NewTicker(bwUDPWatchInterval)
		defer udpTicker.Stop()
		udpWatchTick = udpTicker.C
	}

	var sendRes, recvRes endOutcome
	var gotSend, gotRecv bool
	var sendDoneAt, recvDoneAt time.Time
	var phaseTimeout bool
	var udpTrippedReason string
	var finishSendErr error
	var firstFailRole string // "sender" | "receiver"，记录首发故障端，避免级联 SendCancel 覆盖真实原因

	awaitGrace := func(waitSend, waitRecv bool) {
		drainTimer := time.NewTimer(bwCancelGraceWaitVar)
		defer drainTimer.Stop()
		for (waitSend && !gotSend) || (waitRecv && !gotRecv) {
			select {
			case sendRes = <-sendDone:
				gotSend = true
				sendDoneAt = time.Now()
			case recvRes = <-recvDone:
				gotRecv = true
				recvDoneAt = time.Now()
			case <-drainTimer.C:
				drainCancel()
				return
			}
		}
	}

	for !(gotSend && gotRecv) {
		select {
		case sendRes = <-sendDone:
			gotSend = true
			sendDoneAt = time.Now()
			if sendRes.err != nil || !sendRes.receivedFinal || sendRes.msg.Error != "" {
				if firstFailRole == "" {
					firstFailRole = "sender"
				}
				if !gotRecv {
					_ = receiverStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
					awaitGrace(false, true)
				}
				goto doneWait
			}
			// UDP 发端正常停发后，经可靠 mTLS 控制流通知收端立刻开启短排空；写错时主动取消收端不静默忽略（Astra P1-6）
			if plan.protocol == "udp" && !gotRecv {
				if ferr := receiverStream.SendFinish(task.result.TestID, sessionID, phase); ferr != nil {
					finishSendErr = fmt.Errorf("通知 UDP 接收端结束失败: %w", ferr)
					_ = receiverStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
					awaitGrace(false, true)
					goto doneWait
				}
			}

		case recvRes = <-recvDone:
			gotRecv = true
			recvDoneAt = time.Now()
			if recvRes.err != nil || !recvRes.receivedFinal || recvRes.msg.Error != "" {
				if firstFailRole == "" {
					firstFailRole = "receiver"
				}
				if !gotSend {
					_ = senderStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
					awaitGrace(true, false)
				}
				goto doneWait
			}
			// 若 UDP 接收端已提前返回终态但发送端仍在运行，立即通知发送端停止防继续空打流（Astra P0-3）
			if plan.protocol == "udp" && !gotSend {
				_ = senderStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
				awaitGrace(true, false)
				goto doneWait
			}

		case now := <-udpWatchTick:
			if gotSend && !gotRecv {
				// 发端已发完且已通知收端排空；若收端长时间未收敛，主动取消收端防挂起
				if now.Sub(sendDoneAt) >= bwUDPNoGrowthTimeout {
					udpTrippedReason = "UDP 接收端排空结算超时，已自动停止"
					_ = receiverStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
					awaitGrace(false, true)
					goto doneWait
				}
				continue
			}
			if gotRecv && !gotSend {
				if now.Sub(recvDoneAt) >= bwUDPNoGrowthTimeout {
					udpTrippedReason = "UDP 发送端未确认停止，已强制中止"
					_ = senderStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
					awaitGrace(true, false)
					goto doneWait
				}
				continue
			}
			udpWatchMu.Lock()
			bytesSoFar := udpLastRecvBytes
			sinceStart := now.Sub(udpPhaseStart)
			sinceGrowth := now.Sub(udpLastGrowthAt)
			lossStreak := udpSevereLossStreak
			udpWatchMu.Unlock()

			switch {
			case sinceStart >= bwUDPNoDataTimeout && bytesSoFar == 0:
				udpTrippedReason = "UDP 接收端连续 4 秒未收到有效数据，已自动停止"
			case bytesSoFar > 0 && sinceGrowth >= bwUDPNoGrowthTimeout:
				udpTrippedReason = "UDP 接收端连续 3 秒无有效数据增长（链路可能中断），已自动停止"
			case lossStreak >= 3:
				udpTrippedReason = "UDP 持续严重丢包（≥95%），已自动熔断停止"
			}
			if udpTrippedReason != "" {
				_ = senderStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
				_ = receiverStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
				awaitGrace(true, true)
				goto doneWait
			}

		case <-phaseCtx.Done():
			phaseTimeout = !task.isCancelRequested()
			_ = senderStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
			_ = receiverStream.SendCancel(task.result.TestID, sessionID, phase, plan.protocol)
			awaitGrace(true, true)
			goto doneWait
		}
	}
doneWait:
	drainCancel()

	// 严格按是否收到匹配身份的合法 final 帧来决定提前释放，否则保留逐端最晚硬租约（Astra P0-2）
	if gotSend && sendRes.receivedFinal {
		confirmStopped(sender.ID)
	}
	if gotRecv && recvRes.receivedFinal {
		confirmStopped(receiver.ID)
	}
	if relayHost != nil {
		if gotSend && sendRes.receivedFinal && gotRecv && recvRes.receivedFinal {
			confirmStopped(relayHost.ID)
		} else {
			s.GW.CancelPendingRelay(relayHost.ID, sessionID)
		}
	}

	// 即使阶段熔断、取消或报错，若两端已带回实际收发计数，先合并保留真实流量消耗再返回（Astra P1-6）
	task.mergePartialTraffic(phase, sendRes.receivedFinal, sendRes.msg, recvRes.receivedFinal, recvRes.msg)

	if task.isCancelRequested() {
		return context.Canceled
	}
	if finishSendErr != nil {
		log.Printf("[bandwidth] test=%s phase=%s finish_send_err=%v", task.result.TestID, phase, finishSendErr)
		return finishSendErr
	}
	if udpTrippedReason != "" {
		log.Printf("[bandwidth] test=%s phase=%s udp_tripped=%s", task.result.TestID, phase, udpTrippedReason)
		return errors.New(udpTrippedReason)
	}
	if phaseTimeout {
		log.Printf("[bandwidth] test=%s phase=%s phase_timeout", task.result.TestID, phase)
		return errors.New("带宽测速阶段超时未完成")
	}

	// 低速高缓冲跨洋 TCP 链路兜底：若发端已完整跑满 durSec 并采回 TCP_INFO，仅在末尾等待排空 ACK 时超时，
	// 而接收端已实测 >=70% 测速时长的有效持续吞吐且无非取消类传输故障，则按接收端实测数据优雅收敛，避免误判失败。
	settledAfterDrainTimeout := plan.protocol == "tcp" &&
		firstFailRole == "sender" &&
		gotSend && sendRes.receivedFinal && sendRes.err == nil &&
		isSenderAckDrainTimeout(sendRes.msg.Error) &&
		sendRes.msg.Bytes > 0 && sendRes.msg.DurationMs >= int64(durSec)*1000 &&
		gotRecv && recvRes.receivedFinal && recvRes.err == nil &&
		(recvRes.msg.Error == "" || recvRes.msg.Error == "测速已取消") &&
		recvRes.msg.Bytes > 0 && recvRes.msg.DurationMs >= int64(durSec)*700

	if settledAfterDrainTimeout {
		if recvRes.msg.AvgMbps <= 0 && recvRes.msg.DurationMs > 0 {
			recvRes.msg.AvgMbps = float64(recvRes.msg.Bytes) * 8.0 / (float64(recvRes.msg.DurationMs) / 1000.0) / 1_000_000.0
		}
		if recvRes.msg.PeakMbps < recvRes.msg.AvgMbps {
			recvRes.msg.PeakMbps = recvRes.msg.AvgMbps
		}
		log.Printf("[bandwidth] test=%s phase=%s settled_after_drain_timeout sender_bytes=%d recv_bytes=%d recv_ms=%d avg_mbps=%.2f sender_err=%q",
			task.result.TestID, phase, sendRes.msg.Bytes, recvRes.msg.Bytes, recvRes.msg.DurationMs, recvRes.msg.AvgMbps, sendRes.msg.Error)
	} else {
		resolveRecvErr := func() error {
			if !gotRecv || !recvRes.receivedFinal {
				if recvRes.err != nil {
					return fmt.Errorf("接收端 %s 测速异常: %w", receiver.Name, recvRes.err)
				}
				return fmt.Errorf("接收端 %s 未返回最终结算结果", receiver.Name)
			}
			if recvRes.err != nil {
				return fmt.Errorf("接收端 %s 测速异常: %w", receiver.Name, recvRes.err)
			}
			if recvRes.msg.Error != "" {
				return fmt.Errorf("接收端 %s: %s", receiver.Name, recvRes.msg.Error)
			}
			return nil
		}
		resolveSendErr := func() error {
			if !gotSend || !sendRes.receivedFinal {
				if sendRes.err != nil {
					return fmt.Errorf("发送端 %s 测速异常: %w", sender.Name, sendRes.err)
				}
				return fmt.Errorf("发送端 %s 未返回最终结算结果", sender.Name)
			}
			if sendRes.err != nil {
				return fmt.Errorf("发送端 %s 测速异常: %w", sender.Name, sendRes.err)
			}
			if sendRes.msg.Error != "" {
				return fmt.Errorf("发送端 %s: %s", sender.Name, sendRes.msg.Error)
			}
			return nil
		}

		// 优先返回首发故障方的真实错误，杜绝控制面级联 SendCancel 产生的对端「测速已取消」掩盖真正根因
		var phaseErr error
		if firstFailRole == "sender" {
			if err := resolveSendErr(); err != nil {
				phaseErr = err
			} else {
				phaseErr = resolveRecvErr()
			}
		} else {
			if err := resolveRecvErr(); err != nil {
				phaseErr = err
			} else {
				phaseErr = resolveSendErr()
			}
		}
		if phaseErr != nil {
			log.Printf("[bandwidth] test=%s phase=%s failed first_fail=%s err=%q send_final=%v send_err=%v send_msg_err=%q send_bytes=%d send_ms=%d recv_final=%v recv_err=%v recv_msg_err=%q recv_bytes=%d recv_ms=%d",
				task.result.TestID, phase, firstFailRole, phaseErr.Error(),
				sendRes.receivedFinal, sendRes.err, sendRes.msg.Error, sendRes.msg.Bytes, sendRes.msg.DurationMs,
				recvRes.receivedFinal, recvRes.err, recvRes.msg.Error, recvRes.msg.Bytes, recvRes.msg.DurationMs)
			return phaseErr
		}
	}

	// 若为中继模式，短等待中继节点 R 关闭连接前采集的第二段 TCP 统计（缺项不影响主速率结果）
	var relayMetrics *protocol.RelayBWMetricsMsg
	if relayMetricsCh != nil {
		select {
		case rm := <-relayMetricsCh:
			relayMetrics = &rm
		case <-time.After(bwRelayMetricWait):
		case <-ctx.Done():
		}
	}

	// 汇总本阶段结果：速率与每秒折线以接收端为准（有界裁剪）；TCP 取每段实际发端重传与流控，UDP 以可靠控制流权威包数结算
	intervals := mergeSenderRetrans(recvRes.msg.Intervals, sendRes.msg.Intervals, durSec+6)
	handshakeMs := recvRes.msg.HandshakeMs
	if sendRes.msg.HandshakeMs > handshakeMs {
		handshakeMs = sendRes.msg.HandshakeMs
	}

	var segments []model.BandwidthSegmentTCPStats
	if plan.protocol == "tcp" {
		if plan.routeMode == "direct" {
			segments = []model.BandwidthSegmentTCPStats{
				{
					FromHostID:   sender.ID,
					FromHostName: sender.Name,
					ToHostID:     receiver.ID,
					ToHostName:   receiver.Name,
					Family:       plan.directFamily,
					CCAlgo:       sendRes.msg.CCAlgo,
					Retransmits:  cloneInt64Ptr(sendRes.msg.Retransmits),
				},
			}
		} else {
			seg1Fam, seg2Fam := plan.famAR, plan.famBR
			if phase == "reverse" {
				seg1Fam, seg2Fam = plan.famBR, plan.famAR
			}
			seg1 := model.BandwidthSegmentTCPStats{
				FromHostID:   sender.ID,
				FromHostName: sender.Name,
				ToHostID:     relayHost.ID,
				ToHostName:   relayHost.Name,
				Family:       seg1Fam,
				CCAlgo:       sendRes.msg.CCAlgo,
				Retransmits:  cloneInt64Ptr(sendRes.msg.Retransmits),
			}
			seg2 := model.BandwidthSegmentTCPStats{
				FromHostID:   relayHost.ID,
				FromHostName: relayHost.Name,
				ToHostID:     receiver.ID,
				ToHostName:   receiver.Name,
				Family:       seg2Fam,
			}
			if relayMetrics != nil {
				if phase == "forward" {
					seg2.CCAlgo = relayMetrics.ToRespCCAlgo
					seg2.Retransmits = cloneInt64Ptr(relayMetrics.ToRespRetrans)
					seg2.BytesSent = relayMetrics.ToRespBytes
				} else {
					seg2.CCAlgo = relayMetrics.ToInitCCAlgo
					seg2.Retransmits = cloneInt64Ptr(relayMetrics.ToInitRetrans)
					seg2.BytesSent = relayMetrics.ToInitBytes
				}
			}
			segments = []model.BandwidthSegmentTCPStats{seg1, seg2}
		}
	}

	task.mu.Lock()
	if !task.sealed {
		dir := task.result.Forward
		if phase == "reverse" {
			dir = task.result.Reverse
		}
		if dir != nil {
			dir.Status = "completed"
			dir.DurationMs = recvRes.msg.DurationMs
			dir.HandshakeMs = round2(handshakeMs)
			dir.Bytes = recvRes.msg.Bytes
			dir.AvgMbps = round2(recvRes.msg.AvgMbps)
			dir.PeakMbps = round2(recvRes.msg.PeakMbps)
			if plan.protocol == "udp" {
				dir.SentBytes = sendRes.msg.Bytes
				dir.SendMbps = round2(sendRes.msg.SendMbps)
				dir.SentPackets = sendRes.msg.SentPackets
				dir.RecvPackets = recvRes.msg.RecvPackets
				dir.OutOfOrder = recvRes.msg.OutOfOrder
				dir.DuplicatePackets = recvRes.msg.DuplicatePackets
				if recvRes.msg.JitterMs != nil {
					jm := round2(*recvRes.msg.JitterMs)
					dir.JitterMs = &jm
				}
				if sendRes.msg.SentPackets > 0 {
					lost := sendRes.msg.SentPackets - recvRes.msg.RecvPackets
					if lost < 0 {
						lost = 0
					}
					dir.LostPackets = lost
					lp := round2(float64(lost) * 100.0 / float64(sendRes.msg.SentPackets))
					dir.LossPct = &lp
				}
			} else {
				dir.CCAlgo = sendRes.msg.CCAlgo
				dir.Retransmits = cloneInt64Ptr(sendRes.msg.Retransmits)
				dir.Segments = segments
			}
			dir.BudgetReached = recvRes.msg.BudgetReached || sendRes.msg.BudgetReached
			dir.Intervals = intervals
			task.result.CurrentSecond = len(intervals)
		}
		task.recomputeTotalsLocked()
	}
	task.mu.Unlock()
	return nil
}

// applyReceiverProgress 先完整验证序号严格递增、时间与累计量边界，再原子更新展示进度并返回给熔断器（Astra P0-3 / P1-5）。
func (t *bandwidthTask) applyReceiverProgress(phase string, durSec int, msg protocol.BandwidthCtrlMsg) (accepted bool, curBytes int64, isNewSec bool, lossPct *float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sealed {
		return false, 0, false, nil
	}
	lastSeqPtr := &t.fwdLastSeq
	dir := t.result.Forward
	if phase == "reverse" {
		lastSeqPtr = &t.revLastSeq
		dir = t.result.Reverse
	}
	if dir == nil || dir.Status == "completed" {
		return false, 0, false, nil
	}
	// 1. 先完整验证序号与全部字段上界（禁止 Seq=0 绕过，也禁止非法帧提前推进 lastSeq）
	if msg.Seq == 0 || msg.Seq <= *lastSeqPtr {
		return false, 0, false, nil
	}
	maxSec := durSec + 6
	maxDurMs := int64(maxSec) * 1000
	if msg.Bytes < 0 || msg.Bytes < dir.Bytes {
		return false, 0, false, nil
	}
	if msg.DurationMs < 0 || msg.DurationMs > maxDurMs || msg.AvgMbps < 0 || msg.PeakMbps < 0 {
		return false, 0, false, nil
	}
	if msg.Interval != nil {
		iv := msg.Interval
		if iv.Second < 1 || iv.Second > maxSec || iv.Bytes < 0 || iv.TotalBytes < 0 || iv.Mbps < 0 || iv.ElapsedMs < 0 {
			return false, 0, false, nil
		}
	}

	// 2. 所有校验通过后再推进单调序号与状态
	*lastSeqPtr = msg.Seq
	dir.Status = "running"
	dir.Bytes = msg.Bytes
	dir.DurationMs = msg.DurationMs
	dir.AvgMbps = round2(msg.AvgMbps)
	dir.PeakMbps = round2(msg.PeakMbps)
	if msg.Interval != nil {
		pt := *msg.Interval
		pt.Mbps = round2(pt.Mbps)
		if n := len(dir.Intervals); n > 0 && dir.Intervals[n-1].Second == pt.Second {
			dir.Intervals[n-1] = pt
		} else if len(dir.Intervals) < maxSec {
			dir.Intervals = append(dir.Intervals, pt)
			isNewSec = true
		}
		if pt.LossPct != nil {
			v := *pt.LossPct
			lossPct = &v
		}
		t.result.CurrentSecond = pt.Second
	}
	t.recomputeTotalsLocked()
	return true, dir.Bytes, isNewSec, lossPct
}

// mergePartialTraffic 在阶段异常/取消/熔断返回前，先合并已收到的发端/收端最终字节计数，避免低报已消耗流量（Astra P1-6）。
func (t *bandwidthTask) mergePartialTraffic(phase string, hasSend bool, sendMsg protocol.BandwidthCtrlMsg, hasRecv bool, recvMsg protocol.BandwidthCtrlMsg) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sealed {
		return
	}
	dir := t.result.Forward
	if phase == "reverse" {
		dir = t.result.Reverse
	}
	if dir == nil {
		return
	}
	if hasRecv {
		if recvMsg.Bytes > dir.Bytes {
			dir.Bytes = recvMsg.Bytes
		}
	}
	if hasSend {
		if sendMsg.Bytes > dir.SentBytes {
			dir.SentBytes = sendMsg.Bytes
		}
	}
	t.recomputeTotalsLocked()
}

func (s *Service) signBandwidthRelayTicket(sessID, role, srcID, dstID, relayID string, maxBytes, exp int64) ([]byte, string, string, error) {
	return s.Auth.SignTicketPayloadWithPQ(protocol.RelayTicket{
		SessionID: sessID,
		Purpose:   "bw_probe",
		Role:      role,
		SrcHostID: srcID,
		DstHostID: dstID,
		RelayID:   relayID,
		MaxBytes:  maxBytes,
		ExpiresAt: exp,
	})
}

func mergeSenderRetrans(recvPts, sendPts []model.BandwidthIntervalPoint, maxPts int) []model.BandwidthIntervalPoint {
	if len(recvPts) == 0 {
		return nil
	}
	if maxPts <= 0 {
		maxPts = 70
	}
	retrBySec := make(map[int]*int64, len(sendPts))
	for _, sp := range sendPts {
		if sp.Second >= 1 && sp.Second <= maxPts && sp.Retransmits != nil {
			retrBySec[sp.Second] = cloneInt64Ptr(sp.Retransmits)
		}
	}
	out := make([]model.BandwidthIntervalPoint, 0, min(len(recvPts), maxPts))
	for _, rp := range recvPts {
		if rp.Second < 1 || rp.Second > maxPts {
			continue
		}
		rp.Mbps = round2(rp.Mbps)
		if r, ok := retrBySec[rp.Second]; ok {
			rp.Retransmits = r
		}
		out = append(out, rp)
		if len(out) >= maxPts {
			break
		}
	}
	return out
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func isSenderAckDrainTimeout(errMsg string) bool {
	if !strings.Contains(errMsg, "等待接收端结算确认失败") {
		return false
	}
	lower := strings.ToLower(errMsg)
	return strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded")
}
