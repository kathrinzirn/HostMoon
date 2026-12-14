package domain

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

type NetworkRegionStat struct {
	Region    string  `json:"region"`
	NodeCount int     `json:"node_count"`
	AvgP50Ms  float64 `json:"avg_p50_ms"`
	AvgP95Ms  float64 `json:"avg_p95_ms"`
	AvgMeanMs float64 `json:"avg_mean_ms"`
	AvgMaxMs  float64 `json:"avg_max_ms"`
	AvgLoss   float64 `json:"avg_loss_pct"`
}

type NetworkTargetRank struct {
	TargetID    string                  `json:"target_id"`
	TargetName  string                  `json:"target_name"`
	TargetHost  string                  `json:"target_host_id,omitempty"`
	Category    string                  `json:"category,omitempty"`
	Region      string                  `json:"region"`
	IATA        string                  `json:"iata"`
	City        string                  `json:"city"`
	Lat         float64                 `json:"lat"`
	Lon         float64                 `json:"lon"`
	Protocol    model.ProbeProtocol     `json:"protocol"`
	Family      string                  `json:"family"`
	RouteMode   model.ProbeRouteMode    `json:"route_mode"`
	RelayHostID string                  `json:"relay_host_id,omitempty"`
	P50Ms       float64                 `json:"p50_ms"`
	P95Ms       float64                 `json:"p95_ms"`
	MeanMs      float64                 `json:"mean_ms"`
	MinMs       float64                 `json:"min_ms"`
	MaxMs       float64                 `json:"max_ms"`
	StdDevMs    float64                 `json:"stddev_ms"`
	LossPct     float64                 `json:"loss_pct"`
	AvailPct    float64                 `json:"avail_pct"`
	Coverage    float64                 `json:"coverage"`
	SampleCount int                     `json:"sample_count"`
	Status      string                  `json:"status"`
	LastTsMs    int64                   `json:"last_ts_ms"`
	Live        *model.NetLinkLiveDTO   `json:"live,omitempty"`
	Health      *model.NetLinkHealthDTO `json:"health,omitempty"`
}

type NetworkOverviewResp struct {
	ChinaReturnSourceIDs       []string                  `json:"china_return_source_ids"`
	GlobalTraceFamilies        map[string][]string       `json:"global_trace_families,omitempty"`
	SourceHostID               string                    `json:"source_host_id"`
	SourceHostName             string                    `json:"source_host_name"`
	SourceLat                  float64                   `json:"source_lat"`
	SourceLon                  float64                   `json:"source_lon"`
	Protocol                   string                    `json:"protocol"`
	Family                     string                    `json:"family"`
	ChinaISPICMPEnabled        bool                      `json:"china_isp_icmp_enabled"`
	AnomalyPremiumThreeISPOnly bool                      `json:"anomaly_premium_three_isp_only"`
	AnomalySensitivity         model.AnomalySensitivity  `json:"anomaly_sensitivity,omitempty"`
	DefaultSourceHostID        string                    `json:"default_source_host_id,omitempty"`
	GlobalAvgMs                float64                   `json:"global_avg_ms"`
	GlobalP50Ms                float64                   `json:"global_p50_ms"`
	GlobalP95Ms                float64                   `json:"global_p95_ms"`
	GlobalMaxMs                float64                   `json:"global_max_ms"`
	TargetCount                int                       `json:"target_count"`
	CityCount                  int                       `json:"city_count"`
	RegionStats                []NetworkRegionStat       `json:"region_stats"`
	CityRanking                []NetworkTargetRank       `json:"city_ranking"`
	TargetRanking              []NetworkTargetRank       `json:"target_ranking"`
	HealthGroups               []model.NetHealthGroupDTO `json:"health_groups,omitempty"`
	elevatedHealthGroups       []model.NetHealthGroupDTO `json:"-"`
	healthGroupMembers         []healthGroupMember       `json:"-"`
}

