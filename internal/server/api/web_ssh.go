package api

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"hostmoon/internal/server/domain"
	"hostmoon/pkg/model"
)

const (
	wsFrameData    byte = 0x00
	wsFrameControl byte = 0x01
	wsFramePing    byte = 0x02

	webSSHMaxWSPayloadBytes = 128 << 10
	webSSHWSKeepAlivePeriod = 25 * time.Second
	webSFTPWriteJSONLimit   = 2560 << 10 // 容纳 1.5 MiB 原始分块的 base64 编码及元数据
)

func writeWebSSHResult(w http.ResponseWriter, data any, err error) {
	if errors.Is(err, domain.ErrWebSSHDisabled) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "内置 WebSSH 已在系统设置中关闭",
			"code":  "web_ssh_disabled",
		})
		return
	}
	writeResult(w, data, err)
}

// SFTP 流式上传允许非简单请求的二进制正文，仍须通过同源检查。
func isWebSSHUpload(r *http.Request, mediaType string) bool {
	return r.Method == http.MethodPost &&
		strings.HasPrefix(r.URL.Path, "/api/v1/ssh/web/sessions/") &&
		strings.HasSuffix(r.URL.Path, "/sftp/upload") &&
		(strings.EqualFold(mediaType, "application/octet-stream") || strings.EqualFold(mediaType, "multipart/form-data"))
}

func verifyWebSSHSameOrigin(r *http.Request) error {
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs != "" && sfs != "same-origin" {
		return fmt.Errorf("websocket rejected: sec-fetch-site=%q", sfs)
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return errors.New("websocket rejected: missing origin header")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return errors.New("websocket rejected: invalid origin header")
	}
	reqHost := strings.ToLower(strings.TrimSpace(r.Host))
	reqScheme := requestScheme(r)
	if !strings.EqualFold(u.Host, reqHost) || !strings.EqualFold(u.Scheme, reqScheme) {
		return fmt.Errorf("websocket rejected: cross-origin %q != %s://%s", origin, reqScheme, reqHost)
	}
	return nil
}

func sanitizeDownloadFilename(name string) (asciiFallback, utf8Clean string) {
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '"' {
			return '_'
		}
		return r
	}, strings.TrimSpace(name))
	if clean == "" || clean == "." || clean == ".." {
		clean = "download"
	}
	var fb strings.Builder
	for i := 0; i < len(clean); i++ {
		b := clean[i]
		if b >= 0x20 && b <= 0x7e && b != '"' && b != '\\' && b != ';' {
			fb.WriteByte(b)
		} else {
			fb.WriteByte('_')
		}
	}
	ascii := strings.TrimSpace(fb.String())
	if ascii == "" {
		ascii = "download"
	}
	return ascii, clean
}

