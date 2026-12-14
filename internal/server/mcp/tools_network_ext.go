package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"hostmoon/internal/server/domain"
	"hostmoon/internal/server/nettrace"
	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

func traceEgressHostsSchema(description string) map[string]any {
	return map[string]any{
		"type": "array", "description": description,
		"items": map[string]any{"type": "string", "minLength": 1, "description": "纳管 NAT 或内网 IPv4 节点的主机 ID"},
	}
}

func globalTraceConfigSchema() map[string]any {
	return map[string]any{
		"type": "object", "additionalProperties": false,
		"description": "set_global_settings 必填。先读取 get_global_settings 的 config.revision，再整体替换链路选择。仅全局 admin_full 可用。",
		"required":    []string{"revision", "enabled", "interval_hours", "links"},
		"properties": map[string]any{
			"revision":               map[string]any{"type": "integer", "minimum": 0, "description": "当前配置版本，并发冲突须重新读取"},
			"enabled":                map[string]any{"type": "boolean", "description": "是否定时追踪，关闭后仍可手动运行已选链路"},
			"interval_hours":         map[string]any{"type": "integer", "minimum": 1, "maximum": 168, "description": "每条双向链路的采集间隔，单位为小时"},
			"public_egress_host_ids": traceEgressHostsSchema("反向路由追踪使用公网出口的完整节点名单。仅影响指向这些节点的 IPv4 追踪，不修改入站或 IPv6。省略保留，[] 全关。"),
			"links": map[string]any{
				"type": "array", "description": "candidates 中选定的纳管直连链路。同主机对同地址族的镜像合并，端口跟随主机，冲突时拒绝。旧客户端仅交 a、b、family 时保留已有设置。显式 protocol=tcp 配合两个 0 恢复默认。传 [] 并关闭定时以清空。",
				"items": map[string]any{
					"type": "object", "additionalProperties": false, "required": []string{"a", "b", "family"},
					"properties": map[string]any{
						"a":        map[string]any{"type": "string", "minLength": 1, "description": "纳管主机 A 的 ID"},
						"b":        map[string]any{"type": "string", "minLength": 1, "description": "不同的纳管主机 B 的 ID"},
						"family":   map[string]any{"type": "string", "enum": []string{"ipv4", "ipv6"}, "description": "去回程共用的地址族"},
						"protocol": map[string]any{"type": "string", "enum": []string{"tcp", "udp", "icmp"}, "description": "双向共用的 NextTrace 追踪模式，新链路默认 tcp，icmp 不使用端口。至少一个方向须支持所选模式。"},
						"a_port":   map[string]any{"type": "integer", "minimum": 0, "maximum": 65535, "description": "主机 A 的目标端口（B → A），1–65535。0 表示跟随 A 的 Agent 宣告或监听端口，ICMP 时保留但不使用。"},
						"b_port":   map[string]any{"type": "integer", "minimum": 0, "maximum": 65535, "description": "主机 B 的目标端口（A → B），1–65535。0 表示跟随 B 的 Agent 宣告或监听端口，ICMP 时保留但不使用。"},
					},
				},
			},
		},
	}
}

