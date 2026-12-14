package model

import (
	"encoding/binary"
	"math"
	"sort"
	"time"
)

// ProbeProtocol 定义三种网络探测协议。
type ProbeProtocol string

const (
	ProbeTLS  ProbeProtocol = "tls"  // Agent 间 mTLS 隧道内真连接延迟 + 建连拆解
	ProbeTCP  ProbeProtocol = "tcp"  // TCPing 端口握手延迟与丢包
	ProbeICMP ProbeProtocol = "icmp" // ICMP Echo 延迟与回包丢失率
)

// ProbeRouteMode 定义直连或经已纳管可信中继 C 的对比路线。
type ProbeRouteMode string

const (
	RouteDirect ProbeRouteMode = "direct"
	RouteRelay  ProbeRouteMode = "relay"
)

// NetProbeTarget 定义一条有向网络探测任务（源 -> 目标）。
type NetProbeTarget struct {
	StoredUpdate      time.Time `json:"-"` // 元库目标更新时间，用于核验早期未记录 TCP 端口的路由
	FromChinaTemplate bool      `json:"-"` // 仅供控制面识别模板归属，不接受客户端指定。
	LegacyProbe       bool      `json:"-"` // 旧库中没有归属信息的目标。

	ID            string         `json:"id"`
	Name          string         `json:"name"`
	SourceHostID  string         `json:"source_host_id"`
	TargetHostID  string         `json:"target_host_id,omitempty"` // 目标为已纳管主机时填写
	TargetAddr    string         `json:"target_addr"`              // 目标域名或 IP
	TargetPort    int            `json:"target_port,omitempty"`    // TCP/TLS 端口
	Protocol      ProbeProtocol  `json:"protocol"`
	AcceptRST     bool           `json:"accept_rst,omitempty"` // 仅 TCPing 有效：收到对端 TCP RST (ECONNREFUSED) 时也计入有效 RTT（默认关闭）
	AddressFamily string         `json:"address_family"`       // ipv4 | ipv6
	RouteMode     ProbeRouteMode `json:"route_mode"`           // direct | relay
	RelayHostID   string         `json:"relay_host_id,omitempty"`
	Category      string         `json:"category"` // global | china_isp | mesh | custom
	Region        string         `json:"region,omitempty"`
	IATA          string         `json:"iata,omitempty"`
	ISP           string         `json:"isp,omitempty"`
	// 三周期解耦：发包周期、汇总上报周期、原始散点留存天
	SendIntervalSec int  `json:"send_interval_sec"` // 默认 5s
	ReportPeriodSec int  `json:"report_period_sec"` // 默认 15s 或 30s
	PacketsPerRound int  `json:"packets_per_round"` // 默认 5~10
	TimeoutMs       int  `json:"timeout_ms"`        // 默认 2000
	Enabled         bool `json:"enabled"`
}

