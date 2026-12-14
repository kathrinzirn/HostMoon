package model

import "math"

// HostMetricSample 为单次主机采集的宽表快照。
type HostMetricSample struct {
	TimestampMs int64  `json:"ts_ms"`
	BootID      string `json:"boot_id,omitempty"` // 同次启动标识，用于断连期间单调计数器增量分摊
	// CPU 分态占比 [0, 100]
	CPUUsedPct   float64 `json:"cpu_used_pct"`
	CPUUserPct   float64 `json:"cpu_user_pct"`
	CPUSysPct    float64 `json:"cpu_sys_pct"`
	CPUIOWaitPct float64 `json:"cpu_iowait_pct"`
	CPUIRQPct    float64 `json:"cpu_irq_pct"`
	CPUOtherPct  float64 `json:"cpu_other_pct"`
	CPUIdlePct   float64 `json:"cpu_idle_pct"`
	// 系统负载与运行时间
	Load1     float64 `json:"load1"`
	Load5     float64 `json:"load5"`
	Load15    float64 `json:"load15"`
	UptimeSec uint64  `json:"uptime_sec"`
	// 内存与 Swap（字节）
	MemTotalBytes uint64  `json:"mem_total_bytes"`
	MemUsedBytes  uint64  `json:"mem_used_bytes"`
	MemCacheBytes uint64  `json:"mem_cache_bytes"`
	MemFreeBytes  uint64  `json:"mem_free_bytes"`
	MemAvailBytes uint64  `json:"mem_avail_bytes"`
	MemUsedPct    float64 `json:"mem_used_pct"`
	SwapTotal     uint64  `json:"swap_total_bytes"`
	SwapUsed      uint64  `json:"swap_used_bytes"`
	// 根磁盘与磁盘 I/O（LXC 仅归属本容器根 LV）
	DiskTotalBytes uint64  `json:"disk_total_bytes"`
	DiskUsedBytes  uint64  `json:"disk_used_bytes"`
	DiskAvailBytes uint64  `json:"disk_avail_bytes"`
	DiskReadBps    float64 `json:"disk_read_bps"`
	DiskWriteBps   float64 `json:"disk_write_bps"`
	DiskIOUtilPct  float64 `json:"disk_io_util_pct"` // [0, 100]，-1 表示不可观测
	// 汇总物理网卡速率与累计计数器（用于账单周期和 95th 精确计算）
	NetRxBps           float64 `json:"net_rx_bps"`   // bits/s
	NetTxBps           float64 `json:"net_tx_bps"`   // bits/s
	NetRxBytesTotal    uint64  `json:"net_rx_total"` // 单调累计字节
	NetTxBytesTotal    uint64  `json:"net_tx_total"`
	NetCountersPartial bool    `json:"net_counters_partial,omitempty"` // 读取失败或部分指定接口缺失
	// Socket 深度指标（-1 表示当前平台不可观测）
	TCPEstab       int64   `json:"tcp_estab"`
	TCPTimeWait    int64   `json:"tcp_tw"`
	TCPRetransRate float64 `json:"tcp_retrans_rate"`
	TCPInSegsRate  float64 `json:"tcp_in_segs_rate"`
	TCPOutSegsRate float64 `json:"tcp_out_segs_rate"`
	TCPListenDrops float64 `json:"tcp_listen_drops"`
	SocketsUsed    int64   `json:"sockets_used"`
	UDPInUse       int64   `json:"udp_inuse"`
	// 非线性加权健康分 [0, 100] 及观测完整度 [0, 1]
	HealthScore    float64 `json:"health_score"`
	HealthCoverage float64 `json:"health_coverage"`
	// 可选明细（分区表与分物理网卡速率）
	Partitions []PartitionMetric `json:"partitions,omitempty"`
	NICs       []NICMetric       `json:"nics,omitempty"`
}

// PartitionMetric 描述单挂载点容量状态。
type PartitionMetric struct {
	Device     string  `json:"device"`
	Mountpoint string  `json:"mountpoint"`
	FSType     string  `json:"fstype"`
	TotalBytes uint64  `json:"total_bytes"`
	AvailBytes uint64  `json:"avail_bytes"`
	UsedBytes  uint64  `json:"used_bytes"`
	UsedPct    float64 `json:"used_pct"`
}

// NICByteCounters 独立于速率，区分真实零读数与旧 Agent 未上报。
type NICByteCounters struct {
	RxBytes uint64 `json:"rx_bytes"`
	TxBytes uint64 `json:"tx_bytes"`
}

// NICMetric 描述单张网卡的实时速率和累计字节。
type NICMetric struct {
	Name     string           `json:"name"`
	RxBps    float64          `json:"rx_bps"`
	TxBps    float64          `json:"tx_bps"`
	Counters *NICByteCounters `json:"counters,omitempty"`
}

