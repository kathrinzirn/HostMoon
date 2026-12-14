package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"hostmoon/pkg/model"
)

// ALPN 将同一 mTLS 端口上的控制流、文件数据和中继会合分到独立连接。
const (
	ProtocolVersion byte = 1

	ALPNBootstrap = "hostmoon-boot/1"  // 首次注册换证（CA-Pin 校验 + 一次性 Token）
	ALPNControl   = "hostmoon-ctrl/1"  // 持久控制会话（Yamux 多路复用：心跳/配置/指标/命令/取消）
	ALPNData      = "hostmoon-data/1"  // 独立大流量数据连接（文件分块传输，与控制面物理隔离）
	ALPNRelay     = "hostmoon-relay/1" // 已纳管可信中继节点 C 会合连接（A/B 双出站透明桥接）
)

// 分级帧大小上限（P0-11）：防止恶意超大长度声明引发单帧 OOM。
const (
	MaxControlFrameBytes = 4 * 1024 * 1024 // 非数据块控制/JSON 帧上限 4 MiB
	MaxDataFrameBytes    = 8 * 1024 * 1024 // MsgTransferChunk 数据块帧上限 8 MiB
)

// MsgType 定义控制流与应用帧类型。
type MsgType byte

const (
	MsgBootstrapReq  MsgType = 1
	MsgBootstrapResp MsgType = 2

	MsgHello          MsgType = 10
	MsgHeartbeat      MsgType = 11
	MsgHeartbeatAck   MsgType = 12
	MsgDesiredConfig  MsgType = 13
	MsgReportedConfig MsgType = 14
	MsgHelloAck       MsgType = 15 // 控制面 ML-DSA-87 隧道频道绑定回执与 CNSA 2.0 公钥分发

	MsgMetricBatch MsgType = 20
	MsgBatchAck    MsgType = 23

	MsgExecReq       MsgType = 30
	MsgExecOutput    MsgType = 31
	MsgExecResult    MsgType = 32
	MsgExecCancel    MsgType = 33
	MsgExecQuery     MsgType = 34 // 控制面重连后按 run_id + attempt 补收执行结果（O-03）
	MsgExecQueryResp MsgType = 35

	MsgTransferInit      MsgType = 40
	MsgTransferReady     MsgType = 41
	MsgTransferChunk     MsgType = 42
	MsgTransferAck       MsgType = 43
	MsgTransferReceipt   MsgType = 44
	MsgTransferCancel    MsgType = 45 // 显式取消传输（P0-5）
	MsgTransferQuery     MsgType = 46 // 按 transfer_id 查询断点续传/提交状态（5.4）
	MsgTransferQueryResp MsgType = 47
	MsgTransferProgress  MsgType = 48 // 接收端周期上报实时进度（W-12）

	MsgRelayJoin   MsgType = 50
	MsgRelayPaired MsgType = 51
	MsgRelayError  MsgType = 52

	MsgSelfUninstall    MsgType = 70
	MsgUpgradeReq       MsgType = 71
	MsgRotateCertReq    MsgType = 72
	MsgRotateCertRes    MsgType = 73
	MsgUpgradeResp      MsgType = 74
	MsgUninstallReceipt MsgType = 75

	// 一键直连免密 SSH 控制面与节点协议帧（预登记、在线核销、租约续期、强踢撤销、关闭通知）
	MsgSSHPrepareGrant     MsgType = 80
	MsgSSHPrepareGrantResp MsgType = 81
	MsgSSHConsumeGrant     MsgType = 82
	MsgSSHConsumeGrantResp MsgType = 83
	MsgSSHRenewLease       MsgType = 84
	MsgSSHRenewLeaseResp   MsgType = 85
	MsgSSHRevoke           MsgType = 86
	MsgSSHRevokeAck        MsgType = 87
	MsgSSHCloseNotify      MsgType = 88
)

// maxFrameLimitForType 返回不同帧类型的最大允许载荷字节数。
func maxFrameLimitForType(typ MsgType) uint32 {
	if typ == MsgTransferChunk {
		return MaxDataFrameBytes
	}
	return MaxControlFrameBytes
}

