package agentgw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

// ActiveInstallationID 返回当前在线控制会话的权威安装实例 ID。
func (g *Gateway) ActiveInstallationID(hostID string) (string, bool) {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return "", false
	}
	return as.InstallationID, true
}

// recordHostSSHState 持久化 Agent 在 Hello / ReportedConfig 中上报的直连 SSH 运行态与本机策略状态，
// 并对 Ed25519 主机公钥实施同实例防篡改校验。
func (g *Gateway) recordHostSSHState(
	hostID, installationID, remoteIP string,
	rawPubKey, sshListening, sshMode, sshErr string,
	allowInbound, allowOps *bool,
	policySource string,
) {
	if strings.TrimSpace(rawPubKey) != "" {
		_, _, changed, err := g.meta.VerifyOrPinHostSSHPubKey(hostID, installationID, rawPubKey)
		if changed {
			log.Printf("[agentgw] ALERT: host=%s inst=%s ssh host key changed unexpectedly", hostID, installationID)
			g.meta.WriteAudit("agent:"+hostID, remoteIP, "ssh.host_key_mismatch", hostID,
				"inst="+installationID+" unexpected ssh ed25519 host key change rejected", "alert")
		} else if err != nil && !errors.Is(err, storage.ErrNotFound) {
			log.Printf("[agentgw] WARN: host=%s invalid ssh host pubkey: %v", hostID, err)
		}
	}

	var u storage.HostRuntimeUpdate
	hasUpdate := false
	if sshMode != "" || sshListening != "" || sshErr != "" {
		m := sshMode
		l := sshListening
		e := sshErr
		u.SSHActualMode = &m
		u.SSHListening = &l
		u.SSHError = &e
		hasUpdate = true
	}
	if allowInbound != nil {
		v := *allowInbound
		u.PolicyAllowInbound = &v
		hasUpdate = true
	}
	if allowOps != nil {
		v := *allowOps
		u.PolicyAllowOps = &v
		hasUpdate = true
	}
	if policySource != "" {
		ps := policySource
		u.PolicySource = &ps
		hasUpdate = true
	}
	if hasUpdate {
		_ = g.meta.UpdateHostRuntimeFields(hostID, u)
	}
}

// SendSSHPrepareGrant 向目标在线节点预登记一次性 Grant 摘要，并校验返回的 Ed25519 HostKey 未在同一实例内被篡改。
func (g *Gateway) SendSSHPrepareGrant(ctx context.Context, hostID string, req protocol.SSHPrepareGrantMsg) (protocol.SSHPrepareGrantRespMsg, error) {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return protocol.SSHPrepareGrantRespMsg{}, errors.New("agent offline")
	}
	if req.InstID != "" && as.InstallationID != req.InstID {
		return protocol.SSHPrepareGrantRespMsg{}, errors.New("agent installation mismatch")
	}
	stream, err := as.Session.Open()
	if err != nil {
		return protocol.SSHPrepareGrantRespMsg{}, err
	}
	defer stream.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(dl)
	} else {
		_ = stream.SetDeadline(time.Now().Add(8 * time.Second))
	}
	if err := protocol.WriteJSONFrame(stream, protocol.MsgSSHPrepareGrant, req); err != nil {
		return protocol.SSHPrepareGrantRespMsg{}, err
	}
	typ, payload, err := protocol.ReadFrame(stream)
	if err != nil {
		return protocol.SSHPrepareGrantRespMsg{}, err
	}
	if typ != protocol.MsgSSHPrepareGrantResp {
		return protocol.SSHPrepareGrantRespMsg{}, fmt.Errorf("unexpected ssh prepare grant response frame: %d", typ)
	}
	var resp protocol.SSHPrepareGrantRespMsg
	if err := json.Unmarshal(payload, &resp); err != nil {
		return protocol.SSHPrepareGrantRespMsg{}, err
	}
	if resp.OK && strings.TrimSpace(resp.SSHHostPubKey) != "" {
		blob, fp, changed, perr := g.meta.VerifyOrPinHostSSHPubKey(as.HostID, as.InstallationID, resp.SSHHostPubKey)
		if changed {
			g.meta.WriteAudit("agent:"+as.HostID, as.RemoteIP, "ssh.host_key_mismatch", as.HostID,
				"inst="+as.InstallationID+" prepare_grant rejected due to unexpected ssh host key change", "alert")
			return protocol.SSHPrepareGrantRespMsg{}, storage.ErrSSHHostKeyChanged
		}
		if perr != nil {
			return protocol.SSHPrepareGrantRespMsg{}, perr
		}
		resp.SSHHostPubKey = blob
		resp.SSHHostKeyFP = fp
	}
	return resp, nil
}

