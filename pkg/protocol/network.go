package protocol

import (
	"hostmoon/pkg/model"
)

const (
	ALPNProbe     = "hostmoon-probe/1" // Agent 间 TLS 真连接延迟探针连接（冷握手 + 长连接 Echo）
	ALPNBandwidth = "hostmoon-bw/1"    // Agent 间单流双向 TLS 带宽测量专用连接

	MsgNetProbeBatch MsgType = 21

	MsgProbeEchoReq  MsgType = 60
	MsgProbeEchoResp MsgType = 61
	MsgProbeNowReq   MsgType = 62
	MsgProbeNowResp  MsgType = 63

	// 内置 Agent TLS 双向单线程带宽测量与内置纯 Go 路由追踪协议帧
	MsgBandwidthCtrl  MsgType = 90
	MsgRelayBWMetrics MsgType = 91
	MsgTraceRouteReq  MsgType = 92
	MsgTraceRouteResp MsgType = 93
)

type PeerAddr struct {
	HostID        string `json:"host_id"`
	HostName      string `json:"host_name"`
	AdvertiseHost string `json:"advertise_host"`
	AdvertisePort int    `json:"advertise_port"`
	RelayCapable  bool   `json:"relay_capable"`
}

type NetProbeBatchMsg struct {
	StreamID string                 `json:"stream_id"`
	Seq      uint64                 `json:"seq"`
	Samples  []model.NetProbeSample `json:"samples"`
}

// --- TLS 隧道内真连接延迟 Echo 帧 & 即时诊断触发 ---

type ProbeEchoReq struct {
	Seq      uint64 `json:"seq"`
	SentAtNs int64  `json:"sent_at_ns"`
	Padding  string `json:"pad,omitempty"`
}

type ProbeEchoResp struct {
	Seq uint64 `json:"seq"`
}

type ProbeNowReq struct {
	RequestID   string               `json:"request_id"`
	Target      model.NetProbeTarget `json:"target"`
	PeerAddr    string               `json:"peer_addr,omitempty"`
	RelayAddr   string               `json:"relay_addr,omitempty"`
	RelayTicket *SignedRelayTicket   `json:"relay_ticket,omitempty"`
}

type ProbeNowResp struct {
	RequestID string               `json:"request_id"`
	Sample    model.NetProbeSample `json:"sample"`
	Error     string               `json:"error,omitempty"`
}

// --- 内置 Agent TLS 双向单线程带宽测量控制帧（在独立 Yamux 控制流上双向通信） ---

// BandwidthCtrlMsg 是控制面与参与测速 Agent 之间的统一控制/进度/结算帧。
// Kind 取值：
//   - "prepare"  (控制面 -> Agent)：登记一次性测速阶段（监听槽 / 拨号 / 中继会合），含预算与角色
//   - "ready"    (Agent -> 控制面)：监听槽已就绪，允许拨号方发起连接
//   - "start"    (控制面 -> Agent)：启动拨号/会合与测量阶段
//   - "progress" (Agent -> 控制面)：每秒累计进度快照（非阻塞合并，不阻塞数据面）
//   - "finish"   (控制面 -> UDP 接收端)：发端发包已结束，通知收端开启短排空结算
//   - "final"    (Agent -> 控制面)：单阶段完整结算（含接收端有效吞吐或发端 TCP_INFO + 流控策略）
//   - "cancel"   (控制面 -> Agent)：立即取消当前阶段并关闭底层数据 socket
type BandwidthCtrlMsg struct {
	Kind string `json:"kind"` // prepare | ready | start | progress | finish | final | cancel

	TestID      string             `json:"test_id"`
	SessionID   string             `json:"session_id"`         // 单阶段唯一会话 ID（每方向独立，防重放）
	Phase       string             `json:"phase"`              // forward | reverse
	Protocol    string             `json:"protocol,omitempty"` // tcp(默认) | udp
	Seq         uint64             `json:"seq,omitempty"`
	Role        string             `json:"role,omitempty"`      // listen | dial | relay_init | relay_resp
	DataRole    string             `json:"data_role,omitempty"` // sender | receiver（本阶段谁发数据、谁收数据）
	PeerHostID  string             `json:"peer_host_id,omitempty"`
	PeerAddr    string             `json:"peer_addr,omitempty"`
	Family      string             `json:"family,omitempty"` // ipv4 | ipv6
	RelayHostID string             `json:"relay_host_id,omitempty"`
	RelayAddr   string             `json:"relay_addr,omitempty"`
	RelayTicket *SignedRelayTicket `json:"relay_ticket,omitempty"`

	// UDP 直连测速专属参数（仅通过 mTLS 控制流传递，绝不记日志）
	UDPKeyB64  string `json:"udp_key_b64,omitempty"` // 一次性 256-bit 随机主密钥
	TargetMbps int    `json:"target_mbps,omitempty"` // 50 | 100 | 200 | 500 | 1000

	DurationSec int   `json:"duration_sec,omitempty"` // 10 | 30 | 60
	MaxBytes    int64 `json:"max_bytes,omitempty"`    // 阶段安全流量上限（字节）

	// 进度与终态回报字段
	Interval         *model.BandwidthIntervalPoint  `json:"interval,omitempty"`
	Intervals        []model.BandwidthIntervalPoint `json:"intervals,omitempty"`
	Bytes            int64                          `json:"bytes,omitempty"`
	DurationMs       int64                          `json:"duration_ms,omitempty"`
	HandshakeMs      float64                        `json:"handshake_ms,omitempty"`
	AvgMbps          float64                        `json:"avg_mbps,omitempty"`
	PeakMbps         float64                        `json:"peak_mbps,omitempty"`
	SendMbps         float64                        `json:"send_mbps,omitempty"`
	CCAlgo           string                         `json:"cc_algo,omitempty"`
	Retransmits      *int64                         `json:"retransmits,omitempty"`
	SentPackets      int64                          `json:"sent_packets,omitempty"`
	RecvPackets      int64                          `json:"recv_packets,omitempty"`
	OutOfOrder       int64                          `json:"out_of_order,omitempty"`
	DuplicatePackets int64                          `json:"duplicate_packets,omitempty"`
	JitterMs         *float64                       `json:"jitter_ms,omitempty"`
	BudgetReached    bool                           `json:"budget_reached,omitempty"`
	Error            string                         `json:"error,omitempty"`
}

