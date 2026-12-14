package agentgw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"hostmoon/pkg/protocol"
)

type bwRelayWaiter struct {
	relayHostID string
	ch          chan protocol.RelayBWMetricsMsg
}

// RegisterRelayBWMetricsWaiter 注册中继节点 R 关闭 bw_probe 会话前的两段 TCP 统计等待通道。
// 仅接收来自预期 relayHostID 的上报，防止无关节点伪造统计。
func (g *Gateway) RegisterRelayBWMetricsWaiter(sessionID, relayHostID string) (<-chan protocol.RelayBWMetricsMsg, func()) {
	ch := make(chan protocol.RelayBWMetricsMsg, 1)
	w := &bwRelayWaiter{relayHostID: relayHostID, ch: ch}
	g.bwRelayMu.Lock()
	if g.bwRelayWaiters == nil {
		g.bwRelayWaiters = make(map[string]*bwRelayWaiter)
	}
	g.bwRelayWaiters[sessionID] = w
	g.bwRelayMu.Unlock()

	cleanup := func() {
		g.bwRelayMu.Lock()
		if cur, ok := g.bwRelayWaiters[sessionID]; ok && cur == w {
			delete(g.bwRelayWaiters, sessionID)
		}
		g.bwRelayMu.Unlock()
	}
	return ch, cleanup
}

func (g *Gateway) deliverRelayBWMetrics(fromHostID string, msg protocol.RelayBWMetricsMsg) {
	if msg.SessionID == "" {
		return
	}
	g.bwRelayMu.Lock()
	w := g.bwRelayWaiters[msg.SessionID]
	if w != nil && w.relayHostID == fromHostID {
		delete(g.bwRelayWaiters, msg.SessionID)
	} else {
		w = nil
	}
	g.bwRelayMu.Unlock()

	if w != nil {
		msg.RelayHostID = fromHostID
		select {
		case w.ch <- msg:
		default:
		}
	}
}

// BandwidthStream 封装控制面向单台参与测速的 Agent 打开的独立 Yamux 控制子流。
// 支持安全写取消帧、上下文取消立即唤醒本地阻塞读与安全关闭。
type BandwidthStream struct {
	stream  net.Conn
	writeMu sync.Mutex
	closed  sync.Once
}

// OpenBandwidthStream 向在线 Agent 打开测速子流并发送初始 prepare 控制帧。
func (g *Gateway) OpenBandwidthStream(ctx context.Context, hostID string, prepare protocol.BandwidthCtrlMsg) (*BandwidthStream, error) {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return nil, fmt.Errorf("agent %s offline", hostID)
	}
	stream, err := as.Session.Open()
	if err != nil {
		return nil, err
	}
	_ = stream.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := protocol.WriteJSONFrame(stream, protocol.MsgBandwidthCtrl, prepare); err != nil {
		_ = stream.Close()
		return nil, err
	}
	_ = stream.SetWriteDeadline(time.Time{})
	return &BandwidthStream{stream: stream}, nil
}

// Recv 读取 Agent 回传的下一条 BandwidthCtrlMsg（ready / progress / final），
// 在 ctx 取消或超时时立即通过 SetReadDeadline 唤醒阻塞读取，绝不挂起。
func (bs *BandwidthStream) Recv(ctx context.Context) (protocol.BandwidthCtrlMsg, error) {
	if err := ctx.Err(); err != nil {
		return protocol.BandwidthCtrlMsg{}, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = bs.stream.SetReadDeadline(dl)
	} else {
		_ = bs.stream.SetReadDeadline(time.Time{})
	}
	stop := context.AfterFunc(ctx, func() {
		_ = bs.stream.SetReadDeadline(time.Now())
	})
	defer stop()

	for {
		typ, payload, err := protocol.ReadFrame(bs.stream)
		if err != nil {
			if ctx.Err() != nil {
				return protocol.BandwidthCtrlMsg{}, ctx.Err()
			}
			return protocol.BandwidthCtrlMsg{}, err
		}
		if typ != protocol.MsgBandwidthCtrl {
			continue
		}
		var msg protocol.BandwidthCtrlMsg
		if err := json.Unmarshal(payload, &msg); err != nil {
			return protocol.BandwidthCtrlMsg{}, err
		}
		return msg, nil
	}
}

