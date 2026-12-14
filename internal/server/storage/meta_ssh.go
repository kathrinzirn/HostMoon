package storage

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

// MCPSSHSessionPrefix 标识由全局 admin_full MCP Token 签发的直连 SSH Grant/连接所属会话键。
// 其生命周期绑定对应 api_tokens 记录：Token 吊销或过期时事务级撤销并推入 Outbox。
const MCPSSHSessionPrefix = "mcp_token:"

// checkDirectSSHSessionActiveTx 在同一 SQL 事务内校验直连 SSH 所绑定的 Web Session 或 MCP Token 仍有效。
func checkDirectSSHSessionActiveTx(tx *sql.Tx, sessHash string, now time.Time) (time.Time, string, error) {
	if strings.HasPrefix(sessHash, MCPSSHSessionPrefix) {
		tokenID := strings.TrimPrefix(sessHash, MCPSSHSessionPrefix)
		if tokenID == "" {
			return time.Time{}, "mcp_token_revoked", nil
		}
		var scope, dataJSON string
		var expStr sql.NullString
		var revoked int
		err := tx.QueryRow(`SELECT scope, data_json, expires_at, revoked FROM api_tokens WHERE id = ?`, tokenID).Scan(&scope, &dataJSON, &expStr, &revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, "mcp_token_revoked", nil
		}
		if err != nil {
			return time.Time{}, "", err
		}
		if revoked != 0 || scope != string(model.ScopeAdminFull) {
			return time.Time{}, "mcp_token_revoked", nil
		}
		var tok model.APIToken
		if json.Unmarshal([]byte(dataJSON), &tok) == nil && (len(tok.AllowedHosts) > 0 || len(tok.AllowedTags) > 0) {
			return time.Time{}, "mcp_token_scoped", nil
		}
		if expStr.Valid && strings.TrimSpace(expStr.String) != "" {
			exp := parseTime(expStr.String)
			if exp.IsZero() || !now.Before(exp) {
				return time.Time{}, "mcp_token_expired", nil
			}
			return exp, "", nil
		}
		// 未设过期时间的长期 MCP Token：给予单次连接 24h 续租窗口（期间仍受 Token 吊销实时约束）
		return now.Add(24 * time.Hour), "", nil
	}
	var sessExpStr string
	err := tx.QueryRow(`SELECT expires_at FROM web_sessions WHERE session_hash = ?`, sessHash).Scan(&sessExpStr)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, "web_session_logged_out", nil
	}
	if err != nil {
		return time.Time{}, "", err
	}
	sessExp := parseTime(sessExpStr)
	if sessExp.IsZero() || !now.Before(sessExp) {
		_, _ = tx.Exec(`DELETE FROM web_sessions WHERE session_hash = ?`, sessHash)
		return time.Time{}, "web_session_expired", nil
	}
	return sessExp, "", nil
}

// GetDirectSSHSettings 读取系统全局直连 SSH 配置，缺省返回默认账户 "root"、默认开启原生终端唤起。
func (s *MetaStore) GetDirectSSHSettings() (model.DirectSSHSettings, error) {
	var cfg model.DirectSSHSettings
	err := s.GetSetting("direct_ssh_settings", &cfg)
	if errors.Is(err, ErrNotFound) {
		cfg = model.DirectSSHSettings{}
		err = nil
	}
	if err != nil {
		return model.DirectSSHSettings{}, err
	}
	if strings.TrimSpace(cfg.DefaultSSHTargetUser) == "" {
		cfg.DefaultSSHTargetUser = model.DefaultSSHTargetUser
	}
	if cfg.LaunchNativeTerminal == nil {
		launchNative := true
		cfg.LaunchNativeTerminal = &launchNative
	}
	// hm:if webssh
	if cfg.WebSSHEnabled == nil {
		webSSHEnabled := true
		cfg.WebSSHEnabled = &webSSHEnabled
	}
	// hm:end
	return cfg, nil
}

