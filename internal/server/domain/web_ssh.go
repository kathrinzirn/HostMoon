package domain

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

var defaultWebRTCSTUNServers = []string{
	"stun:stun.cloudflare.com:3478",
	"stun:stun.miwifi.com:3478",
	"stun:stun.l.google.com:19302",
}

func cloneWebRTCSTUNServers() []string {
	out := make([]string, len(defaultWebRTCSTUNServers))
	copy(out, defaultWebRTCSTUNServers)
	return out
}

// NormalizeWebSSHTransport 校验并规范化 WebSSH 传输模式参数（auto / webrtc / relay）。
func NormalizeWebSSHTransport(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return "auto", nil
	case "webrtc":
		return "webrtc", nil
	case "relay":
		return "relay", nil
	default:
		return "", fmt.Errorf("%w: invalid transport %q (expected auto, webrtc, or relay)", ErrBadRequest, raw)
	}
}

const (
	webSSHMaxGlobalSessions        = 32
	webSSHMaxOwnerSessions         = 12
	webSSHIdleTTL                  = 30 * time.Minute
	webSSHClosedRetainTTL          = 5 * time.Minute
	webSSHReapInterval             = 1 * time.Minute
	webSSHRingMaxBytes             = 256 << 10 // 必须为 2 的幂，用于真环形缓冲位掩码索引
	webSSHRingMask                 = webSSHRingMaxBytes - 1
	webSSHMaxDialTime              = 45 * time.Second
	webSSHKeepAliveInterval        = 25 * time.Second
	webSSHKeepAliveTimeout         = 10 * time.Second
	webSFTPPacketBytes             = 128 << 10 // 安全低于 pkg/sftp v1.13 maxMsgLength (256 KiB) 预留包头余量
	webSFTPMaxConcurrency          = 64
	webSFTPDirConcurrency          = 32
	webSFTPDefaultReadBytes        = 512 << 10
	webSFTPMaxReadBytes            = 2 << 20
	webSFTPMaxWriteBytes           = 1536 << 10 // 1.5 MiB 原始字节/分块，base64 后约 2 MiB
	webSFTPMaxDeleteDepth          = 64
	webSFTPMaxDeleteNodes          = 50000
	webSFTPMaxListEntries          = 10000
	webSSHMaxWebRTCOfferSDPBytes   = 64 << 10
	webSSHWebRTCOfferTimeout       = 12 * time.Second
	webSSHWebRTCCloseTimeout       = 3 * time.Second
	webSSHUpstreamRTTProbeInterval = 4 * time.Second
	webSSHUpstreamRTTProbeTimeout  = 4 * time.Second
)

// ErrWebSSHDisabled 表示系统设置已关闭内置 WebSSH 功能。
var ErrWebSSHDisabled = fmt.Errorf("%w: web ssh is disabled in settings", ErrForbidden)

// OpenWebSSHSessionRequest 描述开启持久化 WebSSH PTY 会话的参数。
type OpenWebSSHSessionRequest struct {
	HostID          string `json:"host_id"`
	TargetUser      string `json:"target_user,omitempty"`
	PreferredFamily string `json:"preferred_family,omitempty"`
	PreferredIP     string `json:"preferred_ip,omitempty"`
	Term            string `json:"term,omitempty"`
	Cols            int    `json:"cols,omitempty"`
	Rows            int    `json:"rows,omitempty"`
	TimeoutSec      int    `json:"timeout_sec,omitempty"`
	Transport       string `json:"transport,omitempty"`
	ReuseGrantID    string `json:"reuse_grant_id,omitempty"`
	ReuseGrantToken string `json:"reuse_grant_token,omitempty"`
}

// WebSSHWebRTCOfferRequest 描述浏览器发起 WebRTC DataChannel SSH 协商的 SDP Offer 参数。
type WebSSHWebRTCOfferRequest struct {
	OfferSDP string `json:"offer_sdp"`
	Cols     int    `json:"cols,omitempty"`
	Rows     int    `json:"rows,omitempty"`
	Term     string `json:"term,omitempty"`
}

// WebSSHWebRTCAnswerResponse 返回目标 Agent 完成 ICE 候选收集后的 SDP Answer 与主机指纹元数据。
type WebSSHWebRTCAnswerResponse struct {
	SessionID      string `json:"session_id"`
	ConnectionID   string `json:"connection_id,omitempty"`
	AnswerSDP      string `json:"answer_sdp"`
	HostKeyFP      string `json:"host_key_fp,omitempty"`
	CandidateCount int    `json:"candidate_count"`
}

// WebSSHFallbackRequest 描述将 WebSSH WebRTC 会话降级回服务端 WSS 中转模式的可选参数。
type WebSSHFallbackRequest struct {
	Reason string `json:"reason,omitempty"`
	Cols   int    `json:"cols,omitempty"`
	Rows   int    `json:"rows,omitempty"`
	Term   string `json:"term,omitempty"`
}

// WebSSHSessionInfo 是对外暴露的脱敏 WebSSH 会话状态快照（绝不含一次性令牌或 session_hash）。
type WebSSHSessionInfo struct {
	SessionID       string                            `json:"session_id"`
	GrantID         string                            `json:"grant_id"`
	HostID          string                            `json:"host_id"`
	HostName        string                            `json:"host_name"`
	TargetUser      string                            `json:"target_user"`
	ConnectedAddr   string                            `json:"connected_addr"`
	Candidates      []model.DirectSSHAddressCandidate `json:"candidates,omitempty"`
	HostKeyFP       string                            `json:"host_key_fp"`
	Mode            string                            `json:"mode"`
	Term            string                            `json:"term"`
	Cols            int                               `json:"cols"`
	Rows            int                               `json:"rows"`
	SFTPConnected   bool                              `json:"sftp_connected"`
	SFTPHomeDir     string                            `json:"sftp_home_dir,omitempty"`
	Attached        bool                              `json:"attached"`
	Via             string                            `json:"via"`
	CreatedAt       time.Time                         `json:"created_at"`
	LastActiveAt    time.Time                         `json:"last_active_at"`
	StartSeq        uint64                            `json:"start_seq"`
	EndSeq          uint64                            `json:"end_seq"`
	IdleTTLSec      int                               `json:"idle_ttl_sec"`
	Closed          bool                              `json:"closed"`
	ExitCode        *int                              `json:"exit_code,omitempty"`
	CloseError      string                            `json:"close_error,omitempty"`
	TransportMode   string                            `json:"transport_mode,omitempty"`
	WebRTCSupported bool                              `json:"webrtc_supported,omitempty"`
	STUNServers     []string                          `json:"stun_servers,omitempty"`
}

// WebSSHPollResult 表示基于字节游标的无损 WebSSH PTY 输出切片。
type WebSSHPollResult struct {
	SessionID  string `json:"session_id"`
	Output     string `json:"output,omitempty"`
	DataBase64 string `json:"data_base64,omitempty"`
	StartSeq   uint64 `json:"start_seq"`
	EndSeq     uint64 `json:"end_seq"`
	Truncated  bool   `json:"truncated"`
	Closed     bool   `json:"closed"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	CloseError string `json:"close_error,omitempty"`
}

// WebSSHSFTPEntry 表示远端目录中的单个文件/目录/符号链接条目。
type WebSSHSFTPEntry struct {
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	IsDir      bool      `json:"is_dir"`
	IsSymlink  bool      `json:"is_symlink"`
	LinkTarget string    `json:"link_target,omitempty"`
	Size       int64     `json:"size"`
	Mode       string    `json:"mode"`
	ModeOctal  string    `json:"mode_octal"`
	ModTime    time.Time `json:"mod_time"`
	UID        uint32    `json:"uid,omitempty"`
	GID        uint32    `json:"gid,omitempty"`
}

// WebSSHSFTPListResponse 返回目录列表及规范化当前工作路径。
type WebSSHSFTPListResponse struct {
	CWD       string            `json:"cwd"`
	HomeDir   string            `json:"home_dir"`
	Parent    string            `json:"parent,omitempty"`
	Truncated bool              `json:"truncated,omitempty"`
	Entries   []WebSSHSFTPEntry `json:"entries"`
}

// WebSSHSFTPReadResponse 返回在线阅读或二进制分块下载结果。
type WebSSHSFTPReadResponse struct {
	Path          string    `json:"path"`
	Name          string    `json:"name"`
	Size          int64     `json:"size"`
	Offset        int64     `json:"offset"`
	BytesRead     int       `json:"bytes_read"`
	EOF           bool      `json:"eof"`
	Truncated     bool      `json:"truncated"`
	IsBinary      bool      `json:"is_binary"`
	Encoding      string    `json:"encoding"`
	Content       string    `json:"content,omitempty"`
	ContentBase64 string    `json:"content_base64,omitempty"`
	ModeOctal     string    `json:"mode_octal"`
	ModTime       time.Time `json:"mod_time"`
	SHA256        string    `json:"sha256,omitempty"`
}

// WebSSHSFTPWriteRequest 描述文本保存或 base64 分块上传请求。
type WebSSHSFTPWriteRequest struct {
	Path          string `json:"path"`
	Content       string `json:"content,omitempty"`
	ContentBase64 string `json:"content_base64,omitempty"`
	HasBase64     bool   `json:"-"`
	Offset        int64  `json:"offset,omitempty"`
	Truncate      *bool  `json:"truncate,omitempty"`
	Mode          string `json:"mode,omitempty"`
	CreateParents bool   `json:"create_parents,omitempty"`
}

// WebSSHSFTPWriteResponse 返回单次写入回执。
type WebSSHSFTPWriteResponse struct {
	Path      string `json:"path"`
	Written   int    `json:"written"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	ModeOctal string `json:"mode_octal"`
	SHA256    string `json:"sha256"`
}

// WebSSHSFTPDownloadHandle 封装伴随 SFTP 连接上的流式下载句柄。
type WebSSHSFTPDownloadHandle struct {
	Reader    io.Reader
	Path      string
	Name      string
	Size      int64
	ModeOctal string
	ModTime   time.Time
	closeOnce sync.Once
	closeFn   func()
}

// Close 关闭远端文件句柄并归还伴随 SFTP 连接引用计数。
func (h *WebSSHSFTPDownloadHandle) Close() {
	if h == nil {
		return
	}
	h.closeOnce.Do(func() {
		if h.closeFn != nil {
			h.closeFn()
		}
	})
}

type sftpHandle struct {
	sshClient *ssh.Client
	client    *sftp.Client
	homeDir   string

	mu      sync.Mutex
	refs    int
	retired bool
	closed  bool
}

func (h *sftpHandle) acquire() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired || h.closed {
		return false
	}
	h.refs++
	return true
}

func (h *sftpHandle) release() {
	h.mu.Lock()
	h.refs--
	shouldClose := h.retired && h.refs <= 0 && !h.closed
	if shouldClose {
		h.closed = true
	}
	h.mu.Unlock()
	if shouldClose {
		h.closeUnderlying()
	}
}

func (h *sftpHandle) retire(force bool) {
	h.mu.Lock()
	h.retired = true
	shouldClose := (force || h.refs <= 0) && !h.closed
	if shouldClose {
		h.closed = true
	}
	h.mu.Unlock()
	if shouldClose {
		h.closeUnderlying()
	}
}

func (h *sftpHandle) closeUnderlying() {
	if h.client != nil {
		_ = h.client.Close()
	}
	if h.sshClient != nil {
		_ = h.sshClient.Close()
	}
}

// WebSSHSession 维护单个托管 SSH PTY 终端会话及其懒连接的伴随 SFTP 通道。
type WebSSHSession struct {
	ID              string
	GrantID         string
	HostID          string
	HostName        string
	TargetUser      string
	ConnectedAddr   string
	ConnectedHost   string
	Candidates      []model.DirectSSHAddressCandidate
	HostKeyFP       string
	Mode            string
	SessionHash     string
	OwnerKey        string
	Via             string // web | mcp
	Actor           string
	SourceIP        string
	TokenID         string
	PreferredFamily string
	PreferredIP     string
	Term            string
	CreatedAt       time.Time

	client            *ssh.Client
	session           *ssh.Session
	stdin             io.WriteCloser
	stopKA            chan struct{}
	relayGen          uint64
	lastInputUnixNano atomic.Int64
	upstreamRTTMs     atomic.Int64
	lastRTTProbeNano  atomic.Int64

	mu              sync.Mutex
	transportMode   string
	webrtcSupported bool
	hadWebRTC       bool
	webrtcConnID    string
	reuseGrantID    string
	reuseGrantToken string
	onWebRTCClose   func(hostID, sessionID, grantID, reason string)
	cols            int
	rows            int
	lastActiveAt    time.Time
	closedAt        time.Time
	ring            []byte // 固定容量 webSSHRingMaxBytes 的真环形缓冲
	ringHead        int    // 最旧有效字节所在槽位
	ringSize        int    // 当前已存字节数 (0..webSSHRingMaxBytes)
	startSeq        uint64
	endSeq          uint64
	notifyCh        chan struct{} // 惰性按需分配，无等待者时零分配
	closed          bool
	exitCode        *int
	closeErr        string
	closeOnce       sync.Once

	attachSeq uint64
	detachCh  chan struct{}

	sftpMu   sync.Mutex
	sftpConn *sftpHandle
	sftpHome string
}

