package mcp

import (
	"encoding/json"
	"errors"

	"hostmoon/internal/server/domain"
	"hostmoon/internal/server/storage"
	// hm:if network
	"hostmoon/pkg/geo"
	// hm:end
	"hostmoon/pkg/model"
)

func systemSettingsTool() toolDef {
	minScope := model.ScopeAdminFull
	egressDescription := "仅允许已纳管节点 IP 访问。精确匹配在线 Agent 控制连接的出口，与其他准入规则取交集。默认关闭。"
	// hm:if network
	egressDescription += "双栈节点还可通过独立的 mTLS 回连验证另一地址族的公网出口，证明仅在当前会话和策略版本内短时有效。"
	// hm:end
	description := "读取或部分更新管理端及 MCP 访问策略（含独立、共用或合并 IP 白名单、节点出口限制及防误锁预检）、游客面板配置，管理 API/MCP Token 与操作审计。元库热备请用 storage_retention_manage。需全局 admin_full，create_token 可由受限管理员在原范围内签发。"
	payloadDescription := "set_access_policy 只修改明确提交的字段，未传字段保留原值。set_public_portal 请先读取 projection_version 并提交该版本与改动字段。false、空串或空数组明确关闭或清空，版本冲突时需重读。"
	// hm:if network
	cityCodes := make([]string, 0, len(geo.ChinaProbeCities))
	for _, city := range geo.ChinaProbeCities {
		cityCodes = append(cityCodes, city.IATA)
	}
	minScope = model.ScopeReadOnly
	description += "get_network_probe_settings 仅需 read_only，china_isp_configured 表示是否已保存过四网模板。读取目标地址和调用 set_network_probe_settings 均需全局 admin_full。路由追踪配置请用 network_trace_manage。"
	payloadDescription += "set_network_probe_settings 支持部分更新 china_isp_targets、china_isp_icmp_enabled、anomaly_premium_three_isp_only、anomaly_sensitivity 和 default_source_host_id。"
	// hm:end
	return toolDef{
		Name: "system_settings_manage", MinScope: minScope,
		Description: description,
		InputSchema: map[string]any{
			"type": "object", "required": []string{"action"},
			"properties": map[string]any{
				"action": map[string]any{
					"type": "string",
					"enum": []string{
						"get_access_policy",
						"set_access_policy",
						"get_public_portal",
						"set_public_portal",
						// hm:if network
						"get_network_probe_settings",
						"set_network_probe_settings",
						// hm:end
						"list_tokens",
						"create_token",
						"revoke_token",
						"list_audits",
					},
				},
				"force": map[string]any{"type": "boolean", "description": "set_access_policy 仅跳过保存前的来源 IP 防误锁检查，后续请求仍须符合准入规则"},
				"limit": map[string]any{"type": "integer", "minimum": 0, "maximum": storage.MaxAuditLimit, "default": storage.DefaultAuditLimit, "description": "list_audits 查询条数，0 或省略默认 100，最多 1000。返回数组，_meta.has_more 表示是否有更早记录"},
				"payload": map[string]any{
					"type":        "object",
					"description": payloadDescription,
					"properties": map[string]any{
						"updated_at":              map[string]any{"type": "string", "format": "date-time", "description": "set_access_policy 可选的版本检查，传入 get_access_policy 返回的 policy.updated_at，过期则拒绝保存"},
						"admin_mode":              map[string]any{"type": "string", "enum": []string{"lan_only", "allowlist", "public"}, "description": "set_access_policy：管理端开放模式，支持 lan_only、allowlist、public"},
						"trusted_proxies":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "set_access_policy：可信反向代理 IP 或 CIDR 列表，决定何时采信转发来源"},
						"lan_allow_cidrs":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "set_access_policy：内网 IP 或 CIDR 列表"},
						"admin_allow_cidrs":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "set_access_policy：管理端 IP 或网段白名单，MCP 可选择共用或合并这份名单"},
						"mcp_public_enabled":      map[string]any{"type": "boolean", "description": "set_access_policy：是否开放公网 MCP，关闭后仅限已配置的内网网段"},
						"mcp_require_pq":          map[string]any{"type": "boolean", "description": "set_access_policy：是否要求 MCP 客户端协商后量子密钥交换"},
						"mcp_managed_egress_only": map[string]any{"type": "boolean", "description": egressDescription},
						"mcp_allowlist_mode": map[string]any{
							"type":        "string",
							"enum":        []string{"independent", "admin", "combined"},
							"description": "set_access_policy：independent 单独设置（默认，MCP 名单为空时不限制网段），admin 只用管理端白名单，combined 合并两份名单（任一匹配）。共用或合并后有效名单不能为空。不改变管理端权限，仍需满足 MCP 公网、节点出口和加密要求。",
						},
						"mcp_allow_cidrs":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "set_access_policy：MCP 自己的 IP 或网段白名单。共用管理端时保留，切回独立时恢复"},
						"mcp_rate_limit_per_min": map[string]any{"type": "integer", "description": "set_access_policy：每个 MCP Token 每分钟的请求上限"},
						"id":                     map[string]any{"type": "string", "description": "revoke_token 指定待撤销令牌 ID"},
						"name":                   map[string]any{"type": "string", "description": "create_token 令牌名称"},
						"scope":                  map[string]any{"type": "string", "enum": []string{"read_only", "ops_standard", "admin_full"}, "description": "create_token 权限，默认 read_only"},
						"allowed_hosts":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "create_token 限制主机 ID"},
						"allowed_tags":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "create_token 限制主机标签"},
						"days":                   map[string]any{"type": "integer", "description": "create_token 有效天数"},
						"projection_version":     map[string]any{"type": "integer", "minimum": 0, "description": "set_public_portal 传 get_public_portal 返回的版本。仅基线为 0 的历史记录可省略"},
						"enabled":                map[string]any{"type": "boolean", "description": "set_public_portal 是否启用游客面板"},
						"site_title":             map[string]any{"type": "string", "description": "set_public_portal 站点标题"},
						"subtitle":               map[string]any{"type": "string", "description": "set_public_portal 副标题"},
						"announcement":           map[string]any{"type": "string", "description": "set_public_portal 公告"},
						"default_theme":          map[string]any{"type": "string", "enum": []string{"dark", "light", ""}, "description": "set_public_portal 默认主题，空字符串恢复默认"},
						"show_nodes_tab":         map[string]any{"type": "boolean", "description": "set_public_portal 展示节点页"},
						// hm:if network
						"show_network_tab":              map[string]any{"type": "boolean", "description": "set_public_portal 展示网络页"},
						"show_compare_in_public":        map[string]any{"type": "boolean", "description": "set_public_portal 展示线路对比"},
						"show_china_traces":             map[string]any{"type": "boolean", "description": "set_public_portal 在已公开四网范围内展示脱敏的逐跳路由，默认关闭"},
						"show_global_traces":            map[string]any{"type": "boolean", "description": "set_public_portal 在已公开的节点互测链路展示所选全球双向路由，默认关闭"},
						"show_mesh_in_public":           map[string]any{"type": "boolean", "description": "set_public_portal 展示节点互测"},
						"public_china_source_host_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "set_public_portal 中国四网观测主机 ID 列表，[] 清空"},
						"public_global_source_host_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "set_public_portal 全球网络观测主机 ID 列表，[] 清空"},
						"global_mesh_only_selected":     map[string]any{"type": "boolean", "description": "set_public_portal 全球互测仅展示已选节点之间的对端"},
						"show_network_alerts": map[string]any{
							"type":        "boolean",
							"description": "set_public_portal 可选字段：是否在游客页面展示网络状态告警（默认 true；false 时游客端完全隐藏异常告警条、异常徽标、红橙异常态与趋势异常区段）",
						},
						"china_isp_targets": map[string]any{
							"type":        "array",
							"maxItems":    len(cityCodes) * 8,
							"description": "set_network_probe_settings 整体替换中国四网目标模板，默认空。每组城市、运营商和地址族最多一个目标。省略保留，[] 清空。服务器生成 id、name、city 和 asn。保存后用 network_probe_manage 的 apply_china_isp 按主机应用。",
							"items": map[string]any{
								"type":                 "object",
								"additionalProperties": false,
								"required":             []string{"iata", "isp", "family", "address", "tcp_port"},
								"properties": map[string]any{
									"iata":     map[string]any{"type": "string", "enum": cityCodes, "description": "城市 IATA 代码，省市对应关系见 system_info_query 的 geo_catalog 返回的 china_probe_cities"},
									"isp":      map[string]any{"type": "string", "enum": []string{"电信", "联通", "移动", "教育网"}, "description": "目标运营商"},
									"family":   map[string]any{"type": "string", "enum": []string{"ipv4", "ipv6"}, "description": "探测地址族"},
									"address":  map[string]any{"type": "string", "minLength": 1, "description": "域名或与 family 一致的 IP 地址，不含协议和端口，同地址族内不得重复"},
									"tcp_port": map[string]any{"type": "integer", "minimum": 1, "maximum": 65535, "description": "TCP 探测端口"},
								},
							},
						},
						"china_isp_icmp_enabled": map[string]any{
							"type":        "boolean",
							"description": "set_network_probe_settings：是否启用中国四网 ICMP 探测（默认 false）",
						},
						"anomaly_premium_three_isp_only": map[string]any{
							"type":        "boolean",
							"description": "set_network_probe_settings：网络异常是否仅关注电信/联通/移动高级与直连线路（默认 true）",
						},
						"anomaly_sensitivity": map[string]any{
							"type":        "string",
							"enum":        []string{"high", "medium", "low"},
							"description": "set_network_probe_settings：网络降级研判灵敏度档位（high=高灵敏/原阈值，medium=中档/默认推荐，low=低灵敏/稳健）",
						},
						"default_source_host_id": map[string]any{
							"type":        "string",
							"description": "set_network_probe_settings：全局默认观测源主机 ID（须为已启用 net_probe 的在役主机；传空字符串 \"\" 恢复自动优先 PEK）",
						},
						// hm:end
					},
				},
			},
		},
	}
}

