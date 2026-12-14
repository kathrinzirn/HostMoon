package domain

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

var sshBase32Enc = base32.StdEncoding.WithPadding(base32.NoPadding)

func hasNonDefaultSSHConfig(in model.InboundConfig) bool {
	return in.SSHEnabled ||
		strings.TrimSpace(in.SSHListenAddr) != "" ||
		in.SSHListenPort != 0 ||
		len(in.SSHAllowedUsers) > 0 ||
		in.SSHMaxLeaseSec != 0 ||
		in.SSHRequirePasskey
}

func sshInboundFieldsEqual(a, b model.InboundConfig) bool {
	return a.SSHEnabled == b.SSHEnabled &&
		strings.TrimSpace(a.SSHListenAddr) == strings.TrimSpace(b.SSHListenAddr) &&
		a.SSHListenPort == b.SSHListenPort &&
		slices.Equal(a.SSHAllowedUsers, b.SSHAllowedUsers) &&
		a.SSHMaxLeaseSec == b.SSHMaxLeaseSec &&
		a.SSHRequirePasskey == b.SSHRequirePasskey
}

func inboundConfigEqual(a, b model.InboundConfig) bool {
	return a.Enabled == b.Enabled &&
		a.ListenAddr == b.ListenAddr &&
		a.ListenPort == b.ListenPort &&
		a.AdvertiseHost == b.AdvertiseHost &&
		a.AdvertisePort == b.AdvertisePort &&
		a.RelayCapable == b.RelayCapable &&
		sshInboundFieldsEqual(a, b)
}

func normalizeAndValidateInbound(kind model.HostKind, profile model.AgentProfile, mods model.ModulesConfig, in model.InboundConfig) (model.InboundConfig, error) {
	if in.Enabled && in.ListenPort > 0 && strings.TrimSpace(in.ListenAddr) == "" {
		in.ListenAddr = fmt.Sprintf(":%d", in.ListenPort)
	}
	if in.SSHListenPort < 0 || in.SSHListenPort > 65535 {
		return in, errors.New("ssh_listen_port must be 0 or 1..65535")
	}
	if rawSSHAddr := strings.TrimSpace(in.SSHListenAddr); rawSSHAddr != "" {
		if strings.ContainsAny(rawSSHAddr, " \t\r\n'\"`$;|&<>()\\") {
			return in, errors.New("invalid ssh_listen_addr")
		}
		if hostPart, portStr, err := net.SplitHostPort(rawSSHAddr); err == nil {
			p, perr := strconv.Atoi(portStr)
			if perr != nil || p < 1 || p > 65535 {
				return in, errors.New("ssh_listen_addr port must be 1..65535")
			}
			if hostPart != "" {
				ip, iperr := netip.ParseAddr(hostPart)
				if iperr != nil || ip.Zone() != "" {
					return in, fmt.Errorf("invalid ssh_listen_addr host: %q", hostPart)
				}
				in.SSHListenAddr = net.JoinHostPort(ip.Unmap().String(), strconv.Itoa(p))
			} else {
				in.SSHListenAddr = fmt.Sprintf("0.0.0.0:%d", p)
			}
			if in.SSHListenPort == 0 {
				in.SSHListenPort = p
			}
		} else {
			ip, iperr := netip.ParseAddr(strings.TrimPrefix(strings.TrimSuffix(rawSSHAddr, "]"), "["))
			if iperr != nil || ip.Zone() != "" {
				return in, fmt.Errorf("ssh_listen_addr must be valid IP or host:port: %q", rawSSHAddr)
			}
			if in.SSHListenPort <= 0 {
				return in, errors.New("ssh_listen_addr without port requires ssh_listen_port > 0")
			}
			in.SSHListenAddr = net.JoinHostPort(ip.Unmap().String(), strconv.Itoa(in.SSHListenPort))
		}
	}
	if in.SSHMaxLeaseSec < 0 || in.SSHMaxLeaseSec > model.MaxSSHLeaseSec {
		return in, fmt.Errorf("ssh_max_lease_sec must be 0 or <= %d", model.MaxSSHLeaseSec)
	}
	if in.SSHMaxLeaseSec > 0 && in.SSHMaxLeaseSec < model.MinSSHLeaseSec {
		in.SSHMaxLeaseSec = model.MinSSHLeaseSec
	}
	if len(in.SSHAllowedUsers) > 0 {
		clean := make([]string, 0, len(in.SSHAllowedUsers))
		seen := make(map[string]struct{}, len(in.SSHAllowedUsers))
		for _, raw := range in.SSHAllowedUsers {
			u := strings.TrimSpace(raw)
			if u == "" {
				continue
			}
			if !model.ValidSSHUsername(u) {
				return in, fmt.Errorf("invalid ssh allowed username: %q", u)
			}
			if _, ok := seen[u]; ok {
				continue
			}
			seen[u] = struct{}{}
			clean = append(clean, u)
		}
		in.SSHAllowedUsers = clean
	}
	if in.SSHEnabled {
		if kind == model.HostKindPassive || profile == model.ProfileMonitorOnly || !mods.Ops {
			return in, fmt.Errorf("%w: monitor-only, passive, or ops-disabled hosts cannot enable direct ssh", ErrForbidden)
		}
		if in.SSHListenPort == 0 && (!in.Enabled || (in.ListenPort <= 0 && strings.TrimSpace(in.ListenAddr) == "")) {
			return in, errors.New("enabling direct ssh in shared B2 mode requires inbound listener enabled with a valid port")
		}
	}
	return in, nil
}

