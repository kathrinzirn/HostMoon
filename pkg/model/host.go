package model

import "time"

// AgentProfile 定义节点安装时的模块裁剪档位。
type AgentProfile string

const (
	ProfileFull        AgentProfile = "full"         // 全能：主机监控、可用探测模块、运维执行与可选中继
	ProfileOpsLite     AgentProfile = "ops-lite"     // 轻量运维：仅运维执行、传输与心跳，无监控无时序分片
	ProfileMonitorOnly AgentProfile = "monitor-only" // 纯监控：仅主机监控与可用探测模块，不启用提权执行器
)

// HostKind 区分 Agent 纳管节点与无 Agent 被动设备（如 RouterOS/Switch/AP）。
type HostKind string

const (
	HostKindAgent   HostKind = "agent"
	HostKindPassive HostKind = "passive"
)

// HostStatus 表示控制面判定的节点在线语义。
type HostStatus string

const (
	HostStatusPending     HostStatus = "pending"     // 已创建，等待 Agent 注册
	HostStatusOnline      HostStatus = "online"      // 正常在线
	HostStatusDegraded    HostStatus = "degraded"    // 心跳延迟（如 >45s）
	HostStatusOffline     HostStatus = "offline"     // 离线（如 >90s）
	HostStatusMaintenance HostStatus = "maintenance" // 维护静默中
	HostStatusRetired     HostStatus = "retired"     // 已退役/吊销
)

// Folder 定义分组及其所属资源类型。
type Folder struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	SortOrder int       `json:"sort_order"`
	CreatedAt time.Time `json:"created_at"`
}

// BillingConfig 定义账单周期、配额、95th 带宽与计费网卡规则（固定按所选网卡 1x 原始流量计费）。
type BillingConfig struct {
	Cycle            string   `json:"cycle"`                  // none | monthly | weekly | rolling_30d
	ResetScheduleUTC string   `json:"reset_schedule_utc"`     // 如 "08-00:00" (每月8日UTC 00:00) 或 "1-00:00" (每周一)
	QuotaGB          float64  `json:"quota_gb"`               // 周期流量配额（GB，0 表示不限）
	BillingMode      string   `json:"billing_mode"`           // total | tx_only | max_dir
	P95Mode          string   `json:"p95_mode"`               // max_of_both | max_per_bucket | tx_only | rx_only
	UseBinaryUnit    bool     `json:"use_binary_unit"`        // false=GB(10^9) true=GiB(2^30)
	IncludeNICs      []string `json:"include_nics,omitempty"` // 计费网卡白名单；为空则自动按主物理网卡 1x 统计
}

// InboundConfig 控制 NAT 友好与安装前/运行期自定义通信端口，以及一键直连免密 SSH 配置。
type InboundConfig struct {
	Enabled           bool     `json:"enabled"`                       // 默认 false（纯出站，零入站端口）
	ListenAddr        string   `json:"listen_addr"`                   // 本地监听地址，如 "0.0.0.0:59443" 或 "[::]:59443"
	ListenPort        int      `json:"listen_port"`                   // 本地监听端口（安装前任意自定义）
	AdvertiseHost     string   `json:"advertise_host,omitempty"`      // 对外宣告域名/IP（NAT 节点填公网映射 IP）
	AdvertisePort     int      `json:"advertise_port,omitempty"`      // 对外宣告映射端口（为空则等于 ListenPort）
	RelayCapable      bool     `json:"relay_capable"`                 // 是否允许作为可信中继节点 C
	SSHEnabled        bool     `json:"ssh_enabled"`                   // 默认 false，勾选开启一键直连免密 SSH
	SSHListenAddr     string   `json:"ssh_listen_addr,omitempty"`     // 可选：B1 独立监听绑定地址（如 "192.0.2.5:22222" 或 "192.0.2.5"，受本机 policy 裁剪）
	SSHListenPort     int      `json:"ssh_listen_port,omitempty"`     // 0 表示默认 B2 复用现有入站监听端口，>0 表示 B1 独立监听端口
	SSHAllowedUsers   []string `json:"ssh_allowed_users,omitempty"`   // 允许登录的目标系统用户；空则回落系统全局默认账户（默认 ["root"]）
	SSHMaxLeaseSec    int      `json:"ssh_max_lease_sec,omitempty"`   // 分区断链租约上限（秒），0 表示默认 60，上限 900
	SSHRequirePasskey bool     `json:"ssh_require_passkey,omitempty"` // 可选：高敏主机签发 Grant 要求独立 Passkey UV Step-Up
}

// ModulesConfig 支持按节点精细开关采集与运维能力。
type ModulesConfig struct {
	Metrics  bool `json:"metrics"`
	NetProbe bool `json:"net_probe"`
	SvcProbe bool `json:"svc_probe"`
	Ops      bool `json:"ops"`
}