// chinaReturnSourceIDs is configuration-based and independent of the selected source, time window and available samples.
func chinaReturnSourceIDs(hosts map[string]model.Host, targets []model.NetProbeTarget, caller *Caller, icmpEnabled bool) []string {
	seen := make(map[string]bool)
	ids := make([]string, 0)
	for _, target := range targets {
		id := target.SourceHostID
		if seen[id] || !target.Enabled || !model.IsChinaISPTarget(target) || (target.Protocol == model.ProbeICMP && !icmpEnabled) {
			continue
		}
		host, ok := hosts[id]
		if !ok || !host.Modules.NetProbe || host.Status == model.HostStatusRetired || (caller != nil && !caller.CanAccessHost(host)) {
			continue
		}
		ids = append(ids, id)
		seen[id] = true
	}
	sort.Strings(ids)
	return ids
}

// GetNetworkOverviewForCaller 按调用方权限边界聚合网络总览（校验源主机权限、仅从有权主机选默认源、受限 Token 仅纳入有权访问的对端镜像，P1-10 / G2）。
func (s *Service) GetNetworkOverviewForCaller(caller Caller, sourceHostID, protocolFilter, family string, fromMs, toMs int64) (*NetworkOverviewResp, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	sourceHostID = strings.TrimSpace(sourceHostID)
	if sourceHostID != "" {
		if err := s.Authorize(caller, model.ScopeReadOnly, sourceHostID); err != nil {
			return nil, err
		}
	}
	return s.getNetworkOverviewInternal(&caller, sourceHostID, protocolFilter, family, fromMs, toMs, nil, nil)
}

// 只给管理端可查看双向路由历史的直连主机对加标记。每次查询都基于当前历史，
// 不将标记写回内部计算、游客投影和其他请求共用的总览缓存。
func (s *Service) withGlobalTraceFamilies(resp *NetworkOverviewResp, caller Caller, hosts map[string]model.Host) *NetworkOverviewResp {
	source := hosts[resp.SourceHostID]
	if !globalTraceMember(source) || !caller.CanAccessHost(source) {
		return resp
	}
	var peers []string
	for i := range resp.TargetRanking {
		r := &resp.TargetRanking[i]
		if r.TargetHost == "" || r.TargetHost == source.ID || (r.RouteMode != "" && r.RouteMode != model.RouteDirect) || r.RelayHostID != "" {
			continue
		}
		if peer := hosts[r.TargetHost]; globalTraceMember(peer) && caller.CanAccessHost(peer) {
			peers = append(peers, peer.ID)
		}
	}
	families, err := s.Meta.GlobalTraceFamilies(source.ID, peers)
	if err != nil || len(families) == 0 {
		return resp
	}
	out := *resp
	out.GlobalTraceFamilies = families
	return &out
}

// GetNetworkOverview 按 (target_id, protocol, family, route_mode, relay_host_id) 复合键聚合，
// 排除 icmp_unavailable 不计 100% 丢包，真实计算覆盖率，超时项排在末尾（P0-8 / W-18）。
func (s *Service) GetNetworkOverview(sourceHostID, protocolFilter, family string, fromMs, toMs int64) (*NetworkOverviewResp, error) {
	return s.getNetworkOverviewInternal(nil, sourceHostID, protocolFilter, family, fromMs, toMs, nil, nil)
}

func (s *Service) getNetworkOverviewInternal(
	caller *Caller,
	sourceHostID, protocolFilter, family string,
	fromMs, toMs int64,
	preloadedHosts map[string]model.Host,
	preloadedTargets []model.NetProbeTarget,
) (*NetworkOverviewResp, error) {
	return s.getNetworkOverviewInternalWithOpts(caller, sourceHostID, protocolFilter, family, fromMs, toMs, preloadedHosts, preloadedTargets, networkOverviewOpts{})
}

