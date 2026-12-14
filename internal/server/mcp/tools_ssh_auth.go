package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"hostmoon/internal/server/domain"
	// hm:if webssh
	"hostmoon/internal/server/storage"
	// hm:end
	"hostmoon/pkg/model"
)

const (
	mcpSSHSessionIdleTTL = 10 * time.Minute
	mcpMaxSSHSessions    = 16
	mcpSSHMaxBufBytes    = 2 << 20
	defaultBinChunkBytes = 512 << 10
	maxBinChunkBytes     = 2 << 20
)

type mcpSSHSession struct {
	ID            string
	GrantID       string
	HostID        string
	TargetUser    string
	ConnectedAddr string
	OwnerKey      string
	Client        *ssh.Client
	Session       *ssh.Session
	Stdin         io.WriteCloser
	CreatedAt     time.Time

	mu        sync.Mutex
	buf       bytes.Buffer
	truncated bool
	closed    bool
	exitCode  *int
	closeErr  string
	lastUsed  time.Time
}

func (ms *mcpSSHSession) appendOutput(p []byte) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.buf.Len()+len(p) > mcpSSHMaxBufBytes {
		excess := ms.buf.Len() + len(p) - mcpSSHMaxBufBytes
		if excess >= ms.buf.Len() {
			ms.buf.Reset()
		} else {
			ms.buf.Next(excess)
		}
		if len(p) > mcpSSHMaxBufBytes {
			p = p[len(p)-mcpSSHMaxBufBytes:]
		}
		ms.truncated = true
	}
	_, _ = ms.buf.Write(p)
}

func (ms *mcpSSHSession) drainOutput(maxBytes int) (string, bool, bool, *int, string) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.lastUsed = time.Now().UTC()
	if maxBytes <= 0 || maxBytes > mcpSSHMaxBufBytes {
		maxBytes = 256 << 10
	}
	n := ms.buf.Len()
	if n > maxBytes {
		n = maxBytes
	}
	out := string(ms.buf.Next(n))
	trunc := ms.truncated
	ms.truncated = false
	var rc *int
	if ms.exitCode != nil {
		v := *ms.exitCode
		rc = &v
	}
	return out, trunc, ms.closed, rc, ms.closeErr
}

func (ms *mcpSSHSession) close() {
	if ms.Stdin != nil {
		_ = ms.Stdin.Close()
	}
	if ms.Session != nil {
		_ = ms.Session.Close()
	}
	if ms.Client != nil {
		_ = ms.Client.Close()
	}
}

