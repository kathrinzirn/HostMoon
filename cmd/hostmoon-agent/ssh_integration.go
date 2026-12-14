package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hostmoon/internal/agent/directssh"
	"hostmoon/internal/agent/lifecycle"
	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

const (
	defaultUpgradeDrainWait   = 2 * time.Second
	defaultDrainAutoResetWait = 2 * time.Minute
)

func cmdPolicy(args []string) {
	if len(args) < 1 {
		fmt.Println("Usage: hostmoon-agent policy enable-inbound [--data-dir /etc/hostmoon-agent] [--listen <addr:port>]")
		os.Exit(1)
	}
	switch args[0] {
	case "enable-inbound":
		fs := flag.NewFlagSet("policy enable-inbound", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/etc/hostmoon-agent", "local agent data dir")
		listen := fs.String("listen", "", "optional allowed inbound listen addr:port (e.g. 0.0.0.0:18445 or 192.0.2.10:18445)")
		_ = fs.Parse(args[1:])

		pol, err := lifecycle.EnableInboundPolicy(*dataDir, *listen)
		if err != nil {
			log.Fatalf("[HostMoon] 本机策略迁移失败: %v", err)
		}
		fmt.Printf("[HostMoon] 本机策略已原子更新 (policy.json 0400): profile=%s ops=%v allow_inbound=%v allowed_listen=%v\n",
			pol.Profile, pol.MaxModules.Ops, pol.AllowInbound, pol.AllowedListenAddrs)
	default:
		log.Fatalf("unknown policy action: %s", args[0])
	}
}

func cmdInternalSSHExec(args []string) {
	if err := directssh.RunExecLauncher(args); err != nil {
		fmt.Fprintf(os.Stderr, "hostmoon ssh launcher error: %v\n", err)
		os.Exit(1)
	}
}

func cmdInternalSFTPServe(args []string) {
	if err := directssh.RunSFTPServe(args); err != nil {
		fmt.Fprintf(os.Stderr, "hostmoon sftp launcher error: %v\n", err)
		os.Exit(1)
	}
}

// sshControlBridge 实现 directssh.ControlClient，将核销、续租与关闭通知经当前 Yamux 控制会话送达控制面。
type sshControlBridge struct {
	rt *agentRuntime
}

func (b *sshControlBridge) ConsumeGrant(ctx context.Context, req protocol.SSHConsumeGrantMsg) (protocol.SSHConsumeGrantRespMsg, error) {
	var resp protocol.SSHConsumeGrantRespMsg
	if err := b.rt.rpcControl(ctx, protocol.MsgSSHConsumeGrant, req, protocol.MsgSSHConsumeGrantResp, &resp, 8*time.Second); err != nil {
		return resp, err
	}
	return resp, nil
}

func (b *sshControlBridge) RenewLease(ctx context.Context, req protocol.SSHRenewLeaseMsg) (protocol.SSHRenewLeaseRespMsg, error) {
	var resp protocol.SSHRenewLeaseRespMsg
	if err := b.rt.rpcControl(ctx, protocol.MsgSSHRenewLease, req, protocol.MsgSSHRenewLeaseResp, &resp, 5*time.Second); err != nil {
		return resp, err
	}
	return resp, nil
}

func (b *sshControlBridge) NotifyClose(msg protocol.SSHCloseNotifyMsg) {
	b.rt.mu.RLock()
	sess := b.rt.sess
	b.rt.mu.RUnlock()
	if sess == nil || sess.IsClosed() {
		return
	}
	_ = b.rt.sendOneShot(sess, protocol.MsgSSHCloseNotify, msg)
}

func (rt *agentRuntime) rpcControl(ctx context.Context, reqTyp protocol.MsgType, reqVal any, wantRespTyp protocol.MsgType, out any, timeout time.Duration) error {
	rt.mu.RLock()
	sess := rt.sess
	rt.mu.RUnlock()
	if sess == nil || sess.IsClosed() {
		return errors.New("control session not connected")
	}

	dl := time.Now().Add(timeout)
	if ctxDl, ok := ctx.Deadline(); ok && ctxDl.Before(dl) {
		dl = ctxDl
	}
	waitDur := time.Until(dl)
	if waitDur <= 0 {
		return context.DeadlineExceeded
	}

	// P1-5：给 sess.Open() 同样施加超时控制，避免底层控制链路半开阻塞续租/核销协程
	type openRes struct {
		st  net.Conn
		err error
	}
	openCh := make(chan openRes, 1)
	go func() {
		st, err := sess.Open()
		openCh <- openRes{st: st, err: err}
	}()

	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	var st net.Conn
	select {
	case res := <-openCh:
		if res.err != nil {
			return res.err
		}
		st = res.st
	case <-ctx.Done():
		go func() {
			if res := <-openCh; res.st != nil {
				_ = res.st.Close()
			}
		}()
		return ctx.Err()
	case <-timer.C:
		go func() {
			if res := <-openCh; res.st != nil {
				_ = res.st.Close()
			}
		}()
		return context.DeadlineExceeded
	}
	defer st.Close()

	_ = st.SetDeadline(dl)
	if err := protocol.WriteJSONFrame(st, reqTyp, reqVal); err != nil {
		return err
	}
	typ, payload, err := protocol.ReadFrame(st)
	if err != nil {
		return err
	}
	if typ != wantRespTyp {
		return fmt.Errorf("unexpected control reply type: got %d want %d", typ, wantRespTyp)
	}
	return json.Unmarshal(payload, out)
}

func policyFileSignature(dataDir string) string {
	fi, err := os.Stat(filepath.Join(dataDir, "policy.json"))
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", fi.ModTime().UnixNano(), fi.Size())
}

// reloadPolicyIfChangedLocked 检测本机 policy.json 是否变更（放开或收紧），
// 当 reapply=true 时立即重算有效配置并更新 DirectSSH / Inbound（P0-2：收紧白名单或禁入站瞬间踢出不合规存量会话）。
func (rt *agentRuntime) reloadPolicyIfChangedLocked(reapply bool) bool {
	if rt.dataDir == "" {
		return false
	}
	sig := policyFileSignature(rt.dataDir)
	if sig == rt.policySig {
		return false
	}
	pol, err := lifecycle.LoadLocalPolicy(rt.dataDir, rt.cfg)
	if err != nil {
		log.Printf("[agent] reload policy.json failed: %v", err)
		return false
	}
	rt.policy = pol
	rt.policySig = sig
	log.Printf("[agent] reloaded local policy.json (profile=%s ops=%v allow_inbound=%v source=%s)",
		pol.Profile, pol.MaxModules.Ops, pol.AllowInbound, pol.Source)

	if reapply {
		rt.reapplyPolicyLocked()
	}
	return true
}

func (rt *agentRuntime) reapplyPolicyLocked() {
	if rt.cfg == nil {
		return
	}
	var (
		desiredMod     = rt.cfg.Modules
		desiredInb     = rt.cfg.Inbound
		defaultSSHUser = model.DefaultSSHTargetUser
		relayPub       = rt.cfg.RelaySignPubB64
		revokedInsts   []string
	)
	if rt.desiredCfg != nil {
		desiredMod = rt.desiredCfg.Modules
		desiredInb = rt.desiredCfg.Inbound
		if rt.desiredCfg.DefaultSSHUser != "" {
			defaultSSHUser = rt.desiredCfg.DefaultSSHUser
		}
		if rt.desiredCfg.RelaySignPubB64 != "" {
			relayPub = rt.desiredCfg.RelaySignPubB64
		}
		revokedInsts = rt.desiredCfg.RevokedInstIDs
	}
	effModules := lifecycle.ClampModules(desiredMod, rt.policy)
	effInbound := lifecycle.ClampInbound(desiredInb, rt.policy)
	rt.cfg.Modules = effModules
	if rt.policy != nil {
		rt.cfg.Profile = rt.policy.Profile
	}
	inbErr, sshErr, _ := rt.reconcileInboundAndSSHLocked(effModules, desiredInb, effInbound, defaultSSHUser, relayPub, revokedInsts)
	rt.inboundError = inbErr
	rt.sshError = sshErr
}

func (rt *agentRuntime) reloadPolicyIfChanged() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.reloadPolicyIfChangedLocked(true)
}

