package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"hostmoon/internal/server/domain"
	"hostmoon/pkg/model"
)

func probeTargetSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "upsert 新增或更新完整探测目标。外部目标填写地址，TCP/TLS 还须明确端口。纳管节点互测可指定 target_host_id。",
		"required":    []string{"source_host_id", "protocol"},
		"properties": map[string]any{
			"id":                map[string]any{"type": "string", "description": "已有目标 ID，新增时省略"},
			"name":              map[string]any{"type": "string", "description": "目标名称"},
			"source_host_id":    map[string]any{"type": "string", "minLength": 1, "description": "观测源主机 ID"},
			"target_host_id":    map[string]any{"type": "string", "description": "纳管目标主机 ID，手工外部目标留空"},
			"target_addr":       map[string]any{"type": "string", "description": "手工外部目标必填的域名或 IP 地址"},
			"target_port":       map[string]any{"type": "integer", "minimum": 0, "maximum": 65535, "description": "手工 TCP/TLS 目标必填 1–65535，ICMP 省略或填 0"},
			"protocol":          map[string]any{"type": "string", "enum": []string{"tcp", "tls", "icmp"}, "description": "探测协议"},
			"accept_rst":        map[string]any{"type": "boolean", "description": "仅 TCP，是否将 RST 视为有效响应"},
			"address_family":    map[string]any{"type": "string", "enum": []string{"ipv4", "ipv6"}, "description": "探测地址族"},
			"route_mode":        map[string]any{"type": "string", "enum": []string{"direct", "relay"}, "description": "直连或中继，只有 TLS 可选中继"},
			"relay_host_id":     map[string]any{"type": "string", "description": "中继模式必填的中继主机 ID"},
			"category":          map[string]any{"type": "string", "enum": []string{"global", "china_isp", "mesh", "custom"}, "description": "目标分类"},
			"region":            map[string]any{"type": "string", "description": "目标区域"},
			"iata":              map[string]any{"type": "string", "description": "目标城市 IATA 代码"},
			"isp":               map[string]any{"type": "string", "description": "目标运营商"},
			"send_interval_sec": map[string]any{"type": "integer", "description": "探测间隔，单位秒"},
			"report_period_sec": map[string]any{"type": "integer", "description": "汇总上报周期，单位秒"},
			"packets_per_round": map[string]any{"type": "integer", "description": "每轮探测包数"},
			"timeout_ms":        map[string]any{"type": "integer", "description": "超时时间，单位毫秒"},
			"enabled":           map[string]any{"type": "boolean", "description": "是否启用探测"},
		},
		"anyOf": []map[string]any{
			{"required": []string{"target_host_id"}, "properties": map[string]any{"target_host_id": map[string]any{"minLength": 1}}},
			{"required": []string{"target_addr"}, "properties": map[string]any{"target_addr": map[string]any{"minLength": 1}, "protocol": map[string]any{"const": "icmp"}}},
			{"required": []string{"target_addr", "target_port"}, "properties": map[string]any{"target_addr": map[string]any{"minLength": 1}, "target_port": map[string]any{"minimum": 1}}},
		},
	}
}