// ComputeHealthScore 按幂函数计算健康分，
// 并对不可观测维度做权重重归一（不填零虚抬分数），同时返回完整度 coverage。
func ComputeHealthScore(cpuBusyPct, memUsedPct, diskIOUtilPct float64) (score float64, coverage float64) {
	clamp01 := func(v float64) float64 {
		if math.IsNaN(v) || v < 0 {
			return 0
		}
		if v > 1 {
			return 1
		}
		return v
	}

	var weightedSum, weightTotal float64

	if cpuBusyPct >= 0 {
		c := clamp01(cpuBusyPct / 100.0)
		s := math.Pow(clamp01(1.0-math.Pow(c, 1.3)), 1.0/3.0)
		weightedSum += s * 0.5
		weightTotal += 0.5
	}
	if memUsedPct >= 0 {
		m := clamp01(memUsedPct / 100.0)
		s := math.Pow(clamp01(1.0-math.Pow(m, 6.0)), 1.0/3.0)
		weightedSum += s * 0.3
		weightTotal += 0.3
	}
	if diskIOUtilPct >= 0 {
		d := clamp01(diskIOUtilPct / 100.0)
		s := math.Pow(clamp01(1.0-math.Pow(d, 1.1)), 0.5)
		weightedSum += s * 0.2
		weightTotal += 0.2
	}

	if weightTotal == 0 {
		return 0, 0
	}
	return (weightedSum / weightTotal) * 100.0, weightTotal
}

// BillingBoundaryEstimate 标出旧库无法拆分的计费桶。区间为 (from_ms, to_ms]。
// 该段应计流量下限是 0，上限分别为 RxBytes、TxBytes。账单已包含按时长分摊的估算值。
type BillingBoundaryEstimate struct {
	FromMs           int64  `json:"from_ms"`
	ToMs             int64  `json:"to_ms"`
	RxBytes          uint64 `json:"rx_bytes"`
	TxBytes          uint64 `json:"tx_bytes"`
	EstimatedRxBytes uint64 `json:"estimated_rx_bytes"`
	EstimatedTxBytes uint64 `json:"estimated_tx_bytes"`
}

// BillingSummary 表示某主机当前账单周期内的流量与 95th 带宽结算结果。
type BillingSummary struct {
	HostID          string  `json:"host_id"`
	Cycle           string  `json:"cycle"`
	PeriodStartMs   int64   `json:"period_start_ms"`
	PeriodEndMs     int64   `json:"period_end_ms"`
	TxBytes         uint64  `json:"tx_bytes"`
	RxBytes         uint64  `json:"rx_bytes"`
	TotalBytes      uint64  `json:"total_bytes"`
	BilledBytes     uint64  `json:"billed_bytes"` // 结合计费模式计算（固定 1.0x）
	QuotaBytes      uint64  `json:"quota_bytes"`
	QuotaUsedPct    float64 `json:"quota_used_pct"`
	TxP95Mbps       float64 `json:"tx_p95_mbps"`
	RxP95Mbps       float64 `json:"rx_p95_mbps"`
	BilledP95Mbps   float64 `json:"billed_p95_mbps"`
	ExpectedBuckets int     `json:"expected_buckets"`
	ObservedBuckets int     `json:"observed_buckets"`
	CoverageRatio   float64 `json:"coverage_ratio"` // 覆盖率 [0, 1]
	CoveragePct     float64 `json:"coverage_pct"`   // 覆盖率百分比 [0, 100]，用于 UI 展示“估算 · 覆盖率 xx%”

	CoveredMs            int64                    `json:"covered_ms"` // 计数器连续、完整且可比较的时长
	EffectiveCoveragePct float64                  `json:"effective_coverage_pct"`
	IncompleteIntervals  int                      `json:"incomplete_intervals"`
	BoundaryEstimate     *BillingBoundaryEstimate `json:"boundary_estimate,omitempty"`
}

const (
	DefaultMetricsKeepDays  = 180  // 节点监控数据默认保留 180 天（半年）
	DefaultNetworkKeepDays  = 365  // 网络探测数据默认保留 365 天（一年）
	MaxRawMetricsKeepDays   = 14   // 节点监控 5s 原始高频分片保留上限（超期由 1m/1h Rollup 支撑）
	MaxRawNetworkKeepDays   = 14   // 网络探测高频原始分片保留上限（超期由 5m/1h Rollup 支撑）
	MaxHostRollup1mKeepDays = 90   // 节点监控 1m 聚合保留上限（超期由 1h Rollup 支撑至配置上限）
	MaxNetRollup5mKeepDays  = 90   // 网络探测 5m 聚合保留上限（超期由 1h Rollup 支撑至配置上限）
	MaxRetentionKeepDays    = 3650 // 允许配置的最大保留天数（10 年）
)

