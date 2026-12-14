package model

import (
	"encoding/json"
	"strings"
	"time"
)

// AlertRuleKind 标识告警条件。
type AlertRuleKind string

const (
	AlertHostOffline       AlertRuleKind = "host_offline"
	AlertInboundAnomaly    AlertRuleKind = "inbound_bandwidth_anomaly" // 对应原 RX>100Mbps & TX<0.8*RX，客观命名
	AlertCPUPct            AlertRuleKind = "cpu_pct"
	AlertMemPct            AlertRuleKind = "mem_pct"
	AlertDiskPct           AlertRuleKind = "disk_pct"
	AlertBillingQuota      AlertRuleKind = "billing_quota_pct"
	AlertNetLoss           AlertRuleKind = "net_loss_pct"
	AlertNetLatency        AlertRuleKind = "net_latency_ms"
	AlertNetJitter         AlertRuleKind = "net_jitter_ms"
	AlertNetLossRise       AlertRuleKind = "net_loss_rise_pct"
	AlertNetRouteChange    AlertRuleKind = "net_route_change"
	AlertNetHealthDegraded AlertRuleKind = "net_health_degraded"
	AlertServiceDown       AlertRuleKind = "service_down"
	AlertTaskFailed        AlertRuleKind = "task_failed"
	AlertCertExpiring      AlertRuleKind = "cert_expiring_days"
)

// Available 用于隔离旧库中当前构建未启用的规则，保留原始数据。
func (k AlertRuleKind) Available() bool {
	switch k {
	case AlertServiceDown:
		return ServiceProbeEnabled()
	case AlertTaskFailed:
		return AutomationEnabled()
	default:
		return NetworkEnabled() || !strings.HasPrefix(string(k), "net_")
	}
}

// AlertNetScope 定义网络质量与路由变动规则的精细维度过滤（空切片表示不限）。
type AlertNetScope struct {
	Categories    []string `json:"categories,omitempty"`      // global | china_isp | mesh | custom
	ISPs          []string `json:"isps,omitempty"`            // 电信 | 联通 | 移动 | 教育网
	IATAs         []string `json:"iatas,omitempty"`           // PEK | SHA | CAN | NRT | SIN ...
	Families      []string `json:"families,omitempty"`        // ipv4 | ipv6
	Protocols     []string `json:"protocols,omitempty"`       // tcp | icmp | tls
	TargetHostIDs []string `json:"target_host_ids,omitempty"` // 限定目标纳管主机
	TargetIDs     []string `json:"target_ids,omitempty"`      // 限定具体探测目标 ID
}

// AlertConditionConfig 定义动态历史基线与评估平滑窗口配置（用于延迟/丢包等规则）。
type AlertConditionConfig struct {
	CompareMode    string  `json:"compare_mode,omitempty"`     // absolute(默认) | rise_pct | rise_abs
	BaselineWindow string  `json:"baseline_window,omitempty"`  // 1h | 6h | 24h(默认) | 3d | 7d | prev_day_same_hour
	EvalWindowSec  int     `json:"eval_window_sec,omitempty"`  // 当前评估平滑窗秒数：0(单轮) | 60 | 180 | 300
	MinAbsDelta    float64 `json:"min_abs_delta,omitempty"`    // rise_pct 防小基数误报的最小绝对增幅（如 +15ms）
	MinBaselinePts int     `json:"min_baseline_pts,omitempty"` // 历史基线最少有效样本数（默认 5）
	MetricStat     string  `json:"metric_stat,omitempty"`      // p50 | mean | p95
}

// AlertRoutePolicy 定义中国四网路由变动的聚合触发与降噪策略（用于 net_route_change）。
type AlertRoutePolicy struct {
	AggregateMode string  `json:"aggregate_mode,omitempty"` // host_isp_all | host_isp_min | scope_isp_all | single
	MinCities     int     `json:"min_cities,omitempty"`     // host_isp_min 时至少 N 个城市变动
	MinRatioPct   float64 `json:"min_ratio_pct,omitempty"`  // host_isp_min / scope_isp_all 最低变动比例 (0-100]
	ChangeType    string  `json:"change_type,omitempty"`    // any | label_only | downgrade_only
	ConfirmRuns   int     `json:"confirm_runs,omitempty"`   // 连续确认轮次：1(默认) | 2
}

