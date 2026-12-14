package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"strings"
	"time"

	"hostmoon/internal/agent/bandwidth"
	"hostmoon/internal/agent/netprobe"
	"hostmoon/internal/agent/nettrace"
	"hostmoon/pkg/model"
	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

func networkModule() agentModule {
	return agentModule{
		start:           (*agentRuntime).startNetwork,
		describe:        (*agentRuntime).describeNetwork,
		reconcileLocked: (*agentRuntime).reconcileNetProbesLocked,
		frames: map[protocol.MsgType]moduleFrame{
			protocol.MsgProbeNowReq:   (*agentRuntime).handleProbeNow,
			protocol.MsgBandwidthCtrl: (*agentRuntime).handleBandwidthControl,
			protocol.MsgTraceRouteReq: (*agentRuntime).handleTraceRoute,
		},
	}
}

type networkRuntime struct {
	probeSchedule *model.ProbeSchedule // 仅发布不可变快照
	bwEng         *bandwidth.Engine
	netSeq        uint64
	netProbeW     *workerHandle
	inFlightBW    int
}

func (rt *agentRuntime) startNetwork(_ context.Context) {
	rt.netEng = netprobe.NewEngine(rt.tlsCfg)
	rt.bwEng = bandwidth.NewEngine(func() *tls.Config {
		rt.mu.RLock()
		defer rt.mu.RUnlock()
		return rt.tlsCfg
	})
	rt.inbound.SetBWProbePolicyCheck(func() bool {
		rt.reloadPolicyIfChanged()
		return rt.isNetProbeAllowed() || rt.isOpsAllowed()
	})
	rt.bwEng.SetUDPBindResolver(rt.udpBindEndpoint)
	rt.inbound.SetDirectBandwidthHandler(func(conn net.Conn, peer pki.PeerIdentity) {
		rt.reloadPolicyIfChanged()
		if rt.isDraining() || !(rt.isNetProbeAllowed() || rt.isOpsAllowed()) {
			_ = conn.Close()
			return
		}
		rt.bwEng.HandleInboundConn(conn, peer)
	})
	rt.inbound.SetRelayBWMetricsHandler(func(msg protocol.RelayBWMetricsMsg) {
		rt.mu.RLock()
		sess := rt.sess
		rt.mu.RUnlock()
		if sess != nil {
			_ = rt.sendOneShot(sess, protocol.MsgRelayBWMetrics, msg)
		}
	})
}

func (*agentRuntime) describeNetwork(caps *model.HostCapabilities) {
	caps.ScheduledNetProbes = true
	caps.AdaptiveNetProbes = true
	caps.BandwidthOK = true
	caps.BandwidthUDPOK = true
	caps.TraceV4Backend, caps.TraceV6Backend = nettrace.ProbeCapabilities()
	caps.TraceV4Protocols, caps.TraceV6Protocols = nettrace.ProbeTraceProtocols()
}

func (rt *agentRuntime) isNetProbeAllowed() bool {
	rt.mu.RLock()
	cfgNet := rt.cfg.Modules.NetProbe
	pol := rt.policy
	rt.mu.RUnlock()
	if !cfgNet {
		return false
	}
	if pol != nil && !pol.MaxModules.NetProbe {
		return false
	}
	return true
}

