package domain

import (
	"context"
	"errors"
	"sort"
	"time"

	"hostmoon/pkg/model"
)

func (s *Service) hostIngest(id string) *model.HostIngestStats {
	stats := s.Metrics.IngestStats(id)
	if s.GW != nil {
		stats.Agent = s.GW.AgentIngestStats(id)
	}
	return &stats
}

// HostDetail 的接收和提交计数仅用于单机查询，不增加全量总览的轮询负载。
type HostDetail struct {
	HostOverviewItem
	Ingest      *model.HostIngestStats `json:"ingest,omitempty"`
	CheckedAtMs int64                  `json:"checked_at_ms"`
}

func (s *Service) GetHostDetail(caller Caller, id string) (*HostDetail, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly, id); err != nil {
		return nil, err
	}
	h, err := s.Meta.GetHost(id)
	if err != nil {
		return nil, err
	}
	detail := &HostDetail{}
	detail.Host = *h
	detail.Host.Modules = detail.Host.Modules.ForBuild()
	detail.Online = s.GW != nil && s.GW.IsOnline(id)
	detail.PublicIPv4, detail.PublicIPv6 = s.ResolveHostPublicIPs(*h)
	if s.Metrics != nil {
		detail.Ingest = s.hostIngest(id)
		if h.Modules.Metrics {
			if latest, ok := s.Metrics.GetLatestHostMetric(id); ok {
				detail.Latest = &latest
			}
			b := s.computeBillingSummarySingleflight(*h, time.Now().UTC())
			detail.Billing = &b
		}
	}
	detail.CheckedAtMs = time.Now().UnixMilli()
	return detail, nil
}

func (s *Service) StorageUsageOverview(ctx context.Context, caller Caller, refresh bool) (map[string]any, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return nil, err
	}
	snapshot, err := s.Metrics.DiskUsage(ctx, refresh)
	if err != nil {
		return nil, errors.New("读取磁盘占用失败，请稍后重新核算")
	}
	hosts, err := s.Meta.ListHosts()
	if err != nil {
		return nil, err
	}
	retention, err := s.GetStorageRetentionChecked()
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(hosts))
	byHost := make(map[string]model.StorageUsageEntry, len(hosts))
	for _, h := range hosts {
		if caller.CanAccessHost(h) {
			names[h.ID] = h.Name
			if h.Status != model.HostStatusRetired {
				byHost[h.ID] = model.StorageUsageEntry{HostID: h.ID}
			}
		}
	}
	for _, e := range snapshot.Entries {
		if _, ok := names[e.HostID]; !ok && caller.IsHostScoped() {
			continue
		}
		byHost[e.HostID] = e
	}

	entries := make([]model.StorageUsageEntry, 0, len(byHost))
	var total, totalHostBytes, totalNetBytes int64
	for _, e := range byHost {
		if name, ok := names[e.HostID]; ok {
			e.HostName = name
			e.Ingest = s.hostIngest(e.HostID)
		}
		e.EffectiveMetricsDays, e.EffectiveNetworkDays, e.MetricsKeepDays, e.NetworkKeepDays = retention.EffectiveForHostNormalized(e.HostID)
		total += e.TotalBytes
		totalHostBytes += e.HostBytes
		totalNetBytes += e.NetBytes
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].TotalBytes != entries[j].TotalBytes {
			return entries[i].TotalBytes > entries[j].TotalBytes
		}
		ni := entries[i].HostName
		if ni == "" {
			ni = entries[i].HostID
		}
		nj := entries[j].HostName
		if nj == "" {
			nj = entries[j].HostID
		}
		return ni < nj
	})
	if caller.IsHostScoped() && len(retention.HostOverrides) > 0 {
		scopedOv := make(map[string]model.HostRetentionPolicy)
		for _, e := range entries {
			if ov, ok := retention.HostOverrides[e.HostID]; ok {
				scopedOv[e.HostID] = ov
			}
		}
		retention.HostOverrides = scopedOv
	}
	out := map[string]any{
		"scanned_at_ms":      snapshot.ScannedAt.UnixMilli(),
		"total_bytes":        total,
		"host_metrics_bytes": totalHostBytes,
		"net_metrics_bytes":  totalNetBytes,
		"retention":          retention,
		"hosts":              entries,
	}
	if !caller.IsHostScoped() {
		out["shard_cache"] = s.Metrics.ShardCacheStats()
	}
	return out, nil
}