// ResolveDirectSSHTargetUser 计算目标主机的实际 SSH 登录账户（遵循单机白名单 -> 全局默认 root）。
func (s *Service) ResolveDirectSSHTargetUser(h *model.Host, requested string) (string, error) {
	cfg, err := s.Meta.GetDirectSSHSettings()
	if err != nil {
		return "", err
	}
	allowed := h.Inbound.SSHAllowedUsers
	if len(allowed) == 0 {
		defUser := strings.TrimSpace(cfg.DefaultSSHTargetUser)
		if defUser == "" {
			defUser = model.DefaultSSHTargetUser
		}
		allowed = []string{defUser}
	}
	req := strings.TrimSpace(requested)
	if req == "" {
		return allowed[0], nil
	}
	if !model.ValidSSHUsername(req) {
		return "", fmt.Errorf("invalid target_user: %q", req)
	}
	if !slices.Contains(allowed, req) {
		return "", fmt.Errorf("%w: target_user %q is not allowed on host %s", ErrForbidden, req, h.ID)
	}
	return req, nil
}

// DirectSSHGrantOptions 描述签发直连 SSH Grant 时的可选连接偏好。
type DirectSSHGrantOptions struct {
	PreferredFamily string
	PreferredIP     string
}

// IssueDirectSSHGrantWithOptions 支持按前端所选 IPv4/IPv6 偏好对候选地址置顶排序后签发直连 SSH Grant。
func (s *Service) IssueDirectSSHGrantWithOptions(ctx context.Context, caller Caller, hostID, requestedUser string, opts DirectSSHGrantOptions) (*model.DirectSSHGrantResponse, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return nil, err
	}
	sessHash := caller.SessionHash
	sessExp := caller.SessionExpiresAt
	// hm:if mcp
	if caller.Via == "mcp" && sessHash == "" {
		var err error
		sessHash, sessExp, err = s.mcpGrantSession(caller)
		if err != nil {
			return nil, err
		}
	}
	// hm:end
	if err := model.SafeHostID(hostID); err != nil {
		return nil, err
	}
	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, err
	}
	if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired {
		return nil, fmt.Errorf("%w: host %s is not an active agent", ErrForbidden, h.ID)
	}
	if h.Profile == model.ProfileMonitorOnly || !h.Modules.Ops {
		return nil, fmt.Errorf("%w: direct ssh is forbidden on monitor-only or ops-disabled host", ErrForbidden)
	}
	if h.PolicyAllowOps != nil && !*h.PolicyAllowOps {
		return nil, fmt.Errorf("%w: local agent policy forbids ops/ssh on host %s", ErrForbidden, h.ID)
	}
	if h.PolicyAllowInbound != nil && !*h.PolicyAllowInbound {
		return nil, fmt.Errorf("%w: local agent policy forbids inbound on host %s; migrate policy first", ErrForbidden, h.ID)
	}
	if !h.Inbound.SSHEnabled {
		return nil, errors.New("direct ssh is not enabled on this host")
	}
	if s.GW == nil || !s.GW.IsOnline(h.ID) {
		return nil, errors.New("agent is offline")
	}
	instID, ok := s.GW.ActiveInstallationID(h.ID)
	if !ok || instID == "" {
		return nil, errors.New("agent active installation unavailable")
	}

	targetUser, err := s.ResolveDirectSSHTargetUser(h, requestedUser)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	exp := now.Add(model.DefaultSSHGrantTTLSec * time.Second)
	if !sessExp.IsZero() {
		if sessExp.Sub(now) < 5*time.Second {
			return nil, fmt.Errorf("%w: session or token about to expire, please re-authenticate", ErrForbidden)
		}
		if sessExp.Before(exp) {
			exp = sessExp
		}
	}

	// 20 字节 (160-bit) 随机熵 -> 32 字符小写无填充 base32
	var rawTok [20]byte
	if _, err := rand.Read(rawTok[:]); err != nil {
		return nil, err
	}
	token := strings.ToLower(sshBase32Enc.EncodeToString(rawTok[:]))
	username := model.SSHGrantUserPrefix + token
	tokenSHA256 := model.HashSSHGrantToken(token)
	sessionRef := model.DeriveSSHSessionRef(sessHash)

	mode := model.SSHModeB2Shared
	if h.Inbound.SSHListenPort > 0 {
		mode = model.SSHModeB1Dedicated
	}
	leaseSec := model.ClampSSHLeaseSec(h.Inbound.SSHMaxLeaseSec)

	grant := &model.DirectSSHGrant{
		TokenSHA256:    tokenSHA256,
		HostID:         h.ID,
		HostName:       h.Name,
		InstallationID: instID,
		SessionHash:    sessHash,
		SessionRef:     sessionRef,
		Actor:          caller.Actor,
		TargetUser:     targetUser,
		Mode:           mode,
		MaxLeaseSec:    leaseSec,
		Status:         model.SSHGrantStatusPrepared,
		CreatedAt:      now,
		ExpiresAt:      exp,
	}
	if err := s.Meta.CreateDirectSSHGrant(grant); err != nil {
		return nil, err
	}

	prepCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	prepResp, err := s.GW.SendSSHPrepareGrant(prepCtx, h.ID, protocol.SSHPrepareGrantMsg{
		GrantID:     grant.ID,
		TokenSHA256: tokenSHA256,
		SessionRef:  sessionRef,
		TargetUser:  targetUser,
		ExpiresAt:   exp.Unix(),
		MaxLeaseSec: leaseSec,
		HostID:      h.ID,
		InstID:      instID,
		DisplayName: h.Name,
	})
	if err != nil {
		_ = s.Meta.RevokeDirectSSHGrant(grant.ID, "prepare_rpc_error")
		return nil, err
	}
	if !prepResp.OK {
		reason := strings.TrimSpace(prepResp.Error)
		if reason == "" {
			reason = "agent rejected ssh grant preparation"
		}
		_ = s.Meta.RevokeDirectSSHGrant(grant.ID, "agent_rejected")
		return nil, errors.New(reason)
	}

	// 强制要求有效的 Ed25519 主机公钥用于零预配防 MITM pin
	pubKey := prepResp.SSHHostPubKey
	pubFP := prepResp.SSHHostKeyFP
	if pubKey == "" {
		pubKey = h.SSHHostPubKey
		pubFP = h.SSHHostKeyFP
	}
	blob, fp, perr := model.NormalizeSSHEd25519PubKey(pubKey)
	if perr != nil {
		_ = s.Meta.RevokeDirectSSHGrant(grant.ID, "missing_host_pubkey")
		return nil, fmt.Errorf("agent ssh host public key unavailable: %w", perr)
	}
	if pubFP == "" {
		pubFP = fp
	}
	if prepResp.Mode != "" {
		mode = prepResp.Mode
	}

	candidates, defaultPort := s.buildDirectSSHCandidates(h, mode, prepResp.ListenPort)
	if len(candidates) == 0 || defaultPort <= 0 || defaultPort > 65535 {
		_ = s.Meta.RevokeDirectSSHGrant(grant.ID, "no_reachable_address")
		return nil, errors.New("no reachable direct ssh address or port available for this host")
	}
	candidates = prioritizeDirectSSHCandidates(candidates, opts.PreferredFamily, opts.PreferredIP)

	// 严禁在审计日志中输出明文 token 或 username
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "ssh.grant.issue", h.ID,
		fmt.Sprintf("grant=%s user=%s mode=%s addr=%s:%d lease=%ds", grant.ID, targetUser, mode, candidates[0].Addr, candidates[0].Port, leaseSec), "ok")

	return &model.DirectSSHGrantResponse{
		GrantID:    grant.ID,
		Token:      token,
		Username:   username,
		HostID:     h.ID,
		HostName:   h.Name,
		Addr:       candidates[0].Addr,
		Candidates: candidates,
		Port:       candidates[0].Port,
		HostPubKey: blob,
		HostKeyFP:  pubFP,
		TargetUser: targetUser,
		Mode:       mode,
		ExpiresAt:  exp,
		LeaseSec:   leaseSec,
	}, nil
}