type sshStatusSnapshot struct {
	HostPubKey         string
	HostKeyFP          string
	Listening          string
	ActualMode         string
	Error              string
	PolicyAllowInbound *bool
	PolicyAllowOps     *bool
	PolicySource       string
}

func (rt *agentRuntime) snapshotSSHStatusLocked() sshStatusSnapshot {
	snap := sshStatusSnapshot{
		ActualMode: model.SSHModeDisabled,
		Error:      rt.sshError,
	}
	if rt.sshSrv != nil {
		hk := rt.sshSrv.HostKey()
		snap.HostPubKey = hk.PubKeyBlob
		snap.HostKeyFP = hk.Fingerprint
		snap.ActualMode, snap.Listening = rt.sshSrv.ActualModeAndListen()
	}
	if rt.policy != nil {
		inb := rt.policy.AllowInbound
		ops := rt.policy.MaxModules.Ops
		snap.PolicyAllowInbound = &inb
		snap.PolicyAllowOps = &ops
		snap.PolicySource = rt.policy.Source
	}
	return snap
}

func (rt *agentRuntime) buildReportedConfigMsgLocked(ok bool, errMsg string) protocol.ReportedConfigMsg {
	digest := rt.appliedDigest
	if !rt.workersRunningLocked() {
		digest = ""
		if ok {
			ok, errMsg = false, "configured workers not running"
		}
	}
	snap := rt.snapshotSSHStatusLocked()
	actualListen := ""
	if rt.inbound != nil {
		actualListen = rt.inbound.ActualListenAddr()
	}
	return protocol.ReportedConfigMsg{
		AppliedVersion:     rt.appliedCfgV,
		AppliedDigest:      digest,
		OK:                 ok,
		Error:              errMsg,
		InboundError:       rt.inboundError,
		ClockOffsetMs:      rt.clockOffsetMs,
		ActualListen:       actualListen,
		SSHHostPubKey:      snap.HostPubKey,
		SSHHostKeyFP:       snap.HostKeyFP,
		SSHListening:       snap.Listening,
		SSHActualMode:      snap.ActualMode,
		SSHError:           snap.Error,
		PolicyAllowInbound: snap.PolicyAllowInbound,
		PolicyAllowOps:     snap.PolicyAllowOps,
		PolicySource:       snap.PolicySource,
	}
}