func networkTools() []toolDef {
	return []toolDef{
		{
			Name: "network_overview", MinScope: model.ScopeReadOnly,
			Description: "获取观测源的网络拓扑、地区和节点排行、可见四网观测源 china_return_source_ids。global_trace_families 按直连对端主机 ID 列出双方均可访问且留有双向路由记录的地址族，详情用 network_trace_manage.history。支持 from_ms/to_ms 或 hours",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"source_host_id": map[string]any{"type": "string"}, "protocol": map[string]any{"type": "string"}, "family": map[string]any{"type": "string"}, "hours": map[string]any{"type": "number"}, "from_ms": map[string]any{"type": "integer"}, "to_ms": map[string]any{"type": "integer"}}},
		},
		{
			Name: "network_series", MinScope: model.ScopeReadOnly,
			Description: "查询网络延迟与丢包历史时序（支持单条查询及 action=batch/items 最多 48 条批量查询，含 include_meta 基线与异常区段、无向互测反向镜像与四网 ICMP 开关过滤；对应 GET /api/v1/network/series 与 POST /api/v1/network/series/batch）",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":         map[string]any{"type": "string", "enum": []string{"single", "batch"}, "description": "查询模式：single（默认单条）或 batch（传入 items 最多 48 条批量查询）"},
					"source_host_id": map[string]any{"type": "string", "description": "单条查询源主机 ID（若传入 target_id 可自动推导）"},
					"target_id":      map[string]any{"type": "string", "description": "单条查询目标 ID"},
					"protocol":       map[string]any{"type": "string"},
					"family":         map[string]any{"type": "string"},
					"route_mode":     map[string]any{"type": "string"},
					"hours":          map[string]any{"type": "number"},
					"from_ms":        map[string]any{"type": "integer"},
					"to_ms":          map[string]any{"type": "integer"},
					"max_points":     map[string]any{"type": "integer"},
					"include_meta":   map[string]any{"type": "boolean", "description": "是否附带 24h 基线与权威异常区段包络"},
					"items": map[string]any{
						"type":        "array",
						"maxItems":    domain.MaxBatchSeriesItems,
						"description": "批量查询项列表（上限 48 条，逐项校验权限与 CanAccessHost，返回 {results: {[key]: 序列或{error}}}）",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"key":            map[string]any{"type": "string", "description": "结果映射键名（可选）"},
								"target_id":      map[string]any{"type": "string"},
								"source_host_id": map[string]any{"type": "string"},
								"protocol":       map[string]any{"type": "string"},
								"family":         map[string]any{"type": "string"},
								"route_mode":     map[string]any{"type": "string"},
								"hours":          map[string]any{"type": "number"},
								"from_ms":        map[string]any{"type": "integer"},
								"to_ms":          map[string]any{"type": "integer"},
								"max_points":     map[string]any{"type": "integer"},
								"include_meta":   map[string]any{"type": "boolean"},
							},
						},
					},
				},
			},
		},
		{
			Name: "network_probe_manage", MinScope: model.ScopeReadOnly,
			Description: "查看与管理网络探测目标及全网互测同步（list 仅需 read_only；upsert/delete/apply_china_isp/sync_mesh/enable_host_tcp_mesh 需 ops_standard/admin 权限；delete 支持单个 target_id/id 或批量 target_ids/ids，上限 500 条）",
			InputSchema: map[string]any{"type": "object", "required": []string{"action"}, "properties": map[string]any{
				"action":           map[string]any{"type": "string", "enum": []string{"list", "upsert", "delete", "apply_china_isp", "sync_mesh", "enable_host_tcp_mesh"}},
				"include_schedule": map[string]any{"type": "boolean", "description": "list 指定 source_host_id 时返回 targets 和 schedule，含当前及添加四网模板后的并发估算、Agent 的实际间隔、排队耗时和跳过轮次"},
				"source_host_id":   map[string]any{"type": "string", "description": "list 可按观测源筛选。apply_china_isp 必填授权范围内的观测源主机 ID，须先由全局管理员保存模板。应用空模板会移除该主机此前由模板管理的目标"},
				"host_id":          map[string]any{"type": "string", "description": "enable_host_tcp_mesh 目标主机 ID"},
				"strategy":         map[string]any{"type": "string", "enum": []string{"full", "regional", "selected"}, "description": "全网、区域内加跨区代表节点、指定节点对"},
				"max_per_source":   map[string]any{"type": "integer", "minimum": 0, "description": "每源已启用直连目标预算，0 表示不限"},
				"representatives":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "regional 跨区代表主机 ID"},
				"links":            map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string", "description": "主机 A ID"}, "b": map[string]any{"type": "string", "description": "主机 B ID"}}, "required": []string{"a", "b"}}, "description": "指定关键节点对，selected 必填；regional 可追加"},
				"reconcile":        map[string]any{"type": "boolean", "description": "显式删除策略外或超预算的自动 Mesh 目标，默认保留既有配置"},
				"include_tcp":      map[string]any{"type": "boolean", "description": "sync_mesh 是否附带 TCPing（默认 false 仅同步 TLS）"},
				"target_id":        map[string]any{"type": "string", "description": "delete / upsert 单个探测目标 ID"},
				"target_ids":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "delete 批量删除探测目标 ID 列表（上限 500 条）"},
				"id":               map[string]any{"type": "string", "description": "target_id 的兼容别名（仅用于 delete）"},
				"ids":              map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "target_ids 的兼容别名（仅用于 delete，上限 500 条）"},
				"target":           probeTargetSchema(),
			}},
		},
		{
			Name: "network_diagnose_now", MinScope: model.ScopeReadOnly,
			Description: "即时触发源节点 A 对目标节点 B 的 TLS 真连接 / TCP / ICMP 延迟探测（支持经中继节点 C 及两段独立 IPv4/IPv6 策略）",
			InputSchema: map[string]any{
				"type": "object", "required": []string{"source_host_id", "target_host_id"},
				"properties": map[string]any{
					"source_host_id": map[string]any{"type": "string"}, "target_host_id": map[string]any{"type": "string"},
					"relay_host_id": map[string]any{"type": "string"}, "protocol": map[string]any{"type": "string", "enum": []string{"tls", "tcp", "icmp"}},
					"family":           map[string]any{"type": "string", "enum": []string{"ipv4", "ipv6"}},
					"segment_a_family": map[string]any{"type": "string", "enum": []string{"auto", "ipv4", "ipv6"}},
					"segment_b_family": map[string]any{"type": "string", "enum": []string{"auto", "ipv4", "ipv6"}},
				},
			},
		},
	}
}

