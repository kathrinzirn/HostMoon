package model

import "time"

// BandwidthIntervalPoint 描述单个每秒采样区间的有效载荷速率与重传增量。
type BandwidthIntervalPoint struct {
	Second      int      `json:"second"`                // 第几秒（从 1 开始）
	ElapsedMs   int64    `json:"elapsed_ms"`            // 区间耗时（毫秒）
	Bytes       int64    `json:"bytes"`                 // 本秒接收的有效载荷字节数
	Mbps        float64  `json:"mbps"`                  // 本秒吞吐（Mbps，10^6 bps）
	Retransmits *int64   `json:"retransmits,omitempty"` // 本秒发端重传增量（TCP 模式可取到时提供）
	LossPct     *float64 `json:"loss_pct,omitempty"`    // 本秒区间丢包估算（UDP 模式可选）
	TotalBytes  int64    `json:"total_bytes"`           // 本方向累计接收有效载荷字节数
}

// BandwidthSegmentTCPStats 描述一条实际 TCP 段（直连单段或中继两段之一）的发端内核重传与流控策略。
type BandwidthSegmentTCPStats struct {
	FromHostID   string `json:"from_host_id"`
	FromHostName string `json:"from_host_name,omitempty"`
	ToHostID     string `json:"to_host_id"`
	ToHostName   string `json:"to_host_name,omitempty"`
	Family       string `json:"family,omitempty"`      // ipv4 | ipv6
	CCAlgo       string `json:"cc_algo,omitempty"`     // 内核拥塞控制算法（如 bbr / cubic / reno）；空表示系统未提供
	Retransmits  *int64 `json:"retransmits,omitempty"` // 发端 TCP_INFO 重传增量；nil 表示系统未提供
	BytesSent    int64  `json:"bytes_sent,omitempty"`  // 中继转发字节数（可选）
}

// BandwidthDirectionResult 描述单一方向（去程 A→B 或回程 B→A）的完整测速结果。
type BandwidthDirectionResult struct {
	Direction        string                     `json:"direction"` // forward | reverse
	SenderHostID     string                     `json:"sender_host_id"`
	SenderName       string                     `json:"sender_name,omitempty"`
	ReceiverHostID   string                     `json:"receiver_host_id"`
	ReceiverName     string                     `json:"receiver_name,omitempty"`
	Status           string                     `json:"status"`                      // pending | running | completed | cancelled | failed
	DurationMs       int64                      `json:"duration_ms"`                 // 实际有效传输耗时（毫秒）
	HandshakeMs      float64                    `json:"handshake_ms,omitempty"`      // 建连与 TLS 握手耗时（毫秒）
	Bytes            int64                      `json:"bytes"`                       // 接收端确认的有效载荷字节数
	AvgMbps          float64                    `json:"avg_mbps"`                    // 平均有效吞吐（Mbps）
	PeakMbps         float64                    `json:"peak_mbps"`                   // 峰值区间吞吐（Mbps）
	CCAlgo           string                     `json:"cc_algo,omitempty"`           // TCP 主发送端流控策略
	Retransmits      *int64                     `json:"retransmits,omitempty"`       // TCP 主发送端重传数
	Segments         []BandwidthSegmentTCPStats `json:"segments,omitempty"`          // TCP 模式：直连 1 段，中继 2 段
	SentBytes        int64                      `json:"sent_bytes,omitempty"`        // UDP 发端实际发出载荷字节（含自定义头）
	SendMbps         float64                    `json:"send_mbps,omitempty"`         // UDP 发端实际发送速率（Mbps）
	SentPackets      int64                      `json:"sent_packets,omitempty"`      // UDP 发端成功发包数
	RecvPackets      int64                      `json:"recv_packets,omitempty"`      // UDP 收端去重接收包数
	LostPackets      int64                      `json:"lost_packets,omitempty"`      // UDP 丢失包数
	LossPct          *float64                   `json:"loss_pct,omitempty"`          // UDP 丢包率（%）；发包数为 0 时为 nil
	OutOfOrder       int64                      `json:"out_of_order,omitempty"`      // UDP 乱序包数
	DuplicatePackets int64                      `json:"duplicate_packets,omitempty"` // UDP 重复包数
	JitterMs         *float64                   `json:"jitter_ms,omitempty"`         // UDP RFC 3550 抖动（ms）
	BudgetReached    bool                       `json:"budget_reached,omitempty"`    // 是否触及阶段安全流量上限提前结束
	Intervals        []BandwidthIntervalPoint   `json:"intervals,omitempty"`         // 每秒速率变化序列
	Error            string                     `json:"error,omitempty"`
}

// BandwidthTestResult 描述一次完整双向单线程 Agent TLS / UDP 带宽测量任务的状态与结果。
type BandwidthTestResult struct {
	TestID         string                    `json:"test_id"`
	SourceHostID   string                    `json:"source_host_id"`
	SourceHostName string                    `json:"source_host_name,omitempty"`
	TargetHostID   string                    `json:"target_host_id"`
	TargetHostName string                    `json:"target_host_name,omitempty"`
	Protocol       string                    `json:"protocol"`              // tcp | udp
	TargetMbps     int                       `json:"target_mbps,omitempty"` // UDP 目标发包码率（Mbps）
	RouteMode      string                    `json:"route_mode"`            // direct | relay
	RelayHostID    string                    `json:"relay_host_id,omitempty"`
	RelayHostName  string                    `json:"relay_host_name,omitempty"`
	RelayIATA      string                    `json:"relay_iata,omitempty"`
	DirectFamily   string                    `json:"direct_family,omitempty"` // 直连实际协议族 ipv4 | ipv6
	SegmentAFamily string                    `json:"segment_a_family,omitempty"`
	SegmentBFamily string                    `json:"segment_b_family,omitempty"`
	DurationSec    int                       `json:"duration_sec"`             // 每方向设定时长：10 | 30 | 60
	Status         string                    `json:"status"`                   // running | completed | cancelled | failed
	CurrentPhase   string                    `json:"current_phase,omitempty"`  // forward | reverse | done
	CurrentSecond  int                       `json:"current_second,omitempty"` // 当前阶段已进行秒数
	TotalBytes     int64                     `json:"total_bytes"`              // 双向有效载荷总消耗（字节）
	RelayBytes     int64                     `json:"relay_bytes,omitempty"`    // 中继总转发字节（仅中继模式）
	Forward        *BandwidthDirectionResult `json:"forward,omitempty"`        // 去程：Source -> Target
	Reverse        *BandwidthDirectionResult `json:"reverse,omitempty"`        // 回程：Target -> Source
	Error          string                    `json:"error,omitempty"`
	StartedAt      time.Time                 `json:"started_at"`
	FinishedAt     *time.Time                `json:"finished_at,omitempty"`
}
