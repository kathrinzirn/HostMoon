package domain

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

type publicSeriesResolveEnv struct {
	pubCfg          model.PublicPortalConfig
	pubCfgHash      string
	orderedUnionIDs []string
	chinaSrcSet     map[string]bool
	globalSrcSet    map[string]bool
	probeSettings   model.NetworkProbeSettings
	curGen          uint64
	snap            *PublicSnapshot
	snapValid       bool
	showNetAlerts   bool

	hostsOnce    sync.Once
	hostMap      map[string]model.Host
	targetsOnce  sync.Once
	targetsBySrc map[string][]model.NetProbeTarget
	inByDst      map[string][]model.NetProbeTarget
	targetsErr   error
}

func (s *Service) newPublicNetworkResolveEnv() *publicSeriesResolveEnv {
	env := &publicSeriesResolveEnv{}
	_ = s.Meta.GetSetting("public_portal", &env.pubCfg)
	env.orderedUnionIDs, env.chinaSrcSet, env.globalSrcSet = resolvePublicNetworkSourceSets(env.pubCfg)
	env.probeSettings = s.getNetworkProbeSettingsOrDefault()
	return env
}

func (s *Service) newPublicSeriesResolveEnv() *publicSeriesResolveEnv {
	env := s.newPublicNetworkResolveEnv()
	env.pubCfgHash = publicPortalConfigHash(env.pubCfg)
	env.showNetAlerts = env.pubCfg.EffectiveShowNetworkAlerts()
	s.projMu.RLock()
	env.curGen = s.projGen.Load()
	env.snap = s.projSnap
	s.projMu.RUnlock()
	env.snapValid = env.snap != nil && env.snap.Gen == env.curGen && env.snap.seriesTargets != nil &&
		env.snap.chinaICMPEnabled == env.probeSettings.ChinaISPICMPEnabled &&
		env.snap.pubCfgHash == env.pubCfgHash &&
		time.Since(env.snap.BuiltAt) < publicSnapStaleMax
	return env
}

func (s *Service) ensurePublicEnvHosts(env *publicSeriesResolveEnv) map[string]model.Host {
	env.hostsOnce.Do(func() {
		allHosts, _ := s.Meta.ListHosts()
		hm := make(map[string]model.Host, len(allHosts))
		for _, h := range allHosts {
			hm[h.ID] = h
		}
		env.hostMap = hm
	})
	return env.hostMap
}

func (s *Service) ensurePublicEnvTargets(env *publicSeriesResolveEnv) (map[string][]model.NetProbeTarget, map[string][]model.NetProbeTarget, error) {
	env.targetsOnce.Do(func() {
		allTargets, err := s.Meta.ListNetProbeTargets("")
		if err != nil {
			env.targetsErr = err
			return
		}
		bySrc := make(map[string][]model.NetProbeTarget)
		byDst := make(map[string][]model.NetProbeTarget)
		for _, t := range allTargets {
			bySrc[t.SourceHostID] = append(bySrc[t.SourceHostID], t)
			if t.TargetHostID != "" && t.TargetHostID != t.SourceHostID {
				byDst[t.TargetHostID] = append(byDst[t.TargetHostID], t)
			}
		}
		env.targetsBySrc = bySrc
		env.inByDst = byDst
	})
	return env.targetsBySrc, env.inByDst, env.targetsErr
}

func (s *Service) resolvePublicSeriesTarget(sourcePublicID, pubTargetID, protocolFilter, family string) (*model.NetProbeTarget, error) {
	s.markPublicAccess()
	env := s.newPublicSeriesResolveEnv()
	return s.resolvePublicSeriesTargetWithEnv(env, sourcePublicID, pubTargetID, protocolFilter, family)
}