// overviewHosts 限制默认源候选范围。预加载的 map 按 ID 排序，元数据库读取沿用原有顺序。
func (s *Service) overviewHosts(caller *Caller, sourceHostID string, preloaded map[string]model.Host) (map[string]model.Host, []model.Host) {
	isScoped := caller != nil && caller.IsHostScoped()
	hostMap := preloaded
	var orderedCandidates []model.Host
	if hostMap == nil {
		hosts, _ := s.Meta.ListHosts()
		hostMap = make(map[string]model.Host, len(hosts))
		for _, h := range hosts {
			hostMap[h.ID] = h
			if (!isScoped || caller.CanAccessHost(h)) && h.Modules.NetProbe && h.Status != model.HostStatusRetired {
				orderedCandidates = append(orderedCandidates, h)
			}
		}
	} else if sourceHostID == "" {
		orderedCandidates = make([]model.Host, 0, len(hostMap))
		for _, h := range hostMap {
			if (!isScoped || caller.CanAccessHost(h)) && h.Modules.NetProbe && h.Status != model.HostStatusRetired {
				orderedCandidates = append(orderedCandidates, h)
			}
		}
		sort.Slice(orderedCandidates, func(i, j int) bool {
			return orderedCandidates[i].ID < orderedCandidates[j].ID
		})
	}

	return hostMap, orderedCandidates
}

func newNetworkOverview(sourceHostID string, src model.Host, protocolFilter, family string, chinaICMPEnabled, anomalyPremiumOnly bool, anomalySensitivity model.AnomalySensitivity, defaultSourceHostID string) *NetworkOverviewResp {
	return &NetworkOverviewResp{
		SourceHostID:               sourceHostID,
		SourceHostName:             src.Name,
		SourceLat:                  src.Lat,
		SourceLon:                  src.Lon,
		Protocol:                   protocolFilter,
		Family:                     family,
		ChinaISPICMPEnabled:        chinaICMPEnabled,
		AnomalyPremiumThreeISPOnly: anomalyPremiumOnly,
		AnomalySensitivity:         anomalySensitivity,
		DefaultSourceHostID:        defaultSourceHostID,
		RegionStats:                []NetworkRegionStat{},
		CityRanking:                []NetworkTargetRank{},
		TargetRanking:              []NetworkTargetRank{},
	}
}

