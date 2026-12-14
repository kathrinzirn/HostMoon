package main

import (
	"context"
	"encoding/json"
	"net"

	"hostmoon/pkg/protocol"
)

func webSSHModule() agentModule {
	return agentModule{
		frames: map[protocol.MsgType]moduleFrame{
			protocol.MsgSSHWebRTCOffer: (*agentRuntime).handleSSHWebRTCOffer,
			protocol.MsgSSHWebRTCClose: (*agentRuntime).handleSSHWebRTCClose,
		},
	}
}

func (rt *agentRuntime) handleSSHWebRTCOffer(sessCtx context.Context, stream net.Conn, payload []byte) {
	var req protocol.SSHWebRTCOfferMsg
	if err := json.Unmarshal(payload, &req); err != nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHWebRTCAnswer, protocol.SSHWebRTCAnswerMsg{
			Error: "invalid webrtc_offer payload: " + err.Error(),
		})
		return
	}
	rt.reloadPolicyIfChanged()
	if rt.isDraining() {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHWebRTCAnswer, protocol.SSHWebRTCAnswerMsg{
			SessionID: req.SessionID, Error: "agent draining for upgrade",
		})
		return
	}
	if rt.sshSrv == nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHWebRTCAnswer, protocol.SSHWebRTCAnswerMsg{
			SessionID: req.SessionID, Error: "directssh engine unavailable",
		})
		return
	}
	resp := rt.sshSrv.HandleWebRTCOffer(sessCtx, req)
	_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHWebRTCAnswer, resp)
}

func (rt *agentRuntime) handleSSHWebRTCClose(_ context.Context, stream net.Conn, payload []byte) {
	var req protocol.SSHWebRTCCloseMsg
	if err := json.Unmarshal(payload, &req); err != nil {
		return
	}
	if rt.sshSrv != nil {
		rt.sshSrv.CloseWebRTCSession(req)
	}
}