func networkExtTools() []toolDef {
	return []toolDef{
		{
			Name:        "network_backbone",
			MinScope:    model.ScopeReadOnly,
			Description: "获取全球骨干网节点互联矩阵与城市聚合拓扑（对应 GET /api/v1/network/backbone），支持协议/协议族与自定义毫秒窗口",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"proto":    map[string]any{"type": "string", "description": "协议过滤（tls / tcp / icmp，可空）"},
					"protocol": map[string]any{"type": "string", "description": "proto 别名"},
					"family":   map[string]any{"type": "string", "description": "协议族过滤（ipv4 / ipv6 / 空表示全部）"},
					"hours":    map[string]any{"type": "number", "description": "相对小时数（与 from_ms/to_ms 互斥）"},
					"from_ms":  map[string]any{"type": "integer", "description": "起始 UTC 毫秒时间戳"},
					"to_ms":    map[string]any{"type": "integer", "description": "结束 UTC 毫秒时间戳"},
				},
			},
		},
		{
			Name:        "network_bandwidth_manage",
			MinScope:    model.ScopeReadOnly,
			Description: "管理跨节点双向单线程 Agent TLS 带宽测量：启动异步测速（start，需 ops_standard）、查询进度与结果（get，read_only）、取消运行中测速（cancel，需 ops_standard）",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action":           map[string]any{"type": "string", "enum": []string{"start", "get", "cancel"}},
					"test_id":          map[string]any{"type": "string", "description": "测速任务 ID（get / cancel 必填）"},
					"source_host_id":   map[string]any{"type": "string"},
					"target_host_id":   map[string]any{"type": "string"},
					"relay_host_id":    map[string]any{"type": "string"},
					"family":           map[string]any{"type": "string", "enum": []string{"auto", "ipv4", "ipv6"}},
					"segment_a_family": map[string]any{"type": "string", "enum": []string{"auto", "ipv4", "ipv6"}},
					"segment_b_family": map[string]any{"type": "string", "enum": []string{"auto", "ipv4", "ipv6"}},
					"duration_sec":     map[string]any{"type": "integer"},
					"request":          map[string]any{"type": "object", "description": "可选：完整 StartBandwidthTestReq JSON 对象（将覆盖同名顶层字段）"},
				},
			},
		},
		{
			Name:        "network_relay_manage",
			MinScope:    model.ScopeReadOnly,
			Description: "管理全局路径中继规则并实时评估两段链路 IPv4/IPv6 与延迟（list / evaluate 为 read_only；upsert / delete 需 ops_standard/admin 权限）",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action":           map[string]any{"type": "string", "enum": []string{"list", "upsert", "delete", "evaluate"}},
					"id":               map[string]any{"type": "string", "description": "delete 时可按规则 id 或 host_a_id+host_b_id 删除"},
					"host_a_id":        map[string]any{"type": "string"},
					"host_b_id":        map[string]any{"type": "string"},
					"relay_host_id":    map[string]any{"type": "string"},
					"segment_a_family": map[string]any{"type": "string", "enum": []string{"auto", "ipv4", "ipv6"}},
					"segment_b_family": map[string]any{"type": "string", "enum": []string{"auto", "ipv4", "ipv6"}},
				},
			},
		},
		{
			Name:     "network_trace_manage",
			MinScope: model.ScopeReadOnly,
			Description: "管理全球网络双向路由、中国四网路由与跳点 IP 地理位置人工标定。全球网络用 get_global_settings / set_global_settings 读取候选方向的可用协议 from_a、from_b，按 global_config.links 配置 TCP、UDP 或 ICMP 和两端各自的目标端口，还可设置 NAT 公网出口（全局 admin_full）。history / run 同传两端主机 ID 与地址族，使用已保存的配置。history 的 protocol、source_port、target_port 表示当前设置，items 中按方向返回实测协议、目标和 used_public_egress。四网支持查询最新追踪（list_latest）、历史记录（history）、" +
				"手动触发单线/全量追踪（run，ops_standard）、检测节点追踪能力（nodes_status）、" +
				"管理 IP 地理位置人工标定覆写（list_geo_overrides / upsert_geo_override / delete_geo_override）、" +
				"读写路由追踪调度配置与测试 API v4 Token（get_settings / set_settings / test_v4_token）。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{
							"list_latest",
							"history",
							"run",
							"nodes_status",
							"list_geo_overrides",
							"upsert_geo_override",
							"delete_geo_override",
							"get_settings",
							"set_settings",
							"test_v4_token",
							"get_global_settings",
							"set_global_settings",
						},
					},
					"source_host_id":                 map[string]any{"type": "string", "description": "观测源主机 ID。全球 history / run 必填，须同时有对端权限"},
					"target_host_id":                 map[string]any{"type": "string", "minLength": 1, "description": "history / run 传入时查询或启动全球双向路由，须同传 source_host_id、family，不能与四网 iata、isp、all 混用"},
					"global_config":                  globalTraceConfigSchema(),
					"preview_public_egress_host_ids": traceEgressHostsSchema("仅 get_global_settings 可用。按完整草稿名单预览节点与链路，不写入、不探测。[] 预览全部关闭，省略使用当前名单。config 仍返回已保存版本。"),
					"host_id":                        map[string]any{"type": "string", "description": "nodes_status 可选过滤主机 ID"},
					"iata":                           map[string]any{"type": "string", "description": "城市/机场 IATA 代码（如 PEK / SHA / CAN / HKG）"},
					"isp":                            map[string]any{"type": "string", "description": "运营商（如 CT/CU/CM/CERNET 或 ASN）"},
					"family":                         map[string]any{"type": "string", "enum": []string{"ipv4", "ipv6"}},
					"all":                            map[string]any{"type": "boolean", "description": "run 时设为 true 异步触发该源主机全量四网追踪"},
					"limit":                          map[string]any{"type": "integer", "description": "history 返回条数（默认 30，最大 100）"},
					"ip":                             map[string]any{"type": "string", "description": "人工地理位置标定目标 IPv4/IPv6"},
					"location_text":                  map[string]any{"type": "string", "description": "人工标定覆盖文字说明（≤120 字符）"},
					"lat":                            map[string]any{"type": "number", "description": "自定义纬度（内置 IATA 未收录时必填）"},
					"lon":                            map[string]any{"type": "number", "description": "自定义经度（内置 IATA 未收录时必填）"},
					"config":                         map[string]any{"type": "object", "description": "set_settings 的 TraceScheduleConfig 对象"},
					"api_v4_token":                   map[string]any{"type": "string", "description": "test_v4_token 可选测试 Token（留空测试已保存的加密 Token）"},
				},
			},
		},
	}
}