// AlertQuietHours 定义规则每日免打扰静默时段（如晚高峰 20:00-23:30）。
type AlertQuietHours struct {
	Enabled  bool   `json:"enabled"`
	Start    string `json:"start,omitempty"`    // "HH:MM"
	End      string `json:"end,omitempty"`      // "HH:MM"（支持跨午夜）
	Timezone string `json:"timezone,omitempty"` // 默认 Asia/Shanghai
}

// AlertRule 定义实时流式告警规则（新增字段均 omitempty，完全兼容历史规则数据）。
type AlertRule struct {
	ID             string                `json:"id"`
	Name           string                `json:"name"`
	Kind           AlertRuleKind         `json:"kind"`
	Severity       string                `json:"severity"` // info | warning | critical
	ScopeHostIDs   []string              `json:"scope_host_ids,omitempty"`
	ScopeFolderIDs []string              `json:"scope_folder_ids,omitempty"` // 按主机分组生效
	ScopeTags      []string              `json:"scope_tags,omitempty"`
	ExcludeHosts   []string              `json:"exclude_hosts,omitempty"`
	NetScope       *AlertNetScope        `json:"net_scope,omitempty"`
	Condition      *AlertConditionConfig `json:"condition,omitempty"`
	RoutePolicy    *AlertRoutePolicy     `json:"route_policy,omitempty"`
	Threshold      float64               `json:"threshold"`
	SecondaryVal   float64               `json:"secondary_val,omitempty"` // 如入站异常比率 0.8
	ForSeconds     int                   `json:"for_seconds"`             // 持续时间防抖
	CooldownSec    int                   `json:"cooldown_sec"`            // 冷却防风暴
	ChannelIDs     []string              `json:"channel_ids,omitempty"`
	NotifyRecovery *bool                 `json:"notify_recovery,omitempty"` // nil/true=发送恢复通知；false=仅落库不发外部恢复通知
	QuietHours     *AlertQuietHours      `json:"quiet_hours,omitempty"`
	SummaryTpl     string                `json:"summary_tpl,omitempty"`
	Enabled        bool                  `json:"enabled"`
	SilencedUntil  *time.Time            `json:"silenced_until,omitempty"`
	CreatedAt      time.Time             `json:"created_at"`
	UpdatedAt      time.Time             `json:"updated_at"`
}

// AlertRulePreviewMatch 描述规则试算预览中的单条对象评估快照。
type AlertRulePreviewMatch struct {
	HostID        string  `json:"host_id,omitempty"`
	HostName      string  `json:"host_name,omitempty"`
	TargetRef     string  `json:"target_ref,omitempty"`
	TargetLabel   string  `json:"target_label,omitempty"`
	CurrentValue  float64 `json:"current_value"`
	BaselineValue float64 `json:"baseline_value,omitempty"`
	DeltaValue    float64 `json:"delta_value,omitempty"`
	DeltaPct      float64 `json:"delta_pct,omitempty"`
	Unit          string  `json:"unit,omitempty"`
	Breached      bool    `json:"breached"`
	Summary       string  `json:"summary"`
}

// AlertRulePreviewResult 返回告警规则试算结果（不落库、不发通知，供保存前校验阈值合理性）。
type AlertRulePreviewResult struct {
	CoveredHosts   int                     `json:"covered_hosts"`
	CoveredTargets int                     `json:"covered_targets"`
	MatchedCount   int                     `json:"matched_count"`
	Note           string                  `json:"note,omitempty"`
	Matches        []AlertRulePreviewMatch `json:"matches"`
	TopNear        []AlertRulePreviewMatch `json:"top_near"`
}

// AlertIncident 状态常量（通知类一次性事件固定使用 notified，绝不进入 firing）。
const (
	IncidentStatePending  = "pending"
	IncidentStateFiring   = "firing"
	IncidentStateResolved = "resolved"
	IncidentStateNotified = "notified"
)

