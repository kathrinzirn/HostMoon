package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

// MaxBatchSeriesItems 限制单次批量网络时序请求的最大条目数，防止滥用打爆 SQLite。
const MaxBatchSeriesItems = 48

// NetSeriesBatchItem 描述管理端单条或批量网络延迟时序查询参数（与 REST / MCP 共享）。
type NetSeriesBatchItem struct {
	Key          string  `json:"key,omitempty"`
	TargetID     string  `json:"target_id"`
	SourceHostID string  `json:"source_host_id,omitempty"`
	Protocol     string  `json:"protocol,omitempty"`
	Family       string  `json:"family,omitempty"`
	RouteMode    string  `json:"route_mode,omitempty"`
	Hours        float64 `json:"hours,omitempty"`
	FromMs       int64   `json:"from_ms,omitempty"`
	ToMs         int64   `json:"to_ms,omitempty"`
	MaxPoints    int     `json:"max_points,omitempty"`
	IncludeMeta  bool    `json:"include_meta,omitempty"`
}

// PublicNetSeriesBatchItem 描述游客端批量脱敏网络延迟时序查询参数。
type PublicNetSeriesBatchItem struct {
	Key            string  `json:"key,omitempty"`
	SourcePublicID string  `json:"source_public_id"`
	PublicTargetID string  `json:"public_target_id"`
	Protocol       string  `json:"protocol,omitempty"`
	Family         string  `json:"family,omitempty"`
	Hours          float64 `json:"hours,omitempty"`
	FromMs         int64   `json:"from_ms,omitempty"`
	ToMs           int64   `json:"to_ms,omitempty"`
	MaxPoints      int     `json:"max_points,omitempty"`
	IncludeMeta    bool    `json:"include_meta,omitempty"`
}

// LookupNetProbeTarget 按主键点查单个网络探测目标（O(1) 主键查询，替代全表 ListNetProbeTargets）。
func (s *Service) LookupNetProbeTarget(id string) (*model.NetProbeTarget, bool) {
	id = strings.TrimSpace(id)
	if s == nil || s.Meta == nil || id == "" {
		return nil, false
	}
	t, err := s.Meta.GetNetProbeTarget(id)
	if err != nil || t == nil {
		return nil, false
	}
	return t, true
}

func resolveBatchSeriesWindowAt(fromMs, toMs int64, hours, defaultHours float64, nowMs int64) (int64, int64, error) {
	if fromMs != 0 || toMs != 0 {
		if fromMs < 0 {
			return 0, 0, fmt.Errorf("%w: invalid from_ms parameter", ErrBadRequest)
		}
		if toMs < 0 {
			return 0, 0, fmt.Errorf("%w: invalid to_ms parameter", ErrBadRequest)
		}
		if toMs == 0 {
			toMs = nowMs
		}
		if fromMs == 0 {
			h := hours
			if h <= 0 {
				h = defaultHours
			}
			fromMs = toMs - int64(h*float64(time.Hour/time.Millisecond))
		}
		if fromMs >= toMs {
			return 0, 0, fmt.Errorf("%w: from_ms must be less than to_ms", ErrBadRequest)
		}
		const maxSpanMs int64 = 180 * 24 * 3600 * 1000
		if toMs-fromMs > maxSpanMs {
			return 0, 0, fmt.Errorf("%w: time range exceeds maximum 180 days", ErrBadRequest)
		}
		return fromMs, toMs, nil
	}
	h := hours
	if h <= 0 {
		h = defaultHours
	}
	if h > 180*24 {
		h = 180 * 24
	}
	return nowMs - int64(h*float64(time.Hour/time.Millisecond)), nowMs, nil
}

type adminNetSeriesTask struct {
	querySrcID  string
	targetID    string
	reqProto    string
	reqFamily   string
	reqRoute    string
	fromMs      int64
	toMs        int64
	maxPts      int
	includeMeta bool
	cacheKey    string
	tgtHint     *model.NetProbeTarget
	hostHint    *model.Host
	val         any
	err         error
	done        bool
}

