package directssh

import (
	"fmt"
	"log"
	"strings"
)

// AuditEvent 描述写入主机审计通道（journald / syslog）的结构化直连 SSH 事件。
// 安全红线：严禁包含明文 Grant、明文 SSH 登录名、Cookie、完整命令或 PTY 正文。
type AuditEvent struct {
	Event          string // auth_ok | auth_fail | session_start | session_end | session_revoke | lease_expired
	GrantID        string
	ConnectionID   string
	SessionRef     string
	HostID         string
	InstID         string
	TargetUser     string
	TargetUID      int
	RemoteIP       string
	Reason         string
	IOClosed       bool
	ProcsReaped    bool
	LoginUIDStatus string
	Priority       int // syslog priority: 6=info, 5=notice, 4=warning
}

func cleanAuditVal(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\x00' {
			b.WriteByte(' ')
		} else if r >= 32 && r != 127 {
			b.WriteRune(r)
		}
		if b.Len() >= maxLen {
			break
		}
	}
	return b.String()
}

func formatAuditLine(ev AuditEvent) string {
	parts := []string{
		"hm_direct_ssh",
		"event=" + cleanAuditVal(ev.Event, 32),
	}
	if v := cleanAuditVal(ev.GrantID, 64); v != "" {
		parts = append(parts, "grant_id="+v)
	}
	if v := cleanAuditVal(ev.ConnectionID, 64); v != "" {
		parts = append(parts, "conn_id="+v)
	}
	if v := cleanAuditVal(ev.SessionRef, 48); v != "" {
		parts = append(parts, "session_ref="+v)
	}
	if v := cleanAuditVal(ev.HostID, 64); v != "" {
		parts = append(parts, "host_id="+v)
	}
	if v := cleanAuditVal(ev.TargetUser, 32); v != "" {
		parts = append(parts, "target_user="+v)
	}
	if ev.TargetUID >= 0 {
		parts = append(parts, fmt.Sprintf("target_uid=%d", ev.TargetUID))
	}
	if v := cleanAuditVal(ev.RemoteIP, 64); v != "" {
		parts = append(parts, "remote_ip="+v)
	}
	if v := cleanAuditVal(ev.Reason, 128); v != "" {
		parts = append(parts, "reason="+v)
	}
	if ev.IOClosed {
		parts = append(parts, "io_closed=true")
	}
	if ev.ProcsReaped {
		parts = append(parts, "procs_reaped=true")
	}
	if v := cleanAuditVal(ev.LoginUIDStatus, 32); v != "" {
		parts = append(parts, "loginuid="+v)
	}
	return strings.Join(parts, " ")
}

func logAuditFallback(line string) {
	log.Printf("[directssh-audit] %s", line)
}
