package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hostmoon/internal/server/domain"
	"hostmoon/internal/server/nettrace"
	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

type cachedNetTraces struct {
	gen      uint64
	items    []model.NetTraceRecord
	cachedAt time.Time
}

const (
	netTraceCacheTTL        = 30 * time.Second
	maxNetTraceCacheEntries = 64
)

func (s *Servers) getCachedLatestNetTraces(sourceID string) ([]model.NetTraceRecord, error) {
	gen := s.svc.Meta.TraceGen()
	s.traceCacheMu.RLock()
	if ent, ok := s.traceCache[sourceID]; ok && ent.gen == gen && time.Since(ent.cachedAt) < netTraceCacheTTL {
		items := ent.items
		s.traceCacheMu.RUnlock()
		return items, nil
	}
	s.traceCacheMu.RUnlock()

	items, err := s.svc.Meta.ListLatestNetTraces(sourceID)
	if err != nil {
		return nil, err
	}
	geoOverrides, _ := s.svc.Meta.GetIPGeoOverrideMap()
	hosts, _ := s.svc.Meta.ListHosts()
	hostMap := make(map[string]model.Host, len(hosts))
	for _, h := range hosts {
		hostMap[h.ID] = h
	}
	enriched := make([]model.NetTraceRecord, 0, len(items))
	for _, it := range items {
		if h, ok := hostMap[it.SourceHostID]; ok {
			it.SourceHostName = h.Name
			if len(it.Hops) > 0 && len(geoOverrides) > 0 {
				it.Hops = model.ApplyIPGeoOverrides(it.Hops, geoOverrides)
			}
			if it.Success && len(it.Hops) > 0 {
				it.Waypoints = model.ExtractTraceWaypoints(h.Lat, h.Lon, it.IATA, it.Hops)
			}
		} else if len(it.Hops) > 0 && len(geoOverrides) > 0 {
			it.Hops = model.ApplyIPGeoOverrides(it.Hops, geoOverrides)
		}
		enriched = append(enriched, it)
	}

	if s.svc.Meta.TraceGen() == gen {
		s.traceCacheMu.Lock()
		if s.traceCache == nil {
			s.traceCache = make(map[string]cachedNetTraces)
		}
		if len(s.traceCache) >= maxNetTraceCacheEntries {
			now := time.Now()
			for k, v := range s.traceCache {
				if v.gen != gen || now.Sub(v.cachedAt) >= netTraceCacheTTL {
					delete(s.traceCache, k)
				}
			}
			if len(s.traceCache) >= maxNetTraceCacheEntries {
				clear(s.traceCache)
			}
		}
		s.traceCache[sourceID] = cachedNetTraces{
			gen:      gen,
			items:    enriched,
			cachedAt: time.Now(),
		}
		s.traceCacheMu.Unlock()
	}
	return enriched, nil
}

// handleNetTraces 查询中国四网最新路由追踪结果与当前源节点执行状态。
// GET /api/v1/network/traces?source_host_id=...
func (s *Servers) handleNetTraces(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.svc.Authorize(caller, model.ScopeReadOnly); err != nil {
		writeResult(w, nil, err)
		return
	}
	sourceID := strings.TrimSpace(r.URL.Query().Get("source_host_id"))
	if sourceID != "" {
		if err := s.svc.Authorize(caller, model.ScopeReadOnly, sourceID); err != nil {
			writeResult(w, nil, err)
			return
		}
	}
	items, err := s.getCachedLatestNetTraces(sourceID)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	filtered := items
	if caller.IsHostScoped() {
		hosts, _ := s.svc.Meta.ListHosts()
		hostMap := make(map[string]model.Host, len(hosts))
		for _, h := range hosts {
			hostMap[h.ID] = h
		}
		filtered = make([]model.NetTraceRecord, 0, len(items))
		for _, it := range items {
			h, ok := hostMap[it.SourceHostID]
			if !ok || !caller.CanAccessHost(h) {
				continue
			}
			filtered = append(filtered, it)
		}
	}

	var runStatus nettrace.RunStatus
	var cfg model.TraceScheduleConfig
	if s.svc.Traces != nil {
		runStatus = s.svc.Traces.GetRunStatus(sourceID)
		cfg = s.svc.Traces.GetConfig()
	}
	writeJSONWithWeakETag(w, r, map[string]any{
		"items":      filtered,
		"run_status": runStatus,
		"config":     cfg,
	})
}