// WriteJSONFrame 写入长度前缀 JSON 帧：[4B payload_len][1B ver][1B msg_type][json]
func WriteJSONFrame(w io.Writer, typ MsgType, v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteRawFrame(w, typ, payload)
}

const (
	frameHeaderLen     = 6
	maxCoalescePayload = 64 << 10
	// Go 运行时 8 KiB 页对齐下 64 KiB + 6B 帧头容量为 72 KiB，保留该上限以便满载 64 KiB 控制帧也可复用。
	maxPooledFrameBytes = 72 << 10
)

var writeFramePool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 4096)
		return &b
	},
}

// WriteRawFrame 写入原始二进制帧（用于大文件二进制块，零 JSON 序列化开销）。
// 对 <= 64 KiB 的载荷通过 sync.Pool 合并帧头与载荷为单次 w.Write，避免拆成两个 Yamux Data 帧。
func WriteRawFrame(w io.Writer, typ MsgType, payload []byte) error {
	limit := int(maxFrameLimitForType(typ))
	if len(payload) > limit {
		return fmt.Errorf("%w: type=%d payload=%d limit=%d", ErrFrameTooLarge, typ, len(payload), limit)
	}
	if len(payload) == 0 {
		var hdr [frameHeaderLen]byte
		hdr[4] = ProtocolVersion
		hdr[5] = byte(typ)
		_, err := w.Write(hdr[:])
		return err
	}
	if len(payload) <= maxCoalescePayload {
		total := frameHeaderLen + len(payload)
		bp := writeFramePool.Get().(*[]byte)
		buf := *bp
		if cap(buf) < total {
			buf = make([]byte, total)
		} else {
			buf = buf[:total]
		}
		binary.BigEndian.PutUint32(buf[0:4], uint32(len(payload)))
		buf[4] = ProtocolVersion
		buf[5] = byte(typ)
		copy(buf[frameHeaderLen:], payload)
		_, err := w.Write(buf)
		if cap(buf) <= maxPooledFrameBytes {
			*bp = buf[:0]
			writeFramePool.Put(bp)
		}
		return err
	}
	var hdr [frameHeaderLen]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(len(payload)))
	hdr[4] = ProtocolVersion
	hdr[5] = byte(typ)
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

// ReadFrame 读取下一帧，返回消息类型与原始载荷。
// 先按消息类型校验载荷长度上限再分配缓冲区，阻断超大帧 OOM 攻击。
func ReadFrame(r io.Reader) (MsgType, []byte, error) {
	var hdr [6]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	length := binary.BigEndian.Uint32(hdr[0:4])
	ver := hdr[4]
	typ := MsgType(hdr[5])
	if ver != ProtocolVersion {
		return 0, nil, fmt.Errorf("unsupported protocol version: %d", ver)
	}
	limit := maxFrameLimitForType(typ)
	if length > limit {
		return 0, nil, fmt.Errorf("%w: type=%d len=%d limit=%d", ErrFrameTooLarge, typ, length, limit)
	}
	buf := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, buf); err != nil {
			return 0, nil, err
		}
	}
	return typ, buf, nil
}

// --- Bootstrap 注册换证 ---

type BootstrapReq struct {
	Token        string   `json:"token"`
	CSRPEM       string   `json:"csr_pem"`
	ExtraHosts   []string `json:"extra_hosts,omitempty"` // NAT 宣告 IP/域名，写入节点证书 SAN
	AgentVersion string   `json:"agent_version"`
	OS           string   `json:"os"`
	Arch         string   `json:"arch"`
}

