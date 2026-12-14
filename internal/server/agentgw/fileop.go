package agentgw

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"hostmoon/pkg/protocol"
)

// FileOp 通过既有 Agent mTLS Yamux 控制通道发起纯 Go 零 Shell 注入的单机文件操作 RPC。
func (g *Gateway) FileOp(ctx context.Context, hostID string, req protocol.FileOpRequest) (protocol.FileOpResponse, error) {
	var res protocol.FileOpResponse
	g.mu.RLock()
	as := g.sessions[hostID]
	g.mu.RUnlock()
	if as == nil || as.Session == nil || as.Session.IsClosed() {
		return res, errors.New("目标主机当前离线")
	}

	stream, err := as.Session.Open()
	if err != nil {
		return res, err
	}
	defer stream.Close()

	deadline := time.Now().Add(30 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = stream.SetDeadline(deadline)

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = stream.Close()
		case <-done:
		}
	}()

	if err = protocol.WriteJSONFrame(stream, protocol.MsgFileOpReq, req); err != nil {
		return res, err
	}
	typ, raw, err := protocol.ReadFrame(stream)
	if err != nil {
		return res, err
	}
	if typ != protocol.MsgFileOpResp {
		return res, errors.New("目标节点 Agent 尚未支持原生文件操作协议，请升级 Agent")
	}
	if err = json.Unmarshal(raw, &res); err != nil {
		return res, err
	}
	if !res.OK && res.Error != "" {
		return res, errors.New(res.Error)
	}
	return res, nil
}