func sshAuthAndQueryTools() []toolDef {
	sshDescription := "一键直连免密 SSH 管理与透传执行，需全局 admin_full 权限。" +
		"读写全局 SSH 设置（get_settings / update_settings）、签发与查询一次性 160-bit Grant（issue_grant / get_grant）、" +
		"列出活跃 SSH 会话与强制断开（list_connections / revoke_connection）、本机策略迁移（migrate_policy）、批量启用直连 SSH（batch_enable）、" +
		"直接透传 SSH 执行命令（exec_ssh）、持久交互式 SSH PTY 会话（open_session / session_io / close_session）。"
	sessionDescription := "持久交互式 SSH 会话 ID（session_io / close_session）"
	// hm:if webssh
	sshDescription += "列出与关闭浏览器端 WebSSH 活跃会话（list_web_sessions / close_web_session），远端文件操作请使用 host_file 或 exec_command。"
	sessionDescription += "或浏览器 WebSSH 会话 ID（close_web_session）"
	// hm:end
	return []toolDef{
		{
			Name:        "direct_ssh_manage",
			MinScope:    model.ScopeAdminFull,
			Description: sshDescription,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{
							"get_settings",
							"update_settings",
							"issue_grant",
							"get_grant",
							"list_connections",
							"revoke_connection",
							"migrate_policy",
							"batch_enable",
							"exec_ssh",
							"open_session",
							"session_io",
							"close_session",
							// hm:if webssh
							"list_web_sessions",
							"close_web_session",
							// hm:end
						},
					},
					"host_id":       map[string]any{"type": "string"},
					"host_ids":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"grant_id":      map[string]any{"type": "string"},
					"connection_id": map[string]any{"type": "string"},
					"session_id":    map[string]any{"type": "string", "description": sessionDescription},
					// hm:if webssh
					"include_closed": map[string]any{"type": "boolean", "description": "list_web_sessions 是否包含近期已退出的会话"},
					// hm:end
					"target_user":            map[string]any{"type": "string", "description": "目标系统登录账户（留空使用主机/全局默认）"},
					"preferred_family":       map[string]any{"type": "string", "enum": []string{"", "ipv4", "ipv6"}},
					"preferred_ip":           map[string]any{"type": "string"},
					"reason":                 map[string]any{"type": "string", "description": "revoke_connection 撤销原因"},
					"listen_addr":            map[string]any{"type": "string", "description": "migrate_policy 监听地址（如 0.0.0.0:18445）"},
					"confirm":                map[string]any{"type": "boolean", "description": "migrate_policy 必须显式传 true"},
					"default_listen_port":    map[string]any{"type": "integer", "description": "batch_enable 默认监听端口（默认 18445）"},
					"open_inbound_if_needed": map[string]any{"type": "boolean", "description": "batch_enable 需要时自动开启入站监听（默认 true）"},
					"command":                map[string]any{"type": "string", "description": "exec_ssh 要通过直连 SSH 执行的命令或脚本"},
					"raw_input":              map[string]any{"type": "boolean", "description": "exec_ssh 设为 true 时直接向 PTY 写入原始字节流（不包裹哨兵）"},
					"include_raw":            map[string]any{"type": "boolean", "description": "exec_ssh 是否附加原始 PTY 输出（含 MOTD）"},
					"input":                  map[string]any{"type": "string", "description": "session_io 向交互式 PTY 写入的输入文本（需换行请带 \\n）"},
					"wait_ms":                map[string]any{"type": "integer", "description": "session_io 写入后等待输出的毫秒数（0~15000，有输入时默认 300）"},
					"max_bytes":              map[string]any{"type": "integer", "description": "session_io 单次最大读取字节数（默认 262144，上限 2097152）"},
					"term":                   map[string]any{"type": "string", "description": "open_session PTY TERM（默认 xterm-256color）"},
					"cols":                   map[string]any{"type": "integer", "description": "PTY 列宽（默认 120）"},
					"rows":                   map[string]any{"type": "integer", "description": "PTY 行高（默认 40）"},
					"timeout_sec":            map[string]any{"type": "integer", "description": "exec_ssh / open_session 超时秒数"},
					"settings": map[string]any{
						"type":        "object",
						"description": "update_settings 的 DirectSSHSettings 对象",
						"properties": map[string]any{
							"default_ssh_user":       map[string]any{"type": "string", "description": "默认 SSH 登录账户"},
							"launch_native_terminal": map[string]any{"type": "boolean", "description": "是否优先唤起原生终端"},
							// hm:if webssh
							"web_ssh_enabled": map[string]any{"type": "boolean", "description": "是否启用浏览器 WebSSH"},
							// hm:end
						},
					},
				},
			},
		},
		{
			Name:     "auth_security_manage",
			MinScope: model.ScopeReadOnly,
			Description: "认证与安全管理：查询当前身份（whoami）与 Passkey 状态（passkey_status）仅需 read_only；" +
				"其余管理动作需全局 admin_full：列出/删除 Passkey（list_passkeys / delete_passkey）、" +
				"吊销单个或全部 Web 会话（revoke_web_sessions）、修改/重新启用管理员密码（change_password）、" +
				"关闭密码切换纯 Passkey 登录（disable_password）。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{
							"whoami",
							"passkey_status",
							"list_passkeys",
							"delete_passkey",
							"revoke_web_sessions",
							"change_password",
							"disable_password",
						},
					},
					"id":               map[string]any{"type": "string", "description": "delete_passkey 的 Passkey ID"},
					"current_password": map[string]any{"type": "string", "description": "change_password 当前密码（审计日志自动脱敏）"},
					"new_password":     map[string]any{"type": "string", "description": "change_password 新密码（≥10 字符，审计日志自动脱敏）"},
					"confirm":          map[string]any{"type": "boolean", "description": "disable_password 或无密码态重新启用密码时须显式传 true"},
					"session_token":    map[string]any{"type": "string", "description": "revoke_web_sessions 指定吊销单个 Web 会话 Token（审计日志自动脱敏）"},
					"all":              map[string]any{"type": "boolean", "description": "revoke_web_sessions 设为 true 吊销全部 Web 会话"},
				},
			},
		},
		publicPortalQueryTool(),
		{
			Name:     "system_info_query",
			MinScope: model.ScopeReadOnly,
			Description: "查询平台运行态元数据、引导分发与实时事件流：健康检查（healthz）、版本与构建清单（system_info 的 modules 和 agent_modules，实际节点见 host_get）、" +
				"地理目录（geo_catalog）、一键安装脚本（bootstrap_install_script）、" +
				"Agent 二进制清单/SHA-256/签名及按整文件摘要续传（bootstrap_binary_info）、以及 SSE 事件流无损断线回放与长轮询（poll_events）。" +
				// hm:if network
				"geo_catalog 返回四网省市及 IATA 对照表 china_probe_cities，仅全局 admin_full 可见目标模板 china_isp。" +
				// hm:end
				"所有操作均需 read_only 或更高权限。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{
							"healthz",
							"system_info",
							"geo_catalog",
							"bootstrap_install_script",
							"bootstrap_binary_info",
							"poll_events",
						},
					},
					"os":              map[string]any{"type": "string", "enum": []string{"linux", "darwin"}, "description": "bootstrap_binary_info 目标操作系统"},
					"arch":            map[string]any{"type": "string", "enum": []string{"amd64", "arm64"}, "description": "bootstrap_binary_info 目标架构"},
					"include_content": map[string]any{"type": "boolean", "description": "bootstrap_binary_info 是否分块返回 base64 二进制内容"},
					"offset":          map[string]any{"type": "integer", "minimum": 0, "description": "分块续传使用上次返回的 next_offset"},
					"expected_sha256": map[string]any{"type": "string", "pattern": "^[A-Fa-f0-9]{64}$", "description": "bootstrap_binary_info 分块读取时，offset>0 必须传首次 file_sha256（同 sha256），版本变化需从头下载"},
					"max_bytes":       map[string]any{"type": "integer", "description": "分块字节数，默认 512 KiB，上限 2 MiB"},
					"after_event_id":  map[string]any{"type": "string", "description": "poll_events 使用上次 next_cursor 或 last_event_id，cursor_expired 表示之前的记录已清理"},
					"wait_seconds":    map[string]any{"type": "integer", "description": "poll_events 实时等待新事件秒数（0~15，默认 0 立即返回回放）"},
					"limit":           map[string]any{"type": "integer", "description": "poll_events 单次最大返回事件数（默认 100，上限 500）"},
				},
			},
		},
	}
}