// GetDirectSSHGrant 查询单次 Grant 状态（Web 会话仅限本会话签发；全局 admin_full MCP 可查询任意 Grant）。
func (s *Service) GetDirectSSHGrant(caller Caller, grantID string) (*model.DirectSSHGrant, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return nil, err
	}
	if !model.ValidID(grantID) {
		return nil, model.ErrInvalidID
	}
	g, err := s.Meta.GetDirectSSHGrant(grantID)
	if err != nil {
		return nil, err
	}
	if caller.Via != "mcp" && g.SessionHash != caller.SessionHash {
		return nil, fmt.Errorf("%w: grant belongs to another web session", ErrForbidden)
	}
	if g.Status == model.SSHGrantStatusConsumed && g.ConnectionID != "" {
		if conn, cerr := s.Meta.GetDirectSSHConnection(g.ConnectionID); cerr == nil && conn != nil {
			status := conn.Status
			closedAt := conn.ClosedAt
			now := time.Now().UTC()
			if status == model.SSHConnStatusActive &&
				(now.After(conn.SessionExpiresAt) || now.After(conn.LeaseUntil.Add(15*time.Second))) {
				status = model.SSHConnStatusClosed
				closedAt = &now
			}
			g.ConnectionStatus = status
			g.ClosedAt = closedAt
		}
	}
	return g, nil
}

