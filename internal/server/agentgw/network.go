package agentgw

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

type networkConfigSnapshot struct {
	peers         map[string]protocol.PeerAddr
	probeSettings model.NetworkProbeSettings
}

func (g *Gateway) loadNetworkConfigSnapshot(hosts []model.Host) networkConfigSnapshot {
	if hosts == nil {
		hosts, _ = g.meta.ListHosts()
	}
	probeSettings, _ := g.meta.GetNetworkProbeSettings()

	return networkConfigSnapshot{peers: buildPeerEndpoints(hosts), probeSettings: probeSettings}
}

func (g *Gateway) configureNetwork(hostID string, snap networkConfigSnapshot, cfg *protocol.DesiredConfigMsg) {
	probes, _ := g.meta.ListNetProbeTargets(hostID)
	if !snap.probeSettings.ChinaISPICMPEnabled && len(probes) > 0 {
		filtered := make([]model.NetProbeTarget, 0, len(probes))
		for _, p := range probes {
			if model.IsChinaISPICMPTarget(p) {
				continue
			}
			filtered = append(filtered, p)
		}
		probes = filtered
	}

	cfg.NetProbes = probes
	cfg.PeerEndpoints = snap.peers
}

func buildPeerEndpoints(allHosts []model.Host) map[string]protocol.PeerAddr {
	peers := make(map[string]protocol.PeerAddr)
	for _, h := range allHosts {
		if h.Status == model.HostStatusRetired {
			continue
		}
		if h.Inbound.Enabled && (h.Inbound.AdvertiseHost != "" || h.Address != "") {
			advHost := h.Inbound.AdvertiseHost
			if advHost == "" {
				advHost = h.Address
			}
			advPort := h.Inbound.AdvertisePort
			if advPort <= 0 {
				advPort = h.Inbound.ListenPort
			}
			if advPort > 0 {
				peers[h.ID] = protocol.PeerAddr{
					HostID:        h.ID,
					HostName:      h.Name,
					AdvertiseHost: advHost,
					AdvertisePort: advPort,
					RelayCapable:  h.Inbound.RelayCapable,
				}
			}
		}
	}
	return peers
}

// ProbeSchedule 仅返回当前会话最近一次心跳发布的不可变调度快照。
func (g *Gateway) ProbeSchedule(id string) *model.ProbeSchedule {
	g.mu.RLock()
	sess := g.sessions[id]
	g.mu.RUnlock()
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.probeSchedule
}

func (g *Gateway) handleNetProbeBatch(stream net.Conn, as *AgentSession, payload []byte) error {
	var batch protocol.NetProbeBatchMsg
	if json.Unmarshal(payload, &batch) != nil {
		return nil
	}
	h, err := g.meta.GetHost(as.HostID)
	if err != nil {
		return err
	}
	ack := protocol.BatchAck{StreamID: batch.StreamID, Seq: batch.Seq}
	if !h.Modules.NetProbe || h.Status == model.HostStatusRetired {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgBatchAck, ack)
		return nil
	}
	// 使用 mTLS 会话的权威主机 ID，防止跨节点上报。
	for i := range batch.Samples {
		batch.Samples[i].SourceID = as.HostID
	}
	if err := g.metrics.WriteNetProbeSamples(as.HostID, batch.Samples); err == nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgBatchAck, ack)
		if cb := g.getCallbacks(); cb.OnNetProbes != nil {
			cb.OnNetProbes(as.HostID, batch.Samples)
		}
	}
	return nil
}

// TriggerProbeNow 触发源 Agent 立即执行一次诊断探测（支持直连或经中继 C 会合）。
func (g *Gateway) TriggerProbeNow(ctx context.Context, srcHostID string, req protocol.ProbeNowReq) (protocol.ProbeNowResp, error) {
	g.mu.RLock()
	as := g.sessions[srcHostID]
	g.mu.RUnlock()
	return g.triggerProbeNow(ctx, as, req)
}

// 绑定选定的控制会话，避免重连后把旧请求发给新会话。
func (g *Gateway) triggerProbeNow(ctx context.Context, as *AgentSession, req protocol.ProbeNowReq) (protocol.ProbeNowResp, error) {
	if as == nil || as.Session == nil || as.Session.IsClosed() {
		return protocol.ProbeNowResp{RequestID: req.RequestID, Error: "source agent offline"}, errors.New("source agent offline")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
	}
	stream, err := openLifecycleStream(ctx, as)
	if err != nil {
		return protocol.ProbeNowResp{RequestID: req.RequestID, Error: err.Error()}, err
	}
	defer stream.Close()
	if !g.currentSession(as) {
		return protocol.ProbeNowResp{RequestID: req.RequestID, Error: "source agent session replaced"}, errors.New("source agent session replaced")
	}
	stop := context.AfterFunc(ctx, func() { _ = stream.SetDeadline(time.Now()) })
	defer stop()
	if err := protocol.WriteJSONFrame(stream, protocol.MsgProbeNowReq, req); err != nil {
		return protocol.ProbeNowResp{RequestID: req.RequestID, Error: err.Error()}, err
	}
	typ, payload, err := protocol.ReadFrame(stream)
	if err != nil {
		return protocol.ProbeNowResp{RequestID: req.RequestID, Error: err.Error()}, err
	}
	if typ != protocol.MsgProbeNowResp {
		return protocol.ProbeNowResp{RequestID: req.RequestID, Error: "unexpected response"}, errors.New("unexpected response")
	}
	var resp protocol.ProbeNowResp
	if err := json.Unmarshal(payload, &resp); err != nil {
		return protocol.ProbeNowResp{RequestID: req.RequestID, Error: err.Error()}, err
	}
	return resp, nil
}