func (s *Service) adminNetSeriesCacheKey(
	probeSettings model.NetworkProbeSettings,
	querySrcID, targetID, reqProto, reqFamily, reqRoute string,
	fromMs, toMs int64,
	maxPts int,
	includeMeta bool,
) string {
	if s == nil || s.Metrics == nil || !isAlignedSeriesWindow15s(fromMs, toMs) {
		return ""
	}
	var traceGen uint64
	if includeMeta && s.Meta != nil {
		traceGen = s.Meta.TraceGen()
	}
	return fmt.Sprintf("adm|%v|%v|%s|%d|%d|%s|%s|%s|%s|%s|%d|%d|%d|%v",
		probeSettings.ChinaISPICMPEnabled,
		probeSettings.AnomalyPremiumThreeISPOnly,
		probeSettings.AnomalySensitivity,
		traceGen,
		s.Metrics.HostNetWriteGen(querySrcID),
		querySrcID,
		targetID,
		strings.ToLower(reqProto),
		strings.ToLower(reqFamily),
		strings.ToLower(reqRoute),
		fromMs,
		toMs,
		maxPts,
		includeMeta,
	)
}

func (s *Service) executeAdminNetSeriesTask(tk *adminNetSeriesTask, nowMs int64, probeSettings model.NetworkProbeSettings) (any, error) {
	run := func() (any, error) {
		if tk.includeMeta {
			return s.getNetworkSeriesWithMetaHints(tk.querySrcID, tk.targetID, tk.reqProto, tk.reqFamily, tk.reqRoute, tk.fromMs, tk.toMs, tk.maxPts, nowMs, probeSettings, tk.tgtHint, tk.hostHint)
		}
		res, err := s.Metrics.QueryNetProbeSeries(tk.querySrcID, tk.targetID, tk.reqProto, tk.reqFamily, tk.reqRoute, tk.fromMs, tk.toMs, tk.maxPts)
		if err != nil {
			return nil, err
		}
		if res == nil {
			res = []model.NetProbeSample{}
		}
		for i := range res {
			res[i].RawSamplesBlob = nil
		}
		return res, nil
	}
	if tk.cacheKey != "" {
		return s.netSeriesCache.Do(tk.cacheKey, run)
	}
	return run()
}

func emptyAdminNetSeriesValue(includeMeta bool) any {
	if includeMeta {
		return &model.NetSeriesMetaDTO{
			Samples:   []model.NetProbeSample{},
			Incidents: []model.NetIncidentSpanDTO{},
		}
	}
	return []model.NetProbeSample{}
}

// QueryNetSeriesForCaller 统一执行管理端网络延迟时序查询（含鉴权、主键点查、四网 ICMP 开关过滤与无向反向镜像授权）。
func (s *Service) QueryNetSeriesForCaller(caller Caller, item NetSeriesBatchItem) (any, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	nowMs := time.Now().UTC().UnixMilli()
	targetID := strings.TrimSpace(item.TargetID)
	srcID := strings.TrimSpace(item.SourceHostID)
	var tgt *model.NetProbeTarget
	var hasTgt bool
	if targetID != "" {
		tgt, hasTgt = s.LookupNetProbeTarget(targetID)
	}
	if srcID == "" {
		if hasTgt && tgt.SourceHostID != "" {
			srcID = tgt.SourceHostID
		} else if caller.IsHostScoped() {
			return nil, ErrForbidden
		} else {
			return nil, fmt.Errorf("%w: source_host_id is required", ErrBadRequest)
		}
	}
	if err := model.SafeHostID(srcID); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	if err := s.Authorize(caller, model.ScopeReadOnly, srcID); err != nil {
		return nil, err
	}
	fromMs, toMs, err := resolveBatchSeriesWindowAt(item.FromMs, item.ToMs, item.Hours, 6, nowMs)
	if err != nil {
		return nil, err
	}
	maxPts := item.MaxPoints
	if maxPts <= 0 {
		maxPts = 1500
	}
	if maxPts > 3000 {
		maxPts = 3000
	}
	reqProto := strings.TrimSpace(item.Protocol)
	reqFamily := strings.TrimSpace(item.Family)
	reqRoute := strings.TrimSpace(item.RouteMode)
	querySrcID := srcID
	probeSettings := s.getNetworkProbeSettingsOrDefault()
	if hasTgt {
		if !probeSettings.ChinaISPICMPEnabled &&
			model.IsChinaISPTarget(*tgt) &&
			(tgt.Protocol == model.ProbeICMP || strings.EqualFold(reqProto, string(model.ProbeICMP))) {
			return emptyAdminNetSeriesValue(item.IncludeMeta), nil
		}
		if tgt.SourceHostID != srcID && tgt.TargetHostID == srcID {
			if s.Authorize(caller, model.ScopeReadOnly, tgt.SourceHostID) == nil {
				querySrcID = tgt.SourceHostID
			}
		}
	}
	if s.Metrics == nil {
		return emptyAdminNetSeriesValue(item.IncludeMeta), nil
	}
	var tgtHint *model.NetProbeTarget
	if hasTgt && tgt.SourceHostID == querySrcID {
		tgtHint = tgt
	}
	tk := &adminNetSeriesTask{
		querySrcID:  querySrcID,
		targetID:    targetID,
		reqProto:    reqProto,
		reqFamily:   reqFamily,
		reqRoute:    reqRoute,
		fromMs:      fromMs,
		toMs:        toMs,
		maxPts:      maxPts,
		includeMeta: item.IncludeMeta,
		cacheKey:    s.adminNetSeriesCacheKey(probeSettings, querySrcID, targetID, reqProto, reqFamily, reqRoute, fromMs, toMs, maxPts, item.IncludeMeta),
		tgtHint:     tgtHint,
	}
	return s.executeAdminNetSeriesTask(tk, nowMs, probeSettings)
}