// ListDirectSSHConnections 列出当前活跃的直连 SSH 会话（真实 Web Session 或全局 admin_full MCP 可见）。
func (s *Service) ListDirectSSHConnections(caller Caller, hostID string) ([]model.DirectSSHConnection, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return nil, err
	}
	if hostID != "" {
		if err := model.SafeHostID(hostID); err != nil {
			return nil, err
		}
	}
	return s.Meta.ListActiveDirectSSHConnections(hostID)
}

// RevokeDirectSSHConnection 按 connection_id 精准强踢并同步向在线 Agent 索取分离回执（离线则由 Outbox 重连补推）。
func (s *Service) RevokeDirectSSHConnection(ctx context.Context, caller Caller, connectionID, reason string) (*model.DirectSSHRevokeStatus, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return nil, err
	}
	if !model.ValidID(connectionID) {
		return nil, model.ErrInvalidID
	}
	if strings.TrimSpace(reason) == "" {
		reason = "admin_revoked"
	}
	conn, ob, err := s.Meta.RevokeDirectSSHConnection(connectionID, reason)
	if err != nil {
		return nil, err
	}
	st := &model.DirectSSHRevokeStatus{
		ConnectionID: conn.ID,
		Revoked:      true,
	}
	if s.GW == nil {
		st.Offline = true
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "ssh.session.revoke", conn.HostID,
			fmt.Sprintf("conn=%s offline=true", conn.ID), "ok")
		return st, nil
	}
	revCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ack, offline, serr := s.GW.SendSSHRevoke(revCtx, conn.HostID, protocol.SSHRevokeMsg{
		RevokeID:         ob.ID,
		Scope:            model.SSHRevokeScopeConnection,
		ConnectionID:     conn.ID,
		SessionRef:       conn.SessionRef,
		Reason:           ob.Reason,
		IssuedBeforeUnix: ob.CreatedAt.Unix(),
	})
	if offline {
		st.Offline = true
		_ = s.Meta.RecordSSHRevokeAttempt(ob.ID, "agent offline")
	} else if serr != nil {
		st.Error = serr.Error()
		_ = s.Meta.RecordSSHRevokeAttempt(ob.ID, serr.Error())
	} else {
		st.IOClosed = ack.IOClosed
		st.ProcsReaped = ack.ProcsReaped
		st.RemainingConns = ack.RemainingConns
		if !ack.OK {
			errMsg := strings.TrimSpace(ack.Error)
			if errMsg == "" {
				errMsg = "agent returned ok=false on ssh revoke ack"
			}
			st.Error = errMsg
			_ = s.Meta.RecordSSHRevokeAttempt(ob.ID, errMsg)
		} else {
			_ = s.Meta.MarkSSHRevokeDelivered(ob.ID)
		}
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "ssh.session.revoke", conn.HostID,
		fmt.Sprintf("conn=%s io_closed=%v procs_reaped=%v offline=%v err=%s", conn.ID, st.IOClosed, st.ProcsReaped, st.Offline, st.Error), "ok")
	// hm:if webssh
	s.CloseWebSSHSessionsByGrantID(conn.GrantID, reason)
	// hm:end
	return st, nil
}