func (s *Server) handleNetworkOverview(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		SourceHostID string  `json:"source_host_id"`
		Protocol     string  `json:"protocol"`
		Family       string  `json:"family"`
		Hours        float64 `json:"hours"`
		FromMs       int64   `json:"from_ms"`
		ToMs         int64   `json:"to_ms"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	fromMs, toMs, err := parseMCPTimeWindow(a.FromMs, a.ToMs, a.Hours, 1)
	if err != nil {
		return wrapErr(nil, err)
	}
	return wrapErr(s.svc.GetNetworkOverviewForCaller(caller, a.SourceHostID, a.Protocol, a.Family, fromMs, toMs))
}

func (s *Server) handleNetworkSeries(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action       string                      `json:"action"`
		SourceHostID string                      `json:"source_host_id"`
		TargetID     string                      `json:"target_id"`
		Protocol     string                      `json:"protocol"`
		Family       string                      `json:"family"`
		RouteMode    string                      `json:"route_mode"`
		Hours        float64                     `json:"hours"`
		FromMs       int64                       `json:"from_ms"`
		ToMs         int64                       `json:"to_ms"`
		MaxPoints    int                         `json:"max_points"`
		IncludeMeta  bool                        `json:"include_meta"`
		Items        []domain.NetSeriesBatchItem `json:"items"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	act := strings.ToLower(strings.TrimSpace(a.Action))
	if act == "batch" || len(a.Items) > 0 {
		results, err := s.svc.QueryNetSeriesBatchForCaller(caller, a.Items)
		if err != nil {
			return wrapErr(nil, err)
		}
		return map[string]any{"results": results}, false
	}
	if act != "" && act != "single" {
		return map[string]any{"error": "unsupported network_series action: " + a.Action}, true
	}
	res, err := s.svc.QueryNetSeriesForCaller(caller, domain.NetSeriesBatchItem{
		SourceHostID: a.SourceHostID,
		TargetID:     a.TargetID,
		Protocol:     a.Protocol,
		Family:       a.Family,
		RouteMode:    a.RouteMode,
		Hours:        a.Hours,
		FromMs:       a.FromMs,
		ToMs:         a.ToMs,
		MaxPoints:    a.MaxPoints,
		IncludeMeta:  a.IncludeMeta,
	})
	return wrapErr(res, err)
}