// NetProbeSample 表示单轮网络探测汇总（杜绝 Prometheus 128 label 基数爆炸）。
type NetProbeSample struct {
	TimestampMs int64          `json:"ts_ms"`
	TargetID    string         `json:"target_id"`
	SourceID    string         `json:"source_id"`
	TargetHost  string         `json:"target_host_id,omitempty"`
	TargetName  string         `json:"target_name"`
	Protocol    ProbeProtocol  `json:"protocol"`
	Family      string         `json:"family"`
	RouteMode   ProbeRouteMode `json:"route_mode"`
	RelayHostID string         `json:"relay_host_id,omitempty"`
	ResolvedIP  string         `json:"resolved_ip,omitempty"`
	LinkSummary string         `json:"link_summary,omitempty"` // 即时诊断展示本次直连或中继两段实际选用的协议与决策依据

	// 样本统计与覆盖度
	SentCount    int     `json:"sent_count"`
	SuccessCount int     `json:"success_count"`
	TimeoutCount int     `json:"timeout_count"`
	Reconnects   int     `json:"reconnects,omitempty"`
	LossPct      float64 `json:"loss_pct"`    // ICMP 丢包率 / TCP&TLS 应用超时失败率 [0, 100]
	AvailPct     float64 `json:"avail_pct"`   // [0, 100]
	StatusCode   string  `json:"status_code"` // ok | degraded | timeout | icmp_unavailable | dns_error

	// RTT 毫秒统计（使用发起端单调时钟）
	MinMs    float64 `json:"min_ms"`
	MeanMs   float64 `json:"mean_ms"`
	P50Ms    float64 `json:"p50_ms"`
	MaxMs    float64 `json:"max_ms"`
	P95Ms    float64 `json:"p95_ms"`
	StdDevMs float64 `json:"stddev_ms"`
	M2       float64 `json:"m2"` // Welford 二阶矩，供跨窗口精确合并标准差

	// TLS 冷建连拆解与中继自身排队附加耗时（毫秒，-1 表示本轮复用长连接未冷建连）
	DNSMs        float64 `json:"dns_ms"`
	TCPConnectMs float64 `json:"tcp_connect_ms"`
	TLSHandMs    float64 `json:"tls_handshake_ms"`
	RelayQueueMs float64 `json:"relay_queue_ms"` // 经 C 中继时 C 上单调时钟测得的排队参考耗时
	CarrierWarm  bool    `json:"carrier_warm"`   // 标记承载连接是否已预热

	// 可选紧凑原始采样 BLOB（版本号 1 + uint32 微秒，0xFFFFFFFF 表示超时，彻底杜绝 uint16 65.5ms 溢出）
	RawSamplesBlob []byte `json:"raw_samples_blob,omitempty"`
	// 解码后的单次原始采样毫秒切片（-1 表示该次发包超时），供 SmokePing 散点烟雾图与等宽分桶直方图直接渲染
	RawSamplesMs []float64 `json:"raw_samples_ms,omitempty"`
	// 可合并对数直方图桶计数（32 桶覆盖 0.1ms ~ 10s，供任意时间范围精准合并求 P95）
	HistBuckets []uint32 `json:"hist_buckets,omitempty"`
}

// RelayRouteRule 描述两个纳管节点之间的全局中继路由策略。
// 规则按规范化无向节点对 (HostAID < HostBID) 唯一绑定，全系统双向生效（A ↔ B 均经 RelayHostID 转发），
// 生效后锁定为单跳中继，禁止叠加二级/多级中继。
// SegmentAFamily 控制 HostA ↔ Relay 段协议策略，SegmentBFamily 控制 HostB ↔ Relay 段协议策略（均默认 auto）。
type RelayRouteRule struct {
	ID                      string           `json:"id"`
	HostAID                 string           `json:"host_a_id"`
	HostAName               string           `json:"host_a_name,omitempty"`
	HostAIATA               string           `json:"host_a_iata,omitempty"`
	HostBID                 string           `json:"host_b_id"`
	HostBName               string           `json:"host_b_name,omitempty"`
	HostBIATA               string           `json:"host_b_iata,omitempty"`
	RelayHostID             string           `json:"relay_host_id"`
	RelayName               string           `json:"relay_name,omitempty"`
	RelayIATA               string           `json:"relay_iata,omitempty"`
	RelayOnline             bool             `json:"relay_online,omitempty"`
	SegmentAFamily          TransferIPFamily `json:"segment_a_family,omitempty"`           // HostA ↔ Relay：auto(默认) | ipv4 | ipv6
	SegmentBFamily          TransferIPFamily `json:"segment_b_family,omitempty"`           // HostB ↔ Relay：auto(默认) | ipv4 | ipv6
	SegmentAEffectiveFamily TransferIPFamily `json:"segment_a_effective_family,omitempty"` // 当前实际评估协议族：ipv4 | ipv6
	SegmentBEffectiveFamily TransferIPFamily `json:"segment_b_effective_family,omitempty"` // 当前实际评估协议族：ipv4 | ipv6
	DirectMs                float64          `json:"direct_ms,omitempty"`                  // 未中继直连参考/实测延迟（ms）
	RelayMs                 float64          `json:"relay_ms,omitempty"`                   // 中继后端到端参考/实测延迟（ms）
	SegmentAMs              float64          `json:"segment_a_ms,omitempty"`               // 段 1 参考延迟（ms）
	SegmentBMs              float64          `json:"segment_b_ms,omitempty"`               // 段 2 参考延迟（ms）
	Enabled                 bool             `json:"enabled"`
	CreatedAt               time.Time        `json:"created_at"`
	UpdatedAt               time.Time        `json:"updated_at"`
}