// AlertIncident 表示从 pending -> firing -> resolved 的有版本告警事件，以及一次性 notified 通知事件。
type AlertIncident struct {
	ID          string        `json:"id"`
	RuleID      string        `json:"rule_id"`
	RuleName    string        `json:"rule_name"`
	RuleKind    AlertRuleKind `json:"rule_kind"`
	HostID      string        `json:"host_id,omitempty"`
	HostName    string        `json:"host_name,omitempty"`
	TargetRef   string        `json:"target_ref,omitempty"`
	Severity    string        `json:"severity"`
	State       string        `json:"state"` // pending | firing | resolved | notified
	Version     int64         `json:"version"`
	Value       float64       `json:"value"`
	Summary     string        `json:"summary"`
	ContextJSON string        `json:"context_json,omitempty"` // 对外推送的精简上下文
	CausationID string        `json:"causation_id,omitempty"` // 关联原始事件
	AckBy       string        `json:"ack_by,omitempty"`
	AckAt       *time.Time    `json:"ack_at,omitempty"`
	StartedAt   time.Time     `json:"started_at"`
	LastEvalAt  time.Time     `json:"last_eval_at"`
	ResolvedAt  *time.Time    `json:"resolved_at,omitempty"`
}

// OutboxEvent 表示持久化的告警与通知出站事件（支持崩溃恢复与 SSE 游标回放）。
type OutboxEvent struct {
	Seq         int64     `json:"seq,omitempty"` // SQLite rowid，严格单调递增
	ID          string    `json:"id"`
	Topic       string    `json:"topic"`
	ChannelID   string    `json:"channel_id,omitempty"`
	PayloadJSON string    `json:"payload_json"`
	Status      string    `json:"status"` // pending | done | dead
	Attempts    int       `json:"attempts"`
	NextTryAt   time.Time `json:"next_try_at"`
	LastError   string    `json:"last_error,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type ChannelBacklog struct {
	Count       int       `json:"count"`
	OldestAt    time.Time `json:"oldest_at"`
	NextRetryMs int64     `json:"next_retry_ms,omitempty"`
}

// WebhookChannelKind 和 TelegramMentionKey 供表单、接口校验、存储和实际投递共用。
func WebhookChannelKind() string {
	kind := "webhook"
	return kind
}

func TelegramMentionKey() string {
	key := "mention"
	return key
}

// AlertChannel 支持 Telegram Bot 与 Webhook（SSE 事件流原生内置）。
type AlertChannel struct {
	Backlog   *ChannelBacklog `json:"backlog,omitempty"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Kind      string          `json:"kind"` // telegram | WebhookChannelKind()
	Enabled   bool            `json:"enabled"`
	Config    map[string]any  `json:"config"` // API 输出时自动脱敏 secret/bot_token
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// AccessMode 定义管理端访问范围。
type AccessMode string

const (
	AccessLANOnly   AccessMode = "lan_only"
	AccessAllowlist AccessMode = "allowlist"
	AccessPublic    AccessMode = "public"
)

// MCPAllowlistMode 只决定 MCP 使用哪份 IP 白名单，不改变管理端的访问范围。
type MCPAllowlistMode string

const (
	MCPAllowlistIndependent MCPAllowlistMode = "independent"
	MCPAllowlistAdmin       MCPAllowlistMode = "admin"
	MCPAllowlistCombined    MCPAllowlistMode = "combined"
)

// 零值仅表示旧配置或部分更新未提供该字段。显式 null 或空字符串必须被校验拒绝。
// 库中已存在无效值时，仅阻断 MCP，管理端仍可读取并修复规则。
func (m *MCPAllowlistMode) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value == "" {
		value = "invalid"
	}
	*m = MCPAllowlistMode(value)
	return nil
}

// AccessPolicy 分别控制管理端和 MCP 的访问范围。
type AccessPolicy struct {
	AdminMode            AccessMode       `json:"admin_mode"`
	TrustedProxies       []string         `json:"trusted_proxies"`
	LANAllowCIDRs        []string         `json:"lan_allow_cidrs"`         // 显式认可的内网与 Tailnet 段，不隐式放行任意网段
	AdminAllowCIDRs      []string         `json:"admin_allow_cidrs"`       // 自定义源 IP/CIDR 白名单
	MCPPublicEnabled     bool             `json:"mcp_public_enabled"`      // 默认 true，与管理端解耦
	MCPRequirePQ         bool             `json:"mcp_require_pq"`          // 默认 false（兼容暂不支持 ML-KEM 的外部 MCP 客户端如 Codex CLI）；开启后强制要求 ML-KEM 后量子密钥交换
	MCPManagedEgressOnly bool             `json:"mcp_managed_egress_only"` // 仅允许在线 Agent 当前会话已验证的出口 IP
	MCPAllowlistMode     MCPAllowlistMode `json:"mcp_allowlist_mode,omitempty"`
	MCPAllowCIDRs        []string         `json:"mcp_allow_cidrs,omitempty"` // MCP 自己的名单，共用管理端名单时保留
	MCPRateLimitPerMin   int              `json:"mcp_rate_limit_per_min"`
	UpdatedAt            time.Time        `json:"updated_at"`
}