type BootstrapResp struct {
	OK              bool                `json:"ok"`
	Error           string              `json:"error,omitempty"`
	HostID          string              `json:"host_id,omitempty"`
	InstallationID  string              `json:"installation_id,omitempty"`
	CertChainPEM    string              `json:"cert_chain_pem,omitempty"`
	CABundlePEM     string              `json:"ca_bundle_pem,omitempty"`
	RelaySignPubB64 string              `json:"relay_sign_pub_b64,omitempty"`
	ReleaseSignPub  string              `json:"release_sign_pub_b64,omitempty"`
	ControlPQPubB64 string              `json:"control_pq_pub_b64,omitempty"` // CNSA 2.0 控制面 ML-DSA-87 公钥
	RelayPQPubB64   string              `json:"relay_pq_pub_b64,omitempty"`   // CNSA 2.0 中继票据 ML-DSA-87 公钥
	ReleasePQPubB64 string              `json:"release_pq_pub_b64,omitempty"` // CNSA 2.0 发行包 ML-DSA-87 公钥
	Profile         model.AgentProfile  `json:"profile,omitempty"`
	Modules         model.ModulesConfig `json:"modules"`
	Inbound         model.InboundConfig `json:"inbound"`
}

// --- 会话握手、心跳与版本化配置热收敛 ---

type HelloMsg struct {
	UninstallReceipts  bool                   `json:"uninstall_receipts,omitempty"`
	HostID             string                 `json:"host_id"`
	InstallationID     string                 `json:"installation_id"`
	AgentVersion       string                 `json:"agent_version"`
	AppliedConfigV     int64                  `json:"applied_config_version"`
	Capabilities       model.HostCapabilities `json:"capabilities"`
	SSHHostPubKey      string                 `json:"ssh_host_pub_key,omitempty"`
	SSHHostKeyFP       string                 `json:"ssh_host_key_fp,omitempty"`
	SSHListening       string                 `json:"ssh_listening,omitempty"`
	SSHActualMode      string                 `json:"ssh_actual_mode,omitempty"`
	SSHError           string                 `json:"ssh_error,omitempty"`
	PolicyAllowInbound *bool                  `json:"policy_allow_inbound,omitempty"`
	PolicyAllowOps     *bool                  `json:"policy_allow_ops,omitempty"`
	PolicySource       string                 `json:"policy_source,omitempty"`
	PQIdentityPubB64   string                 `json:"pq_identity_pub_b64,omitempty"` // CNSA 2.0 Agent 本地持久化 ML-DSA-87 公钥
	PQBindingSigB64    string                 `json:"pq_binding_sig_b64,omitempty"`  // CNSA 2.0 对 TLS 1.3 Exporter 绑定值的 ML-DSA-87 签名
}

// HelloAckMsg 为控制面对携带 ML-DSA-87 频道绑定证明的 Agent 回复的双向后量子身份认证回执。
type HelloAckMsg struct {
	OK                     bool   `json:"ok"`
	Error                  string `json:"error,omitempty"`
	ControlPQPubB64        string `json:"control_pq_pub_b64,omitempty"`
	ControlPQBindingSigB64 string `json:"control_pq_binding_sig_b64,omitempty"`
	RelayPQPubB64          string `json:"relay_pq_pub_b64,omitempty"`
	ReleasePQPubB64        string `json:"release_pq_pub_b64,omitempty"`
}

type HeartbeatMsg struct {
	// hm:if network
	ProbeSchedule *model.ProbeSchedule `json:"probe_schedule,omitempty"`
	// hm:end
	Ingest         *model.AgentIngestStats `json:"ingest,omitempty"`
	TimestampMs    int64                   `json:"ts_ms"`
	AppliedConfigV int64                   `json:"applied_config_version"`
	AppliedDigest  string                  `json:"applied_digest,omitempty"`
	ActiveRelays   int                     `json:"active_relays"`
	ActiveSSH      int                     `json:"active_ssh,omitempty"`
}

type HeartbeatAck struct {
	ServerTimeMs   int64  `json:"server_time_ms"`
	DesiredConfigV int64  `json:"desired_config_version"`
	DesiredDigest  string `json:"desired_digest,omitempty"` // 供 Agent 发现配置摘要不一致时主动自愈拉取（O-11）
}

