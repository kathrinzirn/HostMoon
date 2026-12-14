package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"hostmoon/internal/server/domain"
	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

func alertTools() []toolDef {
	contextDescription := "按 incident_id 聚合返回告警详情、主机最新指标与账单、近期运行记录"
	description := "管理告警规则、试算预览、查看和确认告警事件与告警渠道。list_rules、preview_rule 和 list_incidents 仅需 read_only。upsert_rule、delete_rule 和 ack_incident 需 ops_standard。渠道管理需全局 admin_full。"
	ruleKinds := []string{
		"host_offline", "inbound_bandwidth_anomaly", "cpu_pct", "mem_pct", "disk_pct", "billing_quota_pct",
		// hm:if network
		"net_loss_pct", "net_latency_ms", "net_jitter_ms", "net_loss_rise_pct", "net_route_change", "net_health_degraded",
		// hm:end
		"cert_expiring_days",
	}
	payloadDescription := "规则或渠道配置对象。upsert_rule 和 preview_rule 支持 " + strings.Join(ruleKinds, "、") + "。可复用 scope_host_ids/scope_folder_ids/scope_tags/exclude_hosts/for_seconds/cooldown_sec/quiet_hours/silenced_until/channel_ids/notify_recovery/summary_tpl。"
	thresholdDescription := "规则阈值"
	// hm:if network
	contextDescription += "与近 1 小时网络状态"
	description += "网络性能降级共因聚合告警 net_health_degraded 的默认规则是 rule_net_health_degraded，遵守全局 anomaly_premium_three_isp_only 开关。"
	payloadDescription += "网络规则可用 net_scope 按 categories/isps/iatas/families/protocols/target_ids/target_host_ids 筛选。"
	thresholdDescription += "。net_health_degraded 表示最低触发等级（1=elevated 延迟升高，2=degraded 网络降级，3=lossy 持续丢包，4=critical 严重降级，5=outage 网络中断，默认 2）"
	// hm:end
	return []toolDef{
		{
			Name: "incident_context", MinScope: model.ScopeReadOnly,
			Description: contextDescription,
			InputSchema: map[string]any{"type": "object", "required": []string{"incident_id"}, "properties": map[string]any{"incident_id": map[string]any{"type": "string"}}},
		},
		{
			Name: "alert_manage", MinScope: model.ScopeReadOnly,
			Description: description,
			InputSchema: map[string]any{
				"type": "object", "required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"list_rules", "upsert_rule", "preview_rule", "delete_rule", "list_incidents", "ack_incident", "list_channels", "upsert_channel", "delete_channel", "test_channel"},
					},
					"id":      map[string]any{"type": "string", "description": "规则、事件或渠道 ID"},
					"state":   map[string]any{"type": "string", "enum": []string{"", "pending", "firing", "resolved", "notified"}, "description": "事件状态。分页时 firing 同时包含 pending，resolved 同时包含 notified"},
					"paged":   map[string]any{"type": "boolean", "description": "返回分页明细、筛选总量、各状态计数及下一页游标。默认保留数组"},
					"cursor":  map[string]any{"type": "string", "description": "list_incidents 上页的 next_cursor"},
					"limit":   map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "单页条数，默认 100"},
					"host_id": map[string]any{"type": "string", "description": "筛选指定主机事件"},
					"payload": map[string]any{
						"type":        "object",
						"description": payloadDescription,
						"properties": map[string]any{
							"id":      map[string]any{"type": "string", "description": "更新已有规则或渠道的 ID"},
							"name":    map[string]any{"type": "string", "description": "规则或渠道名称"},
							"enabled": map[string]any{"type": "boolean", "description": "是否启用规则或渠道"},
							"config":  alertChannelConfigSchema(),
							"kind": map[string]any{
								"type":        "string",
								"description": "告警规则类型（upsert_rule/preview_rule）或通知渠道类型（upsert_channel 可用 telegram 或 " + model.WebhookChannelKind() + "）",
								"enum":        append(ruleKinds, "telegram", model.WebhookChannelKind()),
							},
							"threshold": map[string]any{
								"type":        "number",
								"description": thresholdDescription,
							},
						},
					},
				},
			},
		},
	}
}