// QueryNetSeriesBatchForCaller 批量查询管理端网络延迟时序（上限 48 条，入口预加载元数据、逐项独立鉴权、同键去重、对齐窗短缓存与大批量单源合批扫库）。
func (s *Service) QueryNetSeriesBatchForCaller(caller Caller, items []NetSeriesBatchItem) (map[string]any, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	if len(items) > MaxBatchSeriesItems {
		return nil, fmt.Errorf("%w: batch items exceed limit %d", ErrBadRequest, MaxBatchSeriesItems)
	}
	results := make(map[string]any, len(items))
	if len(items) == 0 {
		return results, nil
	}
	nowMs := time.Now().UTC().UnixMilli()
	probeSettings := s.getNetworkProbeSettingsOrDefault()

	var hostMap map[string]model.Host
	if s.Meta != nil && (caller.IsHostScoped() || probeSettings.AnomalyPremiumThreeISPOnly) {
		if hosts, err := s.Meta.ListHosts(); err == nil {
			hostMap = make(map[string]model.Host, len(hosts))
			for _, h := range hosts {
				hostMap[h.ID] = h
			}
		}
	}
	checkHostAccess := func(hid string) error {
		if !caller.IsHostScoped() {
			return nil
		}
		hid = strings.TrimSpace(hid)
		if hid == "" {
			return nil
		}
		if len(caller.AllowedHosts) > 0 && !slices.Contains(caller.AllowedHosts, hid) {
			return fmt.Errorf("%w: host %s out of caller scope", ErrForbidden, hid)
		}
		if hostMap != nil {
			h, ok := hostMap[hid]
			if !ok {
				return fmt.Errorf("%w: host %s not accessible", ErrForbidden, hid)
			}
			if !caller.CanAccessHost(h) {
				return fmt.Errorf("%w: host %s out of caller scope", ErrForbidden, hid)
			}
			return nil
		}
		return s.Authorize(caller, model.ScopeReadOnly, hid)
	}

	uniqueTIDs := make(map[string]struct{}, len(items))
	for _, it := range items {
		if tid := strings.TrimSpace(it.TargetID); tid != "" {
			uniqueTIDs[tid] = struct{}{}
		}
	}
	targetsMap := make(map[string]*model.NetProbeTarget, len(uniqueTIDs))
	if len(uniqueTIDs) > 8 && s.Meta != nil {
		if allTargets, err := s.Meta.ListNetProbeTargets(""); err == nil {
			for i := range allTargets {
				if _, need := uniqueTIDs[allTargets[i].ID]; need {
					cp := allTargets[i]
					targetsMap[cp.ID] = &cp
				}
			}
		}
	} else {
		for tid := range uniqueTIDs {
			if t, ok := s.LookupNetProbeTarget(tid); ok {
				targetsMap[tid] = t
			}
		}
	}

	type slot struct {
		key     string
		val     any
		taskIdx int
	}
	type taskDedupKey struct {
		querySrcID  string
		targetID    string
		reqProto    string
		reqFamily   string
		reqRoute    string
		fromMs      int64
		toMs        int64
		maxPts      int
		includeMeta bool
	}
	slots := make([]slot, len(items))
	tasks := make([]*adminNetSeriesTask, 0, len(items))
	dedupIdx := make(map[taskDedupKey]int, len(items))

	formatErr := func(err error) map[string]string {
		msg := err.Error()
		if errors.Is(err, ErrForbidden) {
			msg = "forbidden"
		}
		return map[string]string{"error": msg}
	}

	for i, it := range items {
		k := strings.TrimSpace(it.Key)
		if k == "" {
			k = fmt.Sprintf("%s::%s::%s::%s::%s",
				strings.TrimSpace(it.SourceHostID),
				strings.TrimSpace(it.TargetID),
				strings.TrimSpace(it.Protocol),
				strings.TrimSpace(it.Family),
				strings.TrimSpace(it.RouteMode),
			)
		}
		slots[i] = slot{key: k, taskIdx: -1}
		targetID := strings.TrimSpace(it.TargetID)
		srcID := strings.TrimSpace(it.SourceHostID)
		tgt, hasTgt := targetsMap[targetID]
		if srcID == "" {
			if hasTgt && tgt.SourceHostID != "" {
				srcID = tgt.SourceHostID
			} else if caller.IsHostScoped() {
				slots[i].val = formatErr(ErrForbidden)
				continue
			} else {
				slots[i].val = formatErr(fmt.Errorf("%w: source_host_id is required", ErrBadRequest))
				continue
			}
		}
		if err := model.SafeHostID(srcID); err != nil {
			slots[i].val = formatErr(fmt.Errorf("%w: %v", ErrBadRequest, err))
			continue
		}
		if err := checkHostAccess(srcID); err != nil {
			slots[i].val = formatErr(err)
			continue
		}
		fromMs, toMs, err := resolveBatchSeriesWindowAt(it.FromMs, it.ToMs, it.Hours, 6, nowMs)
		if err != nil {
			slots[i].val = formatErr(err)
			continue
		}
		maxPts := it.MaxPoints
		if maxPts <= 0 {
			maxPts = 1500
		}
		if maxPts > 3000 {
			maxPts = 3000
		}
		reqProto := strings.TrimSpace(it.Protocol)
		reqFamily := strings.TrimSpace(it.Family)
		reqRoute := strings.TrimSpace(it.RouteMode)
		querySrcID := srcID
		if hasTgt {
			if !probeSettings.ChinaISPICMPEnabled &&
				model.IsChinaISPTarget(*tgt) &&
				(tgt.Protocol == model.ProbeICMP || strings.EqualFold(reqProto, string(model.ProbeICMP))) {
				slots[i].val = emptyAdminNetSeriesValue(it.IncludeMeta)
				continue
			}
			if tgt.SourceHostID != srcID && tgt.TargetHostID == srcID {
				if checkHostAccess(tgt.SourceHostID) == nil {
					querySrcID = tgt.SourceHostID
				}
			}
		}
		if s.Metrics == nil {
			slots[i].val = emptyAdminNetSeriesValue(it.IncludeMeta)
			continue
		}
		dk := taskDedupKey{
			querySrcID:  querySrcID,
			targetID:    targetID,
			reqProto:    strings.ToLower(reqProto),
			reqFamily:   strings.ToLower(reqFamily),
			reqRoute:    strings.ToLower(reqRoute),
			fromMs:      fromMs,
			toMs:        toMs,
			maxPts:      maxPts,
			includeMeta: it.IncludeMeta,
		}
		if ti, exists := dedupIdx[dk]; exists {
			slots[i].taskIdx = ti
			continue
		}
		var tgtHint *model.NetProbeTarget
		if hasTgt && tgt.SourceHostID == querySrcID {
			tgtHint = tgt
		}
		var hostHint *model.Host
		if hostMap != nil {
			if h, ok := hostMap[querySrcID]; ok {
				cp := h
				hostHint = &cp
			}
		}
		ck := s.adminNetSeriesCacheKey(probeSettings, querySrcID, targetID, reqProto, reqFamily, reqRoute, fromMs, toMs, maxPts, it.IncludeMeta)
		tk := &adminNetSeriesTask{
			querySrcID:  querySrcID,
			targetID:    targetID,
			reqProto:    reqProto,
			reqFamily:   reqFamily,
			reqRoute:    reqRoute,
			fromMs:      fromMs,
			toMs:        toMs,
			maxPts:      maxPts,
			includeMeta: it.IncludeMeta,
			cacheKey:    ck,
			tgtHint:     tgtHint,
			hostHint:    hostHint,
		}
		if ck != "" {
			if cached, hit := s.netSeriesCache.Get(ck); hit {
				tk.val = cached
				tk.done = true
			}
		}
		ti := len(tasks)
		tasks = append(tasks, tk)
		dedupIdx[dk] = ti
		slots[i].taskIdx = ti
	}

	// 同 (querySrcID, fromMs, toMs, routeMode) 下未命中缓存的非 diag_* 大批量请求合并为一次 QueryNetProbeSeriesFull 后在内存按 target_id 分发，
	// 完整保留管理端 DNS/TCP/TLS/IP 等全部原始字段（MetricsStore 暂未提供 targetIDs 切片版 QueryNetProbeSeriesFull）。
	type batchGroupKey struct {
		querySrcID string
		fromMs     int64
		toMs       int64
		routeMode  string
	}
	groups := make(map[batchGroupKey][]*adminNetSeriesTask)
	var singles []*adminNetSeriesTask
	for _, tk := range tasks {
		if tk.done {
			continue
		}
		if tk.targetID == "" || strings.HasPrefix(tk.targetID, "diag_") {
			singles = append(singles, tk)
			continue
		}
		gk := batchGroupKey{
			querySrcID: tk.querySrcID,
			fromMs:     tk.fromMs,
			toMs:       tk.toMs,
			routeMode:  strings.ToLower(tk.reqRoute),
		}
		groups[gk] = append(groups[gk], tk)
	}

	type mergedGroup struct {
		key          batchGroupKey
		routeModeRaw string
		commonProto  string
		commonFamily string
		tasks        []*adminNetSeriesTask
		wantTargets  map[string]struct{}
	}
	var merged []*mergedGroup
	for gk, list := range groups {
		want := make(map[string]struct{}, len(list))
		hasMeta := false
		for _, tk := range list {
			want[tk.targetID] = struct{}{}
			if tk.includeMeta {
				hasMeta = true
			}
		}
		if len(want) < 6 || (!hasMeta && len(want) < 8) {
			singles = append(singles, list...)
			continue
		}
		commonProto := list[0].reqProto
		commonFamily := list[0].reqFamily
		for _, tk := range list[1:] {
			if commonProto != "" && commonProto != tk.reqProto {
				commonProto = ""
			}
			if commonFamily != "" && commonFamily != tk.reqFamily {
				commonFamily = ""
			}
		}
		merged = append(merged, &mergedGroup{
			key:          gk,
			routeModeRaw: list[0].reqRoute,
			commonProto:  commonProto,
			commonFamily: commonFamily,
			tasks:        list,
			wantTargets:  want,
		})
	}

	runBounded(len(merged), 4, func(i int) {
		mg := merged[i]
		allRows, err := s.Metrics.QueryNetProbeSeriesFull(mg.key.querySrcID, "", mg.commonProto, mg.commonFamily, mg.routeModeRaw, mg.key.fromMs, mg.key.toMs)
		if err != nil {
			for _, tk := range mg.tasks {
				tk.err = err
				tk.done = true
			}
			return
		}
		byTarget := make(map[string][]model.NetProbeSample, len(mg.wantTargets))
		for _, sm := range allRows {
			if _, ok := mg.wantTargets[sm.TargetID]; ok {
				byTarget[sm.TargetID] = append(byTarget[sm.TargetID], sm)
			}
		}
		for _, tk := range mg.tasks {
			rows := byTarget[tk.targetID]
			if tk.reqProto != "" || tk.reqFamily != "" {
				filtered := make([]model.NetProbeSample, 0, len(rows))
				for _, sm := range rows {
					if tk.reqProto != "" && !strings.EqualFold(string(sm.Protocol), tk.reqProto) {
						continue
					}
					if tk.reqFamily != "" && !strings.EqualFold(sm.Family, tk.reqFamily) {
						continue
					}
					filtered = append(filtered, sm)
				}
				rows = filtered
			}
			if tk.includeMeta {
				tk.val = s.buildNetworkSeriesMetaFromFull(tk.querySrcID, tk.targetID, tk.reqProto, tk.reqFamily, tk.reqRoute, tk.toMs, tk.maxPts, nowMs, probeSettings, tk.tgtHint, tk.hostHint, false, linkBaseline{}, false, rows)
			} else {
				sampled := storage.DownsampleNetSamples(rows, tk.maxPts)
				if sampled == nil {
					sampled = []model.NetProbeSample{}
				}
				for si := range sampled {
					sampled[si].RawSamplesBlob = nil
				}
				tk.val = sampled
			}
			tk.done = true
			if tk.cacheKey != "" {
				s.netSeriesCache.Set(tk.cacheKey, tk.val)
			}
		}
	})

	runBounded(len(singles), 6, func(i int) {
		tk := singles[i]
		tk.val, tk.err = s.executeAdminNetSeriesTask(tk, nowMs, probeSettings)
		tk.done = true
	})

	for _, sl := range slots {
		if sl.taskIdx < 0 {
			results[sl.key] = sl.val
			continue
		}
		tk := tasks[sl.taskIdx]
		if tk.err != nil {
			results[sl.key] = formatErr(tk.err)
			continue
		}
		results[sl.key] = tk.val
	}
	return results, nil
}
