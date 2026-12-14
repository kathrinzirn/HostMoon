package agentgw

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"hostmoon/pkg/pki"
	"hostmoon/pkg/protocol"
)

// UninstallWaiter 只跟踪当前请求，证书吊销与会话下线不依赖回执。
type UninstallWaiter struct {
	id, install, publicKey string
	purge                  bool
	stages                 chan string
	mu                     sync.Mutex
	stage                  string
}

func (g *Gateway) BeginSelfUninstall(hostID, install string, purge bool) (*UninstallWaiter, error) {
	g.mu.RLock()
	as := g.sessions[hostID]
	g.mu.RUnlock()
	if as == nil || install == "" || as.InstallationID != install || as.Session.IsClosed() {
		return nil, errors.New("original agent installation offline")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := openLifecycleStream(ctx, as)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	if !g.currentSession(as) {
		return nil, errors.New("original agent session replaced")
	}
	req := protocol.SelfUninstallMsg{Purge: purge}
	var waiter *UninstallWaiter
	as.mu.Lock()
	if as.uninstallReceipts && as.PQAuthVerified && as.PQIdentityPubB64 != "" {
		req.RequestID = rand.Text()
		waiter = &UninstallWaiter{
			id: req.RequestID, install: install, publicKey: as.PQIdentityPubB64,
			purge: purge, stages: make(chan string, 2),
		}
		g.uninstallWaiters.Store(req.RequestID, waiter)
	}
	as.mu.Unlock()
	if err := protocol.WriteJSONFrame(stream, protocol.MsgSelfUninstall, req); err != nil {
		if waiter != nil {
			g.uninstallWaiters.Delete(waiter.id)
		}
		return nil, err
	}
	return waiter, nil // 旧 Agent 不支持签名回执，成功写帧也只能记为待核实。
}

func (g *Gateway) ForgetSelfUninstall(waiter *UninstallWaiter) {
	if waiter != nil {
		g.uninstallWaiters.Delete(waiter.id)
	}
}

// WaitSelfUninstall 必须在吊销和断开控制会话之后调用。超时和丢帧均不推断成功。
func (g *Gateway) WaitSelfUninstall(ctx context.Context, waiter *UninstallWaiter, onAccepted func()) string {
	if waiter == nil {
		return "pending_verification"
	}
	defer g.ForgetSelfUninstall(waiter)
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		select {
		case stage := <-waiter.stages:
			if stage != protocol.UninstallAccepted {
				return stage
			}
			if onAccepted != nil {
				onAccepted()
			}
		case <-ctx.Done():
			return "pending_verification"
		}
	}
}

// 吊销后的短连接只能确认原请求的清理进度。使用下发时已完成通道绑定的
// 公钥验签，不信任回执自带身份，不修改证书、会话或主机状态。
func (g *Gateway) recordUninstallReceipt(raw []byte) {
	var receipt protocol.UninstallReceipt
	if len(raw) > 16<<10 || json.Unmarshal(raw, &receipt) != nil || receipt.RequestID == "" {
		return
	}
	v, ok := g.uninstallWaiters.Load(receipt.RequestID)
	if !ok {
		return
	}
	waiter := v.(*UninstallWaiter)
	switch receipt.Stage {
	case protocol.UninstallAccepted, protocol.UninstallCompleted, protocol.UninstallFailed:
	default:
		return
	}
	if receipt.InstallationID != waiter.install || receipt.Purge != waiter.purge ||
		!pki.VerifyMLDSA87Base64(waiter.publicKey, protocol.UninstallProofContext, receipt.Payload(), receipt.Signature) {
		return
	}
	waiter.mu.Lock()
	defer waiter.mu.Unlock()
	if waiter.stage != "" && (waiter.stage != protocol.UninstallAccepted || receipt.Stage == protocol.UninstallAccepted) {
		return
	}
	waiter.stage = receipt.Stage
	waiter.stages <- receipt.Stage
}