// deriveB1ListenAddr 解析 B1 独立监听地址（P1-8）：
// 支持显式配置 InboundConfig.SSHListenAddr（"ip:port" 或裸 "ip" + SSHListenPort），
// 未指定时才继承入站 ListenAddr 的 host + SSHListenPort。
func deriveB1ListenAddr(inboundListenAddr, sshListenAddr string, sshPort int) (string, error) {
	raw := strings.TrimSpace(sshListenAddr)
	if raw != "" {
		if norm, _, err := lifecycle.NormalizeListenAddr(raw); err == nil {
			return norm, nil
		}
		// 允许仅填绑定 IP（如 "192.0.2.5"），搭配 SSHListenPort 组成完整监听地址
		ip := net.ParseIP(strings.Trim(raw, "[]"))
		if ip == nil {
			return "", fmt.Errorf("invalid ssh_listen_addr %q", raw)
		}
		if sshPort < 1 || sshPort > 65535 {
			return "", fmt.Errorf("ssh_listen_addr %q requires valid ssh_listen_port (1..65535)", raw)
		}
		norm, _, err := lifecycle.NormalizeListenAddr(net.JoinHostPort(ip.String(), strconv.Itoa(sshPort)))
		return norm, err
	}
	if sshPort < 1 || sshPort > 65535 {
		return "", fmt.Errorf("invalid ssh_listen_port %d", sshPort)
	}
	host := ""
	if inboundListenAddr != "" {
		if h, _, err := net.SplitHostPort(inboundListenAddr); err == nil {
			host = strings.TrimSpace(h)
		}
	}
	if host == "" {
		return fmt.Sprintf(":%d", sshPort), nil
	}
	return net.JoinHostPort(host, strconv.Itoa(sshPort)), nil
}