func (rt *agentRuntime) handleProbeNow(sessCtx context.Context, stream net.Conn, payload []byte) {
	var req protocol.ProbeNowReq
	if err := json.Unmarshal(payload, &req); err != nil {
		return
	}
	// P1-5：严格遵守本地策略门禁；允许 ops-lite（Ops=true）响应控制面下发的 mTLS 节点间/中继诊断（ProbeTLS）
	canDiagTLS := req.Target.Protocol == model.ProbeTLS && rt.isOpsAllowed()
	if !rt.isNetProbeAllowed() && !canDiagTLS {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgProbeNowResp, protocol.ProbeNowResp{
			RequestID: req.RequestID, Error: "net_probe module disabled on this agent (local policy)",
		})
		return
	}
	if req.Target.ID == "responder" && req.RelayAddr != "" && req.RelayTicket != nil {
		var tk protocol.RelayTicket
		_ = json.Unmarshal(req.RelayTicket.Payload, &tk)
		err := rt.netEng.ServeRelayProbeResponder(sessCtx, req.RelayAddr, tk.RelayID, req.RelayTicket)
		errStr := ""
		if err != nil {
			errStr = err.Error()
		}
		_ = protocol.WriteJSONFrame(stream, protocol.MsgProbeNowResp, protocol.ProbeNowResp{RequestID: req.RequestID, Error: errStr})
		return
	}
	sm := rt.netEng.RunOnce(netprobe.WithBypassDNSCache(sessCtx), req.Target, req.PeerAddr, req.RelayAddr, req.RelayTicket)
	resp := protocol.ProbeNowResp{RequestID: req.RequestID, Sample: sm}
	switch sm.StatusCode {
	case "invalid_addr":
		resp.Error = "请配置探测目标地址和端口（1–65535）"
		if req.Target.Protocol == model.ProbeICMP {
			resp.Error = "请配置 ICMP 探测目标地址"
		}
	case "invalid_relay":
		resp.Error = "请检查中继地址、端口（1–65535）和会合票据"
	}
	_ = protocol.WriteJSONFrame(stream, protocol.MsgProbeNowResp, resp)
}

func (rt *agentRuntime) handleBandwidthControl(sessCtx context.Context, stream net.Conn, payload []byte) {
	var req protocol.BandwidthCtrlMsg
	if err := json.Unmarshal(payload, &req); err != nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgBandwidthCtrl, protocol.BandwidthCtrlMsg{
			Kind: "final", Error: "invalid bandwidth control payload: " + err.Error(),
		})
		return
	}
	// 中继节点 R 收到阶段撤销通知时，立即清理该 SessionID 的单边待配对中继槽（Astra P1-1）
	if req.Kind == "cancel_relay" {
		if rt.inbound != nil && req.SessionID != "" {
			rt.inbound.CancelPendingRelay(req.SessionID)
		}
		return
	}
	normProto := strings.ToLower(strings.TrimSpace(req.Protocol))
	if normProto == "" {
		normProto = "tcp"
	}
	rt.reloadPolicyIfChanged()
	if !rt.tryAcquireBWSlot() {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgBandwidthCtrl, protocol.BandwidthCtrlMsg{
			Kind: "final", TestID: req.TestID, SessionID: req.SessionID, Phase: req.Phase, Protocol: normProto,
			Error: "节点正在升级排空中，请稍后再试",
		})
		return
	}
	defer rt.releaseBWSlot()
	if !(rt.isNetProbeAllowed() || rt.isOpsAllowed()) {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgBandwidthCtrl, protocol.BandwidthCtrlMsg{
			Kind: "final", TestID: req.TestID, SessionID: req.SessionID, Phase: req.Phase, Protocol: normProto,
			Error: "该节点本地策略已禁用网络探测与运维模块，无法参与带宽测速",
		})
		return
	}
	if rt.bwEng == nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgBandwidthCtrl, protocol.BandwidthCtrlMsg{
			Kind: "final", TestID: req.TestID, SessionID: req.SessionID, Phase: req.Phase, Protocol: normProto,
			Error: "bandwidth engine unavailable",
		})
		return
	}
	rt.bwEng.HandleControlStream(sessCtx, stream, req)
}

func (rt *agentRuntime) handleTraceRoute(sessCtx context.Context, stream net.Conn, payload []byte) {
	var req protocol.TraceRouteReq
	if err := json.Unmarshal(payload, &req); err != nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgTraceRouteResp, protocol.TraceRouteResp{
			Error: "invalid trace route payload: " + err.Error(),
		})
		return
	}
	rt.reloadPolicyIfChanged()
	if !rt.isNetProbeAllowed() {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgTraceRouteResp, protocol.TraceRouteResp{
			RequestID: req.RequestID,
			Error:     "net_probe module disabled on this agent (local policy)",
		})
		return
	}
	tctx, cancel := context.WithTimeout(sessCtx, 45*time.Second)
	defer cancel()
	// 监听单条子流被控制面关闭（EOF）时立即取消本次路由追踪，实现单流取消闭环
	go func() {
		var b [1]byte
		_, _ = stream.Read(b[:])
		cancel()
	}()
	resp := nettrace.Run(tctx, req)
	_ = protocol.WriteJSONFrame(stream, protocol.MsgTraceRouteResp, resp)
}