// WebSSHManager 统一管理全部活跃 WebSSH 会话（供 HTTP/WebSocket 与 MCP 共同复用）。
type WebSSHManager struct {
	mu       sync.Mutex
	sessions map[string]*WebSSHSession
}

func newWebSSHManager() *WebSSHManager {
	mgr := &WebSSHManager{
		sessions: make(map[string]*WebSSHSession),
	}
	go mgr.reapLoop()
	return mgr
}

func (m *WebSSHManager) reapLoop() {
	ticker := time.NewTicker(webSSHReapInterval)
	defer ticker.Stop()
	for now := range ticker.C {
		m.prune(now.UTC())
	}
}

func (s *Service) webSSH() *WebSSHManager {
	s.webSSHOnce.Do(func() {
		s.webSSHMgr = newWebSSHManager()
	})
	return s.webSSHMgr
}

func clampPTYSize(cols, rows int) (int, int) {
	if cols <= 0 {
		cols = 120
	}
	if cols < 10 {
		cols = 10
	}
	if cols > 500 {
		cols = 500
	}
	if rows <= 0 {
		rows = 36
	}
	if rows < 4 {
		rows = 4
	}
	if rows > 200 {
		rows = 200
	}
	return cols, rows
}

func sanitizeTermName(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" || len(t) > 64 {
		return "xterm-256color"
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '+'
		if !ok {
			return "xterm-256color"
		}
	}
	return t
}

func webSSHOwnerKey(caller Caller) string {
	if caller.Via == "mcp" {
		if caller.TokenID != "" {
			return storage.MCPSSHSessionPrefix + caller.TokenID
		}
		return "mcp_actor:" + caller.Actor
	}
	if caller.SessionHash != "" {
		return "web:" + caller.SessionHash
	}
	return "actor:" + caller.Actor
}

func (s *Service) ensureWebSSHEnabledForCaller(caller Caller) error {
	if caller.Via == "mcp" {
		return nil
	}
	cfg, err := s.Meta.GetDirectSSHSettings()
	if err != nil {
		return err
	}
	if !cfg.ShouldEnableWebSSH() {
		return ErrWebSSHDisabled
	}
	return nil
}

func (ws *WebSSHSession) appendOutput(p []byte) {
	if len(p) == 0 {
		return
	}
	ws.mu.Lock()
	ws.lastActiveAt = time.Now().UTC()
	if ws.ring == nil {
		ws.ring = make([]byte, webSSHRingMaxBytes)
	}
	n := len(p)
	ws.endSeq += uint64(n)
	if n >= webSSHRingMaxBytes {
		copy(ws.ring, p[n-webSSHRingMaxBytes:])
		ws.ringHead = 0
		ws.ringSize = webSSHRingMaxBytes
		ws.startSeq = ws.endSeq - webSSHRingMaxBytes
	} else {
		tail := (ws.ringHead + ws.ringSize) & webSSHRingMask
		first := webSSHRingMaxBytes - tail
		if first >= n {
			copy(ws.ring[tail:], p)
		} else {
			copy(ws.ring[tail:], p[:first])
			copy(ws.ring[0:], p[first:])
		}
		total := ws.ringSize + n
		if total > webSSHRingMaxBytes {
			overflow := total - webSSHRingMaxBytes
			ws.ringHead = (ws.ringHead + overflow) & webSSHRingMask
			ws.ringSize = webSSHRingMaxBytes
			ws.startSeq += uint64(overflow)
		} else {
			ws.ringSize = total
		}
	}
	ws.broadcastLocked()
	ws.mu.Unlock()
}

func (ws *WebSSHSession) broadcastLocked() {
	if ws.notifyCh != nil {
		close(ws.notifyCh)
		ws.notifyCh = nil
	}
}

// LastInputUnixNano 返回最近一次向 PTY 写入输入的纳秒时间戳，用于自适应输出 coalescing 保持交互零感知回显延迟。
func (ws *WebSSHSession) LastInputUnixNano() int64 {
	return ws.lastInputUnixNano.Load()
}

// TransportState 返回会话当前传输模式以及是否存在活跃的中转 SSH 客户端。
func (ws *WebSSHSession) TransportState() (transportMode string, hasRelay bool) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return ws.transportMode, ws.client != nil
}

// UpstreamRTTMs 返回最近一次异步探测到的服务端至目标节点 SSH 通道 RTT（毫秒）；无有效样本时返回 -1。
// 探测间隔至少 4 秒、单次超时 4 秒，并在后台 goroutine 执行，永不阻塞 WebSocket 心跳响应。
func (ws *WebSSHSession) UpstreamRTTMs() int64 {
	ws.mu.Lock()
	client := ws.client
	closed := ws.closed
	ws.mu.Unlock()
	if closed || client == nil {
		return -1
	}
	cur := ws.upstreamRTTMs.Load()
	nowNs := time.Now().UnixNano()
	lastNs := ws.lastRTTProbeNano.Load()
	if lastNs == 0 || nowNs-lastNs >= int64(webSSHUpstreamRTTProbeInterval) {
		if ws.lastRTTProbeNano.CompareAndSwap(lastNs, nowNs) {
			go func(c *ssh.Client) {
				start := time.Now()
				done := make(chan error, 1)
				go func() {
					_, _, err := c.SendRequest("keepalive@hostmoon", true, nil)
					done <- err
				}()
				timer := time.NewTimer(webSSHUpstreamRTTProbeTimeout)
				defer timer.Stop()
				select {
				case err := <-done:
					if err == nil {
						ms := time.Since(start).Milliseconds()
						if ms < 0 {
							ms = 0
						}
						ws.mu.Lock()
						sameClient := !ws.closed && ws.client == c
						ws.mu.Unlock()
						if sameClient {
							ws.upstreamRTTMs.Store(ms)
						}
					}
				case <-timer.C:
				}
			}(client)
		}
	}
	return cur
}

type detachedRelayConns struct {
	client   *ssh.Client
	session  *ssh.Session
	stdin    io.WriteCloser
	stopKA   chan struct{}
	detachCh chan struct{}
}

func (d detachedRelayConns) close() {
	if d.stopKA != nil {
		close(d.stopKA)
	}
	if d.detachCh != nil {
		close(d.detachCh)
	}
	if d.stdin != nil {
		_ = d.stdin.Close()
	}
	if d.session != nil {
		_ = d.session.Close()
	}
	if d.client != nil {
		_ = d.client.Close()
	}
}

func (ws *WebSSHSession) detachRelayLocked() detachedRelayConns {
	d := detachedRelayConns{
		client:   ws.client,
		session:  ws.session,
		stdin:    ws.stdin,
		stopKA:   ws.stopKA,
		detachCh: ws.detachCh,
	}
	ws.client = nil
	ws.session = nil
	ws.stdin = nil
	ws.stopKA = nil
	ws.detachCh = nil
	ws.relayGen++
	ws.upstreamRTTMs.Store(-1)
	ws.lastRTTProbeNano.Store(0)
	return d
}

func (ws *WebSSHSession) retireSFTP(force bool) {
	ws.sftpMu.Lock()
	sh := ws.sftpConn
	ws.sftpConn = nil
	ws.sftpMu.Unlock()
	if sh != nil {
		sh.retire(force)
	}
}

func (ws *WebSSHSession) markClosedLocked(exitCode *int, closeErr string) {
	if !ws.closed {
		ws.closed = true
		ws.closedAt = time.Now().UTC()
		if exitCode != nil {
			v := *exitCode
			ws.exitCode = &v
		}
		if strings.TrimSpace(closeErr) != "" {
			ws.closeErr = strings.TrimSpace(closeErr)
		}
		ws.broadcastLocked()
	}
}

func (ws *WebSSHSession) markRelayClosed(gen uint64, exitCode *int, closeErr string) {
	ws.mu.Lock()
	if ws.relayGen != gen {
		ws.mu.Unlock()
		return
	}
	ws.markClosedLocked(exitCode, closeErr)
	ws.mu.Unlock()
	ws.closeConnections(closeErr)
}

func (ws *WebSSHSession) markClosed(exitCode *int, closeErr string) {
	ws.mu.Lock()
	ws.markClosedLocked(exitCode, closeErr)
	ws.mu.Unlock()
	ws.closeConnections(closeErr)
}

func (ws *WebSSHSession) closeConnections(reason string) {
	ws.closeOnce.Do(func() {
		ws.mu.Lock()
		detached := ws.detachRelayLocked()
		hadWebRTC := ws.hadWebRTC || ws.transportMode == "webrtc" || ws.webrtcConnID != ""
		hostID := ws.HostID
		sessionID := ws.ID
		grantID := ws.GrantID
		closeCB := ws.onWebRTCClose
		if strings.TrimSpace(reason) == "" {
			reason = ws.closeErr
		}
		ws.reuseGrantID = ""
		ws.reuseGrantToken = ""
		ws.mu.Unlock()

		ws.retireSFTP(true)
		detached.close()

		if hadWebRTC && closeCB != nil {
			cleanReason := sanitizeWebSSHAuditReason(reason, 120)
			if cleanReason == "" {
				cleanReason = "session_closed"
			}
			closeCB(hostID, sessionID, grantID, cleanReason)
		}
	})
}

// CloseWithReason 主动关闭终端会话与伴随 SFTP 连接，并记录断开原因。
func (ws *WebSSHSession) CloseWithReason(reason string) {
	ws.markClosed(nil, reason)
}

// Touch 刷新会话活跃时间戳（供 WebSocket 心跳调用）。
func (ws *WebSSHSession) Touch() {
	ws.mu.Lock()
	ws.lastActiveAt = time.Now().UTC()
	ws.mu.Unlock()
}

// WriteInput 向远端 PTY 写入原始字节流。
func (ws *WebSSHSession) WriteInput(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	now := time.Now().UTC()
	ws.lastInputUnixNano.Store(now.UnixNano())
	ws.mu.Lock()
	closed := ws.closed
	stdin := ws.stdin
	ws.lastActiveAt = now
	ws.mu.Unlock()
	if closed {
		return errors.New("ssh session is closed")
	}
	if stdin == nil {
		return errors.New("ssh relay stream is not active")
	}
	_, err := stdin.Write(data)
	return err
}

// Resize 调整远端 PTY 窗口列宽与行高。
func (ws *WebSSHSession) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	c, r := clampPTYSize(cols, rows)
	ws.mu.Lock()
	if ws.closed {
		ws.mu.Unlock()
		return errors.New("ssh session is closed")
	}
	if ws.cols == c && ws.rows == r {
		ws.lastActiveAt = time.Now().UTC()
		ws.mu.Unlock()
		return nil
	}
	sess := ws.session
	ws.cols = c
	ws.rows = r
	ws.lastActiveAt = time.Now().UTC()
	ws.mu.Unlock()
	if sess == nil {
		return errors.New("ssh relay stream is not active")
	}
	return sess.WindowChange(r, c)
}

// AttachStream 登记当前活跃的实时流（WebSocket）；若已有旧流则平滑关闭旧流的 detachCh。
func (ws *WebSSHSession) AttachStream() (uint64, <-chan struct{}) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.detachCh != nil {
		close(ws.detachCh)
	}
	ws.attachSeq++
	id := ws.attachSeq
	ch := make(chan struct{})
	ws.detachCh = ch
	ws.lastActiveAt = time.Now().UTC()
	return id, ch
}

// DetachStream 在实时流退出时释放附着占位（仅当 id 仍为当前流时生效）。
func (ws *WebSSHSession) DetachStream(id uint64) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.attachSeq == id && ws.detachCh != nil {
		close(ws.detachCh)
		ws.detachCh = nil
		ws.lastActiveAt = time.Now().UTC()
	}
}

// ReadSinceInto 将尚未消费的 PTY 输出零分配拷入调用方提供的 dst 缓冲；若暂无新数据则惰性创建并返回通知 channel。
func (ws *WebSSHSession) ReadSinceInto(dst []byte, afterSeq uint64) (n int, startSeq, endSeq uint64, truncated, closed bool, exitCode *int, closeErr string, waitCh <-chan struct{}) {
	maxBytes := len(dst)
	if maxBytes <= 0 {
		return 0, 0, afterSeq, false, false, nil, "", nil
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	startSeq = ws.startSeq
	closed = ws.closed
	closeErr = ws.closeErr
	if ws.exitCode != nil {
		v := *ws.exitCode
		exitCode = &v
	}
	cursor := afterSeq
	if cursor == 0 {
		cursor = ws.startSeq
	} else if cursor < ws.startSeq {
		cursor = ws.startSeq
		truncated = true
	} else if cursor > ws.endSeq {
		cursor = ws.endSeq
	}
	avail := int(ws.endSeq - cursor)
	if avail > 0 && ws.ring != nil {
		if avail > maxBytes {
			avail = maxBytes
		}
		pos := (ws.ringHead + int(cursor-ws.startSeq)) & webSSHRingMask
		first := webSSHRingMaxBytes - pos
		if first >= avail {
			copy(dst[:avail], ws.ring[pos:pos+avail])
		} else {
			copy(dst[:first], ws.ring[pos:])
			copy(dst[first:avail], ws.ring[0:avail-first])
		}
		n = avail
		endSeq = cursor + uint64(avail)
	} else {
		endSeq = cursor
		if !closed {
			if ws.notifyCh == nil {
				ws.notifyCh = make(chan struct{})
			}
			waitCh = ws.notifyCh
		}
	}
	return n, startSeq, endSeq, truncated, closed, exitCode, closeErr, waitCh
}

// PendingBytesSince 返回当前游标之后环形缓冲内已积压的可读字节数。
func (ws *WebSSHSession) PendingBytesSince(afterSeq uint64) (int, bool) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	cursor := afterSeq
	if cursor < ws.startSeq {
		cursor = ws.startSeq
	}
	if cursor >= ws.endSeq {
		return 0, ws.closed
	}
	return int(ws.endSeq - cursor), ws.closed
}