// DesiredConfigMsg 由控制面下发给 Agent 的权威声明式配置（单调版本 + 摘要）。
type DesiredConfigMsg struct {
	Version            int64               `json:"version"`
	Digest             string              `json:"digest"`
	ConfigDigest       string              `json:"config_digest,omitempty"`
	Profile            model.AgentProfile  `json:"profile"`
	Modules            model.ModulesConfig `json:"modules"`
	Inbound            model.InboundConfig `json:"inbound"`
	MetricsIntervalSec int                 `json:"metrics_interval_sec"`
	IncludeNICs        []string            `json:"include_nics,omitempty"`
	// hm:if network
	NetProbes []model.NetProbeTarget `json:"net_probes,omitempty"`
	// hm:end
	// hm:if network
	PeerEndpoints map[string]PeerAddr `json:"peer_endpoints,omitempty"` // host_id -> 宣告地址，用于直连 TLS 探针与中继
	// hm:end
	RelaySignPubB64 string   `json:"relay_sign_pub_b64,omitempty"`
	RelayPQPubB64   string   `json:"relay_pq_pub_b64,omitempty"`   // CNSA 2.0 中继票据 ML-DSA-87 公钥
	ReleasePQPubB64 string   `json:"release_pq_pub_b64,omitempty"` // CNSA 2.0 发行包 ML-DSA-87 公钥
	RevokedInstIDs  []string `json:"revoked_inst_ids,omitempty"`   // 同步给中继 C 与入站节点的全部未过期吊销实例
	DefaultSSHUser  string   `json:"default_ssh_user,omitempty"`   // 全局默认 SSH 目标账户（默认 "root"）
}

type ReportedConfigMsg struct {
	AppliedVersion     int64  `json:"applied_version"`
	AppliedDigest      string `json:"applied_digest,omitempty"`
	OK                 bool   `json:"ok"`
	Error              string `json:"error,omitempty"`
	InboundError       string `json:"inbound_error,omitempty"`
	ClockOffsetMs      int64  `json:"clock_offset_ms,omitempty"`
	ActualListen       string `json:"actual_listen,omitempty"`
	SSHHostPubKey      string `json:"ssh_host_pub_key,omitempty"`
	SSHHostKeyFP       string `json:"ssh_host_key_fp,omitempty"`
	SSHListening       string `json:"ssh_listening,omitempty"`
	SSHActualMode      string `json:"ssh_actual_mode,omitempty"`
	SSHError           string `json:"ssh_error,omitempty"`
	PolicyAllowInbound *bool  `json:"policy_allow_inbound,omitempty"`
	PolicyAllowOps     *bool  `json:"policy_allow_ops,omitempty"`
	PolicySource       string `json:"policy_source,omitempty"`
}

// --- 采集与拨测批次（含去重键） ---

type MetricBatchMsg struct {
	StreamID string                   `json:"stream_id"`
	Seq      uint64                   `json:"seq"`
	Samples  []model.HostMetricSample `json:"samples"`
}

type BatchAck struct {
	StreamID string `json:"stream_id"`
	Seq      uint64 `json:"seq"`
}

// --- 远程执行、取消与断连补收对账（O-03） ---

type ExecReqMsg struct {
	RunID       string            `json:"run_id"`
	AttemptID   int64             `json:"attempt_id"`
	Kind        model.StepKind    `json:"kind"` // shell | python
	Script      string            `json:"script"`
	RunAsUser   string            `json:"run_as_user,omitempty"`
	WorkDir     string            `json:"work_dir,omitempty"`
	TimeoutSec  int               `json:"timeout_sec"`
	Env         map[string]string `json:"env,omitempty"`
	MaxOutBytes int               `json:"max_out_bytes"`
}

type ExecOutputMsg struct {
	RunID     string `json:"run_id"`
	AttemptID int64  `json:"attempt_id"`
	Stream    string `json:"stream"` // stdout | stderr
	Data      string `json:"data"`
}