// SaveDirectSSHSettings 保存全局直连 SSH 默认目标账户和终端唤起策略。
func (s *MetaStore) SaveDirectSSHSettings(cfg model.DirectSSHSettings) error {
	cfg.DefaultSSHTargetUser = strings.TrimSpace(cfg.DefaultSSHTargetUser)
	if cfg.DefaultSSHTargetUser == "" {
		cfg.DefaultSSHTargetUser = model.DefaultSSHTargetUser
	}
	if !model.ValidSSHUsername(cfg.DefaultSSHTargetUser) {
		return fmt.Errorf("invalid default_ssh_user: %q", cfg.DefaultSSHTargetUser)
	}
	var prev *model.DirectSSHSettings
	loadPrev := func() *model.DirectSSHSettings {
		if prev == nil {
			if p, err := s.GetDirectSSHSettings(); err == nil {
				prev = &p
			}
		}
		return prev
	}
	if cfg.LaunchNativeTerminal == nil {
		// 向后兼容：仅提交部分字段时保留已保存的终端唤起开关（首次默认 true）
		launchNative := true
		if p := loadPrev(); p != nil {
			launchNative = p.ShouldLaunchNativeTerminal()
		}
		cfg.LaunchNativeTerminal = &launchNative
	}
	// hm:if webssh
	if cfg.WebSSHEnabled == nil {
		// 向后兼容：仅提交部分字段时保留已保存的 WebSSH 开关（首次默认 true）
		webSSHEnabled := true
		if p := loadPrev(); p != nil {
			webSSHEnabled = p.ShouldEnableWebSSH()
		}
		cfg.WebSSHEnabled = &webSSHEnabled
	}
	// hm:end
	cfg.UpdatedAt = s.nowUTC()
	// 只合并当前构建认识的字段。再次启用其他终端时仍沿用原来的开关。
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings(key, value_json, updated_at) VALUES ('direct_ssh_settings', ?, ?)
        ON CONFLICT(key) DO UPDATE SET value_json=json_patch(settings.value_json, excluded.value_json),
        updated_at=excluded.updated_at`, string(raw), s.nowRFC3339())
	if err == nil {
		s.invalidateSettingCache("direct_ssh_settings")
	}
	return err
}

// VerifyOrPinHostSSHPubKey 登记或核验 Agent 上报的 Ed25519 SSH 主机公钥：
//   - 首次登记或切换至新安装实例（installation_id 变化）允许写入/更新；
//   - 同一安装实例内若意外变更公钥，绝不覆盖，返回 changed=true 与 ErrSSHHostKeyChanged。
func (s *MetaStore) VerifyOrPinHostSSHPubKey(hostID, installationID, rawPubKey string) (blob string, fp string, changed bool, err error) {
	blob, fp, err = model.NormalizeSSHEd25519PubKey(rawPubKey)
	if err != nil {
		return "", "", false, err
	}
	// 只读快路径：常规重连/心跳公钥与指纹均未变化时免开写事务
	var fastKey, fastInst, fastFP string
	if ferr := s.ro().QueryRow(`SELECT ssh_host_pub_key, ssh_host_pub_key_inst, ssh_host_key_fp FROM hosts WHERE id = ?`, hostID).
		Scan(&fastKey, &fastInst, &fastFP); ferr == nil &&
		fastKey != "" && fastInst != "" && fastInst == installationID && fastKey == blob && fastFP == fp {
		return fastKey, fastFP, false, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", "", false, err
	}
	defer func() { _ = tx.Rollback() }()

	var curKey, curInst, curFP string
	err = tx.QueryRow(`SELECT ssh_host_pub_key, ssh_host_pub_key_inst, ssh_host_key_fp FROM hosts WHERE id = ?`, hostID).
		Scan(&curKey, &curInst, &curFP)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, ErrNotFound
	}
	if err != nil {
		return "", "", false, err
	}
	if curKey != "" && curInst != "" && curInst == installationID {
		if curKey != blob {
			return curKey, curFP, true, ErrSSHHostKeyChanged
		}
		if curFP == fp {
			return blob, fp, false, nil
		}
	}
	if _, err := tx.Exec(
		`UPDATE hosts SET ssh_host_pub_key = ?, ssh_host_pub_key_inst = ?, ssh_host_key_fp = ?, updated_at = ? WHERE id = ? AND status NOT IN ('retired', 'maintenance')`,
		blob, installationID, fp, s.nowRFC3339(), hostID,
	); err != nil {
		return "", "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", "", false, err
	}
	return blob, fp, false, nil
}

// CreateDirectSSHGrant 持久化一次已预登记（或即将预登记）的直连 SSH Grant 元数据（仅存 token SHA-256，绝不存明文）。
func (s *MetaStore) CreateDirectSSHGrant(g *model.DirectSSHGrant) error {
	if g.ID == "" {
		g.ID = "sshg_" + randHex(8)
	}
	if g.TokenSHA256 == "" || g.HostID == "" || g.InstallationID == "" || g.SessionHash == "" || g.SessionRef == "" {
		return errors.New("incomplete direct ssh grant fields")
	}
	if g.CreatedAt.IsZero() {
		g.CreatedAt = s.nowUTC()
	}
	if g.Status == "" {
		g.Status = model.SSHGrantStatusPrepared
	}
	g.MaxLeaseSec = model.ClampSSHLeaseSec(g.MaxLeaseSec)
	_, err := s.db.Exec(`INSERT INTO direct_ssh_grants(
		id, token_sha256, host_id, host_name, installation_id, session_hash, session_ref,
		actor, target_user, mode, max_lease_sec, status, created_at, expires_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		g.ID, g.TokenSHA256, g.HostID, g.HostName, g.InstallationID, g.SessionHash, g.SessionRef,
		g.Actor, g.TargetUser, g.Mode, g.MaxLeaseSec, g.Status,
		g.CreatedAt.UTC().Format(time.RFC3339Nano), g.ExpiresAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

// GetDirectSSHGrant 按 grant_id 查询 Grant 状态；若已超期且仍为 prepared，自动收敛状态为 expired。
func (s *MetaStore) GetDirectSSHGrant(grantID string) (*model.DirectSSHGrant, error) {
	var g model.DirectSSHGrant
	var createdStr, expiresStr string
	var consumedStr, revokedStr sql.NullString
	err := s.ro().QueryRow(`SELECT
		id, token_sha256, host_id, host_name, installation_id, session_hash, session_ref,
		actor, target_user, mode, max_lease_sec, status, created_at, expires_at,
		consumed_at, consumed_remote_ip, connection_id, revoked_at, revoke_reason
		FROM direct_ssh_grants WHERE id = ?`, grantID).Scan(
		&g.ID, &g.TokenSHA256, &g.HostID, &g.HostName, &g.InstallationID, &g.SessionHash, &g.SessionRef,
		&g.Actor, &g.TargetUser, &g.Mode, &g.MaxLeaseSec, &g.Status, &createdStr, &expiresStr,
		&consumedStr, &g.ConsumedRemoteIP, &g.ConnectionID, &revokedStr, &g.RevokeReason,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	g.CreatedAt = parseTime(createdStr)
	g.ExpiresAt = parseTime(expiresStr)
	if consumedStr.Valid && consumedStr.String != "" {
		t := parseTime(consumedStr.String)
		g.ConsumedAt = &t
	}
	if revokedStr.Valid && revokedStr.String != "" {
		t := parseTime(revokedStr.String)
		g.RevokedAt = &t
	}
	if g.Status == model.SSHGrantStatusPrepared && s.nowUTC().After(g.ExpiresAt) {
		g.Status = model.SSHGrantStatusExpired
		_, _ = s.db.Exec(`UPDATE direct_ssh_grants SET status = ? WHERE id = ? AND status = ?`,
			model.SSHGrantStatusExpired, g.ID, model.SSHGrantStatusPrepared)
	}
	return &g, nil
}

// RevokeDirectSSHGrant 撤销尚未消费的 Grant（例如 Agent PrepareGrant 失败时回滚）。
func (s *MetaStore) RevokeDirectSSHGrant(grantID, reason string) error {
	nowStr := s.nowRFC3339()
	_, err := s.db.Exec(
		`UPDATE direct_ssh_grants SET status = ?, revoked_at = ?, revoke_reason = ? WHERE id = ? AND status = ?`,
		model.SSHGrantStatusRevoked, nowStr, reason, grantID, model.SSHGrantStatusPrepared,
	)
	return err
}

// ConsumeDirectSSHGrant 在单个写事务内原子核销一次性 Grant：
//  1. 校验 Grant 存在、仍为 prepared、摘要恒时一致、mTLS 权威 hostID/installationID/targetUser 匹配且未过期；
//  2. 同一事务内复查绑定的 Web Session 仍存在且未过期（彻底消除登出与核销交错竞态）；
//  3. 原子将 Grant 置为 consumed 并写入活跃 direct_ssh_connections 记录，保证并发核销仅 1 次成功。
func (s *MetaStore) ConsumeDirectSSHGrant(
	hostID, installationID, grantID, tokenSHA256, connectionID, remoteIP, targetUser, clientVersion string,
) (*model.DirectSSHConnection, error) {
	if connectionID == "" {
		connectionID = "sshc_" + randHex(8)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var g model.DirectSSHGrant
	var createdStr, expiresStr string
	err = tx.QueryRow(`SELECT
		id, token_sha256, host_id, host_name, installation_id, session_hash, session_ref,
		actor, target_user, mode, max_lease_sec, status, created_at, expires_at
		FROM direct_ssh_grants WHERE id = ?`, grantID).Scan(
		&g.ID, &g.TokenSHA256, &g.HostID, &g.HostName, &g.InstallationID, &g.SessionHash, &g.SessionRef,
		&g.Actor, &g.TargetUser, &g.Mode, &g.MaxLeaseSec, &g.Status, &createdStr, &expiresStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	g.CreatedAt = parseTime(createdStr)
	g.ExpiresAt = parseTime(expiresStr)

	switch g.Status {
	case model.SSHGrantStatusPrepared:
	case model.SSHGrantStatusConsumed:
		return nil, ErrSSHGrantAlreadyUsed
	case model.SSHGrantStatusRevoked:
		return nil, ErrSSHGrantRevoked
	case model.SSHGrantStatusExpired:
		return nil, ErrSSHGrantExpired
	default:
		return nil, ErrSSHGrantMismatch
	}

	if len(g.TokenSHA256) != len(tokenSHA256) || subtle.ConstantTimeCompare([]byte(g.TokenSHA256), []byte(tokenSHA256)) != 1 {
		return nil, ErrSSHGrantMismatch
	}
	if g.HostID != hostID || g.InstallationID != installationID || g.TargetUser != targetUser {
		return nil, ErrSSHGrantMismatch
	}

	now := s.nowUTC()
	nowStr := now.Format(time.RFC3339Nano)
	if now.After(g.ExpiresAt) {
		_, _ = tx.Exec(`UPDATE direct_ssh_grants SET status = ? WHERE id = ? AND status = ?`,
			model.SSHGrantStatusExpired, g.ID, model.SSHGrantStatusPrepared)
		_ = tx.Commit()
		return nil, ErrSSHGrantExpired
	}

	// 同事务复查 Web Session 或 MCP Token 仍有效未登出/未吊销
	sessExp, invalidReason, err := checkDirectSSHSessionActiveTx(tx, g.SessionHash, now)
	if err != nil {
		return nil, err
	}
	if invalidReason != "" {
		_, _ = tx.Exec(`UPDATE direct_ssh_grants SET status = ?, revoked_at = ?, revoke_reason = ? WHERE id = ? AND status = ?`,
			model.SSHGrantStatusRevoked, nowStr, invalidReason, g.ID, model.SSHGrantStatusPrepared)
		_ = tx.Commit()
		return nil, ErrWebSessionInvalid
	}

	res, err := tx.Exec(
		`UPDATE direct_ssh_grants SET status = ?, consumed_at = ?, consumed_remote_ip = ?, connection_id = ? WHERE id = ? AND status = ?`,
		model.SSHGrantStatusConsumed, nowStr, remoteIP, connectionID, g.ID, model.SSHGrantStatusPrepared,
	)
	if err != nil {
		return nil, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected != 1 {
		return nil, ErrSSHGrantAlreadyUsed
	}

	leaseSec := model.ClampSSHLeaseSec(g.MaxLeaseSec)
	leaseUntil := now.Add(time.Duration(leaseSec) * time.Second)
	if leaseUntil.After(sessExp) {
		leaseUntil = sessExp
	}

	conn := &model.DirectSSHConnection{
		ID:               connectionID,
		GrantID:          g.ID,
		HostID:           g.HostID,
		HostName:         g.HostName,
		InstallationID:   g.InstallationID,
		SessionHash:      g.SessionHash,
		SessionRef:       g.SessionRef,
		Actor:            g.Actor,
		TargetUser:       g.TargetUser,
		RemoteIP:         remoteIP,
		ClientVersion:    clientVersion,
		Status:           model.SSHConnStatusActive,
		StartedAt:        now,
		LastRenewedAt:    now,
		LeaseUntil:       leaseUntil,
		SessionExpiresAt: sessExp,
	}
	if _, err := tx.Exec(`INSERT INTO direct_ssh_connections(
		id, grant_id, host_id, host_name, installation_id, session_hash, session_ref,
		actor, target_user, remote_ip, client_version, status,
		started_at, last_renewed_at, lease_until, session_expires_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		conn.ID, conn.GrantID, conn.HostID, conn.HostName, conn.InstallationID, conn.SessionHash, conn.SessionRef,
		conn.Actor, conn.TargetUser, conn.RemoteIP, conn.ClientVersion, conn.Status,
		nowStr, nowStr, leaseUntil.UTC().Format(time.RFC3339Nano), sessExp.UTC().Format(time.RFC3339Nano),
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return conn, nil
}

// RenewDirectSSHLease 处理 Agent 每 15s 上报的续租心跳；若会话已登出、连接已强踢或节点 SSH 已关则立即指示撤销。
func (s *MetaStore) RenewDirectSSHLease(hostID, installationID, connectionID, grantID string) (leaseUntil time.Time, leaseSec int, revoked bool, reason string, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return time.Time{}, 0, false, "", err
	}
	defer func() { _ = tx.Rollback() }()

	var sessHash, status, closeReason, targetUser string
	var maxLeaseSec int
	err = tx.QueryRow(`SELECT c.session_hash, c.status, c.close_reason, c.target_user, COALESCE(g.max_lease_sec, 60)
		FROM direct_ssh_connections c
		LEFT JOIN direct_ssh_grants g ON g.id = c.grant_id
		WHERE c.id = ? AND c.grant_id = ? AND c.host_id = ? AND c.installation_id = ?`,
		connectionID, grantID, hostID, installationID,
	).Scan(&sessHash, &status, &closeReason, &targetUser, &maxLeaseSec)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, 0, true, "connection_not_found", nil
	}
	if err != nil {
		return time.Time{}, 0, false, "", err
	}
	if status != model.SSHConnStatusActive {
		if closeReason == "" {
			closeReason = "connection_" + status
		}
		return time.Time{}, 0, true, closeReason, nil
	}

	now := s.nowUTC()
	nowStr := now.Format(time.RFC3339Nano)

	// 校验 Web Session 或 MCP Token 仍有效
	sessExp, invalidReason, err := checkDirectSSHSessionActiveTx(tx, sessHash, now)
	if err != nil {
		return time.Time{}, 0, false, "", err
	}
	if invalidReason != "" {
		_, _ = tx.Exec(`UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE id = ? AND status = ?`,
			model.SSHConnStatusRevoked, nowStr, invalidReason, connectionID, model.SSHConnStatusActive)
		_ = tx.Commit()
		return time.Time{}, 0, true, invalidReason, nil
	}

	// 校验主机仍存在、未退役且未关闭直连 SSH
	var hostStatus, hostDataJSON string
	err = tx.QueryRow(`SELECT status, data_json FROM hosts WHERE id = ?`, hostID).Scan(&hostStatus, &hostDataJSON)
	if errors.Is(err, sql.ErrNoRows) || hostStatus == string(model.HostStatusRetired) {
		_, _ = tx.Exec(`UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE id = ? AND status = ?`,
			model.SSHConnStatusRevoked, nowStr, "host_retired_or_deleted", connectionID, model.SSHConnStatusActive)
		_ = tx.Commit()
		return time.Time{}, 0, true, "host_retired_or_deleted", nil
	}
	if err != nil {
		return time.Time{}, 0, false, "", err
	}
	var hostObj model.Host
	if json.Unmarshal([]byte(hostDataJSON), &hostObj) == nil {
		if !hostObj.Inbound.SSHEnabled || !hostObj.Modules.Ops || hostObj.Profile == model.ProfileMonitorOnly {
			_, _ = tx.Exec(`UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE id = ? AND status = ?`,
				model.SSHConnStatusRevoked, nowStr, "ssh_disabled_on_host", connectionID, model.SSHConnStatusActive)
			_ = tx.Commit()
			return time.Time{}, 0, true, "ssh_disabled_on_host", nil
		}
		// P0-2：同事务复查目标系统账户仍处于当前主机有效允许白名单（含系统全局默认账户）
		allowed := hostObj.Inbound.SSHAllowedUsers
		if len(allowed) == 0 {
			defUser := model.DefaultSSHTargetUser
			var rawCfg string
			if qerr := tx.QueryRow(`SELECT value_json FROM settings WHERE key = 'direct_ssh_settings'`).Scan(&rawCfg); qerr == nil {
				var sc model.DirectSSHSettings
				if json.Unmarshal([]byte(rawCfg), &sc) == nil && strings.TrimSpace(sc.DefaultSSHTargetUser) != "" {
					defUser = strings.TrimSpace(sc.DefaultSSHTargetUser)
				}
			}
			allowed = []string{defUser}
		}
		if !slices.Contains(allowed, targetUser) {
			_, _ = tx.Exec(`UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE id = ? AND status = ?`,
				model.SSHConnStatusRevoked, nowStr, "target_user_no_longer_allowed", connectionID, model.SSHConnStatusActive)
			_ = tx.Commit()
			return time.Time{}, 0, true, "target_user_no_longer_allowed", nil
		}
		if hostObj.Inbound.SSHMaxLeaseSec > 0 && hostObj.Inbound.SSHMaxLeaseSec < maxLeaseSec {
			maxLeaseSec = hostObj.Inbound.SSHMaxLeaseSec
		}
	}

	leaseSec = model.ClampSSHLeaseSec(maxLeaseSec)
	leaseUntil = now.Add(time.Duration(leaseSec) * time.Second)
	if leaseUntil.After(sessExp) {
		leaseUntil = sessExp
		rem := int(leaseUntil.Sub(now).Seconds())
		if rem < 1 {
			rem = 1
		}
		leaseSec = rem
	}

	if _, err := tx.Exec(
		`UPDATE direct_ssh_connections SET last_renewed_at = ?, lease_until = ?, session_expires_at = ? WHERE id = ? AND status = ?`,
		nowStr, leaseUntil.UTC().Format(time.RFC3339Nano), sessExp.UTC().Format(time.RFC3339Nano), connectionID, model.SSHConnStatusActive,
	); err != nil {
		return time.Time{}, 0, false, "", err
	}
	if err := tx.Commit(); err != nil {
		return time.Time{}, 0, false, "", err
	}
	return leaseUntil, leaseSec, false, "", nil
}

// MarkDirectSSHConnectionClosed 记录 Agent 上报的会话正常/异常关闭通知（不覆盖已 revoked 状态）。
func (s *MetaStore) MarkDirectSSHConnectionClosed(hostID, installationID, connectionID, reason string, closedAt time.Time) error {
	if closedAt.IsZero() {
		closedAt = s.nowUTC()
	}
	if reason == "" {
		reason = "closed"
	}
	_, err := s.db.Exec(
		`UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE id = ? AND host_id = ? AND installation_id = ? AND status = ?`,
		model.SSHConnStatusClosed, closedAt.UTC().Format(time.RFC3339Nano), reason,
		connectionID, hostID, installationID, model.SSHConnStatusActive,
	)
	return err
}

// ListActiveDirectSSHConnections 列出当前活跃的直连 SSH 会话（可选按 host_id 过滤），并自动收敛已失联超期的僵死会话。
func (s *MetaStore) ListActiveDirectSSHConnections(hostID string) ([]model.DirectSSHConnection, error) {
	q := `SELECT
		id, grant_id, host_id, host_name, installation_id, session_hash, session_ref,
		actor, target_user, remote_ip, client_version, status,
		started_at, last_renewed_at, lease_until, session_expires_at, closed_at, close_reason
		FROM direct_ssh_connections WHERE status = ?`
	args := []any{model.SSHConnStatusActive}
	if hostID != "" {
		q += ` AND host_id = ?`
		args = append(args, hostID)
	}
	q += ` ORDER BY started_at DESC`

	rows, err := s.ro().Query(q, args...)
	if err != nil {
		return nil, err
	}

	now := s.nowUTC()
	var expiredIDs []string
	out := []model.DirectSSHConnection{}
	for rows.Next() {
		var c model.DirectSSHConnection
		var startedStr, renewedStr, leaseStr, sessExpStr string
		var closedStr sql.NullString
		if err := rows.Scan(
			&c.ID, &c.GrantID, &c.HostID, &c.HostName, &c.InstallationID, &c.SessionHash, &c.SessionRef,
			&c.Actor, &c.TargetUser, &c.RemoteIP, &c.ClientVersion, &c.Status,
			&startedStr, &renewedStr, &leaseStr, &sessExpStr, &closedStr, &c.CloseReason,
		); err != nil {
			_ = rows.Close()
			return nil, err
		}
		c.StartedAt = parseTime(startedStr)
		c.LastRenewedAt = parseTime(renewedStr)
		c.LeaseUntil = parseTime(leaseStr)
		c.SessionExpiresAt = parseTime(sessExpStr)
		if closedStr.Valid && closedStr.String != "" {
			t := parseTime(closedStr.String)
			c.ClosedAt = &t
		}
		if now.After(c.SessionExpiresAt) || now.After(c.LeaseUntil.Add(15*time.Second)) {
			expiredIDs = append(expiredIDs, c.ID)
			continue
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(expiredIDs) > 0 {
		s.batchExpireDirectSSHConnections(expiredIDs, now.Format(time.RFC3339Nano))
	}
	return out, nil
}

// GetDirectSSHConnection 按 connection_id 查询直连 SSH 会话记录。
func (s *MetaStore) GetDirectSSHConnection(connectionID string) (*model.DirectSSHConnection, error) {
	var c model.DirectSSHConnection
	var startedStr, renewedStr, leaseStr, sessExpStr string
	var closedStr sql.NullString
	err := s.ro().QueryRow(`SELECT
		id, grant_id, host_id, host_name, installation_id, session_hash, session_ref,
		actor, target_user, remote_ip, client_version, status,
		started_at, last_renewed_at, lease_until, session_expires_at, closed_at, close_reason
		FROM direct_ssh_connections WHERE id = ?`, connectionID).Scan(
		&c.ID, &c.GrantID, &c.HostID, &c.HostName, &c.InstallationID, &c.SessionHash, &c.SessionRef,
		&c.Actor, &c.TargetUser, &c.RemoteIP, &c.ClientVersion, &c.Status,
		&startedStr, &renewedStr, &leaseStr, &sessExpStr, &closedStr, &c.CloseReason,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.StartedAt = parseTime(startedStr)
	c.LastRenewedAt = parseTime(renewedStr)
	c.LeaseUntil = parseTime(leaseStr)
	c.SessionExpiresAt = parseTime(sessExpStr)
	if closedStr.Valid && closedStr.String != "" {
		t := parseTime(closedStr.String)
		c.ClosedAt = &t
	}
	return &c, nil
}

// RevokeDirectSSHConnection 在单 SQL 事务内标记连接为 revoked 并写入持久化 Outbox 撤销事件。
// 返回连接对象与新建的 Outbox 事件，由调用方同步向在线 Agent 发送强踢并回写投递状态（节点离线则留在 Outbox 重连补推）。
func (s *MetaStore) RevokeDirectSSHConnection(connectionID, reason string) (*model.DirectSSHConnection, *model.DirectSSHRevokeOutbox, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "admin_revoked"
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var c model.DirectSSHConnection
	var startedStr, renewedStr, leaseStr, sessExpStr string
	var closedStr sql.NullString
	err = tx.QueryRow(`SELECT
		id, grant_id, host_id, host_name, installation_id, session_hash, session_ref,
		actor, target_user, remote_ip, client_version, status,
		started_at, last_renewed_at, lease_until, session_expires_at, closed_at, close_reason
		FROM direct_ssh_connections WHERE id = ?`, connectionID).Scan(
		&c.ID, &c.GrantID, &c.HostID, &c.HostName, &c.InstallationID, &c.SessionHash, &c.SessionRef,
		&c.Actor, &c.TargetUser, &c.RemoteIP, &c.ClientVersion, &c.Status,
		&startedStr, &renewedStr, &leaseStr, &sessExpStr, &closedStr, &c.CloseReason,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	c.StartedAt = parseTime(startedStr)
	c.LastRenewedAt = parseTime(renewedStr)
	c.LeaseUntil = parseTime(leaseStr)
	c.SessionExpiresAt = parseTime(sessExpStr)

	now := s.nowUTC()
	nowStr := now.Format(time.RFC3339Nano)
	if c.Status == model.SSHConnStatusActive {
		if _, err := tx.Exec(
			`UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE id = ?`,
			model.SSHConnStatusRevoked, nowStr, reason, c.ID,
		); err != nil {
			return nil, nil, err
		}
		c.Status = model.SSHConnStatusRevoked
		c.ClosedAt = &now
		c.CloseReason = reason
	}

	exp := now.Add(20 * time.Minute)
	if c.LeaseUntil.Add(5 * time.Minute).After(exp) {
		exp = c.LeaseUntil.Add(5 * time.Minute)
	}
	ob := model.DirectSSHRevokeOutbox{
		ID:             "sshr_" + randHex(8),
		HostID:         c.HostID,
		InstallationID: c.InstallationID,
		Scope:          model.SSHRevokeScopeConnection,
		ConnectionID:   c.ID,
		SessionRef:     c.SessionRef,
		Reason:         reason,
		Status:         model.SSHRevokeOutboxPending,
		CreatedAt:      now,
		ExpiresAt:      exp,
	}
	if err := insertSSHRevokeOutboxTx(tx, ob); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return &c, &ob, nil
}

// ListPendingSSHRevokesForHost 返回目标节点当前所有未过期且待投递的 Outbox 撤销事件（供节点重连自动补推）。
func (s *MetaStore) ListPendingSSHRevokesForHost(hostID, installationID string) ([]model.DirectSSHRevokeOutbox, error) {
	rows, err := s.ro().Query(`SELECT
		id, host_id, installation_id, scope, connection_id, session_ref, reason,
		status, attempts, last_error, created_at, delivered_at, expires_at
		FROM direct_ssh_revokes
		WHERE status = ? AND (host_id = ? OR host_id = '')
		ORDER BY created_at ASC`,
		model.SSHRevokeOutboxPending, hostID,
	)
	if err != nil {
		return nil, err
	}

	now := s.nowUTC()
	var expiredIDs []string
	out := []model.DirectSSHRevokeOutbox{}
	for rows.Next() {
		ob, err := scanSSHRevokeOutbox(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		if now.After(ob.ExpiresAt) {
			expiredIDs = append(expiredIDs, ob.ID)
			continue
		}
		if ob.InstallationID != "" && installationID != "" && ob.InstallationID != installationID {
			continue
		}
		out = append(out, ob)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(expiredIDs) > 0 {
		s.batchExpireDirectSSHRevokes(expiredIDs)
	}
	return out, nil
}

// ListAllPendingSSHRevokes 返回全部尚未过期且待投递的撤销 Outbox 记录。
func (s *MetaStore) ListAllPendingSSHRevokes() ([]model.DirectSSHRevokeOutbox, error) {
	rows, err := s.ro().Query(`SELECT
		id, host_id, installation_id, scope, connection_id, session_ref, reason,
		status, attempts, last_error, created_at, delivered_at, expires_at
		FROM direct_ssh_revokes
		WHERE status = ?
		ORDER BY created_at ASC`,
		model.SSHRevokeOutboxPending,
	)
	if err != nil {
		return nil, err
	}

	now := s.nowUTC()
	var expiredIDs []string
	out := []model.DirectSSHRevokeOutbox{}
	for rows.Next() {
		ob, err := scanSSHRevokeOutbox(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		if now.After(ob.ExpiresAt) {
			expiredIDs = append(expiredIDs, ob.ID)
			continue
		}
		out = append(out, ob)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(expiredIDs) > 0 {
		s.batchExpireDirectSSHRevokes(expiredIDs)
	}
	return out, nil
}

func (s *MetaStore) batchExpireDirectSSHConnections(ids []string, nowStr string) {
	const chunkSize = 400
	for start := 0; start < len(ids); start += chunkSize {
		end := start + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		args := make([]any, 0, 4+len(chunk))
		args = append(args, model.SSHConnStatusClosed, nowStr, "lease_expired", model.SSHConnStatusActive)
		for _, id := range chunk {
			args = append(args, id)
		}
		q := `UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE status = ? AND id IN (?` + strings.Repeat(",?", len(chunk)-1) + `)`
		_, _ = s.db.Exec(q, args...)
	}
}

func (s *MetaStore) batchExpireDirectSSHRevokes(ids []string) {
	const chunkSize = 400
	for start := 0; start < len(ids); start += chunkSize {
		end := start + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		args := make([]any, 0, 2+len(chunk))
		args = append(args, model.SSHRevokeOutboxExpired, model.SSHRevokeOutboxPending)
		for _, id := range chunk {
			args = append(args, id)
		}
		q := `UPDATE direct_ssh_revokes SET status = ? WHERE status = ? AND id IN (?` + strings.Repeat(",?", len(chunk)-1) + `)`
		_, _ = s.db.Exec(q, args...)
	}
}

// MarkSSHRevokeDelivered 将指定 Outbox 撤销事件标记为已送达 Agent。
func (s *MetaStore) MarkSSHRevokeDelivered(revokeID string) error {
	nowStr := s.nowRFC3339()
	_, err := s.db.Exec(
		`UPDATE direct_ssh_revokes SET status = ?, delivered_at = ?, attempts = attempts + 1, last_error = '' WHERE id = ?`,
		model.SSHRevokeOutboxDelivered, nowStr, revokeID,
	)
	return err
}

// RecordSSHRevokeAttempt 记录一次推送失败的尝试次数与错误信息，保持 pending 以便重连或后续重试补推。
func (s *MetaStore) RecordSSHRevokeAttempt(revokeID, lastErr string) error {
	_, err := s.db.Exec(
		`UPDATE direct_ssh_revokes SET attempts = attempts + 1, last_error = ? WHERE id = ? AND status = ?`,
		lastErr, revokeID, model.SSHRevokeOutboxPending,
	)
	return err
}

// RevokeDirectSSHByHost 在关闭单机 SSH 开关或下线主机时原子撤销该主机全部未消费 Grant 与活跃连接并入队 Outbox。
func (s *MetaStore) RevokeDirectSSHByHost(hostID, reason string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.nowUTC()
	outboxItems, err := s.revokeDirectSSHByHostTx(tx, hostID, reason, now, now.Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.emitSSHRevokeQueued(outboxItems)
	return nil
}

// RevokeDirectSSHByHostNotInUsers 在收紧单机允许账户白名单时，立即撤销该主机上不再合规的未消费 Grant 与活跃连接并入队 Outbox。
func (s *MetaStore) RevokeDirectSSHByHostNotInUsers(hostID string, allowedUsers []string, reason string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := s.nowUTC()
	nowStr := now.Format(time.RFC3339Nano)
	outboxItems, err := s.revokeHostDisallowedUsersTx(tx, hostID, allowedUsers, reason, now, nowStr)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.emitSSHRevokeQueued(outboxItems)
	return nil
}

// RevokeDirectSSHDefaultUserChanged 在修改系统全局默认目标账户时，撤销所有跟随全局默认账户主机上不再合规的连接并入队 Outbox。
func (s *MetaStore) RevokeDirectSSHDefaultUserChanged(newDefaultUser, reason string) error {
	hosts, err := s.ListHosts()
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := s.nowUTC()
	nowStr := now.Format(time.RFC3339Nano)
	var allOutbox []model.DirectSSHRevokeOutbox
	for _, h := range hosts {
		if len(h.Inbound.SSHAllowedUsers) > 0 {
			continue
		}
		items, rerr := s.revokeHostDisallowedUsersTx(tx, h.ID, []string{newDefaultUser}, reason, now, nowStr)
		if rerr != nil {
			return rerr
		}
		allOutbox = append(allOutbox, items...)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.emitSSHRevokeQueued(allOutbox)
	return nil
}

func (s *MetaStore) revokeHostDisallowedUsersTx(tx *sql.Tx, hostID string, allowedUsers []string, reason string, now time.Time, nowStr string) ([]model.DirectSSHRevokeOutbox, error) {
	// 1. 撤销不再合规的 prepared Grant
	gRows, err := tx.Query(`SELECT id, target_user FROM direct_ssh_grants WHERE host_id = ? AND status = ?`, hostID, model.SSHGrantStatusPrepared)
	if err != nil {
		return nil, err
	}
	var badGrantIDs []string
	for gRows.Next() {
		var gid, u string
		if err := gRows.Scan(&gid, &u); err == nil && !slices.Contains(allowedUsers, u) {
			badGrantIDs = append(badGrantIDs, gid)
		}
	}
	gRows.Close()
	for _, gid := range badGrantIDs {
		if _, err := tx.Exec(`UPDATE direct_ssh_grants SET status = ?, revoked_at = ?, revoke_reason = ? WHERE id = ?`,
			model.SSHGrantStatusRevoked, nowStr, reason, gid); err != nil {
			return nil, err
		}
	}

	// 2. 撤销不再合规的活跃连接并逐条写入 Outbox
	cRows, err := tx.Query(`SELECT id, installation_id, session_ref, target_user FROM direct_ssh_connections WHERE host_id = ? AND status = ?`,
		hostID, model.SSHConnStatusActive)
	if err != nil {
		return nil, err
	}
	type badConn struct{ id, instID, sref string }
	var badConns []badConn
	for cRows.Next() {
		var bc badConn
		var u string
		if err := cRows.Scan(&bc.id, &bc.instID, &bc.sref, &u); err == nil && !slices.Contains(allowedUsers, u) {
			badConns = append(badConns, bc)
		}
	}
	cRows.Close()

	var out []model.DirectSSHRevokeOutbox
	exp := now.Add(20 * time.Minute)
	for _, bc := range badConns {
		if _, err := tx.Exec(`UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE id = ?`,
			model.SSHConnStatusRevoked, nowStr, reason, bc.id); err != nil {
			return nil, err
		}
		ob := model.DirectSSHRevokeOutbox{
			ID:             "sshr_" + randHex(8),
			HostID:         hostID,
			InstallationID: bc.instID,
			Scope:          model.SSHRevokeScopeConnection,
			ConnectionID:   bc.id,
			SessionRef:     bc.sref,
			Reason:         reason,
			Status:         model.SSHRevokeOutboxPending,
			CreatedAt:      now,
			ExpiresAt:      exp,
		}
		if err := insertSSHRevokeOutboxTx(tx, ob); err != nil {
			return nil, err
		}
		out = append(out, ob)
	}
	return out, nil
}

// --- 事务内部辅助函数 ---

type hostInstKey struct {
	HostID string
	InstID string
}

func (s *MetaStore) revokeDirectSSHBySessionTx(tx *sql.Tx, sessHash, reason string, now time.Time, nowStr string) ([]model.DirectSSHRevokeOutbox, error) {
	affected := make(map[hostInstKey]struct{})
	rows, err := tx.Query(`
		SELECT host_id, installation_id FROM direct_ssh_connections WHERE session_hash = ? AND status = ?
		UNION
		SELECT host_id, installation_id FROM direct_ssh_grants WHERE session_hash = ? AND status = ?`,
		sessHash, model.SSHConnStatusActive, sessHash, model.SSHGrantStatusPrepared,
	)
	if err != nil {
		return nil, fmt.Errorf("query affected ssh hosts by session: %w", err)
	}
	for rows.Next() {
		var k hostInstKey
		if err := rows.Scan(&k.HostID, &k.InstID); err != nil {
			rows.Close()
			return nil, err
		}
		if k.HostID != "" {
			affected[k] = struct{}{}
		}
	}
	rows.Close()

	if _, err := tx.Exec(
		`UPDATE direct_ssh_grants SET status = ?, revoked_at = ?, revoke_reason = ? WHERE session_hash = ? AND status = ?`,
		model.SSHGrantStatusRevoked, nowStr, reason, sessHash, model.SSHGrantStatusPrepared,
	); err != nil {
		return nil, fmt.Errorf("revoke grants by session: %w", err)
	}
	if _, err := tx.Exec(
		`UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE session_hash = ? AND status = ?`,
		model.SSHConnStatusRevoked, nowStr, reason, sessHash, model.SSHConnStatusActive,
	); err != nil {
		return nil, fmt.Errorf("revoke connections by session: %w", err)
	}

	sessionRef := model.DeriveSSHSessionRef(sessHash)
	exp := now.Add(24 * time.Hour)
	out := make([]model.DirectSSHRevokeOutbox, 0, len(affected))
	for k := range affected {
		ob := model.DirectSSHRevokeOutbox{
			ID:             "sshr_" + randHex(8),
			HostID:         k.HostID,
			InstallationID: k.InstID,
			Scope:          model.SSHRevokeScopeSession,
			SessionRef:     sessionRef,
			Reason:         reason,
			Status:         model.SSHRevokeOutboxPending,
			CreatedAt:      now,
			ExpiresAt:      exp,
		}
		if err := insertSSHRevokeOutboxTx(tx, ob); err != nil {
			return nil, err
		}
		out = append(out, ob)
	}
	return out, nil
}

func (s *MetaStore) revokeAllDirectSSHTx(tx *sql.Tx, reason string, now time.Time, nowStr string) ([]model.DirectSSHRevokeOutbox, error) {
	affected := make(map[hostInstKey]struct{})
	rows, err := tx.Query(`
		SELECT host_id, installation_id FROM direct_ssh_connections WHERE status = ?
		UNION
		SELECT host_id, installation_id FROM direct_ssh_grants WHERE status = ?
		UNION
		SELECT id, active_install_id FROM hosts WHERE ssh_actual_mode IN ('b2_shared', 'b1_dedicated') AND active_install_id != ''`,
		model.SSHConnStatusActive, model.SSHGrantStatusPrepared,
	)
	if err != nil {
		return nil, fmt.Errorf("query affected ssh hosts for revoke all: %w", err)
	}
	for rows.Next() {
		var k hostInstKey
		if err := rows.Scan(&k.HostID, &k.InstID); err != nil {
			rows.Close()
			return nil, err
		}
		if k.HostID != "" {
			affected[k] = struct{}{}
		}
	}
	rows.Close()

	if _, err := tx.Exec(
		`UPDATE direct_ssh_grants SET status = ?, revoked_at = ?, revoke_reason = ? WHERE status = ?`,
		model.SSHGrantStatusRevoked, nowStr, reason, model.SSHGrantStatusPrepared,
	); err != nil {
		return nil, fmt.Errorf("revoke all grants: %w", err)
	}
	if _, err := tx.Exec(
		`UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE status = ?`,
		model.SSHConnStatusRevoked, nowStr, reason, model.SSHConnStatusActive,
	); err != nil {
		return nil, fmt.Errorf("revoke all connections: %w", err)
	}

	exp := now.Add(24 * time.Hour)
	out := make([]model.DirectSSHRevokeOutbox, 0, len(affected))
	for k := range affected {
		ob := model.DirectSSHRevokeOutbox{
			ID:             "sshr_" + randHex(8),
			HostID:         k.HostID,
			InstallationID: k.InstID,
			Scope:          model.SSHRevokeScopeAll,
			Reason:         reason,
			Status:         model.SSHRevokeOutboxPending,
			CreatedAt:      now,
			ExpiresAt:      exp,
		}
		if err := insertSSHRevokeOutboxTx(tx, ob); err != nil {
			return nil, err
		}
		out = append(out, ob)
	}
	return out, nil
}

func (s *MetaStore) revokeDirectSSHByHostTx(tx *sql.Tx, hostID, reason string, now time.Time, nowStr string) ([]model.DirectSSHRevokeOutbox, error) {
	var hasAny int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM direct_ssh_connections WHERE host_id = ? AND status = ?`, hostID, model.SSHConnStatusActive).Scan(&hasAny)
	var hasGrant int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM direct_ssh_grants WHERE host_id = ? AND status = ?`, hostID, model.SSHGrantStatusPrepared).Scan(&hasGrant)

	if _, err := tx.Exec(
		`UPDATE direct_ssh_grants SET status = ?, revoked_at = ?, revoke_reason = ? WHERE host_id = ? AND status = ?`,
		model.SSHGrantStatusRevoked, nowStr, reason, hostID, model.SSHGrantStatusPrepared,
	); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(
		`UPDATE direct_ssh_connections SET status = ?, closed_at = ?, close_reason = ? WHERE host_id = ? AND status = ?`,
		model.SSHConnStatusRevoked, nowStr, reason, hostID, model.SSHConnStatusActive,
	); err != nil {
		return nil, err
	}
	if hasAny == 0 && hasGrant == 0 {
		return nil, nil
	}
	ob := model.DirectSSHRevokeOutbox{
		ID:        "sshr_" + randHex(8),
		HostID:    hostID,
		Scope:     model.SSHRevokeScopeAll,
		Reason:    reason,
		Status:    model.SSHRevokeOutboxPending,
		CreatedAt: now,
		ExpiresAt: now.Add(24 * time.Hour),
	}
	if err := insertSSHRevokeOutboxTx(tx, ob); err != nil {
		return nil, err
	}
	return []model.DirectSSHRevokeOutbox{ob}, nil
}

func insertSSHRevokeOutboxTx(tx *sql.Tx, ob model.DirectSSHRevokeOutbox) error {
	_, err := tx.Exec(`INSERT INTO direct_ssh_revokes(
		id, host_id, installation_id, scope, connection_id, session_ref, reason,
		status, attempts, last_error, created_at, expires_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ob.ID, ob.HostID, ob.InstallationID, ob.Scope, ob.ConnectionID, ob.SessionRef, ob.Reason,
		ob.Status, ob.Attempts, ob.LastError,
		ob.CreatedAt.UTC().Format(time.RFC3339Nano), ob.ExpiresAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func scanSSHRevokeOutbox(rows *sql.Rows) (model.DirectSSHRevokeOutbox, error) {
	var ob model.DirectSSHRevokeOutbox
	var createdStr, expiresStr string
	var deliveredStr sql.NullString
	err := rows.Scan(
		&ob.ID, &ob.HostID, &ob.InstallationID, &ob.Scope, &ob.ConnectionID, &ob.SessionRef, &ob.Reason,
		&ob.Status, &ob.Attempts, &ob.LastError, &createdStr, &deliveredStr, &expiresStr,
	)
	if err != nil {
		return ob, err
	}
	ob.CreatedAt = parseTime(createdStr)
	ob.ExpiresAt = parseTime(expiresStr)
	if deliveredStr.Valid && deliveredStr.String != "" {
		t := parseTime(deliveredStr.String)
		ob.DeliveredAt = &t
	}
	return ob, nil
}
