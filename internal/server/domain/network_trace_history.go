package domain

import (
	"context"
	"errors"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

type NetTraceHistory struct {
	Items           []model.NetTraceRecord `json:"items"`
	NextCursor      string                 `json:"next_cursor,omitempty"`
	HistoryRevision string                 `json:"history_revision,omitempty"`
	CanRun          bool                   `json:"can_run"`
	CanEditGeo      bool                   `json:"can_edit_geo"`
}

// GetNetTraceHistory 统一管理端 HTTP 与 MCP 四网历史的授权、分页和逐跳标定。
func (s *Service) GetNetTraceHistory(caller Caller, req storage.NetTraceHistoryQuery) (NetTraceHistory, error) {
	var out NetTraceHistory
	req.SourceHostID = strings.TrimSpace(req.SourceHostID)
	req.IATA = strings.ToUpper(strings.TrimSpace(req.IATA))
	req.ISP = strings.TrimSpace(req.ISP)
	req.Family = strings.ToLower(strings.TrimSpace(req.Family))
	if err := s.Authorize(caller, model.ScopeReadOnly, req.SourceHostID); err != nil {
		return out, err
	}
	var allowed []string
	var err error
	if req.SourceHostID == "" {
		// 混合查询须先限定可见源，避免其他源的记录占用返回名额。
		allowed, err = s.scopedHostIDs(caller)
		if err != nil {
			return out, err
		}
	}
	if req.SingleRoute() {
		// 在读取记录和标定之前取版本，避免并发清理后给旧数据标上新版本。
		out.HistoryRevision = s.Meta.NetTraceHistoryRevision()
		out.CanRun = caller.CanOps()
	}
	items, next, err := s.Meta.ListNetTraceHistoryPage(req, allowed)
	if err != nil {
		return out, err
	}
	out.CanEditGeo = s.AuthorizeGlobal(caller, model.ScopeOpsStandard) == nil
	out.Items, out.NextCursor = items, next
	overrides, _ := s.Meta.GetIPGeoOverrideMap()
	hosts := make(map[string]*model.Host)
	for i := range items {
		item := &items[i]
		h, seen := hosts[item.SourceHostID]
		if !seen {
			h, err = s.Meta.GetHost(item.SourceHostID)
			if err != nil && !errors.Is(err, storage.ErrNotFound) {
				return NetTraceHistory{}, err
			}
			if caller.IsHostScoped() && (h == nil || !caller.CanAccessHost(*h)) {
				return NetTraceHistory{}, ErrForbidden
			}
			hosts[item.SourceHostID] = h
		}
		if h != nil {
			item.SourceHostName = h.Name
		}
		if len(item.Hops) > 0 && len(overrides) > 0 {
			item.Hops = model.ApplyIPGeoOverrides(item.Hops, overrides)
		}
		if h != nil && item.Success && len(item.Hops) > 0 {
			item.Waypoints = model.ExtractTraceWaypoints(h.Lat, h.Lon, item.IATA, item.Hops)
		}
	}
	return out, nil
}

// RunSingleNetTrace 保留已写入历史的失败轮次。缺少协议栈、连接中断或事务失败
// 等未生成历史记录的请求则向调用者报错，不能返回一条 ID 为零的临时记录。
func (s *Service) RunSingleNetTrace(ctx context.Context, caller Caller, sourceID, iata, isp, family string) (map[string]any, error) {
	sourceID = strings.TrimSpace(sourceID)
	if sourceID == "" {
		return nil, errors.New("source_host_id 不能为空")
	}
	if err := s.Authorize(caller, model.ScopeOpsStandard, sourceID); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	rec, err := s.Traces.TraceSingle(ctx, sourceID, iata, isp, family)
	detail := ""
	if rec != nil {
		detail = rec.IATA + "/" + rec.ISP + "/" + rec.Family
	}
	if rec == nil || rec.ID <= 0 {
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.run_single", sourceID, detail, "error")
		if err == nil {
			err = errors.New("追踪结果未写入历史记录")
		}
		return nil, err
	}
	if len(rec.Hops) > 0 {
		if overrides, err := s.Meta.GetIPGeoOverrideMap(); err == nil && len(overrides) > 0 {
			rec.Hops = model.ApplyIPGeoOverrides(rec.Hops, overrides)
		}
		if h, err := s.Meta.GetHost(sourceID); err == nil && rec.Success {
			rec.Waypoints = model.ExtractTraceWaypoints(h.Lat, h.Lon, rec.IATA, rec.Hops)
		}
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "nettrace.run_single", sourceID, detail, "ok")
	return map[string]any{"record": rec}, nil
}
