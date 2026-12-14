//go:build !linux

package directssh

import (
	"log/syslog"
	"sync"
)

var syslogOnce struct {
	mu sync.Mutex
	w  *syslog.Writer
}

// EmitAudit 在 macOS 等非 Linux 平台写入本机 syslog (LOG_AUTHPRIV)，不可用时降级标准日志。
func EmitAudit(ev AuditEvent) {
	if ev.Priority <= 0 {
		ev.Priority = 6
	}
	line := formatAuditLine(ev)
	syslogOnce.mu.Lock()
	if syslogOnce.w == nil {
		if w, err := syslog.New(syslog.LOG_AUTHPRIV|syslog.LOG_NOTICE, "hostmoon-agent"); err == nil {
			syslogOnce.w = w
		}
	}
	w := syslogOnce.w
	syslogOnce.mu.Unlock()

	if w != nil {
		var err error
		switch {
		case ev.Priority <= 4:
			err = w.Warning(line)
		case ev.Priority == 5:
			err = w.Notice(line)
		default:
			err = w.Info(line)
		}
		if err == nil {
			return
		}
	}
	logAuditFallback(line)
}