// NetworkEnabled 表示当前构建包含主动网络探测。所有版本都保留持久化配置，
// 以便再次启用模块时沿用已有的节点设置。
func NetworkEnabled() bool {
	enabled := false
	// hm:if network
	enabled = true
	// hm:end
	return enabled
}

// ServiceProbeEnabled 与 AutomationEnabled 分别表示当前构建包含的可选功能。
func ServiceProbeEnabled() bool {
	enabled := false
	return enabled
}

func AutomationEnabled() bool {
	enabled := false
	return enabled
}

// ForBuild 只裁剪下发和执行时的副本，不回写节点的配置。
func (m ModulesConfig) ForBuild() ModulesConfig {
	m.NetProbe = m.NetProbe && NetworkEnabled()
	m.SvcProbe = m.SvcProbe && ServiceProbeEnabled()
	return m
}

// ModuleLimitsForProfile 是安装档位允许的长期上限。更换二进制不应改变本机授权策略。
func ModuleLimitsForProfile(p AgentProfile) ModulesConfig {
	switch p {
	case ProfileOpsLite:
		return ModulesConfig{Ops: true}
	case ProfileMonitorOnly:
		return ModulesConfig{Metrics: true, NetProbe: true, SvcProbe: true}
	default:
		return ModulesConfig{Metrics: true, NetProbe: true, SvcProbe: true, Ops: true}
	}
}

// DefaultModulesForProfile 返回当前构建中可用的默认模块组合。
func DefaultModulesForProfile(p AgentProfile) ModulesConfig {
	return ModuleLimitsForProfile(p).ForBuild()
}

// HostCapabilities 由 Agent 启动后实测并诚实上报（绝不把无权限伪装为 100% 丢包）。
type HostCapabilities struct {
	// hm:if network
	ScheduledNetProbes bool `json:"scheduled_net_probes,omitempty"`
	AdaptiveNetProbes  bool `json:"adaptive_net_probes,omitempty"`
	// hm:end
	OS             string `json:"os"`
	Arch           string `json:"arch"`
	Distro         string `json:"distro"`
	Kernel         string `json:"kernel"`
	Hostname       string `json:"hostname"`
	Virt           string `json:"virt"`
	CPUCores       int    `json:"cpu_cores"`
	MemTotalBytes  uint64 `json:"mem_total_bytes"`
	DiskTotalBytes uint64 `json:"disk_total_bytes"`
	PythonVersion  string `json:"python_version,omitempty"`
	// hm:if network
	ICMPv4OK bool `json:"icmp_v4_ok"`
	ICMPv6OK bool `json:"icmp_v6_ok"`
	// hm:end
	RootDiskDevice string   `json:"root_disk_device,omitempty"` // LXC 精准归属根 LV 设备名
	HasIPv4        bool     `json:"has_ipv4"`
	HasIPv6        bool     `json:"has_ipv6"`
	IPv4Addrs      []string `json:"ipv4_addrs,omitempty"`
	IPv6Addrs      []string `json:"ipv6_addrs,omitempty"`
	TailscaleIPs   []string `json:"tailscale_ips,omitempty"`
	NetIfaces      []string `json:"net_ifaces,omitempty"` // 枚举的非回环在线网卡列表，供选择计费网卡
	// hm:if network
	BandwidthOK    bool `json:"bandwidth_ok,omitempty"`
	BandwidthUDPOK bool `json:"bandwidth_udp_v1,omitempty"`
	// hm:end
	// hm:if webssh
	WebRTCSSH bool `json:"webrtc_ssh,omitempty"` // 支持经控制面 mTLS 信令协商后的浏览器 WebRTC DataChannel 直连终端与 SFTP
	// hm:end
	// hm:if network
	TraceV4Backend   string   `json:"trace_v4_backend,omitempty"`   // tcp_raw_icmp | tcp_recverr | icmp_match | unsupported
	TraceV6Backend   string   `json:"trace_v6_backend,omitempty"`   // tcp_raw_icmp | tcp_recverr | icmp_match | unsupported
	TraceV4Protocols []string `json:"trace_v4_protocols,omitempty"` // 每族实测的 tcp / udp / icmp，旧 Agent 只依据 TCP 后端判定
	TraceV6Protocols []string `json:"trace_v6_protocols,omitempty"`
	// hm:end
	AgentVersion string   `json:"agent_version"`
	BuildModules []string `json:"build_modules,omitempty"` // Agent 二进制编入的模块，旧版本未上报时为空
	BootID       string   `json:"boot_id,omitempty"`
}