// ReadSince 基于单调字节偏移读取尚未消费的 PTY 输出；若暂无新数据则返回等待通知 channel。
func (ws *WebSSHSession) ReadSince(afterSeq uint64, maxBytes int) (chunk []byte, startSeq, endSeq uint64, truncated, closed bool, exitCode *int, closeErr string, waitCh <-chan struct{}) {
	if maxBytes <= 0 || maxBytes > webSSHRingMaxBytes {
		maxBytes = 64 << 10
	}
	pending, _ := ws.PendingBytesSince(afterSeq)
	alloc := pending
	if alloc > maxBytes {
		alloc = maxBytes
	}
	if alloc <= 0 {
		alloc = 1
	}
	buf := make([]byte, alloc)
	n, startSeq, endSeq, truncated, closed, exitCode, closeErr, waitCh := ws.ReadSinceInto(buf, afterSeq)
	if n == 0 {
		return nil, startSeq, endSeq, truncated, closed, exitCode, closeErr, waitCh
	}
	return buf[:n], startSeq, endSeq, truncated, closed, exitCode, closeErr, waitCh
}

// Snapshot 返回该会话的脱敏状态快照。
func (ws *WebSSHSession) Snapshot() WebSSHSessionInfo {
	ws.mu.Lock()
	var rc *int
	if ws.exitCode != nil {
		v := *ws.exitCode
		rc = &v
	}
	cands := make([]model.DirectSSHAddressCandidate, len(ws.Candidates))
	copy(cands, ws.Candidates)
	info := WebSSHSessionInfo{
		SessionID:       ws.ID,
		GrantID:         ws.GrantID,
		HostID:          ws.HostID,
		HostName:        ws.HostName,
		TargetUser:      ws.TargetUser,
		ConnectedAddr:   ws.ConnectedAddr,
		Candidates:      cands,
		HostKeyFP:       ws.HostKeyFP,
		Mode:            ws.Mode,
		Term:            ws.Term,
		Cols:            ws.cols,
		Rows:            ws.rows,
		Attached:        ws.detachCh != nil,
		Via:             ws.Via,
		CreatedAt:       ws.CreatedAt,
		LastActiveAt:    ws.lastActiveAt,
		StartSeq:        ws.startSeq,
		EndSeq:          ws.endSeq,
		IdleTTLSec:      int(webSSHIdleTTL.Seconds()),
		Closed:          ws.closed,
		ExitCode:        rc,
		CloseError:      ws.closeErr,
		TransportMode:   ws.transportMode,
		WebRTCSupported: ws.webrtcSupported,
	}
	if ws.webrtcSupported {
		info.STUNServers = cloneWebRTCSTUNServers()
	}
	ws.mu.Unlock()

	ws.sftpMu.Lock()
	info.SFTPConnected = ws.sftpConn != nil && !ws.sftpConn.closed && !ws.sftpConn.retired
	info.SFTPHomeDir = ws.sftpHome
	ws.sftpMu.Unlock()
	return info
}

type expiredWebSSHItem struct {
	ws      *WebSSHSession
	timeout bool
}

func (m *WebSSHManager) detachExpiredLocked(now time.Time) []expiredWebSSHItem {
	var expired []expiredWebSSHItem
	for id, ws := range m.sessions {
		ws.mu.Lock()
		isClosed := ws.closed
		closedAt := ws.closedAt
		lastActive := ws.lastActiveAt
		attached := ws.detachCh != nil
		ws.mu.Unlock()

		if isClosed && !closedAt.IsZero() && now.Sub(closedAt) > webSSHClosedRetainTTL {
			delete(m.sessions, id)
			expired = append(expired, expiredWebSSHItem{ws: ws})
			continue
		}
		if !isClosed && !attached && now.Sub(lastActive) > webSSHIdleTTL {
			delete(m.sessions, id)
			expired = append(expired, expiredWebSSHItem{ws: ws, timeout: true})
		}
	}
	return expired
}

func closeExpiredWebSSHItems(items []expiredWebSSHItem) {
	for _, it := range items {
		if it.timeout {
			it.ws.CloseWithReason("idle_timeout")
		} else {
			it.ws.closeConnections("expired_cleanup")
		}
	}
}

func (m *WebSSHManager) prune(now time.Time) {
	m.mu.Lock()
	expired := m.detachExpiredLocked(now)
	m.mu.Unlock()
	closeExpiredWebSSHItems(expired)
}

func (s *Service) canAccessWebSSHSession(caller Caller, ws *WebSSHSession) bool {
	if caller.Via == "mcp" && caller.Scope == model.ScopeAdminFull && !caller.IsHostScoped() {
		return true
	}
	return caller.SessionHash != "" && subtle.ConstantTimeCompare([]byte(caller.SessionHash), []byte(ws.SessionHash)) == 1
}

// ResolveReusableDirectSSHGrant 核验调用方持有的未消费一次性 Grant（用于原生 ssh:// 唤起失败时免二次 Passkey 切入 WebSSH）。
func (s *Service) ResolveReusableDirectSSHGrant(caller Caller, hostID, grantID, rawToken, preferredFamily, preferredIP string) (*model.DirectSSHGrantResponse, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return nil, err
	}
	if err := model.SafeHostID(hostID); err != nil {
		return nil, err
	}
	grantID = strings.TrimSpace(grantID)
	rawToken = strings.TrimSpace(rawToken)
	if !model.ValidID(grantID) || !model.ValidSSHGrantToken(rawToken) {
		return nil, fmt.Errorf("%w: invalid reusable ssh grant", ErrBadRequest)
	}
	g, err := s.Meta.GetDirectSSHGrant(grantID)
	if err != nil {
		return nil, err
	}
	if g.HostID != hostID || g.Status != model.SSHGrantStatusPrepared || !time.Now().UTC().Before(g.ExpiresAt) {
		return nil, fmt.Errorf("%w: ssh grant is no longer reusable", ErrForbidden)
	}
	wantSessHash := caller.SessionHash
	if caller.Via == "mcp" && wantSessHash == "" && caller.TokenID != "" {
		wantSessHash = storage.MCPSSHSessionPrefix + caller.TokenID
	}
	if wantSessHash == "" || subtle.ConstantTimeCompare([]byte(g.SessionHash), []byte(wantSessHash)) != 1 {
		return nil, fmt.Errorf("%w: ssh grant belongs to another session", ErrForbidden)
	}
	tokHash := model.HashSSHGrantToken(rawToken)
	if len(tokHash) != len(g.TokenSHA256) || subtle.ConstantTimeCompare([]byte(tokHash), []byte(g.TokenSHA256)) != 1 {
		return nil, fmt.Errorf("%w: ssh grant token mismatch", ErrForbidden)
	}

	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, err
	}
	if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired ||
		h.Profile == model.ProfileMonitorOnly || !h.Modules.Ops || !h.Inbound.SSHEnabled {
		return nil, fmt.Errorf("%w: direct ssh is not available on this host", ErrForbidden)
	}
	if s.GW == nil || !s.GW.IsOnline(h.ID) {
		return nil, errors.New("agent is offline")
	}
	blob, fp, err := model.NormalizeSSHEd25519PubKey(h.SSHHostPubKey)
	if err != nil {
		return nil, fmt.Errorf("agent ssh host public key unavailable: %w", err)
	}
	if h.SSHHostKeyFP != "" {
		fp = h.SSHHostKeyFP
	}
	candidates, defaultPort := s.buildDirectSSHCandidates(h, g.Mode, 0)
	if len(candidates) == 0 || defaultPort <= 0 || defaultPort > 65535 {
		return nil, errors.New("no reachable direct ssh address or port available for this host")
	}
	candidates = prioritizeDirectSSHCandidates(candidates, preferredFamily, preferredIP)
	return &model.DirectSSHGrantResponse{
		GrantID:    g.ID,
		Token:      rawToken,
		Username:   model.SSHGrantUserPrefix + rawToken,
		HostID:     h.ID,
		HostName:   h.Name,
		Addr:       candidates[0].Addr,
		Candidates: candidates,
		Port:       candidates[0].Port,
		HostPubKey: blob,
		HostKeyFP:  fp,
		TargetUser: g.TargetUser,
		Mode:       g.Mode,
		ExpiresAt:  g.ExpiresAt,
		LeaseSec:   g.MaxLeaseSec,
	}, nil
}

func randomWebSSHHex(nBytes int) (string, error) {
	raw := make([]byte, nBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func sanitizeWebSSHAuditReason(raw string, maxLen int) string {
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.TrimSpace(raw))
	if maxLen > 0 && len(clean) > maxLen {
		clean = strings.TrimSpace(clean[:maxLen])
	}
	return clean
}

func resolveHostSSHMode(h *model.Host) string {
	if mode := strings.TrimSpace(h.SSHActualMode); mode != "" && mode != model.SSHModeDisabled {
		return mode
	}
	if h.Inbound.SSHListenPort > 0 {
		return model.SSHModeB1Dedicated
	}
	return model.SSHModeB2Shared
}

func validateWebRTCSSHHost(h *model.Host) error {
	if h == nil {
		return storage.ErrNotFound
	}
	if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired {
		return fmt.Errorf("%w: host %s is not an active agent", ErrForbidden, h.ID)
	}
	if h.Profile == model.ProfileMonitorOnly || !h.Modules.Ops {
		return fmt.Errorf("%w: direct ssh is forbidden on monitor-only or ops-disabled host", ErrForbidden)
	}
	if h.PolicyAllowOps != nil && !*h.PolicyAllowOps {
		return fmt.Errorf("%w: local agent policy forbids ops/ssh on host %s", ErrForbidden, h.ID)
	}
	if !h.Inbound.SSHEnabled {
		return errors.New("direct ssh is not enabled on this host")
	}
	return nil
}

func (m *WebSSHManager) countActiveLocked(ownerKey string) (activeGlobal, activeOwner int) {
	for _, existing := range m.sessions {
		existing.mu.Lock()
		isClosed := existing.closed
		existing.mu.Unlock()
		if isClosed {
			continue
		}
		activeGlobal++
		if existing.OwnerKey == ownerKey {
			activeOwner++
		}
	}
	return activeGlobal, activeOwner
}

func (m *WebSSHManager) registerSession(ws *WebSSHSession) error {
	m.mu.Lock()
	expired := m.detachExpiredLocked(time.Now().UTC())
	activeGlobal, activeOwner := m.countActiveLocked(ws.OwnerKey)
	var regErr error
	switch {
	case activeGlobal >= webSSHMaxGlobalSessions:
		regErr = fmt.Errorf("too many active WebSSH sessions (max %d)", webSSHMaxGlobalSessions)
	case activeOwner >= webSSHMaxOwnerSessions:
		regErr = fmt.Errorf("too many active WebSSH sessions for current login (max %d)", webSSHMaxOwnerSessions)
	default:
		m.sessions[ws.ID] = ws
	}
	m.mu.Unlock()
	closeExpiredWebSSHItems(expired)
	return regErr
}

func (s *Service) notifyWebRTCClose(hostID, sessionID, grantID, reason string) {
	if s == nil || s.GW == nil || strings.TrimSpace(hostID) == "" || strings.TrimSpace(sessionID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), webSSHWebRTCCloseTimeout)
		defer cancel()
		_ = s.GW.SendSSHWebRTCClose(ctx, hostID, protocol.SSHWebRTCCloseMsg{
			SessionID: sessionID,
			GrantID:   grantID,
			Reason:    reason,
		})
	}()
}

func openSSHRelayPTY(client *ssh.Client, term string, cols, rows int) (*ssh.Session, io.WriteCloser, io.Reader, io.Reader, error) {
	sess, err := client.NewSession()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 38400,
		ssh.TTY_OP_OSPEED: 38400,
	}
	if err := sess.RequestPty(term, rows, cols, modes); err != nil {
		_ = sess.Close()
		return nil, nil, nil, nil, fmt.Errorf("request pty failed: %w", err)
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, nil, nil, nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		return nil, nil, nil, nil, err
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		_ = sess.Close()
		return nil, nil, nil, nil, err
	}
	if err := sess.Shell(); err != nil {
		_ = sess.Close()
		return nil, nil, nil, nil, fmt.Errorf("start shell failed: %w", err)
	}
	return sess, stdin, stdout, stderr, nil
}

