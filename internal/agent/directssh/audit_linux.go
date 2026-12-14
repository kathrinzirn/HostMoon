//go:build linux

package directssh

import (
	"bytes"
	"log/syslog"
	"net"
	"strconv"
	"sync"
)

const journaldSocketPath = "/run/systemd/journal/socket"

var syslogOnce struct {
	mu sync.Mutex
	w  *syslog.Writer
}

// EmitAudit 在 Linux 优先通过纯 Go Unix datagram 写入 journald（SYSLOG_FACILITY=10 + HM_* 结构化字段），
// 不可用时降级为本机 syslog (LOG_AUTHPRIV) 或标准日志。
func EmitAudit(ev AuditEvent) {
	if ev.Priority <= 0 {
		ev.Priority = 6
	}
	line := formatAuditLine(ev)
	if writeJournald(ev, line) == nil {
		return
	}
	if writeAuthprivSyslog(ev.Priority, line) == nil {
		return
	}
	logAuditFallback(line)
}

func writeJournald(ev AuditEvent, msg string) error {
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: journaldSocketPath, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()

	var buf bytes.Buffer
	writeField := func(k, v string) {
		v = cleanAuditVal(v, 256)
		if v == "" {
			return
		}
		buf.WriteString(k)
		buf.WriteByte('=')
		buf.WriteString(v)
		buf.WriteByte('\n')
	}

	writeField("SYSLOG_IDENTIFIER", "hostmoon-agent")
	writeField("SYSLOG_FACILITY", "10") // LOG_AUTHPRIV
	writeField("PRIORITY", strconv.Itoa(ev.Priority))
	writeField("MESSAGE", msg)
	writeField("HM_EVENT", ev.Event)
	writeField("HM_GRANT_ID", ev.GrantID)
	writeField("HM_CONNECTION_ID", ev.ConnectionID)
	writeField("HM_SESSION_REF", ev.SessionRef)
	writeField("HM_HOST_ID", ev.HostID)
	writeField("HM_INST_ID", ev.InstID)
	writeField("HM_TARGET_USER", ev.TargetUser)
	if ev.TargetUID >= 0 {
		writeField("HM_TARGET_UID", strconv.Itoa(ev.TargetUID))
	}
	writeField("HM_REMOTE_IP", ev.RemoteIP)
	writeField("HM_REASON", ev.Reason)
	writeField("HM_IO_CLOSED", strconv.FormatBool(ev.IOClosed))
	writeField("HM_PROCS_REAPED", strconv.FormatBool(ev.ProcsReaped))
	writeField("HM_LOGINUID", ev.LoginUIDStatus)

	_, err = conn.Write(buf.Bytes())
	return err
}

func writeAuthprivSyslog(priority int, line string) error {
	syslogOnce.mu.Lock()
	defer syslogOnce.mu.Unlock()
	if syslogOnce.w == nil {
		w, err := syslog.New(syslog.LOG_AUTHPRIV|syslog.LOG_NOTICE, "hostmoon-agent")
		if err != nil {
			return err
		}
		syslogOnce.w = w
	}
	switch {
	case priority <= 4:
		return syslogOnce.w.Warning(line)
	case priority == 5:
		return syslogOnce.w.Notice(line)
	default:
		return syslogOnce.w.Info(line)
	}
}