func (s *Server) handleDirectSSHManage(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return wrapErr(nil, err)
	}
	var a struct {
		Action       string   `json:"action"`
		HostID       string   `json:"host_id"`
		HostIDs      []string `json:"host_ids"`
		GrantID      string   `json:"grant_id"`
		ConnectionID string   `json:"connection_id"`
		SessionID    string   `json:"session_id"`
		// hm:if webssh
		IncludeClosed bool `json:"include_closed"`
		// hm:end
		TargetUser          string          `json:"target_user"`
		PreferredFamily     string          `json:"preferred_family"`
		PreferredIP         string          `json:"preferred_ip"`
		Reason              string          `json:"reason"`
		ListenAddr          string          `json:"listen_addr"`
		Confirm             bool            `json:"confirm"`
		DefaultListenPort   int             `json:"default_listen_port"`
		OpenInboundIfNeeded *bool           `json:"open_inbound_if_needed"`
		Command             string          `json:"command"`
		RawInput            bool            `json:"raw_input"`
		IncludeRaw          bool            `json:"include_raw"`
		Input               string          `json:"input"`
		WaitMs              *int            `json:"wait_ms"`
		MaxBytes            int             `json:"max_bytes"`
		Term                string          `json:"term"`
		Cols                int             `json:"cols"`
		Rows                int             `json:"rows"`
		TimeoutSec          int             `json:"timeout_sec"`
		Settings            json.RawMessage `json:"settings"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	// 规范化 MCP 通道标识，确保 domain.RequireDirectSSHAuthorized 精确识别合法 MCP 全局 admin_full
	effCaller := normalizeDirectSSHMCPCaller(caller)

	switch a.Action {
	case "get_settings":
		return wrapErr(s.svc.GetDirectSSHSettings(effCaller))

	case "update_settings":
		var cfg model.DirectSSHSettings
		if len(a.Settings) == 0 || string(a.Settings) == "null" {
			return wrapErr(nil, errors.New("settings is required"))
		}
		dec := json.NewDecoder(bytes.NewReader(a.Settings))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return wrapErr(nil, err)
		}
		return wrapErr(s.svc.UpdateDirectSSHSettings(effCaller, cfg))

	case "issue_grant":
		hostID := strings.TrimSpace(a.HostID)
		if hostID == "" {
			return wrapErr(nil, errors.New("host_id is required"))
		}
		return wrapErr(s.svc.IssueDirectSSHGrantWithOptions(ctx, effCaller, hostID, a.TargetUser, domain.DirectSSHGrantOptions{
			PreferredFamily: a.PreferredFamily,
			PreferredIP:     a.PreferredIP,
		}))

	case "get_grant":
		return wrapErr(s.svc.GetDirectSSHGrant(effCaller, strings.TrimSpace(a.GrantID)))

	case "list_connections":
		list, err := s.svc.ListDirectSSHConnections(effCaller, strings.TrimSpace(a.HostID))
		if err != nil {
			return wrapErr(nil, err)
		}
		return map[string]any{"connections": list}, false

	case "revoke_connection":
		connID := strings.TrimSpace(a.ConnectionID)
		if connID == "" {
			return wrapErr(nil, errors.New("connection_id is required"))
		}
		return wrapErr(s.svc.RevokeDirectSSHConnection(ctx, effCaller, connID, a.Reason))

	case "migrate_policy":
		hostID := strings.TrimSpace(a.HostID)
		if hostID == "" {
			return wrapErr(nil, errors.New("host_id is required"))
		}
		if !a.Confirm {
			return wrapErr(nil, errors.New("confirm=true is required for local policy migration"))
		}
		return wrapErr(s.svc.MigrateHostSSHPolicy(ctx, effCaller, hostID, a.ListenAddr))

	case "batch_enable":
		openInbound := true
		if a.OpenInboundIfNeeded != nil {
			openInbound = *a.OpenInboundIfNeeded
		}
		return wrapErr(s.svc.BatchEnableDirectSSH(effCaller, a.HostIDs, a.DefaultListenPort, openInbound))

	case "exec_ssh":
		hostID := strings.TrimSpace(a.HostID)
		if hostID == "" {
			return wrapErr(nil, errors.New("host_id is required"))
		}
		if a.Command == "" {
			return wrapErr(nil, errors.New("command is required"))
		}
		timeoutSec := a.TimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = 30
		}
		if timeoutSec > 300 {
			timeoutSec = 300
		}
		return s.execDirectSSH(ctx, effCaller, hostID, a.TargetUser, a.PreferredFamily, a.PreferredIP, a.Command, a.RawInput, a.IncludeRaw, time.Duration(timeoutSec)*time.Second)

	case "open_session":
		hostID := strings.TrimSpace(a.HostID)
		if hostID == "" {
			return wrapErr(nil, errors.New("host_id is required"))
		}
		timeoutSec := a.TimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = 15
		}
		if timeoutSec > 60 {
			timeoutSec = 60
		}
		return s.openDirectSSHSession(ctx, effCaller, hostID, a.TargetUser, a.PreferredFamily, a.PreferredIP, a.Term, a.Cols, a.Rows, time.Duration(timeoutSec)*time.Second)

	case "session_io":
		waitMs := 0
		if a.WaitMs != nil {
			waitMs = *a.WaitMs
		}
		return s.directSSHSessionIO(effCaller, strings.TrimSpace(a.SessionID), a.Input, a.Cols, a.Rows, waitMs, a.MaxBytes)

	case "close_session":
		return s.closeDirectSSHSession(effCaller, strings.TrimSpace(a.SessionID))

		// hm:if webssh
	case "list_web_sessions":
		list, err := s.svc.ListWebSSHSessions(effCaller, strings.TrimSpace(a.HostID), a.IncludeClosed)
		if err != nil {
			return wrapErr(nil, err)
		}
		return map[string]any{"sessions": list}, false

	case "close_web_session":
		sid := strings.TrimSpace(a.SessionID)
		if err := s.svc.CloseWebSSHSession(effCaller, sid); err != nil {
			return wrapErr(nil, err)
		}
		return map[string]any{"closed": true, "session_id": sid}, false
		// hm:end
	}
	return map[string]any{"error": "unsupported direct_ssh action: " + a.Action}, true
}

func normalizeDirectSSHMCPCaller(caller domain.Caller) domain.Caller {
	if caller.Via == "" {
		caller.Via = "mcp"
	}
	return caller
}

func buildDirectSSHHostKeyCallback(expectedPubB64, expectedFP string) (ssh.HostKeyCallback, error) {
	return domain.BuildDirectSSHHostKeyCallback(expectedPubB64, expectedFP)
}

func dialDirectSSHGrant(ctx context.Context, grant *model.DirectSSHGrantResponse, dialTimeout time.Duration) (*ssh.Client, string, error) {
	return domain.DialDirectSSHGrant(ctx, grant, "SSH-2.0-HostMoonMCP", dialTimeout)
}

func (s *Server) execDirectSSH(
	ctx context.Context,
	caller domain.Caller,
	hostID, targetUser, prefFam, prefIP, command string,
	rawInput, includeRaw bool,
	timeout time.Duration,
) (any, bool) {
	started := time.Now()
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	grant, err := s.svc.IssueDirectSSHGrantWithOptions(tctx, caller, hostID, targetUser, domain.DirectSSHGrantOptions{
		PreferredFamily: prefFam,
		PreferredIP:     prefIP,
	})
	if err != nil {
		return wrapErr(nil, err)
	}
	dialTimeout := 10 * time.Second
	if timeout < dialTimeout {
		dialTimeout = timeout
	}
	client, connectedAddr, err := dialDirectSSHGrant(tctx, grant, dialTimeout)
	if err != nil {
		return wrapErr(nil, err)
	}
	defer client.Close()

	sess, err := client.NewSession()
	if err != nil {
		return wrapErr(nil, err)
	}
	defer sess.Close()

	modes := ssh.TerminalModes{
		ssh.ECHO:          0,
		ssh.TTY_OP_ISPEED: 38400,
		ssh.TTY_OP_OSPEED: 38400,
	}
	if err := sess.RequestPty("dumb", 40, 220, modes); err != nil {
		return wrapErr(nil, fmt.Errorf("request pty failed: %w", err))
	}

	var outBuf bytes.Buffer
	var outMu sync.Mutex
	lw := &lockedLimitedWriter{mu: &outMu, buf: &outBuf, limit: mcpSSHMaxBufBytes}
	sess.Stdout = lw
	sess.Stderr = lw

	stdin, err := sess.StdinPipe()
	if err != nil {
		return wrapErr(nil, err)
	}
	if err := sess.Shell(); err != nil {
		return wrapErr(nil, fmt.Errorf("start shell failed: %w", err))
	}

	var nonceBuf [12]byte
	_, _ = rand.Read(nonceBuf[:])
	nonce := hex.EncodeToString(nonceBuf[:])
	startMarker := "__HM_SSH_START_" + nonce + "__"
	endMarker := "__HM_SSH_END_" + nonce + "__:"
	eofTag := "__HM_SSH_EOF_" + nonce + "__"

	var script string
	if rawInput {
		script = command
		if !strings.HasSuffix(script, "\n") {
			script += "\n"
		}
	} else {
		cmdBody := command
		if !strings.HasSuffix(cmdBody, "\n") {
			cmdBody += "\n"
		}
		script = fmt.Sprintf(
			"stty -echo 2>/dev/null; printf '\\n%s\\n'; sh <<'%s'\n%s%s\n__hm_rc=$?; printf '\\n%s%%d\\n' \"$__hm_rc\"; exit \"$__hm_rc\"\n",
			startMarker, eofTag, cmdBody, eofTag, endMarker,
		)
	}
	if _, err := io.WriteString(stdin, script); err != nil {
		return wrapErr(nil, fmt.Errorf("write ssh stdin failed: %w", err))
	}
	if rawInput {
		_ = stdin.Close()
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- sess.Wait()
	}()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitDone:
	case <-tctx.Done():
		timedOut = true
		_ = sess.Close()
		_ = client.Close()
		<-waitDone
	}

	outMu.Lock()
	rawOut := strings.ReplaceAll(outBuf.String(), "\r\n", "\n")
	truncated := lw.truncated
	outMu.Unlock()

	exitCode := 0
	if waitErr != nil {
		var exitErr *ssh.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitStatus()
		} else if timedOut {
			exitCode = -1
		}
	}

	cleanOut := rawOut
	if !rawInput {
		if idx := strings.LastIndex(cleanOut, startMarker+"\n"); idx >= 0 {
			cleanOut = cleanOut[idx+len(startMarker)+1:]
		} else if idx := strings.LastIndex(cleanOut, startMarker); idx >= 0 {
			cleanOut = cleanOut[idx+len(startMarker):]
		}
		if eIdx := strings.LastIndex(cleanOut, endMarker); eIdx >= 0 {
			tail := strings.TrimSpace(cleanOut[eIdx+len(endMarker):])
			if nl := strings.IndexByte(tail, '\n'); nl >= 0 {
				tail = strings.TrimSpace(tail[:nl])
			}
			if parsed, perr := strconv.Atoi(tail); perr == nil {
				exitCode = parsed
			}
			cleanOut = strings.TrimSuffix(cleanOut[:eIdx], "\n")
		}
	}

	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "direct_ssh.exec_mcp", hostID,
		fmt.Sprintf("grant=%s user=%s addr=%s exit=%d timed_out=%t", grant.GrantID, grant.TargetUser, connectedAddr, exitCode, timedOut), "ok")

	res := map[string]any{
		"grant_id":       grant.GrantID,
		"host_id":        grant.HostID,
		"target_user":    grant.TargetUser,
		"connected_addr": connectedAddr,
		"mode":           grant.Mode,
		"exit_code":      exitCode,
		"timed_out":      timedOut,
		"truncated":      truncated,
		"output":         cleanOut,
		"duration_ms":    time.Since(started).Milliseconds(),
	}
	if includeRaw {
		res["raw_output"] = rawOut
	}
	if timedOut {
		res["error"] = "ssh command timed out"
		return res, true
	}
	return res, false
}

type lockedLimitedWriter struct {
	mu        *sync.Mutex
	buf       *bytes.Buffer
	limit     int
	truncated bool
}

func (w *lockedLimitedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf.Len() >= w.limit {
		w.truncated = true
		return len(p), nil
	}
	rem := w.limit - w.buf.Len()
	if len(p) > rem {
		_, _ = w.buf.Write(p[:rem])
		w.truncated = true
		return len(p), nil
	}
	_, _ = w.buf.Write(p)
	return len(p), nil
}

func (s *Server) pruneExpiredSSHSessionsLocked(now time.Time) {
	for id, ms := range s.sshSessions {
		ms.mu.Lock()
		expired := now.Sub(ms.lastUsed) > mcpSSHSessionIdleTTL
		ms.mu.Unlock()
		if expired {
			ms.close()
			delete(s.sshSessions, id)
		}
	}
}

func callerOwnerKey(caller domain.Caller) string {
	if caller.TokenID != "" {
		return "tok:" + caller.TokenID
	}
	return "actor:" + caller.Actor
}

func (s *Server) openDirectSSHSession(
	ctx context.Context,
	caller domain.Caller,
	hostID, targetUser, prefFam, prefIP, term string,
	cols, rows int,
	timeout time.Duration,
) (any, bool) {
	s.sshMu.Lock()
	s.pruneExpiredSSHSessionsLocked(time.Now().UTC())
	count := len(s.sshSessions)
	s.sshMu.Unlock()
	if count >= mcpMaxSSHSessions {
		return wrapErr(nil, fmt.Errorf("too many active MCP SSH sessions (max %d); close unused sessions first", mcpMaxSSHSessions))
	}

	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	grant, err := s.svc.IssueDirectSSHGrantWithOptions(tctx, caller, hostID, targetUser, domain.DirectSSHGrantOptions{
		PreferredFamily: prefFam,
		PreferredIP:     prefIP,
	})
	if err != nil {
		return wrapErr(nil, err)
	}
	client, connectedAddr, err := dialDirectSSHGrant(tctx, grant, timeout)
	if err != nil {
		return wrapErr(nil, err)
	}
	sess, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return wrapErr(nil, err)
	}
	if strings.TrimSpace(term) == "" {
		term = "xterm-256color"
	}
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 40
	}
	if err := sess.RequestPty(term, rows, cols, ssh.TerminalModes{ssh.ECHO: 1}); err != nil {
		_ = sess.Close()
		_ = client.Close()
		return wrapErr(nil, fmt.Errorf("request pty failed: %w", err))
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		_ = client.Close()
		return wrapErr(nil, err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		_ = client.Close()
		return wrapErr(nil, err)
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		_ = sess.Close()
		_ = client.Close()
		return wrapErr(nil, err)
	}
	if err := sess.Shell(); err != nil {
		_ = sess.Close()
		_ = client.Close()
		return wrapErr(nil, fmt.Errorf("start shell failed: %w", err))
	}

	var idBuf [8]byte
	_, _ = rand.Read(idBuf[:])
	now := time.Now().UTC()
	ms := &mcpSSHSession{
		ID:            "mssh_" + hex.EncodeToString(idBuf[:]),
		GrantID:       grant.GrantID,
		HostID:        grant.HostID,
		TargetUser:    grant.TargetUser,
		ConnectedAddr: connectedAddr,
		OwnerKey:      callerOwnerKey(caller),
		Client:        client,
		Session:       sess,
		Stdin:         stdin,
		CreatedAt:     now,
		lastUsed:      now,
	}
	pump := func(r io.Reader) {
		buf := make([]byte, 8192)
		for {
			n, rerr := r.Read(buf)
			if n > 0 {
				ms.appendOutput(buf[:n])
			}
			if rerr != nil {
				return
			}
		}
	}
	go pump(stdout)
	go pump(stderr)
	go func() {
		werr := sess.Wait()
		ms.mu.Lock()
		ms.closed = true
		rc := 0
		if werr != nil {
			var ee *ssh.ExitError
			if errors.As(werr, &ee) {
				rc = ee.ExitStatus()
			} else {
				ms.closeErr = werr.Error()
			}
		}
		ms.exitCode = &rc
		ms.mu.Unlock()
		_ = client.Close()
	}()

	s.sshMu.Lock()
	s.sshSessions[ms.ID] = ms
	s.sshMu.Unlock()

	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "direct_ssh.session_open", hostID,
		fmt.Sprintf("session=%s grant=%s user=%s addr=%s", ms.ID, grant.GrantID, grant.TargetUser, connectedAddr), "ok")

	time.Sleep(150 * time.Millisecond)
	if err := s.svc.RecheckMCPSource(caller); err != nil {
		s.sshMu.Lock()
		delete(s.sshSessions, ms.ID)
		s.sshMu.Unlock()
		ms.close()
		return wrapErr(nil, err)
	}
	initialOut, trunc, closed, rc, closeErr := ms.drainOutput(64 << 10)
	return map[string]any{
		"session_id":     ms.ID,
		"grant_id":       ms.GrantID,
		"host_id":        ms.HostID,
		"target_user":    ms.TargetUser,
		"connected_addr": ms.ConnectedAddr,
		"idle_ttl_sec":   int(mcpSSHSessionIdleTTL.Seconds()),
		"output":         initialOut,
		"truncated":      trunc,
		"closed":         closed,
		"exit_code":      rc,
		"close_error":    closeErr,
	}, false
}

func (s *Server) directSSHSessionIO(caller domain.Caller, sessionID, input string, cols, rows, waitMs, maxBytes int) (any, bool) {
	if sessionID == "" {
		return wrapErr(nil, errors.New("session_id is required"))
	}
	s.sshMu.Lock()
	s.pruneExpiredSSHSessionsLocked(time.Now().UTC())
	ms, ok := s.sshSessions[sessionID]
	s.sshMu.Unlock()
	if !ok {
		return wrapErr(nil, errors.New("ssh session not found or expired"))
	}
	if cols > 0 && rows > 0 {
		_ = ms.Session.WindowChange(rows, cols)
	}
	if input != "" {
		if _, err := io.WriteString(ms.Stdin, input); err != nil {
			if denied := s.svc.RecheckMCPSource(caller); denied != nil {
				return wrapErr(nil, denied)
			}
			out, trunc, closed, rc, closeErr := ms.drainOutput(maxBytes)
			return map[string]any{
				"session_id":  sessionID,
				"error":       err.Error(),
				"output":      out,
				"truncated":   trunc,
				"closed":      closed,
				"exit_code":   rc,
				"close_error": closeErr,
			}, true
		}
	}
	if waitMs < 0 {
		waitMs = 0
	}
	if waitMs == 0 && input != "" {
		waitMs = 300
	}
	if waitMs > 15000 {
		waitMs = 15000
	}
	if waitMs > 0 {
		time.Sleep(time.Duration(waitMs) * time.Millisecond)
	}
	if err := s.svc.RecheckMCPSource(caller); err != nil {
		return wrapErr(nil, err)
	}
	out, trunc, closed, rc, closeErr := ms.drainOutput(maxBytes)
	if closed {
		s.sshMu.Lock()
		delete(s.sshSessions, sessionID)
		s.sshMu.Unlock()
	}
	return map[string]any{
		"session_id":  sessionID,
		"output":      out,
		"truncated":   trunc,
		"closed":      closed,
		"exit_code":   rc,
		"close_error": closeErr,
	}, false
}

func (s *Server) closeDirectSSHSession(caller domain.Caller, sessionID string) (any, bool) {
	if sessionID == "" {
		return wrapErr(nil, errors.New("session_id is required"))
	}
	s.sshMu.Lock()
	ms, ok := s.sshSessions[sessionID]
	if ok {
		delete(s.sshSessions, sessionID)
	}
	s.sshMu.Unlock()
	if !ok {
		return wrapErr(nil, errors.New("ssh session not found"))
	}
	ms.close()
	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "direct_ssh.session_close", ms.HostID, "session="+sessionID, "ok")
	return map[string]any{"closed": true, "session_id": sessionID}, false
}

// ==================== 认证与 Passkey 安全 ====================

func (s *Server) handleAuthSecurityManage(caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action          string `json:"action"`
		ID              string `json:"id"`
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
		Confirm         bool   `json:"confirm"`
		SessionToken    string `json:"session_token"`
		All             bool   `json:"all"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}

	switch a.Action {
	case "whoami":
		return map[string]any{
			"actor":         caller.Actor,
			"scope":         caller.Scope,
			"source_ip":     caller.SourceIP,
			"via":           caller.Via,
			"token_id":      caller.TokenID,
			"host_scoped":   caller.IsHostScoped(),
			"allowed_hosts": caller.AllowedHosts,
			"allowed_tags":  caller.AllowedTags,
		}, false

	case "passkey_status":
		recs, _ := s.svc.Meta.ListPasskeys()
		return map[string]any{
			"has_passkey":      len(recs) > 0,
			"passkey_count":    len(recs),
			"password_enabled": s.svc.Meta.IsPasswordEnabled(),
		}, false
	}

	// 以下全部敏感认证与凭据管理操作要求全局 admin_full
	if err := s.svc.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return wrapErr(nil, err)
	}

	switch a.Action {
	case "list_passkeys":
		recs, err := s.svc.Meta.ListPasskeys()
		if err != nil {
			return wrapErr(nil, err)
		}
		type pkItem struct {
			ID         string     `json:"id"`
			Name       string     `json:"name"`
			CreatedAt  time.Time  `json:"created_at"`
			LastUsedAt *time.Time `json:"last_used_at,omitempty"`
		}
		out := make([]pkItem, 0, len(recs))
		for _, rec := range recs {
			out = append(out, pkItem{ID: rec.ID, Name: rec.Name, CreatedAt: rec.CreatedAt, LastUsedAt: rec.LastUsedAt})
		}
		return map[string]any{
			"password_enabled": s.svc.Meta.IsPasswordEnabled(),
			"passkeys":         out,
		}, false

	case "delete_passkey":
		id := strings.TrimSpace(a.ID)
		if id == "" {
			return wrapErr(nil, errors.New("id is required"))
		}
		if err := s.svc.Meta.DeletePasskey(id); err != nil {
			return wrapErr(nil, err)
		}
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.passkey_delete", id, "", "ok")
		return map[string]any{"deleted": true, "id": id}, false

	case "revoke_web_sessions":
		if strings.TrimSpace(a.SessionToken) != "" {
			if err := s.svc.Meta.DeleteWebSession(a.SessionToken); err != nil {
				return wrapErr(nil, err)
			}
			// hm:if webssh
			s.svc.CloseWebSSHSessionsBySessionHash(storage.SHA256Hex(a.SessionToken), "web_session_revoked")
			// hm:end
			s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.logout", "admin", "single_web_session_revoked", "ok")
			return map[string]any{"ok": true, "scope": "single"}, false
		}
		if !a.All {
			return wrapErr(nil, errors.New("provide session_token or set all=true to revoke all web sessions"))
		}
		if err := s.svc.Meta.DeleteAllWebSessions(); err != nil {
			return wrapErr(nil, err)
		}
		// hm:if webssh
		s.svc.CloseAllWebSSHSessions(true, "all_web_sessions_revoked")
		// hm:end
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.logout", "admin", "all_web_sessions_revoked", "ok")
		return map[string]any{"ok": true, "scope": "all"}, false

	case "change_password":
		if len(a.NewPassword) < 10 {
			return wrapErr(nil, errors.New("new_password must be at least 10 chars"))
		}
		if len(a.NewPassword) > 256 {
			return wrapErr(nil, errors.New("new_password exceeds maximum length"))
		}
		if s.svc.Meta.IsPasswordEnabled() {
			if !s.svc.Meta.VerifyAdminPassword("admin", a.CurrentPassword) {
				s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.change_password", "admin", "wrong current password", "denied")
				return wrapErr(nil, errors.New("current password incorrect"))
			}
		} else if !a.Confirm {
			return wrapErr(nil, errors.New("password login is currently disabled; pass confirm=true to re-enable password login"))
		}
		if err := s.svc.Meta.SetAdminPassword("admin", a.NewPassword); err != nil {
			return wrapErr(nil, err)
		}
		_ = os.Remove(filepath.Join(s.svc.Cfg.DataDir, "bootstrap-admin.txt"))
		if err := s.svc.Meta.DeleteAllWebSessions(); err != nil {
			return wrapErr(nil, fmt.Errorf("revoke web sessions failed: %w", err))
		}
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.change_password", "admin", "all web sessions revoked", "ok")
		return map[string]any{"ok": true, "password_enabled": true, "web_sessions_revoked": true}, false

	case "disable_password":
		if !a.Confirm {
			return wrapErr(nil, errors.New("confirm=true is required to disable password login"))
		}
		if err := s.svc.Meta.DisableAdminPassword(s.svc.Cfg.DataDir); err != nil {
			return wrapErr(nil, err)
		}
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.disable_password", "admin", "switched to passkey-only login", "ok")
		return map[string]any{"ok": true, "password_enabled": false}, false
	}
	return map[string]any{"error": "unsupported auth_security action: " + a.Action}, true
}