// MigrateHostSSHPolicy 落实 Opus P1-c：仅针对 Ops=true 且 AllowInbound=false（或 legacy 策略）的节点，
// 经既有 Ops 执行通道在本机无损调用 `hostmoon-agent policy enable-inbound --listen <addr:port>`。
// 对 monitor-only 或本机 Ops 关闭的节点 100% 绝对禁止！
func (s *Service) MigrateHostSSHPolicy(ctx context.Context, caller Caller, hostID, listenAddr string) (*model.DirectSSHMigratePolicyResponse, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return nil, err
	}
	if err := model.SafeHostID(hostID); err != nil {
		return nil, err
	}
	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, err
	}
	if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired {
		return nil, fmt.Errorf("%w: host %s is not an active agent", ErrForbidden, h.ID)
	}
	if h.Profile == model.ProfileMonitorOnly || !h.Modules.Ops || (h.PolicyAllowOps != nil && !*h.PolicyAllowOps) {
		return nil, fmt.Errorf("%w: policy migration is strictly forbidden on monitor-only or ops-disabled host", ErrForbidden)
	}
	cleanListen, err := validatePolicyListenAddr(listenAddr)
	if err != nil {
		return nil, err
	}
	if s.GW == nil || !s.GW.IsOnline(h.ID) {
		return nil, errors.New("agent is offline")
	}

	script := fmt.Sprintf(`set -eu
BIN=$(command -v hostmoon-agent 2>/dev/null || echo /usr/local/bin/hostmoon-agent)
if [ -x /usr/local/bin/hostmoon-agent ]; then BIN=/usr/local/bin/hostmoon-agent; fi
"$BIN" policy enable-inbound --listen %s
`, ShellQuote(cleanListen))

	execCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var outBuf strings.Builder
	res, err := s.GW.ExecOnHost(execCtx, h.ID, protocol.ExecReqMsg{
		RunID:       fmt.Sprintf("sshmig_%s_%d", h.ID, time.Now().UTC().UnixNano()),
		AttemptID:   1,
		Kind:        model.StepShell,
		Script:      script,
		TimeoutSec:  20,
		MaxOutBytes: 16 * 1024,
	}, func(_, data string) {
		if outBuf.Len() < 8*1024 {
			outBuf.WriteString(data)
		}
	})
	if err != nil {
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "ssh.policy.migrate", h.ID, "listen="+cleanListen+" err="+err.Error(), "failed")
		return nil, err
	}
	if res.ExitCode != 0 {
		errMsg := strings.TrimSpace(res.Error)
		if errMsg == "" {
			errMsg = fmt.Sprintf("policy enable-inbound exited with code %d: %s", res.ExitCode, strings.TrimSpace(outBuf.String()))
		}
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "ssh.policy.migrate", h.ID, "listen="+cleanListen+" err="+errMsg, "failed")
		return &model.DirectSSHMigratePolicyResponse{
			OK:         false,
			HostID:     h.ID,
			ListenAddr: cleanListen,
			Output:     strings.TrimSpace(outBuf.String()),
			Error:      errMsg,
		}, nil
	}

	// 策略迁移成功后，异步推送配置触发 Agent 重读并回传最新的 policy_allow_inbound / policy_source 状态
	go func(id string) { _ = s.GW.PushDesiredConfig(id) }(h.ID)
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "ssh.policy.migrate", h.ID, "listen="+cleanListen, "ok")
	return &model.DirectSSHMigratePolicyResponse{
		OK:         true,
		HostID:     h.ID,
		ListenAddr: cleanListen,
		Output:     strings.TrimSpace(outBuf.String()),
	}, nil
}