func (s *Service) resolvePublicSeriesTargetWithEnv(env *publicSeriesResolveEnv, sourcePublicID, pubTargetID, protocolFilter, family string) (*model.NetProbeTarget, error) {
	if !env.pubCfg.Enabled || !env.pubCfg.ShowNetworkTab || len(env.orderedUnionIDs) == 0 {
		return nil, ErrForbidden
	}
	sourcePublicID = strings.TrimSpace(sourcePublicID)
	pubTargetID = strings.TrimSpace(pubTargetID)
	if sourcePublicID == "" || pubTargetID == "" {
		return nil, errors.New("source_public_id 和 public_target_id 不能为空")
	}

	// O(1) 快速路径：复用同代次且配置哈希完全一致的 PublicSnapshot 反查 map，避免全表扫 net_probe_targets 与 hosts
	if env.snapValid {
		if _, srcOK := env.snap.allowedSourcePubIDs[sourcePublicID]; !srcOK {
			return nil, ErrForbidden
		}
		list := env.snap.seriesTargets[sourcePublicID+"|"+pubTargetID]
		for i := range list {
			t := list[i]
			if protocolFilter != "" && !strings.EqualFold(string(t.Protocol), protocolFilter) {
				continue
			}
			if family != "" && !strings.EqualFold(t.AddressFamily, family) {
				continue
			}
			cp := t
			return &cp, nil
		}
		return nil, nil
	}

	// 仅在管理员显式授权的观测源并集中反查匹配的观测源，并严格区分四网与全球权限
	var matchedSrcID string
	for _, sid := range env.orderedUnionIDs {
		if sid != "" && publicHostID(sid) == sourcePublicID {
			matchedSrcID = sid
			break
		}
	}
	if matchedSrcID == "" {
		return nil, ErrForbidden
	}
	return s.resolveCurrentPublicTarget(env, matchedSrcID, pubTargetID, protocolFilter, family)
}

// resolveCurrentPublicTarget 按现有目标和发布范围校验直连或镜像，曲线与逐跳详情共用。
func (s *Service) resolveCurrentPublicTarget(env *publicSeriesResolveEnv, matchedSrcID, pubTargetID, protocolFilter, family string) (*model.NetProbeTarget, error) {
	chinaICMPEnabled := env.probeSettings.ChinaISPICMPEnabled
	allowChina := env.chinaSrcSet[matchedSrcID]
	allowGlobal := env.globalSrcSet[matchedSrcID]
	if !allowChina && !allowGlobal {
		return nil, ErrForbidden
	}
	hostMap := s.ensurePublicEnvHosts(env)
	// G2：核验该公开源主机仍存在且未退役（与快照源目录完全一致，杜绝自卸载退役后仍被旧 public_id 读取历史）
	srcHost, exists := hostMap[matchedSrcID]
	if !exists || !isPublicSourceHostAllowed(srcHost) {
		return nil, ErrForbidden
	}
	bySrc, byDst, err := s.ensurePublicEnvTargets(env)
	if err != nil {
		return nil, err
	}
	targets := bySrc[matchedSrcID]
	for i := range targets {
		t := &targets[i]
		isChina := model.IsChinaISPTarget(*t)
		if isChina && !allowChina {
			continue
		}
		if !chinaICMPEnabled && model.IsChinaISPICMPTarget(*t) {
			continue
		}
		if !isChina && !allowGlobal {
			continue
		}
		if !isPublicTargetAllowedForSource(*t, matchedSrcID, env.pubCfg, hostMap, env.globalSrcSet) {
			continue
		}
		if publicTargetID(t.ID, string(t.RouteMode), t.RelayHostID) == pubTargetID {
			if protocolFilter != "" && !strings.EqualFold(string(t.Protocol), protocolFilter) {
				continue
			}
			if family != "" && !strings.EqualFold(t.AddressFamily, family) {
				continue
			}
			cp := *t
			return &cp, nil
		}
	}
	if allowGlobal && env.pubCfg.ShowMeshInPublic {
		// 仅在公开策略开启 ShowMeshInPublic、该源允许公开全球网络且对端主机已显式授权展示时，允许查询反向镜像目标（G2）
		inTargets := byDst[matchedSrcID]
		for i := range inTargets {
			t := &inTargets[i]
			if !isPublicTargetAllowedForSource(*t, matchedSrcID, env.pubCfg, hostMap, env.globalSrcSet) {
				continue
			}
			if publicTargetID(t.ID, string(t.RouteMode), t.RelayHostID) == pubTargetID {
				if protocolFilter != "" && !strings.EqualFold(string(t.Protocol), protocolFilter) {
					continue
				}
				if family != "" && !strings.EqualFold(t.AddressFamily, family) {
					continue
				}
				cp := *t
				return &cp, nil
			}
		}
	}
	return nil, nil
}

