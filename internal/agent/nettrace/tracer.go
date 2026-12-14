package nettrace

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"hostmoon/pkg/protocol"
)

const (
	BackendTCPRawICMP  = "tcp_raw_icmp"
	BackendTCPRecvErr  = "tcp_recverr"
	BackendICMPMatch   = "icmp_match"
	BackendUnsupported = "unsupported"

	defaultTraceMaxHops     = 24
	minTraceMaxHops         = 8
	maxTraceMaxHops         = 36
	defaultTraceQueries     = 3
	minTraceQueries         = 1
	maxTraceQueries         = 4
	defaultTraceTimeoutMs   = 900
	minTraceTimeoutMs       = 300
	maxTraceTimeoutMs       = 3000
	traceBatchSize          = 6
	silentCheckThreshold    = 8
	silentHopEarlyStopAfter = 2
)

// ProbeCapabilities 返回本节点针对 IPv4 和 IPv6 各自实际可用的内置路由追踪后端。
func ProbeCapabilities() (v4Backend, v6Backend string) {
	return probeCapabilitiesPlatform()
}

// Run 执行一次内置纯 Go 路由追踪，受调用方 ctx 与参数硬上限约束。
func Run(ctx context.Context, req protocol.TraceRouteReq) protocol.TraceRouteResp {
	resp := protocol.TraceRouteResp{
		RequestID: req.RequestID,
		Protocol:  "tcp",
	}

	target := strings.TrimSpace(req.Target)
	if target == "" {
		resp.Error = "请填写路由追踪目标地址"
		return resp
	}
	family := strings.ToLower(strings.TrimSpace(req.Family))
	if family == "" {
		family = "ipv4"
	}
	if family != "ipv4" && family != "ipv6" {
		resp.Error = fmt.Sprintf("路由追踪地址族无效，收到 %q", req.Family)
		return resp
	}
	isV6 := family == "ipv6"

	port := req.Port
	if port < 1 || port > 65535 {
		resp.Error = "请填写路由追踪目标 TCP 端口（1–65535）"
		return resp
	}
	maxHops := req.MaxHops
	if maxHops <= 0 {
		maxHops = defaultTraceMaxHops
	}
	if maxHops < minTraceMaxHops {
		maxHops = minTraceMaxHops
	}
	if maxHops > maxTraceMaxHops {
		maxHops = maxTraceMaxHops
	}
	queries := req.Queries
	if queries <= 0 {
		queries = defaultTraceQueries
	}
	if queries < minTraceQueries {
		queries = minTraceQueries
	}
	if queries > maxTraceQueries {
		queries = maxTraceQueries
	}
	timeoutMs := req.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = defaultTraceTimeoutMs
	}
	if timeoutMs < minTraceTimeoutMs {
		timeoutMs = minTraceTimeoutMs
	}
	if timeoutMs > maxTraceTimeoutMs {
		timeoutMs = maxTraceTimeoutMs
	}

	v4Cap, v6Cap := ProbeCapabilities()
	backend := v4Cap
	if isV6 {
		backend = v6Cap
	}
	resp.Backend = backend
	if backend == "" || backend == BackendUnsupported {
		resp.Error = fmt.Sprintf("此节点当前不支持 %s TCP 路由追踪", strings.ToUpper(family))
		return resp
	}

	dstIP, err := resolveTargetIP(ctx, target, isV6)
	if err != nil {
		resp.Error = fmt.Sprintf("解析目标地址失败: %v", err)
		return resp
	}
	resp.ResolvedIP = dstIP.String()

	return runTracePlatform(ctx, req.RequestID, dstIP, port, isV6, maxHops, queries, time.Duration(timeoutMs)*time.Millisecond, backend)
}