type ExecResultMsg struct {
	CleanupPending bool   `json:"cleanup_pending,omitempty"` // 进程组尚未确认停止，禁止当作终态或自动重试
	RunID          string `json:"run_id"`
	AttemptID      int64  `json:"attempt_id"`
	ExitCode       int    `json:"exit_code"`
	TimedOut       bool   `json:"timed_out"`
	Cancelled      bool   `json:"cancelled"`
	Truncated      bool   `json:"truncated"`
	Error          string `json:"error,omitempty"`
}

type ExecCancelMsg struct {
	RunID     string `json:"run_id"`
	AttemptID int64  `json:"attempt_id"`
}

type ExecQueryMsg struct {
	RunID     string `json:"run_id"`
	AttemptID int64  `json:"attempt_id"`
}

type ExecQueryRespMsg struct {
	RunID     string         `json:"run_id"`
	AttemptID int64          `json:"attempt_id"`
	Status    string         `json:"status"` // running | finished | not_found
	Result    *ExecResultMsg `json:"result,omitempty"`
	Stdout    string         `json:"stdout,omitempty"`
	Stderr    string         `json:"stderr,omitempty"`
}

// --- 极简可信中继票据与双出站会合协议（两段标准 mTLS，不做嵌套双层 TLS） ---

type RelayTicket struct {
	SessionID string `json:"session_id"`
	Purpose   string `json:"purpose"` // 由接收端按通道校验用途
	Role      string `json:"role"`    // initiator | responder
	SrcHostID string `json:"src_host_id"`
	DstHostID string `json:"dst_host_id"`
	RelayID   string `json:"relay_host_id"`
	MaxBytes  int64  `json:"max_bytes"`
	ExpiresAt int64  `json:"expires_at_unix"`
}

type SignedRelayTicket struct {
	Payload  []byte `json:"payload"`
	SigB64   string `json:"sig_b64"`
	PQSigB64 string `json:"pq_sig_b64,omitempty"` // CNSA 2.0 ML-DSA-87 (FIPS 204) 签名
}

type RelayJoinMsg struct {
	Ticket SignedRelayTicket `json:"ticket"`
}

type RelayPairedMsg struct {
	SessionID    string  `json:"session_id"`
	PeerHostID   string  `json:"peer_host_id"`
	RelayQueueMs float64 `json:"relay_queue_ms"`
}

type RelayErrorMsg struct {
	Error string `json:"error"`
}

// --- 大文件分块断点续传、取消、对账与实时进度（经独立 Data/Relay 连接传输） ---

type TransferManifestEntry struct {
	RelPath     string `json:"rel_path"`
	Size        int64  `json:"size"`
	ModTimeUnix int64  `json:"mod_time_unix"`
	SHA256      string `json:"sha256,omitempty"`
	Mode        uint32 `json:"mode"`
	IsDir       bool   `json:"is_dir,omitempty"`
}

type TransferInitMsg struct {
	TransferID        string                  `json:"transfer_id"`
	RunID             string                  `json:"run_id"`
	AttemptID         int64                   `json:"attempt_id,omitempty"`
	Role              string                  `json:"role"` // sender | receiver
	RouteMode         model.TransferRouteMode `json:"route_mode"`
	SourceHostID      string                  `json:"source_host_id,omitempty"`
	DestinationHostID string                  `json:"destination_host_id,omitempty"`
	RelayAddr         string                  `json:"relay_addr,omitempty"`
	RelayTicket       *SignedRelayTicket      `json:"relay_ticket,omitempty"`
	DirectAddr        string                  `json:"direct_addr,omitempty"`
	Path              string                  `json:"path"` // 发送端为源路径，接收端为目标路径
	MaxBytes          int64                   `json:"max_bytes"`
	TotalBytes        int64                   `json:"total_bytes,omitempty"`
	TotalFiles        int                     `json:"total_files,omitempty"`
	Manifest          []TransferManifestEntry `json:"manifest,omitempty"`
	ResumeOffset      int64                   `json:"resume_offset,omitempty"`
	Compress          bool                    `json:"compress"`
	ChunkSize         int                     `json:"chunk_size"` // 默认 256KiB
}

