package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"hostmoon/internal/server/domain"
	"hostmoon/pkg/model"
)

func (s *Servers) handleNetworkBackbone(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	proto := r.URL.Query().Get("proto")
	family := r.URL.Query().Get("family")
	fromMs, _ := strconv.ParseInt(r.URL.Query().Get("from_ms"), 10, 64)
	toMs, _ := strconv.ParseInt(r.URL.Query().Get("to_ms"), 10, 64)
	res, err := s.svc.GetNetworkBackbone(caller, proto, family, fromMs, toMs)
	writeResultWithWeakETag(w, r, res, err)
}

func (s *Servers) handleNetworkOverview(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	srcID := r.URL.Query().Get("source_host_id")
	if srcID != "" {
		if err := s.svc.Authorize(caller, model.ScopeReadOnly, srcID); err != nil {
			writeResult(w, nil, err)
			return
		}
	} else if caller.IsHostScoped() {
		if hosts, err := s.svc.Meta.ListHosts(); err == nil {
			for _, h := range hosts {
				if caller.CanAccessHost(h) && h.Modules.NetProbe {
					srcID = h.ID
					break
				}
			}
		}
		if srcID == "" {
			writeResult(w, nil, domain.ErrForbidden)
			return
		}
	}
	fromMs, toMs, err := parseTimeWindow(r, 6)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	// G4：仅对未显式传 from_ms/to_ms 的相对预设窗口将边界向上对齐到 15s（与 domain 对齐口径一致，不截断最新样本）；自定义窗口保留精确毫秒
	q := r.URL.Query()
	if q.Get("from_ms") == "" && q.Get("to_ms") == "" && toMs > fromMs {
		span := toMs - fromMs
		toMs = ((toMs + 15000 - 1) / 15000) * 15000
		fromMs = toMs - span
	}
	ov, err := s.svc.GetNetworkOverviewForCaller(
		caller,
		srcID,
		r.URL.Query().Get("protocol"),
		r.URL.Query().Get("family"),
		fromMs,
		toMs,
	)
	writeResultWithWeakETag(w, r, ov, err)
}

func (s *Servers) handleNetTargets(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		res, err := s.svc.NetworkTargets(caller, q.Get("source_host_id"), isTruthyQueryParam(q.Get("include_schedule")))
		writeResult(w, res, err)
	case http.MethodPost:
		var t model.NetProbeTarget
		if err := decodeJSON(w, r, &t); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		if err := s.svc.SaveNetProbeTarget(caller, &t); err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, 201, t)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleBatchDeleteNetTargets(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if len(req.IDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "ids are required"})
		return
	}
	if len(req.IDs) > 500 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "too many ids in a single batch (max 500)"})
		return
	}
	deleted, err := s.svc.DeleteNetProbeTargetsBatch(caller, req.IDs)
	writeResult(w, map[string]any{"deleted": deleted}, err)
}