// ==================== 系统信息、引导分发与事件流 ====================

func (s *Server) handleSystemInfoQuery(ctx context.Context, caller domain.Caller, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Action         string `json:"action"`
		OS             string `json:"os"`
		Arch           string `json:"arch"`
		IncludeContent bool   `json:"include_content"`
		Offset         int64  `json:"offset"`
		MaxBytes       int    `json:"max_bytes"`
		ExpectedSHA256 string `json:"expected_sha256"`
		AfterEventID   string `json:"after_event_id"`
		WaitSeconds    int    `json:"wait_seconds"`
		Limit          int    `json:"limit"`
	}
	if err := decodeMCPArgs(rawArgs, &a); err != nil {
		return wrapErr(nil, err)
	}
	switch a.Action {
	case "healthz":
		return map[string]any{"status": "ok", "service": "hostmoon-mcp", "time": time.Now().UTC()}, false

	case "system_info":
		return s.svc.SystemInfo(), false

	case "geo_catalog":
		return wrapErr(s.svc.GetGeoCatalog(caller))

	case "bootstrap_install_script":
		return map[string]any{
			"content_type": "text/x-shellscript; charset=utf-8",
			"script":       domain.InstallScriptSH,
		}, false

	case "bootstrap_binary_info":
		goos := strings.ToLower(strings.TrimSpace(a.OS))
		goarch := strings.ToLower(strings.TrimSpace(a.Arch))
		query := func(osName, archName string, content bool) (map[string]any, error) {
			var offset int64
			var limit int
			var expected string
			if content {
				offset, limit, expected = a.Offset, a.MaxBytes, a.ExpectedSHA256
				if limit <= 0 {
					limit = defaultBinChunkBytes
				}
				limit = min(limit, maxBinChunkBytes)
			}
			chunk, sig, err := s.svc.ReadAgentBinary(ctx, osName, archName, offset, limit, expected)
			if err != nil {
				return nil, err
			}
			name := fmt.Sprintf("hostmoon-agent-%s-%s", osName, archName)
			res := map[string]any{
				"name": name, "os": osName, "arch": archName,
				"size_bytes": chunk.Size, "sha256": chunk.SHA256, "file_sha256": chunk.SHA256,
				"sha256_line": fmt.Sprintf("%s  %s\n", chunk.SHA256, name), "release_sig": sig,
			}
			if content {
				sum := sha256.Sum256(chunk.Data)
				next := offset + int64(len(chunk.Data))
				res["offset"] = offset
				res["bytes_read"] = len(chunk.Data)
				res["next_offset"] = next
				res["eof"] = next == chunk.Size
				res["encoding"] = "base64"
				res["chunk_sha256"] = hex.EncodeToString(sum[:])
				res["content"] = base64.StdEncoding.EncodeToString(chunk.Data)
			}
			return res, nil
		}
		if goos == "" && goarch == "" {
			items := []map[string]any{}
			for _, osName := range []string{"linux", "darwin"} {
				for _, archName := range []string{"amd64", "arm64"} {
					if item, err := query(osName, archName, false); err == nil {
						items = append(items, item)
					}
				}
			}
			return map[string]any{"items": items, "count": len(items)}, false
		}
		if goos == "" || goarch == "" {
			return wrapErr(nil, errors.New("both os and arch are required when querying a specific binary"))
		}
		return wrapErr(query(goos, goarch, a.IncludeContent))

	case "poll_events":
		feed, err := s.svc.OpenEventFeed(ctx, caller, a.AfterEventID)
		if err != nil {
			return wrapErr(nil, err)
		}
		defer feed.Close()
		return wrapErr(feed.Next(ctx, a.Limit, time.Duration(min(max(a.WaitSeconds, 0), 15))*time.Second))
	}
	return map[string]any{"error": "unsupported system_info action: " + a.Action}, true
}