// SendCancel 向 Agent 发送显式取消控制帧，携带完整身份与协议，触发 Agent 立即关闭底层测速 socket 并收敛。
func (bs *BandwidthStream) SendCancel(testID, sessionID, phase, proto string) error {
	return bs.sendCtrl(protocol.BandwidthCtrlMsg{
		Kind:      "cancel",
		TestID:    testID,
		SessionID: sessionID,
		Phase:     phase,
		Protocol:  proto,
	})
}

// SendFinish 经可靠控制流通知 UDP 接收端发端已停发，立即开启短排空结算。
func (bs *BandwidthStream) SendFinish(testID, sessionID, phase string) error {
	return bs.sendCtrl(protocol.BandwidthCtrlMsg{
		Kind:      "finish",
		TestID:    testID,
		SessionID: sessionID,
		Phase:     phase,
		Protocol:  "udp",
	})
}

// CancelPendingRelay 向中继节点 R 发送轻量单向撤销通知，立即清理指定 SessionID 的单边待配对中继槽（Astra P1-1）。
func (g *Gateway) CancelPendingRelay(hostID, sessionID string) {
	if hostID == "" || sessionID == "" {
		return
	}
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return
	}
	stream, err := as.Session.Open()
	if err != nil {
		return
	}
	defer stream.Close()
	_ = stream.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_ = protocol.WriteJSONFrame(stream, protocol.MsgBandwidthCtrl, protocol.BandwidthCtrlMsg{
		Kind:      "cancel_relay",
		SessionID: sessionID,
	})
}

func (bs *BandwidthStream) sendCtrl(msg protocol.BandwidthCtrlMsg) error {
	bs.writeMu.Lock()
	defer bs.writeMu.Unlock()
	_ = bs.stream.SetWriteDeadline(time.Now().Add(3 * time.Second))
	err := protocol.WriteJSONFrame(bs.stream, protocol.MsgBandwidthCtrl, msg)
	_ = bs.stream.SetWriteDeadline(time.Time{})
	return err
}

func (bs *BandwidthStream) Close() error {
	var err error
	bs.closed.Do(func() {
		err = bs.stream.Close()
	})
	return err
}

// RunTraceRoute 通过原生控制流向在线 Agent 触发内置纯 Go 路由追踪 RPC。
func (g *Gateway) RunTraceRoute(ctx context.Context, hostID string, req protocol.TraceRouteReq) (protocol.TraceRouteResp, error) {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return protocol.TraceRouteResp{RequestID: req.RequestID, Error: "agent offline"}, errors.New("agent offline")
	}
	// UDP 和 ICMP 只能下发给本次控制连接已明确声明支持该族协议的 Agent。
	if req.Protocol != "" && req.Protocol != "tcp" {
		as.mu.Lock()
		supported := (req.Protocol == "udp" || req.Protocol == "icmp") &&
			((req.Family == "ipv4" && slices.Contains(as.traceV4Protocols, req.Protocol)) ||
				(req.Family == "ipv6" && slices.Contains(as.traceV6Protocols, req.Protocol)))
		as.mu.Unlock()
		if !supported {
			return protocol.TraceRouteResp{RequestID: req.RequestID, Backend: "unsupported", Error: "当前 Agent 会话未声明支持该追踪协议"}, nil
		}
	}
	stream, err := as.Session.Open()
	if err != nil {
		return protocol.TraceRouteResp{RequestID: req.RequestID, Error: err.Error()}, err
	}
	defer stream.Close()

	stop := context.AfterFunc(ctx, func() {
		_ = stream.Close()
	})
	defer stop()

	if dl, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(dl)
	} else {
		_ = stream.SetDeadline(time.Now().Add(45 * time.Second))
	}
	if err := protocol.WriteJSONFrame(stream, protocol.MsgTraceRouteReq, req); err != nil {
		return protocol.TraceRouteResp{RequestID: req.RequestID, Error: err.Error()}, err
	}
	typ, payload, err := protocol.ReadFrame(stream)
	if err != nil {
		return protocol.TraceRouteResp{RequestID: req.RequestID, Error: err.Error()}, err
	}
	if typ != protocol.MsgTraceRouteResp {
		return protocol.TraceRouteResp{RequestID: req.RequestID, Error: "unexpected response"}, errors.New("unexpected response")
	}
	var resp protocol.TraceRouteResp
	if err := json.Unmarshal(payload, &resp); err != nil {
		return protocol.TraceRouteResp{RequestID: req.RequestID, Error: err.Error()}, err
	}
	if resp.RequestID != req.RequestID {
		return protocol.TraceRouteResp{}, errors.New("路由追踪回执与请求不匹配")
	}
	return resp, nil
}