// reconcileInboundAndSSHLocked 统一协调 InboundServer（未开 SSH 保持原 tls.Listen 一字不动）与 DirectSSH（B2/B1）。
func (rt *agentRuntime) reconcileInboundAndSSHLocked(
	effModules model.ModulesConfig,
	desiredInbound, effInbound model.InboundConfig,
	defaultSSHUser, relayPub string,
	revokedInsts []string,
) (inboundErrStr string, sshErrStr string, inboundFailed bool) {
	listenAddr := effInbound.ListenAddr
	if listenAddr == "" && effInbound.ListenPort > 0 {
		listenAddr = fmt.Sprintf(":%d", effInbound.ListenPort)
	}
	if desiredInbound.Enabled && !effInbound.Enabled && rt.policy != nil && !rt.policy.AllowInbound {
		inboundErrStr = "本机安全策略 (/etc/hostmoon-agent/policy.json) 禁止开放入站（allow_inbound=false）；如具备 Ops 能力请执行 hostmoon-agent policy enable-inbound 无损迁移策略"
	}
	if effInbound.Enabled && listenAddr != "" && !lifecycle.IsListenAddrAllowed(rt.policy, listenAddr) {
		inboundErrStr = fmt.Sprintf("监听地址 %s 超出本机策略 allowed_listen_addrs 允许范围", listenAddr)
		effInbound.Enabled = false
	}

	// 计算 SSH 目标模式与允许用户
	wantSSH := desiredInbound.SSHEnabled
	sshMode := model.SSHModeDisabled
	b2SSHEnabled := false
	b1ListenAddr := ""
	var effUsers []string
	effLeaseSec := lifecycle.ResolveEffectiveSSHMaxLeaseSec(rt.policy, desiredInbound.SSHMaxLeaseSec)

	if wantSSH {
		if allowed, reason := lifecycle.PolicyAllowsSSH(rt.policy, effModules); !allowed {
			sshErrStr = reason
		} else {
			effUsers = lifecycle.ResolveEffectiveSSHUsers(rt.policy, desiredInbound.SSHAllowedUsers, defaultSSHUser)
			if len(effUsers) == 0 {
				sshErrStr = "本机策略与下发 SSH 允许账户的交集为空，禁止开启 SSH"
			} else if effInbound.SSHListenPort > 0 || strings.TrimSpace(effInbound.SSHListenAddr) != "" {
				candB1, b1Err := deriveB1ListenAddr(listenAddr, effInbound.SSHListenAddr, effInbound.SSHListenPort)
				if b1Err != nil {
					sshErrStr = b1Err.Error()
				} else if !lifecycle.IsListenAddrAllowed(rt.policy, candB1) {
					sshErrStr = fmt.Sprintf("B1 SSH 监听地址 %s 超出本机策略允许范围", candB1)
				} else {
					sshMode = model.SSHModeB1Dedicated
					b1ListenAddr = candB1
				}
			} else {
				// B2 复用现有入站端口
				if !effInbound.Enabled || listenAddr == "" {
					sshErrStr = "B2 直连 SSH 需先启用入站监听端口"
				} else {
					sshMode = model.SSHModeB2Shared
					b2SSHEnabled = true
				}
			}
		}
	}

	// 换地址失败时，仅当旧监听仍获当前策略允许才保留旧监听
	oldInboundAddr := ""
	if rt.inbound != nil {
		oldInboundAddr = rt.inbound.ActualListenAddr()
	}
	keepOldInbound := oldInboundAddr != "" && lifecycle.IsListenAddrAllowed(rt.policy, oldInboundAddr)

	if rt.inbound != nil {
		if err := rt.inbound.ReconfigureWithSSH(effInbound.Enabled, effInbound.RelayCapable, listenAddr, relayPub, revokedInsts, b2SSHEnabled, keepOldInbound); err != nil {
			inboundErrStr = err.Error()
			inboundFailed = true
			log.Printf("[agent] inbound reconfigure failed (kept_old=%v, workers unaffected): %v", keepOldInbound, err)
		}
	}

	if rt.sshSrv != nil {
		actualInbound := ""
		if rt.inbound != nil {
			actualInbound = rt.inbound.ActualListenAddr()
		}
		if sshMode == model.SSHModeB2Shared && actualInbound == "" {
			sshMode = model.SSHModeDisabled
			if sshErrStr == "" && inboundErrStr != "" {
				sshErrStr = "B2 入站监听未就绪: " + inboundErrStr
			}
		}
		_, oldB1 := rt.sshSrv.ActualModeAndListen()
		keepOldB1 := oldB1 != "" && lifecycle.IsListenAddrAllowed(rt.policy, oldB1)

		if err := rt.sshSrv.ApplySettings(directssh.RuntimeSettings{
			Enabled:         sshMode != model.SSHModeDisabled,
			Mode:            sshMode,
			AllowedUsers:    effUsers,
			MaxLeaseSec:     effLeaseSec,
			B2ListenAddr:    actualInbound,
			B1ListenAddr:    b1ListenAddr,
			KeepOldB1OnFail: keepOldB1,
		}); err != nil {
			sshErrStr = err.Error()
			log.Printf("[agent] directssh reconfigure failed: %v", err)
		}
	}

	// hm:if network
	rt.reconcileBandwidthLocked(effModules, oldInboundAddr)
	// hm:end

	return inboundErrStr, sshErrStr, inboundFailed
}

