//go:build !linux && !darwin

package directssh

import (
	"context"

	"hostmoon/pkg/protocol"
)

// HandleWebRTCOffer 在非 Unix 平台上直接拒绝 WebRTC 直连协商。
func (s *Server) HandleWebRTCOffer(_ context.Context, req protocol.SSHWebRTCOfferMsg) protocol.SSHWebRTCAnswerMsg {
	return protocol.SSHWebRTCAnswerMsg{
		SessionID: req.SessionID,
		Error:     "webrtc ssh unsupported on this platform",
	}
}

// CloseWebRTCSession 在非 Unix 平台上为空实现。
func (s *Server) CloseWebRTCSession(_ protocol.SSHWebRTCCloseMsg) bool {
	return false
}