// HostRetentionPolicy 定义单台主机的独立保留策略（0 表示继承全局默认）。
type HostRetentionPolicy struct {
	MetricsKeepDays int `json:"metrics_keep_days"`
	NetworkKeepDays int `json:"network_keep_days"`
}

// StorageRetentionConfig 持久化全局数据保留默认策略与逐节点覆写配置。
type StorageRetentionConfig struct {
	DefaultMetricsKeepDays int                            `json:"default_metrics_keep_days"`
	DefaultNetworkKeepDays int                            `json:"default_network_keep_days"`
	HostOverrides          map[string]HostRetentionPolicy `json:"host_overrides,omitempty"`
}

// Normalized 返回经默认值填充与合法边界裁剪后的保留策略副本。
func (c StorageRetentionConfig) Normalized() StorageRetentionConfig {
	out := StorageRetentionConfig{
		DefaultMetricsKeepDays: c.DefaultMetricsKeepDays,
		DefaultNetworkKeepDays: c.DefaultNetworkKeepDays,
		HostOverrides:          make(map[string]HostRetentionPolicy),
	}
	if out.DefaultMetricsKeepDays <= 0 {
		out.DefaultMetricsKeepDays = DefaultMetricsKeepDays
	} else if out.DefaultMetricsKeepDays > MaxRetentionKeepDays {
		out.DefaultMetricsKeepDays = MaxRetentionKeepDays
	}
	if out.DefaultNetworkKeepDays <= 0 {
		out.DefaultNetworkKeepDays = DefaultNetworkKeepDays
	} else if out.DefaultNetworkKeepDays > MaxRetentionKeepDays {
		out.DefaultNetworkKeepDays = MaxRetentionKeepDays
	}
	for hid, ov := range c.HostOverrides {
		if !ValidID(hid) {
			continue
		}
		if ov.MetricsKeepDays < 0 {
			ov.MetricsKeepDays = 0
		} else if ov.MetricsKeepDays > MaxRetentionKeepDays {
			ov.MetricsKeepDays = MaxRetentionKeepDays
		}
		if ov.NetworkKeepDays < 0 {
			ov.NetworkKeepDays = 0
		} else if ov.NetworkKeepDays > MaxRetentionKeepDays {
			ov.NetworkKeepDays = MaxRetentionKeepDays
		}
		if ov.MetricsKeepDays > 0 || ov.NetworkKeepDays > 0 {
			out.HostOverrides[hid] = ov
		}
	}
	return out
}

// EffectiveForHost 计算指定主机最终生效的节点监控与网络数据保留天数。
func (c StorageRetentionConfig) EffectiveForHost(hostID string) (metricsDays, networkDays int, customMetrics, customNetwork bool) {
	m, n, om, on := c.Normalized().EffectiveForHostNormalized(hostID)
	return m, n, om > 0, on > 0
}

// EffectiveForHostNormalized 批量查询已规范化的策略时直接查表，避免每台节点复制全部覆写。
func (c StorageRetentionConfig) EffectiveForHostNormalized(hostID string) (metricsDays, networkDays, overrideMetrics, overrideNetwork int) {
	ov := c.HostOverrides[hostID]
	metricsDays, networkDays = c.DefaultMetricsKeepDays, c.DefaultNetworkKeepDays
	if ov.MetricsKeepDays > 0 {
		metricsDays = ov.MetricsKeepDays
	}
	if ov.NetworkKeepDays > 0 {
		networkDays = ov.NetworkKeepDays
	}
	return metricsDays, networkDays, ov.MetricsKeepDays, ov.NetworkKeepDays
}

// StorageUsageEntry 统计每台主机在控制面磁盘上的真实占用及数据保留配置。
type StorageUsageEntry struct {
	Ingest               *HostIngestStats `json:"ingest,omitempty"`
	HostID               string           `json:"host_id"`
	HostName             string           `json:"host_name"`
	HostBytes            int64            `json:"host_metrics_bytes"`
	NetBytes             int64            `json:"net_metrics_bytes"`
	TotalBytes           int64            `json:"total_bytes"`
	ShardCount           int              `json:"shard_count"`
	MetricsKeepDays      int              `json:"metrics_keep_days"`      // 独立覆写值（0 表示继承全局默认）
	NetworkKeepDays      int              `json:"network_keep_days"`      // 独立覆写值（0 表示继承全局默认）
	EffectiveMetricsDays int              `json:"effective_metrics_days"` // 实际生效的节点监控保留天数
	EffectiveNetworkDays int              `json:"effective_network_days"` // 实际生效的网络数据保留天数
}
