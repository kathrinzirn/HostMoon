package model

import (
	"net/netip"
	"strings"
	"time"

	"hostmoon/pkg/geo"
)

// AnomalySensitivity 定义网络性能降级研判灵敏度 3 档枚举。
type AnomalySensitivity string

const (
	// AnomalySensitivityHigh 高灵敏（沿用原有严格阈值与规则原始持续确认时间）。
	AnomalySensitivityHigh AnomalySensitivity = "high"
	// AnomalySensitivityMedium 中档（默认推荐）：适当抬升丢包/延迟触发门槛、要求近 2 轮仍存在丢包并提升最短持续确认时长至 4 分钟。
	AnomalySensitivityMedium AnomalySensitivity = "medium"
	// AnomalySensitivityLow 低灵敏（稳健）：仅对显著且持续的延迟劣化、高丢包或明确中断触发降级，最短持续确认时长 6 分钟。
	AnomalySensitivityLow AnomalySensitivity = "low"
)

// ParseAnomalySensitivity 严格解析用户提交的网络降级研判灵敏度字符串（仅接受 high / medium / low）。
func ParseAnomalySensitivity(raw string) (AnomalySensitivity, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(AnomalySensitivityHigh):
		return AnomalySensitivityHigh, true
	case string(AnomalySensitivityMedium):
		return AnomalySensitivityMedium, true
	case string(AnomalySensitivityLow):
		return AnomalySensitivityLow, true
	default:
		return "", false
	}
}

// NormalizeAnomalySensitivity 规范化灵敏度取值；空值或非法值统一回落为默认中档（medium）。
func NormalizeAnomalySensitivity(raw AnomalySensitivity) AnomalySensitivity {
	if parsed, ok := ParseAnomalySensitivity(string(raw)); ok {
		return parsed
	}
	return AnomalySensitivityMedium
}

// NetworkProbeSettings 平台级网络探测全局策略。
type NetworkProbeSettings struct {
	ChinaISPConfigured bool `json:"china_isp_configured"` // 是否显式保存过模板，包含空模板。
	// 全局管理员看到完整模板（含空数组），受限调用方不返回此字段。
	ChinaISPTargets []geo.ChinaISPTarget `json:"china_isp_targets,omitzero"`
	// ChinaISPICMPEnabled 控制中国四网是否启用 ICMP 探测（默认 false：仅执行 TCP 探测，不下发/请求 ICMP）。
	ChinaISPICMPEnabled bool `json:"china_isp_icmp_enabled"`
	// AnomalyPremiumThreeISPOnly 控制网络异常告警与态势聚合是否仅关注中国三网（电信/联通/移动，不含教育网）的高级/直连线路（premium/direct）。
	// 老库无记录或 JSON 缺省时默认严格为 true；关闭后对全部链路启用突发异常检测。
	AnomalyPremiumThreeISPOnly bool `json:"anomaly_premium_three_isp_only"`
	// AnomalySensitivity 控制网络降级研判灵敏度：high（高灵敏）/ medium（中档，默认）/ low（低灵敏）。
	AnomalySensitivity AnomalySensitivity `json:"anomaly_sensitivity"`
	// DefaultSourceHostID 指定管理端与游客端全球网络的默认观测源主机 ID；为空时自动优先选择 IATA=PEK 的非内网观测节点。
	DefaultSourceHostID string    `json:"default_source_host_id,omitempty"`
	UpdatedAt           time.Time `json:"updated_at,omitempty"`
}

// NetworkProbeSettingsPatch 用于 HTTP PUT / MCP set_network_probe_settings 的部分更新解码，
// 未显式传入的字段保留当前持久化值（老库缺省 anomaly_premium_three_isp_only=true, anomaly_sensitivity="medium"）。
type NetworkProbeSettingsPatch struct {
	ChinaISPTargets            *[]geo.ChinaISPTarget `json:"china_isp_targets,omitempty"`
	ChinaISPICMPEnabled        *bool                 `json:"china_isp_icmp_enabled,omitempty"`
	AnomalyPremiumThreeISPOnly *bool                 `json:"anomaly_premium_three_isp_only,omitempty"`
	AnomalySensitivity         *string               `json:"anomaly_sensitivity,omitempty"`
	DefaultSourceHostID        *string               `json:"default_source_host_id,omitempty"`
}

// IsChinaISPTarget 判断探测目标是否属于中国四网（排除节点间 mesh 互测）。
func IsChinaISPTarget(t NetProbeTarget) bool {
	if strings.EqualFold(strings.TrimSpace(t.Category), "mesh") || strings.TrimSpace(t.TargetHostID) != "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(t.Category), "china_isp") ||
		strings.EqualFold(strings.TrimSpace(t.Region), "CN")
}