type TransferFileMeta struct {
	RelPath   string `json:"rel_path"`
	Size      int64  `json:"size"`
	Mode      uint32 `json:"mode"`
	SHA256    string `json:"sha256,omitempty"`
	IsDir     bool   `json:"is_dir"`
	ResumeOff int64  `json:"resume_offset,omitempty"`
}

type TransferReceiptMsg struct {
	TransferID string `json:"transfer_id"`
	RunID      string `json:"run_id"`
	OK         bool   `json:"ok"`
	Files      int    `json:"files"`
	Bytes      int64  `json:"bytes"`
	SHA256     string `json:"sha256,omitempty"`
	Error      string `json:"error,omitempty"`
}

type TransferCancelMsg struct {
	TransferID string `json:"transfer_id"`
	RunID      string `json:"run_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

type TransferQueryMsg struct {
	TransferID string `json:"transfer_id"`
}

type TransferQueryRespMsg struct {
	TransferID string              `json:"transfer_id"`
	Status     string              `json:"status"` // committed | partial | none
	Offset     int64               `json:"offset,omitempty"`
	RelPath    string              `json:"rel_path,omitempty"`
	Receipt    *TransferReceiptMsg `json:"receipt,omitempty"`
}

type TransferProgressMsg struct {
	TransferID string                 `json:"transfer_id"`
	RunID      string                 `json:"run_id,omitempty"`
	AttemptID  int64                  `json:"attempt_id,omitempty"`
	Progress   model.TransferProgress `json:"progress"`
}

// --- 生命周期控制 ---

type SelfUninstallMsg struct {
	Purge     bool   `json:"purge"`
	RequestID string `json:"request_id,omitempty"`
}

// 独立清理任务在证书吊销后通过既有 bootstrap 通道短连接交回签名回执。
const (
	UninstallProofContext = "hostmoon.cnsa2.uninstall.v1"
	UninstallAccepted     = "accepted"
	UninstallCompleted    = "completed"
	UninstallFailed       = "failed"
)

type UninstallReceipt struct {
	RequestID      string `json:"request_id"`
	InstallationID string `json:"installation_id"`
	Purge          bool   `json:"purge"`
	Stage          string `json:"stage"`
	Signature      string `json:"signature,omitempty"`
}

func (r UninstallReceipt) Payload() []byte {
	r.Signature = ""
	b, _ := json.Marshal(r)
	return b
}

// UpgradeReqMsg 控制面向在线 Agent 下发免 SSH 签名在线升级指令（支持所有档位含 monitor-only）。
type UpgradeReqMsg struct {
	TargetVersion  string   `json:"target_version"`
	TargetModules  []string `json:"target_modules,omitempty"` // 目标二进制的完整模块集合，旧控制面不下发
	BinaryName     string   `json:"binary_name"`              // 如 hostmoon-agent-linux-amd64
	DownloadURL    string   `json:"download_url"`             // 如 https://ops.example.com/bootstrap/bin/hostmoon-agent-linux-amd64
	SHA256Hex      string   `json:"sha256_hex"`
	SignatureB64   string   `json:"signature_b64"`              // Ed25519(binary_name + ":" + sha256_hex) 兼容过渡
	PQSignatureB64 string   `json:"pq_signature_b64,omitempty"` // CNSA 2.0 ML-DSA-87(binary_name + ":" + sha256_hex)
	Force          bool     `json:"force,omitempty"`
}

// UpgradeRespMsg Agent 验签并原子替换二进制后的回执（支持排空延后状态）。
type UpgradeRespMsg struct {
	OK                bool   `json:"ok"`
	MigrationRequired bool   `json:"migration_required,omitempty"` // 升级前需在原构建中完成资源迁移
	PreviousVersion   string `json:"previous_version,omitempty"`
	TargetVersion     string `json:"target_version,omitempty"`
	Message           string `json:"message,omitempty"`
	Error             string `json:"error,omitempty"`
	Deferred          bool   `json:"deferred,omitempty"`
	Draining          bool   `json:"draining,omitempty"`
	ActiveSSH         int    `json:"active_ssh,omitempty"`
	ActiveRelays      int    `json:"active_relays,omitempty"`
	ActiveTransfers   int    `json:"active_transfers,omitempty"`
}

// --- 一键直连免密 SSH 控制面与节点协议帧 ---

// SSHPrepareGrantMsg 控制面 -> Agent：在单节点内存槽位预登记一次性 Grant 摘要。
type SSHPrepareGrantMsg struct {
	GrantID     string `json:"grant_id"`
	TokenSHA256 string `json:"token_sha256"`  // model.HashSSHGrantToken(token)
	SessionRef  string `json:"session_ref"`   // model.DeriveSSHSessionRef(sessionHash)
	TargetUser  string `json:"target_user"`   // 目标系统用户（默认 "root"）
	ExpiresAt   int64  `json:"expires_at"`    // Grant 一次性消费截止时间（Unix 秒）
	MaxLeaseSec int    `json:"max_lease_sec"` // 允许的最大分区租约（秒）
	HostID      string `json:"host_id"`
	InstID      string `json:"inst_id"`
	DisplayName string `json:"display_name,omitempty"` // 节点显示名称（用于设置交互终端窗口标题，经严格控制字符清洗）
}

// SSHPrepareGrantRespMsg Agent -> 控制面：确认策略、监听端点、Ed25519 HostKey 与 Prepared 槽位就绪。
type SSHPrepareGrantRespMsg struct {
	OK            bool   `json:"ok"`
	ListenAddr    string `json:"listen_addr,omitempty"`
	ListenPort    int    `json:"listen_port,omitempty"`
	SSHHostPubKey string `json:"ssh_host_pub_key,omitempty"`
	SSHHostKeyFP  string `json:"ssh_host_key_fp,omitempty"`
	Mode          string `json:"mode,omitempty"` // b2_shared | b1_dedicated
	Error         string `json:"error,omitempty"`
}

// SSHConsumeGrantMsg Agent -> 控制面：本地恒时匹配 Prepared 槽并原子占用后发起在线单次核销。
type SSHConsumeGrantMsg struct {
	GrantID       string `json:"grant_id"`
	TokenSHA256   string `json:"token_sha256"`
	ConnectionID  string `json:"connection_id"`
	RemoteIP      string `json:"remote_ip"`
	TargetUser    string `json:"target_user"`
	ClientVersion string `json:"client_version,omitempty"`
}

// SSHConsumeGrantRespMsg 控制面 -> Agent：原子复查 Web Session 有效且未消费后的核销结果。
type SSHConsumeGrantRespMsg struct {
	OK               bool   `json:"ok"`
	LeaseUntil       int64  `json:"lease_until,omitempty"`        // 本轮租约截止（Unix 秒）
	SessionExpiresAt int64  `json:"session_expires_at,omitempty"` // Web Session 绝对截止（Unix 秒）
	LeaseSec         int    `json:"lease_sec,omitempty"`          // 本轮有效租约相对秒数（供 Agent 单调时钟封顶）
	SessionTTLSec    int    `json:"session_ttl_sec,omitempty"`    // 距离 Web Session 绝对截止的相对秒数
	Error            string `json:"error,omitempty"`
}

// SSHRenewLeaseMsg Agent -> 控制面：活跃连接每 15s 续租心跳。
type SSHRenewLeaseMsg struct {
	ConnectionID string `json:"connection_id"`
	GrantID      string `json:"grant_id"`
	Seq          uint64 `json:"seq"`
}

// SSHRenewLeaseRespMsg 控制面 -> Agent：续租确认或撤销强踢指示。
type SSHRenewLeaseRespMsg struct {
	OK         bool   `json:"ok"`
	LeaseUntil int64  `json:"lease_until,omitempty"`
	LeaseSec   int    `json:"lease_sec,omitempty"`
	Revoked    bool   `json:"revoked,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// SSHRevokeMsg 控制面 -> Agent：按 session_ref / connection_id / all 强踢活跃会话并清空对应 Prepared 槽。
type SSHRevokeMsg struct {
	RevokeID         string `json:"revoke_id,omitempty"`
	Scope            string `json:"scope"` // session | connection | all
	SessionRef       string `json:"session_ref,omitempty"`
	ConnectionID     string `json:"connection_id,omitempty"`
	Reason           string `json:"reason,omitempty"`
	IssuedBeforeUnix int64  `json:"issued_before_unix,omitempty"` // scope=="all" 时用于防止迟到重放误踢重置后新建的会话
}

// SSHRevokeAckMsg Agent -> 控制面：强踢分离回执（区分 I/O 切断与子进程回收）。
type SSHRevokeAckMsg struct {
	RevokeID       string `json:"revoke_id,omitempty"`
	OK             bool   `json:"ok"`
	IOClosed       bool   `json:"io_closed"`
	ProcsReaped    bool   `json:"procs_reaped"`
	RemainingConns int    `json:"remaining_conns"`
	Error          string `json:"error,omitempty"`
}

// SSHCloseNotifyMsg Agent -> 控制面：直连 SSH 会话正常或异常关闭通知。
type SSHCloseNotifyMsg struct {
	ConnectionID string `json:"connection_id"`
	GrantID      string `json:"grant_id"`
	Reason       string `json:"reason,omitempty"`
	ExitCode     int    `json:"exit_code,omitempty"`
	ProcsReaped  bool   `json:"procs_reaped,omitempty"`
	ClosedAt     int64  `json:"closed_at,omitempty"`
}

type RotateCertReq struct {
	CSRPEM string `json:"csr_pem"`
}

type RotateCertResp struct {
	OK           bool   `json:"ok"`
	CertChainPEM string `json:"cert_chain_pem,omitempty"`
	Error        string `json:"error,omitempty"`
}

var ErrFrameTooLarge = errors.New("frame exceeds maximum size")

const (
	// Agent 原生 mTLS 单机文件操作协议帧（纯 Go 零 Shell 注入，支持单次/分块流式上传、读取、列表、元信息、删除）
	MsgFileOpReq  MsgType = 103
	MsgFileOpResp MsgType = 104
)

type FileOpEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime int64  `json:"mod_time_unix"`
}