func (s *Server) handleNetworkProbeManage(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action          string `json:"action"`
		SourceHostID    string `json:"source_host_id"`
		HostID          string `json:"host_id"`
		IncludeSchedule bool   `json:"include_schedule"`
		domain.MeshSyncOptions
		TargetID  string               `json:"target_id"`
		TargetIDs []string             `json:"target_ids"`
		ID        string               `json:"id"`
		IDs       []string             `json:"ids"`
		Target    model.NetProbeTarget `json:"target"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	switch a.Action {
	case "list":
		return wrapErr(s.svc.NetworkTargets(caller, a.SourceHostID, a.IncludeSchedule))
	case "upsert":
		if a.Target.ID == "" && a.TargetID != "" {
			a.Target.ID = a.TargetID
		}
		if err := s.svc.SaveNetProbeTarget(caller, &a.Target); err != nil {
			return wrapErr(nil, err)
		}
		return a.Target, false
	case "delete":
		tid := strings.TrimSpace(a.TargetID)
		if tid == "" {
			tid = strings.TrimSpace(a.ID)
		}
		hasBatch := a.TargetIDs != nil || a.IDs != nil
		ids := a.TargetIDs
		if ids == nil {
			ids = a.IDs
		}
		if hasBatch {
			if tid != "" {
				return wrapErr(nil, errors.New("provide either target_id/id or target_ids/ids, not both"))
			}
			if len(ids) == 0 {
				return wrapErr(nil, errors.New("target_ids are required"))
			}
			if len(ids) > 500 {
				return wrapErr(nil, errors.New("too many target_ids in a single batch (max 500)"))
			}
			deleted, err := s.svc.DeleteNetProbeTargetsBatch(caller, ids)
			return wrapErr(map[string]any{"deleted": deleted}, err)
		}
		return wrapErr(map[string]any{"deleted": true}, s.svc.DeleteNetProbeTarget(caller, tid))
	case "apply_china_isp":
		added, updated, removed, err := s.svc.ApplyChinaISPTemplateChanges(caller, a.SourceHostID)
		probeCfg, _ := s.svc.Meta.GetNetworkProbeSettings()
		return wrapErr(map[string]any{
			"added":                  added,
			"updated":                updated,
			"removed":                removed,
			"china_isp_icmp_enabled": probeCfg.ChinaISPICMPEnabled,
		}, err)
	case "sync_mesh":
		return wrapErr(s.svc.SyncMesh(ctx, caller, a.MeshSyncOptions))
	case "enable_host_tcp_mesh":
		hid := strings.TrimSpace(a.HostID)
		if hid == "" {
			hid = strings.TrimSpace(a.SourceHostID)
		}
		return wrapErr(s.svc.EnableHostTCPMesh(ctx, caller, hid))
	}
	return map[string]any{"error": "unsupported action"}, true
}

func (s *Server) handleNetworkDiagnoseNow(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		SourceHostID   string                 `json:"source_host_id"`
		TargetHostID   string                 `json:"target_host_id"`
		RelayHostID    string                 `json:"relay_host_id"`
		Protocol       model.ProbeProtocol    `json:"protocol"`
		Family         string                 `json:"family"`
		SegmentAFamily model.TransferIPFamily `json:"segment_a_family"`
		SegmentBFamily model.TransferIPFamily `json:"segment_b_family"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	return wrapErr(s.svc.DiagnoseRoute(ctx, caller, domain.DiagnoseRouteOptions{
		SourceHostID:   a.SourceHostID,
		TargetHostID:   a.TargetHostID,
		RelayHostID:    a.RelayHostID,
		Protocol:       a.Protocol,
		Family:         a.Family,
		SegmentAFamily: a.SegmentAFamily,
		SegmentBFamily: a.SegmentBFamily,
	}))
}

type publicNetworkQuery struct {
	Full           bool                              `json:"full"`
	SourcePublicID string                            `json:"source_public_id"`
	PublicTargetID string                            `json:"public_target_id"`
	Protocol       string                            `json:"protocol"`
	Family         string                            `json:"family"`
	Hours          float64                           `json:"hours"`
	FromMs         int64                             `json:"from_ms"`
	ToMs           int64                             `json:"to_ms"`
	MaxPoints      int                               `json:"max_points"`
	IncludeMeta    bool                              `json:"include_meta"`
	Items          []domain.PublicNetSeriesBatchItem `json:"items"`
}

