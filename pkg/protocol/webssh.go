package protocol

const (
	// 浏览器 WebRTC DataChannel 直连终端/SFTP 信令与会话终止帧（复经控制面 CNSA 2.0 mTLS 认证通道）
	MsgSSHWebRTCOffer  MsgType = 113
	MsgSSHWebRTCAnswer MsgType = 114
	MsgSSHWebRTCClose  MsgType = 115
)

// SSHWebRTCOfferMsg 由控制面通过 mTLS 通道下发给目标 Agent，发起一次性 WebRTC DataChannel 直连协商。
type SSHWebRTCOfferMsg struct {
	SessionID    string   `json:"session_id"`
	GrantID      string   `json:"grant_id"`
	SessionRef   string   `json:"session_ref,omitempty"`
	TargetUser   string   `json:"target_user"`
	OfferSDP     string   `json:"offer_sdp"`
	Cols         uint16   `json:"cols,omitempty"`
	Rows         uint16   `json:"rows,omitempty"`
	Term         string   `json:"term,omitempty"`
	Actor        string   `json:"actor,omitempty"`
	ClientIP     string   `json:"client_ip,omitempty"`
	STUNServers  []string `json:"stun_servers,omitempty"`
	SessionExpMs int64    `json:"session_exp_ms,omitempty"`
	MaxLeaseSec  int      `json:"max_lease_sec,omitempty"`
}

// SSHWebRTCAnswerMsg 为目标 Agent 完成 ICE 候选收集后回传的 SDP Answer 与元数据。
type SSHWebRTCAnswerMsg struct {
	SessionID      string `json:"session_id"`
	ConnectionID   string `json:"connection_id,omitempty"`
	AnswerSDP      string `json:"answer_sdp,omitempty"`
	HostKeyFP      string `json:"host_key_fp,omitempty"`
	CandidateCount int    `json:"candidate_count,omitempty"`
	Error          string `json:"error,omitempty"`
}

// SSHWebRTCCloseMsg 通知目标 Agent 立即终止指定 WebRTC 直连会话并回收 PTY/SFTP 子进程。
type SSHWebRTCCloseMsg struct {
	SessionID string `json:"session_id"`
	GrantID   string `json:"grant_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}