func startWebSSHRelayLoops(ws *WebSSHSession, gen uint64, client *ssh.Client, sess *ssh.Session, stdout, stderr io.Reader, stopKA <-chan struct{}) {
	pump := func(r io.Reader) {
		buf := make([]byte, 16<<10)
		for {
			n, rerr := r.Read(buf)
			if n > 0 {
				ws.appendOutput(buf[:n])
			}
			if rerr != nil {
				return
			}
		}
	}
	go pump(stdout)
	go pump(stderr)
	go runSSHKeepAlive(client, stopKA, func() {
		ws.markRelayClosed(gen, nil, "ssh keepalive timeout")
	})
	go func() {
		werr := sess.Wait()
		rc := 0
		errMsg := ""
		if werr != nil {
			var ee *ssh.ExitError
			if errors.As(werr, &ee) {
				rc = ee.ExitStatus()
			} else if !errors.Is(werr, io.EOF) {
				errMsg = werr.Error()
			}
		}
		ws.markRelayClosed(gen, &rc, errMsg)
	}()
}

// OpenWebSSHSession 建立一条受 HostMoon 生命周期与主机公钥 pinning 保护的交互式 SSH PTY 会话。
func (s *Service) OpenWebSSHSession(ctx context.Context, caller Caller, req OpenWebSSHSessionRequest, reusedGrant *model.DirectSSHGrantResponse) (WebSSHSessionInfo, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return WebSSHSessionInfo{}, err
	}
	if err := s.ensureWebSSHEnabledForCaller(caller); err != nil {
		return WebSSHSessionInfo{}, err
	}
	transport, err := NormalizeWebSSHTransport(req.Transport)
	if err != nil {
		return WebSSHSessionInfo{}, err
	}
	if transport == "webrtc" {
		if err := RequireDirectSSHWebSession(caller); err != nil {
			return WebSSHSessionInfo{}, err
		}
	}
	hostID := strings.TrimSpace(req.HostID)
	if err := model.SafeHostID(hostID); err != nil {
		return WebSSHSessionInfo{}, err
	}

	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return WebSSHSessionInfo{}, err
	}
	if err := validateWebRTCSSHHost(h); err != nil {
		return WebSSHSessionInfo{}, err
	}
	targetUser, err := s.ResolveDirectSSHTargetUser(h, req.TargetUser)
	if err != nil && reusedGrant == nil {
		return WebSSHSessionInfo{}, err
	}

	canWebRTC := caller.Via != "mcp" && s.GW != nil && s.GW.IsOnline(h.ID) && h.Capabilities.WebRTCSSH
	if transport == "webrtc" && !canWebRTC {
		return WebSSHSessionInfo{}, fmt.Errorf("%w: target agent does not support webrtc direct ssh", ErrBadRequest)
	}

	ownerKey := webSSHOwnerKey(caller)
	mgr := s.webSSH()
	mgr.mu.Lock()
	expired := mgr.detachExpiredLocked(time.Now().UTC())
	activeGlobal, activeOwner := mgr.countActiveLocked(ownerKey)
	mgr.mu.Unlock()
	closeExpiredWebSSHItems(expired)
	if activeGlobal >= webSSHMaxGlobalSessions {
		return WebSSHSessionInfo{}, fmt.Errorf("too many active WebSSH sessions (max %d)", webSSHMaxGlobalSessions)
	}
	if activeOwner >= webSSHMaxOwnerSessions {
		return WebSSHSessionInfo{}, fmt.Errorf("too many active WebSSH sessions for current login (max %d)", webSSHMaxOwnerSessions)
	}

	grant := reusedGrant
	if grant == nil && strings.TrimSpace(req.ReuseGrantID) != "" && strings.TrimSpace(req.ReuseGrantToken) != "" {
		grant, err = s.ResolveReusableDirectSSHGrant(caller, hostID, req.ReuseGrantID, req.ReuseGrantToken, req.PreferredFamily, req.PreferredIP)
		if err != nil {
			return WebSSHSessionInfo{}, err
		}
	}

	term := sanitizeTermName(req.Term)
	cols, rows := clampPTYSize(req.Cols, req.Rows)

	if transport != "relay" && canWebRTC {
		if err := RequireDirectSSHWebSession(caller); err != nil {
			return WebSSHSessionInfo{}, err
		}
		now := time.Now().UTC()
		if !caller.SessionExpiresAt.IsZero() && caller.SessionExpiresAt.Sub(now) < 5*time.Second {
			return WebSSHSessionInfo{}, fmt.Errorf("%w: session or token about to expire, please re-authenticate", ErrForbidden)
		}
		var grantID, reuseID, reuseTok string
		if grant != nil {
			grantID = grant.GrantID
			reuseID = grant.GrantID
			reuseTok = grant.Token
			targetUser = grant.TargetUser
		} else {
			if targetUser == "" {
				return WebSSHSessionInfo{}, err
			}
			gHex, gerr := randomWebSSHHex(12)
			if gerr != nil {
				return WebSSHSessionInfo{}, gerr
			}
			grantID = "wrtc_g_" + gHex
		}
		idHex, ierr := randomWebSSHHex(12)
		if ierr != nil {
			return WebSSHSessionInfo{}, ierr
		}
		ws := &WebSSHSession{
			ID:              "wssh_" + idHex,
			GrantID:         grantID,
			HostID:          h.ID,
			HostName:        h.Name,
			TargetUser:      targetUser,
			ConnectedAddr:   "webrtc-pending",
			HostKeyFP:       strings.TrimSpace(h.SSHHostKeyFP),
			Mode:            resolveHostSSHMode(h),
			SessionHash:     caller.SessionHash,
			OwnerKey:        ownerKey,
			Via:             "webrtc",
			Actor:           caller.Actor,
			SourceIP:        caller.SourceIP,
			TokenID:         caller.TokenID,
			PreferredFamily: req.PreferredFamily,
			PreferredIP:     req.PreferredIP,
			Term:            term,
			CreatedAt:       now,
			transportMode:   "webrtc",
			webrtcSupported: true,
			hadWebRTC:       true,
			reuseGrantID:    reuseID,
			reuseGrantToken: reuseTok,
			onWebRTCClose:   s.notifyWebRTCClose,
			cols:            cols,
			rows:            rows,
			lastActiveAt:    now,
		}
		ws.upstreamRTTMs.Store(-1)
		if rerr := mgr.registerSession(ws); rerr != nil {
			return WebSSHSessionInfo{}, rerr
		}
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "webssh.open", ws.HostID,
			fmt.Sprintf("session=%s grant=%s user=%s transport=webrtc via=%s", ws.ID, ws.GrantID, ws.TargetUser, ws.Via), "ok")
		return ws.Snapshot(), nil
	}

	timeout := time.Duration(req.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = directSSHDefaultDialTime
	}
	if timeout > webSSHMaxDialTime {
		timeout = webSSHMaxDialTime
	}
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if grant == nil {
		grant, err = s.IssueDirectSSHGrantWithOptions(dialCtx, caller, hostID, req.TargetUser, DirectSSHGrantOptions{
			PreferredFamily: req.PreferredFamily,
			PreferredIP:     req.PreferredIP,
		})
		if err != nil {
			return WebSSHSessionInfo{}, err
		}
	}

	clientVersion := "SSH-2.0-HostMoonWebSSH"
	via := "web"
	if caller.Via == "mcp" {
		clientVersion = "SSH-2.0-HostMoonMCP"
		via = "mcp"
	}
	client, connectedAddr, err := DialDirectSSHGrant(dialCtx, grant, clientVersion, timeout)
	if err != nil {
		_ = s.Meta.RevokeDirectSSHGrant(grant.GrantID, "web_ssh_dial_failed")
		return WebSSHSessionInfo{}, err
	}

	sess, stdin, stdout, stderr, err := openSSHRelayPTY(client, term, cols, rows)
	if err != nil {
		_ = client.Close()
		return WebSSHSessionInfo{}, err
	}

	idHex, err := randomWebSSHHex(12)
	if err != nil {
		_ = sess.Close()
		_ = client.Close()
		return WebSSHSessionInfo{}, err
	}
	connectedHost, _, _ := net.SplitHostPort(connectedAddr)
	sessHash := caller.SessionHash
	if caller.Via == "mcp" && sessHash == "" && caller.TokenID != "" {
		sessHash = storage.MCPSSHSessionPrefix + caller.TokenID
	}
	now := time.Now().UTC()
	candsCopy := make([]model.DirectSSHAddressCandidate, len(grant.Candidates))
	copy(candsCopy, grant.Candidates)
	stopKA := make(chan struct{})

	ws := &WebSSHSession{
		ID:              "wssh_" + idHex,
		GrantID:         grant.GrantID,
		HostID:          grant.HostID,
		HostName:        grant.HostName,
		TargetUser:      grant.TargetUser,
		ConnectedAddr:   connectedAddr,
		ConnectedHost:   connectedHost,
		Candidates:      candsCopy,
		HostKeyFP:       grant.HostKeyFP,
		Mode:            grant.Mode,
		SessionHash:     sessHash,
		OwnerKey:        ownerKey,
		Via:             via,
		Actor:           caller.Actor,
		SourceIP:        caller.SourceIP,
		TokenID:         caller.TokenID,
		PreferredFamily: req.PreferredFamily,
		PreferredIP:     req.PreferredIP,
		Term:            term,
		CreatedAt:       now,
		client:          client,
		session:         sess,
		stdin:           stdin,
		stopKA:          stopKA,
		relayGen:        1,
		transportMode:   "relay",
		webrtcSupported: canWebRTC,
		onWebRTCClose:   s.notifyWebRTCClose,
		cols:            cols,
		rows:            rows,
		lastActiveAt:    now,
	}
	ws.upstreamRTTMs.Store(-1)

	if rerr := mgr.registerSession(ws); rerr != nil {
		_ = sess.Close()
		_ = client.Close()
		return WebSSHSessionInfo{}, rerr
	}
	startWebSSHRelayLoops(ws, 1, client, sess, stdout, stderr, stopKA)

	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "web_ssh.session.open", ws.HostID,
		fmt.Sprintf("session=%s grant=%s user=%s addr=%s transport=relay via=%s", ws.ID, ws.GrantID, ws.TargetUser, ws.ConnectedAddr, ws.Via), "ok")
	return ws.Snapshot(), nil
}