func projectPublicSeriesSamples(raw []model.NetProbeSample) []model.PublicNetSeriesSampleDTO {
	out := make([]model.PublicNetSeriesSampleDTO, 0, len(raw))
	for _, sm := range raw {
		out = append(out, model.PublicNetSeriesSampleDTO{
			TimestampMs:  sm.TimestampMs,
			SentCount:    sm.SentCount,
			SuccessCount: sm.SuccessCount,
			TimeoutCount: sm.TimeoutCount,
			LossPct:      sm.LossPct,
			StatusCode:   sm.StatusCode,
			MinMs:        sm.MinMs,
			MeanMs:       sm.MeanMs,
			P50Ms:        sm.P50Ms,
			MaxMs:        sm.MaxMs,
			P95Ms:        sm.P95Ms,
			StdDevMs:     sm.StdDevMs,
			RawSamplesMs: sm.RawSamplesMs,
			HistBuckets:  sm.HistBuckets,
		})
	}
	return out
}

func clampPublicSeriesWindow(fromMs, toMs int64, maxPoints int) (int64, int64, int, int64) {
	nowMs := time.Now().UTC().UnixMilli()
	fromMs, toMs, maxPoints = clampPublicSeriesWindowAt(fromMs, toMs, maxPoints, nowMs)
	return fromMs, toMs, maxPoints, nowMs
}

func clampPublicSeriesWindowAt(fromMs, toMs int64, maxPoints int, nowMs int64) (int64, int64, int) {
	if toMs <= 0 || toMs > nowMs+60_000 {
		toMs = nowMs
	}
	if fromMs <= 0 || fromMs >= toMs {
		fromMs = toMs - 6*3600*1000
	}
	// 限制游客最大查询跨度 72 小时、最多 720 点，保护服务端资源
	if toMs-fromMs > 72*3600*1000 {
		fromMs = toMs - 72*3600*1000
	}
	if maxPoints <= 0 || maxPoints > 720 {
		maxPoints = 720
	}
	return fromMs, toMs, maxPoints
}

func (s *Service) publicNetSeriesCacheKey(env *publicSeriesResolveEnv, tgt *model.NetProbeTarget, fromMs, toMs int64, maxPoints int, includeMeta, eligible bool) string {
	if s == nil || s.Metrics == nil || tgt == nil || !isAlignedSeriesWindow15s(fromMs, toMs) {
		return ""
	}
	return fmt.Sprintf("pub|%d|%v|%v|%v|%s|%d|%s|%s|%s|%s|%s|%s|%d|%d|%d|%v",
		env.curGen,
		env.probeSettings.ChinaISPICMPEnabled,
		env.showNetAlerts,
		eligible,
		env.probeSettings.AnomalySensitivity,
		s.Metrics.HostNetWriteGen(tgt.SourceHostID),
		tgt.SourceHostID,
		tgt.ID,
		strings.ToLower(string(tgt.Protocol)),
		strings.ToLower(tgt.AddressFamily),
		strings.ToLower(string(tgt.RouteMode)),
		tgt.RelayHostID,
		fromMs,
		toMs,
		maxPoints,
		includeMeta,
	)
}

func buildPublicSeriesMetaDTO(sampled []model.NetProbeSample, base linkBaseline, incidents []model.NetIncidentSpanDTO) *model.PublicNetSeriesMetaDTO {
	out := &model.PublicNetSeriesMetaDTO{
		Samples:        projectPublicSeriesSamples(sampled),
		BaselineSource: base.Source,
		Incidents:      incidents,
	}
	if base.P50Ms > 0 {
		out.BaselineP50Ms = round2(base.P50Ms)
		out.BaselineMADMs = round2(base.MADMs)
		out.BaselineJitterMs = round2(base.JitterMs)
		out.BaselineLossPct = round2(base.LossPct)
	}
	return out
}

type publicNetSeriesTask struct {
	target      *model.NetProbeTarget
	fromMs      int64
	toMs        int64
	maxPoints   int
	includeMeta bool
	eligible    bool
	base        linkBaseline
	cacheKey    string
	val         any
	err         error
	done        bool
}

