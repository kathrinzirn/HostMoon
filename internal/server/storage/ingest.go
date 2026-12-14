package storage

import "hostmoon/pkg/model"

func pendingSample(stats *model.StoreIngestCounters, ts int64) {
	stats.PendingRows++
	if stats.OldestPendingSampleMs == 0 || ts < stats.OldestPendingSampleMs {
		stats.OldestPendingSampleMs = ts
	}
}

// IngestStats 读取待写和提交中的实时统计，不触发落盘。
func (m *MetricsStore) IngestStats(id string) model.HostIngestStats {
	m.hostBufMu.Lock()
	host := m.hostIngest[id]
	for _, s := range m.hostPending[id] {
		pendingSample(&host, s.TimestampMs)
	}
	for _, s := range m.hostFlushingBatch[id] {
		pendingSample(&host, s.TimestampMs)
	}
	m.hostBufMu.Unlock()
	m.netBufMu.Lock()
	network := m.netIngest[id]
	for _, s := range m.netPending[id] {
		pendingSample(&network, s.TimestampMs)
	}
	for _, s := range m.netFlushingBatch[id] {
		pendingSample(&network, s.TimestampMs)
	}
	m.netBufMu.Unlock()
	return model.HostIngestStats{Metrics: host, Network: network}
}