// BatchEnableDirectSSH 批量为符合本机安全边界（PolicyAllowOps=true && PolicyAllowInbound=true && PolicySource=file）
// 的节点开启入站监听（如未开）并启用 B2 直连 SSH，绝不联动开启 RelayCapable。
func (s *Service) BatchEnableDirectSSH(caller Caller, hostIDs []string, defaultListenPort int, openInboundIfNeeded bool) (*model.DirectSSHBatchEnableResponse, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return nil, err
	}
	if defaultListenPort <= 0 {
		defaultListenPort = 18445
	}
	if defaultListenPort > 65535 {
		return nil, errors.New("default_listen_port must be 1..65535")
	}

	var targets []model.Host
	if len(hostIDs) > 0 {
		for _, id := range hostIDs {
			if err := model.SafeHostID(id); err != nil {
				return nil, err
			}
			h, err := s.Meta.GetHost(id)
			if err != nil {
				if errors.Is(err, storage.ErrNotFound) {
					continue
				}
				return nil, err
			}
			targets = append(targets, *h)
		}
	} else {
		all, err := s.Meta.ListHosts()
		if err != nil {
			return nil, err
		}
		targets = all
	}

	resp := &model.DirectSSHBatchEnableResponse{
		Results: make([]model.DirectSSHBatchEnableItem, 0, len(targets)),
	}
	anyChanged := false

	for _, h := range targets {
		if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired {
			continue
		}
		resp.Total++
		item := model.DirectSSHBatchEnableItem{
			HostID:   h.ID,
			HostName: h.Name,
		}
		if h.Profile == model.ProfileMonitorOnly || !h.Modules.Ops {
			item.Status = "skipped"
			item.Reason = "monitor_only_or_ops_disabled"
			resp.Skipped++
			resp.Results = append(resp.Results, item)
			continue
		}
		if h.PolicyAllowOps == nil || h.PolicyAllowInbound == nil {
			item.Status = "skipped"
			item.Reason = "agent_policy_not_reported_upgrade_required"
			resp.Skipped++
			resp.Results = append(resp.Results, item)
			continue
		}
		if !*h.PolicyAllowOps {
			item.Status = "skipped"
			item.Reason = "local_policy_ops_disabled"
			resp.Skipped++
			resp.Results = append(resp.Results, item)
			continue
		}
		if !*h.PolicyAllowInbound || h.PolicySource == model.PolicySourceLegacy {
			item.Status = "skipped"
			item.Reason = "local_policy_inbound_disabled_or_legacy_migrate_required"
			resp.Skipped++
			resp.Results = append(resp.Results, item)
			continue
		}
		if h.Inbound.SSHEnabled && (h.Inbound.Enabled || h.Inbound.SSHListenPort > 0) {
			item.Status = "already_enabled"
			item.ListenAddr = h.Inbound.ListenAddr
			item.SSHMode = model.SSHModeB2Shared
			if h.Inbound.SSHListenPort > 0 {
				item.SSHMode = model.SSHModeB1Dedicated
			}
			resp.Skipped++
			resp.Results = append(resp.Results, item)
			continue
		}

		updatedInbound := h.Inbound
		if !updatedInbound.Enabled {
			if !openInboundIfNeeded {
				item.Status = "skipped"
				item.Reason = "inbound_disabled"
				resp.Skipped++
				resp.Results = append(resp.Results, item)
				continue
			}
			updatedInbound.Enabled = true
			if updatedInbound.ListenPort <= 0 {
				updatedInbound.ListenPort = defaultListenPort
			}
			if strings.TrimSpace(updatedInbound.ListenAddr) == "" {
				updatedInbound.ListenAddr = fmt.Sprintf("0.0.0.0:%d", updatedInbound.ListenPort)
			}
			// 绝不联动开启 RelayCapable，保留原值！
			item.InboundOpened = true
		} else if updatedInbound.ListenPort <= 0 && strings.TrimSpace(updatedInbound.ListenAddr) == "" {
			updatedInbound.ListenPort = defaultListenPort
			updatedInbound.ListenAddr = fmt.Sprintf("0.0.0.0:%d", updatedInbound.ListenPort)
		}
		updatedInbound.SSHEnabled = true

		h.Inbound = updatedInbound
		h.DesiredConfigV++
		if err := s.Meta.SaveHost(&h); err != nil {
			item.Status = "failed"
			item.Reason = err.Error()
			resp.Failed++
			resp.Results = append(resp.Results, item)
			continue
		}
		anyChanged = true
		item.Status = "enabled"
		item.ListenAddr = h.Inbound.ListenAddr
		item.SSHMode = model.SSHModeB2Shared
		if h.Inbound.SSHListenPort > 0 {
			item.SSHMode = model.SSHModeB1Dedicated
		}
		resp.Enabled++
		resp.Results = append(resp.Results, item)
		if s.GW != nil {
			s.GW.InvalidateHostDigest(h.ID)
			go func(id string) { _ = s.GW.PushDesiredConfig(id) }(h.ID)
		}
	}

	if anyChanged {
		s.InvalidatePublicProjectionOnly()
		s.invalidateFleetOverviewCache()
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "ssh.batch_enable", "fleet",
			fmt.Sprintf("total=%d enabled=%d skipped=%d failed=%d", resp.Total, resp.Enabled, resp.Skipped, resp.Failed), "ok")
	}
	return resp, nil
}

// GetDirectSSHSettings 读取全局直连 SSH 配置（真实 Web Session 或全局 admin_full MCP）。
func (s *Service) GetDirectSSHSettings(caller Caller) (model.DirectSSHSettings, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return model.DirectSSHSettings{}, err
	}
	return s.Meta.GetDirectSSHSettings()
}

