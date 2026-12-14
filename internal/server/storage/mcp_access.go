package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"hostmoon/pkg/model"
)

// ActiveAgentBinding 只核实候选连接的当前归属。不调用会结束证书轮换宽限期的握手验证。
func (s *MetaStore) ActiveAgentBinding(hostID, installID, serial string) (bool, error) {
	if hostID == "" || installID == "" || serial == "" {
		return false, nil
	}
	var expires, current, previous string
	var grace sql.NullString
	err := s.ro().QueryRow(`SELECT i.expires_at, i.cert_serial, i.prev_cert_serial, i.prev_grace_until
		FROM hosts h JOIN agent_installations i ON i.id=h.active_install_id AND i.host_id=h.id
		WHERE h.id=? AND h.kind=? AND h.active_install_id=? AND h.status IN (?,?,?)
		AND i.status='active' AND i.revoked_at IS NULL`,
		hostID, model.HostKindAgent, installID, model.HostStatusOnline, model.HostStatusDegraded, model.HostStatusMaintenance).
		Scan(&expires, &current, &previous, &grace)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now := s.nowUTC()
	if !now.Before(parseTime(expires)) {
		return false, nil
	}
	return strings.EqualFold(serial, current) ||
		(strings.EqualFold(serial, previous) && grace.Valid && !now.After(parseTime(grace.String))), nil
}

// 老版本未保存白名单来源，读取和部分更新时均沿用原有的独立名单。
func decodeAccessPolicy(raw string) (model.AccessPolicy, error) {
	pol := model.AccessPolicy{MCPAllowlistMode: model.MCPAllowlistIndependent}
	err := json.Unmarshal([]byte(raw), &pol)
	return pol, err
}

// UpdateAccessPolicy 在同一写事务里读取最新策略、应用变更并保留回滚快照和审计。
// edit 仅合并字段并校验，不得在回调中访问数据库。
func (s *MetaStore) UpdateAccessPolicy(actor, sourceIP string, edit func(*model.AccessPolicy) error) (model.AccessPolicy, error) {
	return s.changeAccessPolicy(actor, sourceIP, "access_policy", edit)
}

// RollbackAccessPolicy 和在线管理端串行提交，回滚前的当前值作为下一次恢复点。
func (s *MetaStore) RollbackAccessPolicy() (model.AccessPolicy, error) {
	return s.changeAccessPolicy("local-cli", "", "access_policy_prev", nil)
}

func (s *MetaStore) changeAccessPolicy(actor, sourceIP, key string, edit func(*model.AccessPolicy) error) (model.AccessPolicy, error) {
	var next model.AccessPolicy
	tx, err := s.db.Begin()
	if err != nil {
		return next, err
	}
	defer tx.Rollback()
	var raw string
	if err = tx.QueryRow("SELECT value_json FROM settings WHERE key='access_policy'").Scan(&raw); err != nil {
		return next, err
	}
	base := raw
	if key == "access_policy_prev" {
		if err = tx.QueryRow("SELECT value_json FROM settings WHERE key='access_policy_prev'").Scan(&base); err != nil {
			return next, fmt.Errorf("read previous access policy: %w", err)
		}
	}
	if next, err = decodeAccessPolicy(base); err != nil {
		return model.AccessPolicy{}, err
	}
	if edit != nil {
		if err = edit(&next); err != nil {
			return model.AccessPolicy{}, err
		}
	}
	next.UpdatedAt = s.nowUTC()
	value, err := json.Marshal(next)
	if err != nil {
		return model.AccessPolicy{}, err
	}
	now := s.nowRFC3339()
	if _, err = tx.Exec(`INSERT INTO settings(key, value_json, updated_at) VALUES
		('access_policy_prev', ?, ?), ('access_policy', ?, ?)
		ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at`,
		raw, now, string(value), now); err != nil {
		return model.AccessPolicy{}, err
	}
	detail := fmt.Sprintf("mode=%s mcp_allowlist_mode=%s mcp_public_enabled=%v mcp_require_pq=%v mcp_managed_egress_only=%v",
		next.AdminMode, next.MCPAllowlistMode, next.MCPPublicEnabled, next.MCPRequirePQ, next.MCPManagedEgressOnly)
	if _, err = tx.Exec(`INSERT INTO audit_logs(at, actor, source_ip, action, resource, detail, result)
		VALUES (?, ?, ?, 'settings.access_policy', 'access_policy', ?, 'ok')`, now, actor, sourceIP, detail); err != nil {
		return model.AccessPolicy{}, err
	}
	if err = tx.Commit(); err != nil {
		return model.AccessPolicy{}, err
	}
	s.accessPolicy.Store(nil)
	return next, nil
}
