package model

import (
	"time"

	"hostmoon/pkg/geo"
)

// RouteBatchItem 描述同轮中国四网追踪中的单条结果，供告警引擎做同运营商聚合评估。
type RouteBatchItem struct {
	Prev         *NetTraceRecord
	Curr         NetTraceRecord
	RouteChanged bool
}

// PublicNetworkSourceMetaDTO 描述可供游客按需切换的网络观测源目录（轻量元数据，用于首屏快速渲染）。
type PublicNetworkSourceMetaDTO struct {
	SourcePublicID string          `json:"source_public_id"`
	SourceAlias    string          `json:"source_alias"`
	SourceIATA     string          `json:"source_iata,omitempty"`
	SourceRegion   string          `json:"source_region,omitempty"`
	SourceLat      float64         `json:"source_lat,omitempty"`
	SourceLon      float64         `json:"source_lon,omitempty"`
	AllowChinaISP  bool            `json:"allow_china_isp"`
	AllowGlobalNet bool            `json:"allow_global_net"`
	HasChinaISP    bool            `json:"has_china_isp"`
	HasGlobalNet   bool            `json:"has_global_net"`
	TargetCount    int             `json:"target_count"`
	AlertCount     int             `json:"alert_count,omitempty"`
	WorstState     LinkHealthState `json:"worst_state,omitempty"`
}

// PublicRegionStatDTO 为游客网络大区汇总指标。
type PublicRegionStatDTO struct {
	Region     string  `json:"region"`
	NodeCount  int     `json:"node_count"`
	AvgP50Ms   float64 `json:"avg_p50_ms"`
	AvgP95Ms   float64 `json:"avg_p95_ms"`
	AvgLossPct float64 `json:"avg_loss_pct"`
}

// PublicNetPointDTO 为游客网络拓扑/排行单点视图（彻底隐藏 target_host_id、relay_host_id 与真实地址）。
type PublicNetPointDTO struct {
	PublicTargetID string            `json:"public_target_id"`
	PeerPublicID   string            `json:"peer_public_id,omitempty"` // 已发布的直连对端，与观测源使用同一公开 ID
	TraceTargets   map[string]string `json:"trace_targets,omitempty"`  // 该对端仍有公开历史的地址族 → public_target_id
	TraceEnabled   bool              `json:"trace_enabled"`
	TargetName     string            `json:"target_name"`
	Category       string            `json:"category,omitempty"`
	Region         string            `json:"region,omitempty"`
	IATA           string            `json:"iata,omitempty"`
	City           string            `json:"city,omitempty"`
	ISP            string            `json:"isp,omitempty"`
	Lat            float64           `json:"lat"`
	Lon            float64           `json:"lon"`
	Protocol       ProbeProtocol     `json:"protocol"`
	Family         string            `json:"family"`
	RouteMode      ProbeRouteMode    `json:"route_mode"`
	ViaRelay       bool              `json:"via_relay,omitempty"`
	P50Ms          float64           `json:"p50_ms"`
	P95Ms          float64           `json:"p95_ms"`
	MeanMs         float64           `json:"mean_ms"`
	MinMs          float64           `json:"min_ms"`
	MaxMs          float64           `json:"max_ms"`
	StdDevMs       float64           `json:"stddev_ms"`
	LossPct        float64           `json:"loss_pct"`
	AvailPct       float64           `json:"avail_pct"`
	Coverage       float64           `json:"coverage"`
	SampleCount    int               `json:"sample_count"`
	Status         string            `json:"status"`
	LastTsMs       int64             `json:"last_ts_ms"`
	Live           *NetLinkLiveDTO   `json:"live,omitempty"`
	Health         *NetLinkHealthDTO `json:"health,omitempty"`
}