type FileOpRequest struct {
	Action         string `json:"action"` // stat | list | read | write | mkdir | delete
	Path           string `json:"path"`
	Offset         int64  `json:"offset,omitempty"`
	MaxBytes       int    `json:"max_bytes,omitempty"`
	Data           []byte `json:"data,omitempty"`
	Stage          string `json:"stage,omitempty"` // ""/single | begin | append | commit | abort
	UploadID       string `json:"upload_id,omitempty"`
	Mode           uint32 `json:"mode,omitempty"`
	CreateParents  bool   `json:"create_parents,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
	WithHash       bool   `json:"with_hash,omitempty"`
}

type FileOpResponse struct {
	OK          bool          `json:"ok"`
	Path        string        `json:"path,omitempty"`
	Exists      bool          `json:"exists,omitempty"`
	IsDir       bool          `json:"is_dir,omitempty"`
	Size        int64         `json:"size,omitempty"`
	Mode        string        `json:"mode,omitempty"`
	ModTime     int64         `json:"mod_time_unix,omitempty"`
	Offset      int64         `json:"offset,omitempty"`
	Written     int64         `json:"written,omitempty"`
	EOF         bool          `json:"eof,omitempty"`
	Data        []byte        `json:"data,omitempty"`
	SHA256      string        `json:"sha256,omitempty"`       // read 返回当前分块摘要，其余动作保留原语义
	FileSHA256  string        `json:"file_sha256,omitempty"`  // read + with_hash 返回整文件版本
	HashPending bool          `json:"hash_pending,omitempty"` // 大文件首次校验尚未完成，原参数继续
	Entries     []FileOpEntry `json:"entries,omitempty"`
	Error       string        `json:"error,omitempty"`
}