// handleNetTraceHistory 查询某源节点到指定城市/运营商/协议族的路由留存历史（含逐跳详情）。
// GET /api/v1/network/traces/history?source_host_id=&iata=&isp=&family=&limit=30
func (s *Servers) handleNetTraceHistory(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sourceID := strings.TrimSpace(r.URL.Query().Get("source_host_id"))
	if sourceID != "" {
		if err := s.svc.Authorize(caller, model.ScopeReadOnly, sourceID); err != nil {
			writeResult(w, nil, err)
			return
		}
	} else if err := s.svc.Authorize(caller, model.ScopeReadOnly); err != nil {
		writeResult(w, nil, err)
		return
	}

	iata := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("iata")))
	isp := strings.TrimSpace(r.URL.Query().Get("isp"))
	family := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("family")))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 30
	}

	items, err := s.svc.Meta.ListNetTraceHistory(sourceID, iata, isp, family, limit)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	geoOverrides, _ := s.svc.Meta.GetIPGeoOverrideMap()
	hosts, _ := s.svc.Meta.ListHosts()
	hostMap := make(map[string]model.Host, len(hosts))
	for _, h := range hosts {
		hostMap[h.ID] = h
	}
	out := make([]model.NetTraceRecord, 0, len(items))
	for _, it := range items {
		h, ok := hostMap[it.SourceHostID]
		if !ok {
			if caller.IsHostScoped() {
				continue
			}
		} else {
			if caller.IsHostScoped() && !caller.CanAccessHost(h) {
				continue
			}
			it.SourceHostName = h.Name
		}
		if len(it.Hops) > 0 && len(geoOverrides) > 0 {
			it.Hops = model.ApplyIPGeoOverrides(it.Hops, geoOverrides)
		}
		if ok && it.Success && len(it.Hops) > 0 {
			it.Waypoints = model.ExtractTraceWaypoints(h.Lat, h.Lon, it.IATA, it.Hops)
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// handleNetTraceRun 手动触发单线或全量四网 NextTrace 路由追踪。
// POST /api/v1/network/traces/run
func (s *Servers) handleNetTraceRun(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.svc.Traces == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "路由追踪服务未初始化"})
		return
	}
	var req struct {
		SourceHostID string `json:"source_host_id"`
		IATA         string `json:"iata"`
		ISP          string `json:"isp"`
		Family       string `json:"family"`
		All          bool   `json:"all"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
		return
	}
	req.SourceHostID = strings.TrimSpace(req.SourceHostID)
	if req.SourceHostID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "source_host_id 不能为空"})
		return
	}
	if err := s.svc.Authorize(caller, model.ScopeOpsStandard, req.SourceHostID); err != nil {
		writeResult(w, nil, err)
		return
	}

	if req.All || (strings.TrimSpace(req.IATA) == "" && strings.TrimSpace(req.ISP) == "") {
		st, err := s.svc.Traces.StartHostTraceAsync(req.SourceHostID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.run_all", req.SourceHostID, st.Message, "ok")
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted":   true,
			"run_status": st,
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	rec, err := s.svc.Traces.TraceSingle(ctx, req.SourceHostID, req.IATA, req.ISP, req.Family)
	if err != nil && rec == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if rec != nil && len(rec.Hops) > 0 {
		if geoOverrides, gErr := s.svc.Meta.GetIPGeoOverrideMap(); gErr == nil && len(geoOverrides) > 0 {
			rec.Hops = model.ApplyIPGeoOverrides(rec.Hops, geoOverrides)
		}
		if h, hErr := s.svc.Meta.GetHost(req.SourceHostID); hErr == nil && h != nil && rec.Success {
			rec.Waypoints = model.ExtractTraceWaypoints(h.Lat, h.Lon, rec.IATA, rec.Hops)
		}
	}
	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.run_single", req.SourceHostID, req.IATA+"/"+req.ISP+"/"+req.Family, "ok")
	writeJSON(w, http.StatusOK, map[string]any{
		"record": rec,
	})
}

// handleNetTraceSetting 读取与更新平台级中国四网路由追踪采集频率策略。
// GET / PUT /api/v1/settings/net-trace
func (s *Servers) handleNetTraceSetting(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if s.svc.Traces == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "路由追踪服务未初始化"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		if err := s.svc.Authorize(caller, model.ScopeReadOnly); err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, s.svc.Traces.GetConfig())
	case http.MethodPut:
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
			writeResult(w, nil, err)
			return
		}
		var cfg model.TraceScheduleConfig
		if err := decodeJSON(w, r, &cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
			return
		}
		saved, err := s.svc.Traces.SaveConfig(cfg)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		auditDetail := "updated nettrace config"
		if cfg.ClearAPIV4Token {
			auditDetail = "updated nettrace config (cleared api_v4_token)"
		} else if strings.TrimSpace(cfg.APIV4Token) != "" {
			auditDetail = "updated nettrace config (updated api_v4_token)"
		}
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "settings.net_trace.update", "platform", auditDetail, "ok")
		writeJSON(w, http.StatusOK, saved)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleNetTraceTestV4 校验 NextTrace API v4 Token 连通性与剩余配额。
// POST /api/v1/settings/net-trace/test-v4
func (s *Servers) handleNetTraceTestV4(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.svc.Traces == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "路由追踪服务未初始化"})
		return
	}
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		writeResult(w, nil, err)
		return
	}
	var req struct {
		APIV4Token string `json:"api_v4_token"`
	}
	// 允许空请求体直接测试已保存的加密 Token
	if r.ContentLength != 0 {
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	res, _ := s.svc.Traces.TestAPIV4Token(ctx, req.APIV4Token)
	writeJSON(w, http.StatusOK, res)
}

// handleNetTraceNodesStatus 检测单个或全网节点的 NextTrace 安装状态与 API v4 版本能力。
// GET /api/v1/network/traces/nodes-status?host_id=...
func (s *Servers) handleNetTraceNodesStatus(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.svc.Traces == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "路由追踪服务未初始化"})
		return
	}
	hostID := strings.TrimSpace(r.URL.Query().Get("host_id"))
	var targets []model.Host
	if hostID != "" {
		if err := model.SafeHostID(hostID); err != nil {
			writeResult(w, nil, err)
			return
		}
		if err := s.svc.Authorize(caller, model.ScopeReadOnly, hostID); err != nil {
			writeResult(w, nil, err)
			return
		}
		h, err := s.svc.Meta.GetHost(hostID)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		targets = []model.Host{*h}
	} else {
		if err := s.svc.Authorize(caller, model.ScopeReadOnly); err != nil {
			writeResult(w, nil, err)
			return
		}
		all, err := s.svc.Meta.ListHosts()
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		targets = make([]model.Host, 0, len(all))
		for _, h := range all {
			if h.Status == model.HostStatusRetired || (h.Kind != "" && h.Kind != model.HostKindAgent) {
				continue
			}
			if caller.IsHostScoped() && !caller.CanAccessHost(h) {
				continue
			}
			targets = append(targets, h)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	items := s.svc.Traces.InspectHostsNextTrace(ctx, targets)
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleIPGeoOverrides 管理按 IP 绑定的人工地理位置标定更正（独立存储于 ip_geo_overrides，实时覆盖展示与 3D 地球坐标）。
// GET    /api/v1/network/geo-overrides
// PUT    /api/v1/network/geo-overrides   { ip, iata, location_text, lat?, lon? }
// DELETE /api/v1/network/geo-overrides?ip=...
func (s *Servers) handleIPGeoOverrides(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	switch r.Method {
	case http.MethodGet:
		if err := s.svc.Authorize(caller, model.ScopeReadOnly); err != nil {
			writeResult(w, nil, err)
			return
		}
		items, err := s.svc.Meta.ListIPGeoOverrides()
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items":        items,
			"iata_catalog": geo.ListTraceIATACatalog(),
		})
	case http.MethodPut, http.MethodPost:
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
			writeResult(w, nil, err)
			return
		}
		var req struct {
			IP           string   `json:"ip"`
			IATA         string   `json:"iata"`
			LocationText string   `json:"location_text"`
			Lat          *float64 `json:"lat,omitempty"`
			Lon          *float64 `json:"lon,omitempty"`
		}
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
			return
		}
		normIP, ok := model.NormalizeOverrideIP(req.IP)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请输入合法的 IPv4 或 IPv6 地址"})
			return
		}
		iata := strings.ToUpper(strings.TrimSpace(req.IATA))
		if len(iata) < 2 || len(iata) > 6 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "IATA 机场代码长度应为 2~6 位字母（如 PEK / SHA / HKG）"})
			return
		}
		for _, ch := range iata {
			if ch < 'A' || ch > 'Z' {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "IATA 机场代码仅允许英文字母（如 PEK / SHA / NRT）"})
				return
			}
		}
		locText := strings.TrimSpace(req.LocationText)
		if len([]rune(locText)) > 120 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "位置文字说明不能超过 120 个字符"})
			return
		}
		var lat, lon float64
		cLabel, cCode, cLat, cLon, found := geo.LookupIATACoord(iata)
		if found {
			iata = cCode
			lat, lon = cLat, cLon
		}
		if req.Lat != nil && req.Lon != nil && (*req.Lat != 0 || *req.Lon != 0) {
			if *req.Lat < -90 || *req.Lat > 90 || *req.Lon < -180 || *req.Lon > 180 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "自定义经纬度超出有效范围"})
				return
			}
			lat, lon = *req.Lat, *req.Lon
		} else if !found {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "内置坐标库未收录 IATA「" + iata + "」，请从候选列表中选择或补充经纬度",
			})
			return
		}
		if locText == "" {
			if cLabel != "" {
				locText = cLabel
			} else {
				locText = iata
			}
		}
		ov := &model.IPGeoOverride{
			IP:           normIP,
			IATA:         iata,
			LocationText: locText,
			Lat:          lat,
			Lon:          lon,
			UpdatedBy:    caller.Actor,
			UpdatedAt:    time.Now().UTC(),
		}
		if err := s.svc.Meta.UpsertIPGeoOverride(ov); err != nil {
			writeResult(w, nil, err)
			return
		}
		s.svc.InvalidatePublicCache()
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.geo_override.upsert", normIP, iata+" | "+locText, "ok")
		writeJSON(w, http.StatusOK, map[string]any{"override": ov})
	case http.MethodDelete:
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
			writeResult(w, nil, err)
			return
		}
		rawIP := strings.TrimSpace(r.URL.Query().Get("ip"))
		if rawIP == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少 ip 查询参数"})
			return
		}
		normIP, ok := model.NormalizeOverrideIP(rawIP)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的 IP 地址"})
			return
		}
		deleted, err := s.svc.Meta.DeleteIPGeoOverride(normIP)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		s.svc.InvalidatePublicCache()
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.geo_override.delete", normIP, "deleted="+strconv.FormatBool(deleted), "ok")
		writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "ip": normIP})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleGlobalTraceSettings 管理显式选择的直连链路，不更改常规互测或四网调度。
func (s *Servers) handleGlobalTraceSettings(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		var preview []string
		if q.Has("preview") || q.Has("public_egress_host_id") {
			if q.Get("preview") != "1" || len(q["preview"]) != 1 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "预览出口策略请指定 preview=1"})
				return
			}
			preview = append([]string{}, q["public_egress_host_id"]...)
		}
		view, err := s.svc.PreviewGlobalTraceSettings(r.Context(), caller, preview)
		writeResult(w, view, err)
	case http.MethodPut:
		var req domain.GlobalTraceUpdate
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "双向路由配置格式无效"})
			return
		}
		view, err := s.svc.UpdateGlobalTraceSettings(r.Context(), caller, req)
		writeResult(w, view, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleGlobalTraces(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	w.Header().Set("Cache-Control", "no-store")
	var req domain.GlobalTraceQuery
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		req.SourceHostID, req.TargetHostID, req.Family = q.Get("source_host_id"), q.Get("target_host_id"), q.Get("family")
		req.Limit, _ = strconv.Atoi(q.Get("limit"))
		view, err := s.svc.GetGlobalTraceHistory(r.Context(), caller, req)
		writeResult(w, view, err)
	case http.MethodPost:
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "双向路由请求格式无效"})
			return
		}
		resp, err := s.svc.RunGlobalTrace(caller, req)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusAccepted, resp)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handlePublicNetworkTraces(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	view, err := s.svc.PublicNetworkTraces(q.Get("source_public_id"), q.Get("public_target_id"))
	writeResult(w, view, err)
}