// PublicHostSettings 控制单台主机在游客纯只读展示面板中的曝光与脱敏细粒度策略。
type PublicHostSettings struct {
	Visible       bool   `json:"visible"`
	PublicAlias   string `json:"public_alias,omitempty"` // 为空则用 Name，但剥离敏感 IP
	ShowSystem    bool   `json:"show_system"`
	ShowBandwidth bool   `json:"show_bandwidth"`
	ShowBilling   bool   `json:"show_billing"`
}

// Host 是平台内唯一稳定资产实体（与每次安装实例 Installation 解耦）。
type Host struct {
	ID                 string             `json:"id"`
	Name               string             `json:"name"`
	Kind               HostKind           `json:"kind"`
	Profile            AgentProfile       `json:"profile"`
	Modules            ModulesConfig      `json:"modules"`
	FolderID           string             `json:"folder_id,omitempty"`
	Tags               []string           `json:"tags"`
	GroupLabel         string             `json:"group_label,omitempty"` // 如 "🇯🇵 JP"
	Region             string             `json:"region,omitempty"`      // APAC | NA | EU | CN | HOME
	CountryCode        string             `json:"country_code,omitempty"`
	IATA               string             `json:"iata,omitempty"`
	Lat                float64            `json:"lat"`
	Lon                float64            `json:"lon"`
	Notes              string             `json:"notes,omitempty"`
	Address            string             `json:"address,omitempty"` // 被动资产或外网连接域名
	Billing            BillingConfig      `json:"billing"`
	Inbound            InboundConfig      `json:"inbound"`
	Public             PublicHostSettings `json:"public"`
	Status             HostStatus         `json:"status"`
	Capabilities       HostCapabilities   `json:"capabilities"`
	ActiveInstallID    string             `json:"active_install_id,omitempty"`
	DesiredConfigV     int64              `json:"desired_config_version"`
	AppliedConfigV     int64              `json:"applied_config_version"`
	AppliedDigest      string             `json:"applied_digest,omitempty"`
	InboundError       string             `json:"inbound_error,omitempty"`
	ClockOffsetMs      int64              `json:"clock_offset_ms,omitempty"`
	ActualListen       string             `json:"actual_listen,omitempty"`
	SSHHostPubKey      string             `json:"ssh_host_pub_key,omitempty"`     // Agent 上报的 Ed25519 SSH 公钥 base64 blob（零预配防 MITM pin）
	SSHHostKeyFP       string             `json:"ssh_host_key_fp,omitempty"`      // SHA256:<base64> 主机公钥指纹
	SSHListening       string             `json:"ssh_listening,omitempty"`        // SSH 实际监听端点
	SSHActualMode      string             `json:"ssh_actual_mode,omitempty"`      // b2_shared | b1_dedicated | disabled
	SSHError           string             `json:"ssh_error,omitempty"`            // SSH 监听/策略/启动错误
	PolicyAllowInbound *bool              `json:"policy_allow_inbound,omitempty"` // Agent 本机策略是否允许入站
	PolicyAllowOps     *bool              `json:"policy_allow_ops,omitempty"`     // Agent 本机策略是否允许 Ops
	PolicySource       string             `json:"policy_source,omitempty"`        // file | legacy
	LastHeartbeatAt    *time.Time         `json:"last_heartbeat_at,omitempty"`
	RetiredGen         int64              `json:"retired_gen"` // 退役代次，阻断僵尸补传
	CreatedAt          time.Time          `json:"created_at"`
	UpdatedAt          time.Time          `json:"updated_at"`
}

// AgentInstallation 记录节点每次安装生成的独立证书与身份实例（重装不继承旧会话）。
type AgentInstallation struct {
	ID             string     `json:"id"`
	HostID         string     `json:"host_id"`
	CertSerial     string     `json:"cert_serial"`
	PrevCertSerial string     `json:"prev_cert_serial,omitempty"`
	PrevGraceUntil *time.Time `json:"prev_grace_until,omitempty"`
	PubKeySHA256   string     `json:"pubkey_sha256"`
	Status         string     `json:"status"` // active | revoked | superseded
	IssuedAt       time.Time  `json:"issued_at"`
	ExpiresAt      time.Time  `json:"expires_at"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
	AgentVersion   string     `json:"agent_version,omitempty"`
	LastRemoteIP   string     `json:"last_remote_ip,omitempty"`
}

// BootstrapToken 为一键安装签发的一次性短期绑定凭证（支持同公钥安全重试）。
type BootstrapToken struct {
	TokenHash    string       `json:"-"`
	ID           string       `json:"id"`
	HostID       string       `json:"host_id"`
	Profile      AgentProfile `json:"profile"`
	ExpiresAt    time.Time    `json:"expires_at"`
	ConsumedAt   *time.Time   `json:"consumed_at,omitempty"`
	BoundPubKey  string       `json:"bound_pubkey,omitempty"`
	IssuedCert   string       `json:"-"`
	IssuedInstID string       `json:"issued_inst_id,omitempty"`
}
