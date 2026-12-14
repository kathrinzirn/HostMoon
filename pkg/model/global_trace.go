package model

import (
	"cmp"
	"net/netip"
	"slices"
	"strings"
	"time"
)

var traceIPv4Reserved = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

// IsPublicTraceIPv4 同时约束网关观测和反向追踪目标，排除共享、测试和保留地址。
func IsPublicTraceIPv4(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.Is4() || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, p := range traceIPv4Reserved {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// GlobalTraceLink 以无向主机对和地址族标识一条直连链路。
// TLS/TCP/ICMP 目标及其镜像共用同一轮的两份独立 TCP 路由。
type GlobalTraceLink struct {
	A      string `json:"a"`
	B      string `json:"b"`
	Family string `json:"family"`
}

func NewGlobalTraceLink(a, b, family string) GlobalTraceLink {
	a, b = CanonicalHostPair(strings.TrimSpace(a), strings.TrimSpace(b))
	return GlobalTraceLink{A: a, B: b, Family: strings.ToLower(strings.TrimSpace(family))}
}

func (l GlobalTraceLink) Valid() bool {
	return l.A != "" && l.A < l.B && (l.Family == "ipv4" || l.Family == "ipv6")
}

// GlobalTraceLinkForTarget 只接受现有、已启用、双端指定的直连目标。调用方另行验证主机和权限。
func GlobalTraceLinkForTarget(t NetProbeTarget) (GlobalTraceLink, bool) {
	if !t.Enabled || (t.RouteMode != "" && t.RouteMode != RouteDirect) || t.RelayHostID != "" {
		return GlobalTraceLink{}, false
	}
	family := t.AddressFamily
	if family == "" {
		family = "ipv4"
	}
	link := NewGlobalTraceLink(t.SourceHostID, t.TargetHostID, family)
	return link, link.Valid()
}

// GlobalTraceConfig.Links 是显式选择的全集。Enabled 只控制定时执行，关闭后仍可手动追踪所选链路。
type GlobalTraceConfig struct {
	Revision            int64             `json:"revision"`
	Enabled             bool              `json:"enabled"`
	IntervalHours       int               `json:"interval_hours"`
	Links               []GlobalTraceLink `json:"links"`
	PublicEgressHostIDs []string          `json:"public_egress_host_ids"` // 按目的主机设置，仅作用于全球 IPv4 路由
	UpdatedAt           time.Time         `json:"updated_at,omitzero"`
}

func (c GlobalTraceConfig) UsesPublicEgress(hostID string) bool {
	_, found := slices.BinarySearch(c.PublicEgressHostIDs, hostID)
	return found
}

func CompareGlobalTraceLinks(a, b GlobalTraceLink) int {
	return cmp.Or(cmp.Compare(a.A, b.A), cmp.Compare(a.B, b.B), cmp.Compare(a.Family, b.Family))
}

// Contains 使用持久层和设置接口返回的主机对、地址族有序列表。
func (c GlobalTraceConfig) Contains(link GlobalTraceLink) bool {
	_, ok := slices.BinarySearchFunc(c.Links, link, CompareGlobalTraceLinks)
	return ok
}

// GlobalTraceDirection 是管理端单方向的实际观测。游客视图必须经独立白名单投影。
type GlobalTraceDirection struct {
	Status           string     `json:"status"` // reached / partial / timeout / failed / unavailable
	Error            string     `json:"error,omitempty"`
	TargetAddr       string     `json:"target_addr,omitempty"`
	TargetPort       int        `json:"target_port,omitempty"`
	UsedPublicEgress bool       `json:"used_public_egress,omitempty"`
	ResolvedIP       string     `json:"resolved_ip,omitempty"`
	ASNPath          []string   `json:"asn_path,omitempty"`
	HopCount         int        `json:"hop_count"`
	FinalRTTMs       float64    `json:"final_rtt_ms"`
	Hops             []TraceHop `json:"hops,omitempty"`
}

// GlobalTraceRound 存储时以 A 为起点，读取时按当前观测源调整去回程，不改变逐跳顺序。
type GlobalTraceRound struct {
	CollectedAt time.Time            `json:"collected_at"`
	Forward     GlobalTraceDirection `json:"forward"`
	Reverse     GlobalTraceDirection `json:"reverse"`
}