// NegotiateWebSSHWebRTC 将浏览器生成的 SDP Offer 经控制面 mTLS 通道下发给目标 Agent 并返回 Answer。
// 若会话当前处于 relay 模式（例如用户主动重试 P2P 直连），仅在成功拿到合法 Answer 后才切换传输并关闭旧 relay 与伴随 SFTP。
func (s *Service) NegotiateWebSSHWebRTC(ctx context.Context, caller Caller, sessionID string, req WebSSHWebRTCOfferRequest) (WebSSHWebRTCAnswerResponse, error) {
	if err := RequireDirectSSHWebSession(caller); err != nil {
		return WebSSHWebRTCAnswerResponse{}, err
	}
	if err := s.ensureWebSSHEnabledForCaller(caller); err != nil {
		return WebSSHWebRTCAnswerResponse{}, err
	}
	ws, err := s.GetWebSSHSession(caller, sessionID)
	if err != nil {
		return WebSSHWebRTCAnswerResponse{}, err
	}
	if strings.TrimSpace(req.OfferSDP) == "" {
		return WebSSHWebRTCAnswerResponse{}, fmt.Errorf("%w: offer_sdp is required", ErrBadRequest)
	}
	if len(req.OfferSDP) > webSSHMaxWebRTCOfferSDPBytes {
		return WebSSHWebRTCAnswerResponse{}, fmt.Errorf("%w: offer_sdp exceeds max size %d bytes", ErrBadRequest, webSSHMaxWebRTCOfferSDPBytes)
	}

	ws.mu.Lock()
	if ws.closed {
		ws.mu.Unlock()
		return WebSSHWebRTCAnswerResponse{}, errors.New("ssh session is closed")
	}
	hostID := ws.HostID
	grantID := ws.GrantID
	sessionHash := ws.SessionHash
	targetUser := ws.TargetUser
	cols, rows := ws.cols, ws.rows
	term := ws.Term
	ws.mu.Unlock()

	if req.Cols > 0 && req.Rows > 0 {
		cols, rows = clampPTYSize(req.Cols, req.Rows)
	} else {
		cols, rows = clampPTYSize(cols, rows)
	}
	if strings.TrimSpace(req.Term) != "" {
		term = sanitizeTermName(req.Term)
	} else {
		term = sanitizeTermName(term)
	}

	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return WebSSHWebRTCAnswerResponse{}, err
	}
	if err := validateWebRTCSSHHost(h); err != nil {
		return WebSSHWebRTCAnswerResponse{}, err
	}
	if s.GW == nil || !s.GW.IsOnline(hostID) {
		return WebSSHWebRTCAnswerResponse{}, errors.New("agent is offline")
	}
	if !h.Capabilities.WebRTCSSH {
		return WebSSHWebRTCAnswerResponse{}, fmt.Errorf("%w: target agent does not support webrtc direct ssh", ErrBadRequest)
	}

	var sessExpMs int64
	if !caller.SessionExpiresAt.IsZero() {
		if !time.Now().UTC().Before(caller.SessionExpiresAt) {
			return WebSSHWebRTCAnswerResponse{}, fmt.Errorf("%w: web session expired", ErrForbidden)
		}
		sessExpMs = caller.SessionExpiresAt.UnixMilli()
	}

	offerMsg := protocol.SSHWebRTCOfferMsg{
		SessionID:    ws.ID,
		GrantID:      grantID,
		SessionRef:   model.DeriveSSHSessionRef(sessionHash),
		TargetUser:   targetUser,
		OfferSDP:     req.OfferSDP,
		Cols:         uint16(cols),
		Rows:         uint16(rows),
		Term:         term,
		Actor:        caller.Actor,
		ClientIP:     caller.SourceIP,
		STUNServers:  cloneWebRTCSTUNServers(),
		SessionExpMs: sessExpMs,
		// WebRTC 直连不走传统 SSH 15s RenewLease 续租心跳；使用 8h 会话上限，仍严格受 SessionExpMs、
		// 登出/关闭 web_ssh_enabled/吊销 Grant 时即时推送的 MsgSSHWebRTCClose 及 Agent 24h 硬上界约束。
		MaxLeaseSec: 8 * 3600,
	}
	offerCtx, cancel := context.WithTimeout(ctx, webSSHWebRTCOfferTimeout)
	defer cancel()
	resp, offerErr := s.GW.SendSSHWebRTCOffer(offerCtx, hostID, offerMsg)
	if offerErr == nil && strings.TrimSpace(resp.Error) != "" {
		offerErr = errors.New(strings.TrimSpace(resp.Error))
	}
	if offerErr == nil && strings.TrimSpace(resp.AnswerSDP) == "" {
		offerErr = errors.New("agent returned empty webrtc answer sdp")
	}
	if offerErr != nil {
		// 严禁在审计日志中记录 OfferSDP / AnswerSDP 明文
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "webssh.webrtc_offer", hostID,
			fmt.Sprintf("session=%s candidate_count=%d err=%s", ws.ID, resp.CandidateCount, sanitizeWebSSHAuditReason(offerErr.Error(), 160)), "error")
		return WebSSHWebRTCAnswerResponse{}, offerErr
	}

	gotFP := strings.TrimSpace(resp.HostKeyFP)
	var prevRelay detachedRelayConns
	var hadRelay bool
	var outFP string

	ws.mu.Lock()
	if ws.closed {
		ws.mu.Unlock()
		s.notifyWebRTCClose(hostID, ws.ID, grantID, "session_closed_during_offer")
		return WebSSHWebRTCAnswerResponse{}, errors.New("ssh session is closed")
	}
	if ws.HostKeyFP != "" && gotFP != "" && subtle.ConstantTimeCompare([]byte(ws.HostKeyFP), []byte(gotFP)) != 1 {
		ws.mu.Unlock()
		s.notifyWebRTCClose(hostID, ws.ID, grantID, "host_key_mismatch")
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "webssh.webrtc_offer", hostID,
			fmt.Sprintf("session=%s candidate_count=%d err=host_key_mismatch", ws.ID, resp.CandidateCount), "alert")
		return WebSSHWebRTCAnswerResponse{}, storage.ErrSSHHostKeyChanged
	}
	hadRelay = ws.client != nil || ws.session != nil || ws.stdin != nil
	if hadRelay {
		prevRelay = ws.detachRelayLocked()
	}
	ws.transportMode = "webrtc"
	ws.webrtcSupported = true
	ws.hadWebRTC = true
	ws.webrtcConnID = strings.TrimSpace(resp.ConnectionID)
	ws.ConnectedAddr = "webrtc-p2p"
	ws.ConnectedHost = ""
	ws.Via = "webrtc"
	ws.cols = cols
	ws.rows = rows
	ws.Term = term
	ws.lastActiveAt = time.Now().UTC()
	if ws.HostKeyFP == "" && gotFP != "" {
		ws.HostKeyFP = gotFP
	}
	outFP = gotFP
	if outFP == "" {
		outFP = ws.HostKeyFP
	}
	ws.mu.Unlock()

	if hadRelay {
		ws.retireSFTP(true)
		prevRelay.close()
	}

	// 严禁在审计日志中记录 OfferSDP / AnswerSDP 明文
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "webssh.webrtc_offer", hostID,
		fmt.Sprintf("session=%s conn=%s candidate_count=%d", ws.ID, strings.TrimSpace(resp.ConnectionID), resp.CandidateCount), "ok")
	return WebSSHWebRTCAnswerResponse{
		SessionID:      ws.ID,
		ConnectionID:   strings.TrimSpace(resp.ConnectionID),
		AnswerSDP:      resp.AnswerSDP,
		HostKeyFP:      outFP,
		CandidateCount: resp.CandidateCount,
	}, nil
}

// FallbackWebSSHSessionToRelay 将 WebRTC 会话降级回服务端 WSS 中转 SSH 模式（若已处于活跃 relay 模式则幂等返回）。
// 该会话在创建入口已通过 Passkey Step-Up 核验，因此优先消费暂存 reusable grant，过期时内部重签 Grant 而不放宽外部 HTTP API 校验。
func (s *Service) FallbackWebSSHSessionToRelay(ctx context.Context, caller Caller, sessionID string, req WebSSHFallbackRequest) (WebSSHSessionInfo, error) {
	if err := RequireDirectSSHWebSession(caller); err != nil {
		return WebSSHSessionInfo{}, err
	}
	if err := s.ensureWebSSHEnabledForCaller(caller); err != nil {
		return WebSSHSessionInfo{}, err
	}
	ws, err := s.GetWebSSHSession(caller, sessionID)
	if err != nil {
		return WebSSHSessionInfo{}, err
	}

	ws.mu.Lock()
	if ws.closed {
		ws.mu.Unlock()
		return WebSSHSessionInfo{}, errors.New("ssh session is closed")
	}
	if ws.transportMode == "relay" && ws.client != nil {
		ws.lastActiveAt = time.Now().UTC()
		ws.mu.Unlock()
		return ws.Snapshot(), nil
	}
	hostID := ws.HostID
	targetUser := ws.TargetUser
	oldGrantID := ws.GrantID
	prefFamily := ws.PreferredFamily
	prefIP := ws.PreferredIP
	reuseID := ws.reuseGrantID
	reuseTok := ws.reuseGrantToken
	hadWebRTC := ws.hadWebRTC || ws.transportMode == "webrtc" || ws.webrtcConnID != ""
	prevWebRTCConnID := ws.webrtcConnID
	cols, rows := ws.cols, ws.rows
	term := ws.Term
	ws.mu.Unlock()

	if req.Cols > 0 && req.Rows > 0 {
		cols, rows = clampPTYSize(req.Cols, req.Rows)
	} else {
		cols, rows = clampPTYSize(cols, rows)
	}
	if strings.TrimSpace(req.Term) != "" {
		term = sanitizeTermName(req.Term)
	} else {
		term = sanitizeTermName(term)
	}

	if hadWebRTC {
		s.notifyWebRTCClose(hostID, ws.ID, oldGrantID, "fallback_to_relay")
	}

	dialCtx, cancel := context.WithTimeout(ctx, directSSHDefaultDialTime)
	defer cancel()

	var grant *model.DirectSSHGrantResponse
	usedReuse := false
	if reuseID != "" && reuseTok != "" {
		if g, rerr := s.ResolveReusableDirectSSHGrant(caller, hostID, reuseID, reuseTok, prefFamily, prefIP); rerr == nil {
			grant = g
			usedReuse = true
		}
	}
	if grant == nil {
		// 会话归属当前真实未过期 Web Session 且创建时已通过 Passkey Step-Up，沿用内部签发逻辑（与 acquireSessionSFTP 一致）
		grant, err = s.IssueDirectSSHGrantWithOptions(dialCtx, caller, hostID, targetUser, DirectSSHGrantOptions{
			PreferredFamily: prefFamily,
			PreferredIP:     prefIP,
		})
		if err != nil {
			return WebSSHSessionInfo{}, err
		}
	}

	client, connectedAddr, err := DialDirectSSHGrant(dialCtx, grant, "SSH-2.0-HostMoonWebSSH", directSSHDefaultDialTime)
	if err != nil {
		_ = s.Meta.RevokeDirectSSHGrant(grant.GrantID, "web_ssh_fallback_dial_failed")
		if usedReuse {
			ws.mu.Lock()
			if ws.reuseGrantID == reuseID {
				ws.reuseGrantID = ""
				ws.reuseGrantToken = ""
			}
			ws.mu.Unlock()
		}
		return WebSSHSessionInfo{}, err
	}

	sshSess, stdin, stdout, stderr, err := openSSHRelayPTY(client, term, cols, rows)
	if err != nil {
		_ = client.Close()
		return WebSSHSessionInfo{}, err
	}

	connectedHost, _, _ := net.SplitHostPort(connectedAddr)
	candsCopy := make([]model.DirectSSHAddressCandidate, len(grant.Candidates))
	copy(candsCopy, grant.Candidates)
	stopKA := make(chan struct{})

	var closeConcurrentWebRTC bool
	var concurrentGrantID string
	var gen uint64

	ws.mu.Lock()
	if ws.closed {
		ws.mu.Unlock()
		_ = sshSess.Close()
		_ = client.Close()
		return WebSSHSessionInfo{}, errors.New("ssh session is closed")
	}
	if ws.transportMode == "relay" && ws.client != nil {
		ws.lastActiveAt = time.Now().UTC()
		ws.mu.Unlock()
		_ = sshSess.Close()
		_ = client.Close()
		return ws.Snapshot(), nil
	}
	if ws.webrtcConnID != "" && ws.webrtcConnID != prevWebRTCConnID {
		closeConcurrentWebRTC = true
		concurrentGrantID = ws.GrantID
	}
	ws.relayGen++
	gen = ws.relayGen
	ws.client = client
	ws.session = sshSess
	ws.stdin = stdin
	ws.stopKA = stopKA
	ws.GrantID = grant.GrantID
	ws.ConnectedAddr = connectedAddr
	ws.ConnectedHost = connectedHost
	ws.Candidates = candsCopy
	ws.HostKeyFP = grant.HostKeyFP
	ws.Mode = grant.Mode
	ws.Term = term
	ws.cols = cols
	ws.rows = rows
	ws.transportMode = "relay"
	ws.Via = "webssh"
	ws.webrtcConnID = ""
	ws.reuseGrantID = ""
	ws.reuseGrantToken = ""
	ws.lastActiveAt = time.Now().UTC()
	ws.upstreamRTTMs.Store(-1)
	ws.lastRTTProbeNano.Store(0)
	ws.mu.Unlock()

	if closeConcurrentWebRTC {
		s.notifyWebRTCClose(hostID, ws.ID, concurrentGrantID, "fallback_to_relay")
	}
	startWebSSHRelayLoops(ws, gen, client, sshSess, stdout, stderr, stopKA)

	reason := sanitizeWebSSHAuditReason(req.Reason, 120)
	if reason == "" {
		reason = "unspecified"
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "webssh.fallback", hostID,
		fmt.Sprintf("session=%s grant=%s addr=%s reason=%s", ws.ID, grant.GrantID, connectedAddr, reason), "ok")
	return ws.Snapshot(), nil
}

func runSSHKeepAlive(client *ssh.Client, stop <-chan struct{}, onTimeout func()) {
	ticker := time.NewTicker(webSSHKeepAliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			done := make(chan error, 1)
			go func() {
				_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
				done <- err
			}()
			timer := time.NewTimer(webSSHKeepAliveTimeout)
			select {
			case <-stop:
				timer.Stop()
				return
			case err := <-done:
				timer.Stop()
				if err != nil {
					if onTimeout != nil {
						onTimeout()
					}
					return
				}
			case <-timer.C:
				if onTimeout != nil {
					onTimeout()
				}
				return
			}
		}
	}
}

// GetWebSSHSession 按 session_id 获取受权 WebSSH 会话对象（供 WebSocket 与 SFTP 子操作使用）。
func (s *Service) GetWebSSHSession(caller Caller, sessionID string) (*WebSSHSession, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return nil, err
	}
	if err := s.ensureWebSSHEnabledForCaller(caller); err != nil {
		return nil, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if !strings.HasPrefix(sessionID, "wssh_") || !model.ValidID(sessionID) {
		return nil, model.ErrInvalidID
	}
	mgr := s.webSSH()
	mgr.mu.Lock()
	expired := mgr.detachExpiredLocked(time.Now().UTC())
	ws, ok := mgr.sessions[sessionID]
	mgr.mu.Unlock()
	closeExpiredWebSSHItems(expired)
	if !ok {
		return nil, storage.ErrNotFound
	}
	if !s.canAccessWebSSHSession(caller, ws) {
		return nil, fmt.Errorf("%w: web ssh session belongs to another login session", ErrForbidden)
	}
	return ws, nil
}

