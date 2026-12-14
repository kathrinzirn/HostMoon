package storage

import "errors"

// BeginMCPAudit 在操作前持久化最小化参数。异常退出时保留 pending 记录。
func (s *MetaStore) BeginMCPAudit(actor, sourceIP, tool, resource, summary string) (int64, error) {
	row, err := s.db.Exec(`INSERT INTO audit_logs(at, actor, source_ip, action, resource, detail, result) VALUES (?, ?, ?, ?, ?, ?, 'pending')`,
		s.nowRFC3339(), actor, sourceIP, "mcp."+tool, resource, summary)
	if err != nil {
		return 0, err
	}
	return row.LastInsertId()
}

func (s *MetaStore) FinishMCPAudit(id int64, outcome string) error {
	switch outcome {
	case "ok", "error", "denied":
	default:
		return errors.New("invalid audit outcome")
	}
	res, err := s.db.Exec(`UPDATE audit_logs SET result=? WHERE id=? AND result='pending' AND action LIKE 'mcp.%'`, outcome, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("audit record was not pending")
	}
	return nil
}