// PublicChinaISPCellDTO 为游客面板中国四网（已配置城市 × 电信/联通/移动/教育网）单格只读脱敏摘要。
type PublicChinaISPCellDTO struct {
	PublicTargetID string              `json:"public_target_id"`
	TraceEnabled   bool                `json:"trace_enabled"`
	Name           string              `json:"name"`
	City           string              `json:"city"`
	IATA           string              `json:"iata"`
	ISP            string              `json:"isp"`
	Protocol       ProbeProtocol       `json:"protocol"`
	Family         string              `json:"family"`
	Port           int                 `json:"port,omitempty"`
	MeanMs         float64             `json:"mean_ms"`
	P50Ms          float64             `json:"p50_ms"`
	P95Ms          float64             `json:"p95_ms"`
	MinMs          float64             `json:"min_ms"`
	MaxMs          float64             `json:"max_ms"`
	StdDevMs       float64             `json:"stddev_ms"`
	LossPct        float64             `json:"loss_pct"`
	AvailPct       float64             `json:"avail_pct"`
	SampleCount    int                 `json:"sample_count"`
	Status         string              `json:"status"`
	LastTsMs       int64               `json:"last_ts_ms"`
	RouteLabel     string              `json:"route_label,omitempty"`
	RoutePath      string              `json:"route_path,omitempty"`
	RouteDetail    string              `json:"route_detail,omitempty"`
	RouteTier      string              `json:"route_tier,omitempty"`
	HopCount       int                 `json:"hop_count,omitempty"`
	RouteWaypoints []geo.TraceWaypoint `json:"route_waypoints,omitempty"` // 脱敏途经城市坐标（严禁含 IP / 主机名）
	Live           *NetLinkLiveDTO     `json:"live,omitempty"`
	Health         *NetLinkHealthDTO   `json:"health,omitempty"`
}

// PublicNetworkTraceDTO 仅提供当前公开目标的最近 20 轮脱敏结果，按采集时间倒序。
type PublicNetworkTraceDTO struct {
	Items []PublicTraceRoundDTO `json:"items"`
}

type PublicTraceRoundDTO struct {
	CollectedAt time.Time                `json:"collected_at"`
	Forward     PublicTraceDirectionDTO  `json:"forward"`
	Reverse     *PublicTraceDirectionDTO `json:"reverse,omitempty"` // 仅全球网络有真实反向采集
}

type PublicTraceDirectionDTO struct {
	Protocol         string              `json:"protocol"` // 仅返回已知协议名，不返回配置端口
	Status           string              `json:"status"`
	UsedPublicEgress bool                `json:"used_public_egress,omitempty"` // 仅标注实测终点类型，禁止回传入口、出口原址或端口
	HopCount         int                 `json:"hop_count"`
	FinalRTTMs       float64             `json:"final_rtt_ms"`
	Hops             []PublicTraceHopDTO `json:"hops"`
}

// PublicTraceHopDTO 不复用 TraceHop，避免新增原始字段意外进入公开接口。
type PublicTraceHopDTO struct {
	TTL     int     `json:"ttl"`
	IP      string  `json:"ip"` // IPv4 仅显示前 16 位，IPv6 仅显示前 32 位，私网留空
	ASN     string  `json:"asn"`
	RTTMs   float64 `json:"rtt_ms"`
	LossPct float64 `json:"loss_pct"`
	Timeout bool    `json:"timeout"`
}

// PublicNetSeriesSampleDTO 为游客只读延迟趋势采样点（严禁携带 resolved_ip / host_id / relay 标识）。
type PublicNetSeriesSampleDTO struct {
	TimestampMs  int64     `json:"ts_ms"`
	SentCount    int       `json:"sent_count"`
	SuccessCount int       `json:"success_count"`
	TimeoutCount int       `json:"timeout_count"`
	LossPct      float64   `json:"loss_pct"`
	StatusCode   string    `json:"status_code"`
	MinMs        float64   `json:"min_ms"`
	MeanMs       float64   `json:"mean_ms"`
	P50Ms        float64   `json:"p50_ms"`
	MaxMs        float64   `json:"max_ms"`
	P95Ms        float64   `json:"p95_ms"`
	StdDevMs     float64   `json:"stddev_ms"`
	RawSamplesMs []float64 `json:"raw_samples_ms,omitempty"`
	HistBuckets  []uint32  `json:"hist_buckets,omitempty"`
}