func (s *Service) getNetworkOverviewInternalWithOpts(
	caller *Caller,
	sourceHostID, protocolFilter, family string,
	fromMs, toMs int64,
	preloadedHosts map[string]model.Host,
	preloadedTargets []model.NetProbeTarget,
	opts networkOverviewOpts,
) (*NetworkOverviewResp, error) {
	probeSettings := s.getNetworkProbeSettingsOrDefault()
	chinaICMPEnabled := probeSettings.ChinaISPICMPEnabled
	anomalyPremiumOnly := probeSettings.AnomalyPremiumThreeISPOnly
	anomalySensitivity := model.NormalizeAnomalySensitivity(probeSettings.AnomalySensitivity)
	configuredDefaultSourceID := strings.TrimSpace(probeSettings.DefaultSourceHostID)

	isScoped := caller != nil && caller.IsHostScoped()

	hostMap, orderedCandidates := s.overviewHosts(caller, sourceHostID, preloadedHosts)
	if sourceHostID == "" {
		sourceHostID = s.pickDefaultProbeSourceHostID(orderedCandidates, configuredDefaultSourceID)
	}
	if sourceHostID == "" && isScoped {
		return nil, ErrForbidden
	}

	visibleDefaultSourceID := configuredDefaultSourceID
	if visibleDefaultSourceID != "" {
		dh, ok := hostMap[visibleDefaultSourceID]
		if !ok || dh.Status == model.HostStatusRetired || !dh.Modules.NetProbe || (isScoped && !caller.CanAccessHost(dh)) {
			visibleDefaultSourceID = ""
		}
	}

	src := hostMap[sourceHostID]
	if sourceHostID == "" || s.Metrics == nil {
		resp := newNetworkOverview(sourceHostID, src, protocolFilter, family, chinaICMPEnabled, anomalyPremiumOnly, anomalySensitivity, visibleDefaultSourceID)
		if opts.isDefault() {
			targets, err := s.Meta.ListNetProbeTargets("")
			if err != nil {
				return nil, err
			}
			resp.ChinaReturnSourceIDs = chinaReturnSourceIDs(hostMap, targets, caller, chinaICMPEnabled)
		}
		return resp, nil
	}

	// 规范化查询边界：相对大窗口（>=30m 且贴近实时）按 15s 桶向上对齐共享缓存；短窗与历史固定窗保持精确毫秒（G4）
	nowMs := time.Now().UTC().UnixMilli()
	if toMs <= 0 {
		toMs = ceilAlign15s(nowMs)
	}
	if fromMs <= 0 || fromMs >= toMs {
		fromMs = toMs - 3600*1000
	} else {
		fromMs, toMs = normalizeNetOverviewWindow(fromMs, toMs, nowMs)
	}

	// 在缓存和 singleflight 之外按调用方追加历史，内部计算没有 caller。
	finish := func(resp *NetworkOverviewResp, err error) (*NetworkOverviewResp, error) {
		if err == nil && caller != nil {
			resp = s.withGlobalTraceFamilies(resp, *caller, hostMap)
		}
		return resp, err
	}
	var cacheKey string
	if !isScoped && s.netOvCache != nil {
		cacheKey = fmt.Sprintf("%s|%s|%s|%d|%d|%v|%v|%s", sourceHostID, protocolFilter, family, fromMs, toMs, chinaICMPEnabled, anomalyPremiumOnly, anomalySensitivity)
		if !opts.isDefault() {
			cacheKey += fmt.Sprintf("|sc=%d|nm=%v|nh=%v", opts.targetScope, opts.skipMirrors, opts.skipHealthGroups)
		}

		if cached := s.cachedNetworkOverview(cacheKey); cached != nil {
			return finish(cached, nil)
		}
	}

	compute := func() (*NetworkOverviewResp, error) {
		var computeGen uint64
		if cacheKey != "" && s.netOvCache != nil {
			if cached := s.cachedNetworkOverview(cacheKey); cached != nil {
				return cached, nil
			}
			computeGen = s.netOvGen.Load()
		}
		return s.computeNetworkOverviewResp(
			caller, isScoped, sourceHostID, src, protocolFilter, family,
			chinaICMPEnabled, anomalyPremiumOnly, anomalySensitivity, visibleDefaultSourceID, fromMs, toMs, nowMs,
			hostMap, preloadedTargets, cacheKey, computeGen, opts,
		)
	}
	if cacheKey != "" {
		return finish(s.netOvFlight.Do(cacheKey, compute))
	}
	return finish(compute())
}

func (s *Service) pickDefaultProbeSourceHostID(candidates []model.Host, configuredID string) string {
	if len(candidates) == 0 {
		return ""
	}
	if configuredID != "" {
		for _, h := range candidates {
			if h.ID == configuredID {
				return h.ID
			}
		}
	}
	isOnline := func(h model.Host) bool {
		return s.GW != nil && s.GW.IsOnline(h.ID)
	}
	isPEK := func(h model.Host) bool {
		return strings.EqualFold(strings.TrimSpace(h.IATA), "PEK")
	}
	isHome := func(h model.Host) bool {
		return strings.EqualFold(strings.TrimSpace(h.Region), "HOME")
	}
	// 优先级：PEK 非 HOME 在线 > PEK 非 HOME > PEK 在线 > PEK > 非 HOME > 首个有效源
	matchers := []func(model.Host) bool{
		func(h model.Host) bool { return isPEK(h) && !isHome(h) && isOnline(h) },
		func(h model.Host) bool { return isPEK(h) && !isHome(h) },
		func(h model.Host) bool { return isPEK(h) && isOnline(h) },
		func(h model.Host) bool { return isPEK(h) },
		func(h model.Host) bool { return !isHome(h) },
	}
	for _, fn := range matchers {
		for _, h := range candidates {
			if fn(h) {
				return h.ID
			}
		}
	}
	return candidates[0].ID
}