func resolveTargetIP(ctx context.Context, target string, isV6 bool) (net.IP, error) {
	if ip := net.ParseIP(target); ip != nil {
		if isV6 {
			if ip.To4() != nil {
				return nil, errors.New("IPv4 target provided for ipv6 trace")
			}
			return ip.To16(), nil
		}
		if ip4 := ip.To4(); ip4 != nil {
			return ip4, nil
		}
		return nil, errors.New("IPv6 target provided for ipv4 trace")
	}
	netType := "ip4"
	if isV6 {
		netType = "ip6"
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(rctx, netType, target)
	if err != nil || len(ips) == 0 {
		if err == nil {
			err = errors.New("no matching IP record")
		}
		return nil, err
	}
	if isV6 {
		return ips[0].To16(), nil
	}
	if ip4 := ips[0].To4(); ip4 != nil {
		return ip4, nil
	}
	return nil, errors.New("resolved address is not IPv4")
}

// probeRouteLocalIP 利用操作系统路由表查询到目标地址的出站本地源 IP（零网络发包），供四元组精确绑定。
func probeRouteLocalIP(dstIP net.IP, port int, isV6 bool) net.IP {
	network := "udp4"
	if isV6 {
		network = "udp6"
	}
	if port < 1 || port > 65535 {
		return nil
	}
	c, err := net.DialUDP(network, nil, &net.UDPAddr{IP: dstIP, Port: port})
	if err != nil {
		return nil
	}
	defer c.Close()
	if la, ok := c.LocalAddr().(*net.UDPAddr); ok && la.IP != nil && !la.IP.IsUnspecified() {
		return la.IP
	}
	return nil
}

// probeSingleHop 对单个 TTL 执行最多 queries 次探测。
// 若前 silentHopEarlyStopAfter 次（默认 2 次）均无任何回包，提前跳过第 3 次空等以加速穿透大段静默隧道；
// 只要收到过任意回包则跑满全部 queries 次，确保丢包率与多路径 RTT 统计准确。
func probeSingleHop(ctx context.Context, ttl, queries int, probeOne func(int) (protocol.TraceProbeResult, bool)) protocol.TraceRawHop {
	hop := protocol.TraceRawHop{TTL: ttl}
	for q := 0; q < queries; q++ {
		if ctx.Err() != nil {
			break
		}
		if q >= silentHopEarlyStopAfter && len(hop.Probes) == 0 {
			break
		}
		if p, ok := probeOne(ttl); ok {
			hop.Probes = append(hop.Probes, p)
		}
	}
	hop.Timeout = len(hop.Probes) == 0
	return hop
}

// runHopBatches 按批并发执行 1..maxHops 的路由探测，兼具“穿透长静默隧道”与“真黑洞早停”能力：
// 1. 每批并发探测 traceBatchSize(6) 个 TTL，遇 Reach=true 立刻停止；
// 2. 连续静默跳达到 silentCheckThreshold(8) 且尚未测到 maxHops 时，先发送 1 次 ttl=maxHops 终点哨兵探测：
//   - 若 maxHops 处有响应（终点可达或后面仍有活跃跳），则继续穿透所有静默段直至真正到达终点或 maxHops；
//   - 若 maxHops 处同样无响应，才判定为真黑洞提前终止，避免误杀国内教育网/MPLS 连续 7~13 跳静默隧道。
func runHopBatches(ctx context.Context, maxHops, queries int, probeOne func(int) (protocol.TraceProbeResult, bool)) []protocol.TraceRawHop {
	allHops := make([]protocol.TraceRawHop, 0, maxHops)
	consecutiveSilent := 0
	sentinelChecked := false
	sentinelAlive := false

	for ttlStart := 1; ttlStart <= maxHops; ttlStart += traceBatchSize {
		if ctx.Err() != nil {
			break
		}
		ttlEnd := ttlStart + traceBatchSize - 1
		if ttlEnd > maxHops {
			ttlEnd = maxHops
		}
		batchLen := ttlEnd - ttlStart + 1
		batchRes := make([]protocol.TraceRawHop, batchLen)

		var wg sync.WaitGroup
		for i := 0; i < batchLen; i++ {
			ttl := ttlStart + i
			wg.Add(1)
			go func(idx, hopTTL int) {
				defer wg.Done()
				batchRes[idx] = probeSingleHop(ctx, hopTTL, queries, probeOne)
			}(i, ttl)
		}
		wg.Wait()

		reached := false
		for _, h := range batchRes {
			allHops = append(allHops, h)
			if h.Timeout {
				consecutiveSilent++
			} else {
				consecutiveSilent = 0
			}
			for _, p := range h.Probes {
				if p.Reach {
					reached = true
					break
				}
			}
			if reached {
				break
			}
		}
		if reached || ttlEnd >= maxHops || ctx.Err() != nil {
			break
		}
		if consecutiveSilent >= silentCheckThreshold && !sentinelChecked {
			sentinelChecked = true
			if _, ok := probeOne(maxHops); ok {
				sentinelAlive = true
			} else {
				break
			}
		} else if sentinelChecked && !sentinelAlive && consecutiveSilent >= silentCheckThreshold {
			break
		}
	}
	return allHops
}

// finalizeTraceResp 根据按 TTL 排好序的原始跳汇总最终结果：
// 1. 仅当有明确 TCP 终点响应（Reach=true）时截断到首个到达跳并填写 FinalRTTMs；
// 2. 去掉末尾连续无响应的尾部静默跳，保留中间静默跳 *。
func finalizeTraceResp(reqID, resolvedIP, backend string, hops []protocol.TraceRawHop) protocol.TraceRouteResp {
	resp := protocol.TraceRouteResp{
		RequestID:  reqID,
		ResolvedIP: resolvedIP,
		Protocol:   "tcp",
		Backend:    backend,
	}
	cutIdx := len(hops)
	for i, h := range hops {
		var bestRTT float64
		reachedHere := false
		for _, p := range h.Probes {
			if p.Reach {
				reachedHere = true
				if p.RTTMs > 0 && (bestRTT == 0 || p.RTTMs < bestRTT) {
					bestRTT = p.RTTMs
				}
			}
		}
		if reachedHere {
			resp.Reached = true
			resp.FinalRTTMs = bestRTT
			cutIdx = i + 1
			break
		}
	}
	trimmed := hops[:cutIdx]
	// 若未到达终点，裁掉尾部多余的连续全超时跳（中间静默跳完整保留）
	if !resp.Reached {
		lastActive := -1
		for i, h := range trimmed {
			if !h.Timeout && len(h.Probes) > 0 {
				lastActive = i
			}
		}
		if lastActive >= 0 && lastActive+1 < len(trimmed) {
			trimmed = trimmed[:lastActive+1]
		}
	}
	resp.Hops = trimmed
	return resp
}

// --- 跨平台可单测的报文解析函数 ---

const (
	soEEOriginICMP  = 2
	soEEOriginICMP6 = 3
)

// parseLinuxSockExtendedErr 解析 Linux MSG_ERRQUEUE 控制消息数据（struct sock_extended_err + SO_EE_OFFENDER）。
// 严格核对 ICMP origin/type/code（仅接受传输中 TTL/HopLimit 超时、目的不可达、Packet Too Big），
// 任何 ICMP 错误回包均作为路由跳点（绝不单独判定 TCP 终点到达）。
func parseLinuxSockExtendedErr(data []byte, isV6 bool) (net.IP, bool, bool) {
	if len(data) < 16 {
		return nil, false, false
	}
	origin := data[4]
	eeType := data[5]
	eeCode := data[6]

	if !isV6 {
		if origin != soEEOriginICMP {
			return nil, false, false
		}
		// ICMPv4 Time Exceeded in transit (type=11, code=0) 或 Destination Unreachable (type=3)
		if !((eeType == 11 && eeCode == 0) || eeType == 3) {
			return nil, false, false
		}
		if len(data) < 24 {
			return nil, false, false
		}
		ip := make(net.IP, 4)
		copy(ip, data[20:24])
		if ip.IsUnspecified() {
			return nil, false, false
		}
		return ip, true, true
	}

	if origin != soEEOriginICMP6 {
		return nil, false, false
	}
	// ICMPv6 Hop Limit Exceeded (type=3, code=0) / Dest Unreachable (type=1) / Packet Too Big (type=2)
	if !((eeType == 3 && eeCode == 0) || eeType == 1 || eeType == 2) {
		return nil, false, false
	}
	if len(data) < 40 {
		return nil, false, false
	}
	ip := make(net.IP, 16)
	copy(ip, data[24:40])
	if ip.IsUnspecified() {
		return nil, false, false
	}
	return ip, true, true
}

// parseICMPv4EmbeddedTCP 从 ICMPv4（含或不含外层 IPv4 头）Time Exceeded (code=0) / Dest Unreachable 报文中，
// 提取引用的原始 TCP 完整四元组（origSrcIP, origDstIP, srcPort, dstPort），用于精准关联本机 TCP 探针。
func parseICMPv4EmbeddedTCP(pkt []byte) (srcIP, dstIP net.IP, srcPort, dstPort uint16, ok bool) {
	// RAW socket 及部分 DGRAM 接口会携带外层 IPv4 头（首字节高 4 位为 4）
	if len(pkt) >= 20 && (pkt[0]>>4) == 4 {
		ihl := int(pkt[0]&0x0f) * 4
		if ihl < 20 || len(pkt) <= ihl {
			return nil, nil, 0, 0, false
		}
		pkt = pkt[ihl:]
	}
	// ICMP 头 8 字节 + 原始 IPv4 头至少 20 字节 + 原始 TCP 头前 4 字节（srcPort + dstPort）
	if len(pkt) < 8+20+4 {
		return nil, nil, 0, 0, false
	}
	icmpType := pkt[0]
	icmpCode := pkt[1]
	if !((icmpType == 11 && icmpCode == 0) || icmpType == 3) {
		return nil, nil, 0, 0, false
	}
	origIP := pkt[8:]
	if (origIP[0] >> 4) != 4 {
		return nil, nil, 0, 0, false
	}
	origIHL := int(origIP[0]&0x0f) * 4
	if origIHL < 20 || len(origIP) < origIHL+4 {
		return nil, nil, 0, 0, false
	}
	// 丢弃非首片分片（IPv4 frag offset != 0）
	fragOff := binary.BigEndian.Uint16(origIP[6:8]) & 0x1fff
	if fragOff != 0 {
		return nil, nil, 0, 0, false
	}
	// 原始传输层协议必须是 TCP (6)
	if origIP[9] != 6 {
		return nil, nil, 0, 0, false
	}
	sip := make(net.IP, 4)
	copy(sip, origIP[12:16])
	dip := make(net.IP, 4)
	copy(dip, origIP[16:20])
	tcpHdr := origIP[origIHL:]
	srcPort = binary.BigEndian.Uint16(tcpHdr[0:2])
	dstPort = binary.BigEndian.Uint16(tcpHdr[2:4])
	return sip, dip, srcPort, dstPort, true
}

// parseICMPv6EmbeddedTCP 解析 ICMPv6 错误报文（Type 3 code 0 / Type 1 / Type 2）中引用的内层 IPv6 + 扩展头 + TCP 完整四元组。
// 有界遍历最多 8 个 IPv6 扩展头，丢弃截断引用和非首片分片。
func parseICMPv6EmbeddedTCP(pkt []byte) (srcIP, dstIP net.IP, srcPort, dstPort uint16, ok bool) {
	// ICMPv6 头 8 字节 + 内层固定 40 字节 IPv6 头 + 至少 4 字节 TCP 端口
	if len(pkt) < 8+40+4 {
		return nil, nil, 0, 0, false
	}
	icmpType := pkt[0]
	icmpCode := pkt[1]
	if !((icmpType == 3 && icmpCode == 0) || icmpType == 1 || icmpType == 2) {
		return nil, nil, 0, 0, false
	}
	orig := pkt[8:]
	if (orig[0] >> 4) != 6 {
		return nil, nil, 0, 0, false
	}
	nextHdr := orig[6]
	sip := make(net.IP, 16)
	copy(sip, orig[8:24])
	dip := make(net.IP, 16)
	copy(dip, orig[24:40])

	off := 40
	const maxExtHops = 8
	for step := 0; step < maxExtHops; step++ {
		if nextHdr == 6 { // TCP
			if len(orig) < off+4 {
				return nil, nil, 0, 0, false
			}
			srcPort = binary.BigEndian.Uint16(orig[off : off+2])
			dstPort = binary.BigEndian.Uint16(orig[off+2 : off+4])
			return sip, dip, srcPort, dstPort, true
		}
		switch nextHdr {
		case 0, 43, 60: // Hop-by-Hop, Routing, Destination Options
			if len(orig) < off+2 {
				return nil, nil, 0, 0, false
			}
			extLen := (int(orig[off+1]) + 1) * 8
			if extLen <= 0 || len(orig) < off+extLen {
				return nil, nil, 0, 0, false
			}
			nextHdr = orig[off]
			off += extLen
		case 44: // Fragment Header (8B)
			if len(orig) < off+8 {
				return nil, nil, 0, 0, false
			}
			// Fragment Offset 在高 13 位，非首片不含 TCP 端口直接丢弃
			fragOff := binary.BigEndian.Uint16(orig[off+2:off+4]) >> 3
			if fragOff != 0 {
				return nil, nil, 0, 0, false
			}
			nextHdr = orig[off]
			off += 8
		case 51: // Authentication Header (AH)
			if len(orig) < off+2 {
				return nil, nil, 0, 0, false
			}
			extLen := (int(orig[off+1]) + 2) * 4
			if extLen <= 0 || len(orig) < off+extLen {
				return nil, nil, 0, 0, false
			}
			nextHdr = orig[off]
			off += extLen
		default:
			return nil, nil, 0, 0, false
		}
	}
	return nil, nil, 0, 0, false
}