// IsChinaISPICMPTarget 判断探测目标是否为中国四网 ICMP 目标。
func IsChinaISPICMPTarget(t NetProbeTarget) bool {
	return t.Protocol == ProbeICMP && IsChinaISPTarget(t)
}

// TraceScheduleConfig 平台级中国四网 NextTrace 路由追踪采集策略（默认每天采集一次，可关闭或自定义频率）。
type TraceScheduleConfig struct {
	Enabled              bool       `json:"enabled"`
	IntervalHours        int        `json:"interval_hours"` // 默认 24（每天一次）；当 CronExpr 非空时优先按 CronExpr 调度
	CronExpr             string     `json:"cron_expr,omitempty"`
	Timezone             string     `json:"timezone,omitempty"` // 默认 Asia/Shanghai
	Mode                 string     `json:"mode,omitempty"`     // 固定 tcp
	MaxHops              int        `json:"max_hops"`           // 默认 24
	Queries              int        `json:"queries"`            // 默认 2
	KeepDays             int        `json:"keep_days"`          // 历史留存天数，默认 90
	APIV4Token           string     `json:"api_v4_token,omitempty"`
	APIV4TokenConfigured bool       `json:"api_v4_token_configured"`
	APIV4TokenHint       string     `json:"api_v4_token_hint,omitempty"`
	ClearAPIV4Token      bool       `json:"clear_api_v4_token,omitempty"`
	LastRunAt            *time.Time `json:"last_run_at,omitempty"`
	NextRunAt            *time.Time `json:"next_run_at,omitempty"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

// NextTraceNodeStatus 描述单个节点的 NextTrace 安装状态与版本能力。
type NextTraceNodeStatus struct {
	HostID     string `json:"host_id"`
	HostName   string `json:"host_name"`
	OS         string `json:"os,omitempty"`
	Arch       string `json:"arch,omitempty"`
	Online     bool   `json:"online"`
	Installed  bool   `json:"installed"`
	Path       string `json:"path,omitempty"`
	Version    string `json:"version,omitempty"`
	SupportsV4 bool   `json:"supports_v4"`
	Error      string `json:"error,omitempty"`
}

// NextTraceV4TestResult 描述 NextTrace API v4 Token 联通性与配额测试结果。
type NextTraceV4TestResult struct {
	OK             bool   `json:"ok"`
	StatusCode     int    `json:"status_code,omitempty"`
	LatencyMs      int64  `json:"latency_ms"`
	Remaining      string `json:"remaining,omitempty"`
	ExpiresAt      string `json:"expires_at,omitempty"`
	QuotaSource    string `json:"quota_source,omitempty"`
	SampleLocation string `json:"sample_location,omitempty"`
	Message        string `json:"message,omitempty"`
}

// IPGeoOverride 描述管理员按 IP 绑定的人工地理位置标定更正（独立表持久化，不篡改原始 NextTrace 记录）。
type IPGeoOverride struct {
	IP           string    `json:"ip"`
	IATA         string    `json:"iata"`
	LocationText string    `json:"location_text"`
	Lat          float64   `json:"lat"`
	Lon          float64   `json:"lon"`
	UpdatedBy    string    `json:"updated_by,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// NormalizeOverrideIP 将 IPv4/IPv6 字符串规范化为标准无 zone 形式（IPv6 自动压缩），用于统一主键匹配。
func NormalizeOverrideIP(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return "", false
	}
	return addr.Unmap().WithZone("").String(), true
}

// TraceHop 描述 NextTrace 单跳解析结果。
type TraceHop struct {
	TTL             int     `json:"ttl"`
	IP              string  `json:"ip,omitempty"`
	Hostname        string  `json:"hostname,omitempty"`
	ASN             string  `json:"asn,omitempty"`      // 统一为数字字符串，如 "23764"
	Org             string  `json:"org,omitempty"`      // owner / whois
	ISP             string  `json:"isp,omitempty"`      // 运营商
	Location        string  `json:"location,omitempty"` // 国家 省 城市（存在人工标定时被覆盖为标定文字）
	RTTMs           float64 `json:"rtt_ms"`
	MinRTTMs        float64 `json:"min_rtt_ms"`
	MaxRTTMs        float64 `json:"max_rtt_ms"`
	LossPct         float64 `json:"loss_pct"`
	Timeout         bool    `json:"timeout"`
	Tag             string  `json:"tag,omitempty"`               // 关键骨干高亮标签，如 CTG / CN2 / 10099 / 9929 / 4837 / CMIN2 / CMI / TATA
	GeoOverridden   bool    `json:"geo_overridden,omitempty"`    // 只读展示标记：该跳 IP 是否命中人工位置标定
	GeoOverrideIATA string  `json:"geo_override_iata,omitempty"` // 人工标定的 IATA 机场代码
	OrigLocation    string  `json:"orig_location,omitempty"`     // 被人工覆盖前的原始 GeoIP 文本
	OverrideLat     float64 `json:"-"`                           // 内部传递人工标定纬度
	OverrideLon     float64 `json:"-"`                           // 内部传递人工标定经度
}