// SendSSHRevoke 向目标在线节点下发直连 SSH 强踢指令并返回分离回执；若节点离线返回 offline=true。
func (g *Gateway) SendSSHRevoke(ctx context.Context, hostID string, req protocol.SSHRevokeMsg) (ack protocol.SSHRevokeAckMsg, offline bool, err error) {
	g.mu.RLock()
	as, ok := g.sessions[hostID]
	g.mu.RUnlock()
	if !ok || as == nil || as.Session.IsClosed() {
		return protocol.SSHRevokeAckMsg{}, true, nil
	}
	stream, err := as.Session.Open()
	if err != nil {
		return protocol.SSHRevokeAckMsg{}, false, err
	}
	defer stream.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(dl)
	} else {
		_ = stream.SetDeadline(time.Now().Add(5 * time.Second))
	}
	if err := protocol.WriteJSONFrame(stream, protocol.MsgSSHRevoke, req); err != nil {
		return protocol.SSHRevokeAckMsg{}, false, err
	}
	typ, payload, err := protocol.ReadFrame(stream)
	if err != nil {
		return protocol.SSHRevokeAckMsg{}, false, err
	}
	if typ != protocol.MsgSSHRevokeAck {
		return protocol.SSHRevokeAckMsg{}, false, fmt.Errorf("unexpected ssh revoke ack frame: %d", typ)
	}
	if err := json.Unmarshal(payload, &ack); err != nil {
		return protocol.SSHRevokeAckMsg{}, false, err
	}
	return ack, false, nil
}

// DispatchSSHRevokes 异步推送新入队的 Outbox 撤销事件（绑定至 MetaStore.SetOnSSHRevokeQueued）。
func (g *Gateway) DispatchSSHRevokes(items []model.DirectSSHRevokeOutbox) {
	if g == nil || len(items) == 0 {
		return
	}
	for _, item := range items {
		ob := item
		go g.deliverSSHRevokeOutbox(ob)
	}
}

// FlushPendingSSHRevokes 在节点重连上线时自动补推所有尚未送达且未过期的 Outbox 撤销事件。
func (g *Gateway) FlushPendingSSHRevokes(hostID, installationID string) {
	if g == nil || g.meta == nil || hostID == "" {
		return
	}
	items, err := g.meta.ListPendingSSHRevokesForHost(hostID, installationID)
	if err != nil || len(items) == 0 {
		return
	}
	for _, ob := range items {
		g.deliverSSHRevokeOutbox(ob)
	}
}

// FlushAllPendingSSHRevokes 周期扫描全部待投递的直连 SSH 撤销 Outbox 并推送给当前在线目标节点
// （覆盖 CLI 紧急重置密码等跨进程写入及短暂投递失败重试，P1-6）。
func (g *Gateway) FlushAllPendingSSHRevokes() {
	if g == nil || g.meta == nil {
		return
	}
	items, err := g.meta.ListAllPendingSSHRevokes()
	if err != nil || len(items) == 0 {
		return
	}
	for _, ob := range items {
		if ob.HostID != "" && !g.IsOnline(ob.HostID) {
			continue
		}
		g.deliverSSHRevokeOutbox(ob)
	}
}

func (g *Gateway) runSSHRevokeOutboxLoop(ctx context.Context) {
	tk := time.NewTicker(20 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			g.FlushAllPendingSSHRevokes()
		}
	}
}