// FamilyForHost 返回规则中指定端点（HostA 或 HostB）与中继节点之间的链路协议策略（默认 auto）。
func (r RelayRouteRule) FamilyForHost(hostID string) TransferIPFamily {
	switch hostID {
	case r.HostAID:
		if f, ok := NormalizeTransferIPFamily(r.SegmentAFamily); ok {
			return f
		}
	case r.HostBID:
		if f, ok := NormalizeTransferIPFamily(r.SegmentBFamily); ok {
			return f
		}
	}
	return TransferIPAuto
}

// CanonicalHostPair 返回规范化排序后的无向节点对 (minID, maxID)。
func CanonicalHostPair(a, b string) (string, string) {
	if a <= b {
		return a, b
	}
	return b, a
}

// RelayRuleID 生成无向节点对的确定性全局中继规则 ID。
func RelayRuleID(a, b string) string {
	x, y := CanonicalHostPair(a, b)
	return "relay_" + x + "__" + y
}

// 32 个对数分布直方图边界（单位：毫秒），兼顾局域网 0.2ms 到跨洋劣化 10,000ms。
var HistBoundsMs = [32]float64{
	0.2, 0.5, 1, 2, 5, 10, 15, 20,
	30, 40, 50, 65, 80, 100, 120, 140,
	160, 180, 200, 230, 260, 300, 350, 400,
	500, 650, 800, 1000, 1500, 2500, 5000, math.MaxFloat64,
}

// EncodeRawSamplesUs 将一组 RTT（毫秒，<0 视为超时）编码为 v1 uint32 微秒 BLOB。
func EncodeRawSamplesUs(rttsMs []float64) []byte {
	if len(rttsMs) == 0 {
		return nil
	}
	buf := make([]byte, 1+len(rttsMs)*4)
	buf[0] = 1 // codec version 1: uint32 microseconds
	for i, ms := range rttsMs {
		var v uint32 = 0xFFFFFFFF
		if ms >= 0 && !math.IsNaN(ms) {
			us := math.Round(ms * 1000.0)
			if us < 0 {
				us = 0
			}
			if us >= float64(0xFFFFFFFE) {
				v = 0xFFFFFFFE
			} else {
				v = uint32(us)
			}
		}
		binary.LittleEndian.PutUint32(buf[1+i*4:], v)
	}
	return buf
}

// DecodeRawSamplesMs 解码 v1 BLOB 为毫秒切片（超时返回 -1）。
func DecodeRawSamplesMs(blob []byte) []float64 {
	if len(blob) < 5 || blob[0] != 1 || (len(blob)-1)%4 != 0 {
		return nil
	}
	n := (len(blob) - 1) / 4
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		v := binary.LittleEndian.Uint32(blob[1+i*4:])
		if v == 0xFFFFFFFF {
			out[i] = -1
		} else {
			out[i] = float64(v) / 1000.0
		}
	}
	return out
}

// AddSampleToHist 将单个合法毫秒延迟样本归入对应 32 桶直方图，确保精确模式回退近似模式时绝不漏计前半段样本。
func AddSampleToHist(buckets []uint32, ms float64) {
	if len(buckets) == 0 || math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 {
		return
	}
	idx := sort.SearchFloat64s(HistBoundsMs[:], ms)
	if idx >= len(buckets) {
		idx = len(buckets) - 1
	}
	buckets[idx]++
}