func (s *Service) executePublicNetSeriesTask(env *publicSeriesResolveEnv, tk *publicNetSeriesTask, nowMs int64) (any, error) {
	run := func() (any, error) {
		t := tk.target
		if !tk.includeMeta {
			raw, err := s.Metrics.QueryNetProbeSeries(
				t.SourceHostID,
				t.ID,
				string(t.Protocol),
				t.AddressFamily,
				string(t.RouteMode),
				tk.fromMs,
				tk.toMs,
				tk.maxPoints,
			)
			if err != nil {
				return nil, err
			}
			return projectPublicSeriesSamples(raw), nil
		}
		base := tk.base
		if base.Source != "insufficient" && !tk.eligible {
			sampled, err := s.Metrics.QueryNetProbeSeries(
				t.SourceHostID,
				t.ID,
				string(t.Protocol),
				t.AddressFamily,
				string(t.RouteMode),
				tk.fromMs,
				tk.toMs,
				tk.maxPoints,
			)
			if err != nil {
				return nil, err
			}
			return buildPublicSeriesMetaDTO(sampled, base, nil), nil
		}
		full, err := s.Metrics.QueryNetProbeSeriesFull(
			t.SourceHostID,
			t.ID,
			string(t.Protocol),
			t.AddressFamily,
			string(t.RouteMode),
			tk.fromMs,
			tk.toMs,
		)
		if err != nil {
			return nil, err
		}
		if base.Source == "insufficient" && len(full) > 0 {
			if fb := ComputeLinkBaseline(buildRollup5mFromSamples(full), nowMs); fb.Source != "insufficient" || (fb.ChronicUnreachable && !base.ChronicUnreachable) {
				base = fb
			}
		}
		var incidents []model.NetIncidentSpanDTO
		if tk.eligible {
			allowOngoing := tk.toMs >= nowMs-10*60*1000
			incidents = DetectNetIncidentsWithSensitivity(full, base, allowOngoing, env.probeSettings.AnomalySensitivity)
		}
		sampled := storage.DownsampleNetSamples(full, tk.maxPoints)
		return buildPublicSeriesMetaDTO(sampled, base, incidents), nil
	}
	if tk.cacheKey != "" {
		return s.netSeriesCache.Do(tk.cacheKey, run)
	}
	return run()
}

// GetPublicNetworkSeries 为游客门户提供严格脱敏的只读延迟历史序列（仅接受授权源的脱敏 public_id，剥离 IP/内部 ID）。
func (s *Service) GetPublicNetworkSeries(sourcePublicID, pubTargetID, protocolFilter, family string, fromMs, toMs int64, maxPoints int) ([]model.PublicNetSeriesSampleDTO, error) {
	s.markPublicAccess()
	env := s.newPublicSeriesResolveEnv()
	matchedTarget, err := s.resolvePublicSeriesTargetWithEnv(env, sourcePublicID, pubTargetID, protocolFilter, family)
	if err != nil {
		return nil, err
	}
	if matchedTarget == nil || s.Metrics == nil {
		return []model.PublicNetSeriesSampleDTO{}, nil
	}
	fromMs, toMs, maxPoints, nowMs := clampPublicSeriesWindow(fromMs, toMs, maxPoints)
	tk := &publicNetSeriesTask{
		target:    matchedTarget,
		fromMs:    fromMs,
		toMs:      toMs,
		maxPoints: maxPoints,
		cacheKey:  s.publicNetSeriesCacheKey(env, matchedTarget, fromMs, toMs, maxPoints, false, false),
	}
	val, err := s.executePublicNetSeriesTask(env, tk, nowMs)
	if err != nil {
		return nil, err
	}
	return val.([]model.PublicNetSeriesSampleDTO), nil
}

