package agentgw

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/protocol"
)

// SendSSHWebRTCOffer 向目标在线节点下发一次性 WebRTC DataChannel SSH Offer，等待其收集 ICE 候选并返回 Answer，
// 同时核验返回的 HostKeyFP 与主机已固定指纹一致，防止异常指纹漂移。
func (g *Gateway) SendSSHWebRTCOffer(ctx context.Context, hostID string, req protocol.SSHWebRTCOfferMsg) (protocol.SSHWebRTCAnswerMsg, error) {
	if g == nil {
		return protocol.SSHWebRTCAnswerMsg{}, errors.New("agent gateway unavailable")
	}
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return protocol.SSHWebRTCAnswerMsg{}, errors.New("agent offline")
	}
	stream, err := as.Session.Open()
	if err != nil {
		return protocol.SSHWebRTCAnswerMsg{}, err
	}
	defer stream.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(dl)
	} else {
		_ = stream.SetDeadline(time.Now().Add(12 * time.Second))
	}
	if ctx.Done() != nil {
		stop := context.AfterFunc(ctx, func() {
			_ = stream.SetDeadline(time.Now())
		})
		defer stop()
	}
	if err := protocol.WriteJSONFrame(stream, protocol.MsgSSHWebRTCOffer, req); err != nil {
		return protocol.SSHWebRTCAnswerMsg{}, err
	}
	typ, payload, err := protocol.ReadFrame(stream)
	if err != nil {
		return protocol.SSHWebRTCAnswerMsg{}, err
	}
	if typ != protocol.MsgSSHWebRTCAnswer {
		return protocol.SSHWebRTCAnswerMsg{}, fmt.Errorf("unexpected ssh webrtc answer frame: %d", typ)
	}
	var resp protocol.SSHWebRTCAnswerMsg
	if err := json.Unmarshal(payload, &resp); err != nil {
		return protocol.SSHWebRTCAnswerMsg{}, err
	}
	if strings.TrimSpace(resp.Error) == "" && strings.TrimSpace(resp.HostKeyFP) != "" && g.meta != nil {
		h, herr := g.meta.GetHost(as.HostID)
		if herr != nil {
			return protocol.SSHWebRTCAnswerMsg{}, herr
		}
		if pinnedFP := strings.TrimSpace(h.SSHHostKeyFP); pinnedFP != "" {
			gotFP := strings.TrimSpace(resp.HostKeyFP)
			if subtle.ConstantTimeCompare([]byte(gotFP), []byte(pinnedFP)) != 1 {
				g.meta.WriteAudit("agent:"+as.HostID, as.RemoteIP, "ssh.host_key_mismatch", as.HostID,
					"inst="+as.InstallationID+" webrtc_offer rejected due to unexpected ssh host key fingerprint mismatch", "alert")
				return protocol.SSHWebRTCAnswerMsg{}, storage.ErrSSHHostKeyChanged
			}
		}
	}
	return resp, nil
}

// SendSSHWebRTCClose 向目标在线节点发送单向 WebRTC SSH 关闭通知并立即关闭控制流；节点离线时静默返回 nil。
func (g *Gateway) SendSSHWebRTCClose(ctx context.Context, hostID string, req protocol.SSHWebRTCCloseMsg) error {
	if g == nil || strings.TrimSpace(hostID) == "" {
		return nil
	}
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return nil
	}
	stream, err := as.Session.Open()
	if err != nil {
		if as.Session.IsClosed() {
			return nil
		}
		return err
	}
	defer stream.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(dl)
	} else {
		_ = stream.SetDeadline(time.Now().Add(3 * time.Second))
	}
	if ctx.Done() != nil {
		stop := context.AfterFunc(ctx, func() {
			_ = stream.SetDeadline(time.Now())
		})
		defer stop()
	}
	return protocol.WriteJSONFrame(stream, protocol.MsgSSHWebRTCClose, req)
}