func (s *Server) handleNetworkBackboneTool(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Proto    string  `json:"proto"`
		Protocol string  `json:"protocol"`
		Family   string  `json:"family"`
		Hours    float64 `json:"hours"`
		FromMs   int64   `json:"from_ms"`
		ToMs     int64   `json:"to_ms"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	proto := strings.TrimSpace(a.Proto)
	if proto == "" {
		proto = strings.TrimSpace(a.Protocol)
	}
	var fromMs, toMs int64
	if a.FromMs > 0 || a.ToMs > 0 || a.Hours > 0 {
		var err error
		fromMs, toMs, err = parseMCPTimeWindow(a.FromMs, a.ToMs, a.Hours, 6)
		if err != nil {
			return wrapErr(nil, err)
		}
	}
	res, err := s.svc.GetNetworkBackbone(caller, proto, strings.TrimSpace(a.Family), fromMs, toMs)
	return wrapErr(res, err)
}

func (s *Server) handleNetworkBandwidthManage(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action         string                 `json:"action"`
		TestID         string                 `json:"test_id"`
		SourceHostID   string                 `json:"source_host_id"`
		TargetHostID   string                 `json:"target_host_id"`
		RelayHostID    string                 `json:"relay_host_id"`
		Family         model.TransferIPFamily `json:"family"`
		SegmentAFamily model.TransferIPFamily `json:"segment_a_family"`
		SegmentBFamily model.TransferIPFamily `json:"segment_b_family"`
		DurationSec    int                    `json:"duration_sec"`
		Request        json.RawMessage        `json:"request"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	switch a.Action {
	case "start":
		var req domain.StartBandwidthTestReq
		if len(a.Request) > 0 && string(a.Request) != "null" {
			if err := json.Unmarshal(a.Request, &req); err != nil {
				return wrapErr(nil, err)
			}
		} else {
			if err := decodeMCPArgs(rawArgs, &req); err != nil {
				return wrapErr(nil, err)
			}
		}
		res, err := s.svc.StartBandwidthTest(ctx, caller, req)
		return wrapErr(res, err)
	case "get":
		testID := strings.TrimSpace(a.TestID)
		if testID == "" {
			return wrapErr(nil, errors.New("test_id is required"))
		}
		return wrapErr(s.svc.GetBandwidthTest(caller, testID))
	case "cancel":
		testID := strings.TrimSpace(a.TestID)
		if testID == "" {
			return wrapErr(nil, errors.New("test_id is required"))
		}
		return wrapErr(s.svc.CancelBandwidthTest(caller, testID))
	}
	return map[string]any{"error": "unsupported bandwidth action: " + a.Action}, true
}