func (s *Server) handleSystemSettingsManage(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action  string          `json:"action"`
		Force   bool            `json:"force"`
		Limit   int             `json:"limit"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	switch a.Action {
	case "get_access_policy":
		return wrapErr(s.svc.GetAccessPolicy(caller))
	case "set_access_policy":
		var patch domain.AccessPolicyPatch
		if err := json.Unmarshal(a.Payload, &patch); err != nil {
			return wrapErr(nil, err)
		}
		return wrapErr(s.svc.PatchAccessPolicy(caller, patch, a.Force))
	case "get_public_portal":
		return wrapErr(s.svc.GetPublicPortal(caller))
	case "set_public_portal":
		var patch domain.PublicPortalPatch
		if err := json.Unmarshal(a.Payload, &patch); err != nil {
			return wrapErr(nil, errors.New("游客面板配置格式无效"))
		}
		pub, err := s.svc.PatchPublicPortal(caller, patch)
		if errors.Is(err, storage.ErrPublicPortalConflict) {
			return map[string]any{"error": err.Error(), "code": "public_portal_conflict"}, true
		}
		return wrapErr(pub, err)
		// hm:if network
	case "get_network_probe_settings":
		return wrapErr(s.svc.GetNetworkProbeSettings(caller))
	case "set_network_probe_settings":
		var patch model.NetworkProbeSettingsPatch
		if len(a.Payload) > 0 && string(a.Payload) != "null" {
			if err := json.Unmarshal(a.Payload, &patch); err != nil {
				return wrapErr(nil, err)
			}
		}
		saved, provisioned, err := s.svc.PatchNetworkProbeSettings(caller, patch)
		if err != nil {
			return wrapErr(nil, err)
		}
		return map[string]any{
			"china_isp_configured":           saved.ChinaISPConfigured,
			"china_isp_targets":              saved.ChinaISPTargets,
			"china_isp_icmp_enabled":         saved.ChinaISPICMPEnabled,
			"anomaly_premium_three_isp_only": saved.AnomalyPremiumThreeISPOnly,
			"anomaly_sensitivity":            saved.AnomalySensitivity,
			"default_source_host_id":         saved.DefaultSourceHostID,
			"updated_at":                     saved.UpdatedAt,
			"provisioned_icmp":               provisioned,
		}, false
		// hm:end
	case "list_tokens":
		return wrapErr(s.svc.Meta.ListAPITokens())
	case "create_token":
		var req struct {
			Name         string           `json:"name"`
			Scope        model.TokenScope `json:"scope"`
			AllowedTags  []string         `json:"allowed_tags"`
			AllowedHosts []string         `json:"allowed_hosts"`
			Days         int              `json:"days"`
		}
		if err := json.Unmarshal(a.Payload, &req); err != nil {
			return wrapErr(nil, err)
		}
		plain, tok, err := s.svc.CreateAPIToken(caller, req.Name, req.Scope, req.AllowedTags, req.AllowedHosts, req.Days)
		return wrapErr(map[string]any{"token": plain, "record": tok}, err)
	case "revoke_token":
		var req struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(a.Payload, &req); err != nil {
			return wrapErr(nil, err)
		}
		err := s.svc.Meta.RevokeAPIToken(req.ID)
		if err == nil {
			s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "token.revoke", req.ID, "", "ok")
		}
		return wrapErr(map[string]any{"revoked": true, "id": req.ID}, err)
	case "list_audits":
		items, more, err := s.svc.Meta.ListAuditsWithMore(a.Limit)
		return wrapErr(auditListResult{items: items, hasMore: more}, err)
	}
	return map[string]any{"error": "unsupported system action"}, true
}

type auditListResult struct {
	items   []model.AuditEntry
	hasMore bool
}

// toolForScope 只改副本，不能将裁剪后的 schema 写入共享工具表。
func toolForScope(t toolDef, scope model.TokenScope, restricted bool) toolDef {
	if t.Name != "system_settings_manage" || (scope == model.ScopeAdminFull && !restricted) {
		return t
	}
	t.Description = ""
	actions := []string{}
	// hm:if network
	t.Description = "只读查询网络探测设置，包括四网模板是否已保存（china_isp_configured）、ICMP 开关、异常判定策略、灵敏度和默认观测源。"
	actions = append(actions, "get_network_probe_settings")
	// hm:end
	visible := map[string]any{}
	if scope == model.ScopeAdminFull {
		t.Description += "可在当前授权范围内签发子集令牌。"
		actions = append(actions, "create_token")
		props := t.InputSchema["properties"].(map[string]any)
		fields := props["payload"].(map[string]any)["properties"].(map[string]any)
		mint := map[string]any{}
		for _, key := range []string{"name", "scope", "days", "allowed_hosts", "allowed_tags"} {
			mint[key] = fields[key]
		}
		visible["payload"] = map[string]any{"type": "object", "properties": mint, "description": "create_token 签发参数，权限和主机范围不得超过当前令牌"}
	}
	visible["action"] = map[string]any{"type": "string", "enum": actions, "description": "当前授权范围允许的设置操作"}
	t.InputSchema = map[string]any{
		"type": "object", "required": []string{"action"}, "additionalProperties": false, "properties": visible,
	}
	return t
}

// authorizeSystemAction 在解码业务参数前按动作校验。新增动作默认要求全局管理员。
func (s *Server) authorizeSystemAction(caller domain.Caller, raw json.RawMessage) error {
	var header struct {
		Action string `json:"action"`
	}
	if err := decodeMCPArgs(raw, &header); err != nil {
		return err
	}
	switch header.Action {
	// hm:if network
	case "get_network_probe_settings":
		return s.svc.Authorize(caller, model.ScopeReadOnly)
		// hm:end
	case "create_token":
		return s.svc.Authorize(caller, model.ScopeAdminFull)
	default:
		return s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull)
	}
}