func (g *Gateway) deliverSSHRevokeOutbox(ob model.DirectSSHRevokeOutbox) {
	if ob.ID != "" {
		g.sshRevokeMu.Lock()
		if g.sshRevokeInFlight == nil {
			g.sshRevokeInFlight = make(map[string]struct{})
		}
		if _, busy := g.sshRevokeInFlight[ob.ID]; busy {
			g.sshRevokeMu.Unlock()
			return
		}
		g.sshRevokeInFlight[ob.ID] = struct{}{}
		g.sshRevokeMu.Unlock()
		defer func() {
			g.sshRevokeMu.Lock()
			delete(g.sshRevokeInFlight, ob.ID)
			g.sshRevokeMu.Unlock()
		}()
	}

	req := protocol.SSHRevokeMsg{
		RevokeID:         ob.ID,
		Scope:            ob.Scope,
		SessionRef:       ob.SessionRef,
		ConnectionID:     ob.ConnectionID,
		Reason:           ob.Reason,
		IssuedBeforeUnix: ob.CreatedAt.Unix(),
	}
	if ob.HostID == "" {
		// 广播型条目推送给所有在线节点（不标记 delivered，直至过期由清理收敛）
		for _, hid := range g.OnlineHostIDs() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _, _ = g.SendSSHRevoke(ctx, hid, req)
			cancel()
		}
		return
	}
	// 若指定了安装实例，仅当当前在线会话匹配该实例时投递（若已换新实例则直接收敛，避免误发）
	if ob.InstallationID != "" {
		if curInst, online := g.ActiveInstallationID(ob.HostID); online && curInst != ob.InstallationID {
			_ = g.meta.MarkSSHRevokeDelivered(ob.ID)
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ack, offline, err := g.SendSSHRevoke(ctx, ob.HostID, req)
	if offline {
		_ = g.meta.RecordSSHRevokeAttempt(ob.ID, "agent offline")
		return
	}
	if err != nil {
		_ = g.meta.RecordSSHRevokeAttempt(ob.ID, err.Error())
		return
	}
	if !ack.OK {
		errMsg := strings.TrimSpace(ack.Error)
		if errMsg == "" {
			errMsg = "agent returned ok=false on ssh revoke ack"
		}
		_ = g.meta.RecordSSHRevokeAttempt(ob.ID, errMsg)
		return
	}
	_ = g.meta.MarkSSHRevokeDelivered(ob.ID)
}

// handleSSHConsumeGrant 处理 Agent 命中本地 Prepared 槽后发起的在线单次核销请求。
// 强制以 mTLS 认证后的 as.HostID / as.InstallationID 作为权威身份，绝不信任载荷自报身份。
func (g *Gateway) handleSSHConsumeGrant(stream net.Conn, as *AgentSession, payload []byte) {
	var req protocol.SSHConsumeGrantMsg
	if err := json.Unmarshal(payload, &req); err != nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHConsumeGrantResp, protocol.SSHConsumeGrantRespMsg{
			OK:    false,
			Error: "invalid consume grant payload",
		})
		return
	}
	conn, err := g.meta.ConsumeDirectSSHGrant(
		as.HostID, as.InstallationID,
		req.GrantID, req.TokenSHA256, req.ConnectionID,
		req.RemoteIP, req.TargetUser, req.ClientVersion,
	)
	if err != nil {
		g.meta.WriteAudit("agent:"+as.HostID, req.RemoteIP, "ssh.grant.consume", as.HostID,
			fmt.Sprintf("grant=%s user=%s err=%s", req.GrantID, req.TargetUser, err.Error()), "denied")
		_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHConsumeGrantResp, protocol.SSHConsumeGrantRespMsg{
			OK:    false,
			Error: err.Error(),
		})
		return
	}
	now := time.Now().UTC()
	leaseSec := int(conn.LeaseUntil.Sub(now).Seconds())
	if leaseSec < 1 {
		leaseSec = 1
	}
	sessTTLSec := int(conn.SessionExpiresAt.Sub(now).Seconds())
	if sessTTLSec < 1 {
		sessTTLSec = 1
	}
	g.meta.WriteAudit(conn.Actor, req.RemoteIP, "ssh.grant.consume", as.HostID,
		fmt.Sprintf("grant=%s conn=%s user=%s", conn.GrantID, conn.ID, conn.TargetUser), "ok")
	_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHConsumeGrantResp, protocol.SSHConsumeGrantRespMsg{
		OK:               true,
		LeaseUntil:       conn.LeaseUntil.Unix(),
		SessionExpiresAt: conn.SessionExpiresAt.Unix(),
		LeaseSec:         leaseSec,
		SessionTTLSec:    sessTTLSec,
	})
}

// handleSSHRenewLease 处理 Agent 每 15s 上报的活跃连接续租请求。
func (g *Gateway) handleSSHRenewLease(stream net.Conn, as *AgentSession, payload []byte) {
	var req protocol.SSHRenewLeaseMsg
	if err := json.Unmarshal(payload, &req); err != nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHRenewLeaseResp, protocol.SSHRenewLeaseRespMsg{
			OK:      false,
			Revoked: true,
			Reason:  "invalid renew lease payload",
		})
		return
	}
	leaseUntil, leaseSec, revoked, reason, err := g.meta.RenewDirectSSHLease(
		as.HostID, as.InstallationID, req.ConnectionID, req.GrantID,
	)
	if err != nil {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHRenewLeaseResp, protocol.SSHRenewLeaseRespMsg{
			OK:     false,
			Reason: err.Error(),
		})
		return
	}
	if revoked {
		_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHRenewLeaseResp, protocol.SSHRenewLeaseRespMsg{
			OK:      false,
			Revoked: true,
			Reason:  reason,
		})
		return
	}
	_ = protocol.WriteJSONFrame(stream, protocol.MsgSSHRenewLeaseResp, protocol.SSHRenewLeaseRespMsg{
		OK:         true,
		LeaseUntil: leaseUntil.Unix(),
		LeaseSec:   leaseSec,
	})
}

// handleSSHCloseNotify 处理 Agent 上报的直连 SSH 会话关闭通知。
func (g *Gateway) handleSSHCloseNotify(as *AgentSession, payload []byte) {
	var msg protocol.SSHCloseNotifyMsg
	if err := json.Unmarshal(payload, &msg); err != nil {
		return
	}
	closedAt := time.Now().UTC()
	if msg.ClosedAt > 0 {
		closedAt = time.Unix(msg.ClosedAt, 0).UTC()
	}
	_ = g.meta.MarkDirectSSHConnectionClosed(as.HostID, as.InstallationID, msg.ConnectionID, msg.Reason, closedAt)
	g.meta.WriteAudit("agent:"+as.HostID, as.RemoteIP, "ssh.session.close", as.HostID,
		fmt.Sprintf("conn=%s grant=%s reason=%s exit=%d reaped=%v", msg.ConnectionID, msg.GrantID, msg.Reason, msg.ExitCode, msg.ProcsReaped), "ok")
}