// GetPublicNetworkSeriesWithMeta 为游客门户提供带 24h 基线与权威异常区段的脱敏延迟序列包络（incidents 在降采样前基于全量样本计算）。
func (s *Service) GetPublicNetworkSeriesWithMeta(sourcePublicID, pubTargetID, protocolFilter, family string, fromMs, toMs int64, maxPoints int) (*model.PublicNetSeriesMetaDTO, error) {
	s.markPublicAccess()
	env := s.newPublicSeriesResolveEnv()
	matchedTarget, err := s.resolvePublicSeriesTargetWithEnv(env, sourcePublicID, pubTargetID, protocolFilter, family)
	if err != nil {
		return nil, err
	}
	if matchedTarget == nil || s.Metrics == nil {
		return &model.PublicNetSeriesMetaDTO{
			Samples:   []model.PublicNetSeriesSampleDTO{},
			Incidents: []model.NetIncidentSpanDTO{},
		}, nil
	}
	fromMs, toMs, maxPoints, nowMs := clampPublicSeriesWindow(fromMs, toMs, maxPoints)
	base, _ := s.lookupHostBaseline(
		matchedTarget.SourceHostID,
		matchedTarget.ID,
		string(matchedTarget.Protocol),
		matchedTarget.AddressFamily,
		string(matchedTarget.RouteMode),
		matchedTarget.RelayHostID,
		nowMs,
	)
	eligible := env.showNetAlerts &&
		s.isSeriesLinkAlertEligibleWithHints(matchedTarget.SourceHostID, matchedTarget.ID, matchedTarget.AddressFamily, env.probeSettings, matchedTarget, nil)
	tk := &publicNetSeriesTask{
		target:      matchedTarget,
		fromMs:      fromMs,
		toMs:        toMs,
		maxPoints:   maxPoints,
		includeMeta: true,
		eligible:    eligible,
		base:        base,
		cacheKey:    s.publicNetSeriesCacheKey(env, matchedTarget, fromMs, toMs, maxPoints, true, eligible),
	}
	val, err := s.executePublicNetSeriesTask(env, tk, nowMs)
	if err != nil {
		return nil, err
	}
	return val.(*model.PublicNetSeriesMetaDTO), nil
}