// GET / POST /api/v1/ssh/web/sessions
func (s *Servers) handleWebSSHSessions(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		hostID := strings.TrimSpace(r.URL.Query().Get("host_id"))
		includeClosed := isTruthyQueryParam(r.URL.Query().Get("include_closed"))
		list, err := s.svc.ListWebSSHSessions(caller, hostID, includeClosed)
		if err != nil {
			writeWebSSHResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessions": list})

	case http.MethodPost:
		cfg, cerr := s.svc.GetDirectSSHSettings(caller)
		if cerr != nil {
			writeWebSSHResult(w, nil, cerr)
			return
		}
		if !cfg.ShouldEnableWebSSH() {
			writeWebSSHResult(w, nil, domain.ErrWebSSHDisabled)
			return
		}
		var req struct {
			domain.OpenWebSSHSessionRequest
			StepUpToken string `json:"stepup_token"`
		}
		if err := decodeJSONWithLimit(w, r, 8<<10, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		req.HostID = strings.TrimSpace(req.HostID)
		if err := model.SafeHostID(req.HostID); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid host_id"})
			return
		}
		transport, terr := domain.NormalizeWebSSHTransport(req.Transport)
		if terr != nil {
			writeWebSSHResult(w, nil, terr)
			return
		}
		req.Transport = transport
		h, err := s.svc.Meta.GetHost(req.HostID)
		if err != nil {
			writeWebSSHResult(w, nil, err)
			return
		}

		// 若原生 ssh:// 唤起失败并携带当前会话未消费的一次性 Grant，先核验可直接复用，免二次 Passkey 验证
		var reusedGrant *model.DirectSSHGrantResponse
		if strings.TrimSpace(req.ReuseGrantID) != "" && strings.TrimSpace(req.ReuseGrantToken) != "" {
			if g, rerr := s.svc.ResolveReusableDirectSSHGrant(
				caller, req.HostID, req.ReuseGrantID, req.ReuseGrantToken, req.PreferredFamily, req.PreferredIP,
			); rerr == nil {
				reusedGrant = g
			}
		}

		if reusedGrant == nil && h.Inbound.SSHRequirePasskey {
			targetUser, uerr := s.svc.ResolveDirectSSHTargetUser(h, req.TargetUser)
			if uerr != nil {
				writeWebSSHResult(w, nil, uerr)
				return
			}
			if !s.consumeSSHStepUpToken(caller.SessionHash, "ssh_grant", req.HostID, targetUser, req.StepUpToken) {
				writeJSON(w, http.StatusForbidden, map[string]any{
					"error":       "该高敏主机已开启 Passkey Step-Up，请完成独立 Passkey 生物/硬件验证后重试",
					"code":        "ssh_passkey_stepup_required",
					"action":      "ssh_grant",
					"host_id":     req.HostID,
					"target_user": targetUser,
				})
				return
			}
		}

		req.ReuseGrantID = ""
		req.ReuseGrantToken = ""
		info, err := s.svc.OpenWebSSHSession(r.Context(), caller, req.OpenWebSSHSessionRequest, reusedGrant)
		writeWebSSHResult(w, info, err)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// /api/v1/ssh/web/sessions/{id}[/ws|/close|/webrtc/offer|/fallback|/sftp/{list|stat|read|write|download|mkdir|rename|delete|chmod}]
func (s *Servers) handleWebSSHSessionSubroutes(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/ssh/web/sessions/"), "/")
	if rest == "" {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(rest, "/")
	sessionID := parts[0]

	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			sess, err := s.svc.GetWebSSHSession(caller, sessionID)
			if err != nil {
				writeWebSSHResult(w, nil, err)
				return
			}
			writeJSON(w, http.StatusOK, sess.Snapshot())
		case http.MethodDelete:
			if err := s.svc.CloseWebSSHSession(caller, sessionID); err != nil {
				writeWebSSHResult(w, nil, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"closed": true, "session_id": sessionID})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}

	switch parts[1] {
	case "close":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := s.svc.CloseWebSSHSession(caller, sessionID); err != nil {
			writeWebSSHResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"closed": true, "session_id": sessionID})

	case "ws":
		s.handleWebSSHWebSocket(w, r, caller, sessionID)

	case "webrtc":
		if len(parts) != 3 || parts[2] != "offer" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req domain.WebSSHWebRTCOfferRequest
		if err := decodeJSONWithLimit(w, r, 128<<10, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json or payload too large"})
			return
		}
		resp, err := s.svc.NegotiateWebSSHWebRTC(r.Context(), caller, sessionID, req)
		writeWebSSHResult(w, resp, err)

	case "fallback":
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req domain.WebSSHFallbackRequest
		if err := decodeJSONWithLimit(w, r, 8<<10, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		info, err := s.svc.FallbackWebSSHSessionToRelay(r.Context(), caller, sessionID, req)
		writeWebSSHResult(w, info, err)

	case "sftp":
		if len(parts) != 3 {
			http.NotFound(w, r)
			return
		}
		s.handleWebSSHSFTPSubroute(w, r, caller, sessionID, parts[2])

	default:
		http.NotFound(w, r)
	}
}

func (s *Servers) handleWebSSHWebSocket(w http.ResponseWriter, r *http.Request, caller domain.Caller, sessionID string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := verifyWebSSHSameOrigin(r); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return
	}
	sess, err := s.svc.GetWebSSHSession(caller, sessionID)
	if err != nil {
		writeWebSSHResult(w, nil, err)
		return
	}
	if mode, hasRelay := sess.TransportState(); mode == "webrtc" && !hasRelay {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "session is using webrtc transport; call /fallback first",
		})
		return
	}
	var afterSeq uint64
	if raw := strings.TrimSpace(r.URL.Query().Get("after_seq")); raw != "" {
		if parsed, perr := strconv.ParseUint(raw, 10, 64); perr == nil {
			afterSeq = parsed
		}
	}

	wsSrv := websocket.Server{
		Handshake: func(_ *websocket.Config, req *http.Request) error {
			return verifyWebSSHSameOrigin(req)
		},
		Handler: func(conn *websocket.Conn) {
			conn.PayloadType = websocket.BinaryFrame
			conn.MaxPayloadBytes = webSSHMaxWSPayloadBytes
			defer conn.Close()

			attachID, detachCh := sess.AttachStream()
			defer sess.DetachStream(attachID)

			var writeMu sync.Mutex
			sendFrame := func(frame []byte) error {
				writeMu.Lock()
				defer writeMu.Unlock()
				_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
				return websocket.Message.Send(conn, frame)
			}
			sendCtrl := func(msg map[string]any) error {
				b, merr := json.Marshal(msg)
				if merr != nil {
					return merr
				}
				frame := make([]byte, 1+len(b))
				frame[0] = wsFrameControl
				copy(frame[1:], b)
				return sendFrame(frame)
			}

			snap := sess.Snapshot()
			if err := sendCtrl(map[string]any{
				"type":           "ready",
				"session_id":     snap.SessionID,
				"host_id":        snap.HostID,
				"host_name":      snap.HostName,
				"target_user":    snap.TargetUser,
				"connected_addr": snap.ConnectedAddr,
				"host_key_fp":    snap.HostKeyFP,
				"cols":           snap.Cols,
				"rows":           snap.Rows,
				"start_seq":      snap.StartSeq,
				"end_seq":        snap.EndSeq,
				"closed":         snap.Closed,
			}); err != nil {
				return
			}

			readDone := make(chan struct{})
			go func() {
				defer close(readDone)
				var payload []byte
				for {
					if rerr := websocket.Message.Receive(conn, &payload); rerr != nil {
						return
					}
					if len(payload) == 0 {
						continue
					}
					switch payload[0] {
					case wsFrameData:
						if len(payload) > 1 {
							if werr := sess.WriteInput(payload[1:]); werr != nil {
								_ = sendCtrl(map[string]any{"type": "error", "message": werr.Error()})
								return
							}
						}
					case wsFrameControl:
						var ctrl struct {
							Cols int `json:"cols"`
							Rows int `json:"rows"`
						}
						if json.Unmarshal(payload[1:], &ctrl) == nil && ctrl.Cols > 0 && ctrl.Rows > 0 {
							_ = sess.Resize(ctrl.Cols, ctrl.Rows)
						}
					case wsFramePing:
						sess.Touch()
						pong := map[string]any{"type": "pong", "ts": time.Now().UnixMilli()}
						if len(payload) >= 9 {
							pong["echo_ts"] = binary.BigEndian.Uint64(payload[1:9])
						}
						if up := sess.UpstreamRTTMs(); up >= 0 {
							pong["upstream_rtt_ms"] = up
						}
						_ = sendCtrl(pong)
					}
				}
			}()

			cursor := afterSeq
			keepAlive := time.NewTicker(webSSHWSKeepAlivePeriod)
			defer keepAlive.Stop()
			const (
				wsMaxChunkBytes      = 64 << 10
				wsCoalesceTarget     = 16 << 10
				wsCoalesceWindow     = 4 * time.Millisecond
				wsInteractiveQuietNs = int64(50 * time.Millisecond)
			)
			frameBuf := make([]byte, 1+8+wsMaxChunkBytes)
			frameBuf[0] = wsFrameData
			coalesceTimer := time.NewTimer(wsCoalesceWindow)
			if !coalesceTimer.Stop() {
				select {
				case <-coalesceTimer.C:
				default:
				}
			}
			defer coalesceTimer.Stop()
			waitCoalesce := false

			for {
				if waitCoalesce {
					waitCoalesce = false
					lastIn := sess.LastInputUnixNano()
					if lastIn == 0 || time.Now().UnixNano()-lastIn > wsInteractiveQuietNs {
						if pending, isClosed := sess.PendingBytesSince(cursor); !isClosed && pending > 0 && pending < wsCoalesceTarget {
							coalesceTimer.Reset(wsCoalesceWindow)
							select {
							case <-coalesceTimer.C:
							case <-detachCh:
								_ = sendCtrl(map[string]any{"type": "superseded", "message": "会话已在新的连接中接管"})
								return
							case <-readDone:
								return
							}
						}
					}
				}
				n, startSeq, endSeq, truncated, closed, exitCode, closeErr, waitCh := sess.ReadSinceInto(frameBuf[9:], cursor)
				if truncated {
					if err := sendCtrl(map[string]any{"type": "truncated", "start_seq": startSeq}); err != nil {
						return
					}
				}
				if n > 0 {
					binary.BigEndian.PutUint64(frameBuf[1:9], endSeq)
					if err := sendFrame(frameBuf[:9+n]); err != nil {
						return
					}
					cursor = endSeq
					continue
				}
				if closed {
					payload := map[string]any{
						"type":   "exit",
						"reason": closeErr,
					}
					if exitCode != nil {
						payload["exit_code"] = *exitCode
					}
					_ = sendCtrl(payload)
					return
				}
				select {
				case <-waitCh:
					waitCoalesce = true
				case <-detachCh:
					_ = sendCtrl(map[string]any{"type": "superseded", "message": "会话已在新的连接中接管"})
					return
				case <-readDone:
					return
				case <-keepAlive.C:
					if _, gerr := s.svc.GetWebSSHSession(caller, sessionID); gerr != nil {
						_ = sendCtrl(map[string]any{"type": "exit", "reason": "session_unavailable"})
						return
					}
					sess.Touch()
					if err := sendCtrl(map[string]any{"type": "pong", "ts": time.Now().UnixMilli()}); err != nil {
						return
					}
				}
			}
		},
	}
	wsSrv.ServeHTTP(w, r)
}

