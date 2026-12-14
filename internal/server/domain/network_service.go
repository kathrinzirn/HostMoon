package domain

import (
	"sync"
	"sync/atomic"
	"time"

	"hostmoon/internal/server/nettrace"
	"hostmoon/pkg/model"
)

// networkService 将网络观测、诊断与测速的运行状态限制在同一模块。
type networkService struct {
	Traces        *nettrace.Manager
	probeConfigMu sync.Mutex
	globalTraces  globalTraceState
	traceEgress   traceEgressObserver

	netOvMu     sync.RWMutex
	netOvCache  map[string]cachedNetOverview
	netOvGen    atomic.Uint64
	netOvFlight keyedSingleflight[*NetworkOverviewResp]

	relayTargetsMu    sync.RWMutex
	relayTargetsCache []model.NetProbeTarget
	relayTargetsAt    time.Time
	relayTargetsValid bool

	backboneMu     sync.RWMutex
	backboneCache  map[string]cachedBackbone
	backboneGen    atomic.Uint64
	backboneFlight keyedSingleflight[*model.BackboneTopologyDTO]

	baselineMu     sync.RWMutex
	baselineCache  map[string]*cachedHostBaselines
	baselineFlight keyedSingleflight[*cachedHostBaselines]

	traceWpMu     sync.RWMutex
	traceWpCache  map[string]*cachedHostTraces
	hostTraceGen  sync.Map // hostID -> *atomic.Uint64
	traceWpEpoch  atomic.Uint64
	traceWpFlight keyedSingleflight[map[string]cachedTraceSummary]

	netSeriesCache netSeriesTTLCache

	meshSyncMu   sync.Mutex
	diagLatMu    sync.RWMutex
	diagLatCache map[string]cachedDiagLatency

	bwMgrOnce sync.Once
	bwMgr     *bandwidthManager
}

func (s *Service) initNetwork() {
	var runner nettrace.AgentTraceRunner
	if s.GW != nil {
		runner = s.GW
		s.traceEgress = s.GW
	}
	s.Traces = nettrace.NewManager(s.Meta, runner, s.Alerts)
	s.netOvCache = make(map[string]cachedNetOverview)
	if s.Alerts != nil {
		s.Alerts.SetNetHealthPreviewFn(s.previewNetHealthGroups)
	}
}

const (
	netOverviewAlignMs         int64 = 15_000
	netOverviewAlignMinSpanMs  int64 = 30 * 60 * 1000
	netOverviewHybridMinSpanMs int64 = 60 * 60 * 1000
	netOverviewRollup5mMs      int64 = 5 * 60 * 1000
	relayTargetsCacheTTL             = 60 * time.Second
)

// ceilAlign15s 将毫秒时间戳幂等向上对齐到 15s 桶边界，确保同一 15s 窗内共享缓存键且绝不截断刚写入的最新样本。
func ceilAlign15s(ms int64) int64 {
	if ms <= 0 {
		return ms
	}
	return ((ms + netOverviewAlignMs - 1) / netOverviewAlignMs) * netOverviewAlignMs
}

// alignRelativeWindow15s 生成按 15s 桶对齐的相对时间窗口 [toMs-spanMs, toMs]。
func alignRelativeWindow15s(nowMs, spanMs int64) (int64, int64) {
	if spanMs <= 0 {
		spanMs = 6 * 3600 * 1000
	}
	toMs := ceilAlign15s(nowMs)
	if toMs <= 0 {
		toMs = nowMs
	}
	return toMs - spanMs, toMs
}

// normalizeNetOverviewWindow 仅对跨度 >= 30 分钟且贴近当前实时时刻（[now-30s, now+15s]）的相对大窗口按 15s 对齐；
// 短窗（如 5s/20s）与历史自定义固定窗口严格保留精确毫秒，确保 G4 隔离不回归。
func normalizeNetOverviewWindow(fromMs, toMs, nowMs int64) (int64, int64) {
	span := toMs - fromMs
	if span < netOverviewAlignMinSpanMs {
		return fromMs, toMs
	}
	if toMs < nowMs-30_000 || toMs > nowMs+netOverviewAlignMs {
		return fromMs, toMs
	}
	aTo := ceilAlign15s(toMs)
	if span%netOverviewAlignMs == 0 {
		return aTo - span, aTo
	}
	aFrom := (fromMs / netOverviewAlignMs) * netOverviewAlignMs
	if aFrom >= aTo {
		return fromMs, toMs
	}
	return aFrom, aTo
}

type cachedNetOverview struct {
	resp     *NetworkOverviewResp
	cachedAt time.Time
}

func (s *Service) invalidateNetworkOverviewCache() {
	s.netOvGen.Add(1)
	s.netOvMu.Lock()
	clear(s.netOvCache)
	s.netOvMu.Unlock()
	s.backboneGen.Add(1)
	s.backboneMu.Lock()
	clear(s.backboneCache)
	s.backboneMu.Unlock()
	s.invalidateRelayTargetsCache()
}

func (s *Service) invalidateRelayTargetsCache() {
	s.relayTargetsMu.Lock()
	s.relayTargetsCache = nil
	s.relayTargetsValid = false
	s.relayTargetsAt = time.Time{}
	s.relayTargetsMu.Unlock()
}

func (s *Service) getCachedRelayTLSTargets() ([]model.NetProbeTarget, error) {
	s.relayTargetsMu.RLock()
	if s.relayTargetsValid && time.Since(s.relayTargetsAt) < relayTargetsCacheTTL {
		out := s.relayTargetsCache
		s.relayTargetsMu.RUnlock()
		return out, nil
	}
	s.relayTargetsMu.RUnlock()

	all, err := s.Meta.ListNetProbeTargets("")
	if err != nil {
		return nil, err
	}
	relays := make([]model.NetProbeTarget, 0)
	for _, t := range all {
		if !t.Enabled || t.RouteMode != model.RouteRelay || t.Protocol != model.ProbeTLS {
			continue
		}
		if t.SourceHostID == "" || t.TargetHostID == "" || t.RelayHostID == "" {
			continue
		}
		relays = append(relays, t)
	}
	s.relayTargetsMu.Lock()
	s.relayTargetsCache = relays
	s.relayTargetsAt = time.Now()
	s.relayTargetsValid = true
	s.relayTargetsMu.Unlock()
	return relays, nil
}