// BuildHistBuckets 根据成功 RTT（毫秒）构建 32 桶可合并直方图。
func BuildHistBuckets(successMs []float64) []uint32 {
	buckets := make([]uint32, len(HistBoundsMs))
	for _, ms := range successMs {
		AddSampleToHist(buckets, ms)
	}
	return buckets
}

// EncodeHistBuckets 将 32 桶直方图编码为紧凑稀疏 varint BLOB（v1: 0x01 + [idx(1B) + count(uvarint)]...）。
// 若所有桶均为 0 返回 nil，相比 JSON 文本节省约 85%~92% 磁盘占用。
func EncodeHistBuckets(buckets []uint32) []byte {
	if len(buckets) == 0 {
		return nil
	}
	limit := len(buckets)
	if limit > len(HistBoundsMs) {
		limit = len(HistBoundsMs)
	}
	nonZero := 0
	for i := 0; i < limit; i++ {
		if buckets[i] > 0 {
			nonZero++
		}
	}
	if nonZero == 0 {
		return nil
	}
	buf := make([]byte, 0, 1+nonZero*3)
	buf = append(buf, 1) // version 1
	var tmp [binary.MaxVarintLen64]byte
	for i := 0; i < limit; i++ {
		if buckets[i] == 0 {
			continue
		}
		buf = append(buf, byte(i))
		n := binary.PutUvarint(tmp[:], uint64(buckets[i]))
		buf = append(buf, tmp[:n]...)
	}
	return buf
}

// DecodeHistBuckets 解码紧凑稀疏 varint 直方图 BLOB 为 32 桶切片；空或非法输入返回 nil。
func DecodeHistBuckets(blob []byte) []uint32 {
	if len(blob) < 3 || blob[0] != 1 {
		return nil
	}
	out := make([]uint32, len(HistBoundsMs))
	pos := 1
	hasAny := false
	for pos < len(blob) {
		idx := int(blob[pos])
		pos++
		if pos >= len(blob) {
			return nil
		}
		v, n := binary.Uvarint(blob[pos:])
		if n <= 0 {
			return nil
		}
		pos += n
		if idx < len(out) {
			if v > math.MaxUint32 {
				v = math.MaxUint32
			}
			out[idx] += uint32(v)
			if v > 0 {
				hasAny = true
			}
		}
	}
	if !hasAny {
		return nil
	}
	return out
}

// MergeHistBuckets 将 src 直方图累加合并入 dst（自动按 32 桶初始化 dst），返回合并后的切片。
func MergeHistBuckets(dst, src []uint32) []uint32 {
	if len(src) == 0 {
		return dst
	}
	if len(dst) < len(HistBoundsMs) {
		next := make([]uint32, len(HistBoundsMs))
		copy(next, dst)
		dst = next
	}
	limit := len(src)
	if limit > len(dst) {
		limit = len(dst)
	}
	for i := 0; i < limit; i++ {
		if src[i] == 0 {
			continue
		}
		sum := uint64(dst[i]) + uint64(src[i])
		if sum > math.MaxUint32 {
			dst[i] = math.MaxUint32
		} else {
			dst[i] = uint32(sum)
		}
	}
	return dst
}

// QuantileFromHist 从合并后的直方图估算任意分位（如 q=0.95）。
func QuantileFromHist(buckets []uint32, q float64) float64 {
	return QuantileFromHistClamped(buckets, q, 0, 0)
}