func (s *Server) handleNetworkRelayManage(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action         string                  `json:"action"`
		ID             string                  `json:"id"`
		HostAID        string                  `json:"host_a_id"`
		HostBID        string                  `json:"host_b_id"`
		RelayHostID    string                  `json:"relay_host_id"`
		SegmentAFamily *model.TransferIPFamily `json:"segment_a_family"`
		SegmentBFamily *model.TransferIPFamily `json:"segment_b_family"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	switch a.Action {
	case "list":
		items, err := s.svc.ListRelayRouteRules(caller)
		if err != nil {
			return wrapErr(nil, err)
		}
		return map[string]any{"items": items}, false
	case "upsert":
		rule, err := s.svc.SetRelayRouteRuleWithOptions(caller, a.HostAID, a.HostBID, a.RelayHostID, a.SegmentAFamily, a.SegmentBFamily)
		if err != nil {
			return wrapErr(nil, err)
		}
		return map[string]any{"rule": rule}, false
	case "delete":
		id := strings.TrimSpace(a.ID)
		hostA := strings.TrimSpace(a.HostAID)
		hostB := strings.TrimSpace(a.HostBID)
		if id == "" && (hostA == "" || hostB == "") {
			return wrapErr(nil, errors.New("请提供 id 或 host_a_id + host_b_id"))
		}
		if err := s.svc.DeleteRelayRouteRule(caller, id, hostA, hostB); err != nil {
			return wrapErr(nil, err)
		}
		return map[string]any{"ok": true}, false
	case "evaluate":
		var segA, segB model.TransferIPFamily
		if a.SegmentAFamily != nil {
			segA = *a.SegmentAFamily
		}
		if a.SegmentBFamily != nil {
			segB = *a.SegmentBFamily
		}
		return wrapErr(s.svc.EvaluateRelayRoute(ctx, caller, a.HostAID, a.HostBID, a.RelayHostID, segA, segB))
	}
	return map[string]any{"error": "unsupported relay action: " + a.Action}, true
}

func (s *Server) handleNetworkTraceManage(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action                     string                   `json:"action"`
		SourceHostID               string                   `json:"source_host_id"`
		HostID                     string                   `json:"host_id"`
		IATA                       string                   `json:"iata"`
		ISP                        string                   `json:"isp"`
		Family                     string                   `json:"family"`
		TargetHostID               json.RawMessage          `json:"target_host_id"`
		GlobalConfig               domain.GlobalTraceUpdate `json:"global_config"`
		PreviewPublicEgressHostIDs []string                 `json:"preview_public_egress_host_ids"`
		All                        bool                     `json:"all"`
		Limit                      int                      `json:"limit"`
		IP                         string                   `json:"ip"`
		LocationText               string                   `json:"location_text"`
		Lat                        *float64                 `json:"lat"`
		Lon                        *float64                 `json:"lon"`
		Config                     json.RawMessage          `json:"config"`
		APIV4Token                 string                   `json:"api_v4_token"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	if a.PreviewPublicEgressHostIDs != nil && a.Action != "get_global_settings" {
		return wrapErr(nil, errors.New("出口策略草稿仅用于 get_global_settings 预览"))
	}
	// 字段存在即明确选择全球双向路由。空值或混用四网参数不得误触源节点的四网全量追踪。
	if a.TargetHostID != nil {
		var target string
		if json.Unmarshal(a.TargetHostID, &target) != nil || strings.TrimSpace(target) == "" ||
			a.IATA != "" || a.ISP != "" || a.All || (a.Action != "history" && a.Action != "run") {
			return wrapErr(nil, errors.New("请为全球 history / run 指定有效的目标主机，勿混用四网参数"))
		}
		req := domain.GlobalTraceQuery{SourceHostID: a.SourceHostID, TargetHostID: target, Family: a.Family, Limit: a.Limit}
		if a.Action == "history" {
			return wrapErr(s.svc.GetGlobalTraceHistory(ctx, caller, req))
		}
		return wrapErr(s.svc.RunGlobalTrace(caller, req))
	}
	switch a.Action {
	case "get_global_settings":
		return wrapErr(s.svc.PreviewGlobalTraceSettings(ctx, caller, a.PreviewPublicEgressHostIDs))
	case "set_global_settings":
		return wrapErr(s.svc.UpdateGlobalTraceSettings(ctx, caller, a.GlobalConfig))
	case "list_latest":
		if err := s.svc.Authorize(caller, model.ScopeReadOnly); err != nil {
			return wrapErr(nil, err)
		}
		sourceID := strings.TrimSpace(a.SourceHostID)
		if sourceID != "" {
			if err := s.svc.Authorize(caller, model.ScopeReadOnly, sourceID); err != nil {
				return wrapErr(nil, err)
			}
		}
		items, err := s.svc.Meta.ListLatestNetTraces(sourceID)
		if err != nil {
			return wrapErr(nil, err)
		}
		geoOverrides, _ := s.svc.Meta.GetIPGeoOverrideMap()
		hosts, _ := s.svc.Meta.ListHosts()
		hostMap := make(map[string]model.Host, len(hosts))
		for _, h := range hosts {
			hostMap[h.ID] = h
		}
		filtered := make([]model.NetTraceRecord, 0, len(items))
		for _, it := range items {
			h, ok := hostMap[it.SourceHostID]
			if !ok {
				if caller.IsHostScoped() {
					continue
				}
				if len(it.Hops) > 0 && len(geoOverrides) > 0 {
					it.Hops = model.ApplyIPGeoOverrides(it.Hops, geoOverrides)
				}
			} else {
				if caller.IsHostScoped() && !caller.CanAccessHost(h) {
					continue
				}
				it.SourceHostName = h.Name
				if len(it.Hops) > 0 && len(geoOverrides) > 0 {
					it.Hops = model.ApplyIPGeoOverrides(it.Hops, geoOverrides)
				}
				if it.Success && len(it.Hops) > 0 {
					it.Waypoints = model.ExtractTraceWaypoints(h.Lat, h.Lon, it.IATA, it.Hops)
				}
			}
			filtered = append(filtered, it)
		}
		var runStatus nettrace.RunStatus
		var cfg model.TraceScheduleConfig
		if s.svc.Traces != nil {
			runStatus = s.svc.Traces.GetRunStatus(sourceID)
			cfg = s.svc.Traces.GetConfig()
		}
		return map[string]any{
			"items":      filtered,
			"run_status": runStatus,
			"config":     cfg,
		}, false

	case "history":
		sourceID := strings.TrimSpace(a.SourceHostID)
		if sourceID != "" {
			if err := s.svc.Authorize(caller, model.ScopeReadOnly, sourceID); err != nil {
				return wrapErr(nil, err)
			}
		} else if err := s.svc.Authorize(caller, model.ScopeReadOnly); err != nil {
			return wrapErr(nil, err)
		}
		limit := a.Limit
		if limit <= 0 || limit > 100 {
			limit = 30
		}
		items, err := s.svc.Meta.ListNetTraceHistory(sourceID, strings.ToUpper(strings.TrimSpace(a.IATA)), strings.TrimSpace(a.ISP), strings.ToLower(strings.TrimSpace(a.Family)), limit)
		if err != nil {
			return wrapErr(nil, err)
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
		return map[string]any{"items": out}, false

	case "run":
		if s.svc.Traces == nil {
			return wrapErr(nil, errors.New("路由追踪服务未初始化"))
		}
		srcID := strings.TrimSpace(a.SourceHostID)
		if srcID == "" {
			return wrapErr(nil, errors.New("source_host_id 不能为空"))
		}
		if err := s.svc.Authorize(caller, model.ScopeOpsStandard, srcID); err != nil {
			return wrapErr(nil, err)
		}
		if a.All || (strings.TrimSpace(a.IATA) == "" && strings.TrimSpace(a.ISP) == "") {
			st, err := s.svc.Traces.StartHostTraceAsync(srcID)
			if err != nil {
				return wrapErr(nil, err)
			}
			s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.run_all", srcID, st.Message, "ok")
			return map[string]any{"accepted": true, "run_status": st}, false
		}
		tctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		rec, err := s.svc.Traces.TraceSingle(tctx, srcID, a.IATA, a.ISP, a.Family)
		if err != nil && rec == nil {
			return wrapErr(nil, err)
		}
		if rec != nil && len(rec.Hops) > 0 {
			if geoOverrides, gErr := s.svc.Meta.GetIPGeoOverrideMap(); gErr == nil && len(geoOverrides) > 0 {
				rec.Hops = model.ApplyIPGeoOverrides(rec.Hops, geoOverrides)
			}
			if h, hErr := s.svc.Meta.GetHost(srcID); hErr == nil && h != nil && rec.Success {
				rec.Waypoints = model.ExtractTraceWaypoints(h.Lat, h.Lon, rec.IATA, rec.Hops)
			}
		}
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.run_single", srcID, a.IATA+"/"+a.ISP+"/"+a.Family, "ok")
		return map[string]any{"record": rec}, false

	case "nodes_status":
		if s.svc.Traces == nil {
			return wrapErr(nil, errors.New("路由追踪服务未初始化"))
		}
		hostID := strings.TrimSpace(a.HostID)
		if hostID == "" {
			hostID = strings.TrimSpace(a.SourceHostID)
		}
		var targets []model.Host
		if hostID != "" {
			if err := model.SafeHostID(hostID); err != nil {
				return wrapErr(nil, err)
			}
			if err := s.svc.Authorize(caller, model.ScopeReadOnly, hostID); err != nil {
				return wrapErr(nil, err)
			}
			h, err := s.svc.Meta.GetHost(hostID)
			if err != nil {
				return wrapErr(nil, err)
			}
			targets = []model.Host{*h}
		} else {
			if err := s.svc.Authorize(caller, model.ScopeReadOnly); err != nil {
				return wrapErr(nil, err)
			}
			all, err := s.svc.Meta.ListHosts()
			if err != nil {
				return wrapErr(nil, err)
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
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return map[string]any{"items": s.svc.Traces.InspectHostsNextTrace(tctx, targets)}, false

	case "list_geo_overrides":
		if err := s.svc.Authorize(caller, model.ScopeReadOnly); err != nil {
			return wrapErr(nil, err)
		}
		items, err := s.svc.Meta.ListIPGeoOverrides()
		if err != nil {
			return wrapErr(nil, err)
		}
		return map[string]any{
			"items":        items,
			"iata_catalog": geo.ListTraceIATACatalog(),
		}, false

	case "upsert_geo_override":
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
			return wrapErr(nil, err)
		}
		normIP, ok := model.NormalizeOverrideIP(a.IP)
		if !ok {
			return wrapErr(nil, errors.New("请输入合法的 IPv4 或 IPv6 地址"))
		}
		iata := strings.ToUpper(strings.TrimSpace(a.IATA))
		if len(iata) < 2 || len(iata) > 6 {
			return wrapErr(nil, errors.New("IATA 机场代码长度应为 2~6 位字母（如 PEK / SHA / HKG）"))
		}
		for _, ch := range iata {
			if ch < 'A' || ch > 'Z' {
				return wrapErr(nil, errors.New("IATA 机场代码仅允许英文字母（如 PEK / SHA / NRT）"))
			}
		}
		locText := strings.TrimSpace(a.LocationText)
		if len([]rune(locText)) > 120 {
			return wrapErr(nil, errors.New("位置文字说明不能超过 120 个字符"))
		}
		var lat, lon float64
		cLabel, cCode, cLat, cLon, found := geo.LookupIATACoord(iata)
		if found {
			iata = cCode
			lat, lon = cLat, cLon
		}
		if a.Lat != nil && a.Lon != nil && (*a.Lat != 0 || *a.Lon != 0) {
			if *a.Lat < -90 || *a.Lat > 90 || *a.Lon < -180 || *a.Lon > 180 {
				return wrapErr(nil, errors.New("自定义经纬度超出有效范围"))
			}
			lat, lon = *a.Lat, *a.Lon
		} else if !found {
			return wrapErr(nil, errors.New("内置坐标库未收录 IATA「"+iata+"」，请从候选列表中选择或补充经纬度"))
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
			return wrapErr(nil, err)
		}
		s.svc.InvalidatePublicCache()
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.geo_override.upsert", normIP, iata+" | "+locText, "ok")
		return map[string]any{"override": ov}, false

	case "delete_geo_override":
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
			return wrapErr(nil, err)
		}
		rawIP := strings.TrimSpace(a.IP)
		if rawIP == "" {
			return wrapErr(nil, errors.New("缺少 ip 参数"))
		}
		normIP, ok := model.NormalizeOverrideIP(rawIP)
		if !ok {
			return wrapErr(nil, errors.New("无效的 IP 地址"))
		}
		deleted, err := s.svc.Meta.DeleteIPGeoOverride(normIP)
		if err != nil {
			return wrapErr(nil, err)
		}
		s.svc.InvalidatePublicCache()
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.geo_override.delete", normIP, "deleted="+strconv.FormatBool(deleted), "ok")
		return map[string]any{"deleted": deleted, "ip": normIP}, false

	case "get_settings":
		return s.getNetTraceSettings(caller)

	case "set_settings":
		return s.setNetTraceSettings(caller, a.Config)

	case "test_v4_token":
		return s.testNetTraceV4(ctx, caller, a.APIV4Token)
	}
	return map[string]any{"error": "unsupported nettrace action: " + a.Action}, true
}

func (s *Server) getNetTraceSettings(caller domain.Caller) (any, bool) {
	if s.svc.Traces == nil {
		return wrapErr(nil, errors.New("路由追踪服务未初始化"))
	}
	if err := s.svc.Authorize(caller, model.ScopeReadOnly); err != nil {
		return wrapErr(nil, err)
	}
	return s.svc.Traces.GetConfig(), false
}

func (s *Server) setNetTraceSettings(caller domain.Caller, raw json.RawMessage) (any, bool) {
	if s.svc.Traces == nil {
		return wrapErr(nil, errors.New("路由追踪服务未初始化"))
	}
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return wrapErr(nil, err)
	}
	var cfg model.TraceScheduleConfig
	if len(raw) == 0 || string(raw) == "null" {
		return wrapErr(nil, errors.New("config is required"))
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return wrapErr(nil, err)
	}
	saved, err := s.svc.Traces.SaveConfig(cfg)
	if err != nil {
		return wrapErr(nil, err)
	}
	auditDetail := "updated nettrace config"
	if cfg.ClearAPIV4Token {
		auditDetail = "updated nettrace config (cleared api_v4_token)"
	} else if strings.TrimSpace(cfg.APIV4Token) != "" {
		auditDetail = "updated nettrace config (updated api_v4_token)"
	}
	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "settings.net_trace.update", "platform", auditDetail, "ok")
	return saved, false
}

func (s *Server) testNetTraceV4(ctx context.Context, caller domain.Caller, token string) (any, bool) {
	if s.svc.Traces == nil {
		return wrapErr(nil, errors.New("路由追踪服务未初始化"))
	}
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return wrapErr(nil, err)
	}
	tctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	res, _ := s.svc.Traces.TestAPIV4Token(tctx, token)
	return res, false
}