func (s *Service) computeNetworkOverviewResp(
	caller *Caller,
	isScoped bool,
	sourceHostID string,
	src model.Host,
	protocolFilter, family string,
	chinaICMPEnabled, anomalyPremiumOnly bool,
	anomalySensitivity model.AnomalySensitivity,
	defaultSourceHostID string,
	fromMs, toMs, nowMs int64,
	hostMap map[string]model.Host,
	preloadedTargets []model.NetProbeTarget,
	cacheKey string,
	computeGen uint64,
	opts networkOverviewOpts,
) (*NetworkOverviewResp, error) {
	resp := newNetworkOverview(sourceHostID, src, protocolFilter, family, chinaICMPEnabled, anomalyPremiumOnly, anomalySensitivity, defaultSourceHostID)
	allTargets := preloadedTargets
	if allTargets == nil {
		var err error
		allTargets, err = s.Meta.ListNetProbeTargets("")
		if err != nil {
			return nil, err
		}
	}
	if opts.isDefault() {
		resp.ChinaReturnSourceIDs = chinaReturnSourceIDs(hostMap, allTargets, caller, chinaICMPEnabled)
	}

	q := overviewQuery{
		svc:              s,
		sourceID:         sourceHostID,
		source:           &src,
		hosts:            hostMap,
		protocol:         protocolFilter,
		family:           family,
		chinaICMPEnabled: chinaICMPEnabled,
		opts:             opts,
		fromMs:           fromMs,
		toMs:             toMs,
		nowMs:            nowMs,
	}
	q.setScanWindow()
	targets := q.selectTargets(allTargets, caller, isScoped)
	data, err := q.load(targets)
	if err != nil {
		return nil, err
	}
	q.project(data, resp)
	s.cacheNetworkOverview(cacheKey, computeGen, resp)
	return resp, nil
}

const overviewCacheTTL = 15 * time.Second

func (s *Service) cachedNetworkOverview(key string) *NetworkOverviewResp {
	s.netOvMu.RLock()
	defer s.netOvMu.RUnlock()
	if entry, ok := s.netOvCache[key]; ok && time.Since(entry.cachedAt) < overviewCacheTTL {
		return entry.resp
	}
	return nil
}

func (s *Service) cacheNetworkOverview(cacheKey string, computeGen uint64, resp *NetworkOverviewResp) {
	if cacheKey == "" || s.netOvCache == nil || s.netOvGen.Load() != computeGen {
		return
	}
	const maxNetOvCacheEntries = 256
	s.netOvMu.Lock()
	defer s.netOvMu.Unlock()
	if s.netOvGen.Load() != computeGen {
		return
	}
	now := time.Now()
	if len(s.netOvCache) >= maxNetOvCacheEntries {
		for k, v := range s.netOvCache {
			if now.Sub(v.cachedAt) > overviewCacheTTL {
				delete(s.netOvCache, k)
			}
		}
		// 硬容量上限驱逐：若仍达上限，按最旧 cachedAt 淘汰直到留出空位
		for len(s.netOvCache) >= maxNetOvCacheEntries {
			var oldestK string
			var oldestT time.Time
			first := true
			for k, v := range s.netOvCache {
				if first || v.cachedAt.Before(oldestT) {
					oldestK = k
					oldestT = v.cachedAt
					first = false
				}
			}
			if oldestK == "" {
				break
			}
			delete(s.netOvCache, oldestK)
		}
	}
	s.netOvCache[cacheKey] = cachedNetOverview{resp: resp, cachedAt: now}
}
