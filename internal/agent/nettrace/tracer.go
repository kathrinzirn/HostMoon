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
	BackendUDPRecvErr  = "udp_recverr"
	BackendUDPMatch    = "udp_icmp_match"
	BackendICMPRecvErr = "icmp_recverr"
	BackendICMPRaw     = "icmp_raw"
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

// ProbeCapabilities 保留旧版能力上报的语义，只返回 IPv4 和 IPv6 的 TCP 追踪后端。
func ProbeCapabilities() (v4Backend, v6Backend string) {
	return probeCapabilitiesPlatform()
}

// ProbeTraceProtocols 逐地址族试开实际探测所需的套接字和选项，不发送探测包。
func ProbeTraceProtocols() (v4, v6 []string) {
	tcp4, tcp6 := ProbeCapabilities()
	protocols := func(isV6 bool, tcpBackend string) []string {
		var available []string
		if tcpBackend != "" && tcpBackend != BackendUnsupported {
			available = append(available, "tcp")
		}
		for _, method := range []string{"udp", "icmp"} {
			if probeDatagramBackend(method, isV6) != BackendUnsupported {
				available = append(available, method)
			}
		}
		return available
	}
	return protocols(false, tcp4), protocols(true, tcp6)
}

// Run 执行一次内置纯 Go 路由追踪，受调用方 ctx 与参数硬上限约束。
func Run(ctx context.Context, req protocol.TraceRouteReq) protocol.TraceRouteResp {
	resp := protocol.TraceRouteResp{
		RequestID: req.RequestID,
		Protocol:  strings.ToLower(strings.TrimSpace(req.Protocol)),
	}
	switch resp.Protocol {
	case "":
		resp.Protocol = "tcp"
	case "tcp", "udp", "icmp":
	default:
		resp.Error = fmt.Sprintf("不支持的路由追踪协议 %q，仅支持 TCP、UDP、ICMP", req.Protocol)
		return resp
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
	if resp.Protocol == "icmp" {
		port = 0
	} else if port < 1 || port > 65535 {
		resp.Error = fmt.Sprintf("请填写路由追踪目标 %s 端口（1–65535）", strings.ToUpper(resp.Protocol))
		return resp
	}
	if err := ctx.Err(); err != nil {
		resp.Error = "路由追踪已取消或超时: " + err.Error()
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

	if resp.Protocol == "tcp" {
		v4Cap, v6Cap := ProbeCapabilities()
		resp.Backend = v4Cap
		if isV6 {
			resp.Backend = v6Cap
		}
	} else {
		resp.Backend = probeDatagramBackend(resp.Protocol, isV6)
	}
	if resp.Backend == "" || resp.Backend == BackendUnsupported {
		resp.Error = fmt.Sprintf("此节点当前不支持 %s %s 路由追踪", strings.ToUpper(family), strings.ToUpper(resp.Protocol))
		return resp
	}

	dstIP, err := resolveTargetIP(ctx, target, isV6)
	if err != nil {
		resp.Error = fmt.Sprintf("解析目标地址失败: %v", err)
		return resp
	}
	resp.ResolvedIP = dstIP.String()

	timeout := time.Duration(timeoutMs) * time.Millisecond
	if resp.Protocol != "tcp" {
		return runDatagramTrace(ctx, resp, dstIP, port, isV6, maxHops, queries, timeout)
	}
	return runTracePlatform(ctx, req.RequestID, dstIP, port, isV6, maxHops, queries, timeout, resp.Backend)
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
	timeouts := 0
	for q := 0; q < queries; q++ {
		if ctx.Err() != nil {
			break
		}
		if q >= silentHopEarlyStopAfter && len(hop.Probes) == 0 {
			break
		}
		if p, ok := probeOne(ttl); ok {
			hop.Probes = append(hop.Probes, p)
		} else if ctx.Err() == nil {
			timeouts++
		}
	}
	// 取消或发送失败时不把尚未完成的探测记成丢包；已收到的回包仍保留。
	hop.Timeout = len(hop.Probes) == 0 && timeouts >= min(queries, silentHopEarlyStopAfter)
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
			if !h.Timeout && len(h.Probes) == 0 {
				continue
			}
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

// finalizeTraceResp 保留现有 TCP 后端的汇总入口。
func finalizeTraceResp(reqID, resolvedIP, backend string, hops []protocol.TraceRawHop) protocol.TraceRouteResp {
	return finalizeTraceHops(protocol.TraceRouteResp{
		RequestID:  reqID,
		ResolvedIP: resolvedIP,
		Protocol:   "tcp",
		Backend:    backend,
	}, hops)
}

// finalizeTraceHops 只在明确到达终点时截断并填写 FinalRTTMs。
// 裁掉末尾连续无响应的静默跳，保留中间的静默跳。
func finalizeTraceHops(resp protocol.TraceRouteResp, hops []protocol.TraceRawHop) protocol.TraceRouteResp {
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
		if !isTraceICMPError(eeType, eeCode, false) {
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
	if !isTraceICMPError(eeType, eeCode, true) {
		return nil, false, false
	}
	if len(data) < 40 {
		return nil, false, false
	}
	ip := make(net.IP, 16)
	copy(ip, data[24:40])
	if ip.IsUnspecified() || ip.To4() != nil {
		return nil, false, false
	}
	return ip, true, true
}

// 只采纳传输中 TTL/HopLimit 耗尽、目的不可达和 IPv6 Packet Too Big。
func isTraceICMPError(typ, code byte, isV6 bool) bool {
	if isV6 {
		return (typ == 3 && code == 0) || typ == 1 || (typ == 2 && code == 0)
	}
	return (typ == 11 && code == 0) || typ == 3
}

// 部分 IPv4 套接字保留外层 IP 头。IPv6 接口始终从 ICMPv6 头开始。
func icmpMessage(pkt []byte, isV6 bool) []byte {
	if !isV6 && len(pkt) > 0 && pkt[0]>>4 == 4 {
		ihl := int(pkt[0]&0x0f) * 4
		if ihl < 20 || len(pkt) < ihl {
			return nil
		}
		pkt = pkt[ihl:]
	}
	if len(pkt) < 8 {
		return nil
	}
	return pkt
}

// parseICMPQuote 提取 ICMP 错误引用的原包。返回值借用接收缓冲区，须在下一次读取前完成匹配。
func parseICMPQuote(msg []byte, isV6 bool, wantProto byte) (src, dst net.IP, transport []byte) {
	if len(msg) < 8 || !isTraceICMPError(msg[0], msg[1], isV6) {
		return nil, nil, nil
	}
	orig := msg[8:]
	if !isV6 {
		if len(orig) < 20 || orig[0]>>4 != 4 || orig[9] != wantProto {
			return nil, nil, nil
		}
		ihl := int(orig[0]&0x0f) * 4
		if ihl < 20 || len(orig) < ihl || binary.BigEndian.Uint16(orig[6:8])&0x1fff != 0 {
			return nil, nil, nil
		}
		return orig[12:16], orig[16:20], orig[ihl:]
	}
	if len(orig) < 40 || orig[0]>>4 != 6 {
		return nil, nil, nil
	}
	next, off := orig[6], 40
	// 有界遍历扩展头，丢弃截断引用和非首片分片。
	for step := 0; next != wantProto; step++ {
		if step >= 8 || len(orig) < off+8 {
			return nil, nil, nil
		}
		var size int
		switch next {
		case 0, 43, 60: // Hop-by-Hop, Routing, Destination Options
			size = (int(orig[off+1]) + 1) * 8
		case 44: // Fragment
			if binary.BigEndian.Uint16(orig[off+2:off+4])>>3 != 0 {
				return nil, nil, nil
			}
			size = 8
		case 51: // Authentication Header
			size = (int(orig[off+1]) + 2) * 4
		default:
			return nil, nil, nil
		}
		if len(orig) < off+size {
			return nil, nil, nil
		}
		next = orig[off]
		off += size
	}
	return orig[8:24], orig[24:40], orig[off:]
}

func parseICMPEmbeddedTCP(pkt []byte, isV6 bool) (srcIP, dstIP net.IP, srcPort, dstPort uint16, ok bool) {
	srcIP, dstIP, tcp := parseICMPQuote(icmpMessage(pkt, isV6), isV6, 6)
	if len(tcp) < 4 {
		return nil, nil, 0, 0, false
	}
	return srcIP, dstIP, binary.BigEndian.Uint16(tcp[:2]), binary.BigEndian.Uint16(tcp[2:4]), true
}

func parseICMPv4EmbeddedTCP(pkt []byte) (net.IP, net.IP, uint16, uint16, bool) {
	return parseICMPEmbeddedTCP(pkt, false)
}

func parseICMPv6EmbeddedTCP(pkt []byte) (net.IP, net.IP, uint16, uint16, bool) {
	return parseICMPEmbeddedTCP(pkt, true)
}