// ListWebSSHSessions 列出调用方可见的 WebSSH 会话（可选按 host_id 过滤，自动清理超时会话）。
func (s *Service) ListWebSSHSessions(caller Caller, hostID string, includeClosed bool) ([]WebSSHSessionInfo, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return nil, err
	}
	if caller.Via != "mcp" {
		cfg, err := s.Meta.GetDirectSSHSettings()
		if err != nil {
			return nil, err
		}
		if !cfg.ShouldEnableWebSSH() {
			return []WebSSHSessionInfo{}, nil
		}
	}
	hostID = strings.TrimSpace(hostID)
	if hostID != "" {
		if err := model.SafeHostID(hostID); err != nil {
			return nil, err
		}
	}
	mgr := s.webSSH()
	mgr.mu.Lock()
	expired := mgr.detachExpiredLocked(time.Now().UTC())
	list := make([]*WebSSHSession, 0, len(mgr.sessions))
	for _, ws := range mgr.sessions {
		if !s.canAccessWebSSHSession(caller, ws) {
			continue
		}
		if hostID != "" && ws.HostID != hostID {
			continue
		}
		list = append(list, ws)
	}
	mgr.mu.Unlock()
	closeExpiredWebSSHItems(expired)

	out := make([]WebSSHSessionInfo, 0, len(list))
	for _, ws := range list {
		snap := ws.Snapshot()
		if !includeClosed && snap.Closed {
			continue
		}
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// PollWebSSHSession 写入可选输入/窗口尺寸后，按 after_seq 游标长轮询读取 PTY 输出（供 MCP 与非 WS 场景无损对等复用）。
func (s *Service) PollWebSSHSession(ctx context.Context, caller Caller, sessionID string, input []byte, cols, rows int, afterSeq uint64, waitMs, maxBytes int, asBase64 bool) (WebSSHPollResult, error) {
	ws, err := s.GetWebSSHSession(caller, sessionID)
	if err != nil {
		return WebSSHPollResult{}, err
	}
	if cols > 0 && rows > 0 {
		_ = ws.Resize(cols, rows)
	}
	if len(input) > 0 {
		if werr := ws.WriteInput(input); werr != nil {
			chunk, startSeq, endSeq, trunc, closed, rc, closeErr, _ := ws.ReadSince(afterSeq, maxBytes)
			res := buildPollResult(ws.ID, chunk, startSeq, endSeq, trunc, closed, rc, closeErr, asBase64)
			return res, werr
		}
	}
	if waitMs < 0 {
		waitMs = 0
	}
	if waitMs > 15000 {
		waitMs = 15000
	}
	deadline := time.Now().Add(time.Duration(waitMs) * time.Millisecond)
	for {
		chunk, startSeq, endSeq, trunc, closed, rc, closeErr, waitCh := ws.ReadSince(afterSeq, maxBytes)
		if len(chunk) > 0 || closed || waitMs == 0 {
			return buildPollResult(ws.ID, chunk, startSeq, endSeq, trunc, closed, rc, closeErr, asBase64), nil
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return buildPollResult(ws.ID, chunk, startSeq, endSeq, trunc, closed, rc, closeErr, asBase64), nil
		}
		timer := time.NewTimer(rem)
		select {
		case <-waitCh:
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			return buildPollResult(ws.ID, nil, startSeq, endSeq, trunc, closed, rc, closeErr, asBase64), nil
		case <-timer.C:
			chunk, startSeq, endSeq, trunc, closed, rc, closeErr, _ = ws.ReadSince(afterSeq, maxBytes)
			return buildPollResult(ws.ID, chunk, startSeq, endSeq, trunc, closed, rc, closeErr, asBase64), nil
		}
	}
}

func buildPollResult(sessionID string, chunk []byte, startSeq, endSeq uint64, trunc, closed bool, rc *int, closeErr string, asBase64 bool) WebSSHPollResult {
	res := WebSSHPollResult{
		SessionID:  sessionID,
		StartSeq:   startSeq,
		EndSeq:     endSeq,
		Truncated:  trunc,
		Closed:     closed,
		ExitCode:   rc,
		CloseError: closeErr,
	}
	if len(chunk) > 0 {
		if asBase64 {
			res.DataBase64 = base64.StdEncoding.EncodeToString(chunk)
		} else {
			res.Output = string(chunk)
		}
	}
	return res
}

// CloseWebSSHSession 主动关闭并移除指定 WebSSH 会话及其伴随 SFTP 连接。
func (s *Service) CloseWebSSHSession(caller Caller, sessionID string) error {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return err
	}
	sessionID = strings.TrimSpace(sessionID)
	if !strings.HasPrefix(sessionID, "wssh_") || !model.ValidID(sessionID) {
		return model.ErrInvalidID
	}
	mgr := s.webSSH()
	mgr.mu.Lock()
	ws, ok := mgr.sessions[sessionID]
	if ok && s.canAccessWebSSHSession(caller, ws) {
		delete(mgr.sessions, sessionID)
	}
	mgr.mu.Unlock()
	if !ok {
		return nil
	}
	if !s.canAccessWebSSHSession(caller, ws) {
		return fmt.Errorf("%w: web ssh session belongs to another login session", ErrForbidden)
	}
	ws.mu.Lock()
	grantID := ws.GrantID
	ws.mu.Unlock()
	ws.CloseWithReason("closed_by_user")
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "web_ssh.session.close", ws.HostID,
		fmt.Sprintf("session=%s grant=%s", ws.ID, grantID), "ok")
	return nil
}

// CloseWebSSHSessionsBySessionHash 在 Web 会话登出或吊销时立即断开其下全部 WebSSH 及伴随 SFTP 连接。
func (s *Service) CloseWebSSHSessionsBySessionHash(sessionHash, reason string) int {
	if strings.TrimSpace(sessionHash) == "" {
		return 0
	}
	return s.closeWebSSHSessionsMatching(reason, func(ws *WebSSHSession) bool {
		return ws.SessionHash == sessionHash
	})
}

// CloseWebSSHSessionsByGrantID 在单条 SSH 连接被撤销时同步关闭对应 WebSSH 会话。
func (s *Service) CloseWebSSHSessionsByGrantID(grantID, reason string) int {
	if strings.TrimSpace(grantID) == "" {
		return 0
	}
	return s.closeWebSSHSessionsMatching(reason, func(ws *WebSSHSession) bool {
		ws.mu.Lock()
		matched := ws.GrantID == grantID || ws.reuseGrantID == grantID
		ws.mu.Unlock()
		return matched
	})
}

// CloseWebSSHSessionsByHostID 在主机关闭 SSH 或删除时同步关闭关联 WebSSH 会话。
func (s *Service) CloseWebSSHSessionsByHostID(hostID, reason string) int {
	if strings.TrimSpace(hostID) == "" {
		return 0
	}
	return s.closeWebSSHSessionsMatching(reason, func(ws *WebSSHSession) bool {
		return ws.HostID == hostID
	})
}

// CloseAllWebSSHSessions 关闭全部（或仅 Web 通道）活跃 WebSSH 会话（例如管理员关闭 WebSSH 开关时即时生效）。
func (s *Service) CloseAllWebSSHSessions(webOnly bool, reason string) int {
	return s.closeWebSSHSessionsMatching(reason, func(ws *WebSSHSession) bool {
		if !webOnly {
			return true
		}
		ws.mu.Lock()
		via := ws.Via
		ws.mu.Unlock()
		return via != "mcp"
	})
}

func (s *Service) closeWebSSHSessionsMatching(reason string, pred func(*WebSSHSession) bool) int {
	mgr := s.webSSH()
	mgr.mu.Lock()
	var targets []*WebSSHSession
	for id, ws := range mgr.sessions {
		if pred(ws) {
			targets = append(targets, ws)
			delete(mgr.sessions, id)
		}
	}
	mgr.mu.Unlock()
	for _, ws := range targets {
		ws.CloseWithReason(reason)
	}
	return len(targets)
}

// --- 伴随 SFTP 连接（因 Agent 单条直连 SSH 仅允许单一 session，按需绑定独立 SFTP 连接并随终端共生死） ---

func (s *Service) acquireSessionSFTP(ctx context.Context, caller Caller, ws *WebSSHSession) (*sftpHandle, error) {
	ws.mu.Lock()
	closed := ws.closed
	ws.lastActiveAt = time.Now().UTC()
	ws.mu.Unlock()
	if closed {
		return nil, errors.New("web ssh session is closed")
	}

	ws.sftpMu.Lock()
	if ws.sftpConn != nil && ws.sftpConn.acquire() {
		h := ws.sftpConn
		ws.sftpMu.Unlock()
		return h, nil
	}
	defer ws.sftpMu.Unlock()

	// 二次校验避免竞争重复拨号
	if ws.sftpConn != nil && ws.sftpConn.acquire() {
		return ws.sftpConn, nil
	}
	ws.mu.Lock()
	if ws.closed {
		ws.mu.Unlock()
		return nil, errors.New("web ssh session is closed")
	}
	connectedHost := ws.ConnectedHost
	ws.mu.Unlock()

	dialCtx, cancel := context.WithTimeout(ctx, directSSHDefaultDialTime)
	defer cancel()
	prefIP := ws.PreferredIP
	if connectedHost != "" {
		prefIP = connectedHost
	}
	grant, err := s.IssueDirectSSHGrantWithOptions(dialCtx, caller, ws.HostID, ws.TargetUser, DirectSSHGrantOptions{
		PreferredFamily: ws.PreferredFamily,
		PreferredIP:     prefIP,
	})
	if err != nil {
		return nil, fmt.Errorf("issue companion sftp grant failed: %w", err)
	}
	clientVer := "SSH-2.0-HostMoonWebSFTP"
	if caller.Via == "mcp" {
		clientVer = "SSH-2.0-HostMoonMCPSFTP"
	}
	sshClient, addr, err := DialDirectSSHGrant(dialCtx, grant, clientVer, directSSHDefaultDialTime)
	if err != nil {
		_ = s.Meta.RevokeDirectSSHGrant(grant.GrantID, "web_sftp_dial_failed")
		return nil, fmt.Errorf("connect companion sftp failed: %w", err)
	}
	sc, err := sftp.NewClient(
		sshClient,
		sftp.UseConcurrentWrites(true),
		sftp.UseConcurrentReads(true),
		sftp.UseFstat(true),
		sftp.MaxConcurrentRequestsPerFile(webSFTPMaxConcurrency),
		sftp.MaxPacketUnchecked(webSFTPPacketBytes),
	)
	if err != nil {
		_ = sshClient.Close()
		return nil, fmt.Errorf("start sftp subsystem failed: %w", err)
	}
	homeDir, err := sc.Getwd()
	if err != nil || strings.TrimSpace(homeDir) == "" || !strings.HasPrefix(homeDir, "/") {
		homeDir = "/"
	} else {
		homeDir = path.Clean(homeDir)
	}

	ws.mu.Lock()
	closedAfterDial := ws.closed
	ws.mu.Unlock()
	if closedAfterDial {
		_ = sc.Close()
		_ = sshClient.Close()
		return nil, errors.New("web ssh session is closed")
	}

	handle := &sftpHandle{
		sshClient: sshClient,
		client:    sc,
		homeDir:   homeDir,
		refs:      1,
	}
	ws.sftpConn = handle
	ws.sftpHome = homeDir
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "web_ssh.sftp.open", ws.HostID,
		fmt.Sprintf("session=%s grant=%s user=%s addr=%s", ws.ID, grant.GrantID, ws.TargetUser, addr), "ok")
	return handle, nil
}

func (ws *WebSSHSession) resetSessionSFTP(target *sftpHandle) {
	ws.sftpMu.Lock()
	if ws.sftpConn == target {
		ws.sftpConn = nil
	}
	ws.sftpMu.Unlock()
	if target != nil {
		target.retire(false)
	}
}

func isSFTPTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, sftp.ErrSSHFxNoConnection) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection lost") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "use of closed network connection") ||
		strings.Contains(msg, "eof")
}

func (s *Service) withSessionSFTP(ctx context.Context, caller Caller, sessionID string, fn func(ws *WebSSHSession, h *sftpHandle) error) error {
	ws, err := s.GetWebSSHSession(caller, sessionID)
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		h, aerr := s.acquireSessionSFTP(ctx, caller, ws)
		if aerr != nil {
			return aerr
		}
		err = fn(ws, h)
		h.release()
		if err == nil {
			ws.Touch()
			return nil
		}
		lastErr = err
		if attempt == 0 && isSFTPTransportError(err) {
			ws.resetSessionSFTP(h)
			continue
		}
		return mapSFTPError(err)
	}
	return mapSFTPError(lastErr)
}

func mapSFTPError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, sftp.ErrSSHFxNoSuchFile) {
		return fmt.Errorf("%w: %s", storage.ErrNotFound, err.Error())
	}
	if errors.Is(err, os.ErrPermission) || errors.Is(err, sftp.ErrSSHFxPermissionDenied) {
		return fmt.Errorf("%w: %s", ErrForbidden, err.Error())
	}
	return err
}

func cleanSFTPRemotePath(raw, homeDir string) (string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("%w: remote path contains null byte", ErrBadRequest)
	}
	if homeDir == "" || !strings.HasPrefix(homeDir, "/") {
		homeDir = "/"
	}
	p := strings.TrimSpace(raw)
	switch {
	case p == "", p == ".", p == "~":
		return path.Clean(homeDir), nil
	case strings.HasPrefix(p, "~/"):
		return path.Clean(path.Join(homeDir, p[2:])), nil
	case strings.HasPrefix(p, "/"):
		return path.Clean(p), nil
	default:
		return path.Clean(path.Join(homeDir, p)), nil
	}
}