// QuantileFromHistClamped 在真实观测区间 [minV, maxV] 约束下从直方图估算分位，
// 防止粗粒度直方图桶上界插值产生 P95 > MaxMs 或 P95 < MinMs 的数学失真。
func QuantileFromHistClamped(buckets []uint32, q, minV, maxV float64) float64 {
	var total uint64
	for _, c := range buckets {
		total += uint64(c)
	}
	if total == 0 {
		return 0
	}
	if q <= 0 {
		q = 0
	} else if q >= 1 {
		q = 1
	}
	target := float64(total) * q
	var acc uint64
	var prev float64
	est := 0.0
	matched := false
	for i, c := range buckets {
		if i >= len(HistBoundsMs) {
			break
		}
		upper := HistBoundsMs[i]
		if upper == math.MaxFloat64 {
			if maxV > prev {
				upper = maxV
			} else {
				upper = 10000
			}
		}
		if float64(acc+uint64(c)) >= target && c > 0 {
			lo := prev
			hi := upper
			if minV > 0 && lo < minV {
				lo = minV
			}
			if maxV > 0 && hi > maxV {
				hi = maxV
			}
			if hi < lo {
				hi = lo
			}
			frac := (target - float64(acc)) / float64(c)
			if frac < 0 {
				frac = 0
			} else if frac > 1 {
				frac = 1
			}
			est = lo + frac*(hi-lo)
			matched = true
			break
		}
		acc += uint64(c)
		prev = upper
	}
	if !matched {
		est = prev
	}
	if maxV > 0 && est > maxV {
		est = maxV
	}
	if minV > 0 && est < minV {
		est = minV
	}
	return est
}

// ExactPercentiles 对原始成功 RTT 样本仅拷贝排序一次并批量返回多个分位（不修改入参顺序），
// 消除同时求 P50/P95 时的重复拷贝与排序开销。
func ExactPercentiles(vals []float64, qs ...float64) []float64 {
	out := make([]float64, len(qs))
	if len(vals) == 0 || len(qs) == 0 {
		return out
	}
	cp := make([]float64, 0, len(vals))
	for _, v := range vals {
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
			cp = append(cp, v)
		}
	}
	n := len(cp)
	if n == 0 {
		return out
	}
	sort.Float64s(cp)
	for i, q := range qs {
		if q <= 0 {
			out[i] = cp[0]
			continue
		}
		if q >= 1 {
			out[i] = cp[n-1]
			continue
		}
		idx := int(math.Ceil(float64(n)*q)) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= n {
			idx = n - 1
		}
		out[i] = cp[idx]
	}
	return out
}

// ExactPercentile 对原始成功 RTT 样本计算精确分位（不修改入参顺序），保证严格满足 Min <= P <= Max。
func ExactPercentile(vals []float64, q float64) float64 {
	res := ExactPercentiles(vals, q)
	if len(res) == 0 {
		return 0
	}
	return res[0]
}

// ComputeSampleP50 为单条探测采样计算真实 P50 中位数，优先由原始成功样本精确计算，
// 其次由可合并直方图在 [MinMs, MaxMs] 内估算，最后兜底回退 MeanMs，严格保证 Min <= P50 <= P95 <= Max。
func ComputeSampleP50(s *NetProbeSample) float64 {
	if s == nil || s.StatusCode == "icmp_unavailable" || (s.SuccessCount <= 0 && len(s.RawSamplesMs) == 0) {
		return 0
	}
	var p50 float64
	if len(s.RawSamplesMs) > 0 {
		p50 = ExactPercentile(s.RawSamplesMs, 0.50)
	}
	if p50 <= 0 && len(s.HistBuckets) > 0 {
		p50 = QuantileFromHistClamped(s.HistBuckets, 0.50, s.MinMs, s.MaxMs)
	}
	if p50 <= 0 {
		p50 = s.MeanMs
	}
	if s.P95Ms > 0 && p50 > s.P95Ms {
		p50 = s.P95Ms
	}
	if s.MaxMs > 0 && p50 > s.MaxMs {
		p50 = s.MaxMs
	}
	if s.MinMs > 0 && p50 > 0 && p50 < s.MinMs {
		p50 = s.MinMs
	}
	return math.Round(p50*100) / 100
}