func publicNetworkProperties() map[string]any {
	return map[string]any{
		"full":             map[string]any{"type": "boolean", "description": "overview 是否返回全部观测源（默认 false 仅返回默认主源与 network_sources 轻量目录）"},
		"source_public_id": map[string]any{"type": "string", "description": "network / network_series / network_traces 观测源公开 ID"},
		"public_target_id": map[string]any{"type": "string", "description": "network_series / network_traces 目标公开 ID"},
		"protocol":         map[string]any{"type": "string"},
		"family":           map[string]any{"type": "string"},
		"hours":            map[string]any{"type": "number"},
		"from_ms":          map[string]any{"type": "integer"},
		"to_ms":            map[string]any{"type": "integer"},
		"max_points":       map[string]any{"type": "integer"},
		"include_meta":     map[string]any{"type": "boolean", "description": "network_series 是否附带 24h 基线与权威异常区段包络"},
		"items": map[string]any{
			"type":        "array",
			"maxItems":    domain.MaxBatchSeriesItems,
			"description": "network_series 批量查询列表（传入时走批量模式，上限 48 条，零敏感泄露，返回 {results: {[key]: 序列或{error}}}）",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"key":              map[string]any{"type": "string", "description": "结果映射键名（可选）"},
					"source_public_id": map[string]any{"type": "string"},
					"public_target_id": map[string]any{"type": "string"},
					"protocol":         map[string]any{"type": "string"},
					"family":           map[string]any{"type": "string"},
					"hours":            map[string]any{"type": "number"},
					"from_ms":          map[string]any{"type": "integer"},
					"to_ms":            map[string]any{"type": "integer"},
					"max_points":       map[string]any{"type": "integer"},
					"include_meta":     map[string]any{"type": "boolean"},
				},
			},
		},
	}
}

func (s *Server) queryPublicNetworkSeries(a publicNetworkQuery) (any, bool) {
	if a.Items != nil {
		results, err := s.svc.QueryPublicNetworkSeriesBatch(a.Items)
		if err != nil {
			return wrapErr(nil, err)
		}
		return map[string]any{"results": results}, false
	}
	fromMs, toMs := a.FromMs, a.ToMs
	if fromMs == 0 && toMs == 0 && a.Hours > 0 {
		var err error
		fromMs, toMs, err = parseMCPTimeWindow(0, 0, a.Hours, 6)
		if err != nil {
			return wrapErr(nil, err)
		}
	}
	if a.IncludeMeta {
		return wrapErr(s.svc.GetPublicNetworkSeriesWithMeta(
			strings.TrimSpace(a.SourcePublicID),
			strings.TrimSpace(a.PublicTargetID),
			strings.TrimSpace(a.Protocol),
			strings.TrimSpace(a.Family),
			fromMs, toMs, a.MaxPoints,
		))
	}
	return wrapErr(s.svc.GetPublicNetworkSeries(
		strings.TrimSpace(a.SourcePublicID),
		strings.TrimSpace(a.PublicTargetID),
		strings.TrimSpace(a.Protocol),
		strings.TrimSpace(a.Family),
		fromMs, toMs, a.MaxPoints,
	))
}

func publicNetworkView(snap *domain.PublicSnapshot, a publicNetworkQuery) (any, bool) {
	if snap.Summary == nil || !snap.Summary.Config.Enabled || !snap.Summary.Config.ShowNetworkTab {
		return wrapErr(nil, errors.New("public network view unavailable"))
	}
	srcPubID := strings.TrimSpace(a.SourcePublicID)
	if srcPubID == "" && len(snap.Summary.NetworkSources) > 0 {
		srcPubID = snap.Summary.NetworkSources[0].SourcePublicID
		for _, ns := range snap.Summary.NetworkSources {
			if ns.HasChinaISP {
				srcPubID = ns.SourcePublicID
				break
			}
		}
	}
	if payload, ok := snap.NetworkPayload(srcPubID); ok && len(payload.Raw) > 0 {
		return json.RawMessage(payload.Raw), false
	}
	return wrapErr(nil, errors.New("public network source not found"))
}
