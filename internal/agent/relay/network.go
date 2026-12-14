package relay

import (
	"net"

	"hostmoon/internal/agent/netprobe"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

// RelayBWMetricsHandler 在 bw_probe 中继桥接关闭两端连接前，上报两段出站 TCP 统计快照。
type RelayBWMetricsHandler func(msg protocol.RelayBWMetricsMsg)

type networkHandlers struct {
	onDirectBandwidth DirectDataHandler
	onRelayBWMetrics  RelayBWMetricsHandler
	onBWProbeAllowed  func() bool
}

// SetDirectBandwidthHandler 注入直连带宽测速（ALPNBandwidth）入站处理器。
func (s *InboundServer) SetDirectBandwidthHandler(h DirectDataHandler) {
	s.mu.Lock()
	s.onDirectBandwidth = h
	s.mu.Unlock()
}

// SetRelayBWMetricsHandler 注入 bw_probe 中继连接关闭前 TCP 指标上报回调。
func (s *InboundServer) SetRelayBWMetricsHandler(h RelayBWMetricsHandler) {
	s.mu.Lock()
	s.onRelayBWMetrics = h
	s.mu.Unlock()
}

// SetBWProbePolicyCheck 注入 bw_probe 票据的本机测速策略复核回调（与 A/B 准入策略一致）。
func (s *InboundServer) SetBWProbePolicyCheck(fn func() bool) {
	s.mu.Lock()
	s.onBWProbeAllowed = fn
	s.mu.Unlock()
}

func (s *InboundServer) handleNetworkConn(alpn string, conn net.Conn, peer pki.PeerIdentity) {
	if alpn == protocol.ALPNProbe {
		defer conn.Close()
		_ = netprobe.ServeEchoLoop(conn)
		return
	}
	s.mu.RLock()
	handler := s.onDirectBandwidth
	s.mu.RUnlock()
	s.handleDirectConn(conn, peer, handler)
}

func (h networkHandlers) measureRelay(slot *relaySlot, sid, rid string) func(toRespBytes, toInitBytes int64) {
	if h.onRelayBWMetrics == nil {
		return nil
	}
	initStart := netprobe.ReadTCPConnStats(slot.initConn)
	respStart := netprobe.ReadTCPConnStats(slot.respConn)
	initConn := slot.initConn
	respConn := slot.respConn
	return func(toRespBytes, toInitBytes int64) {
		initEnd := netprobe.ReadTCPConnStats(initConn)
		respEnd := netprobe.ReadTCPConnStats(respConn)
		msg := protocol.RelayBWMetricsMsg{
			SessionID:    sid,
			RelayHostID:  rid,
			ToInitCCAlgo: firstNonEmpty(initEnd.CCAlgo, initStart.CCAlgo),
			ToRespCCAlgo: firstNonEmpty(respEnd.CCAlgo, respStart.CCAlgo),
			ToInitBytes:  toInitBytes,
			ToRespBytes:  toRespBytes,
		}
		if initStart.HasRetrans && initEnd.HasRetrans {
			var d int64
			if initEnd.TotalRetrans >= initStart.TotalRetrans {
				d = int64(initEnd.TotalRetrans - initStart.TotalRetrans)
			}
			msg.ToInitRetrans = &d
		}
		if respStart.HasRetrans && respEnd.HasRetrans {
			var d int64
			if respEnd.TotalRetrans >= respStart.TotalRetrans {
				d = int64(respEnd.TotalRetrans - respStart.TotalRetrans)
			}
			msg.ToRespRetrans = &d
		}
		go h.onRelayBWMetrics(msg)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