func (s *Servers) handleWebSSHSFTPSubroute(w http.ResponseWriter, r *http.Request, caller domain.Caller, sessionID, action string) {
	switch action {
	case "list":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		resp, err := s.svc.WebSSHSFTPList(r.Context(), caller, sessionID, r.URL.Query().Get("path"))
		writeWebSSHResult(w, resp, err)

	case "stat":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		resp, err := s.svc.WebSSHSFTPStat(r.Context(), caller, sessionID, r.URL.Query().Get("path"))
		writeWebSSHResult(w, resp, err)

	case "read":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		offset, _ := strconv.ParseInt(strings.TrimSpace(q.Get("offset")), 10, 64)
		maxBytes, _ := strconv.Atoi(strings.TrimSpace(q.Get("max_bytes")))
		encoding := strings.TrimSpace(q.Get("encoding"))
		resp, err := s.svc.WebSSHSFTPRead(r.Context(), caller, sessionID, q.Get("path"), offset, maxBytes, encoding)
		writeWebSSHResult(w, resp, err)

	case "write":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Path          string  `json:"path"`
			Content       string  `json:"content"`
			ContentBase64 *string `json:"content_base64"`
			Offset        int64   `json:"offset"`
			Truncate      *bool   `json:"truncate"`
			Mode          string  `json:"mode"`
			CreateParents bool    `json:"create_parents"`
		}
		if err := decodeJSONWithLimit(w, r, webSFTPWriteJSONLimit, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json or payload too large"})
			return
		}
		dreq := domain.WebSSHSFTPWriteRequest{
			Path:          req.Path,
			Content:       req.Content,
			Offset:        req.Offset,
			Truncate:      req.Truncate,
			Mode:          req.Mode,
			CreateParents: req.CreateParents,
		}
		if req.ContentBase64 != nil {
			dreq.ContentBase64 = *req.ContentBase64
			dreq.HasBase64 = true
		}
		resp, err := s.svc.WebSSHSFTPWrite(r.Context(), caller, sessionID, dreq)
		writeWebSSHResult(w, resp, err)

	case "upload":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		dstPath := strings.TrimSpace(q.Get("path"))
		mode := strings.TrimSpace(q.Get("mode"))
		createParents := q.Get("mkdir") == "1" || strings.EqualFold(q.Get("mkdir"), "true")

		var reader io.Reader = r.Body
		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		if strings.HasPrefix(ct, "multipart/form-data") {
			mr, err := r.MultipartReader()
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid multipart body"})
				return
			}
			var filePart io.Reader
			for {
				part, perr := mr.NextPart()
				if perr == io.EOF {
					break
				}
				if perr != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": perr.Error()})
					return
				}
				if part.FormName() == "file" {
					filePart = part
					defer part.Close()
					break
				}
				_ = part.Close()
			}
			if filePart == nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing multipart file field"})
				return
			}
			reader = filePart
		}
		resp, err := s.svc.WebSSHSFTPStreamUpload(r.Context(), caller, sessionID, dstPath, mode, createParents, reader)
		writeWebSSHResult(w, resp, err)

	case "download":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		dl, err := s.svc.WebSSHSFTPOpenDownload(r.Context(), caller, sessionID, r.URL.Query().Get("path"))
		if err != nil {
			writeWebSSHResult(w, nil, err)
			return
		}
		defer dl.Close()
		asciiName, utf8Name := sanitizeDownloadFilename(dl.Name)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiName, url.PathEscape(utf8Name)))
		if dl.Size >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(dl.Size, 10))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, dl.Reader)

	case "mkdir":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Path      string `json:"path"`
			Recursive *bool  `json:"recursive"`
		}
		if err := decodeJSONWithLimit(w, r, 8<<10, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		recursive := true
		if req.Recursive != nil {
			recursive = *req.Recursive
		}
		created, err := s.svc.WebSSHSFTPMkdir(r.Context(), caller, sessionID, req.Path, recursive)
		if err != nil {
			writeWebSSHResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": created})

	case "rename":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			From string `json:"from"`
			To   string `json:"to"`
		}
		if err := decodeJSONWithLimit(w, r, 8<<10, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		fromPath, toPath, err := s.svc.WebSSHSFTPRename(r.Context(), caller, sessionID, req.From, req.To)
		if err != nil {
			writeWebSSHResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "from": fromPath, "to": toPath})

	case "delete":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Path      string `json:"path"`
			Recursive bool   `json:"recursive"`
		}
		if err := decodeJSONWithLimit(w, r, 8<<10, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		deleted, err := s.svc.WebSSHSFTPDelete(r.Context(), caller, sessionID, req.Path, req.Recursive)
		if err != nil {
			writeWebSSHResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": deleted})

	case "chmod":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Path string `json:"path"`
			Mode string `json:"mode"`
		}
		if err := decodeJSONWithLimit(w, r, 8<<10, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		targetPath, modeOctal, err := s.svc.WebSSHSFTPChmod(r.Context(), caller, sessionID, req.Path, req.Mode)
		if err != nil {
			writeWebSSHResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": targetPath, "mode_octal": modeOctal})

	default:
		http.NotFound(w, r)
	}
}