// QueryPublicNetworkSeriesBatch 批量查询游客端严格脱敏的网络延迟时序（上限 48 条，入口预加载配置与索引、逐项独立鉴权、对齐窗短缓存与同源 IN 合批流式读取）。
func (s *Service) QueryPublicNetworkSeriesBatch(items []PublicNetSeriesBatchItem) (map[string]any, error) {
	if len(items) > MaxBatchSeriesItems {
		return nil, fmt.Errorf("%w: batch items exceed limit %d", ErrBadRequest, MaxBatchSeriesItems)
	}
	s.markPublicAccess()
	results := make(map[string]any, len(items))
	if len(items) == 0 {
		return results, nil
	}
	env := s.newPublicSeriesResolveEnv()
	nowMs := time.Now().UTC().UnixMilli()

	type slot struct {
		key     string
		val     any
		taskIdx int
	}
	type pubDedupKey struct {
		srcID       string
		targetID    string
		proto       string
		family      string
		routeMode   string
		relayID     string
		fromMs      int64
		toMs        int64
		maxPoints   int
		includeMeta bool
	}
	slots := make([]slot, len(items))
	tasks := make([]*publicNetSeriesTask, 0, len(items))
	dedupIdx := make(map[pubDedupKey]int, len(items))
	var hostMapForMeta map[string]model.Host

	for i, req := range items {
		srcPub := strings.TrimSpace(req.SourcePublicID)
		tgtPub := strings.TrimSpace(req.PublicTargetID)
		reqProto := strings.TrimSpace(req.Protocol)
		reqFam := strings.TrimSpace(req.Family)
		k := strings.TrimSpace(req.Key)
		if k == "" {
			k = fmt.Sprintf("%s::%s::%s::%s", srcPub, tgtPub, reqProto, reqFam)
		}
		slots[i] = slot{key: k, taskIdx: -1}
		if srcPub == "" || tgtPub == "" {
			slots[i].val = map[string]string{"error": "source_public_id 和 public_target_id 不能为空"}
			continue
		}
		matchedTarget, err := s.resolvePublicSeriesTargetWithEnv(env, srcPub, tgtPub, reqProto, reqFam)
		if err != nil {
			msg := "query failed"
			if errors.Is(err, ErrForbidden) {
				msg = "forbidden"
			}
			slots[i].val = map[string]string{"error": msg}
			continue
		}
		if matchedTarget == nil || s.Metrics == nil {
			if req.IncludeMeta {
				slots[i].val = &model.PublicNetSeriesMetaDTO{
					Samples:   []model.PublicNetSeriesSampleDTO{},
					Incidents: []model.NetIncidentSpanDTO{},
				}
			} else {
				slots[i].val = []model.PublicNetSeriesSampleDTO{}
			}
			continue
		}
		fromMs, toMs := req.FromMs, req.ToMs
		if fromMs == 0 && toMs == 0 && req.Hours > 0 {
			h := req.Hours
			if h > 72 {
				h = 72
			}
			toMs = nowMs
			fromMs = nowMs - int64(h*float64(time.Hour/time.Millisecond))
		}
		fromMs, toMs, maxPts := clampPublicSeriesWindowAt(fromMs, toMs, req.MaxPoints, nowMs)
		dk := pubDedupKey{
			srcID:       matchedTarget.SourceHostID,
			targetID:    matchedTarget.ID,
			proto:       strings.ToLower(string(matchedTarget.Protocol)),
			family:      strings.ToLower(matchedTarget.AddressFamily),
			routeMode:   strings.ToLower(string(matchedTarget.RouteMode)),
			relayID:     matchedTarget.RelayHostID,
			fromMs:      fromMs,
			toMs:        toMs,
			maxPoints:   maxPts,
			includeMeta: req.IncludeMeta,
		}
		if ti, exists := dedupIdx[dk]; exists {
			slots[i].taskIdx = ti
			continue
		}
		var base linkBaseline
		var eligible bool
		if req.IncludeMeta {
			base, _ = s.lookupHostBaseline(
				matchedTarget.SourceHostID,
				matchedTarget.ID,
				string(matchedTarget.Protocol),
				matchedTarget.AddressFamily,
				string(matchedTarget.RouteMode),
				matchedTarget.RelayHostID,
				nowMs,
			)
			var hostHint *model.Host
			if env.showNetAlerts && env.probeSettings.AnomalyPremiumThreeISPOnly {
				if hostMapForMeta == nil {
					hostMapForMeta = s.ensurePublicEnvHosts(env)
				}
				if h, ok := hostMapForMeta[matchedTarget.SourceHostID]; ok {
					cp := h
					hostHint = &cp
				}
			}
			eligible = env.showNetAlerts &&
				s.isSeriesLinkAlertEligibleWithHints(matchedTarget.SourceHostID, matchedTarget.ID, matchedTarget.AddressFamily, env.probeSettings, matchedTarget, hostHint)
		}
		ck := s.publicNetSeriesCacheKey(env, matchedTarget, fromMs, toMs, maxPts, req.IncludeMeta, eligible)
		tk := &publicNetSeriesTask{
			target:      matchedTarget,
			fromMs:      fromMs,
			toMs:        toMs,
			maxPoints:   maxPts,
			includeMeta: req.IncludeMeta,
			eligible:    eligible,
			base:        base,
			cacheKey:    ck,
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

	// 同 (sourceHostID, fromMs, toMs, routeMode) 下 >=2 个直连非 diag_* 目标合批调用 StreamNetProbeRaw（SQL target_id IN 下推），
	// 仅对降采样保留点延迟解码 RawSamplesBlob。
	type pubGroupKey struct {
		srcID     string
		fromMs    int64
		toMs      int64
		routeMode string
	}
	groups := make(map[pubGroupKey][]*publicNetSeriesTask)
	var singles []*publicNetSeriesTask
	for _, tk := range tasks {
		if tk.done {
			continue
		}
		t := tk.target
		if t.RouteMode == model.RouteRelay || t.RelayHostID != "" || strings.HasPrefix(t.ID, "diag_") || t.Protocol == "" || t.AddressFamily == "" {
			singles = append(singles, tk)
			continue
		}
		gk := pubGroupKey{
			srcID:     t.SourceHostID,
			fromMs:    tk.fromMs,
			toMs:      tk.toMs,
			routeMode: string(t.RouteMode),
		}
		groups[gk] = append(groups[gk], tk)
	}
	type pubMergedGroup struct {
		key          pubGroupKey
		targetIDs    []string
		commonProto  string
		commonFamily string
		tasks        []*publicNetSeriesTask
	}
	var merged []*pubMergedGroup
	for gk, list := range groups {
		tidSet := make(map[string]struct{}, len(list))
		for _, tk := range list {
			tidSet[tk.target.ID] = struct{}{}
		}
		if len(tidSet) < 2 {
			singles = append(singles, list...)
			continue
		}
		tids := make([]string, 0, len(tidSet))
		for tid := range tidSet {
			tids = append(tids, tid)
		}
		commonProto := string(list[0].target.Protocol)
		commonFamily := list[0].target.AddressFamily
		for _, tk := range list[1:] {
			if commonProto != "" && commonProto != string(tk.target.Protocol) {
				commonProto = ""
			}
			if commonFamily != "" && commonFamily != tk.target.AddressFamily {
				commonFamily = ""
			}
		}
		merged = append(merged, &pubMergedGroup{
			key:          gk,
			targetIDs:    tids,
			commonProto:  commonProto,
			commonFamily: commonFamily,
			tasks:        list,
		})
	}

	type pubBucketKey struct {
		targetID string
		proto    string
		family   string
	}
	runBounded(len(merged), 6, func(i int) {
		mg := merged[i]
		buckets := make(map[pubBucketKey][]model.NetProbeSample, len(mg.targetIDs))
		err := s.Metrics.StreamNetProbeRaw(mg.key.srcID, mg.targetIDs, mg.commonProto, mg.commonFamily, mg.key.routeMode, true, mg.key.fromMs, mg.key.toMs, func(row storage.NetProbeAggRow) {
			if row.RelayHostID != "" {
				return
			}
			bk := pubBucketKey{
				targetID: row.TargetID,
				proto:    strings.ToLower(string(row.Protocol)),
				family:   strings.ToLower(row.Family),
			}
			buckets[bk] = append(buckets[bk], aggRowToNetProbeSample(mg.key.srcID, row))
		})
		if err != nil {
			for _, tk := range mg.tasks {
				tk.err = err
				tk.done = true
			}
			return
		}
		for bk, rows := range buckets {
			if len(rows) > 1 {
				sort.Slice(rows, func(a, b int) bool { return rows[a].TimestampMs < rows[b].TimestampMs })
				buckets[bk] = rows
			}
		}
		for _, tk := range mg.tasks {
			t := tk.target
			bk := pubBucketKey{
				targetID: t.ID,
				proto:    strings.ToLower(string(t.Protocol)),
				family:   strings.ToLower(t.AddressFamily),
			}
			rows := buckets[bk]
			if !tk.includeMeta {
				sampled := storage.DownsampleNetSamples(rows, tk.maxPoints)
				hydratePublicSeriesSamples(sampled)
				tk.val = projectPublicSeriesSamples(sampled)
			} else if tk.base.Source != "insufficient" && !tk.eligible {
				sampled := storage.DownsampleNetSamples(rows, tk.maxPoints)
				hydratePublicSeriesSamples(sampled)
				tk.val = buildPublicSeriesMetaDTO(sampled, tk.base, nil)
			} else {
				base := tk.base
				if base.Source == "insufficient" && len(rows) > 0 {
					if fb := ComputeLinkBaseline(buildRollup5mFromSamples(rows), nowMs); fb.Source != "insufficient" || (fb.ChronicUnreachable && !base.ChronicUnreachable) {
						base = fb
					}
				}
				var incidents []model.NetIncidentSpanDTO
				if tk.eligible {
					allowOngoing := tk.toMs >= nowMs-10*60*1000
					incidents = DetectNetIncidentsWithSensitivity(rows, base, allowOngoing, env.probeSettings.AnomalySensitivity)
				}
				sampled := storage.DownsampleNetSamples(rows, tk.maxPoints)
				hydratePublicSeriesSamples(sampled)
				tk.val = buildPublicSeriesMetaDTO(sampled, base, incidents)
			}
			tk.done = true
			if tk.cacheKey != "" {
				s.netSeriesCache.Set(tk.cacheKey, tk.val)
			}
		}
	})

	runBounded(len(singles), 6, func(i int) {
		tk := singles[i]
		tk.val, tk.err = s.executePublicNetSeriesTask(env, tk, nowMs)
		tk.done = true
	})

	for _, sl := range slots {
		if sl.taskIdx < 0 {
			results[sl.key] = sl.val
			continue
		}
		tk := tasks[sl.taskIdx]
		if tk.err != nil {
			msg := "query failed"
			if errors.Is(tk.err, ErrForbidden) {
				msg = "forbidden"
			}
			results[sl.key] = map[string]string{"error": msg}
			continue
		}
		results[sl.key] = tk.val
	}
	return results, nil
}