// ApplyIPGeoOverrides 将按 IP 绑定的人工地理位置更正非破坏性地叠加到逐跳切片副本上。
func ApplyIPGeoOverrides(hops []TraceHop, overrides map[string]IPGeoOverride) []TraceHop {
	if len(hops) == 0 || len(overrides) == 0 {
		return hops
	}
	var out []TraceHop
	for i, h := range hops {
		if h.Timeout || h.IP == "" {
			continue
		}
		normIP, ok := NormalizeOverrideIP(h.IP)
		if !ok {
			continue
		}
		ov, hit := overrides[normIP]
		if !hit {
			continue
		}
		if out == nil {
			out = make([]TraceHop, len(hops))
			copy(out, hops)
		}
		orig := strings.TrimSpace(out[i].Location)
		out[i].OrigLocation = orig
		txt := strings.TrimSpace(ov.LocationText)
		if txt == "" {
			txt = strings.ToUpper(strings.TrimSpace(ov.IATA))
		}
		out[i].Location = txt
		out[i].GeoOverridden = true
		out[i].GeoOverrideIATA = strings.ToUpper(strings.TrimSpace(ov.IATA))
		out[i].OverrideLat = ov.Lat
		out[i].OverrideLon = ov.Lon
	}
	if out == nil {
		return hops
	}
	return out
}

// NetTraceRecord 描述一次持久化的 NextTrace 路由追踪记录（支持历史留存与路由变动检测）。
type NetTraceRecord struct {
	ID             int64               `json:"id"`
	SourceHostID   string              `json:"source_host_id"`
	SourceHostName string              `json:"source_host_name,omitempty"`
	TargetID       string              `json:"target_id,omitempty"`
	TargetName     string              `json:"target_name"`
	TargetAddr     string              `json:"target_addr"`
	TargetPort     int                 `json:"target_port,omitempty"` // 旧记录为 0，表示当时未记录端口
	ResolvedIP     string              `json:"resolved_ip,omitempty"`
	IATA           string              `json:"iata"`     // 国内城市 IATA 代码
	ISP            string              `json:"isp"`      // 电信 | 联通 | 移动 | 教育网
	Family         string              `json:"family"`   // ipv4 | ipv6
	Protocol       string              `json:"protocol"` // icmp | tcp
	RouteLabel     string              `json:"route_label"`
	RoutePath      string              `json:"route_path,omitempty"`
	RouteDetail    string              `json:"route_detail"`
	RouteTier      string              `json:"route_tier"` // premium | direct | transit | normal
	ASNPath        []string            `json:"asn_path"`
	RouteSignature string              `json:"route_signature"`
	ChangedFrom    string              `json:"changed_from,omitempty"` // 相比上一条成功记录发生变动时记录旧 RouteLabel
	HopCount       int                 `json:"hop_count"`
	FinalRTTMs     float64             `json:"final_rtt_ms"`
	Success        bool                `json:"success"`
	Error          string              `json:"error,omitempty"`
	Hops           []TraceHop          `json:"hops,omitempty"`
	Waypoints      []geo.TraceWaypoint `json:"waypoints,omitempty"` // 经光速校验去噪后的脱敏途经城市坐标序列（零 IP/主机名）
	CollectedAt    time.Time           `json:"collected_at"`
}

// ExtractTraceWaypoints 将 NetTraceRecord 的逐跳数据转换为脱敏途经地理点列表。
func ExtractTraceWaypoints(srcLat, srcLon float64, dstIATA string, hops []TraceHop) []geo.TraceWaypoint {
	if len(hops) == 0 {
		return nil
	}
	raw := make([]geo.RawTraceHop, 0, len(hops))
	for _, h := range hops {
		raw = append(raw, geo.RawTraceHop{
			TTL:            h.TTL,
			ASN:            h.ASN,
			Location:       h.Location,
			RTTMs:          h.RTTMs,
			Timeout:        h.Timeout,
			Tag:            h.Tag,
			ManualOverride: h.GeoOverridden,
			OverrideIATA:   h.GeoOverrideIATA,
			OverrideLabel:  h.Location,
			OverrideLat:    h.OverrideLat,
			OverrideLon:    h.OverrideLon,
		})
	}
	return geo.ExtractTraceWaypoints(srcLat, srcLon, dstIATA, raw)
}