// PublicNetworkDTO 为游客中国四网与全球网络测速视图（彻底隐藏 source_host_id 与中继标识）。
type PublicNetworkDTO struct {
	SourcePublicID             string                  `json:"source_public_id"`
	SourceAlias                string                  `json:"source_alias"`
	SourceIATA                 string                  `json:"source_iata,omitempty"`
	SourceRegion               string                  `json:"source_region,omitempty"`
	SourceLat                  float64                 `json:"source_lat"`
	SourceLon                  float64                 `json:"source_lon"`
	AllowChinaISP              bool                    `json:"allow_china_isp"`
	AllowGlobalNet             bool                    `json:"allow_global_net"`
	HasChinaISP                bool                    `json:"has_china_isp"`
	HasGlobalNet               bool                    `json:"has_global_net"`
	AnomalyPremiumThreeISPOnly bool                    `json:"anomaly_premium_three_isp_only"`
	AnomalySensitivity         AnomalySensitivity      `json:"anomaly_sensitivity,omitempty"`
	Protocol                   string                  `json:"protocol,omitempty"`
	Family                     string                  `json:"family,omitempty"`
	GlobalAvgMs                float64                 `json:"global_avg_ms"`
	GlobalP50Ms                float64                 `json:"global_p50_ms"`
	TargetCount                int                     `json:"target_count"`
	CityCount                  int                     `json:"city_count"`
	ChinaISP                   []PublicChinaISPCellDTO `json:"china_isp,omitempty"`
	RegionStats                []PublicRegionStatDTO   `json:"region_stats"`
	CityRanking                []PublicNetPointDTO     `json:"city_ranking"`
	TargetRanking              []PublicNetPointDTO     `json:"target_ranking"`
	HealthGroups               []NetHealthGroupDTO     `json:"health_groups,omitempty"`
	Backbone                   *BackboneTopologyDTO    `json:"backbone,omitempty"` // 全球骨干无源 Mesh 拓扑（含每节点到其他 peer 平均延迟，严格脱敏）
}

// BackboneNodeDTO 描述全球骨干预览中的单个去重物理节点及其到其他 peer 节点的真实平均延迟。
type BackboneNodeDTO struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	IATA       string  `json:"iata,omitempty"`
	Region     string  `json:"region,omitempty"`
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	PeerCount  int     `json:"peer_count"`
	AvgP50Ms   float64 `json:"avg_p50_ms,omitempty"`
	AvgP95Ms   float64 `json:"avg_p95_ms,omitempty"`
	AvgMaxMs   float64 `json:"avg_max_ms,omitempty"`
	V4P50Ms    float64 `json:"v4_p50_ms,omitempty"`
	V4P95Ms    float64 `json:"v4_p95_ms,omitempty"`
	V4MaxMs    float64 `json:"v4_max_ms,omitempty"`
	V6P50Ms    float64 `json:"v6_p50_ms,omitempty"`
	V6P95Ms    float64 `json:"v6_p95_ms,omitempty"`
	V6MaxMs    float64 `json:"v6_max_ms,omitempty"`
	AvgLossPct float64 `json:"avg_loss_pct"`
}

// BackboneEdgeDTO 描述全球骨干预览中两台物理节点间的无向聚合延迟边。
type BackboneEdgeDTO struct {
	FromID         string          `json:"from_id"`
	ToID           string          `json:"to_id"`
	P50Ms          float64         `json:"p50_ms"`
	P95Ms          float64         `json:"p95_ms"`
	MaxMs          float64         `json:"max_ms"`
	LossPct        float64         `json:"loss_pct"`
	LiveP50Ms      float64         `json:"live_p50_ms,omitempty"`
	LiveLossPct    float64         `json:"live_loss_pct,omitempty"`
	LiveJitterMs   float64         `json:"live_jitter_ms,omitempty"`
	State          LinkHealthState `json:"state,omitempty"`
	FlowState      LinkHealthState `json:"flow_state,omitempty"`
	Suppressed     bool            `json:"suppressed,omitempty"`
	SuppressReason string          `json:"suppress_reason,omitempty"`
	ExpectedRTTMs  float64         `json:"expected_rtt_ms,omitempty"`
	Stretch        float64         `json:"stretch,omitempty"`
}

// BackboneTopologyDTO 为管理端与游客端共用的无源全球骨干 Mesh 视图。
type BackboneTopologyDTO struct {
	Nodes []BackboneNodeDTO `json:"nodes"`
	Edges []BackboneEdgeDTO `json:"edges"`
}