// PublicPortalConfig 定义游客纯只读展示面板（如 status.example.com）的自定义白名单发布配置。
type PublicPortalConfig struct {
	Enabled                   bool      `json:"enabled"`
	SiteTitle                 string    `json:"site_title"`
	Subtitle                  string    `json:"subtitle"`
	Announcement              string    `json:"announcement"`
	DefaultTheme              string    `json:"default_theme"` // dark | light
	ShowNodesTab              bool      `json:"show_nodes_tab"`
	ShowNetworkTab            bool      `json:"show_network_tab"`
	ShowCompareInPublic       bool      `json:"show_compare_in_public"`
	ShowMeshInPublic          bool      `json:"show_mesh_in_public"`
	ShowChinaTraces           bool      `json:"show_china_traces"`                       // 允许查看四网脱敏逐跳历史，默认关闭
	ShowGlobalTraces          bool      `json:"show_global_traces"`                      // 允许查看已选互测链路的脱敏双向逐跳历史，默认关闭
	ShowNetworkAlerts         *bool     `json:"show_network_alerts,omitempty"`           // 是否在游客端展示网络状态告警（默认 true；关闭后游客端完全隐藏异常告警态与告警条）
	PublicChinaSourceHostIDs  []string  `json:"public_china_source_host_ids,omitempty"`  // 「中国四网」允许游客查看的观测节点 ID 白名单
	PublicGlobalSourceHostIDs []string  `json:"public_global_source_host_ids,omitempty"` // 「全球网络」允许游客查看的观测节点 ID 白名单
	NetworkSourcesSplit       bool      `json:"network_sources_split,omitempty"`         // 是否启用中国四网与全球网络节点独立白名单（区分旧配置继承与主动清空）
	GlobalMeshOnlySelected    bool      `json:"global_mesh_only_selected,omitempty"`     // 为 true 时，全球网络节点互测链路仅展示已勾选全球网络节点之间的对端
	ProjectionVersion         int64     `json:"projection_version"`
	UpdatedAt                 time.Time `json:"updated_at"`
}

// EffectiveShowNetworkAlerts 返回游客面板是否展示网络状态告警（未配置时默认 true，兼容旧配置）。
func (c PublicPortalConfig) EffectiveShowNetworkAlerts() bool {
	return NetworkEnabled() && (c.ShowNetworkAlerts == nil || *c.ShowNetworkAlerts)
}

// TokenScope 定义 API / MCP Bearer Token 的权限分级。
type TokenScope string

const (
	ScopeReadOnly    TokenScope = "read_only"
	ScopeOpsStandard TokenScope = "ops_standard"
	ScopeAdminFull   TokenScope = "admin_full"
)

