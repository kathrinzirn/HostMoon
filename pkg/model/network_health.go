package model

// LinkHealthState 表示单条网络探测链路的 8 档实时健康状态枚举。
// 严重度优先级：outage > critical > lossy > degraded > elevated > recovering > healthy > unknown。
type LinkHealthState string

const (
	LinkHealthUnknown    LinkHealthState = "unknown"
	LinkHealthHealthy    LinkHealthState = "healthy"
	LinkHealthRecovering LinkHealthState = "recovering"
	LinkHealthElevated   LinkHealthState = "elevated"
	LinkHealthDegraded   LinkHealthState = "degraded"
	LinkHealthLossy      LinkHealthState = "lossy"
	LinkHealthCritical   LinkHealthState = "critical"
	LinkHealthOutage     LinkHealthState = "outage"
)

// LinkHealthSeverity 返回状态对应的严重度数值（越大越严重）。
func LinkHealthSeverity(s LinkHealthState) int {
	switch s {
	case LinkHealthOutage:
		return 7
	case LinkHealthCritical:
		return 6
	case LinkHealthLossy:
		return 5
	case LinkHealthDegraded:
		return 4
	case LinkHealthElevated:
		return 3
	case LinkHealthRecovering:
		return 2
	case LinkHealthHealthy:
		return 1
	default:
		return 0
	}
}

// NetLinkLiveDTO 描述始终锚定 [now - window_sec, now] 的原始高频实时指标（与用户所选 1h/6h/24h/7d 无关）。
type NetLinkLiveDTO struct {
	WindowSec   int     `json:"window_sec"`    // 默认 180（慢轮扩窗回退时 300）
	Rounds      int     `json:"rounds"`        // 有效轮次数
	Samples     int     `json:"samples"`       // 总发包数 sent_count（便于判断样本置信度）
	P50Ms       float64 `json:"p50_ms"`        // 实时窗精确中位数 RTT（ms）
	P95Ms       float64 `json:"p95_ms"`        // 实时窗精确 P95 RTT（ms）
	JitterMs    float64 `json:"jitter_ms"`     // 稳健跨包 σ = 1.4826 * MAD
	LossPct     float64 `json:"loss_pct"`      // 真实实时窗原始丢包率 [0, 100]
	UpdatedAtMs int64   `json:"updated_at_ms"` // 该链路最新原始样本时间戳
}

// NetLinkHealthDTO 描述基于 24h 去污染稳健基线 + 物理光纤路径的诊断态（全端同构、零敏感字段）。
// 刻意不含随时间漂移的 duration_sec，只传锚定样本时间戳的 started_at_ms / recovered_at_ms 以保护 ETag/304。
type NetLinkHealthDTO struct {
	State            LinkHealthState `json:"state"`
	FlowState        LinkHealthState `json:"flow_state,omitempty"`         // 真实物理链路流态（不受常态高丢包/范围开关抑制），供 3D 地球驱动实时传输动画
	Suppressed       bool            `json:"suppressed,omitempty"`         // 当告警 state 因范围开关或常态高丢包/长期不可达降噪被压回 healthy/unknown 时置 true
	SuppressReason   string          `json:"suppress_reason,omitempty"`    // 抑制原因轻标识：scope_filtered|chronic_loss|chronic_unreachable（零敏感信息）
	Reasons          []string        `json:"reasons,omitempty"`            // latency_spike|high_jitter|packet_loss|timeout|recovering|route_stretch|insufficient_samples
	BaselineSource   string          `json:"baseline_source,omitempty"`    // rollup_24h|window_fallback|insufficient
	BaselineP50Ms    float64         `json:"baseline_p50_ms,omitempty"`    // 去污染基线中位数（ms）
	BaselineMADMs    float64         `json:"baseline_mad_ms,omitempty"`    // 去污染基线 MAD（ms）
	BaselineJitterMs float64         `json:"baseline_jitter_ms,omitempty"` // 去污染基线轮内抖动中位数（ms）
	BaselineLossPct  float64         `json:"baseline_loss_pct,omitempty"`  // 去污染基线丢包率中位数（%）
	Ratio            float64         `json:"ratio,omitempty"`              // live.p50_ms / baseline_p50_ms
	DeltaMs          float64         `json:"delta_ms,omitempty"`           // live.p50_ms - baseline_p50_ms
	ZScore           float64         `json:"z_score,omitempty"`            // delta_ms / sigma_eff
	PathDistanceKM   float64         `json:"path_distance_km,omitempty"`   // 沿 waypoints 折线累计大圆距离（无则直连）
	DirectDistanceKM float64         `json:"direct_distance_km,omitempty"` // 起终点球面直连大圆距离
	FiberRTTMs       float64         `json:"fiber_rtt_ms,omitempty"`       // path_distance_km / 102.0
	ExpectedRTTMs    float64         `json:"expected_rtt_ms,omitempty"`    // max(6.0, 6.0 + 1.35 * fiber_rtt_ms)
	Stretch          float64         `json:"stretch,omitempty"`            // live.p50_ms / expected_rtt_ms
	StartedAtMs      *int64          `json:"started_at_ms,omitempty"`      // 精确到单轮的异常起始时刻
	RecoveredAtMs    *int64          `json:"recovered_at_ms,omitempty"`    // recovering 态最近异常恢复时刻
}

