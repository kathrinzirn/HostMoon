package model

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// 直连 SSH 运行模式与本机策略来源常量。
const (
	SSHModeB2Shared    = "b2_shared"
	SSHModeB1Dedicated = "b1_dedicated"
	SSHModeDisabled    = "disabled"

	PolicySourceFile   = "file"
	PolicySourceLegacy = "legacy"

	SSHGrantStatusPrepared = "prepared"
	SSHGrantStatusConsumed = "consumed"
	SSHGrantStatusExpired  = "expired"
	SSHGrantStatusRevoked  = "revoked"

	SSHConnStatusActive  = "active"
	SSHConnStatusClosed  = "closed"
	SSHConnStatusRevoked = "revoked"

	SSHRevokeScopeConnection = "connection"
	SSHRevokeScopeSession    = "session"
	SSHRevokeScopeAll        = "all"

	SSHRevokeOutboxPending   = "pending"
	SSHRevokeOutboxDelivered = "delivered"
	SSHRevokeOutboxExpired   = "expired"

	DefaultSSHTargetUser  = "root"
	DefaultSSHGrantTTLSec = 45
	MaxSSHGrantTTLSec     = 60
	MinSSHLeaseSec        = 30
	DefaultSSHLeaseSec    = 60
	MaxSSHLeaseSec        = 900
	SSHGrantUserPrefix    = "hm_"
)

var (
	sshGrantTokenPattern = regexp.MustCompile(`^[a-z2-7]{32}$`)
	sshGrantLoginPattern = regexp.MustCompile(`^hm_[a-z2-7]{32}$`)
	sshUnixUserPattern   = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	sshDNSLabelPattern   = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
)