func parseSFTPOctalMode(raw string) (os.FileMode, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "0o")
	s = strings.TrimPrefix(s, "0O")
	if len(s) < 3 || len(s) > 4 {
		return 0, fmt.Errorf("%w: mode must be 3 or 4 octal digits (e.g. 0644, 0755)", ErrBadRequest)
	}
	v, err := strconv.ParseUint(s, 8, 32)
	if err != nil || v > 0o7777 {
		return 0, fmt.Errorf("%w: invalid octal file mode %q", ErrBadRequest, raw)
	}
	return os.FileMode(v), nil
}

func baseFileInfoToSFTPEntry(fullPath string, fi os.FileInfo) WebSSHSFTPEntry {
	mode := fi.Mode()
	ent := WebSSHSFTPEntry{
		Name:      fi.Name(),
		Path:      fullPath,
		IsDir:     fi.IsDir(),
		IsSymlink: mode&os.ModeSymlink != 0,
		Size:      fi.Size(),
		Mode:      mode.String(),
		ModeOctal: fmt.Sprintf("%04o", mode.Perm()),
		ModTime:   fi.ModTime().UTC(),
	}
	if st, ok := fi.Sys().(*sftp.FileStat); ok && st != nil {
		ent.UID = st.UID
		ent.GID = st.GID
	}
	return ent
}

func resolveSFTPSymlink(client *sftp.Client, ent *WebSSHSFTPEntry) {
	if target, err := client.ReadLink(ent.Path); err == nil {
		ent.LinkTarget = target
	}
	if resolved, err := client.Stat(ent.Path); err == nil {
		ent.IsDir = resolved.IsDir()
		if !ent.IsDir {
			ent.Size = resolved.Size()
		}
	}
}

func fileInfoToSFTPEntry(client *sftp.Client, fullPath string, fi os.FileInfo) WebSSHSFTPEntry {
	ent := baseFileInfoToSFTPEntry(fullPath, fi)
	if ent.IsSymlink {
		resolveSFTPSymlink(client, &ent)
	}
	return ent
}

// WebSSHSFTPList 列出远端 SFTP 目录内容（并发解析符号链接、预计算小写名排序，目录优先）。
func (s *Service) WebSSHSFTPList(ctx context.Context, caller Caller, sessionID, rawPath string) (WebSSHSFTPListResponse, error) {
	var resp WebSSHSFTPListResponse
	err := s.withSessionSFTP(ctx, caller, sessionID, func(_ *WebSSHSession, h *sftpHandle) error {
		target, perr := cleanSFTPRemotePath(rawPath, h.homeDir)
		if perr != nil {
			return perr
		}
		infos, rerr := h.client.ReadDir(target)
		if rerr != nil {
			return rerr
		}
		truncated := false
		if len(infos) > webSFTPMaxListEntries {
			infos = infos[:webSFTPMaxListEntries]
			truncated = true
		}
		entries := make([]WebSSHSFTPEntry, len(infos))
		var symlinkIdxs []int
		for i, fi := range infos {
			childPath := path.Join(target, fi.Name())
			entries[i] = baseFileInfoToSFTPEntry(childPath, fi)
			if entries[i].IsSymlink {
				symlinkIdxs = append(symlinkIdxs, i)
			}
		}
		if len(symlinkIdxs) > 0 {
			workers := webSFTPDirConcurrency
			if len(symlinkIdxs) < workers {
				workers = len(symlinkIdxs)
			}
			jobs := make(chan int, len(symlinkIdxs))
			for _, idx := range symlinkIdxs {
				jobs <- idx
			}
			close(jobs)
			var wg sync.WaitGroup
			wg.Add(workers)
			for w := 0; w < workers; w++ {
				go func() {
					defer wg.Done()
					for idx := range jobs {
						if ctx.Err() != nil {
							return
						}
						resolveSFTPSymlink(h.client, &entries[idx])
					}
				}()
			}
			wg.Wait()
		}
		type sortItem struct {
			entry WebSSHSFTPEntry
			lower string
		}
		decorated := make([]sortItem, len(entries))
		for i := range entries {
			decorated[i] = sortItem{entry: entries[i], lower: strings.ToLower(entries[i].Name)}
		}
		sort.Slice(decorated, func(i, j int) bool {
			if decorated[i].entry.IsDir != decorated[j].entry.IsDir {
				return decorated[i].entry.IsDir
			}
			if decorated[i].lower != decorated[j].lower {
				return decorated[i].lower < decorated[j].lower
			}
			return decorated[i].entry.Name < decorated[j].entry.Name
		})
		for i := range decorated {
			entries[i] = decorated[i].entry
		}
		parent := ""
		if target != "/" {
			parent = path.Dir(target)
		}
		resp = WebSSHSFTPListResponse{
			CWD:       target,
			HomeDir:   h.homeDir,
			Parent:    parent,
			Truncated: truncated,
			Entries:   entries,
		}
		return nil
	})
	return resp, err
}

// WebSSHSFTPStat 获取远端单个文件/目录/符号链接元信息。
func (s *Service) WebSSHSFTPStat(ctx context.Context, caller Caller, sessionID, rawPath string) (WebSSHSFTPEntry, error) {
	var ent WebSSHSFTPEntry
	err := s.withSessionSFTP(ctx, caller, sessionID, func(_ *WebSSHSession, h *sftpHandle) error {
		target, perr := cleanSFTPRemotePath(rawPath, h.homeDir)
		if perr != nil {
			return perr
		}
		fi, serr := h.client.Lstat(target)
		if serr != nil {
			return serr
		}
		ent = fileInfoToSFTPEntry(h.client, target, fi)
		return nil
	})
	return ent, err
}

// WebSSHSFTPRead 读取远端文本文件或按偏移读取 base64 二进制分块（带 SHA-256 校验）。
func (s *Service) WebSSHSFTPRead(ctx context.Context, caller Caller, sessionID, rawPath string, offset int64, maxBytes int, encoding string) (WebSSHSFTPReadResponse, error) {
	if offset < 0 {
		return WebSSHSFTPReadResponse{}, fmt.Errorf("%w: offset must be >= 0", ErrBadRequest)
	}
	if maxBytes <= 0 {
		maxBytes = webSFTPDefaultReadBytes
	}
	if maxBytes > webSFTPMaxReadBytes {
		maxBytes = webSFTPMaxReadBytes
	}
	enc := strings.ToLower(strings.TrimSpace(encoding))
	if enc == "" {
		enc = "utf8"
	}
	if enc != "utf8" && enc != "base64" {
		return WebSSHSFTPReadResponse{}, fmt.Errorf("%w: encoding must be utf8 or base64", ErrBadRequest)
	}

	var resp WebSSHSFTPReadResponse
	err := s.withSessionSFTP(ctx, caller, sessionID, func(_ *WebSSHSession, h *sftpHandle) error {
		target, perr := cleanSFTPRemotePath(rawPath, h.homeDir)
		if perr != nil {
			return perr
		}
		fi, serr := h.client.Stat(target)
		if serr != nil {
			return serr
		}
		if fi.IsDir() {
			return fmt.Errorf("%w: path is a directory", ErrBadRequest)
		}
		f, oerr := h.client.Open(target)
		if oerr != nil {
			return oerr
		}
		defer f.Close()
		want := int64(maxBytes) + 1
		if remain := fi.Size() - offset; remain >= 0 && remain < want {
			want = remain
		}
		var data []byte
		if want > 0 {
			buf := make([]byte, want)
			n, rerr := f.ReadAt(buf, offset)
			if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
				return rerr
			}
			data = buf[:n]
		}
		truncated := len(data) > maxBytes
		if truncated {
			data = data[:maxBytes]
		}
		eof := !truncated && offset+int64(len(data)) >= fi.Size()
		probeLen := len(data)
		if probeLen > 8192 {
			probeLen = 8192
		}
		isBinary := bytes.IndexByte(data[:probeLen], 0) >= 0
		sum := sha256.Sum256(data)
		resp = WebSSHSFTPReadResponse{
			Path:      target,
			Name:      path.Base(target),
			Size:      fi.Size(),
			Offset:    offset,
			BytesRead: len(data),
			EOF:       eof,
			Truncated: truncated,
			IsBinary:  isBinary,
			Encoding:  enc,
			ModeOctal: fmt.Sprintf("%04o", fi.Mode().Perm()),
			ModTime:   fi.ModTime().UTC(),
			SHA256:    hex.EncodeToString(sum[:]),
		}
		if enc == "base64" {
			resp.ContentBase64 = base64.StdEncoding.EncodeToString(data)
		} else if !isBinary {
			resp.Content = string(data)
		}
		return nil
	})
	return resp, err
}

// WebSSHSFTPWrite 写入 UTF-8 文本或 base64 分块数据到远端文件。
func (s *Service) WebSSHSFTPWrite(ctx context.Context, caller Caller, sessionID string, req WebSSHSFTPWriteRequest) (WebSSHSFTPWriteResponse, error) {
	if strings.TrimSpace(req.Path) == "" {
		return WebSSHSFTPWriteResponse{}, fmt.Errorf("%w: path is required", ErrBadRequest)
	}
	if req.Offset < 0 {
		return WebSSHSFTPWriteResponse{}, fmt.Errorf("%w: offset must be >= 0", ErrBadRequest)
	}
	var payload []byte
	if req.HasBase64 || req.ContentBase64 != "" {
		dec, err := base64.StdEncoding.DecodeString(req.ContentBase64)
		if err != nil {
			return WebSSHSFTPWriteResponse{}, fmt.Errorf("%w: invalid content_base64", ErrBadRequest)
		}
		payload = dec
	} else {
		payload = []byte(req.Content)
	}
	if len(payload) > webSFTPMaxWriteBytes {
		return WebSSHSFTPWriteResponse{}, fmt.Errorf("%w: chunk exceeds max size %d bytes", ErrBadRequest, webSFTPMaxWriteBytes)
	}
	var explicitMode *os.FileMode
	if strings.TrimSpace(req.Mode) != "" {
		m, err := parseSFTPOctalMode(req.Mode)
		if err != nil {
			return WebSSHSFTPWriteResponse{}, err
		}
		explicitMode = &m
	}
	truncate := req.Offset == 0
	if req.Truncate != nil {
		truncate = *req.Truncate
	}

	var resp WebSSHSFTPWriteResponse
	var hostID string
	err := s.withSessionSFTP(ctx, caller, sessionID, func(ws *WebSSHSession, h *sftpHandle) error {
		hostID = ws.HostID
		target, perr := cleanSFTPRemotePath(req.Path, h.homeDir)
		if perr != nil {
			return perr
		}
		if target == "/" {
			return fmt.Errorf("%w: cannot write to root directory", ErrBadRequest)
		}
		if req.CreateParents {
			if dir := path.Dir(target); dir != "" && dir != "/" && dir != "." {
				if merr := h.client.MkdirAll(dir); merr != nil {
					return merr
				}
			}
		}
		var prevMode *os.FileMode
		isFirstChunk := req.Offset == 0 || truncate
		if isFirstChunk {
			if fi, serr := h.client.Stat(target); serr == nil {
				if fi.IsDir() {
					return fmt.Errorf("%w: target path is a directory", ErrBadRequest)
				}
				m := fi.Mode().Perm()
				prevMode = &m
			}
		}
		flags := os.O_WRONLY | os.O_CREATE
		if truncate {
			flags |= os.O_TRUNC
		}
		f, oerr := h.client.OpenFile(target, flags)
		if oerr != nil {
			return oerr
		}
		defer f.Close()
		if req.Offset > 0 {
			if _, skErr := f.Seek(req.Offset, io.SeekStart); skErr != nil {
				return skErr
			}
		}
		written := 0
		if len(payload) > 0 {
			n, werr := f.Write(payload)
			if werr != nil {
				return werr
			}
			written = n
		}
		appliedMode := os.FileMode(0o644)
		if explicitMode != nil {
			_ = h.client.Chmod(target, *explicitMode)
			appliedMode = *explicitMode
		} else if prevMode != nil {
			appliedMode = *prevMode
		} else if truncate {
			_ = h.client.Chmod(target, 0o644)
		}
		size := req.Offset + int64(written)
		if isFirstChunk {
			if fi, serr := f.Stat(); serr == nil {
				size = fi.Size()
				appliedMode = fi.Mode().Perm()
			}
		}
		sum := sha256.Sum256(payload)
		resp = WebSSHSFTPWriteResponse{
			Path:      target,
			Written:   written,
			Offset:    req.Offset,
			Size:      size,
			ModeOctal: fmt.Sprintf("%04o", appliedMode.Perm()),
			SHA256:    hex.EncodeToString(sum[:]),
		}
		return nil
	})
	if err == nil && (req.Offset == 0 || truncate) {
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "web_ssh.sftp.write", hostID,
			fmt.Sprintf("session=%s path=%s bytes=%d", sessionID, resp.Path, resp.Written), "ok")
	}
	return resp, err
}

type ctxAwareReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxAwareReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// WebSSHSFTPStreamUpload 单次打开临时文件并通过 pkg/sftp ReadFrom 并发流水线流式写入，完成后原子替换目标文件。
func (s *Service) WebSSHSFTPStreamUpload(ctx context.Context, caller Caller, sessionID, rawPath, rawMode string, createParents bool, reader io.Reader) (WebSSHSFTPWriteResponse, error) {
	if strings.TrimSpace(rawPath) == "" {
		return WebSSHSFTPWriteResponse{}, fmt.Errorf("%w: path is required", ErrBadRequest)
	}
	var explicitMode *os.FileMode
	if strings.TrimSpace(rawMode) != "" {
		m, err := parseSFTPOctalMode(rawMode)
		if err != nil {
			return WebSSHSFTPWriteResponse{}, err
		}
		explicitMode = &m
	}
	ws, err := s.GetWebSSHSession(caller, sessionID)
	if err != nil {
		return WebSSHSFTPWriteResponse{}, err
	}
	h, err := s.acquireSessionSFTP(ctx, caller, ws)
	if err != nil {
		return WebSSHSFTPWriteResponse{}, err
	}
	defer h.release()

	target, err := cleanSFTPRemotePath(rawPath, h.homeDir)
	if err != nil {
		return WebSSHSFTPWriteResponse{}, err
	}
	if target == "/" {
		return WebSSHSFTPWriteResponse{}, fmt.Errorf("%w: cannot write to root directory", ErrBadRequest)
	}
	dir := path.Dir(target)
	if createParents && dir != "" && dir != "/" && dir != "." {
		if merr := h.client.MkdirAll(dir); merr != nil {
			return WebSSHSFTPWriteResponse{}, mapSFTPError(merr)
		}
	}
	appliedMode := os.FileMode(0o644)
	if explicitMode != nil {
		appliedMode = *explicitMode
	} else if fi, serr := h.client.Stat(target); serr == nil {
		if fi.IsDir() {
			return WebSSHSFTPWriteResponse{}, fmt.Errorf("%w: target path is a directory", ErrBadRequest)
		}
		appliedMode = fi.Mode().Perm()
	}

	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	tmpPath := path.Join(dir, ".hm_upload_"+hex.EncodeToString(rnd[:])+".tmp")
	f, err := h.client.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		if isSFTPTransportError(err) {
			ws.resetSessionSFTP(h)
		}
		return WebSSHSFTPWriteResponse{}, mapSFTPError(err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = h.client.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	src := io.TeeReader(ctxAwareReader{ctx: ctx, r: reader}, hasher)
	written, copyErr := io.Copy(f, src)
	closeErr := f.Close()
	if copyErr != nil {
		if isSFTPTransportError(copyErr) {
			ws.resetSessionSFTP(h)
		}
		return WebSSHSFTPWriteResponse{}, mapSFTPError(copyErr)
	}
	if closeErr != nil {
		if isSFTPTransportError(closeErr) {
			ws.resetSessionSFTP(h)
		}
		return WebSSHSFTPWriteResponse{}, mapSFTPError(closeErr)
	}
	_ = h.client.Chmod(tmpPath, appliedMode)
	if rerr := h.client.PosixRename(tmpPath, target); rerr != nil {
		if rerr2 := h.client.Rename(tmpPath, target); rerr2 != nil {
			return WebSSHSFTPWriteResponse{}, mapSFTPError(rerr2)
		}
	}
	cleanupTmp = false
	ws.Touch()

	resp := WebSSHSFTPWriteResponse{
		Path:      target,
		Written:   int(written),
		Offset:    0,
		Size:      written,
		ModeOctal: fmt.Sprintf("%04o", appliedMode.Perm()),
		SHA256:    hex.EncodeToString(hasher.Sum(nil)),
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "web_ssh.sftp.upload", ws.HostID,
		fmt.Sprintf("session=%s path=%s bytes=%d", sessionID, target, written), "ok")
	return resp, nil
}

// WebSSHSFTPOpenDownload 打开远端 SFTP 文件的流式只读下载句柄（调用方必须 Close）。
func (s *Service) WebSSHSFTPOpenDownload(ctx context.Context, caller Caller, sessionID, rawPath string) (*WebSSHSFTPDownloadHandle, error) {
	if strings.TrimSpace(rawPath) == "" {
		return nil, fmt.Errorf("%w: path is required", ErrBadRequest)
	}
	ws, err := s.GetWebSSHSession(caller, sessionID)
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		h, aerr := s.acquireSessionSFTP(ctx, caller, ws)
		if aerr != nil {
			return nil, aerr
		}
		target, perr := cleanSFTPRemotePath(rawPath, h.homeDir)
		if perr != nil {
			h.release()
			return nil, perr
		}
		fi, serr := h.client.Stat(target)
		if serr != nil {
			h.release()
			if attempt == 0 && isSFTPTransportError(serr) {
				ws.resetSessionSFTP(h)
				continue
			}
			return nil, mapSFTPError(serr)
		}
		if fi.IsDir() {
			h.release()
			return nil, fmt.Errorf("%w: cannot download a directory directly", ErrBadRequest)
		}
		f, oerr := h.client.Open(target)
		if oerr != nil {
			h.release()
			if attempt == 0 && isSFTPTransportError(oerr) {
				ws.resetSessionSFTP(h)
				continue
			}
			return nil, mapSFTPError(oerr)
		}
		ws.Touch()
		return &WebSSHSFTPDownloadHandle{
			Reader:    f,
			Path:      target,
			Name:      path.Base(target),
			Size:      fi.Size(),
			ModeOctal: fmt.Sprintf("%04o", fi.Mode().Perm()),
			ModTime:   fi.ModTime().UTC(),
			closeFn: func() {
				_ = f.Close()
				h.release()
			},
		}, nil
	}
	return nil, errors.New("failed to open remote file for download")
}

// WebSSHSFTPMkdir 在远端 SFTP 创建目录（支持 recursive 递归创建）。
func (s *Service) WebSSHSFTPMkdir(ctx context.Context, caller Caller, sessionID, rawPath string, recursive bool) (string, error) {
	if strings.TrimSpace(rawPath) == "" {
		return "", fmt.Errorf("%w: path is required", ErrBadRequest)
	}
	var created string
	var hostID string
	err := s.withSessionSFTP(ctx, caller, sessionID, func(ws *WebSSHSession, h *sftpHandle) error {
		hostID = ws.HostID
		target, perr := cleanSFTPRemotePath(rawPath, h.homeDir)
		if perr != nil {
			return perr
		}
		if target == "/" {
			return fmt.Errorf("%w: directory already exists", ErrBadRequest)
		}
		if recursive {
			if merr := h.client.MkdirAll(target); merr != nil {
				return merr
			}
		} else {
			if merr := h.client.Mkdir(target); merr != nil {
				return merr
			}
		}
		created = target
		return nil
	})
	if err == nil {
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "web_ssh.sftp.mkdir", hostID,
			fmt.Sprintf("session=%s path=%s", sessionID, created), "ok")
	}
	return created, err
}

// WebSSHSFTPRename 重命名或移动远端文件/目录。
func (s *Service) WebSSHSFTPRename(ctx context.Context, caller Caller, sessionID, rawFrom, rawTo string) (string, string, error) {
	if strings.TrimSpace(rawFrom) == "" || strings.TrimSpace(rawTo) == "" {
		return "", "", fmt.Errorf("%w: from and to paths are required", ErrBadRequest)
	}
	var fromPath, toPath, hostID string
	err := s.withSessionSFTP(ctx, caller, sessionID, func(ws *WebSSHSession, h *sftpHandle) error {
		hostID = ws.HostID
		f, ferr := cleanSFTPRemotePath(rawFrom, h.homeDir)
		if ferr != nil {
			return ferr
		}
		t, terr := cleanSFTPRemotePath(rawTo, h.homeDir)
		if terr != nil {
			return terr
		}
		if f == "/" || t == "/" {
			return fmt.Errorf("%w: cannot rename root directory", ErrBadRequest)
		}
		if f == t {
			fromPath, toPath = f, t
			return nil
		}
		if rerr := h.client.PosixRename(f, t); rerr != nil {
			if rerr2 := h.client.Rename(f, t); rerr2 != nil {
				return rerr2
			}
		}
		fromPath, toPath = f, t
		return nil
	})
	if err == nil {
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "web_ssh.sftp.rename", hostID,
			fmt.Sprintf("session=%s from=%s to=%s", sessionID, fromPath, toPath), "ok")
	}
	return fromPath, toPath, err
}

func sftpRemoveRecursive(ctx context.Context, client *sftp.Client, target string, fi os.FileInfo, depth int, count *atomic.Int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > webSFTPMaxDeleteDepth {
		return errors.New("recursive delete exceeded maximum directory depth")
	}
	if count.Add(1) > webSFTPMaxDeleteNodes {
		return errors.New("recursive delete exceeded maximum node count limit")
	}
	if fi == nil {
		var err error
		fi, err = client.Lstat(target)
		if err != nil {
			return err
		}
	}
	// 严格不跟随符号链接递归，仅删除链接本身
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return client.Remove(target)
	}
	entries, err := client.ReadDir(target)
	if err != nil {
		return err
	}
	var leafPaths []string
	var subDirs []os.FileInfo
	for _, ent := range entries {
		name := ent.Name()
		if name == "." || name == ".." {
			continue
		}
		if ent.Mode()&os.ModeSymlink != 0 || !ent.IsDir() {
			if count.Add(1) > webSFTPMaxDeleteNodes {
				return errors.New("recursive delete exceeded maximum node count limit")
			}
			leafPaths = append(leafPaths, path.Join(target, name))
		} else {
			subDirs = append(subDirs, ent)
		}
	}
	if len(leafPaths) > 0 {
		workers := webSFTPDirConcurrency
		if len(leafPaths) < workers {
			workers = len(leafPaths)
		}
		jobs := make(chan string, len(leafPaths))
		for _, lp := range leafPaths {
			jobs <- lp
		}
		close(jobs)
		var firstErr error
		var errOnce sync.Once
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for lp := range jobs {
					if ctx.Err() != nil {
						return
					}
					if rerr := client.Remove(lp); rerr != nil {
						errOnce.Do(func() { firstErr = rerr })
					}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return firstErr
		}
	}
	for _, sub := range subDirs {
		if err := sftpRemoveRecursive(ctx, client, path.Join(target, sub.Name()), sub, depth+1, count); err != nil {
			return err
		}
	}
	return client.RemoveDirectory(target)
}

// WebSSHSFTPDelete 删除远端文件、符号链接或目录（严禁删除根目录，递归删除不跟随符号链接）。
func (s *Service) WebSSHSFTPDelete(ctx context.Context, caller Caller, sessionID, rawPath string, recursive bool) (string, error) {
	if strings.TrimSpace(rawPath) == "" {
		return "", fmt.Errorf("%w: path is required", ErrBadRequest)
	}
	var deleted, hostID string
	err := s.withSessionSFTP(ctx, caller, sessionID, func(ws *WebSSHSession, h *sftpHandle) error {
		hostID = ws.HostID
		target, perr := cleanSFTPRemotePath(rawPath, h.homeDir)
		if perr != nil {
			return perr
		}
		if target == "/" || target == "." || target == ".." {
			return fmt.Errorf("%w: refusing to delete root directory", ErrBadRequest)
		}
		fi, serr := h.client.Lstat(target)
		if serr != nil {
			return serr
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			if rerr := h.client.Remove(target); rerr != nil {
				return rerr
			}
		} else if !recursive {
			if rerr := h.client.RemoveDirectory(target); rerr != nil {
				return rerr
			}
		} else {
			var count atomic.Int64
			if rerr := sftpRemoveRecursive(ctx, h.client, target, fi, 0, &count); rerr != nil {
				return rerr
			}
		}
		deleted = target
		return nil
	})
	if err == nil {
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "web_ssh.sftp.delete", hostID,
			fmt.Sprintf("session=%s path=%s recursive=%t", sessionID, deleted, recursive), "ok")
	}
	return deleted, err
}

// WebSSHSFTPChmod 修改远端文件或目录的 POSIX 八进制权限位。
func (s *Service) WebSSHSFTPChmod(ctx context.Context, caller Caller, sessionID, rawPath, rawMode string) (string, string, error) {
	if strings.TrimSpace(rawPath) == "" {
		return "", "", fmt.Errorf("%w: path is required", ErrBadRequest)
	}
	mode, err := parseSFTPOctalMode(rawMode)
	if err != nil {
		return "", "", err
	}
	var targetPath, hostID string
	err = s.withSessionSFTP(ctx, caller, sessionID, func(ws *WebSSHSession, h *sftpHandle) error {
		hostID = ws.HostID
		target, perr := cleanSFTPRemotePath(rawPath, h.homeDir)
		if perr != nil {
			return perr
		}
		if target == "/" {
			return fmt.Errorf("%w: refusing to chmod root directory", ErrBadRequest)
		}
		if cerr := h.client.Chmod(target, mode); cerr != nil {
			return cerr
		}
		targetPath = target
		return nil
	})
	modeOctal := fmt.Sprintf("%04o", mode)
	if err == nil {
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "web_ssh.sftp.chmod", hostID,
			fmt.Sprintf("session=%s path=%s mode=%s", sessionID, targetPath, modeOctal), "ok")
	}
	return targetPath, modeOctal, err
}