// UpdateDirectSSHSettings 更新全局默认 SSH 目标账户与终端唤起策略（真实 Web Session 或全局 admin_full MCP）。
func (s *Service) UpdateDirectSSHSettings(caller Caller, cfg model.DirectSSHSettings) (model.DirectSSHSettings, error) {
	if err := RequireDirectSSHAuthorized(caller); err != nil {
		return model.DirectSSHSettings{}, err
	}
	prev, _ := s.Meta.GetDirectSSHSettings()
	if err := s.Meta.SaveDirectSSHSettings(cfg); err != nil {
		return model.DirectSSHSettings{}, err
	}
	saved, err := s.Meta.GetDirectSSHSettings()
	if err != nil {
		return model.DirectSSHSettings{}, err
	}
	detail := fmt.Sprintf("default_ssh_user=%s launch_native_terminal=%t", saved.DefaultSSHTargetUser, saved.ShouldLaunchNativeTerminal())
	// hm:if webssh
	detail += fmt.Sprintf(" web_ssh_enabled=%t", saved.ShouldEnableWebSSH())
	// hm:end
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "settings.direct_ssh.update", "platform", detail, "ok")
	// hm:if webssh
	if prev.ShouldEnableWebSSH() && !saved.ShouldEnableWebSSH() {
		s.CloseAllWebSSHSessions(true, "web_ssh_disabled")
	}
	// hm:end
	if prev.DefaultSSHTargetUser != saved.DefaultSSHTargetUser {
		_ = s.Meta.RevokeDirectSSHDefaultUserChanged(saved.DefaultSSHTargetUser, "default_ssh_user_changed")
		if s.GW != nil {
			go s.GW.BroadcastConfigRefresh()
		}
	}
	return saved, nil
}

func validatePolicyListenAddr(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 128 || strings.ContainsAny(s, " \t\r\n'\"`$;|&<>()\\") {
		return "", errors.New("invalid listen_addr")
	}
	host, portStr, err := net.SplitHostPort(s)
	if err != nil {
		return "", fmt.Errorf("listen_addr must be host:port: %w", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", errors.New("listen_addr port must be 1..65535")
	}
	if host != "" {
		ip, err := netip.ParseAddr(host)
		if err != nil || ip.Zone() != "" {
			return "", fmt.Errorf("listen_addr host must be empty or a valid IP: %q", host)
		}
		return net.JoinHostPort(ip.Unmap().String(), strconv.Itoa(port)), nil
	}
	return fmt.Sprintf("0.0.0.0:%d", port), nil
}

func (s *Service) buildDirectSSHCandidates(h *model.Host, mode string, reportedPort int) ([]model.DirectSSHAddressCandidate, int) {
	port := reportedPort
	if mode == model.SSHModeB1Dedicated {
		if port <= 0 {
			port = h.Inbound.SSHListenPort
		}
	} else {
		// B2 复用入站端口：优先 NAT 宣告端口，其次 Agent 实报监听端口，其次配置 ListenPort
		if h.Inbound.AdvertisePort > 0 {
			port = h.Inbound.AdvertisePort
		} else if port <= 0 {
			port = h.Inbound.ListenPort
		}
	}
	if port <= 0 && h.SSHListening != "" {
		if _, pstr, err := net.SplitHostPort(h.SSHListening); err == nil {
			if p, err := strconv.Atoi(pstr); err == nil && p > 0 && p <= 65535 {
				port = p
			}
		}
	}
	if port <= 0 || port > 65535 {
		return nil, 0
	}

	var out []model.DirectSSHAddressCandidate
	seen := make(map[string]struct{})
	add := func(raw, label string, p int) {
		raw = strings.TrimSpace(raw)
		if raw == "" || p <= 0 || p > 65535 {
			return
		}
		if hostPart, _, err := net.SplitHostPort(raw); err == nil && hostPart != "" {
			raw = hostPart
		}
		raw = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
		norm, fam, ok := model.NormalizeSSHAddr(raw)
		if !ok {
			return
		}
		key := norm + "|" + strconv.Itoa(p)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, model.DirectSSHAddressCandidate{
			Addr:   norm,
			Port:   p,
			Label:  label,
			Family: fam,
		})
	}

	// 内网/Tailnet 端口优先用实际监听端口（跳过 NAT 外网映射端口差异）
	localPort := reportedPort
	if localPort <= 0 {
		if mode == model.SSHModeB1Dedicated {
			localPort = h.Inbound.SSHListenPort
		} else {
			localPort = h.Inbound.ListenPort
		}
	}
	if localPort <= 0 {
		localPort = port
	}

	// 1. B1 显式独立绑定地址（若为非通配单播 IP）优先前置；其次显式宣告地址与主机主地址
	if mode == model.SSHModeB1Dedicated && strings.TrimSpace(h.Inbound.SSHListenAddr) != "" {
		add(h.Inbound.SSHListenAddr, "ssh_listen", port)
	}
	add(h.Inbound.AdvertiseHost, "advertise", port)
	add(h.Address, "address", port)

	// 2. 网卡公网 IPv4 / IPv6 与经域名/控制面解析的公网 IPv4 / IPv6（覆盖 Oracle/Alibaba 等 1:1 外部 NAT 节点）
	for _, raw := range h.Capabilities.IPv4Addrs {
		if ip, ok := parseAddrClean(raw); ok && isPublicIPv4(ip) {
			add(ip.String(), "public_v4", port)
		}
	}
	for _, raw := range h.Capabilities.IPv6Addrs {
		if ip, ok := parseAddrClean(raw); ok && isPublicIPv6(ip) {
			add(ip.String(), "public_v6", port)
		}
	}
	if pubIPs := s.resolveFleetPublicIPs([]model.Host{*h})[h.ID]; pubIPs[0] != "" || pubIPs[1] != "" {
		if pubIPs[0] != "" {
			add(pubIPs[0], "public_v4", port)
		}
		if pubIPs[1] != "" {
			add(pubIPs[1], "public_v6", port)
		}
	}

	// 3. Tailscale 与私网 LAN 地址（供内网/Tailnet 直连切换）
	for _, raw := range h.Capabilities.TailscaleIPs {
		if ip, ok := parseAddrClean(raw); ok && !ip.IsLoopback() && !ip.IsUnspecified() {
			add(ip.String(), "tailscale", localPort)
		}
	}
	for _, raw := range h.Capabilities.IPv4Addrs {
		if ip, ok := parseAddrClean(raw); ok && ip.IsPrivate() && !ip.IsLoopback() {
			add(ip.String(), "lan_v4", localPort)
		}
	}
	for _, raw := range h.Capabilities.IPv6Addrs {
		if ip, ok := parseAddrClean(raw); ok && ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			add(ip.String(), "lan_v6", localPort)
		}
	}

	// 4. 在线 mTLS 源公网 IP（NAT 端口映射兜底）
	if s.GW != nil {
		if rip := s.GW.RemoteIP(h.ID); rip != "" {
			if ip, ok := parseAddrClean(rip); ok {
				if isPublicIPv4(ip) {
					add(ip.String(), "public_v4", port)
				} else if isPublicIPv6(ip) {
					add(ip.String(), "public_v6", port)
				}
			}
		}
	}

	return out, port
}