// setDraining 统一在准入层切换升级排空状态，并设置自动恢复定时器防止取消升级永久锁死准入。
func (rt *agentRuntime) setDraining(draining bool) {
	rt.mu.Lock()
	rt.draining = draining
	if rt.drainResetTimer != nil {
		rt.drainResetTimer.Stop()
		rt.drainResetTimer = nil
	}
	if draining {
		rt.drainResetTimer = time.AfterFunc(defaultDrainAutoResetWait, func() {
			rt.setDraining(false)
		})
	}
	rt.mu.Unlock()

	if rt.sshSrv != nil {
		rt.sshSrv.SetDraining(draining)
	}
	if rt.inbound != nil {
		rt.inbound.SetDraining(draining)
	}
}

func (rt *agentRuntime) isDraining() bool {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.draining
}

// tryAcquireTransferSlot 将 Transfer 排空准入判断与活跃计数登记合并在 rt.mu 同一锁内（P1-7），
// 并在 MsgTransferReceipt 写完后再释放，彻底消除 Drain 漏计窗口。
func (rt *agentRuntime) tryAcquireTransferSlot() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.draining {
		return false
	}
	rt.inFlightTransfers++
	return true
}

func (rt *agentRuntime) releaseTransferSlot() {
	rt.mu.Lock()
	if rt.inFlightTransfers > 0 {
		rt.inFlightTransfers--
	}
	rt.mu.Unlock()
}

func (rt *agentRuntime) activeWorkloadCounts() (activeSSH, activeRelays, activeTransfers int) {
	if rt.sshSrv != nil {
		activeSSH = rt.sshSrv.ActiveSessionCount()
	}
	if rt.inbound != nil {
		activeRelays = rt.inbound.TotalRelays()
		activeTransfers += rt.inbound.ActiveDirectData()
	}
	rt.mu.RLock()
	inFlight := rt.inFlightTransfers
	rt.mu.RUnlock()
	execTx := 0
	if rt.execEng != nil {
		execTx = rt.execEng.ActiveTransferCount()
	}
	if execTx > inFlight {
		inFlight = execTx
	}
	activeTransfers += inFlight
	// hm:if network
	activeTransfers += rt.activeBandwidth()
	// hm:end
	return activeSSH, activeRelays, activeTransfers
}

// tryDrainBeforeUpgrade 实现 Ready -> Draining 准入切换与短暂排空等待。
// 若 !force 且等待后仍有活跃 SSH/Relay/Transfer，返回 deferred=true 及各活跃计数，保持 Draining 且绝不替换二进制。
func (rt *agentRuntime) tryDrainBeforeUpgrade(ctx context.Context, force bool, waitMax time.Duration) (deferred bool, activeSSH, activeRelays, activeTransfers int) {
	if force {
		return false, 0, 0, 0
	}
	rt.setDraining(true)
	if waitMax <= 0 {
		waitMax = defaultUpgradeDrainWait
	}
	deadline := time.Now().Add(waitMax)
	for {
		activeSSH, activeRelays, activeTransfers = rt.activeWorkloadCounts()
		if activeSSH == 0 && activeRelays == 0 && activeTransfers == 0 {
			return false, 0, 0, 0
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return true, activeSSH, activeRelays, activeTransfers
		}
		select {
		case <-ctx.Done():
			return true, activeSSH, activeRelays, activeTransfers
		case <-time.After(100 * time.Millisecond):
		}
	}
}