// DirectSSHSettings 定义系统全局直连 SSH 策略（持久化在 settings 表 direct_ssh_settings）。
type DirectSSHSettings struct {
	DefaultSSHTargetUser string `json:"default_ssh_user"`                 // 默认 "root"，用于单机未显式配置允许账户时的回落值
	LaunchNativeTerminal *bool  `json:"launch_native_terminal,omitempty"` // 默认 true：在支持的系统上点击 SSH 直接通过 ssh:// 唤起系统终端
	// hm:if webssh
	WebSSHEnabled *bool `json:"web_ssh_enabled,omitempty"` // 默认 true：未唤起系统终端时（含不支持平台、唤起失败与移动端）启用内置 WebSSH（含 SFTP）
	// hm:end
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// ShouldLaunchNativeTerminal 返回是否启用在支持系统上直接唤起原生终端（未显式设置时默认 true）。
func (s DirectSSHSettings) ShouldLaunchNativeTerminal() bool {
	if s.LaunchNativeTerminal == nil {
		return true
	}
	return *s.LaunchNativeTerminal
}

// DirectSSHAddressCandidate 表示单台主机的候选直连地址，供前端复用同一未消费 Grant 无缝切换。
type DirectSSHAddressCandidate struct {
	Addr   string `json:"addr"`             // 规范化 IPv4、无 scope 裸 IPv6 或 DNS A-label（不含端口和方括号）
	Port   int    `json:"port"`             // 目标端口（1..65535）
	Label  string `json:"label"`            // advertise | public_v4 | public_v6 | tailscale | lan_v4 | lan_v6
	Family string `json:"family,omitempty"` // ipv4 | ipv6 | dns
}

// DirectSSHGrant 表示一次直连免密 SSH 授权记录（数据库绝不存储明文 token，仅存 SHA-256 摘要）。
type DirectSSHGrant struct {
	ID               string     `json:"grant_id"`
	TokenSHA256      string     `json:"-"`
	HostID           string     `json:"host_id"`
	HostName         string     `json:"host_name,omitempty"`
	InstallationID   string     `json:"installation_id"`
	SessionHash      string     `json:"-"`
	SessionRef       string     `json:"session_ref,omitempty"`
	Actor            string     `json:"actor"`
	TargetUser       string     `json:"target_user"`
	Mode             string     `json:"mode"` // b2_shared | b1_dedicated
	MaxLeaseSec      int        `json:"max_lease_sec"`
	Status           string     `json:"status"` // prepared | consumed | expired | revoked
	CreatedAt        time.Time  `json:"created_at"`
	ExpiresAt        time.Time  `json:"expires_at"`
	ConsumedAt       *time.Time `json:"consumed_at,omitempty"`
	ConsumedRemoteIP string     `json:"remote_ip,omitempty"`
	ConnectionID     string     `json:"connection_id,omitempty"`
	ConnectionStatus string     `json:"connection_status,omitempty"` // active | closed | revoked
	ClosedAt         *time.Time `json:"closed_at,omitempty"`
	RevokedAt        *time.Time `json:"revoked_at,omitempty"`
	RevokeReason     string     `json:"revoke_reason,omitempty"`
}

// DirectSSHGrantResponse 是 POST /api/v1/hosts/{id}/ssh/grant 返回给浏览器的一次性结构化响应（响应必须携带 Cache-Control: no-store）。
type DirectSSHGrantResponse struct {
	GrantID    string                      `json:"grant_id"`
	Token      string                      `json:"token"`
	Username   string                      `json:"username"`
	HostID     string                      `json:"host_id"`
	HostName   string                      `json:"host_name"`
	Addr       string                      `json:"addr"`
	Candidates []DirectSSHAddressCandidate `json:"candidates"`
	Port       int                         `json:"port"`
	HostPubKey string                      `json:"host_pub_key"`
	HostKeyFP  string                      `json:"host_key_fp"`
	TargetUser string                      `json:"target_user"`
	Mode       string                      `json:"mode"`
	ExpiresAt  time.Time                   `json:"expires_at"`
	LeaseSec   int                         `json:"lease_sec"`
}

// DirectSSHConnection 记录已通过在线核销建立的直连 SSH 会话。
type DirectSSHConnection struct {
	ID               string     `json:"connection_id"`
	GrantID          string     `json:"grant_id"`
	HostID           string     `json:"host_id"`
	HostName         string     `json:"host_name,omitempty"`
	InstallationID   string     `json:"installation_id"`
	SessionHash      string     `json:"-"`
	SessionRef       string     `json:"session_ref,omitempty"`
	Actor            string     `json:"actor"`
	TargetUser       string     `json:"target_user"`
	RemoteIP         string     `json:"remote_ip"`
	ClientVersion    string     `json:"client_version,omitempty"`
	Status           string     `json:"status"` // active | closed | revoked
	StartedAt        time.Time  `json:"started_at"`
	LastRenewedAt    time.Time  `json:"last_renewed_at"`
	LeaseUntil       time.Time  `json:"lease_until"`
	SessionExpiresAt time.Time  `json:"session_expires_at"`
	ClosedAt         *time.Time `json:"closed_at,omitempty"`
	CloseReason      string     `json:"close_reason,omitempty"`
}

// DirectSSHRevokeStatus 是强踢直连 SSH 会话的分离回执（区分控制面撤销、Agent 切断 I/O、进程回收与离线延迟）。
type DirectSSHRevokeStatus struct {
	ConnectionID   string `json:"connection_id,omitempty"`
	Revoked        bool   `json:"revoked"`
	IOClosed       bool   `json:"io_closed"`
	ProcsReaped    bool   `json:"procs_reaped"`
	RemainingConns int    `json:"remaining_conns,omitempty"`
	Offline        bool   `json:"offline"`
	Error          string `json:"error,omitempty"`
}

// DirectSSHRevokeOutbox 表示持久化在 SQLite 中的直连 SSH 撤销事件，用于崩溃恢复与节点重连自动补推。
type DirectSSHRevokeOutbox struct {
	ID             string     `json:"id"`
	HostID         string     `json:"host_id"` // 为空表示广播到所有涉及节点
	InstallationID string     `json:"installation_id,omitempty"`
	Scope          string     `json:"scope"` // connection | session | all
	ConnectionID   string     `json:"connection_id,omitempty"`
	SessionRef     string     `json:"session_ref,omitempty"`
	Reason         string     `json:"reason"`
	Status         string     `json:"status"` // pending | delivered | expired
	Attempts       int        `json:"attempts"`
	LastError      string     `json:"last_error,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	DeliveredAt    *time.Time `json:"delivered_at,omitempty"`
	ExpiresAt      time.Time  `json:"expires_at"`
}

// DirectSSHBatchEnableItem 记录批量开启直连 SSH 时单台主机的处理结果台账。
type DirectSSHBatchEnableItem struct {
	HostID        string `json:"host_id"`
	HostName      string `json:"host_name"`
	Status        string `json:"status"` // enabled | already_enabled | skipped | failed
	Reason        string `json:"reason,omitempty"`
	InboundOpened bool   `json:"inbound_opened,omitempty"`
	ListenAddr    string `json:"listen_addr,omitempty"`
	SSHMode       string `json:"ssh_mode,omitempty"`
}

// DirectSSHBatchEnableResponse 是批量开启直连 SSH 的汇总台账响应。
type DirectSSHBatchEnableResponse struct {
	Total   int                        `json:"total"`
	Enabled int                        `json:"enabled"`
	Skipped int                        `json:"skipped"`
	Failed  int                        `json:"failed"`
	Results []DirectSSHBatchEnableItem `json:"results"`
}

// DirectSSHMigratePolicyResponse 是网页触发本机策略迁移（Opus P1-c）的回执。
type DirectSSHMigratePolicyResponse struct {
	OK         bool   `json:"ok"`
	HostID     string `json:"host_id"`
	ListenAddr string `json:"listen_addr"`
	Output     string `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
}

// HashSSHGrantToken 对 32 字符小写无填充 base32 token 计算权威 SHA-256 十六进制摘要（Server 与 Agent 严格共用）。
func HashSSHGrantToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// DeriveSSHSessionRef 将 Web Session 哈希派生为可安全下发给 Agent 的不可逆会话引用（32 hex），
// 避免向节点暴露控制面数据库中的原始 session_hash。
func DeriveSSHSessionRef(sessionHash string) string {
	sum := sha256.Sum256([]byte("hm-ssh-sref:" + sessionHash))
	return hex.EncodeToString(sum[:16])
}

// ValidSSHGrantToken 校验原始一次性令牌是否满足 32 字符小写无填充 base32 格式。
func ValidSSHGrantToken(token string) bool {
	return sshGrantTokenPattern.MatchString(token)
}

// ParseSSHGrantLogin 校验并剥离 "hm_" 前缀，返回 32 字符原始 token。
func ParseSSHGrantLogin(login string) (string, bool) {
	if !sshGrantLoginPattern.MatchString(login) {
		return "", false
	}
	return login[len(SSHGrantUserPrefix):], true
}

// ValidSSHUsername 校验目标系统账户名（允许 root 及标准 POSIX 用户名，拒绝元字符和空白）。
func ValidSSHUsername(user string) bool {
	return sshUnixUserPattern.MatchString(user)
}

// ClampSSHLeaseSec 将租约秒数规整到安全区间（0 回落默认 60s，范围 30..900s）。
func ClampSSHLeaseSec(sec int) int {
	if sec <= 0 {
		return DefaultSSHLeaseSec
	}
	if sec < MinSSHLeaseSec {
		return MinSSHLeaseSec
	}
	if sec > MaxSSHLeaseSec {
		return MaxSSHLeaseSec
	}
	return sec
}

// NormalizeSSHAddr 校验并规范化直连地址：仅允许 IPv4、无 scope 裸 IPv6 或 DNS A-label，
// 严格拒绝空白、前导 '-'、引号、控制字符、方括号、端口及任意 Shell 元字符。
func NormalizeSSHAddr(raw string) (addr string, family string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 253 {
		return "", "", false
	}
	if strings.HasPrefix(s, "-") || strings.ContainsAny(s, " \t\r\n'\"`$;|&<>()[]{}\\!#%?*/:@") {
		// 注意：裸 IPv6 含 ':'，因此单独在下面通过 netip.ParseAddr 判定；先排除含非 IPv6 危险字符
		if strings.ContainsAny(s, " \t\r\n'\"`$;|&<>()[]{}\\!#%?*/@") || strings.HasPrefix(s, "-") {
			return "", "", false
		}
	}
	if ip, err := netip.ParseAddr(s); err == nil {
		if ip.Zone() != "" || !ip.IsValid() || ip.IsUnspecified() {
			return "", "", false
		}
		ip = ip.Unmap()
		if ip.Is4() {
			return ip.String(), "ipv4", true
		}
		return ip.String(), "ipv6", true
	}
	// 非 IP 则必须为合法 DNS A-label（不能包含冒号）
	if strings.Contains(s, ":") {
		return "", "", false
	}
	trimmed := strings.TrimSuffix(s, ".")
	if trimmed == "" || len(trimmed) > 253 {
		return "", "", false
	}
	labels := strings.Split(trimmed, ".")
	for _, lbl := range labels {
		if !sshDNSLabelPattern.MatchString(lbl) {
			return "", "", false
		}
	}
	return strings.ToLower(trimmed), "dns", true
}

// NormalizeSSHEd25519PubKey 解析并严格校验 Ed25519 SSH 公钥（接受纯 base64 blob 或 "ssh-ed25519 <base64>"），
// 返回重新编码的无注释 base64 blob 与 SHA256 指纹。
func NormalizeSSHEd25519PubKey(raw string) (blobB64 string, fingerprint string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", errors.New("empty ssh host public key")
	}
	var pub ssh.PublicKey
	if strings.HasPrefix(s, ssh.KeyAlgoED25519+" ") {
		parsed, _, _, _, perr := ssh.ParseAuthorizedKey([]byte(s))
		if perr != nil {
			return "", "", fmt.Errorf("parse ssh authorized key: %w", perr)
		}
		pub = parsed
	} else {
		if strings.ContainsAny(s, " \t\r\n") {
			return "", "", errors.New("ssh host public key blob must not contain whitespace")
		}
		wire, derr := base64.StdEncoding.DecodeString(s)
		if derr != nil {
			return "", "", fmt.Errorf("decode ssh host public key base64: %w", derr)
		}
		parsed, perr := ssh.ParsePublicKey(wire)
		if perr != nil {
			return "", "", fmt.Errorf("parse ssh host public key wire format: %w", perr)
		}
		pub = parsed
	}
	if pub.Type() != ssh.KeyAlgoED25519 {
		return "", "", fmt.Errorf("unsupported ssh host key algorithm: %s (only %s allowed)", pub.Type(), ssh.KeyAlgoED25519)
	}
	wire := pub.Marshal()
	if len(wire) != 51 { // 4+11 ("ssh-ed25519") + 4+32 (ed25519 raw pubkey) = 51 bytes
		return "", "", fmt.Errorf("unexpected ed25519 ssh wire key length: %d", len(wire))
	}
	return base64.StdEncoding.EncodeToString(wire), ssh.FingerprintSHA256(pub), nil
}
