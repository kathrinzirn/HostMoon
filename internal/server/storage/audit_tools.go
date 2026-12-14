package storage

import (
	"fmt"

	"hostmoon/pkg/model"
)

const (
	DefaultAuditLimit = 100
	MaxAuditLimit     = 1000
)

// ListAuditsWithMore 多取一条判断是否还有更早记录，调用方仍可使用原数组格式。
func (s *MetaStore) ListAuditsWithMore(limit int) ([]model.AuditEntry, bool, error) {
	if limit == 0 {
		limit = DefaultAuditLimit
	}
	if limit < 0 || limit > MaxAuditLimit {
		return nil, false, fmt.Errorf("审计查询 limit 必须介于 0 和 %d 之间", MaxAuditLimit)
	}
	rows, err := s.ro().Query(`SELECT id, at, actor, source_ip, action, resource, detail, result FROM audit_logs ORDER BY id DESC LIMIT ?`, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := make([]model.AuditEntry, 0, limit)
	for rows.Next() {
		if len(out) == limit {
			return out, true, nil
		}
		var e model.AuditEntry
		var atStr string
		if err := rows.Scan(&e.ID, &atStr, &e.Actor, &e.SourceIP, &e.Action, &e.Resource, &e.Detail, &e.Result); err != nil {
			return nil, false, err
		}
		e.At = parseTime(atStr)
		// 旧版 called 记录可能保留原始参数。在只读投影中隐藏，保留原始审计链。
		if e.Result == "called" {
			e.Detail = "[REDACTED]"
		}
		out = append(out, e)
	}
	return out, false, rows.Err()
}