func sshCandidateFamilyPriority(label string) int {
	switch label {
	case "public_v4", "public_v6", "ssh_listen", "advertise", "address":
		return 0
	case "tailscale":
		return 1
	default:
		return 2
	}
}

// prioritizeDirectSSHCandidates 按请求的 IPv4/IPv6 协议栈及精确 IP 将最匹配候选置顶为 candidates[0]。
func prioritizeDirectSSHCandidates(candidates []model.DirectSSHAddressCandidate, preferredFamily, preferredIP string) []model.DirectSSHAddressCandidate {
	if len(candidates) <= 1 {
		return candidates
	}
	fam := strings.ToLower(strings.TrimSpace(preferredFamily))
	switch fam {
	case "v4":
		fam = "ipv4"
	case "v6":
		fam = "ipv6"
	case "ipv4", "ipv6":
	default:
		return candidates
	}

	bestIdx := -1
	if rawIP := strings.TrimSpace(preferredIP); rawIP != "" {
		if normIP, normFam, ok := model.NormalizeSSHAddr(rawIP); ok && normFam == fam {
			for i, c := range candidates {
				if c.Family == fam && c.Addr == normIP {
					bestIdx = i
					break
				}
			}
		}
	}
	if bestIdx < 0 {
		bestPrio := 99
		for i, c := range candidates {
			if c.Family != fam {
				continue
			}
			p := sshCandidateFamilyPriority(c.Label)
			if p < bestPrio {
				bestPrio = p
				bestIdx = i
			}
		}
	}
	if bestIdx <= 0 {
		return candidates
	}
	out := make([]model.DirectSSHAddressCandidate, 0, len(candidates))
	out = append(out, candidates[bestIdx])
	out = append(out, candidates[:bestIdx]...)
	out = append(out, candidates[bestIdx+1:]...)
	return out
}