func (s *Server) handleIncidentContext(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		IncidentID string `json:"incident_id"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	found, err := s.svc.Meta.GetIncident(a.IncidentID)
	if err != nil {
		return wrapErr(nil, err)
	}
	if strings.TrimSpace(found.HostID) == "" {
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeReadOnly); err != nil {
			return wrapErr(nil, err)
		}
	} else {
		if err := s.svc.Authorize(caller, model.ScopeReadOnly, found.HostID); err != nil {
			return wrapErr(nil, err)
		}
	}
	res := map[string]any{"incident": found}
	if found.HostID != "" {
		if h, err := s.svc.Meta.GetHost(found.HostID); err == nil {
			hv := *h
			hv.Modules = hv.Modules.ForBuild()
			if !canCallerSeeDirectSSH(caller) {
				hv = sanitizeHostForMCP(hv)
			}
			pubV4, pubV6 := s.svc.ResolveHostPublicIPs(*h)
			item := domain.HostOverviewItem{Host: hv, Online: s.svc.GW != nil && s.svc.GW.IsOnline(h.ID), PublicIPv4: pubV4, PublicIPv6: pubV6}
			if h.Modules.Metrics && s.svc.Metrics != nil {
				if l, ok := s.svc.Metrics.GetLatestHostMetric(h.ID); ok {
					item.Latest = &l
				}
				b := s.svc.Metrics.ComputeBillingSummary(*h, time.Now().UTC())
				item.Billing = &b
			}
			res["host"] = item
		}
		if runs, err := s.svc.Meta.ListTaskRuns("", found.HostID, "", 10); err == nil {
			res["recent_runs"] = s.svc.FilterTaskRunsForCaller(caller, runs)
		}
		// hm:if network
		now := time.Now().UTC()
		if netOv, err := s.svc.GetNetworkOverviewForCaller(caller, found.HostID, "", "", now.Add(-1*time.Hour).UnixMilli(), now.UnixMilli()); err == nil {
			res["network_1h"] = netOv
		}
		// hm:end
	}
	return res, false
}

func (s *Server) handleAlertManage(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action string `json:"action"`
		ID     string `json:"id"`
		storage.IncidentQuery
		Payload json.RawMessage `json:"payload"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	switch a.Action {
	case "list_rules":
		return wrapErr(s.svc.ListAlertRulesForCaller(caller))
	case "upsert_rule":
		var r model.AlertRule
		if err := json.Unmarshal(a.Payload, &r); err != nil {
			return wrapErr(nil, err)
		}
		if r.ID == "" && a.ID != "" {
			r.ID = a.ID
		}
		if err := s.svc.SaveAlertRule(caller, &r); err != nil {
			return wrapErr(nil, err)
		}
		return r, false
	case "preview_rule":
		var r model.AlertRule
		if err := json.Unmarshal(a.Payload, &r); err != nil {
			return wrapErr(nil, err)
		}
		return wrapErr(s.svc.PreviewAlertRule(ctx, caller, r))
	case "delete_rule":
		return wrapErr(map[string]any{"deleted": true}, s.svc.DeleteAlertRule(caller, a.ID))
	case "list_incidents":
		return wrapErr(s.svc.ListIncidents(caller, a.IncidentQuery))
	case "ack_incident":
		return wrapErr(map[string]any{"acknowledged": true, "id": a.ID}, s.svc.AckIncident(caller, a.ID))
	case "list_channels":
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
			return wrapErr(nil, err)
		}
		chs, err := s.svc.Meta.ListChannelStatus()
		if err == nil {
			MaskAlertChannels(chs)
		}
		return wrapErr(chs, err)
	case "upsert_channel":
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
			return wrapErr(nil, err)
		}
		var ch model.AlertChannel
		if err := json.Unmarshal(a.Payload, &ch); err != nil {
			return wrapErr(nil, err)
		}
		if ch.ID == "" && a.ID != "" {
			ch.ID = a.ID
		}
		if err := s.svc.SaveAlertChannel(caller, &ch); err != nil {
			return wrapErr(nil, err)
		}
		return ch, false
	case "delete_channel":
		return wrapErr(map[string]any{"deleted": true}, s.svc.DeleteAlertChannel(caller, a.ID))
	case "test_channel":
		return wrapErr(map[string]any{"sent": true}, s.svc.TestAlertChannel(caller, a.ID))
	}
	return map[string]any{"error": "unsupported alert action"}, true
}

func alertChannelConfigSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "upsert_channel 渠道配置。仅在渠道类型、投递地址和凭据使用范围不变时可以省略已配置凭据，或传空值、***CONFIGURED*** 保留。修改地址后请重新提供凭据。列表及保存结果均脱敏。",
		"properties": map[string]any{
			"url":                      map[string]any{"type": "string", "description": "Webhook 目标地址"},
			"hmac_secret":              map[string]any{"type": "string", "description": "签名密钥"},
			"bot_token":                map[string]any{"type": "string", "description": "Telegram 机器人令牌"},
			"chat_id":                  map[string]any{"type": "string", "description": "Telegram 会话 ID"},
			"api_base_url":             map[string]any{"type": "string", "description": "Telegram API 基础地址"},
			"webhook_secret":           map[string]any{"type": "string", "description": "Telegram 回调密钥"},
			"secret_token":             map[string]any{"type": "string", "description": "兼容的 Telegram 回调密钥字段"},
			"proxy_url":                map[string]any{"type": "string", "description": "代理地址（敏感）"},
			"allow_private_net":        map[string]any{"type": "boolean", "description": "是否允许私网目标"},
			"allow_insecure_http":      map[string]any{"type": "boolean", "description": "是否允许 HTTP"},
			"admin_user_ids":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "允许处理 Telegram 回调的管理员 ID"},
			model.TelegramMentionKey(): map[string]any{"type": "string", "description": "Telegram 消息中的提及名称"},
		},
	}
}