// APIToken 为 Web API、CLI 与公网 MCP 提供作用域化鉴权凭证。
type APIToken struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Prefix       string     `json:"prefix"`
	Scope        TokenScope `json:"scope"`
	AllowedTags  []string   `json:"allowed_tags,omitempty"` // 为空表示不限标签
	AllowedHosts []string   `json:"allowed_hosts,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
	Revoked      bool       `json:"revoked"`
	CreatedAt    time.Time  `json:"created_at"`
}

// AuditEntry 记录所有 Web/API/MCP/Agent 关键管理与执行审计。
type AuditEntry struct {
	ID       int64     `json:"id"`
	At       time.Time `json:"at"`
	Actor    string    `json:"actor"`
	SourceIP string    `json:"source_ip"`
	Action   string    `json:"action"`
	Resource string    `json:"resource"`
	Detail   string    `json:"detail"`
	Result   string    `json:"result"`
}

// --- 游客纯只读展示面板严格白名单脱敏 DTO（绝不含任何内部 host_id、relay_host_id、内网地址或原始 PublicSourceHostIDs） ---

// PublicPortalSettingsDTO 为游客端脱敏后的页面展示配置，彻底剥离 PublicSourceHostIDs 等内部标识。
type PublicPortalSettingsDTO struct {
	Enabled             bool   `json:"enabled"`
	SiteTitle           string `json:"site_title"`
	Subtitle            string `json:"subtitle"`
	Announcement        string `json:"announcement,omitempty"`
	DefaultTheme        string `json:"default_theme"`
	ShowNodesTab        bool   `json:"show_nodes_tab"`
	ShowNetworkTab      bool   `json:"show_network_tab"`
	ShowCompareInPublic bool   `json:"show_compare_in_public"`
	ShowMeshInPublic    bool   `json:"show_mesh_in_public"`
	// hm:if network
	ShowChinaTraces  bool `json:"show_china_traces"`
	ShowGlobalTraces bool `json:"show_global_traces"`
	// hm:end
	ShowNetworkAlerts     bool   `json:"show_network_alerts"`
	DefaultSourcePublicID string `json:"default_source_public_id,omitempty"`
	ProjectionVersion     int64  `json:"projection_version"`
}

// PublicProjectionV1 是面向公网游客的严格白名单投影根结构。
type PublicProjectionV1 struct {
	Version     int                     `json:"version"` // 固定 1
	Config      PublicPortalSettingsDTO `json:"config"`
	GeneratedAt time.Time               `json:"generated_at"`
	Hosts       []PublicHostDTO         `json:"hosts"`
	// hm:if network
	NetworkSources []PublicNetworkSourceMetaDTO `json:"network_sources,omitempty"`
	Backbone       *BackboneTopologyDTO         `json:"backbone,omitempty"`
	Network        *PublicNetworkDTO            `json:"network,omitempty"`
	Networks       []PublicNetworkDTO           `json:"networks,omitempty"`
	// hm:end
}

// PublicSummaryV1 是游客首屏超轻量摘要视图（仅含配置、节点列表、观测源目录与各分区计数，不含全量网络排行）。
type PublicSummaryV1 struct {
	Version     int                     `json:"version"`
	Config      PublicPortalSettingsDTO `json:"config"`
	GeneratedAt time.Time               `json:"generated_at"`
	Hosts       []PublicHostDTO         `json:"hosts"`
	// hm:if network
	NetworkSources []PublicNetworkSourceMetaDTO `json:"network_sources"`
	// hm:end
}

// PublicHostDTO 为游客节点卡片白名单视图（仅暴露脱敏 public_id 与公开别名）。
type PublicHostDTO struct {
	PublicID    string            `json:"public_id"`
	Alias       string            `json:"alias"`
	Region      string            `json:"region,omitempty"`
	IATA        string            `json:"iata,omitempty"`
	CountryCode string            `json:"country_code,omitempty"`
	GroupLabel  string            `json:"group_label,omitempty"`
	Lat         float64           `json:"lat"`
	Lon         float64           `json:"lon"`
	Online      bool              `json:"online"`
	Stale       bool              `json:"stale,omitempty"`
	LastSeenMs  int64             `json:"last_seen_ms,omitempty"`
	HealthScore float64           `json:"health_score,omitempty"`
	CPUPct      float64           `json:"cpu_pct,omitempty"`
	MemPct      float64           `json:"mem_pct,omitempty"`
	MemTotal    uint64            `json:"mem_total_bytes,omitempty"`
	DiskAvail   uint64            `json:"disk_avail_bytes,omitempty"`
	RxBps       float64           `json:"rx_bps,omitempty"`
	TxBps       float64           `json:"tx_bps,omitempty"`
	UptimeSec   uint64            `json:"uptime_sec,omitempty"`
	Billing     *PublicBillingDTO `json:"billing,omitempty"`
}

// PublicBillingDTO 为游客可见的脱敏账单摘要（不含内部 host_id）。
type PublicBillingDTO struct {
	Cycle         string  `json:"cycle"`
	PeriodStartMs int64   `json:"period_start_ms"`
	PeriodEndMs   int64   `json:"period_end_ms"`
	TxBytes       uint64  `json:"tx_bytes"`
	RxBytes       uint64  `json:"rx_bytes"`
	TotalBytes    uint64  `json:"total_bytes"`
	BilledBytes   uint64  `json:"billed_bytes"`
	QuotaBytes    uint64  `json:"quota_bytes"`
	QuotaUsedPct  float64 `json:"quota_used_pct"`
	TxP95Mbps     float64 `json:"tx_p95_mbps"`
	RxP95Mbps     float64 `json:"rx_p95_mbps"`
	BilledP95Mbps float64 `json:"billed_p95_mbps"`
	CoverageRatio float64 `json:"coverage_ratio"`
	CoveragePct   float64 `json:"coverage_pct"`
}