// RelayBWMetricsMsg 中继节点 R -> 控制面：bw_probe 会话在关闭连接前采集的两端出站 TCP 统计快照。
type RelayBWMetricsMsg struct {
	SessionID     string `json:"session_id"`
	RelayHostID   string `json:"relay_host_id"`
	ToInitCCAlgo  string `json:"to_init_cc_algo,omitempty"` // R -> Initiator 出站流控策略
	ToInitRetrans *int64 `json:"to_init_retrans,omitempty"` // R -> Initiator 出站重传增量
	ToInitBytes   int64  `json:"to_init_bytes,omitempty"`   // R 转发给 Initiator 的字节数
	ToRespCCAlgo  string `json:"to_resp_cc_algo,omitempty"` // R -> Responder 出站流控策略
	ToRespRetrans *int64 `json:"to_resp_retrans,omitempty"` // R -> Responder 出站重传增量
	ToRespBytes   int64  `json:"to_resp_bytes,omitempty"`   // R 转发给 Responder 的字节数
}

// --- 内置纯 Go 路由追踪 RPC ---

type TraceRouteReq struct {
	RequestID string `json:"request_id"`
	Target    string `json:"target"`             // 域名或 IP
	Protocol  string `json:"protocol,omitempty"` // 空值兼容旧版 TCP，另支持 udp、icmp
	Port      int    `json:"port,omitempty"`     // TCP、UDP 的目标端口，ICMP 不传
	Family    string `json:"family"`             // ipv4 | ipv6
	MaxHops   int    `json:"max_hops"`           // 8..40，默认 24
	Queries   int    `json:"queries"`            // 1..4，默认 2
	TimeoutMs int    `json:"timeout_ms"`         // 单探针超时（默认 1200）
}

type TraceProbeResult struct {
	IP    string  `json:"ip,omitempty"`
	RTTMs float64 `json:"rtt_ms,omitempty"`
	Reach bool    `json:"reach,omitempty"` // 已按本轮协议确认终点响应
}

type TraceRawHop struct {
	TTL     int                `json:"ttl"`
	Probes  []TraceProbeResult `json:"probes,omitempty"`
	Timeout bool               `json:"timeout"`
}

type TraceRouteResp struct {
	RequestID  string        `json:"request_id"`
	ResolvedIP string        `json:"resolved_ip,omitempty"`
	Protocol   string        `json:"protocol,omitempty"` // tcp | udp | icmp
	Backend    string        `json:"backend,omitempty"`  // 当前地址族的实际追踪后端或 unsupported
	Reached    bool          `json:"reached"`
	FinalRTTMs float64       `json:"final_rtt_ms,omitempty"`
	Hops       []TraceRawHop `json:"hops,omitempty"`
	Error      string        `json:"error,omitempty"`
}
