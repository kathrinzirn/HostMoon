package mcp

import (
	"encoding/json"
	"slices"

	"hostmoon/internal/server/domain"
	"hostmoon/pkg/model"
)

// 公共投影按同一份动作清单声明和校验，未知动作不能触发快照构建。
func publicPortalActions() []string {
	return []string{
		"overview", "summary",
		// hm:if network
		"network",
		// hm:end
		// hm:if network
		"network_series", "network_traces",
		// hm:end
	}
}

func publicPortalQueryTool() toolDef {
	description := "查询游客公开展示面板的脱敏概览和摘要。"
	properties := map[string]any{}
	// hm:if network
	description += "支持 overview 的 full 模式、network 观测源详情及 network_series 单条和批量查询，传入 items 数组自动批量查询，上限 48 条。全球目标排行按 peer_public_id 关联公开对端。trace_targets 以有公开历史的地址族为键，值为公开目标 ID。network_traces 仅以 source_public_id 和 public_target_id 读取已发布的四网或全球路由历史，返回服务端脱敏后的跳点和当轮协议 protocol，不包含端口。used_public_egress 为真时，终点响应来自公网出口。"
	properties = publicNetworkProperties()
	// hm:end
	properties["action"] = map[string]any{"type": "string", "enum": publicPortalActions()}
	return toolDef{
		Name:        "public_portal_query",
		MinScope:    model.ScopeReadOnly,
		Description: description,
		InputSchema: map[string]any{
			"type":       "object",
			"required":   []string{"action"},
			"properties": properties,
		},
	}
}

func (s *Server) handlePublicPortalQuery(rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action string `json:"action"`
		// hm:if network
		publicNetworkQuery
		// hm:end
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	if !slices.Contains(publicPortalActions(), a.Action) {
		return map[string]any{"error": "unsupported public_portal action"}, true
	}
	full := false
	// hm:if network
	if a.Action == "network_traces" {
		return wrapErr(s.svc.PublicNetworkTraces(a.SourcePublicID, a.PublicTargetID))
	}
	if a.Action == "network_series" {
		return s.queryPublicNetworkSeries(a.publicNetworkQuery)
	}
	full = a.Full
	// hm:end
	snap, err := s.svc.GetPublicSnapshot()
	if err != nil {
		return wrapErr(nil, err)
	}
	if snap == nil {
		return wrapErr(nil, domain.ErrPublicSnapshotNotReady)
	}
	var payload domain.PublicEncodedPayload
	switch a.Action {
	case "overview":
		payload = snap.OverviewPayload(full)
	case "summary":
		payload = snap.SummaryPayload
	// hm:if network
	case "network":
		return publicNetworkView(snap, a.publicNetworkQuery)
		// hm:end
	}
	if len(payload.Raw) == 0 {
		return wrapErr(nil, domain.ErrPublicSnapshotNotReady)
	}
	return json.RawMessage(payload.Raw), false
}