// NetHealthGroupDTO 描述共因聚合态势条（游客端 members 严格填 public_target_id，严禁 IP/hostname/host_id）。
type NetHealthGroupDTO struct {
	Scope         string          `json:"scope"`                   // source | route | isp | region | target
	Key           string          `json:"key"`                     // 如 "CUP-9929" | "联通" | "APAC" | "source"
	Label         string          `json:"label"`                   // 脱敏可读名
	Family        string          `json:"family,omitempty"`        // ipv4 | ipv6
	Protocol      ProbeProtocol   `json:"protocol,omitempty"`      // tcp | icmp | tls
	RouteTier     string          `json:"route_tier,omitempty"`    // premium | direct | transit | normal
	ISPs          []string        `json:"isps,omitempty"`          // 如 ["联通","教育网"]
	Cities        []string        `json:"cities,omitempty"`        // IATA 列表，如 ["PEK","SHA","CAN"]
	State         LinkHealthState `json:"state"`                   // 受影响成员最高严重度
	Members       []string        `json:"members"`                 // 管理端 target_id；游客端 public_target_id
	AffectedCount int             `json:"affected_count"`          // 受影响成员数
	MemberTotal   int             `json:"member_total"`            // 该分组总成员数
	StartedAtMs   *int64          `json:"started_at_ms,omitempty"` // 受影响成员最早异常起始时刻
	RecoveredAtMs *int64          `json:"recovered_at_ms,omitempty"`
	LiveP50Ms     float64         `json:"live_p50_ms,omitempty"` // 受影响成员中位实时 P50
	BaselineP50Ms float64         `json:"baseline_p50_ms,omitempty"`
	Ratio         float64         `json:"ratio,omitempty"`     // 受影响成员中位倍率
	JitterMs      float64         `json:"jitter_ms,omitempty"` // 受影响成员中位抖动
	LossPct       float64         `json:"loss_pct,omitempty"`  // 受影响成员中位丢包率
}

// NetIncidentSpanDTO 描述趋势图单段权威异常区段（≤20 段，无内部 ID）。
type NetIncidentSpanDTO struct {
	StartMs     int64           `json:"start_ms"`
	EndMs       *int64          `json:"end_ms"` // null 表示进行中
	State       LinkHealthState `json:"state"`  // degraded | lossy | critical | outage
	PeakP50Ms   float64         `json:"peak_p50_ms,omitempty"`
	PeakP95Ms   float64         `json:"peak_p95_ms,omitempty"`
	PeakLossPct float64         `json:"peak_loss_pct"`
}

// NetSeriesMetaDTO 为管理端 /api/v1/network/series?include_meta=1 返回的包络结构。
type NetSeriesMetaDTO struct {
	Samples          []NetProbeSample     `json:"samples"`
	BaselineSource   string               `json:"baseline_source,omitempty"`
	BaselineP50Ms    float64              `json:"baseline_p50_ms,omitempty"`
	BaselineMADMs    float64              `json:"baseline_mad_ms,omitempty"`
	BaselineJitterMs float64              `json:"baseline_jitter_ms,omitempty"`
	BaselineLossPct  float64              `json:"baseline_loss_pct,omitempty"`
	Incidents        []NetIncidentSpanDTO `json:"incidents"`
}

// PublicNetSeriesMetaDTO 为游客端 /api/public/network/series?include_meta=1 返回的脱敏包络结构。
type PublicNetSeriesMetaDTO struct {
	Samples          []PublicNetSeriesSampleDTO `json:"samples"`
	BaselineSource   string                     `json:"baseline_source,omitempty"`
	BaselineP50Ms    float64                    `json:"baseline_p50_ms,omitempty"`
	BaselineMADMs    float64                    `json:"baseline_mad_ms,omitempty"`
	BaselineJitterMs float64                    `json:"baseline_jitter_ms,omitempty"`
	BaselineLossPct  float64                    `json:"baseline_loss_pct,omitempty"`
	Incidents        []NetIncidentSpanDTO       `json:"incidents"`
}
