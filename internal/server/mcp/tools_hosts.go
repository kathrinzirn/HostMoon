package mcp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"hostmoon/internal/server/domain"
	"hostmoon/pkg/model"
)

func (s *Server) handleFleetOverview(caller domain.Caller) (any, bool) {
	ov, err := s.svc.GetFleetOverview(caller)
	if err == nil && !canCallerSeeDirectSSH(caller) {
		sanitizeFleetOverviewForMCP(ov)
	}
	return wrapErr(ov, err)
}

func (s *Server) handleHostList(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Region string `json:"region"`
		Tag    string `json:"tag"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	hosts, err := s.svc.Meta.ListHosts()
	if err != nil {
		return wrapErr(nil, err)
	}
	showSSH := canCallerSeeDirectSSH(caller)
	out := []model.Host{}
	for _, h := range hosts {
		if !caller.CanAccessHost(h) {
			continue
		}
		if a.Region != "" && !strings.EqualFold(h.Region, a.Region) {
			continue
		}
		if a.Tag != "" && !slices.Contains(h.Tags, a.Tag) {
			continue
		}
		h.Modules = h.Modules.ForBuild()
		if !showSSH {
			h = sanitizeHostForMCP(h)
		}
		out = append(out, h)
	}
	return out, false
}

func (s *Server) handleHostGet(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		HostID string `json:"host_id"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	item, err := s.svc.GetHostDetail(caller, a.HostID)
	if err != nil {
		return wrapErr(nil, err)
	}
	if !canCallerSeeDirectSSH(caller) {
		item.Host = sanitizeHostForMCP(item.Host)
	}
	return item, false
}

func (s *Server) handleHostCreate(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var req domain.CreateHostRequest
	if err := decodeMCPArgs(rawArgs, &req); err != nil {
		return wrapErr(nil, err)
	}
	h, cmds, err := s.svc.CreateHost(normalizeDirectSSHMCPCaller(caller), req)
	if err != nil {
		return wrapErr(nil, err)
	}
	outHost := *h
	if !canCallerSeeDirectSSH(caller) {
		outHost = sanitizeHostForMCP(outHost)
	}
	return map[string]any{"host": &outHost, "install": cmds}, false
}

func (s *Server) handleHostUpdate(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		HostID string                 `json:"host_id"`
		Patch  domain.UpdateHostPatch `json:"patch"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	h, err := s.svc.UpdateHost(normalizeDirectSSHMCPCaller(caller), a.HostID, a.Patch)
	if err != nil {
		return wrapErr(nil, err)
	}
	outHost := *h
	if !canCallerSeeDirectSSH(caller) {
		outHost = sanitizeHostForMCP(outHost)
	}
	return &outHost, false
}

func (s *Server) handleHostDelete(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		HostID       string `json:"host_id"`
		PurgeMetrics bool   `json:"purge_metrics"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	reclaimed, err := s.svc.DeleteHost(caller, a.HostID, a.PurgeMetrics)
	return wrapErr(map[string]any{"deleted": true, "reclaimed_bytes": reclaimed}, err)
}

func (s *Server) handleHostInstallCmd(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		HostID string `json:"host_id"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	return wrapErr(s.svc.IssueInstallCommands(caller, a.HostID))
}

func (s *Server) handleHostSelfUninstall(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		HostID string `json:"host_id"`
		Purge  bool   `json:"purge"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	return wrapErr(s.svc.SelfUninstallHostReport(ctx, caller, a.HostID, a.Purge))
}

func (s *Server) handleHostUpgrade(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		HostID string `json:"host_id"`
		Force  bool   `json:"force"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	return wrapErr(s.svc.UpgradeHostAgent(ctx, caller, a.HostID, a.Force))
}

func (s *Server) handleHostUpgradeAll(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Force bool `json:"force"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	return wrapErr(s.svc.UpgradeAllOnlineAgents(ctx, caller, a.Force))
}

func (s *Server) handleHostNICs(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		HostID  string `json:"host_id"`
		Refresh bool   `json:"refresh"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	nics, primary, err := s.svc.DiscoverHostNICs(ctx, caller, a.HostID, a.Refresh)
	if err != nil {
		return wrapErr(nil, err)
	}
	return map[string]any{"items": nics, "primary_iface": primary}, false
}

func (s *Server) handleFolderManage(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action string       `json:"action"`
		Kind   string       `json:"kind"`
		ID     string       `json:"id"`
		Folder model.Folder `json:"folder"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	switch a.Action {
	case "list":
		return wrapErr(s.svc.Meta.ListFolders(a.Kind))
	case "upsert":
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
			return wrapErr(nil, err)
		}
		if a.Folder.ID == "" && a.ID != "" {
			a.Folder.ID = a.ID
		}
		return wrapErr(a.Folder, s.svc.Meta.SaveFolder(&a.Folder))
	case "delete":
		if err := s.svc.AuthorizeGlobal(caller, model.ScopeOpsStandard); err != nil {
			return wrapErr(nil, err)
		}
		return wrapErr(map[string]any{"deleted": true}, s.svc.Meta.DeleteFolder(a.ID))
	}
	return map[string]any{"error": "unsupported folder action"}, true
}

func (s *Server) handleMetricHostSeries(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		domain.HostMetricsOptions
		HostID    string  `json:"host_id"`
		Hours     float64 `json:"hours"`
		FromMs    int64   `json:"from_ms"`
		ToMs      int64   `json:"to_ms"`
		MaxPoints int     `json:"max_points"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	fromMs, toMs, err := parseMCPTimeWindow(a.FromMs, a.ToMs, a.Hours, 6)
	if err != nil {
		return wrapErr(nil, err)
	}
	if a.MaxPoints <= 0 {
		a.MaxPoints = 120
	}
	return wrapErr(s.svc.HostMetrics(ctx, caller, a.HostID, fromMs, toMs, a.MaxPoints, a.HostMetricsOptions))
}

func (s *Server) handleMetricPurge(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		HostID        string `json:"host_id"`
		OlderThanDays int    `json:"older_than_days"`
		PurgeAll      bool   `json:"purge_all"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	if err := model.SafeHostID(a.HostID); err != nil {
		return wrapErr(nil, err)
	}
	b, c, err := s.svc.PurgeHostMetrics(caller, a.HostID, a.OlderThanDays, a.PurgeAll)
	return wrapErr(map[string]any{"reclaimed_bytes": b, "removed_files": c}, err)
}