func (s *Servers) handleNetTargetByID(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/network/targets/")
	switch r.Method {
	case http.MethodPut:
		var t model.NetProbeTarget
		if err := decodeJSON(w, r, &t); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		t.ID = id
		err := s.svc.SaveNetProbeTarget(caller, &t)
		writeResult(w, t, err)
	case http.MethodDelete:
		writeResult(w, map[string]any{"deleted": true}, s.svc.DeleteNetProbeTarget(caller, id))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handleNetSeries(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	srcID := r.URL.Query().Get("source_host_id")
	if err := model.SafeHostID(srcID); err != nil {
		writeResult(w, nil, err)
		return
	}
	if err := s.svc.Authorize(caller, model.ScopeReadOnly, srcID); err != nil {
		writeResult(w, nil, err)
		return
	}
	fromMs, toMs, err := parseTimeWindow(r, 6)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	maxPts, _ := strconv.Atoi(r.URL.Query().Get("max_points"))
	if maxPts <= 0 {
		maxPts = 1500
	}
	if maxPts > 3000 {
		maxPts = 3000
	}
	targetID := r.URL.Query().Get("target_id")
	includeMeta := isTruthyQueryParam(r.URL.Query().Get("include_meta"))
	querySrcID := srcID
	probeSettings, _ := s.svc.Meta.GetNetworkProbeSettings()
	reqProto := strings.TrimSpace(r.URL.Query().Get("protocol"))
	// 主键点查单个目标：兼容无向去重两两互测的反向镜像查询；同时在关闭「中国四网 ICMP 探测」时直接返回空序列
	if targetID != "" {
		if t, ok := s.svc.LookupNetProbeTarget(targetID); ok {
			if !probeSettings.ChinaISPICMPEnabled &&
				model.IsChinaISPTarget(*t) &&
				(t.Protocol == model.ProbeICMP || strings.EqualFold(reqProto, string(model.ProbeICMP))) {
				if includeMeta {
					writeJSONWithWeakETag(w, r, model.NetSeriesMetaDTO{
						Samples:   []model.NetProbeSample{},
						Incidents: []model.NetIncidentSpanDTO{},
					})
				} else {
					writeJSONWithWeakETag(w, r, []model.NetProbeSample{})
				}
				return
			}
			if t.SourceHostID != srcID && t.TargetHostID == srcID {
				if s.svc.Authorize(caller, model.ScopeReadOnly, t.SourceHostID) == nil {
					querySrcID = t.SourceHostID
				}
			}
		}
	}
	if includeMeta {
		meta, err := s.svc.GetNetworkSeriesWithMeta(
			querySrcID,
			targetID,
			r.URL.Query().Get("protocol"),
			r.URL.Query().Get("family"),
			r.URL.Query().Get("route_mode"),
			fromMs,
			toMs,
			maxPts,
		)
		writeResultWithWeakETag(w, r, meta, err)
		return
	}
	res, err := s.svc.Metrics.QueryNetProbeSeries(
		querySrcID,
		targetID,
		r.URL.Query().Get("protocol"),
		r.URL.Query().Get("family"),
		r.URL.Query().Get("route_mode"),
		fromMs,
		toMs,
		maxPts,
	)
	if err == nil {
		for i := range res {
			res[i].RawSamplesBlob = nil
		}
	}
	writeResultWithWeakETag(w, r, res, err)
}

func (s *Servers) handleNetSeriesBatch(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Items []domain.NetSeriesBatchItem `json:"items"`
	}
	const maxAdminBatchBodyBytes = 512 << 10
	if err := decodeJSONWithLimit(w, r, maxAdminBatchBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	results, err := s.svc.QueryNetSeriesBatchForCaller(caller, req.Items)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Servers) handleNetDiagnose(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		SourceHostID   string                 `json:"source_host_id"`
		TargetHostID   string                 `json:"target_host_id"`
		RelayHostID    string                 `json:"relay_host_id"`
		Protocol       model.ProbeProtocol    `json:"protocol"`
		Family         string                 `json:"family"`
		SegmentAFamily model.TransferIPFamily `json:"segment_a_family"`
		SegmentBFamily model.TransferIPFamily `json:"segment_b_family"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	sm, err := s.svc.DiagnoseRoute(r.Context(), caller, domain.DiagnoseRouteOptions{
		SourceHostID:   req.SourceHostID,
		TargetHostID:   req.TargetHostID,
		RelayHostID:    req.RelayHostID,
		Protocol:       req.Protocol,
		Family:         req.Family,
		SegmentAFamily: req.SegmentAFamily,
		SegmentBFamily: req.SegmentBFamily,
	})
	writeResult(w, sm, err)
}

func (s *Servers) handleSyncMeshTargets(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// 默认仅同步节点互测 TLS（无向去重、两节点共用），仅在显式传 include_tcp=true 时才附带 TCPing
	opts := domain.MeshSyncOptions{IncludeTCP: strings.EqualFold(r.URL.Query().Get("include_tcp"), "true")}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(w, r, &opts); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	rep, err := s.svc.SyncMesh(r.Context(), caller, opts)
	writeResult(w, rep, err)
}

func (s *Servers) handleEnableHostTCPMesh(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	hostID := strings.TrimPrefix(r.URL.Path, "/api/v1/network/tcp-mesh/")
	rep, err := s.svc.EnableHostTCPMesh(r.Context(), caller, hostID)
	writeResult(w, rep, err)
}

func (s *Servers) handleApplyChinaISP(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	srcID := strings.TrimPrefix(r.URL.Path, "/api/v1/network/china-isp/")
	added, updated, removed, err := s.svc.ApplyChinaISPTemplateChanges(caller, srcID)
	probeCfg, _ := s.svc.Meta.GetNetworkProbeSettings()
	writeResult(w, map[string]any{
		"added":                  added,
		"updated":                updated,
		"removed":                removed,
		"china_isp_icmp_enabled": probeCfg.ChinaISPICMPEnabled,
	}, err)
}

// handleNetworkProbeSetting 读取与更新网络探测策略，四网目标模板仅向全局管理员返回。
// GET / PUT /api/v1/settings/network-probe
func (s *Servers) handleNetworkProbeSetting(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	w.Header().Set("Cache-Control", "private, no-store")
	switch r.Method {
	case http.MethodGet:
		cfg, err := s.svc.GetNetworkProbeSettings(caller)
		writeResult(w, cfg, err)
	case http.MethodPut:
		var patch model.NetworkProbeSettingsPatch
		if err := decodeJSON(w, r, &patch); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error()})
			return
		}
		saved, provisioned, err := s.svc.PatchNetworkProbeSettings(caller, patch)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"china_isp_configured":           saved.ChinaISPConfigured,
			"china_isp_targets":              saved.ChinaISPTargets,
			"china_isp_icmp_enabled":         saved.ChinaISPICMPEnabled,
			"anomaly_premium_three_isp_only": saved.AnomalyPremiumThreeISPOnly,
			"anomaly_sensitivity":            saved.AnomalySensitivity,
			"default_source_host_id":         saved.DefaultSourceHostID,
			"updated_at":                     saved.UpdatedAt,
			"provisioned_icmp":               provisioned,
		})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Servers) handlePublicNetworkView(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	snap, err := s.svc.GetPublicSnapshot()
	if err != nil {
		if errors.Is(err, domain.ErrPublicSnapshotNotReady) {
			w.Header().Set("Retry-After", "1")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "public network initializing"})
			return
		}
		writeResult(w, nil, err)
		return
	}
	if snap == nil || snap.Summary == nil || !snap.Summary.Config.Enabled || !snap.Summary.Config.ShowNetworkTab {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "public network view unavailable"})
		return
	}
	srcPubID := strings.TrimSpace(r.URL.Query().Get("source_public_id"))
	if srcPubID == "" && len(snap.Summary.NetworkSources) > 0 {
		// 默认优先选首个带中国四网数据的观测源
		srcPubID = snap.Summary.NetworkSources[0].SourcePublicID
		for _, ns := range snap.Summary.NetworkSources {
			if ns.HasChinaISP {
				srcPubID = ns.SourcePublicID
				break
			}
		}
	}
	if payload, ok := snap.NetworkPayload(srcPubID); ok && len(payload.Raw) > 0 {
		writePublicEncodedPayload(w, r, payload)
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"error": "public network source not found"})
}

func (s *Servers) handlePublicNetworkSeries(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	srcPubID := strings.TrimSpace(q.Get("source_public_id"))
	tgtPubID := strings.TrimSpace(q.Get("public_target_id"))
	proto := strings.TrimSpace(q.Get("protocol"))
	fam := strings.TrimSpace(q.Get("family"))
	fromMs, _ := strconv.ParseInt(q.Get("from_ms"), 10, 64)
	toMs, _ := strconv.ParseInt(q.Get("to_ms"), 10, 64)
	maxPts, _ := strconv.Atoi(q.Get("max_points"))
	if isTruthyQueryParam(q.Get("include_meta")) {
		meta, err := s.svc.GetPublicNetworkSeriesWithMeta(srcPubID, tgtPubID, proto, fam, fromMs, toMs, maxPts)
		writeResult(w, meta, err)
		return
	}
	list, err := s.svc.GetPublicNetworkSeries(srcPubID, tgtPubID, proto, fam, fromMs, toMs, maxPts)
	writeResult(w, list, err)
}

func (s *Servers) handlePublicNetworkSeriesBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Items []domain.PublicNetSeriesBatchItem `json:"items"`
	}
	const maxPublicBatchBodyBytes = 256 << 10
	if err := decodeJSONWithLimit(w, r, maxPublicBatchBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	results, err := s.svc.QueryPublicNetworkSeriesBatch(req.Items)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}
